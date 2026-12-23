# Lens for Ruby

Send structured logs to [Lens](https://github.com/yvescomputer/lens). `LensLogs::Logger` is a standard `Logger`, so it works where
Ruby code expects one, and it takes fields too. Standard library only, Ruby 3.2 or later.

## Start

The gem is not on RubyGems yet. In your `Gemfile`:

```ruby
gem "lens-logs", git: "https://github.com/yvescomputer/lens", glob: "sdks/ruby/*.gemspec"
```

    bundle install
    export LENS_TOKEN=lens_...   # an API token with the ingest scope

```ruby
require "lens_logs"

log = LensLogs::Logger.new(service: "web")

log.info("user signed in", user_id: 42)
begin
  raise "card declined"
rescue => e
  log.error("payment failed", e, order: 7)
end
```

What is queued is sent when the program ends. Without a token, events are printed to stderr and nothing is sent.
`fatal` only logs, it does not end the program.

## Fields for a whole request or job

```ruby
db = log.with(component: "db")                      # every event of this logger
LensLogs.with_context(request_id: "r1") do          # every event in this block, also from threads started in it
  db.debug("query done", duration_ms: 3.2)
end
```

Fields of the call win over `with`, which wins over the context, which wins over `service` and `env`.

## Rack

```ruby
# config.ru
use LensLogs::Middleware, log
```

This logs one event of kind `span` per request with `method`, `path`, `http_status` and `duration_ms`, in Rails and Sinatra also
`route`. Events logged during the request get its `request_id`, `trace_id` and `span_id`. An incoming `traceparent` header is continued; send `LensLogs.traceparent` in that header to the services you call.
Query strings are not logged, because they often hold secrets. The time to stream a body is not part of the duration.

## Rails

```ruby
# config/application.rb, inside the class
lens = LensLogs::Logger.new(service: "shop")
config.logger = ActiveSupport::TaggedLogging.new(lens)
config.middleware.insert_before 0, LensLogs::Middleware, lens
```

Now `Rails.logger.info("order placed", order_id: 7)` takes fields, and tags become the field `tags`.
Rails also logs its own lines, with parameters filtered by `config.filter_parameters`.

To keep the log file of Rails too, leave `config.logger` alone and add `Rails.logger.broadcast_to(lens)` in an initializer
(Rails 7.1 or later). The logger of Rails takes no fields, so call `lens.info("order placed", order_id: 7)` for events with fields.

## Settings

| Option | Environment | Default |
|---|---|---|
| `token` | `LENS_TOKEN` | none, print to stderr |
| `dataset` | `LENS_DATASET` | `default` |
| `url` | `LENS_URL` | `https://lens.yves.computer` |
| `service` | `LENS_SERVICE` | |
| `env` | `LENS_ENV` | |
| `level` | | `:trace` |
| `redact` | | `true`; `false` turns it off, a list adds keys |
| `flush_interval`, `max_batch_events`, `max_queue` | | 1 s, 500, 10,000 |
| `retry_base`, `close_timeout` | | 0.5 s, 5 s |

## What to expect

- Logging encodes the event and returns. A background thread, started with the first event, sends gzipped batches.
- It works after a fork: each process sends its own events. `exit!` and `Process.daemon` skip the delivery at the end of a program,
  so call `log.flush` before them.
- `log.flush` waits for delivery, `log.flush(2)` for at most 2 seconds. `log.close` flushes and stops the thread.
- Network errors, 408, 429 and 5xx are retried up to 5 times. Another 4xx drops the batch and prints one `lens:` warning to stderr.
- When 10,000 events or 64 MB wait, the oldest are dropped. The next batch reports how many, as a `lens.dropped` event.
- Values of keys such as `password`, `token`, `authorization`, `cookie` and `api_key` become `[redacted]`, at any depth.
  Counters such as `input_tokens` stay. Text inside messages and values is not searched.
- Strings over 64 KB are cut, objects deeper than 10 levels too, and so is everything after 50,000 values. An event over 1 MB keeps only its core fields.
- Objects other than hashes, arrays, structs and exceptions are sent as their `to_s`. Binary strings that are not text become `[n bytes]`.

## Development

    bundle install
    bundle exec rake

The tests run the cases in [`sdks/conformance`](https://github.com/yvescomputer/lens/tree/main/sdks/conformance).
