# Benchmarks

Measured on 23 December 2026 with `TestBenchmark` in `internal/engine/bench_test.go`. It calls the storage engine directly, so HTTP, JSON parsing and the network are not in these numbers. It is one synthetic data set on one fast machine. Expect other numbers from your logs and your disk.

## Method

- Machine: AMD Ryzen 9 9950X3D, NVMe disk, btrfs on an encrypted volume, Linux 7.3. The test could use 6 cores and 6 GB of memory. The machine was not idle: other builds and tests ran on it.
- Settings: 8 query threads, `LENS_QUERY_MEMORY_MB` 2048, the default.
- Data: 2,000,000 generated events over one day, from several services: requests, jobs, database messages and errors, with nested fields, random ids, trace ids and latencies. As NDJSON they are 867 MB, 433 bytes each.
- Ingest: 8 writers at once, 1,000 events per batch. A batch counts once it is encrypted, synced to disk and searchable. The events come in ten parts, and generating them is not counted.
- Queries: 15 runs each, one at a time, after the server was closed and opened again. Files are in the page cache of the system, so a first query after a restart of the machine takes longer.
- The test ran twice. The tables show the slower run of each number.

## Ingest

| | |
|---|---|
| Acknowledged | 327,000 events per second, 142 MB of JSON per second |
| Written to encrypted Parquet files as well | 166,000 events per second |
| One batch of 1,000, with 8 writers | median 21 ms, 99th percentile 47 ms, slowest 70 ms |
| One batch of 100, one writer | median 2.4 ms, 99th percentile 4.6 ms |
| One event, one writer | median 1.8 ms, 99th percentile 2.5 ms |

## Size

| | Size | Per event |
|---|---|---|
| NDJSON | 866.7 MB | 433 bytes |
| NDJSON with gzip | 155.2 MB | 78 bytes |
| Lens, encrypted | 130.4 MB | 65 bytes |

That is 6.6 times smaller than the JSON. Random ids do not compress and make up much of the rest. Logs that repeat more get smaller, logs with long random values do not.

## Queries

| Query | Range | Median | Slowest of 15 |
|---|---|---|---|
| `web` (newest 1,000 events) | 1 h | 70 ms | 118 ms |
| `web` (newest 1,000 events) | 24 h | 80 ms | 124 ms |
| `where level == "error"` (newest 1,000) | 24 h | 80 ms | 99 ms |
| `where trace_id == "..."` | 24 h | 76 ms | 82 ms |
| `where message contains "connection reset" \| take 100` | 24 h | 91 ms | 105 ms |
| `where message matches regex "took [0-9]{3,}" \| count` | 24 h | 39 ms | 42 ms |
| `search "usr_000123"` | 1 h | 98 ms | 133 ms |
| `search "usr_000123"` | 24 h | 688 ms | 888 ms |
| `summarize count() by bin(_time, 1m), level` | 1 h | 6 ms | 7 ms |
| `summarize count() by bin(_time, 15m), level` | 24 h | 17 ms | 22 ms |
| `where http.status >= 500 \| summarize count() by http.path \| top 10 by count_` | 24 h | 11 ms | 12 ms |
| `summarize percentiles(duration_ms, 50, 95, 99) by service` | 24 h | 51 ms | 56 ms |
| `summarize users = dcount(user_id) by bin(_time, 1h)` | 24 h | 18 ms | 21 ms |
| `parse message with "job " job:string " " * \| where isnotempty(job) \| summarize count() by job` | 24 h | 56 ms | 65 ms |

| Tool | Median | Slowest of 5 |
|---|---|---|
| Patterns, 1 h | 78 ms | 85 ms |
| Patterns, 24 h, sampled | 456 ms | 462 ms |
| Compare, 1 h with the hour before | 379 ms | 382 ms |
| 50 events before and after one | 164 ms | 167 ms |

`search` reads every field of every event in the range. There is no text index, so it grows with the amount of data. Conditions on single fields read only those columns.

## Memory

The worst queries we could write, from 8 organisations at once over 2,000,000 events, took the process to 3.7 GB with `LENS_QUERY_MEMORY_MB` at 2048. Queries that need more than their share fail with `query_too_large`. Ingest went on at the same time, with a median of 7 ms for 1,000 events and 110 ms for the slowest batch.

## Run it yourself

```sh
LENS_BENCH_EVENTS=2000000 LENS_BENCH_DIR=/path/on/your/disk go test -run 'TestBenchmark$' -v ./internal/engine
```

Give it 6 GB of memory and 1 GB of disk. It deletes its data at the end.
