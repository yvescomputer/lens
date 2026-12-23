---
title: Rust
description: Log from Rust directly or through the tracing crate.
order: 140
section: Send logs
---
One background thread, no async runtime needed, Rust 1.85 or newer.

```sh
cargo add lens-logs --git https://github.com/yvescomputer/lens
cargo add serde_json
export LENS_TOKEN=lens_...
```

```rust
use lens_logs::{error, Logger};
use serde_json::json;

fn main() {
    let log = Logger::builder().service("web").build();
    log.info("user signed in", json!({"user_id": 42}));
    if let Err(e) = std::fs::read("/missing") {
        log.error("cannot read", error(&e));
    }
    log.close(); // sends what is queued
}
```

## tracing

```sh
cargo add tracing tracing-subscriber
```

```rust
use tracing_subscriber::{filter::LevelFilter, prelude::*};

fn main() {
    let log = lens_logs::Logger::builder().service("web").build();
    tracing_subscriber::registry()
        .with(LevelFilter::INFO)
        .with(tracing_subscriber::fmt::layer())
        .with(log.layer())
        .init();

    let request = tracing::info_span!("request", request_id = "r1");
    request.in_scope(|| tracing::info!(user_id = 42, "user signed in"));
    log.close();
}
```

The filter applies to the console and to Lens. Without one, libraries such as HTTP clients print a lot at debug and trace.

Each event carries its own fields, those of the spans around it, its `target`, and `span`, the name of the innermost span. Spans themselves are not sent.

Loggers for the `log` crate, such as `env_logger`, must keep `ureq_proto` above trace. At trace it prints whole requests, with the token.

The global subscriber is never dropped. Call `log.close()` at the end of `main`, or the last second of logs is lost. Without a token the layer does nothing, so keep a console layer next to it.

`tracing` support is a default feature. For the direct API alone, add `--no-default-features`.

## Bound fields

```rust
use lens_logs::{Fields, Logger};
use std::time::SystemTime;

fn main() {
    let log = Logger::from_env();
    let db = log.with(Fields::new().set("component", "db")); // on every event of `db`
    db.warn("slow query", Fields::new().set("started_at", SystemTime::now()));
    log.close();
}
```

`Fields::serialize` takes any `serde::Serialize` value. Rust errors carry neither a type name nor a stack, so `error.type` is the first word of the error's `Debug` form.

## Settings

The builder has `token`, `dataset`, `url`, `service`, `env`, `level`, `redact`, `redact_keys`, `flush_interval`, `max_batch_events`, `max_queue`, `retry_base` and `close_timeout`. The environment variables and the delivery rules are the same for all [SDKs](/docs/sdks).

`flush` and `close` block. In async code, call them through `tokio::task::spawn_blocking` or after the runtime has ended.
