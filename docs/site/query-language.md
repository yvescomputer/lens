---
title: Query language
description: The complete LQL reference. Operators, conditions, aggregates, functions, time and examples.
order: 300
section: Search
---
LQL is a dialect of Kusto (KQL), the language Axiom calls APL. If you know one of them, read [Differences](#differences-from-kusto-and-apl) and start.

## Summary

A query starts with a dataset. Events then flow through operators, separated by `|`.

```lql
['web']
| where level == "error" and http.path startswith "/api"
| summarize errors = count(), p95 = percentile(duration_ms, 95) by service, bin(_time, 5m)
| sort by errors desc
| take 20
```

- Core columns: `_time _id level service message trace_id span_id`. Any other field by its path: `http.status`, `['odd key'].x`, `items[0].id`.
- Operators: `where`, `search "text"`, `extend`, `project`, `project-away`, `project-rename`, `summarize ... by`, `count`, `distinct`, `sort by`, `top N by`, `take`, `parse`.
- Conditions: `== != < <= > >=` (also for levels: `level >= "warn"`), `=~` (ignore case), `contains`, `has` (whole word), `startswith`, `endswith`, `matches regex`, `in ("a", "b")`, `between (1 .. 5)`, `isnull(x)`, `isnotnull(x)`, `and`, `or`, `not(...)`. Put `!` before a text operator to negate it: `!contains`.
- Aggregates: `count() countif(x) sum(x) avg(x) min(x) max(x) dcount(x) percentile(x, 95) topk(x, 5) make_set(x) arg_max(_time, *) rate()`.
- Time: `bin(_time, 5m)`, `bin_auto(_time)`, `ago(1h)`, `now()`, `datetime(2026-01-31T12:00:00Z)`. Durations: `500ms 30s 5m 1h 7d`.
- The time range comes with the request, one hour by default. `where _time > ago(10m)` narrows it.
- `sort by` is descending unless you write `asc`. A missing field is null, and `!=` and the `!` operators are true for null.

## Fields and types

Every event has the core columns `_time`, `_id`, `level`, `service`, `message`, `trace_id` and `span_id`. Everything else you sent is reachable by its path.

```lql
['web']
| where http.status == 502 and ['user agent'].name == "curl"
| project _time, http.path, first_item = items[0].sku
```

- A dot goes one level down. `['...']` is for names with spaces, dashes or other special characters.
- `[0]` picks from a list, counting from 0.
- Names are case-sensitive.
- A field that an event does not have is null. A field that no event of the dataset has is null everywhere, and the result comes with a warning that names the closest field. After `project` or `summarize` only the new columns exist, and any other name is an error.

Fields have no fixed type. The comparison decides: `http.status >= 500` compares numbers, also when an event has the text `"502"`, and `http.status == "502"` compares text. Values that cannot be converted count as null.

Text is written in double or single quotes. `\n`, `\t`, `\"`, `\\` and `\u00e9` work as usual, and other backslashes stay as they are, so regular expressions need no doubling: `"\d+"`. In `@"C:\temp"` nothing is an escape. `true`, `false` and `null` are values. `//` starts a comment.

The dataset is written `['web']` or `web`.

## Operators

### where

Keeps events that meet a condition. `filter` means the same.

```lql
['web'] | where service == "api" and (http.status >= 500 or duration_ms > 3000)
```

### search

Keeps events that contain the text in any field, ignoring case. Join several texts with `and`, or with `or`, but not both.

```lql
['web'] | search "timeout" and "postgres"
```

### extend

Adds columns, or replaces them.

```lql
['web'] | extend seconds = duration_ms / 1000, slow = duration_ms > 1000
```

### project, project-away, project-keep, project-rename

`project` keeps only the listed columns, and can compute new ones. `project-away` drops columns, `project-keep` keeps the listed ones, `project-rename` renames.

```lql
['web']
| project _time, message, status = http.status, seconds = round(duration_ms / 1000, 2)
| project-rename text = message
| project-away seconds
```

### summarize

Computes [aggregates](#aggregates) per group. Without `by` there is one group.

```lql
['web']
| summarize total = count(), errors = countif(level == "error") by service, bin(_time, 1h)
| extend error_rate = round(100.0 * errors / total, 1)
```

Columns without a name are called after the function and the field: `count_`, `avg_duration_ms`, `percentile_duration_ms_95`. Lists are `set_service` and `list_service`, and `take_any(message)` keeps the name `message`. A calculated column without a name, like `tostring(error.message)`, is called `Column`, so give it one: `by reason = tostring(error.message)`. You can calculate with aggregates: `summarize percent = 100.0 * countif(level == "error") / count()`. `summarize by service` lists the groups alone.

Rows come sorted by time when you group by time, otherwise by the first result, largest first.

### count

The number of events, in one row with the column `Count`.

```lql
['web'] | where level == "error" | count
```

### distinct

Unique combinations of values.

```lql
['web'] | distinct service, version
```

### sort, order

Sorts rows, descending by default. Nulls come last. `order by` means the same.

```lql
['web'] | sort by service asc, _time desc
```

### top

The first rows after sorting.

```lql
['web'] | top 10 by duration_ms desc
```

### take, limit

At most this many rows. Without a sort before it, you get the newest events.

```lql
['web'] | take 50
```

### parse

Pulls values out of text. `*` skips anything, quoted text must match, and names become columns. A type after `:` converts the value: `string`, `long`, `real`, `bool`, `datetime`.

```lql
['web']
| parse message with * "user=" user:string " took " ms:long "ms" *
| where ms > 200
| summarize count() by user
```

Rows that do not match stay, with nulls in the new columns.

## Conditions

| Condition | True when |
|---|---|
| `x == y`, `x != y` | equal, not equal. Text is compared exactly |
| `x =~ y`, `x !~ y` | the same, ignoring case |
| `x < y`, `x <= y`, `x > y`, `x >= y` | smaller, larger. Text is compared by character, levels by severity |
| `x between (a .. b)`, `x !between (a .. b)` | from a to b, both included |
| `x in (a, b)`, `x !in (a, b)` | equal to one of them, to none of them |
| `x in~ (a, b)`, `x !in~ (a, b)` | the same, ignoring case |
| `x contains "y"` | the text is somewhere in x, ignoring case |
| `x contains_cs "y"` | the same, with exact case |
| `x has "y"` | y is in x as a whole word, ignoring case |
| `x has_any ("a", "b")`, `x has_all ("a", "b")` | has one of them, has all of them |
| `x startswith "y"`, `x endswith "y"` | begins with, ends with, ignoring case |
| `x matches regex "y"` | the [RE2](https://github.com/google/re2/wiki/Syntax) expression is found in x |
| `isnull(x)`, `isnotnull(x)` | the field is missing, is there. `x == null` and `x != null` do the same |
| `isempty(x)`, `isnotempty(x)` | missing or empty text, or not |
| `a and b`, `a or b`, `not(a)` | as you expect. `and` binds stronger than `or` |

`has`, `contains`, `startswith` and `endswith` can be negated with `!`, and have a form with `_cs` for exact case: `!has`, `startswith_cs`, `!contains_cs`.

`has` is the best choice for ids and words: `message has "timeout"` finds `connection timeout`, not `timeouts`.

```lql
['web'] | where message !contains "healthcheck" and service in ("api", "worker") and http.path matches regex "^/v[12]/"
```

Levels are `trace`, `debug`, `info`, `warn`, `error` and `fatal`, and compare in that order: `level >= "warn"`. Case and common other names do not matter: `level == "WARNING"` finds `warn`.

A missing field is different from every value. So `where region != "eu"` keeps events without a region, and so do `!contains`, `!in` and the other negated forms. Write `where region != "eu" and isnotnull(region)` to leave them out. The conditions without a negation are never true for a missing field.

## Aggregates

Used in `summarize`.

| Function | Result |
|---|---|
| `count()` | number of events |
| `countif(condition)` | number of events that meet the condition |
| `sum(x)`, `avg(x)`, `stdev(x)` | sum, mean, standard deviation |
| `sumif(x, condition)`, `avgif(x, condition)` | the same for events that meet the condition |
| `min(x)`, `max(x)` | smallest, largest. Also for times and text |
| `dcount(x)`, `dcountif(x, condition)` | number of different values |
| `percentile(x, 95)` | value that 95 percent are at or below, interpolated between the two nearest |
| `percentiles(x, 50, 95, 99)` | several at once, one column each |
| `topk(x, 5)` | the 5 most frequent values, as a list of `value` and `count`. 10 when you give no number |
| `make_set(x)`, `make_list(x)` | list of different values, of all values. `make_set(x, 50)` keeps at most 50, the default is 1000 |
| `arg_max(x, y)`, `arg_min(x, y)` | y of the event where x is largest, smallest. `*` for the whole event |
| `take_any(x)` | x of any event |
| `rate()`, `rate(x)` | events per second, sum of x per second. With `by bin(_time, ...)` per step, else over the whole range |

```lql
['web']
| summarize (p50, p95, p99) = percentiles(duration_ms, 50, 95, 99), users = dcount(user_id) by http.path
| top 20 by p95
```

```lql
['web'] | summarize arg_max(_time, *) by service
```

Aggregates skip nulls, and values that are not numbers where numbers are needed.

## Functions

### Text

| Function | Result |
|---|---|
| `tolower(x)`, `toupper(x)` | lower case, upper case |
| `strlen(x)` | number of characters |
| `substring(x, start, length)` | part of the text, from 0 |
| `strcat(a, b, ...)` | texts joined |
| `split(x, ",")` | list. `split(x, ",")[0]` is the first part |
| `replace_string(x, "old", "new")` | text with every match replaced |
| `replace_regex(x, "\d+", "N")` | the same with a regular expression. `\1` in the new text is the first group |
| `extract("id=(\d+)", 1, x)` | a group of a regular expression, 0 for the whole match, null when nothing matches |
| `trim(x)`, `trim("[ /]+", x)` | x without spaces, or matches of the expression, at both ends |
| `url_host(x)` | host of a URL |
| `hash(x)`, `hash(x, 100)` | a number for the value, from 0 to 99 with the second form |

### Numbers

`round(x, digits)`, `abs(x)`, `floor(x)`, `ceiling(x)`, `sqrt(x)`, `pow(x, y)`, `exp(x)`, `log(x)`, `log2(x)`, `log10(x)`, and `+ - * / %`. `/` gives the exact result, so `3 / 2` is 1.5. Division by zero gives null.

### Conversion and logic

| Function | Result |
|---|---|
| `tostring(x)`, `toint(x)`, `tolong(x)`, `toreal(x)`, `todouble(x)`, `tobool(x)`, `todatetime(x)` | the value as that type, null when it cannot be converted |
| `todynamic(x)`, `parse_json(x)` | JSON text as a value with fields |
| `array_length(x)` | number of items in a list |
| `coalesce(a, b, ...)` | the first that is not null |
| `iff(condition, a, b)`, `iif(...)` | a when true, else b |
| `case(c1, v1, c2, v2, ..., other)` | the value of the first condition that is true |

```lql
['web']
| extend payload = parse_json(body), class = case(http.status >= 500, "server", http.status >= 400, "client", "ok")
| where payload.order.total > 100
| summarize count() by class
```

## Time

The range of a query comes with the request: the time picker in the web app, `start` and `end` in the API and the MCP tools, `--since` and `--until` in the CLI. It is the last hour when you give none. A condition on `_time` narrows the range further. It cannot widen it.

| Function | Result |
|---|---|
| `now()`, `ago(1h)` | the current time, a time before it |
| `datetime(2026-01-31T12:00:00Z)` | a fixed time, UTC when no zone is given |
| `bin(x, 5m)` | x rounded down to a step. Works for times and numbers |
| `bin_auto(_time)` | rounded to a step that fits the range, for charts |
| `startofhour(x)`, `startofday(x)`, `startofweek(x)`, `startofmonth(x)` | the start of that period. Weeks start on Sunday |
| `hour(x)`, `dayofweek(x)` | hour from 0 to 23, day from 0 (Sunday) to 6 |
| `format_datetime(x, "yyyy-MM-dd HH:mm")` | time as text |

Durations are a number and a unit: `us`, `ms`, `s`, `m`, `h`, `d`. You can calculate with times and durations: `_time - 5m`. All times are UTC.

```lql
['web']
| where _time > ago(30m)
| summarize errors = countif(level == "error") by bin_auto(_time)
```

## Examples

The slowest routes:

```lql
['web']
| where isnotnull(duration_ms)
| summarize requests = count(), p95 = percentile(duration_ms, 95) by http.path
| where requests > 100
| top 10 by p95
```

Error rate per service over time:

```lql
['web']
| summarize errors = countif(level in ("error", "fatal")), total = count() by service, bin_auto(_time)
| extend percent = round(100.0 * errors / total, 2)
```

Users who saw one error, and when it was last seen:

```lql
['web']
| where level == "error" and message has "card declined"
| summarize users = dcount(user_id), first = min(_time), last = max(_time), example = take_any(_id)
```

All events of one request:

```lql
['web'] | where trace_id == "4bf92f3577b34da6a3ce929d0e0e4736" | sort by _time asc
```

Traffic by hour of the day:

```lql
['web'] | summarize count() by hour_of_day = hour(_time) | sort by hour_of_day asc
```

What one text field contains:

```lql
['web'] | summarize topk(http.path, 10), dcount(http.path)
```

## Filters

`tail`, `patterns` and `compare` take a filter instead of a query. It is the part after `where`:

```text
level == "error" and http.status >= 500
```

## Errors and limits

An error names the position, what was expected and the closest name that exists:

```text
Unknown operator `wher`. Did you mean `where`?
```

A query has at most 32 KB of text and 50 operators, returns at most 50,000 rows and runs for at most 30 seconds. See [Limits](/docs/limits).

## Differences from Kusto and APL

- One dataset per query. There is no `join`, `union`, `lookup` or `let`.
- There is no `make-series`, `mv-expand`, `render`, `externaldata` or `evaluate`. Charts are chosen in the web app.
- `x != "a"` is true when x is missing.
- `/` between whole numbers is exact, not rounded down.
- Fields need no conversion before a comparison. `toint(http.status) >= 500` works, and so does `http.status >= 500`.
- `nulls first` is not supported. Nulls are always last.
- `matches regex` uses RE2, so there are no lookarounds or back references.
- Axiom's `['attributes.http.status']` can be written `attributes.http.status`.
- An unknown function or operator is an error. An unknown field is a warning.
