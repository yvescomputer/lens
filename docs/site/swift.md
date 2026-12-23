---
title: Swift
description: Log from iOS and macOS apps, command line tools and servers. Events survive a lost connection and an app restart.
order: 150
section: Send logs
---
Swift 6 or newer. iOS 17, macOS 14 and Linux. No package dependencies.

In Xcode, choose **File, Add Package Dependencies** and enter `https://github.com/yvescomputer/lens`, with the branch `main`. In `Package.swift`:

```swift
dependencies: [
    .package(url: "https://github.com/yvescomputer/lens", branch: "main")
],
targets: [
    .executableTarget(name: "App", dependencies: [.product(name: "Lens", package: "lens")])
]
```

```swift
import Lens

struct CardError: Error {}

let log = Lens(service: "worker")

log.info("user signed in", ["user_id": 42])
log.error("payment failed", error: CardError(), ["order": 7])

await log.close() // sends what is queued
```

On Linux, the system needs zlib to build: `apt install zlib1g-dev`.

## In an app

Make one `Lens` and keep it:

```swift
extension Lens {
    static let app = Lens(token: "lens_...", dataset: "ios", service: "ios")
}

Lens.app.info("signed in", ["plan": "pro"])
```

**A token in an app can be read by anyone who has the app.** Use one with only the `ingest` scope, limited to one dataset, and expect that strangers can write to that dataset. It cannot read anything.

Apps do not need `close`. When the app goes to the background, waiting events are saved and sent. Events that cannot be sent wait on disk, up to 20 MB, and go out when there is a connection, also after a restart. The files are in Application Support and hold the redacted events, never the token.

## Private values

Values in a message can be hidden, as with `OSLog`:

```swift
log.info("signed in as \(email, privacy: .private)") // signed in as [redacted]
```

## Bound and scoped fields

```swift
let db = log.with(["component": "db"]) // every event of this logger

Lens.withContext(["request_id": "r1"]) { // every event inside, also in tasks started there. Works with await too
    db.debug("query done", ["duration_ms": 3.2])
}
```

## Follow a request into your backend

```swift
let trace = TraceContext()
request.setValue(trace.traceparent, forHTTPHeaderField: "traceparent")
log.with(trace.fields).info("loading orders")
```

The Lens middleware for other languages continues this trace, so a search for the `trace_id` shows both sides.

## Settings

```swift
var settings = Lens.Configuration(service: "ios")
settings.level = .info
settings.redaction = .including(["ssn"])
settings.fields = ["app_version": "1.4.0"]
let log = Lens(settings)
```

`Lens.Configuration` has `token`, `dataset`, `url`, `service`, `env`, `fields`, `level`, `console` (`.automatic`, `.none`, `.system`, `.pretty`, `.json`), `storage` (`.automatic`, `.none`, `.directory(url)`), `redaction`, `flushInterval`, `maxBatchEvents`, `maxQueue`, `maxStorageBytes`, `retryBase` and `closeTimeout`. All are optional. The environment variables and the delivery rules are the same for all [SDKs](/docs/sdks).

Without a token nothing is sent, and events go to the Xcode console, or to stderr on Linux. `await log.flush()` waits until everything logged so far is delivered or on disk. On Linux events wait in memory only, unless you set `storage`.
