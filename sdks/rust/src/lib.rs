//! Send structured logs to [Lens](https://github.com/yvescomputer/lens).
//!
//! ```no_run
//! use lens_logs::{error, Logger};
//! use serde_json::json;
//!
//! let log = Logger::builder().service("web").build(); // token from LENS_TOKEN
//! log.info("user signed in", json!({"user_id": 42}));
//! if let Err(e) = std::fs::read("/missing") {
//!     log.error("cannot read", error(&e));
//! }
//! log.close();
//! ```
//!
//! With `tracing`, add [`Logger::layer`] to a `tracing_subscriber::registry()`.
//!
//! Logging never blocks on the network and never fails. Without a token, events are printed to stderr.
#![forbid(unsafe_code)]
#![warn(missing_docs)]

#[cfg(all(doctest, feature = "tracing"))]
#[doc = include_str!("../README.md")]
struct Readme;

mod encode;
mod fields;
#[cfg(feature = "tracing")]
mod layer;
mod redact;
mod transport;

use std::cell::Cell;
use std::env;
use std::io::Write;
use std::sync::Arc;
use std::time::{Duration, SystemTime};

pub use fields::{error, Fields, IntoField};
#[cfg(feature = "tracing")]
pub use layer::Layer;

use encode::Encoder;
use redact::Redactor;
use transport::{Options, Transport};

/// The severity of an event.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
#[allow(missing_docs)]
pub enum Level {
    Trace,
    Debug,
    Info,
    Warn,
    Error,
    Fatal,
}

impl Level {
    /// The name used on the wire.
    pub fn as_str(self) -> &'static str {
        match self {
            Level::Trace => "trace",
            Level::Debug => "debug",
            Level::Info => "info",
            Level::Warn => "warn",
            Level::Error => "error",
            Level::Fatal => "fatal",
        }
    }
}

/// Configures a [`Logger`]. Every setting is optional.
#[derive(Clone, Debug)]
pub struct Builder {
    token: Option<String>,
    dataset: Option<String>,
    url: Option<String>,
    service: Option<String>,
    env: Option<String>,
    level: Level,
    redact: bool,
    redact_keys: Vec<String>,
    options: Options,
}

impl Builder {
    /// API token with the `ingest` scope. Default: `LENS_TOKEN`. Without one, events go to stderr.
    pub fn token(mut self, v: impl Into<String>) -> Self {
        self.token = Some(v.into());
        self
    }

    /// Default: `LENS_DATASET`, then `default`.
    pub fn dataset(mut self, v: impl Into<String>) -> Self {
        self.dataset = Some(v.into());
        self
    }

    /// Default: `LENS_URL`, then `https://lens.yves.computer`.
    pub fn url(mut self, v: impl Into<String>) -> Self {
        self.url = Some(v.into());
        self
    }

    /// Default: `LENS_SERVICE`.
    pub fn service(mut self, v: impl Into<String>) -> Self {
        self.service = Some(v.into());
        self
    }

    /// Default: `LENS_ENV`.
    pub fn env(mut self, v: impl Into<String>) -> Self {
        self.env = Some(v.into());
        self
    }

    /// The lowest level that is sent. Default: [`Level::Trace`].
    pub fn level(mut self, v: Level) -> Self {
        self.level = v;
        self
    }

    /// Turns redaction off or on. Default: on.
    pub fn redact(mut self, on: bool) -> Self {
        self.redact = on;
        self
    }

    /// Adds keys to the built-in redaction. They match the whole key, in any case.
    pub fn redact_keys<S: Into<String>>(mut self, keys: impl IntoIterator<Item = S>) -> Self {
        self.redact_keys.extend(keys.into_iter().map(Into::into));
        self
    }

    /// How long an event waits for others. Default: 1 s.
    pub fn flush_interval(mut self, v: Duration) -> Self {
        self.options.flush_interval = v;
        self
    }

    /// Default: 500.
    pub fn max_batch_events(mut self, v: usize) -> Self {
        self.options.max_batch_events = v.max(1);
        self
    }

    /// Default: 10,000. When the queue is full, the oldest event is dropped and counted.
    pub fn max_queue(mut self, v: usize) -> Self {
        self.options.max_queue = v.max(1);
        self
    }

    /// The first retry delay, which doubles each time. Default: 500 ms.
    pub fn retry_base(mut self, v: Duration) -> Self {
        self.options.retry_base = v;
        self
    }

    /// How long [`Logger::close`] waits for delivery. Default: 5 s.
    pub fn close_timeout(mut self, v: Duration) -> Self {
        self.options.close_timeout = v;
        self
    }

    /// Creates the logger and, when there is a token, its background thread.
    pub fn build(self) -> Logger {
        let mut base = Fields::new();
        if let Some(service) = setting(self.service, "LENS_SERVICE") {
            base = base.set("service", service);
        }
        if let Some(env) = setting(self.env, "LENS_ENV") {
            base = base.set("env", env);
        }
        let encoder = Encoder::new(self.redact.then(|| Redactor::new(&self.redact_keys)));
        let transport = setting(self.token, "LENS_TOKEN").and_then(|token| {
            let url = setting(self.url, "LENS_URL").unwrap_or_else(|| "https://lens.yves.computer".into());
            let dataset = setting(self.dataset, "LENS_DATASET").unwrap_or_else(|| "default".into());
            let (encoder, base) = (encoder.clone(), base.clone());
            let dropped = move |n: u64| encoder.encode(SystemTime::now(), "warn", "lens.dropped", &base.clone().set("dropped", n)).json();
            Transport::start(self.options, &url, &dataset, token, Box::new(dropped))
        });
        Logger { core: Arc::new(Core { base, level: self.level, encoder, transport }), bound: Fields::new() }
    }
}

fn setting(value: Option<String>, name: &str) -> Option<String> {
    value.or_else(|| env::var(name).ok()).map(|v| v.trim().to_owned()).filter(|v| !v.is_empty())
}

struct Core {
    base: Fields,
    level: Level,
    encoder: Encoder,
    transport: Option<Transport>,
}

/// Writes events. Clones are cheap and share one queue.
///
/// Call [`close`](Logger::close) before the program ends. Dropping the last clone does the same, but a
/// `tracing` layer installed as the global subscriber holds a clone that is never dropped.
#[derive(Clone)]
pub struct Logger {
    core: Arc<Core>,
    bound: Fields,
}

thread_local! {
    // Set on the sender thread, so that log lines of the HTTP client do not cause new requests.
    static IS_SENDER: Cell<bool> = const { Cell::new(false) };
}

impl Logger {
    /// Starts the configuration of a logger.
    pub fn builder() -> Builder {
        Builder {
            token: None,
            dataset: None,
            url: None,
            service: None,
            env: None,
            level: Level::Trace,
            redact: true,
            redact_keys: Vec::new(),
            options: Options::default(),
        }
    }

    /// A logger configured by `LENS_TOKEN`, `LENS_DATASET`, `LENS_URL`, `LENS_SERVICE` and `LENS_ENV`.
    pub fn from_env() -> Logger {
        Self::builder().build()
    }

    /// Logs at level trace. `fields` is `json!({..})`, [`Fields`], [`error(&e)`](error) or `()`.
    pub fn trace(&self, message: impl AsRef<str>, fields: impl Into<Fields>) {
        self.log(Level::Trace, message, fields);
    }

    /// Logs at level debug.
    pub fn debug(&self, message: impl AsRef<str>, fields: impl Into<Fields>) {
        self.log(Level::Debug, message, fields);
    }

    /// Logs at level info.
    pub fn info(&self, message: impl AsRef<str>, fields: impl Into<Fields>) {
        self.log(Level::Info, message, fields);
    }

    /// Logs at level warn.
    pub fn warn(&self, message: impl AsRef<str>, fields: impl Into<Fields>) {
        self.log(Level::Warn, message, fields);
    }

    /// Logs at level error.
    pub fn error(&self, message: impl AsRef<str>, fields: impl Into<Fields>) {
        self.log(Level::Error, message, fields);
    }

    /// Logs at level fatal. It does not end the program.
    pub fn fatal(&self, message: impl AsRef<str>, fields: impl Into<Fields>) {
        self.log(Level::Fatal, message, fields);
    }

    /// Logs at a level chosen at run time.
    pub fn log(&self, level: Level, message: impl AsRef<str>, fields: impl Into<Fields>) {
        if self.enabled(level) {
            self.write(level, message.as_ref(), Fields::new(), fields.into());
        }
    }

    /// Returns a logger that adds `fields` to every event. The original is unchanged.
    pub fn with(&self, fields: impl Into<Fields>) -> Logger {
        let mut bound = self.bound.clone();
        bound.extend(fields.into());
        Logger { core: self.core.clone(), bound }
    }

    /// Waits until every event logged before the call is delivered or dropped.
    pub fn flush(&self) {
        if let Some(t) = &self.core.transport {
            t.flush(None);
        }
    }

    /// Sends what is queued, waiting at most the close timeout, and stops the background thread.
    /// Later calls on this logger and its clones do nothing.
    pub fn close(&self) {
        if let Some(t) = &self.core.transport {
            t.close();
        }
    }

    pub(crate) fn enabled(&self, level: Level) -> bool {
        level >= self.core.level && !IS_SENDER.get()
    }

    pub(crate) fn write(&self, level: Level, message: &str, context: Fields, fields: Fields) {
        let mut all = self.core.base.clone();
        all.extend(context);
        all.extend(self.bound.clone());
        all.extend(fields);
        let event = self.core.encoder.encode(SystemTime::now(), level.as_str(), message, &all);
        match &self.core.transport {
            Some(t) => t.enqueue(event.json()),
            None => {
                let _ = writeln!(std::io::stderr(), "{}", event.console());
            }
        }
    }
}
