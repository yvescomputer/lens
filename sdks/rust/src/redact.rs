use std::collections::HashSet;
use std::sync::Arc;

const SECRETS: [&str; 15] = [
    "password",
    "passwd",
    "secret",
    "token",
    "authorization",
    "cookie",
    "apikey",
    "api-key",
    "api_key",
    "privatekey",
    "private-key",
    "private_key",
    "creditcard",
    "credit-card",
    "credit_card",
];
const COUNTERS: [&str; 4] = ["count", "usage", "limit", "budget"];

#[derive(PartialEq)]
pub enum Verdict {
    Keep,
    Redact,
    /// Looks like a secret but counts something, such as `max_tokens`.
    Counter,
}

#[derive(Clone)]
pub struct Redactor {
    extra: Arc<HashSet<String>>,
}

impl Redactor {
    pub fn new(keys: &[String]) -> Self {
        Redactor { extra: Arc::new(keys.iter().map(|k| k.to_lowercase()).collect()) }
    }

    pub fn check(&self, key: &str) -> Verdict {
        let key = key.to_lowercase();
        if self.extra.contains(&key) {
            Verdict::Redact
        } else if !is_secret(&key) {
            Verdict::Keep
        } else if is_secret(&without_counters(&key)) {
            Verdict::Redact
        } else {
            Verdict::Counter
        }
    }
}

fn is_secret(key: &str) -> bool {
    SECRETS.iter().any(|s| key.contains(s))
}

/// Removes every match of `tokens|token[-_]?(count|usage|limit|budget)`.
fn without_counters(key: &str) -> String {
    let mut out = String::new();
    let mut rest = key;
    while let Some(at) = rest.find("token") {
        let after = &rest[at + 5..];
        let word = after.strip_prefix(['-', '_']).unwrap_or(after);
        out.push_str(&rest[..at]);
        rest = if let Some(tail) = after.strip_prefix('s') {
            tail
        } else if let Some(tail) = COUNTERS.iter().find_map(|c| word.strip_prefix(c)) {
            tail
        } else {
            out.push_str("token");
            after
        };
    }
    out + rest
}

/// Whether the encoded value of a counter key is safe to send: anything but lists and text that is not a number.
pub fn counter_allows(json: &[u8]) -> bool {
    match json {
        [b'[', ..] => false,
        [b'"', text @ .., b'"'] => {
            let digits = |s: &[u8]| !s.is_empty() && s.iter().all(u8::is_ascii_digit);
            match text.iter().position(|c| *c == b'.') {
                Some(dot) => digits(&text[..dot]) && digits(&text[dot + 1..]),
                None => digits(text),
            }
        }
        _ => true,
    }
}
