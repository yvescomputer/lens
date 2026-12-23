//! The tracing layer and what the conformance cases do not cover.

mod common;

use std::process::Command;
use std::thread;

use common::Server;
use lens_logs::{Fields, Level, Logger};
use serde_json::{json, Value};
use tracing::{debug, error, info, info_span, warn, Span};
use tracing_subscriber::prelude::*;

fn strip(mut event: Value) -> Value {
    for key in ["_id", "_time"] {
        assert!(event.as_object_mut().unwrap().remove(key).is_some());
    }
    event
}

#[test]
fn layer() {
    let server = Server::start(vec![]);
    let log = Logger::builder().url(&server.url).token("x").service("web").level(Level::Info).build();
    let subscriber = tracing_subscriber::registry().with(log.with(json!({"bound": 1})).layer());
    tracing::subscriber::with_default(subscriber, || {
        let request = info_span!("request", request_id = "r1", user = tracing::field::Empty, a = 1);
        let _request = request.enter();
        Span::current().record("user", 7);
        info_span!("db", a = 2, password = "x").in_scope(|| {
            let e = std::io::Error::other("boom");
            error!(error = &e as &dyn std::error::Error, http.status = 500, big = u128::MAX, "failed {}", 1);
        });
        debug!("hidden");
        info!(ratio = f64::INFINITY, ok = true, list = ?[1, 2]);
        warn!("last");
    });
    log.flush();
    let events: Vec<_> = server.delivered().into_iter().map(strip).collect();
    assert_eq!(
        events[0],
        json!({
            "level": "error", "message": "failed 1", "service": "web", "bound": 1, "target": "tracing", "span": "db",
            "request_id": "r1", "user": 7, "a": 2, "password": "[redacted]", "http.status": 500, "big": u128::MAX.to_string(),
            "error": {"type": "Custom", "message": "boom"},
        })
    );
    assert_eq!(events[1]["ratio"], "Infinity");
    assert_eq!(events[1]["list"], "[1, 2]");
    assert_eq!(events[1]["message"], "");
    assert_eq!(events.len(), 3);
}

#[test]
fn field_values() {
    let server = Server::start(vec![]);
    let log = Logger::builder().url(&server.url).token("x").build();
    log.info(
        "values",
        Fields::new()
            .set("f32", 0.1f32)
            .set("none", None::<i32>)
            .set("some", Some("x"))
            .set("list", vec!["a", "b"])
            .set("nested", Fields::new().set("token", "x"))
            .set("i128", -5i128),
    );
    log.info("plain", json!([1, 2]));
    log.flush();
    let events: Vec<_> = server.delivered().into_iter().map(strip).collect();
    assert_eq!(
        events[0],
        json!({"level": "info", "message": "values", "f32": 0.1, "none": null, "some": "x", "list": ["a", "b"], "nested": {"token": "[redacted]"}, "i128": -5})
    );
    assert_eq!(events[1], json!({"level": "info", "message": "plain", "value": [1, 2]}));
}

#[test]
fn dropping_the_last_clone_delivers() {
    let server = Server::start(vec![]);
    let log = Logger::builder().url(&server.url).token("x").build();
    let clone = log.with(json!({"a": 1}));
    drop(log);
    clone.info("x", ());
    drop(clone);
    assert_eq!(server.delivered().len(), 1);
}

#[test]
fn many_threads() {
    let server = Server::start(vec![]);
    let log = Logger::builder().url(&server.url).token("x").build();
    thread::scope(|s| {
        for t in 0..8 {
            let log = log.with(json!({"t": t}));
            s.spawn(move || {
                for i in 0..500 {
                    log.info("x", json!({"i": i}));
                    if i % 100 == 0 {
                        log.flush();
                    }
                }
            });
        }
    });
    log.flush();
    let mut ids: Vec<_> = server.delivered().iter().map(|e| e["_id"].to_string()).collect();
    ids.sort();
    ids.dedup();
    assert_eq!(ids.len(), 4000);
}

#[test]
fn redirects_are_not_followed() {
    let target = Server::start(vec![]);
    let server = Server::start(vec![json!({"status": 307, "headers": {"Location": target.url}})]);
    let log = Logger::builder().url(&server.url).token("x").build();
    log.info("x", ());
    log.close();
    assert_eq!((server.requests().len(), target.requests().len()), (1, 0));
}

#[test]
fn console_and_environment() {
    // Runs itself again, to read stderr and to set environment variables without affecting other tests.
    if std::env::var("LENS_CHILD").is_ok() {
        let log = Logger::from_env();
        log.warn("careful", json!({"password": "x", "n": 1}));
        log.close();
        return;
    }
    let child = |vars: &[(&str, &str)]| {
        let mut c = Command::new(std::env::current_exe().unwrap());
        c.args(["console_and_environment", "--exact", "--nocapture"]).env("LENS_CHILD", "1").envs(vars.iter().copied());
        String::from_utf8(c.output().unwrap().stderr).unwrap()
    };
    let stderr = child(&[("LENS_SERVICE", "web")]);
    assert!(stderr.contains(r#" WARN  careful {"n":1,"password":"[redacted]","service":"web"}"#), "{stderr}");

    let server = Server::start(vec![]);
    let url = format!("{}/", server.url);
    child(&[("LENS_TOKEN", "lens_env"), ("LENS_DATASET", "from-env"), ("LENS_URL", &url), ("LENS_ENV", "prod")]);
    let r = &server.requests()[0];
    assert_eq!((r.line.as_str(), r.header("Authorization")), ("POST /v1/ingest/from-env HTTP/1.1", "Bearer lens_env"));
    assert_eq!(r.events[0]["env"], "prod");
}

#[test]
fn the_http_client_does_not_log_the_token() {
    // Runs itself again, because the subscriber is global.
    if let Ok(url) = std::env::var("LENS_CHILD_URL") {
        let log = Logger::builder().url(&url).token("lens_secret").build();
        tracing_subscriber::registry().with(tracing_subscriber::fmt::layer()).with(log.layer()).init();
        info!("hello");
        log.close();
        return;
    }
    let server = Server::start(vec![]);
    let mut child = Command::new(std::env::current_exe().unwrap());
    child.args(["the_http_client_does_not_log_the_token", "--exact", "--nocapture"]).env("LENS_CHILD_URL", &server.url);
    let stdout = String::from_utf8(child.output().unwrap().stdout).unwrap();
    assert!(stdout.contains("hello"), "{stdout}");
    assert!(!stdout.contains("ureq"), "{stdout}");
    assert_eq!(server.delivered().len(), 1);
}
