---
title: Monitors
description: Run a query on a schedule and get an email or a webhook when its value crosses a threshold.
order: 400
section: Watch
---
A monitor runs an LQL query every few minutes over a sliding window and compares the result with a threshold.

```sh
lens monitors create --name "Checkout errors" --when '> 10' --window 5m --interval 1m \
  --query "['web'] | where service == 'checkout' and level == 'error' | count" \
  --email oncall@example.com
```

You can also create one in the web app, where a chart shows what the past day would have looked like, over [HTTP](/docs/api), or let an [agent](/docs/agents) do it.

## Which value is compared

- With an aggregation, like `count` or `summarize percentile(duration_ms, 95)`: the first number in the last row.
- Without one, like `['web'] | where level == "fatal"`: the number of events found.
- No rows from an aggregation with `by`: 0.
- No number, for example the average of nothing: no value, and the state is `ok`.

If you group with `by`, add `| sort by ... | take 1` so that the last row is the one you mean.

## Settings

| Setting | Values | Default |
|---|---|---|
| window | 1m to 30d, how far each check looks back | 5m |
| interval | 1m to 1d, time between checks | 1m |
| op | `>` `>=` `<` `<=` `==` | `>` |
| emails | up to 10 addresses, only verified members of the organisation. `me` stands for the person behind the token | none |
| webhook | one public `https` address | none |
| repeat | notify again every 24 hours while it keeps firing | off |

To notice when something stopped, count events and use `== 0`:

```lql
['web'] | where service == "billing" and message has "invoice run finished" | count
```

## States

| State | Meaning |
|---|---|
| `pending` | not checked yet |
| `ok` | the condition is not met |
| `firing` | the condition is met |
| `error` | the check could not run. The reason is shown with the monitor |

Lens notifies once when a monitor starts firing and once when it recovers, not on every check. A monitor that flips back and forth opens at most one alert in 10 minutes. A failed check sends nothing, so look at monitors in the state `error` now and then. An organisation gets at most 60 monitor mails per hour.

## Webhook

Lens sends a POST with this body, and tries up to 3 times on network errors, 429 and 5xx:

```json
{
  "id": "evt_...",
  "type": "monitor.firing",
  "time": "2026-01-31T12:00:00Z",
  "text": "Firing: Checkout errors (value 14, threshold > 10)",
  "url": "https://lens.yves.computer/...",
  "value": 14,
  "monitor": {"id": "mon_...", "name": "Checkout errors", "dataset": "web", "query": "...", "window": "5m", "op": ">", "threshold": 10}
}
```

`type` is `monitor.firing`, `monitor.still_firing`, `monitor.recovered` or `monitor.test`. Because of `text`, Slack's incoming webhooks accept the body as it is. Every try carries the same `id`.

The header `X-Lens-Signature: t=<seconds>,v1=<hex>` proves that the request came from Lens. `v1` is the HMAC-SHA256 of `<t>.<body>` with the monitor's webhook secret, which starts with `whsec_` and is shown on the monitor's page and when you create it.

```js
import { createHmac, timingSafeEqual } from 'node:crypto'

function fromLens(header, rawBody, secret) {
  const { t, v1 } = Object.fromEntries(header.split(',').map((p) => p.split('=')))
  if (Math.abs(Date.now() / 1000 - Number(t)) > 300) return false
  const want = createHmac('sha256', secret).update(`${t}.${rawBody}`).digest()
  const got = Buffer.from(v1, 'hex')
  return got.length === want.length && timingSafeEqual(got, want)
}
```

Redirects are not followed, and addresses inside private networks are refused.
