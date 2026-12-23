---
title: Ruby
description: A standard Ruby Logger that takes fields and sends to Lens. With Rack middleware and Rails setup.
order: 160
section: Send logs
---
Ruby 3.2 or newer, standard library only. In your `Gemfile`:

```ruby
gem "lens-logs", git: "https://github.com/yvescomputer/lens", glob: "sdks/ruby/*.gemspec"
```

```sh
bundle install
export LENS_TOKEN=lens_...
```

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

`LensLogs::Logger` is a `Logger`, so it works where Ruby code expects one. What is queued is sent when the program ends. Without a token, events are printed to stderr and nothing is sent.

## Bound and scoped fields

```ruby
db = log.with(component: "db")               # every event of this logger

LensLogs.with_context(request_id: "r1") do   # every event in this block, also from threads started in it
  db.debug("query done", duration_ms: 3.2)
end
```

## Rack

```ruby
# config.ru
use LensLogs::Middleware, log
```

This logs one event of kind `span` per request with `method`, `path`, `http_status` and `duration_ms`, in Rails and Sinatra also `route`. Events logged during the request get its `request_id`, `trace_id` and `span_id`. An incoming `traceparent` header is continued. Send `LensLogs.traceparent` in that header to the services you call. Query strings are left out, because they often hold secrets.

## Rails

```ruby
# config/application.rb, inside the class
lens = LensLogs::Logger.new(service: "shop")
config.logger = ActiveSupport::TaggedLogging.new(lens)
config.middleware.insert_before 0, LensLogs::Middleware, lens
```

Now `Rails.logger.info("order placed", order_id: 7)` takes fields, and tags become the field `tags`. Rails' own lines are sent too, with parameters filtered by `config.filter_parameters`.

To keep Rails' log file, leave `config.logger` alone and add `Rails.logger.broadcast_to(lens)` in an initializer (Rails 7.1 or newer). The logger of Rails takes no fields, so call `lens.info` for events with fields.

## Puma, Resque and other forks

Logging works after a fork, each process sends its own events. Call `log.flush` before `Process.daemon` and before `exit!`, which skips the sending at the end.

## Settings

`token`, `dataset`, `url`, `service`, `env`, `level` (such as `:info`), `redact` (`false`, or a list of more keys), `flush_interval`, `max_batch_events`, `max_queue`, `retry_base` and `close_timeout`, all in seconds or events. All are optional. The environment variables and the delivery rules are the same for all [SDKs](/docs/sdks).

`log.flush` waits for delivery, `log.flush(2)` for at most 2 seconds. `log.close` flushes and stops the background thread.
