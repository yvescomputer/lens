# Lens for Swift

Structured logging from iOS, macOS and Linux to [Lens](https://github.com/yvescomputer/lens). Swift 6, strict concurrency,
no dependencies. iOS 17, macOS 14 or later.

## Start

In Xcode: File, Add Package Dependencies, `https://github.com/yvescomputer/lens`, product `Lens`. Or in `Package.swift`:

```swift
.package(url: "https://github.com/yvescomputer/lens", branch: "main")
// and in the target:
.product(name: "Lens", package: "lens")
```

```swift
import Lens

extension Lens {
    static let app = Lens(token: "lens_...", service: "ios")
}

Lens.app.info("signed in", ["user_id": user.id, "plan": user.plan])
```

Log calls append to a queue in memory and return. They work from any thread and any actor, without `await`.

**The token in an app is public.** Anyone can read it out of the app. Make one with only the `ingest` scope, limited to one dataset, so that
it can add events there and do nothing else.

On a server, leave the token out of the code. `Lens()` reads `LENS_TOKEN`, `LENS_DATASET`, `LENS_URL`, `LENS_SERVICE` and `LENS_ENV`.
Without a token nothing is sent and events are only printed.

## Logging

```swift
let log = Lens.app

log.debug("cache miss", ["key": key])
log.warn("slow response", ["duration_ms": 1900])
log.error("upload failed", error: error, ["file": name])

let checkout = log.with(["screen": "checkout"])
checkout.info("opened")

await Lens.withContext(["request_id": id]) {
    await handle()          // every event logged in here has request_id, also in child tasks
}
```

Levels: `trace debug info warn error fatal`. `fatal` only logs, it does not end the program.

Messages are string literals, as with `os.Logger`. For other strings write `log.info("\(text)")`. Hide a single value like this:

```swift
log.info("signed in as \(email, privacy: .private)")    // "signed in as [redacted]"
```

Field values can be anything that is `Sendable`: numbers, strings, dates, `Encodable` types, optionals, errors, arrays, dictionaries.
A nested dictionary with mixed values needs its type: `["size": 1, "unit": "mb"] as Fields`.
Errors become `{type, message, code?, cause?}`. Swift errors carry no stack.

When a level is off, or there is neither a token nor a console, messages and fields are not even evaluated.

## Following a request into the backend

```swift
let trace = TraceContext()
request.setValue(trace.traceparent, forHTTPHeaderField: "traceparent")
log.with(trace.fields).info("loading orders")
```

The Lens middleware for Python, Go and Next.js continues that trace, so the app's events and the server's show up together.

## Offline and in the background

On iOS and macOS, events that cannot be sent are written to a folder in Application Support, and sent when the server is
reachable again, also after a restart. The folder holds up to 20 MB. Then the oldest batch goes, and a `lens.dropped` event reports how many events that were.

- When an iOS app leaves the screen, everything unsent is saved to disk first and then sent in the extra seconds iOS allows.
- `fatal` saves everything to disk before it returns, so it survives a `fatalError()` on the next line.
- The files are encrypted by iOS until the first unlock after a restart, are left out of backups, and never hold the token.
- One `Lens` at a time uses a folder. A second one with the same dataset works from memory. Make one and share it.

On Linux events live in memory only, unless you set `configuration.storage = .directory(url)`. Call `await log.close()` before a server or
a command line tool exits.

## Configuration

```swift
var configuration = Lens.Configuration(service: "ios", env: "production")
configuration.fields = ["version": appVersion]
configuration.level = .info
configuration.console = .system
configuration.redaction = .including(["ssn"])
let log = Lens(configuration)
```

| Property | Default |
|---|---|
| `token`, `dataset`, `url`, `service`, `env` | from the environment. `dataset`: `default`, `url`: `https://lens.yves.computer` |
| `fields` | fields for every event |
| `level` | `.trace` |
| `console` | `.automatic`: only without a token. `.system` is the unified log on Apple platforms and stderr elsewhere, also `.pretty`, `.json`, `.none` |
| `storage` | `.automatic`, `.none` or `.directory(url)` |
| `maxStorageBytes` | 20 MB |
| `redaction` | `.on`, `.including([keys])` or `.off` |
| `flushInterval`, `maxBatchEvents`, `maxQueue` | 1 s, 500 events, 10,000 events |
| `closeTimeout` | 5 s |

Batches are gzipped. Network errors, 429 and 5xx are retried up to 5 times. When the queue is full the oldest event goes and is counted.
Nothing here throws or crashes. Problems with delivery go to stderr once, on a line that starts with `lens:`.

## Redaction

Values under keys that contain `password`, `passwd`, `secret`, `token`, `authorization`, `cookie`, `api_key`, `private_key` or
`credit_card` are replaced by `[redacted]`, in any case and at any depth, before they reach the disk or the network. Counters such as
`input_tokens` stay. Message text is not searched, use `privacy: .private` there.

## Development

From the root of the repository:

```sh
swift test
# or without a local toolchain
docker run --rm -v "$PWD:/src" -w /src swift:6.2 swift test --scratch-path /tmp/build
```

MIT licensed.
