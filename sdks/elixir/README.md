# Lens for Elixir

Structured logs for [Lens](https://github.com/yvescomputer/lens). A `:logger` handler and a direct API. Elixir 1.15 or later, no dependencies.

## Start in 60 seconds

The package is not on Hex yet, so take it from the repository:

```elixir
# mix.exs
{:lens_logs, git: "https://github.com/yvescomputer/lens.git", sparse: "sdks/elixir"}
```

```elixir
# config/runtime.exs, the token comes from LENS_TOKEN
config :lens_logs, service: "web", env: to_string(config_env())
```

```elixir
# start/2 of your application: send everything Logger writes
:logger.add_handler(:lens, LensLogs.Handler, %{level: :info})
```

```elixir
Logger.info("user signed in", user_id: 42)
```

Metadata and structured reports become fields. Crashes get an `error` with type, message and stack trace. The console keeps working as before.
The handler does nothing without a token.

## Direct API

```elixir
LensLogs.info("user signed in", user_id: 42)
LensLogs.error("payment failed", exception)

try do
  import(file)
rescue
  e -> LensLogs.error("import failed", LensLogs.exception(e, __STACKTRACE__))
end

billing = LensLogs.bind(component: "billing")     # on every event written with it
LensLogs.warn(billing, "retry", order: 7)

LensLogs.with_context([request_id: id], fn ->     # on every event of this process
  handle(request)
end)
```

The process's `Logger` metadata is added too, so the `request_id` of Phoenix is there. OpenTelemetry's `otel_trace_id` and `otel_span_id` become `trace_id`
and `span_id`. Without a token, the direct API prints to stderr.

Maps, keyword lists, lists, tuples, structs, dates and exceptions keep their structure. Structs that implement `String.Chars` are sent as text.
Fields that an Ecto schema marks with `redact: true` are left out.

## Settings

| `config :lens_logs` | Variable | Default |
|---|---|---|
| `token` | `LENS_TOKEN` | none |
| `dataset` | `LENS_DATASET` | `"default"` |
| `url` | `LENS_URL` | `"https://lens.yves.computer"` |
| `service` | `LENS_SERVICE` | |
| `env` | `LENS_ENV` | |
| `level` | | `:trace` |
| `redact` | | keys such as `password`, `token`, `cookie`, `api_key`; a list adds keys, `false` turns it off |
| `flush_interval` | | 1000 ms |
| `max_batch_events` | | 500 |
| `max_queue` | | 10,000 |
| `retry_base` | | 500 ms |
| `close_timeout` | | 5000 ms |

For a second client, add `{LensLogs, name: MyApp.Audit, dataset: "audit"}` to a supervisor and use `LensLogs.client(MyApp.Audit)`.

## What to expect

- Logging never waits for the network and never raises. Events are encoded in the calling process, and one process sends batches with gzip.
- Network errors, 429 and 5xx are tried up to 5 times. When the queue is full, the oldest events go, and an event `lens.dropped` says how many.
- Stopping the application and the end of a script send what is queued, for at most `close_timeout`. `LensLogs.flush/0` waits for everything the process logged so far.
- Redaction looks at field names, not at the text of messages.

## Development

```sh
mix test   # with the shared cases in ../conformance
```

MIT license.
