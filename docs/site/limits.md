---
title: Limits
description: Quotas, sizes and rates, and what happens when you reach them.
order: 510
section: Reference
---
## Plans

These apply to each organisation on lens.yves.computer. On your own server they are [settings](/docs/self-hosting).

| | Free | Pro | Ultra |
|---|---|---|---|
| Price per month | $0 | $14.99 | $99.99 |
| Logs per calendar month | 5 GB | 100 GB | 1,000 GB |
| Kept for up to | 30 days | 90 days | 90 days |
| Extra usage | no | $0.15 per GB | $0.10 per GB |
| Datasets | 20 | 200 | 1,000 |
| Licence for a company to run its own server | no | no | yes |

Every plan has every feature. Prices are in US dollars, without tax. You pay with Stripe, and owners change or cancel the plan under **Settings, Plan**.

Logs are counted uncompressed, and a month starts on the first day at 00:00 UTC. An OTLP batch counts for at least a tenth of its size once every record has the attributes of its resource.

### When the logs of a month are used up

New events are refused with status 403 and the code `quota_exceeded` until the first of the next month. Searching keeps working. `GET /v1/usage`, the overview tool and **Settings, Usage** show where you stand.

### Extra usage

On a paid plan, an owner can allow extra usage and set the most it may cost in a month. It is off until then. When the limit is reached, new events are refused as above, so a bug that logs too much never costs more than the limit. Extra usage is charged at the start of the next month. Amounts below $0.50 are free.

### Changing and cancelling

- A larger plan starts at once and costs the difference for the rest of the billing period.
- A smaller plan starts at once and gives a credit for the next invoice. The larger allowance stays until the end of the calendar month.
- After you cancel, the plan runs until the end of the period you paid for. Then the organisation is on the free plan. Logs that are older than the free plan allows are deleted 30 days after that.
- When a payment fails, Stripe tries again for some days. The plan goes on in that time, without extra usage.

## Requests

| | Limit |
|---|---|
| Ingest body | 10 MB compressed, 50 MB uncompressed, 100,000 events, 2 million objects and lists |
| One event | 1 MB, 10 levels of nesting. Refused when it would take 8 times its size with the full path in front of every value |
| One text value | 64 KB, then cut and marked |
| Text built by a query (`strcat`, `replace_string`, `split`...) | 256 KB per value, then the query fails with `query_too_large` |
| Requests per token or session | 200 per second, bursts of 1,000 |
| Requests per IP address | 200 per second, bursts of 1,000 |
| Queries per token or session | 10 per second, bursts of 100 |
| Queries running at once | 8 per organisation, more wait up to 15 seconds |
| Open tails | 30 per organisation |
| Batches being stored at once | 4 per organisation, more wait up to 30 seconds |
| Data in transfer at once | 100 MB of ingest bodies and 256 MB of answers per organisation |

Above a rate, Lens answers 429 with `Retry-After`.

## Queries

| | Limit |
|---|---|
| Rows in a result | 1,000 by default, 50,000 with `limit` |
| Query text | 32 KB, 50 operators, 100 regular expressions and `has` conditions. A list in `has_any` with more than 8 words counts as one to four |
| List built by `make_list`, `make_set` or `topk` | 4 MB, then the query fails with `query_too_large` |
| Running time | 30 seconds |
| Events in one trace | 5,000 |

## Things you can create

| | Limit |
|---|---|
| Monitors | 100 per organisation, up to 10 addresses each |
| Dashboards | 200 per organisation, 50 panels each, 4 MB together |
| Saved queries | 1,000 per organisation, 4 MB together |
| API tokens | 200 per organisation |
| Monitor mails | 60 per hour and organisation |
