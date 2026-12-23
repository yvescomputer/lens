---
title: Dashboards
description: Put queries on a grid of charts, numbers, tables and log lists.
order: 410
section: Watch
---
A dashboard is a grid of panels, and each panel is an LQL query with a way to draw it. Every panel uses the dashboard's time range, so queries do not need one.

Draw a chart in **Explore** and pick **Add to a dashboard** in the **Share** menu, or create a whole dashboard over [HTTP](/docs/api) or by asking an [agent](/docs/agents): "Make a dashboard for the checkout service."

## Panel types

| `viz` | The query should return | Example |
|---|---|---|
| `line`, `area` | a time column from `bin` and one or more numbers | errors over time |
| `bar` | the same, or a name and a number | requests per route |
| `stat` | one number | error count |
| `table` | anything | slowest routes |
| `logs` | events, not summarized | the latest errors |

```lql
['web'] | where level == "error" | summarize count() by bin_auto(_time), service
```

`bin_auto(_time)` picks a step that fits the time range. A text column, here `service`, becomes one line per value.

```lql
['web'] | where isnotnull(duration_ms) | summarize p50 = percentile(duration_ms, 50), p95 = percentile(duration_ms, 95) by bin_auto(_time)
```

## Over HTTP

```sh
curl https://lens.yves.computer/v1/dashboards \
  -H "Authorization: Bearer $LENS_TOKEN" -H "Content-Type: application/json" \
  -d '{
    "name": "Checkout",
    "range": "24h",
    "panels": [
      {"title": "Errors", "viz": "line", "w": 8, "h": 4, "query": "['\''web'\''] | where level == \"error\" | summarize count() by bin_auto(_time)"},
      {"title": "Total", "viz": "stat", "w": 4, "h": 4, "query": "['\''web'\''] | where level == \"error\" | count"}
    ]
  }'
```

The grid has 12 columns. `w` and `h` go from 1 to 12, and panels flow from left to right. Every query is checked when you save. A dashboard holds up to 50 panels.
