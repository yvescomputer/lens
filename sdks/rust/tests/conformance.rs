//! Runs `sdks/conformance/cases.json`.

mod common;

use std::error::Error;
use std::fmt;
use std::process::Command;
use std::thread::sleep;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use common::{dropped, Server};
use lens_logs::{error, Builder, Fields, Level, Logger};
use serde::{Serialize, Serializer};
use serde_json::{json, Map, Value};

fn cases() -> Value {
    let path = concat!(env!("CARGO_MANIFEST_DIR"), "/../conformance/cases.json");
    serde_json::from_str(&std::fs::read_to_string(path).unwrap()).unwrap()
}

fn list(v: &Value) -> &[Value] {
    v.as_array().map_or(&[], Vec::as_slice)
}

fn builder(url: &str, defaults: &Value, config: &Value) -> Builder {
    let mut all = defaults.as_object().unwrap().clone();
    all.extend(config.as_object().cloned().unwrap_or_default());
    let mut b = Logger::builder().url(url);
    for (key, v) in &all {
        let text = || v.as_str().unwrap();
        let ms = || Duration::from_millis(v.as_u64().unwrap());
        b = match key.as_str() {
            "token" => b.token(text()),
            "dataset" => b.dataset(text()),
            "service" => b.service(text()),
            "env" => b.env(text()),
            "level" => b.level(level(text())),
            "redact" if v == false => b.redact(false),
            "redact" => b.redact_keys(list(v).iter().map(|k| k.as_str().unwrap())),
            "flush_interval_ms" => b.flush_interval(ms()),
            "max_batch_events" => b.max_batch_events(v.as_u64().unwrap() as usize),
            "max_queue" => b.max_queue(v.as_u64().unwrap() as usize),
            "retry_base_ms" => b.retry_base(ms()),
            "close_timeout_ms" => b.close_timeout(ms()),
            _ => panic!("unknown config key {key}"),
        };
    }
    b
}

fn level(name: &str) -> Level {
    [Level::Trace, Level::Debug, Level::Info, Level::Warn, Level::Error, Level::Fatal].into_iter().find(|l| l.as_str() == name).unwrap()
}

#[derive(Debug)]
struct DemoError {
    message: String,
    cause: Option<Box<DemoError>>,
}

impl fmt::Display for DemoError {
    fn fmt(&self, f: &mut fmt::Formatter) -> fmt::Result {
        f.write_str(&self.message)
    }
}

impl Error for DemoError {
    fn source(&self) -> Option<&(dyn Error + 'static)> {
        self.cause.as_ref().map(|c| c.as_ref() as _)
    }
}

fn demo_error(v: &Value) -> DemoError {
    DemoError { message: v["message"].as_str().unwrap().into(), cause: v.get("cause").map(|c| Box::new(demo_error(c))) }
}

struct Throws;

impl Serialize for Throws {
    fn serialize<S: Serializer>(&self, _: S) -> Result<S::Ok, S::Error> {
        Err(serde::ser::Error::custom("no"))
    }
}

/// Values that JSON can hold, at any depth.
fn build(v: &Value) -> Value {
    let count = || v["count"].as_u64().unwrap() as usize;
    match v {
        Value::Array(items) => items.iter().map(build).collect(),
        Value::Object(map) => match v["$type"].as_str() {
            None => map.iter().map(|(k, v)| (k.clone(), build(v))).collect::<Map<_, _>>().into(),
            Some("repeat") => (v["value"].as_str().unwrap().repeat(count()) + v["suffix"].as_str().unwrap_or("")).into(),
            Some("list") => vec![build(&v["value"]); count()].into(),
            Some("nest") => {
                let leaf = v.get("leaf").cloned().unwrap_or(json!(1));
                (0..v["depth"].as_u64().unwrap()).fold(leaf, |inner, _| json!({"n": inner}))
            }
            Some(other) => panic!("unknown $type {other}"),
        },
        other => other.clone(),
    }
}

/// Top-level fields, where the SDK's own value types are used.
fn fields(v: &Value) -> Fields {
    if v["$type"] == "error" {
        return error(&demo_error(v));
    }
    let mut f = Fields::new();
    for (key, v) in v.as_object().into_iter().flatten() {
        f = match v["$type"].as_str() {
            Some("error") => {
                assert_eq!(key, "error");
                f.error(&demo_error(v))
            }
            Some("nan") => f.set(key, f64::NAN),
            Some("inf") => f.set(key, f64::INFINITY),
            Some("-inf") => f.set(key, f64::NEG_INFINITY),
            Some("date") => f.set(key, parse_time(v["value"].as_str().unwrap())),
            Some("bytes") => f.set(key, vec![0u8; v["size"].as_u64().unwrap() as usize]),
            Some("throws") => f.serialize(key, &Throws),
            _ => f.set(key, build(v)),
        };
    }
    f
}

fn parse_time(s: &str) -> SystemTime {
    assert!(s.ends_with('Z') && s.len() >= 24, "bad time {s}");
    let n = |range: std::ops::Range<usize>| s[range].parse::<u64>().unwrap();
    let leap = |y: u64| y % 4 == 0 && (y % 100 != 0 || y % 400 == 0);
    let mut days: u64 = (1970..n(0..4)).map(|y| if leap(y) { 366 } else { 365 }).sum();
    let february = if leap(n(0..4)) { 29 } else { 28 };
    days += [31, february, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31][..n(5..7) as usize - 1].iter().sum::<u64>() + n(8..10) - 1;
    UNIX_EPOCH + Duration::from_millis((days * 86_400 + n(11..13) * 3600 + n(14..16) * 60 + n(17..19)) * 1000 + n(20..23))
}

fn compare(path: &str, want: &Value, got: &Value) -> Result<(), String> {
    let fail = || Err(format!("{path}: want {want:.200}, got {got:.200}"));
    match (want, got) {
        (Value::Object(w), _) if w.contains_key("$match") => {
            let text = got.as_str().unwrap_or("");
            let ok = match w["$match"].as_str().unwrap() {
                "type_name" => {
                    let name = w["value"].as_str().unwrap();
                    text == name || text.strip_suffix(name).is_some_and(|p| p.ends_with(['.', ':', '\\', '/', '$']))
                }
                "stack" => !text.is_empty(),
                "time" => parse_time(text) == parse_time(w["value"].as_str().unwrap()),
                "number" => got.as_f64().is_some_and(|n| n >= w["min"].as_f64().unwrap() && n <= w["max"].as_f64().unwrap()),
                other => panic!("unknown $match {other}"),
            };
            if ok {
                Ok(())
            } else {
                fail()
            }
        }
        (Value::Object(w), Value::Object(g)) => {
            for (k, v) in w {
                match g.get(k) {
                    Some(found) => compare(&format!("{path}.{k}"), v, found)?,
                    None if v["$match"] == "stack" => {}
                    None => return Err(format!("{path}.{k} is missing")),
                }
            }
            g.keys().find(|k| !w.contains_key(*k)).map_or(Ok(()), |k| Err(format!("{path}.{k} is not expected")))
        }
        (Value::Array(w), Value::Array(g)) if w.len() == g.len() => {
            w.iter().zip(g).enumerate().try_for_each(|(i, (w, g))| compare(&format!("{path}[{i}]"), w, g))
        }
        (Value::Number(w), Value::Number(g)) if w.as_f64() == g.as_f64() => Ok(()),
        _ if want == got => Ok(()),
        _ => fail(),
    }
}

/// Checks and removes `_id` and `_time`.
fn strip(event: &Value) -> Value {
    let mut event = event.clone();
    let map = event.as_object_mut().unwrap();
    let id = map.remove("_id").unwrap();
    let id = id.as_str().unwrap();
    assert!((16..=64).contains(&id.len()) && id.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'_' || b == b'-'), "bad id {id}");
    let time = parse_time(map.remove("_time").unwrap().as_str().unwrap());
    assert!(SystemTime::now().duration_since(time).unwrap() < Duration::from_secs(60));
    event
}

#[test]
fn events() {
    let cases = cases();
    let mut failures = Vec::new();
    for case in list(&cases["events"]) {
        let name = case["name"].as_str().unwrap();
        let reason = list(&case["requires"]).iter().find_map(|r| match r.as_str().unwrap() {
            "context" => Some("Rust has no context-scoped values, tracing spans fill that role (tests/tracing.rs)"),
            "circular" => Some("field values are owned trees and cannot contain themselves"),
            "shared" => Some("field values are owned trees and cannot be shared"),
            "error_argument" | "error_cause" | "nonfinite" | "date" | "bytes" | "throws" => None,
            other => panic!("unknown feature {other}"),
        });
        if let Some(reason) = reason {
            println!("skipped: {name}: {reason}");
            continue;
        }
        let server = Server::start(vec![]);
        let root = builder(&server.url, &cases["defaults"], &case["config"]).build();
        for call in list(&case["calls"]) {
            let log = list(&call["with"]).iter().fold(root.clone(), |log, f| log.with(fields(f)));
            let message = call["message"].as_str().unwrap();
            let fields = fields(&call["fields"]);
            match call["level"].as_str().unwrap() {
                "trace" => log.trace(message, fields),
                "debug" => log.debug(message, fields),
                "info" => log.info(message, fields),
                "warn" => log.warn(message, fields),
                "error" => log.error(message, fields),
                "fatal" => log.fatal(message, fields),
                other => panic!("unknown level {other}"),
            }
        }
        root.flush();
        let got: Vec<_> = server.delivered().iter().map(strip).collect();
        let want = list(&case["expect"]);
        if got.len() != want.len() {
            failures.push(format!("{name}: want {} events, got {}", want.len(), got.len()));
        }
        for (want, got) in want.iter().zip(&got) {
            // Matchers are kept, `$type` values are built.
            let want: Map<_, _> = want
                .as_object()
                .unwrap()
                .iter()
                .map(|(k, v)| (k.clone(), if v["$type"].is_string() { build(v) } else { v.clone() }))
                .collect();
            failures.extend(compare("event", &want.into(), got).err().map(|e| format!("{name}: {e}")));
        }
    }
    assert!(failures.is_empty(), "{failures:#?}");
}

#[test]
fn redaction_keys() {
    let cases = cases();
    let server = Server::start(vec![]);
    let log = builder(&server.url, &json!({"token": "x"}), &Value::Null).build();
    let mut want = json!({"level": "info", "message": "keys"});
    let mut fields = Fields::new();
    for (kind, value) in [("redacted", json!("[redacted]")), ("kept", json!(1))] {
        for key in list(&cases["redaction_keys"][kind]) {
            fields = fields.set(key.as_str().unwrap(), 1);
            want[key.as_str().unwrap()] = value.clone();
        }
    }
    log.info("keys", fields);
    log.flush();
    assert_eq!(strip(&server.delivered()[0]), want);
}

/// Every case runs in a child process, so that its stderr can be read.
#[test]
fn transport() {
    let mut failures = Vec::new();
    for case in list(&cases()["transport"]) {
        let name = case["name"].as_str().unwrap();
        let out = Command::new(std::env::current_exe().unwrap())
            .args(["transport_case", "--exact", "--nocapture"])
            .env("LENS_CASE", name)
            .output()
            .unwrap();
        let stderr = String::from_utf8_lossy(&out.stderr);
        if !out.status.success() {
            failures.push(format!("{name}: {}{stderr}", String::from_utf8_lossy(&out.stdout)));
        }
        let warnings = stderr.lines().filter(|l| l.starts_with("lens:")).count();
        if case["expect"]["warnings"].as_u64().is_some_and(|n| n != warnings as u64) {
            failures.push(format!("{name}: {warnings} warnings: {stderr}"));
        }
        assert!(!stderr.contains("lens_test_token"));
    }
    assert!(failures.is_empty(), "{}", failures.join("\n"));
}

#[test]
fn transport_case() {
    let Ok(name) = std::env::var("LENS_CASE") else { return };
    let cases = cases();
    let case = list(&cases["transport"]).iter().find(|c| c["name"] == name.as_str()).unwrap();
    let server = Server::start(list(&case["server"]).to_vec());
    let log = builder(&server.url, &cases["defaults"], &case["config"]).build();
    let delivered = || server.delivered().into_iter().filter(|e| !dropped(e)).collect::<Vec<_>>();
    let mut next = 0;
    for step in list(&case["steps"]) {
        let start = Instant::now();
        for _ in 0..step["log"].as_u64().unwrap_or(0) {
            let mut fields = Fields::new().set("n", next);
            if let Some(size) = step["size"].as_u64() {
                fields = fields.set("pad", "a".repeat(size as usize));
            }
            log.info("m", fields);
            next += 1;
        }
        if step["flush"] == true {
            log.flush();
        }
        if step["close"] == true {
            log.close();
        }
        if let Some(n) = step["wait_delivered"].as_u64() {
            while (delivered().len() as u64) < n && start.elapsed() < Duration::from_secs(5) {
                sleep(Duration::from_millis(5));
            }
        }
        if let Some(limit) = step["within_ms"].as_u64() {
            assert!(start.elapsed() < Duration::from_millis(limit), "{step} took {:?}", start.elapsed());
        }
    }
    log.close();

    let requests = server.requests();
    let mut lost = 0;
    for e in server.delivered().iter().filter(|e| dropped(e)) {
        lost += e["dropped"].as_u64().unwrap();
        let e = strip(e);
        assert_eq!(
            e,
            json!({"level": "warn", "message": "lens.dropped", "dropped": e["dropped"], "service": "conformance", "env": "test"})
        );
    }
    assert_eq!(lost, case["expect"]["dropped"].as_u64().unwrap_or(0));
    for (key, v) in case["expect"].as_object().unwrap() {
        let n = v.as_u64().unwrap_or(0) as usize;
        match key.as_str() {
            "requests" => assert_eq!(requests.len(), n),
            "min_requests" => assert!(requests.len() >= n),
            "delivered" => {
                let got: Vec<_> = delivered().iter().map(|e| e["n"].as_u64().unwrap()).collect();
                assert_eq!(got, (v[0].as_u64().unwrap()..v[1].as_u64().unwrap()).collect::<Vec<_>>());
            }
            "max_batch_events" => assert!(requests.iter().all(|r| r.events.len() <= n)),
            "max_batch_bytes" => assert!(requests.iter().all(|r| r.bytes <= n)),
            "same_ids" => {
                let ids = |i: usize| requests[i].events.iter().map(|e| e["_id"].clone()).collect::<Vec<_>>();
                assert!((1..requests.len()).all(|i| ids(i) == ids(0)));
            }
            "min_gap_ms" => assert!(requests[1].at - requests[0].at >= Duration::from_millis(n as u64)),
            "headers" => {
                let r = &requests[0];
                assert_eq!(r.line, "POST /v1/ingest/app HTTP/1.1");
                assert_eq!(r.header("Authorization"), "Bearer lens_test_token");
                assert_eq!(r.header("Content-Type"), "application/x-ndjson");
                assert_eq!(r.header("Content-Encoding"), "gzip");
                assert_eq!(r.header("User-Agent"), concat!("lens-rust/", env!("CARGO_PKG_VERSION")));
            }
            "dropped" | "warnings" => {} // checked above and in the parent process
            other => panic!("unknown expectation {other}"),
        }
    }
}
