import Foundation

#if canImport(FoundationNetworking)
    import FoundationNetworking
#endif

/// Sends batches, one at a time and in order.
actor Uploader {
    enum Result { case delivered, refused, lost }

    private enum Answer {
        case delivered, refused
        /// Worth another try, after the time the server asked for.
        case retry(after: Duration?, why: String)
    }

    private static let maxTries = 5
    private static let requestTimeout: TimeInterval = 10

    private nonisolated let encoder: Encoder
    private nonisolated let identity: Fields
    private let endpoint: URL
    private let token: String
    private let session: URLSession
    private var warned: Set<String> = []
    /// Set while the server cannot be reached and batches go to disk instead.
    private var retryAt: ContinuousClock.Instant?

    init(endpoint: URL, token: String, encoder: Encoder, identity: Fields) {
        self.endpoint = endpoint
        self.token = token
        self.encoder = encoder
        self.identity = identity
        let configuration = URLSessionConfiguration.ephemeral
        configuration.timeoutIntervalForRequest = Self.requestTimeout
        configuration.timeoutIntervalForResource = Self.requestTimeout
        configuration.httpShouldSetCookies = false
        configuration.urlCache = nil
        session = URLSession(configuration: configuration, delegate: NoRedirects(), delegateQueue: nil)
    }

    deinit {
        session.finishTasksAndInvalidate()
    }

    /// Sends everything that is due. Returns when to try again while the server is out of reach.
    func run(_ pipeline: Pipeline) async -> Duration? {
        sending: while !Task.isCancelled {
            if pipeline.takeFlushRequest() { retryAt = nil }
            let offline = retryAt.map { $0 > .now } ?? false
            if !offline, let disk = pipeline.disk, let stored = disk.oldest() {
                if await send(stored.body, tries: 1, pipeline.settings).result == .lost {
                    retryAt = .now + pipeline.settings.offlineInterval
                } else {
                    disk.remove(stored.name)
                }
                continue
            }
            let batch: Pipeline.Batch
            switch pipeline.next(offline: offline) {
            case .nothing: break sending
            case .reconnect: continue
            case .batch(let next): batch = next
            }
            var (result, why) = (Result.lost, "")
            if let body = body(batch) {
                pipeline.sending(body, events: batch.lines.count)
                if !offline { (result, why) = await send(body, tries: Self.maxTries, pipeline.settings) }
            }
            if result == .lost && !offline && pipeline.disk != nil { retryAt = .now + pipeline.settings.offlineInterval }
            if pipeline.finish(batch, result) {
                warnOnce(
                    "lost",
                    "could not deliver \(batch.lines.count) events to \(endpoint.absoluteString) (\(why)). They were dropped.")
            }
        }
        guard let retryAt, pipeline.disk?.isEmpty == false else { return nil }
        return ContinuousClock.now.duration(to: retryAt)
    }

    nonisolated func body(_ batch: Pipeline.Batch) -> Data? {
        var lines = batch.lines
        if batch.dropped > 0 {
            let fields = identity.merging(["dropped": batch.dropped]) { $1 }
            lines.insert(encoder.event(level: .warn, message: "lens.dropped", fields: fields).json, at: 0)
        }
        return gzip(Array(lines.joined(separator: [UInt8(ascii: "\n")])))
    }

    private func send(_ body: Data, tries: Int, _ settings: Pipeline.Settings) async -> (result: Result, why: String) {
        var reason = ""
        for attempt in 0..<tries {
            switch await post(body) {
            case .delivered: return (.delivered, "")
            case .refused: return (.refused, "")
            case .retry(let after, let why):
                reason = why
                if attempt == tries - 1 { break }
                let backoff = min(.seconds(30), settings.retryBase * (1 << attempt)) * Double.random(in: 0.5...1)
                do {
                    try await Task.sleep(for: after ?? backoff)
                } catch {
                    return (.lost, "closed")
                }
            }
        }
        return (.lost, reason)
    }

    private func post(_ body: Data) async -> Answer {
        var request = URLRequest(url: endpoint)
        request.httpMethod = "POST"
        request.httpBody = body
        request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        request.setValue("application/x-ndjson", forHTTPHeaderField: "Content-Type")
        request.setValue("gzip", forHTTPHeaderField: "Content-Encoding")
        request.setValue("lens-swift/\(Lens.version)", forHTTPHeaderField: "User-Agent")
        do {
            let (data, response) = try await session.data(for: request)
            guard let response = response as? HTTPURLResponse else { return .retry(after: nil, why: "no HTTP answer") }
            let status = response.statusCode
            if (200..<300).contains(status) {
                check(data)
                return .delivered
            }
            if status == 408 || status == 429 || status >= 500 {
                return .retry(after: retryAfter(response.value(forHTTPHeaderField: "Retry-After")), why: "status \(status)")
            }
            let why =
                switch status {
                case 401, 403: "The token is not valid for this dataset."
                case ..<400: "The server redirected. Check the url."
                default: errorText(data)
                }
            warnOnce("refused", "\(endpoint.absoluteString) refused events with status \(status). \(why) They were dropped.")
            return .refused
        } catch {
            return .retry(after: nil, why: error.localizedDescription)
        }
    }

    private func check(_ reply: Data) {
        struct Reply: Decodable {
            struct Failure: Decodable { let error: String }
            let failed: Int
            let failures: [Failure]?
        }
        guard let reply = try? JSONDecoder().decode(Reply.self, from: reply), reply.failed > 0 else { return }
        warnOnce("failed", "the server rejected \(reply.failed) events: \(reply.failures?.first?.error ?? "no reason given")")
    }

    private func warnOnce(_ kind: String, _ message: String) {
        if warned.insert(kind).inserted { warn(message.replacingOccurrences(of: token, with: "[token]")) }
    }
}

/// A redirect would turn the POST into a GET, or carry the token to another place.
private final class NoRedirects: NSObject, URLSessionTaskDelegate {
    func urlSession(
        _ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest, completionHandler: @escaping @Sendable (URLRequest?) -> Void
    ) {
        completionHandler(nil)
    }
}

private func errorText(_ reply: Data) -> String {
    struct Reply: Decodable {
        struct Problem: Decodable {
            let message: String?
            let hint: String?
        }
        let error: Problem
    }
    guard let error = try? JSONDecoder().decode(Reply.self, from: reply).error else { return "" }
    return String([error.message, error.hint].compactMap { $0 }.joined(separator: " ").prefix(300))
}

/// Seconds or an HTTP date, at most a minute.
func retryAfter(_ header: String?) -> Duration? {
    guard let header else { return nil }
    if let seconds = UInt32(header) { return .seconds(min(60, seconds)) }
    let format = DateFormatter()
    format.locale = Locale(identifier: "en_US_POSIX")
    format.timeZone = TimeZone(secondsFromGMT: 0)
    format.dateFormat = "EEE, dd MMM yyyy HH:mm:ss zzz"
    return format.date(from: header).map { .seconds(min(60, max(0, $0.timeIntervalSinceNow))) }
}
