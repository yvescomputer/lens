use std::io::Write;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use serde_json::{Map, Value};

use crate::redact::{counter_allows, Redactor, Verdict};
use crate::Fields;

const MAX_STRING: usize = 65_536;
const CUT_STRING: usize = 65_000;
const MAX_DEPTH: usize = 10;
const MAX_EVENT_BYTES: usize = 1_000_000;
const REDACTED: &[u8] = br#""[redacted]""#;

#[derive(Clone)]
pub struct Encoder {
    redactor: Option<Redactor>,
}

/// An encoded event in two parts, so the console can print the fields alone.
pub struct Event {
    prefix: String,
    /// Comma-separated members without braces.
    head: Vec<u8>,
    fields: Vec<u8>,
}

impl Event {
    pub fn json(&self) -> Vec<u8> {
        let mut out = Vec::with_capacity(self.head.len() + self.fields.len() + 3);
        out.push(b'{');
        out.extend(&self.head);
        if !self.fields.is_empty() {
            out.push(b',');
            out.extend(&self.fields);
        }
        out.push(b'}');
        out
    }

    pub fn console(&self) -> String {
        if self.fields.is_empty() {
            return self.prefix.clone();
        }
        format!("{} {{{}}}", self.prefix, String::from_utf8_lossy(&self.fields))
    }
}

impl Encoder {
    pub fn new(redactor: Option<Redactor>) -> Self {
        Encoder { redactor }
    }

    pub fn encode(&self, at: SystemTime, level: &str, message: &str, fields: &Fields) -> Event {
        let time = rfc3339(at);
        let mut head = format!(r#""_id":"{}","_time":"{time}","level":"{level}","message":"#, new_id(at)).into_bytes();
        string(&mut head, message);

        let mut out = Vec::new();
        for (key, value) in &fields.0 {
            match key.as_str() {
                "_id" | "_time" | "level" | "message" => self.member(&mut out, &format!("field_{key}"), value, 1),
                _ => self.member(&mut out, key, value, 1),
            }
        }
        let size = head.len() + out.len() + 3;
        if size > MAX_EVENT_BYTES {
            out.clear();
            for key in ["service", "env", "trace_id", "span_id"] {
                if let Some(value @ Value::String(_)) = fields.0.get(key) {
                    self.member(&mut out, key, value, 1);
                }
            }
            self.member(&mut out, "lens_truncated", &true.into(), 1);
            self.member(&mut out, "lens_bytes", &size.into(), 1);
        }
        let prefix = format!("{} {:<5} {message}", &time[11..23], level.to_uppercase());
        Event { prefix, head, fields: out }
    }

    /// Appends `"key":value`. `depth` is the depth of the object that holds the member.
    fn member(&self, out: &mut Vec<u8>, key: &str, value: &Value, depth: usize) {
        if !matches!(out.last(), None | Some(b'{')) {
            out.push(b',');
        }
        string(out, key);
        out.push(b':');
        let verdict = self.redactor.as_ref().map_or(Verdict::Keep, |r| r.check(key));
        if verdict == Verdict::Redact {
            out.extend(REDACTED);
            return;
        }
        let start = out.len();
        self.value(out, value, depth);
        if verdict == Verdict::Counter && !counter_allows(&out[start..]) {
            out.truncate(start);
            out.extend(REDACTED);
        }
    }

    fn value(&self, out: &mut Vec<u8>, value: &Value, depth: usize) {
        match value {
            Value::String(s) => string(out, s),
            Value::Array(_) | Value::Object(_) if depth >= MAX_DEPTH => out.extend(br#""[too deep]""#),
            Value::Array(items) => {
                out.push(b'[');
                for (i, item) in items.iter().enumerate() {
                    if i > 0 {
                        out.push(b',');
                    }
                    self.value(out, item, depth + 1);
                }
                out.push(b']');
            }
            Value::Object(map) => self.object(out, map, depth + 1),
            other => {
                let _ = write!(out, "{other}");
            }
        }
    }

    fn object(&self, out: &mut Vec<u8>, map: &Map<String, Value>, depth: usize) {
        out.push(b'{');
        for (key, value) in map {
            self.member(out, key, value, depth);
        }
        out.push(b'}');
    }
}

/// Appends a JSON string, cut to the size limit.
fn string(out: &mut Vec<u8>, s: &str) {
    if s.len() <= MAX_STRING {
        let _ = serde_json::to_writer(out, s);
        return;
    }
    let mut end = CUT_STRING;
    while !s.is_char_boundary(end) {
        end -= 1;
    }
    let _ = serde_json::to_writer(out, &format!("{}... [cut, {} bytes]", &s[..end], s.len()));
}

/// 32 hex characters: milliseconds since the epoch, then 80 random bits.
fn new_id(at: SystemTime) -> String {
    let ms = at.duration_since(UNIX_EPOCH).unwrap_or_default().as_millis() as u64;
    format!("{:012x}{:04x}{:016x}", ms & 0xffff_ffff_ffff, fastrand::u16(..), fastrand::u64(..))
}

/// RFC 3339 in UTC with microseconds.
pub fn rfc3339(at: SystemTime) -> String {
    let micros = match at.duration_since(UNIX_EPOCH) {
        Ok(d) => d.as_micros() as i64,
        Err(e) => -(e.duration().max(Duration::from_micros(1)).as_micros() as i64),
    };
    let (seconds, micros) = (micros.div_euclid(1_000_000), micros.rem_euclid(1_000_000));
    let (days, second) = (seconds.div_euclid(86_400), seconds.rem_euclid(86_400));
    // Howard Hinnant's days-to-civil algorithm, with years that start in March.
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z.rem_euclid(146_097);
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let day = doy - (153 * mp + 2) / 5 + 1;
    let month = if mp < 10 { mp + 3 } else { mp - 9 };
    let year = yoe + era * 400 + i64::from(month <= 2);
    format!("{year:04}-{month:02}-{day:02}T{:02}:{:02}:{:02}.{micros:06}Z", second / 3600, second / 60 % 60, second % 60)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn times() {
        let at = |s: u64, us: u64| rfc3339(UNIX_EPOCH + Duration::from_secs(s) + Duration::from_micros(us));
        assert_eq!(at(0, 0), "1970-01-01T00:00:00.000000Z");
        assert_eq!(at(951_782_400, 1), "2000-02-29T00:00:00.000001Z");
        assert_eq!(at(1_767_323_045, 678_000), "2026-01-02T03:04:05.678000Z");
        assert_eq!(at(4_107_542_399, 0), "2100-02-28T23:59:59.000000Z");
        assert_eq!(rfc3339(UNIX_EPOCH - Duration::from_secs(1)), "1969-12-31T23:59:59.000000Z");
    }

    #[test]
    fn ids_sort_by_time() {
        let a = new_id(UNIX_EPOCH + Duration::from_millis(1_000));
        let b = new_id(UNIX_EPOCH + Duration::from_millis(1_001));
        assert!(a < b && a.len() == 32);
    }
}
