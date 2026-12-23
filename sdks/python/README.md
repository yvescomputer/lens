# lens-logs

Structured logging from Python to [Lens](https://github.com/yvescomputer/lens). It plugs into the standard `logging` module,
structlog, FastAPI and Starlette. Python 3.10 or later, no dependencies, typed.

## Start

```sh
pip install "lens-logs @ git+https://github.com/yvescomputer/lens#subdirectory=sdks/python"
export LENS_TOKEN=lens_...   # an API token with the ingest scope
```

```python
import logging
import lens_logs

lens_logs.configure(service="api")

logging.getLogger(__name__).info("user signed in", extra={"user_id": 42})
```

That one call replaces a custom logging module. Every logger in the program now prints to stdout (readable on a terminal,
one JSON object per line elsewhere) and goes to Lens. Everything in `extra` becomes a field, exceptions become
`error: {type, message, stack, cause}`, and each event carries `logger` and `source` (`file.py:42`).

Without a token nothing is sent and no thread starts. Local output stays.

```python
lens_logs.configure(
    service="api",
    env="production",
    level="info",
    console="json",  # "json", "pretty", None, or "auto" (the default)
    redact=["ssn"],  # more keys to redact
)
```

## The direct API

`configure()` returns a `Lens`. You can also make one yourself.

```python
from lens_logs import Lens

log = Lens(service="worker")

log.info("job done", {"job": "import", "rows": 1200})
log.info("job done", job="import", rows=1200)  # the same

try:
    risky()
except Exception as error:
    log.error("job failed", error)  # or log.exception("job failed")

db = log.child(component="db")
db.warn("slow query", duration_ms=1900)

with log.span("import", source="s3") as span:  # one event with kind "span" and its duration
    span.set(rows=1200)
```

Levels: `trace debug info warn error fatal`. `fatal` only logs, it does not end the program.
A `Lens()` you make yourself prints events only when there is no token. Pass `console="json"` to always print.

## Context

Fields that follow the current task or thread, across `await`:

```python
with lens_logs.bind(request_id="r1", tenant="acme"):
    log.info("inside")  # has request_id and tenant, also through logging

lens_logs.bind(job="nightly")  # without `with`: until the task or thread ends
lens_logs.unbind("job")
lens_logs.add_context(user_id=42)  # adds to the scope that is already open
```

## FastAPI and Starlette

```python
import lens_logs
from fastapi import FastAPI
from lens_logs.asgi import LensMiddleware

lens_logs.configure(service="api")
app = FastAPI()
app.add_middleware(LensMiddleware, skip=["/health"])


@app.get("/orders/{order_id}")
def order(order_id: int):
    lens_logs.add_context(user_id=42)  # lands on every later event of this request
    ...
```

Each request becomes one event of kind `span` with `method`, `path`, `route`, `http_status` and `duration_ms`. Every event logged while it runs has
the same `trace_id` and `request_id`. The trace continues from an incoming `traceparent` header, or from `X-Trace-Id` when that is
32 lowercase hex digits (other values are replaced). The response
has `X-Trace-Id`. Send `lens_logs.traceparent()` as the `traceparent` header to continue it in the next service.
Query strings are not logged, because they often hold secrets.

Start uvicorn with `--no-access-log`, or each request is logged twice.

## structlog

```python
import structlog
from lens_logs import Lens
from lens_logs.structlog import LensProcessor

structlog.configure(
    processors=[
        structlog.contextvars.merge_contextvars,
        LensProcessor(Lens(service="api", console=None)),
        structlog.dev.ConsoleRenderer(),
    ]
)
```

The processor sends a copy and passes the event on unchanged. Put it before the renderer.
Without an argument it uses the client from `configure()`.

## With your own logging setup

`LensHandler` is a normal handler, `JsonFormatter` a normal formatter:

```python
logging.getLogger().addHandler(lens_logs.LensHandler(service="api"))
```

```python
logging.config.dictConfig(
    {
        "version": 1,
        "formatters": {"json": {"()": "lens_logs.JsonFormatter", "service": "api"}},
        "handlers": {
            "console": {"class": "logging.StreamHandler", "formatter": "json"},
            "lens": {"class": "lens_logs.LensHandler", "service": "api"},
        },
        "root": {"level": "INFO", "handlers": ["console", "lens"]},
    }
)
```

## Delivery

Log calls append to a queue in memory and return. One daemon thread sends batches every second, at 500 events or at 1 MB,
gzipped, over one kept-alive connection. Network errors, 429 and 5xx are retried up to 5 times. The queue holds 10,000 events
or 64 MB. When it is full the oldest event goes, and the next batch carries a `lens.dropped` warning with the count.

- **Exit.** What is queued is sent at interpreter exit, for up to 5 seconds.
- **Signals.** Python runs no exit code when a signal kills it, and the last second of logs is lost. uvicorn ends that way after a
  clean shutdown, so `LensMiddleware` flushes when the server shuts down. gunicorn's own workers exit normally. In your own long-running
  scripts, turn `SIGTERM` into an exit: `signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))`.
- **Fork.** Safe with gunicorn (also with `--preload`), `multiprocessing` and `os.fork()`. The child starts with an empty queue
  and its own thread, so nothing is sent twice.
- **asyncio.** Log calls never wait for the network. `await log.aflush()` and `await log.aclose()` wait without blocking the loop.
- **Serverless.** Call `log.flush()` before the function returns, because the host may freeze the background thread.
- **Proxies.** `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY` are respected for `http://` proxies.

Nothing here raises into your program. Problems with delivery go to stderr once, on a line that starts with `lens:`.

## Redaction

Values under keys that contain `password`, `passwd`, `secret`, `token`, `authorization`, `cookie`, `api_key`, `private_key` or
`credit_card` are replaced by `[redacted]`, in any case and at any depth. Counters such as `input_tokens` and `max_tokens` stay.
`redact=["ssn"]` adds keys, `redact=False` turns it off. Message text is not searched, so keep secrets out of it.

Values: dataclasses and pydantic models become objects, dates RFC 3339 in UTC, `timedelta` seconds, `Decimal`, `UUID` and paths strings, bytes only
their size. Dataclass fields with `repr=False` are left out. Everything else is logged as `str(value)`.
Strings over 64 KB are cut, objects are recorded to a depth of 10, and one event reads at most 50,000 values.

## Settings

| Argument | Environment | Default |
|---|---|---|
| `token` | `LENS_TOKEN` | none, nothing is sent |
| `dataset` | `LENS_DATASET` | `default` |
| `url` | `LENS_URL` | `https://lens.yves.computer` |
| `service` | `LENS_SERVICE` | |
| `env` | `LENS_ENV` | |
| `level` | `LENS_LEVEL` | `trace`, in `configure()` `info` |
| `fields` | | fields for every event, for example the release |
| `flush_interval` | | `1.0` seconds |
| `max_batch_events` | | `500` |
| `max_queue` | | `10000` events |
| `close_timeout` | | `5.0` seconds |

## Development

```sh
uv sync
uv run pytest
uv run mypy && uv run ruff check
uv run python tests/load.py    # 100,000 events against a local server
```

MIT licensed.
