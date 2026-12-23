# Lens for Go

Send structured logs to [Lens](https://github.com/yvescomputer/lens), directly or from `log/slog`. Standard library only, Go 1.23 or later.

## Start

    go get github.com/yvescomputer/lens/sdks/go
    export LENS_TOKEN=lens_...   # an API token with the ingest scope

```go
package main

import (
	"context"
	"errors"

	lens "github.com/yvescomputer/lens/sdks/go"
)

func main() {
	log := lens.New(lens.Config{Service: "web"})
	defer log.Close() // sends what is queued

	ctx := context.Background()
	log.Info(ctx, "user signed in", lens.Fields{"user_id": 42})
	log.Error(ctx, "payment failed", lens.Err(errors.New("card declined")), lens.Fields{"order": 7})
}
```

Without a token, events are printed to stderr and nothing is sent. `Fatal` only logs, it does not end the program.
`os.Exit` and `log.Fatal` skip deferred calls: call `Close` before them.

## With log/slog

```go
slog.SetDefault(slog.New(log.Handler()))
slog.InfoContext(ctx, "user signed in", "user_id", 42)
```

Groups become nested objects. Levels below debug become `trace`, levels from error+4 up become `fatal`.

## Fields for a whole request

```go
ctx = lens.ContextWith(ctx, lens.Fields{"request_id": id}) // every event logged with ctx
db := log.With(lens.Fields{"component": "db"})              // every event of this logger
```

Fields of the call win over `With`, which wins over the context, which wins over `Service` and `Env`.

## HTTP servers

```go
http.ListenAndServe("127.0.0.1:8080", log.Middleware(mux))
```

This logs one event of kind `span` per request with `method`, `path`, `route`, `http_status`, `bytes` and `duration_ms`. Events
logged with the request's context get its `request_id`, `trace_id` and `span_id`. An incoming `traceparent` header is continued; send `lens.Traceparent(ctx)` in that header
to the services you call. Query strings are not logged, because they often hold secrets. Panics are logged and passed on.

## Settings

| `lens.Config` | Environment | Default |
|---|---|---|
| `Token` | `LENS_TOKEN` | none, print to stderr |
| `Dataset` | `LENS_DATASET` | `default` |
| `URL` | `LENS_URL` | `https://lens.yves.computer` |
| `Service` | `LENS_SERVICE` | |
| `Env` | `LENS_ENV` | |
| `Level` | | `trace` |
| `RedactKeys`, `DisableRedaction` | | redaction on |
| `FlushInterval`, `MaxBatchEvents`, `MaxQueue` | | 1 s, 500, 10,000 |
| `RetryBase`, `CloseTimeout` | | 500 ms, 5 s |
| `HTTPClient` | | `http.Client` with the default transport |

## What to expect

- Logging copies the values and returns. A background goroutine sends them in gzipped batches.
- Network errors, 408, 429 and 5xx are retried up to 5 times. Another 4xx drops the batch and prints one `lens:` warning to stderr.
- When 10,000 events or 64 MB wait, the oldest are dropped. The next batch reports how many, as a `lens.dropped` event.
- Values of keys such as `password`, `token`, `authorization`, `cookie` and `api_key` become `[redacted]`, at any depth.
  Counters such as `input_tokens` stay. Text inside messages and values is not searched.
- Strings over 64 KB are cut, objects deeper than 10 levels too, and so is everything after 50,000 values. An event over 1 MB keeps only its core fields.
- Go errors have no stack, so `error` holds `type`, `message` and up to 5 causes.

## Development

    go test -race ./...

The tests run the cases in [`sdks/conformance`](../conformance).
