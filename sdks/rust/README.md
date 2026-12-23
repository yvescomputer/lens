# lens-logs

Send structured logs to [Lens](https://github.com/yvescomputer/lens), directly or from [`tracing`](https://docs.rs/tracing).
One background thread, no async runtime needed, no unsafe code. Rust 1.85 or later.

## Start

```sh
cargo add lens-logs --git https://github.com/yvescomputer/lens
cargo add serde_json
export LENS_TOKEN=lens_...   # an API token with the ingest scope
```

```rust,no_run
use lens_logs::{error, Logger};
use serde_json::json;

let log = Logger::builder().service("web").build();
log.info("user signed in", json!({"user_id": 42}));
if let Err(e) = std::fs::read("/missing") {
    log.error("cannot read", error(&e));
}
log.close(); // sends what is queued
```

Without a token, events are printed to stderr and nothing is sent. `fatal` only logs, it does not end the program.

## With tracing

```sh
cargo add tracing tracing-subscriber
```

```rust,no_run
use tracing_subscriber::{filter::LevelFilter, prelude::*};

let log = lens_logs::Logger::builder().service("web").build();
tracing_subscriber::registry()
    .with(LevelFilter::INFO)
    .with(tracing_subscriber::fmt::layer())
    .with(log.layer())
    .init();

let request = tracing::info_span!("request", request_id = "r1");
request.in_scope(|| tracing::info!(user_id = 42, "user signed in"));
log.close();
```

The filter applies to the console and to Lens. Without one, libraries such as HTTP clients print a lot at debug and trace.

Each event carries its own fields, those of the spans around it, `target`, and `span`, the name of the innermost span.
Spans themselves are not sent. Without a token the layer does nothing, so keep a console layer next to it.
To choose what is sent, use `.level(Level::Info)` on the builder or `log.layer().with_filter(..)`.

The global subscriber is never dropped. Call `log.close()` at the end of `main`, or the last second of logs is lost.

`tracing` is a default feature. For the direct API alone, add `--no-default-features`.

## Fields

`json!({..})` covers most calls. `Fields` adds what JSON has no type for:

```rust,no_run
use lens_logs::{Fields, Logger};
use std::time::SystemTime;

let log = Logger::from_env();
let db = log.with(Fields::new().set("component", "db")); // on every event of `db`
db.warn("slow query", Fields::new().set("started_at", SystemTime::now()).set("ratio", f64::NAN));
```

`Fields::serialize` takes any `serde::Serialize` value and `Fields::error` an error with its sources. Rust errors do not
carry their type name, so `type` is the first word of the error's `Debug` form, and there is no stack.

## Settings

| Builder | Environment | Default |
|---|---|---|
| `token` | `LENS_TOKEN` | none, print to stderr |
| `dataset` | `LENS_DATASET` | `default` |
| `url` | `LENS_URL` | `https://lens.yves.computer` |
| `service` | `LENS_SERVICE` | |
| `env` | `LENS_ENV` | |
| `level` | | `Level::Trace` |
| `redact`, `redact_keys` | | redaction on |
| `flush_interval`, `max_batch_events`, `max_queue` | | 1 s, 500, 10,000 |
| `retry_base`, `close_timeout` | | 500 ms, 5 s |

## What to expect

- Logging encodes the event and returns. The background thread sends gzipped batches.
- Network errors, 408, 429 and 5xx are retried up to 5 times. Another 4xx drops the batch and prints one `lens:` warning to stderr.
- When 10,000 events or 64 MB wait, the oldest are dropped. The next batch reports how many, as a `lens.dropped` event.
- Values of keys such as `password`, `token`, `authorization`, `cookie` and `api_key` become `[redacted]`, at any depth.
  Counters such as `input_tokens` stay. Text inside messages and values is not searched, and neither is a `?debug` value.
- Strings over 64 KB are cut, objects deeper than 10 levels too. An event over 1 MB keeps only its core fields.
- Loggers for the `log` crate, such as `env_logger`, must keep `ureq_proto` above trace. At trace it prints whole requests, with the token.
- `log.flush()` and `log.close()` block. In async code, call them through `tokio::task::spawn_blocking` or after the runtime ends.

## Development

```sh
cargo test
```

The tests run the cases in [`sdks/conformance`](https://github.com/yvescomputer/lens/tree/main/sdks/conformance).
