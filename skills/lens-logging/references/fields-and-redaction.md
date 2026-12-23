# Wide Events, Fields and Redaction

## Built-in columns

Lens promotes these keys to core columns on ingest (first match wins):

| Column | Accepted input keys | Notes |
|---|---|---|
| `_time` | `_time`, `timestamp`, `time`, `ts`, `@timestamp` | RFC 3339 or Unix s/ms/us/ns; missing defaults to arrival time |
| `level` | `level`, `severity`, `severityText`, `lvl`, `log.level` | Normalized to `trace`, `debug`, `info`, `warn`, `error`, `fatal` |
| `message` | `message`, `msg`, `body`, `event` | Keep constant for grouping |
| `service` | `service`, `service.name`, `service_name`, else `logger` | One stable name per deployable service |
| `trace_id` | `trace_id`, `traceId`, `trace.id` | 32 lowercase hex chars for W3C `traceparent` |
| `span_id` | `span_id`, `spanId`, `span.id` | 16 lowercase hex chars |
| `_id` | `_id` | 8 to 64 letters, digits, `-` or `_`; generated if omitted |

Everything else is stored as attributes and queried by dot path (`http.status`, `db.table`).

## One wide event per request or job

Instead of scattering 15 fragmented debug lines per request, bind context as the request progresses and emit one rich summary event at completion (plus structured error events on failures).

Recommended fields on every request or job event:

| Category | Fields | Why |
|---|---|---|
| Identity and release | `service`, `env`, `version` (or `release`), `host` (or `region`) | Lets `compare_periods` isolate regressions to a deploy, host or region |
| Request / job | `method`, `path` (no query string), `route`, `http_status` (or `http.status`), `job`, `queue` | Group errors and latency by route template instead of raw IDs |
| Timing and volume | `duration_ms`, `bytes`, `rows`, `attempts` | Drives `percentile(duration_ms, 95)` and retry analysis |
| Actor / tenant | `user_id`, `org_id` (or `tenant_id`), `plan` | Measures blast radius with `dcount(user_id)` without storing PII |
| Correlation | `trace_id`, `span_id`, `request_id` | Enables `get_trace` across services and `X-Trace-Id` support lookups |
| Errors | `error.type`, `error.message`, `error.stack`, `error.cause` | Extracted automatically when you pass an error object |

Keep field names consistent across services and never log the same key as a string in one place and a nested object in another.

## Trace propagation

- Read incoming W3C `traceparent` (`00-<trace_id>-<span_id>-<flags>`) at the edge. Built-in Lens middleware (`withLens`, `LensMiddleware`, `log.Middleware`, `LensLogs::Middleware`) does this automatically.
- Forward `traceparent` on outbound HTTP/RPC calls so `get_trace` stitches caller and callee events together.
- Include `trace_id` (or `request_id`) in error responses (`X-Trace-Id`) so users and support tickets point straight to the trace.

## Redaction and privacy

All Lens SDKs automatically replace values under secret-looking keys (at any nesting depth, case-insensitive) with `[redacted]`:

- Default redacted key patterns: `password`, `passwd`, `secret`, `token`, `authorization`, `cookie`, `api_key` / `api-key`, `private_key` / `private-key`, `credit_card` / `credit-card` (and keys containing them).
- Numeric counter keys such as `tokens_used`, `input_tokens`, `max_tokens`, `token_count`, `token_usage`, `token_limit`, `token_budget` are kept when their values are numbers.
- Add domain-specific keys via each SDK's `redact` / `RedactKeys` option (for example `ssn`, `iban`, `session_id`).

What built-in redaction does **not** catch:

- Secrets interpolated into `message` strings (for example `"failed for bearer " + tok`).
- Secrets inside URL query strings (`?token=...`, `?code=...`). Strip query strings before logging paths.
- Personal data under neutral key names (`email`, `phone`, `address`, `ip`, `body`). Log opaque IDs (`user_id`, `org_id`) instead, and never log raw request/response bodies.

## Payload limits

Keep events compact so nothing is silently truncated or rejected:

- Single string value: truncated at 64 KB.
- Object nesting: max 10 levels deep.
- Single event: max 1 MB (SDKs drop attributes to core fields if exceeded; HTTP API rejects).
- SDK queue: max 10,000 events (oldest dropped and reported as `lens.dropped`).
