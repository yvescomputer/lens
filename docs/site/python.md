---
title: Python
description: One call sends the standard logging module to Lens. With FastAPI, Starlette and structlog support.
order: 120
section: Send logs
---
Python 3.10 or newer, no dependencies, typed.

```sh
pip install "lens-logs @ git+https://github.com/yvescomputer/lens#subdirectory=sdks/python"
export LENS_TOKEN=lens_...
```

```python
import logging
import lens_logs

lens_logs.configure(service="api")

logging.getLogger(__name__).info("user signed in", extra={"user_id": 42})
```

Every logger in the program now prints to stdout (readable on a terminal, one JSON object per line elsewhere) and goes to Lens. Everything in `extra` becomes a field, exceptions become `error.type`, `error.message` and `error.stack`, and each event carries `logger` and `source`, like `app.py:42`.

Without a token nothing is sent and no thread starts. The local output stays.

```python
lens_logs.configure(
    service="api",
    env="production",
    level="info",
    console="json",      # "json", "pretty", None, or "auto" (the default)
    redact=["ssn"],      # more keys to redact
)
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
    lens_logs.add_context(user_id=42)  # on every later event of this request
    return {"id": order_id}
```

Each request becomes one event with `method`, `path`, `route`, `http_status` and `duration_ms`. Everything logged while it runs has the same `trace_id` and `request_id`. An incoming `traceparent` header is continued, and so is `X-Trace-Id` when it is 32 lowercase hex digits. Other values are replaced. The response has `X-Trace-Id`. Send `lens_logs.traceparent()` as the `traceparent` header to the services you call. Query strings are left out, because they often hold secrets.

Start uvicorn with `--no-access-log`, or each request is logged twice.

## Without the logging module

```python
from lens_logs import Lens

log = Lens(service="worker")
log.info("job done", job="import", rows=1200)

try:
    risky()
except Exception as error:
    log.error("job failed", error)

db = log.child(component="db")
db.warn("slow query", duration_ms=1900)

with log.span("import", source="s3") as span:  # one event with kind "span" and its duration
    span.set(rows=1200)
```

## Context

Fields that follow the current task or thread, also across `await`:

```python
with lens_logs.bind(request_id="r1", tenant="acme"):
    log.info("inside")  # has request_id and tenant, also through logging
```

## structlog

```python
import structlog
from lens_logs import Lens
from lens_logs.structlog import LensProcessor

structlog.configure(processors=[
    structlog.contextvars.merge_contextvars,
    LensProcessor(Lens(service="api", console=None)),
    structlog.dev.ConsoleRenderer(),
])
```

Put the processor before the renderer. It sends a copy and passes the event on unchanged.

## Your own logging setup

`lens_logs.LensHandler` is a normal handler and `lens_logs.JsonFormatter` a normal formatter, so both work in `dictConfig`:

```python
logging.getLogger().addHandler(lens_logs.LensHandler(service="api"))
```

## Exit, forks and asyncio

- What is queued is sent at interpreter exit, for up to 5 seconds. A process killed by a signal it does not handle can lose the last second. uvicorn and gunicorn handle `SIGTERM`.
- Forking is safe, with gunicorn (also with `--preload`), `multiprocessing` and `os.fork()`.
- Log calls never wait for the network. `await log.aflush()` and `await log.aclose()` wait without blocking the event loop.
- On serverless platforms, call `log.flush()` before the function returns.

## Settings

Arguments: `token`, `dataset`, `url`, `service`, `env`, `level` (also `LENS_LEVEL`), `fields`, `redact`, `flush_interval`, `max_batch_events`, `max_queue` and `close_timeout`. The environment variables and the delivery rules are the same for all [SDKs](/docs/sdks).
