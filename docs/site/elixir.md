---
title: Elixir
description: Send everything Logger writes to Lens, or log fields directly.
order: 200
section: Send logs
---
Elixir 1.15 or newer, no dependencies. The package is not on Hex yet, so take it from the repository in `mix.exs`:

```elixir
{:lens_logs, git: "https://github.com/yvescomputer/lens.git", sparse: "sdks/elixir"}
```

```sh
mix deps.get
export LENS_TOKEN=lens_...
```

```elixir
LensLogs.info("user signed in", user_id: 42)

try do
  raise "card declined"
rescue
  e -> LensLogs.error("payment failed", Map.put(LensLogs.exception(e, __STACKTRACE__), "order", 7))
end
```

A client starts with your application. What is queued is sent when the application stops or the script ends. Without a token, events are printed to stderr and nothing is sent.

Fields are a keyword list or a map. An exception in their place becomes `error.type` and `error.message`. `LensLogs.exception/2` adds `error.stack`, without the arguments of calls, because those can hold secrets.

## Logger

To send what `Logger` writes, add the handler in the `start/2` of your application, next to the console:

```elixir
:logger.add_handler(:lens, LensLogs.Handler, %{level: :info})
```

```elixir
require Logger

Logger.info("order placed", order_id: 7)
Logger.info(event: "order placed", order_id: 7)
```

Metadata and the keys of structured reports become fields. A process that crashes gives an event with `error` and the stack trace. Without a token the handler does nothing.

With OpenTelemetry in the application, its trace and span ids become `trace_id` and `span_id`.

## Bound and scoped fields

```elixir
log = LensLogs.bind(component: "billing")   # every event of this client
LensLogs.info(log, "paid", amount: 12)

LensLogs.with_context([request_id: "r1"], fn ->
  LensLogs.info("query done", duration_ms: 3.2)
end)
```

`with_context` applies to the current process. `Logger.metadata/1` works too: direct calls carry it as well.

## Settings

```elixir
# config/runtime.exs
import Config
config :lens_logs, service: "web", level: :info
```

The options are `:token`, `:dataset`, `:url`, `:service`, `:env`, `:level`, `:redact` (`false`, or a list of more keys), `:flush_interval`, `:max_batch_events`, `:max_queue`, `:retry_base` and `:close_timeout`, with times in milliseconds. All are optional. The environment variables and the delivery rules are the same for all [SDKs](/docs/sdks).

`LensLogs.flush()` waits until everything this process logged is delivered, `LensLogs.flush(2000)` for at most 2 seconds.
