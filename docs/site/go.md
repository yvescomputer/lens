---
title: Go
description: Log from Go directly, through log/slog, or as HTTP middleware.
order: 130
section: Send logs
---
Standard library only, Go 1.23 or newer.

```sh
go get github.com/yvescomputer/lens/sdks/go
export LENS_TOKEN=lens_...
```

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

`os.Exit` and `log.Fatal` skip deferred calls. Call `Close` before them.

## log/slog

```go
slog.SetDefault(slog.New(log.Handler()))
slog.InfoContext(ctx, "user signed in", "user_id", 42)
```

Groups become nested objects. Levels below debug become `trace`, levels from error+4 up become `fatal`.

## HTTP servers

```go
http.ListenAndServe("127.0.0.1:8080", log.Middleware(mux))
```

This logs one event of kind `span` per request with `method`, `path`, `route`, `http_status`, `bytes` and `duration_ms`, and adds `request_id`, `trace_id` and `span_id` to everything logged with the request's context. An incoming `traceparent` header is continued. Send `lens.Traceparent(ctx)` in that header to the services you call. Query strings are left out, because they often hold secrets.

## Bound fields

```go
ctx = lens.ContextWith(ctx, lens.Fields{"request_id": id}) // every event logged with ctx
db := log.With(lens.Fields{"component": "db"})              // every event of this logger
```

## Settings

`lens.Config` has `Token`, `Dataset`, `URL`, `Service`, `Env`, `Level`, `RedactKeys`, `DisableRedaction`, `FlushInterval`, `MaxBatchEvents`, `MaxQueue`, `RetryBase`, `CloseTimeout` and `HTTPClient`. All are optional. The environment variables and the delivery rules are the same for all [SDKs](/docs/sdks).

Without a token, events are printed to stderr. `log.Flush(ctx)` waits until everything logged so far is delivered.
