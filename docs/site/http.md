---
title: HTTP
description: Send JSON from anything that can make a request. Field mapping, compression, limits and retries.
order: 100
section: Send logs
---
```sh
curl https://lens.yves.computer/v1/ingest/web \
  -H "Authorization: Bearer $LENS_TOKEN" \
  -H "Content-Type: application/json" \
  -d '[{"level":"info","message":"user signed in","user_id":42},
       {"level":"warn","message":"slow query","duration_ms":1840,"db":{"table":"orders"}}]'
```

The token needs the `ingest` scope. `web` is the dataset, created on first use unless the token is limited to certain datasets.

The body is one of:

- a JSON object
- a JSON array of objects
- one object per line (NDJSON)

Compress it with `Content-Encoding: gzip` or `zstd`. Lens looks at the body, so the `Content-Type` does not matter.

## Answer

```json
{"ingested": 1, "failed": 1, "failures": [{"index": 1, "error": "not a JSON object"}]}
```

Lens answers after the events are written and synced to disk. A bad event does not stop the good ones. `failures` lists at most 100.

## Special fields

Everything you send is kept and searchable. These keys fill the built-in columns. The first match wins and moves out of the other attributes.

| Column | Taken from | Notes |
|---|---|---|
| `_time` | `_time`, `timestamp`, `time`, `ts`, `@timestamp` | RFC 3339, or a Unix time in s, ms, us or ns. Missing, or more than an hour in the future: the time of arrival |
| `level` | `level`, `severity`, `severityText`, `lvl`, `log.level` | becomes `trace`, `debug`, `info`, `warn`, `error` or `fatal`. Common names like `warning` and `critical`, and pino numbers like `50`, are understood |
| `message` | `message`, `msg`, `body`, `event` | |
| `service` | `service`, `service.name`, `service_name`, else `logger` | |
| `trace_id` | `trace_id`, `traceId`, `trace.id` | |
| `span_id` | `span_id`, `spanId`, `span.id` | |
| `_id` | `_id` | 8 to 64 letters, digits, `-` or `_`. Otherwise Lens makes one |

Nested objects stay nested. Search `{"http":{"status":500}}` as `http.status`.

## Limits

- 10 MB per request compressed, 50 MB uncompressed, 100,000 events
- 1 MB per event, 10 levels of nesting. Deeper parts are kept as JSON text
- strings over 64 KB are cut and marked
- events older than the dataset's retention are rejected

500 events or 1 MB per request is a good size.

## Errors and retries

```json
{"error": {"code": "invalid_json", "message": "...", "hint": "..."}}
```

| Status | Meaning | Retry |
|---|---|---|
| 400, 413, 415 | the body is wrong, too large, or in an unknown encoding | no |
| 401 | the token is missing, wrong, revoked or expired | no |
| 403 | the token lacks the scope or the dataset, or the monthly quota is used up (`quota_exceeded`) | no |
| 429 | too many requests | after `Retry-After` seconds |
| 507 | the server's disk limit is reached | no |
| 5xx, network errors | trouble on the way or on the server | yes, with growing pauses |

Lens does not remove duplicates. If a connection breaks after the events were stored, a retry stores them again. Send your own `_id` to be able to tell them apart.

## From a browser

The ingest routes accept requests from any website, so a page can send its own logs. A token in a web page is public: use one with only the `ingest` scope, limited to one dataset. The [JavaScript SDK](/docs/javascript) has an entry point for browsers.
