---
title: HTTP API
description: Authentication, conventions and every data route.
order: 500
section: Reference
---
The base address is `https://lens.yves.computer`. A machine-readable description is at [/openapi.json](https://lens.yves.computer/openapi.json).

## Authentication

Send an API token with every request:

```text
Authorization: Bearer lens_...
```

Create tokens in **Settings, API tokens** or with `lens token create`. A token has one or more scopes, can be limited to some datasets, and can expire.

| Scope | Allows |
|---|---|
| `ingest` | send events |
| `query` | read events, fields, patterns, traces, monitors, dashboards, saved queries and usage |
| `manage` | create, change and delete datasets, monitors, dashboards and saved queries. Monitors also need `query` |

A token never allows more than the role of the person who created it: members have `ingest` and `query`, admins and owners also `manage`. It stops working when that person leaves the organisation. Accounts, members, tokens and the audit log are out of reach for tokens.

## Conventions

- Requests and answers are JSON. Lists are `{"items": [...]}`.
- Times are RFC 3339 in UTC. Requests also accept `now`, `now-15m`, `now-6h`, `now-7d`. Without a range, Lens uses the last hour.
- Every answer has an `X-Request-Id`. Include it when you report a problem.
- `429` answers have `Retry-After` in seconds.

Errors have a fixed form. `position` is the byte offset in a query with a syntax error.

```json
{"error": {"code": "invalid_query", "message": "Unknown operator `wher`.", "hint": "Did you mean `where`?", "docs": "/docs/query-language", "position": 10}}
```

## Query

```sh
curl https://lens.yves.computer/v1/query \
  -H "Authorization: Bearer $LENS_TOKEN" -H "Content-Type: application/json" \
  -d '{"query":"['\''web'\''] | summarize count() by service","start":"now-6h"}'
```

| Field | Meaning |
|---|---|
| `query` | [LQL](/docs/query-language), required |
| `start`, `end` | time range, `end` is not included |
| `limit` | most rows, 1000 by default, up to 50000 |
| `format` | `json` (default) or `markdown` for a compact table |

```json
{
  "dataset": "web",
  "start": "2026-01-31T06:00:00Z",
  "end": "2026-01-31T12:00:00Z",
  "columns": [{"name": "service", "type": "string"}, {"name": "count_", "type": "long"}],
  "rows": [["checkout", 1204], ["search", 377]],
  "truncated": false,
  "stats": {"elapsed_ms": 12.4, "rows_scanned": 1581, "bytes_scanned": 48213, "segments": 3}
}
```

`truncated` is true when more rows matched than `limit` allowed.

## Routes

| Route | What it does |
|---|---|
| `POST /v1/ingest/{dataset}` | send events, see [HTTP](/docs/http) |
| `POST /v1/logs`, `POST /v1/traces` | [OTLP](/docs/opentelemetry) |
| `POST /v1/query` | run a query |
| `GET /v1/tail?dataset=&filter=` | new events as server-sent events |
| `POST /v1/patterns` | group messages into templates |
| `POST /v1/compare` | what is different against a baseline |
| `GET /v1/datasets`, `POST /v1/datasets` | list, create `{name, description?, retention_days?}` |
| `GET`, `PATCH /v1/datasets/{name}` | read, change |
| `DELETE /v1/datasets/{name}?confirm={name}` | delete with all events |
| `GET /v1/datasets/{name}/fields` | fields with types, counts and sample values |
| `GET /v1/datasets/{name}/events/{id}/surrounding?before=20&after=20` | events around one event |
| `GET /v1/datasets/{name}/traces/{trace_id}` | one trace in time order |
| `GET`, `POST /v1/saved`, `PATCH`, `DELETE /v1/saved/{id}` | saved queries |
| `GET`, `POST /v1/dashboards`, `GET`, `PATCH`, `DELETE /v1/dashboards/{id}` | [dashboards](/docs/dashboards) |
| `GET`, `POST /v1/monitors`, `GET`, `PATCH`, `DELETE /v1/monitors/{id}` | [monitors](/docs/monitors) |
| `GET /v1/monitors/{id}/history` | recent checks |
| `POST /v1/monitors/{id}/test` | run the check now. Tells nobody, unless you add `?notify=true` |
| `GET /v1/usage` | this month's ingest, stored bytes and limits |

## Tail

```sh
curl -N -G https://lens.yves.computer/v1/tail \
  -H "Authorization: Bearer $LENS_TOKEN" \
  --data-urlencode 'dataset=web' --data-urlencode 'filter=level == "error"'
```

Each event arrives as `event: log` with the event as JSON in `data`. A comment line comes every 15 seconds, so silence for longer means the connection is dead. If you read too slowly, events are skipped. Use a query to get all of them.

## Patterns and compare

```json
{"dataset": "web", "filter": "level == \"error\"", "start": "now-1h", "limit": 20}
```

`filter` is an LQL condition, the part after `where`. `/v1/compare` also takes `baseline_start` and `baseline_end`. Without them it compares with the equally long period just before.
