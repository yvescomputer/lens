---
title: Migrating from Axiom
description: Point existing Axiom clients at Lens, move queries over, and see what has no equivalent.
order: 230
section: Send logs
---
Lens was built as an open source replacement for the parts of Axiom that most applications use. You can move step by step: send to both for a while, compare, then drop one.

## Sending

Change the address and the token. Lens accepts Axiom's ingest path and its dataset header.

| Axiom | Lens |
|---|---|
| `https://api.axiom.co/v1/datasets/<name>/ingest` | `https://lens.yves.computer/v1/datasets/<name>/ingest` |
| OTLP with `X-Axiom-Dataset` | same paths, same header |
| token `xaat-...` | token `lens_...` |

With `@axiomhq/js` only the options change:

```js
const axiom = new Axiom({ token: process.env.LENS_TOKEN, url: 'https://lens.yves.computer' })
```

New code is better off with a [Lens SDK](/docs/javascript), which adds redaction, error objects and context.

CSV bodies and the query parameters `timestamp-field` and `timestamp-format` are not supported. Send JSON with one of the [known time fields](/docs/http).

## Queries

LQL has the same shape as APL, so most queries work unchanged:

```lql
['web']
| where ['http.status'] >= 500
| summarize errors = count() by bin(_time, 5m), service
| sort by errors desc
```

What to check:

- The timestamp is `_time` in both.
- Lens keeps JSON nested, and you write paths: `http.status`. A key that itself contains a dot is found by the same path.
- There is no `join`, `union`, `lookup`, `make-series`, `externaldata` or `let`.
- Aggregates and functions that Lens has are listed in the [query language](/docs/query-language). An unknown name gives an error with a suggestion.
- The query endpoint is `POST /v1/query` with its own answer format. Axiom's `/v1/datasets/_apl` is not emulated, so Grafana's Axiom plugin does not work.

## Concepts

| Axiom | Lens |
|---|---|
| Dataset | Dataset |
| Field `attributes.custom.x` in traces | the attribute's own name |
| Monitor with a threshold | [Monitor](/docs/monitors) with email and webhook |
| Dashboard | [Dashboard](/docs/dashboards) |
| Axiom MCP server | [Lens MCP server](/docs/agents) |
| `axiom` CLI | [`lens` CLI](/docs/cli) |

## What Lens does not have

- Metrics as their own data type
- Match and anomaly monitors, and notifiers for services such as PagerDuty
- Virtual fields, flows, SSO, SCIM and custom roles
- Replication, several regions and an uptime guarantee: Lens runs on one machine
- A free quota as large as Axiom's. The hosted Lens takes [5 GB a month](/docs/limits), your own server as much as its disk holds

If you need those, stay with Axiom.

## Moving old data

Export from Axiom as NDJSON and send it with the CLI:

```sh
lens ingest web export.ndjson
```

Events older than the dataset's retention are rejected, so raise it first in **Datasets**. How far you can raise it depends on the [limits](/docs/limits) of your account.
