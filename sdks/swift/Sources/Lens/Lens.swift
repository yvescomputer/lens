import Foundation

/// Fields of an event. Values can be anything that is Sendable: numbers, strings, dates, errors, optionals, arrays,
/// dictionaries, Encodable types.
public typealias Fields = [String: any Sendable]

/// Sends structured events to Lens. Make one per app and keep it, for example as a static property:
///
///     extension Lens {
///         static let app = Lens(service: "ios")
///     }
///
///     Lens.app.info("signed in", ["user_id": user.id])
///
/// Log calls append to a queue and return. They work from any thread and any actor.
public struct Lens: Sendable {
    public static let version = "0.1.0"

    @TaskLocal private static var context: Fields = [:]

    private let core: Core
    private let bound: Fields

    public init(_ configuration: Configuration = Configuration()) {
        core = Core(configuration)
        bound = [:]
    }

    public init(token: String? = nil, dataset: String? = nil, url: URL? = nil, service: String? = nil, env: String? = nil) {
        self.init(Configuration(token: token, dataset: dataset, url: url, service: service, env: env))
    }

    private init(core: Core, bound: Fields) {
        self.core = core
        self.bound = bound
    }

    public func trace(_ message: @autoclosure () -> LensMessage, _ fields: @autoclosure () -> Fields = [:]) {
        log(.trace, message(), fields())
    }

    public func debug(_ message: @autoclosure () -> LensMessage, _ fields: @autoclosure () -> Fields = [:]) {
        log(.debug, message(), fields())
    }

    public func info(_ message: @autoclosure () -> LensMessage, _ fields: @autoclosure () -> Fields = [:]) {
        log(.info, message(), fields())
    }

    public func warn(
        _ message: @autoclosure () -> LensMessage, error: (any Error)? = nil, _ fields: @autoclosure () -> Fields = [:]
    ) {
        log(.warn, message(), error: error, fields())
    }

    public func error(
        _ message: @autoclosure () -> LensMessage, error: (any Error)? = nil, _ fields: @autoclosure () -> Fields = [:]
    ) {
        log(.error, message(), error: error, fields())
    }

    /// Logs at the highest level and saves everything unsent to disk before it returns, if the Lens has storage.
    /// It does not end the program.
    public func fatal(
        _ message: @autoclosure () -> LensMessage, error: (any Error)? = nil, _ fields: @autoclosure () -> Fields = [:]
    ) {
        log(.fatal, message(), error: error, fields())
    }

    public func log(
        _ level: Level, _ message: @autoclosure () -> LensMessage, error: (any Error)? = nil,
        _ fields: @autoclosure () -> Fields = [:]
    ) {
        guard isEnabled(level) else { return }
        var all = Self.context.merging(bound) { $1 }.merging(fields()) { $1 }
        if let error, all["error"] == nil { all["error"] = error }
        core.record(level, message().text, all)
    }

    /// True when an event of this level would go anywhere.
    public func isEnabled(_ level: Level) -> Bool {
        core.isActive && level >= core.level
    }

    /// A logger that adds these fields to every event.
    public func with(_ fields: Fields) -> Lens {
        Lens(core: core, bound: bound.merging(fields) { $1 })
    }

    /// Adds fields to every event that `operation` logs, through any Lens, also in the tasks it starts.
    public static func withContext<R, E: Error>(_ fields: Fields, _ operation: () throws(E) -> R) throws(E) -> R {
        let result = $context.withValue(context.merging(fields) { $1 }) { Result(catching: operation) }
        return try result.get()
    }

    /// Adds fields to every event that `operation` logs, through any Lens, also in the tasks it starts.
    public static func withContext<R>(
        _ fields: Fields, isolation: isolated (any Actor)? = #isolation, _ operation: () async throws -> R
    ) async rethrows -> R {
        try await $context.withValue(context.merging(fields) { $1 }, operation: operation, isolation: isolation)
    }

    /// Waits until everything logged so far is delivered, stored on disk for later, or dropped.
    /// False when the time ran out first.
    @discardableResult
    public func flush(timeout: Duration? = nil) async -> Bool {
        await core.pipeline?.flush(timeout: timeout) ?? true
    }

    /// Flushes with a deadline (default 5 s) and stops. Later events are ignored. Call it before a command line tool or
    /// a server exits. Apps do not need it.
    @discardableResult
    public func close(timeout: Duration? = nil) async -> Bool {
        await core.pipeline?.close(timeout: timeout) ?? true
    }
}

/// What a Lens and the loggers made from it share.
private final class Core: Sendable {
    let level: Lens.Level
    let isActive: Bool
    let pipeline: Pipeline?
    private let encoder: Encoder
    private let base: Fields
    private let printer: Printer?

    init(_ configuration: Lens.Configuration) {
        let environment = ProcessInfo.processInfo.environment
        func setting(_ given: String?, _ name: String) -> String? {
            (given ?? environment[name]).flatMap { $0.isEmpty ? nil : $0 }
        }
        switch configuration.redaction {
        case .on: encoder = Encoder(redactor: Redactor(extra: []))
        case .including(let keys): encoder = Encoder(redactor: Redactor(extra: keys))
        case .off: encoder = Encoder(redactor: nil)
        }
        var identity: Fields = [:]
        identity["service"] = setting(configuration.service, "LENS_SERVICE")
        identity["env"] = setting(configuration.env, "LENS_ENV")
        base = identity.merging(configuration.fields) { $1 }
        level = configuration.level

        let dataset = setting(configuration.dataset, "LENS_DATASET") ?? "default"
        let token = (setting(configuration.token, "LENS_TOKEN") ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let url = configuration.url ?? URL(string: environment["LENS_URL"] ?? "https://lens.yves.computer")
        var pipeline: Pipeline?
        if !token.isEmpty {
            if let url, ["https", "http"].contains(url.scheme), url.host != nil {
                let settings = Pipeline.Settings(
                    interval: configuration.flushInterval, maxBatch: max(1, configuration.maxBatchEvents),
                    maxQueue: max(1, configuration.maxQueue), retryBase: configuration.retryBase,
                    closeTimeout: configuration.closeTimeout)
                pipeline = Pipeline(
                    settings: settings,
                    uploader: Uploader(
                        endpoint: ["v1", "ingest", dataset].reduce(url) { $0.appendingPathComponent($1) }, token: token,
                        encoder: encoder, identity: identity),
                    disk: Self.folder(configuration.storage, dataset).map {
                        DiskStore(folder: $0, maxBytes: configuration.maxStorageBytes)
                    })
            } else {
                warn("the url must start with https:// or http://. Nothing will be sent.")
            }
        }
        self.pipeline = pipeline
        var style = configuration.console
        if case .automatic = style { style = pipeline == nil ? .system : .none }
        if case .none = style { printer = nil } else { printer = Printer(style: style, service: identity["service"] as? String) }
        isActive = pipeline != nil || printer != nil
    }

    func record(_ level: Lens.Level, _ message: String, _ fields: Fields) {
        let event = encoder.event(level: level, message: message, fields: base.merging(fields) { $1 })
        printer?.print(event)
        pipeline?.push(event.json)
        if level == .fatal, let pipeline {
            pipeline.persist()
            pipeline.wake()
        }
    }

    private static func folder(_ storage: Lens.Storage, _ dataset: String) -> URL? {
        switch storage {
        case .none: return nil
        case .directory(let url): return url
        case .automatic:
            #if canImport(Darwin)
                let app = Bundle.main.bundleIdentifier ?? ProcessInfo.processInfo.processName
                return FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first?
                    .appendingPathComponent("Lens").appendingPathComponent(app).appendingPathComponent(dataset)
            #else
                return nil
            #endif
        }
    }
}
