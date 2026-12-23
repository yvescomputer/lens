use std::collections::VecDeque;
use std::io::{Read, Write};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Condvar, Mutex, MutexGuard, PoisonError};
use std::thread;
use std::time::{Duration, Instant, SystemTime};

use flate2::{write::GzEncoder, Compression};
use ureq::http::HeaderMap;
use ureq::Agent;

const MAX_BATCH_BYTES: usize = 1 << 20;
/// So that huge events cannot exhaust the host's memory.
const MAX_QUEUE_BYTES: usize = 64 << 20;
const MAX_TRIES: u32 = 5;
const REQUEST_TIMEOUT: Duration = Duration::from_secs(10);
const MAX_BACKOFF: Duration = Duration::from_secs(30);
const MAX_RETRY_AFTER: Duration = Duration::from_secs(60);

#[derive(Clone, Copy, Debug)]
pub struct Options {
    pub flush_interval: Duration,
    pub max_batch_events: usize,
    pub max_queue: usize,
    pub retry_base: Duration,
    pub close_timeout: Duration,
}

impl Default for Options {
    fn default() -> Self {
        Options {
            flush_interval: Duration::from_secs(1),
            max_batch_events: 500,
            max_queue: 10_000,
            retry_base: Duration::from_millis(500),
            close_timeout: Duration::from_secs(5),
        }
    }
}

struct Item {
    seq: u64,
    at: Instant,
    json: Vec<u8>,
}

#[derive(Default)]
struct State {
    queue: VecDeque<Item>,
    bytes: usize,
    /// Last number given out.
    seq: u64,
    /// First number of the batch being sent.
    in_flight: Option<u64>,
    /// Send without waiting up to this number.
    flush_to: u64,
    dropped: u64,
    closed: bool,
    /// Close gave up, the sender must end.
    stop: bool,
}

impl State {
    fn full(&self, options: &Options) -> bool {
        self.queue.len() >= options.max_batch_events || self.bytes >= MAX_BATCH_BYTES
    }

    fn pop(&mut self) -> Option<Item> {
        let item = self.queue.pop_front()?;
        self.bytes -= item.json.len();
        Some(item)
    }

    /// Whether everything up to `seq` is delivered or dropped.
    fn settled(&self, seq: u64) -> bool {
        self.in_flight.or(self.queue.front().map(|i| i.seq)).is_none_or(|oldest| oldest > seq)
    }
}

struct Shared {
    options: Options,
    state: Mutex<State>,
    /// Wakes the sender.
    work: Condvar,
    /// Wakes flush calls.
    done: Condvar,
}

impl Shared {
    fn lock(&self) -> MutexGuard<'_, State> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }
}

/// Owns the queue. One thread sends batches, one at a time and in order.
pub struct Transport {
    shared: Arc<Shared>,
}

impl Transport {
    /// Returns nothing when the system refuses a new thread; events then go to the console.
    pub fn start(
        options: Options,
        url: &str,
        dataset: &str,
        token: String,
        dropped_event: Box<dyn Fn(u64) -> Vec<u8> + Send>,
    ) -> Option<Self> {
        let shared = Arc::new(Shared { options, state: Mutex::default(), work: Condvar::new(), done: Condvar::new() });
        let agent = Agent::config_builder()
            .http_status_as_error(false)
            .max_redirects(0) // a redirect could carry the token to another place
            .timeout_global(Some(REQUEST_TIMEOUT))
            .user_agent(concat!("lens-rust/", env!("CARGO_PKG_VERSION")))
            .build()
            .into();
        let sender = Sender {
            shared: shared.clone(),
            agent,
            endpoint: format!("{}/v1/ingest/{}", url.trim_end_matches('/'), path_segment(dataset)),
            token,
            dropped_event,
            refused: AtomicBool::new(false),
            unreachable: AtomicBool::new(false),
        };
        match thread::Builder::new().name("lens-logs".into()).spawn(move || sender.run()) {
            Ok(_) => Some(Transport { shared }),
            Err(e) => {
                warn(&format!("cannot start the background thread: {e}"));
                None
            }
        }
    }

    pub fn enqueue(&self, json: Vec<u8>) {
        let mut state = self.shared.lock();
        if state.closed {
            return;
        }
        state.seq += 1;
        state.bytes += json.len();
        let seq = state.seq;
        state.queue.push_back(Item { seq, at: Instant::now(), json });
        let mut lost = false;
        while state.queue.len() > self.shared.options.max_queue || (state.bytes > MAX_QUEUE_BYTES && state.queue.len() > 1) {
            state.pop();
            state.dropped += 1;
            lost = true;
        }
        if lost {
            self.shared.done.notify_all();
        }
        // Only the first event (starts the clock) and a full batch change what the sender does.
        if state.queue.len() == 1 || state.full(&self.shared.options) {
            self.shared.work.notify_one();
        }
    }

    /// Returns false when `timeout` passed first.
    pub fn flush(&self, timeout: Option<Duration>) -> bool {
        let deadline = timeout.map(|t| Instant::now() + t);
        let mut state = self.shared.lock();
        let target = state.seq;
        state.flush_to = target;
        self.shared.work.notify_one();
        while !state.settled(target) && !state.stop {
            state = match deadline.map(|d| d.saturating_duration_since(Instant::now())) {
                None => self.shared.done.wait(state).unwrap_or_else(PoisonError::into_inner),
                Some(Duration::ZERO) => return false,
                Some(left) => self.shared.done.wait_timeout(state, left).unwrap_or_else(PoisonError::into_inner).0,
            };
        }
        true
    }

    pub fn close(&self) {
        if std::mem::replace(&mut self.shared.lock().closed, true) {
            return;
        }
        if !self.flush(Some(self.shared.options.close_timeout)) {
            warn("closed before every event was delivered");
        }
        self.shared.lock().stop = true;
        self.shared.work.notify_all();
        self.shared.done.notify_all();
    }
}

impl Drop for Transport {
    fn drop(&mut self) {
        self.close();
    }
}

/// If the sender ever panics, flush and close must not wait for it.
impl Drop for Sender {
    fn drop(&mut self) {
        let mut state = self.shared.lock();
        state.closed = true;
        state.stop = true;
        self.shared.done.notify_all();
    }
}

enum Outcome {
    Delivered,
    /// The server said no, a retry cannot help.
    Refused,
    /// Given up.
    Lost,
}

struct Sender {
    shared: Arc<Shared>,
    agent: Agent,
    endpoint: String,
    token: String,
    dropped_event: Box<dyn Fn(u64) -> Vec<u8> + Send>,
    refused: AtomicBool,
    unreachable: AtomicBool,
}

impl Sender {
    fn run(self) {
        crate::IS_SENDER.set(true);
        // At trace level the HTTP client logs whole requests, with the token.
        #[cfg(feature = "tracing")]
        let _silent = tracing_core::dispatcher::set_default(&tracing_core::Dispatch::none());
        while let Some((batch, dropped)) = self.next() {
            let outcome = self.send(&self.body(&batch, dropped));
            let mut state = self.shared.lock();
            state.in_flight = None;
            match outcome {
                Outcome::Delivered => {}
                Outcome::Refused => state.dropped += dropped,
                Outcome::Lost => state.dropped += dropped + batch.len() as u64,
            }
            self.shared.done.notify_all();
        }
    }

    /// Waits until a batch is due. Returns nothing when the client is closed.
    fn next(&self) -> Option<(Vec<Vec<u8>>, u64)> {
        let options = &self.shared.options;
        let mut state = self.shared.lock();
        let first = loop {
            if state.stop {
                return None;
            }
            let Some(first) = state.queue.front() else {
                state = self.shared.work.wait(state).unwrap_or_else(PoisonError::into_inner);
                continue;
            };
            let age = first.at.elapsed();
            if state.full(options) || age >= options.flush_interval || first.seq <= state.flush_to {
                break first.seq;
            }
            let wait = options.flush_interval - age;
            state = self.shared.work.wait_timeout(state, wait).unwrap_or_else(PoisonError::into_inner).0;
        };
        state.in_flight = Some(first);
        let (mut batch, mut size) = (Vec::new(), 0);
        while let Some(item) = state.queue.front() {
            size += item.json.len() + 1;
            if batch.len() == options.max_batch_events || (size > MAX_BATCH_BYTES && !batch.is_empty()) {
                break;
            }
            batch.extend(state.pop().map(|i| i.json));
        }
        Some((batch, std::mem::take(&mut state.dropped)))
    }

    fn body(&self, batch: &[Vec<u8>], dropped: u64) -> Vec<u8> {
        let mut gzip = GzEncoder::new(Vec::new(), Compression::default());
        let report = (dropped > 0).then(|| (self.dropped_event)(dropped));
        for line in report.iter().chain(batch) {
            let _ = gzip.write_all(line);
            let _ = gzip.write_all(b"\n");
        }
        gzip.finish().unwrap_or_default()
    }

    fn send(&self, body: &[u8]) -> Outcome {
        for attempt in 0..MAX_TRIES {
            let mut retry_after = None;
            if let Ok((status, wait)) = self.post(body) {
                match status {
                    200..=299 => return Outcome::Delivered,
                    408 | 429 | 500.. => retry_after = wait,
                    _ => {
                        if !self.refused.swap(true, Ordering::Relaxed) {
                            warn(&format!(
                                "the server refused a batch with status {status}, its events are dropped. Check the token, dataset and URL."
                            ));
                        }
                        return Outcome::Refused;
                    }
                }
            }
            if attempt + 1 == MAX_TRIES {
                break;
            }
            let backoff = MAX_BACKOFF.min(self.shared.options.retry_base.saturating_mul(1 << attempt));
            if !self.sleep(retry_after.unwrap_or_else(|| backoff.mul_f64(0.5 + fastrand::f64() / 2.0))) {
                return Outcome::Lost;
            }
        }
        if !self.unreachable.swap(true, Ordering::Relaxed) {
            warn(&format!("a batch could not be delivered after {MAX_TRIES} tries, its events are dropped"));
        }
        Outcome::Lost
    }

    /// Returns false when the client was closed meanwhile.
    fn sleep(&self, time: Duration) -> bool {
        let deadline = Instant::now() + time;
        let mut state = self.shared.lock();
        loop {
            let left = deadline.saturating_duration_since(Instant::now());
            if state.stop || left.is_zero() {
                return !state.stop;
            }
            state = self.shared.work.wait_timeout(state, left).unwrap_or_else(PoisonError::into_inner).0;
        }
    }

    fn post(&self, body: &[u8]) -> Result<(u16, Option<Duration>), ureq::Error> {
        let mut res = self
            .agent
            .post(&self.endpoint)
            .header("Authorization", format!("Bearer {}", self.token))
            .header("Content-Type", "application/x-ndjson")
            .header("Content-Encoding", "gzip")
            .send(body)?;
        // Read to the end, so that the connection is reused.
        let _ = std::io::copy(&mut res.body_mut().as_reader().take(1 << 20), &mut std::io::sink());
        Ok((res.status().as_u16(), retry_after(res.headers())))
    }
}

fn retry_after(headers: &HeaderMap) -> Option<Duration> {
    let value = headers.get("Retry-After")?.to_str().ok()?.trim();
    let wait = match value.parse::<u32>() {
        Ok(seconds) => Duration::from_secs(seconds.into()),
        Err(_) => http_date(value)?.duration_since(SystemTime::now()).unwrap_or_default(),
    };
    Some(wait.min(MAX_RETRY_AFTER))
}

/// Parses the one date form that servers may send: `Sun, 06 Nov 1994 08:49:37 GMT`.
fn http_date(value: &str) -> Option<SystemTime> {
    const MONTHS: [&str; 12] = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
    let parts: Vec<_> = value.split_once(", ")?.1.split([' ', ':']).collect();
    let number = |i: usize, range: std::ops::RangeInclusive<u64>| parts.get(i)?.parse().ok().filter(|n| range.contains(n));
    let day = number(0, 1..=31)?;
    let month = MONTHS.iter().position(|m| Some(m) == parts.get(1))? as u64 + 1;
    let year = number(2, 1970..=9999)?;
    let (hour, minute, second) = (number(3, 0..=23)?, number(4, 0..=59)?, number(5, 0..=60)?);
    let (y, m) = if month > 2 { (year, month - 3) } else { (year - 1, month + 9) };
    let days = 365 * y + y / 4 - y / 100 + y / 400 + (153 * m + 2) / 5 + day - 1 - 719_468;
    Some(SystemTime::UNIX_EPOCH + Duration::from_secs(days * 86_400 + hour * 3600 + minute * 60 + second))
}

fn path_segment(name: &str) -> String {
    let mut out = String::new();
    for b in name.bytes() {
        if b.is_ascii_alphanumeric() || b"-_.~".contains(&b) {
            out.push(b.into());
        } else {
            out.push_str(&format!("%{b:02X}"));
        }
    }
    out
}

fn warn(message: &str) {
    let _ = writeln!(std::io::stderr(), "lens: {message}");
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reads_http_dates() {
        let at = http_date("Sun, 06 Nov 1994 08:49:37 GMT").unwrap();
        assert_eq!(crate::encode::rfc3339(at), "1994-11-06T08:49:37.000000Z");
        for bad in
            ["", "tomorrow", "Sun, 00 Nov 1994 08:49:37 GMT", "Sun, 06 Nov 1994 08:49", "Sun, 99999999999999999999 Nov 1994 08:49:37 GMT"]
        {
            assert_eq!(http_date(bad), None, "{bad}");
        }
    }

    #[test]
    fn escapes_the_dataset() {
        assert_eq!(path_segment("a b/c"), "a%20b%2Fc");
    }
}
