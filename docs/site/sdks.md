---
title: SDKs
description: What every Lens SDK has in common. Settings, delivery, redaction and errors.
order: 105
section: Send logs
---
There are SDKs for [JavaScript](/docs/javascript), [Python](/docs/python), [Go](/docs/go), [Rust](/docs/rust), [Swift](/docs/swift), [Ruby](/docs/ruby), [Java and Kotlin](/docs/java), [PHP](/docs/php), [.NET](/docs/dotnet) and [Elixir](/docs/elixir). They behave the same and pass the same test cases.

They are not on the package registries yet. Each page shows how to install from the public repository.

## Settings

Pass them in code or set them in the environment:

| Variable | Meaning | Default |
|---|---|---|
| `LENS_TOKEN` | API token with the `ingest` scope | none |
| `LENS_DATASET` | where events go | `default` |
| `LENS_SERVICE` | value of `service` | none |
| `LENS_ENV` | value of `env`, like `production` | none |
| `LENS_URL` | the server, set it if you run your own | `lens.yves.computer` |

**Without a token nothing is sent.** Events go to the console, so tests and local development need no setup.

## Logging

The levels are `trace`, `debug`, `info`, `warn`, `error` and `fatal`. `fatal` only logs. It never ends the program.

Keep the message constant and put what varies into fields. Then events can be counted, grouped and compared:

```js
log.error('payment failed', { order_id: 8231, provider: 'stripe', duration_ms: 412 })
```

Fields can be bound to a logger with `with`, or to a scope such as one request, where the language allows it. Fields of the call win over bound fields, and those over scoped fields.

An error object becomes `error.type`, `error.message`, `error.stack` and `error.cause`.

## Delivery

- A log call copies its values and returns. Sending happens in the background.
- A batch goes out after 1 second, at 500 events or at 1 MB, compressed.
- Network errors, 408, 429 and 5xx are tried up to 5 times with growing pauses. After any other 4xx, such as a wrong token, the batch is dropped and one `lens:` warning goes to stderr.
- At most 10,000 events wait. When the queue is full, the oldest are dropped, and the number is reported in an event `lens.dropped`.
- An SDK never throws into your program and never blocks it.

Events still in the queue are lost if the process is killed. Call `close` before the program ends, and `flush` where a platform freezes your code after a response.

## Redaction

Values under keys that look like secrets are replaced with `[redacted]`, at any depth: `password`, `secret`, `token`, `authorization`, `cookie`, `api_key`, `private_key`, `credit_card` and names that contain them. Counters like `tokens_used` or `input_tokens` stay.

You can add keys or turn redaction off. It looks at keys only, never inside messages or other text. `log.info("password is " + p)` is sent as it is.

## Sizes

Text over 64 KB is cut. Objects nested deeper than 10 levels are cut. An event over 1 MB keeps only its core fields.
