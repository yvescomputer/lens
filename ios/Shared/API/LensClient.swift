import Foundation

/// Typed client for the Lens HTTP API (docs/ARCHITECTURE.md). Stateless apart from its
/// configuration, so it is safe to share between tasks.
final class LensClient: Sendable {
    let baseURL: URL
    let token: String?
    let orgID: String?
    private let session: URLSession

    init(baseURL: URL, token: String? = nil, orgID: String? = nil, session: URLSession = LensClient.makeSession()) {
        self.baseURL = baseURL
        self.token = token
        self.orgID = orgID
        self.session = session
    }

    func with(token: String?, orgID: String?) -> LensClient {
        LensClient(baseURL: baseURL, token: token, orgID: orgID, session: session)
    }

    static func makeSession() -> URLSession {
        let config = URLSessionConfiguration.default
        config.timeoutIntervalForRequest = 60
        config.httpCookieStorage = nil
        config.httpShouldSetCookies = false
        config.urlCache = nil
        config.requestCachePolicy = .reloadIgnoringLocalCacheData
        config.tlsMinimumSupportedProtocolVersion = .TLSv12
        config.httpAdditionalHeaders = ["User-Agent": "lens-ios/\(Bundle.main.shortVersion)"]
        return URLSession(configuration: config, delegate: NoRedirects(), delegateQueue: nil)
    }

    // MARK: Auth

    func signUp(email: String, password: String, name: String) async throws {
        let _: StatusResponse = try await send("POST", "/v1/auth/signup", body: ["email": email, "password": password, "name": name])
    }

    func verifyEmail(email: String, code: String) async throws -> AuthResult {
        try await send("POST", "/v1/auth/verify-email", body: ["email": email, "code": code, "client": "ios"])
    }

    func resendVerification(email: String) async throws {
        try await sendEmpty("POST", "/v1/auth/verify-email/resend", body: ["email": email])
    }

    func login(email: String, password: String) async throws -> AuthResult {
        try await send("POST", "/v1/auth/login", body: ["email": email, "password": password, "client": "ios"])
    }

    func loginTwoFactor(challenge: String, code: String) async throws -> AuthResult {
        try await send("POST", "/v1/auth/login/2fa", body: ["challenge": challenge, "code": code, "client": "ios"])
    }

    func logout() async throws {
        try await sendEmpty("POST", "/v1/auth/logout", body: nil as String?)
    }

    func forgotPassword(email: String) async throws {
        try await sendEmpty("POST", "/v1/auth/forgot", body: ["email": email])
    }

    // MARK: Account

    func me() async throws -> Me { try await send("GET", "/v1/me") }

    func updateName(_ name: String) async throws -> Me {
        try await send("PATCH", "/v1/me", body: ["name": name])
    }

    func sessions() async throws -> [SessionInfo] {
        try await list("/v1/me/sessions")
    }

    func revokeSession(id: String) async throws {
        try await sendEmpty("DELETE", "/v1/me/sessions/\(id.pathEscaped)", body: nil as String?)
    }

    func twoFactorSetup(password: String) async throws -> TwoFactorSetup {
        try await send("POST", "/v1/me/2fa/setup", body: ["password": password])
    }

    func twoFactorEnable(code: String) async throws -> RecoveryCodes {
        try await send("POST", "/v1/me/2fa/enable", body: ["code": code])
    }

    func twoFactorDisable(password: String, code: String) async throws {
        try await sendEmpty("POST", "/v1/me/2fa/disable", body: ["password": password, "code": code])
    }

    func newRecoveryCodes(password: String, code: String) async throws -> RecoveryCodes {
        try await send("POST", "/v1/me/2fa/recovery-codes", body: ["password": password, "code": code])
    }

    func deleteAccount(password: String, code: String?) async throws {
        var body = ["password": password]
        if let code, !code.isEmpty { body["code"] = code }
        try await sendEmpty("DELETE", "/v1/me", body: body)
    }

    func tokens() async throws -> [APIToken] { try await list("/v1/tokens") }

    func createToken(_ input: TokenInput) async throws -> CreatedToken {
        try await send("POST", "/v1/tokens", body: input)
    }

    func revokeToken(id: String) async throws {
        try await sendEmpty("DELETE", "/v1/tokens/\(id.pathEscaped)", body: nil as String?)
    }

    func usage() async throws -> Usage { try await send("GET", "/v1/usage") }

    // MARK: Data

    func datasets() async throws -> [Dataset] { try await list("/v1/datasets") }

    func fields(dataset: String) async throws -> [Field] {
        try await list("/v1/datasets/\(dataset.pathEscaped)/fields")
    }

    func query(_ input: QueryInput) async throws -> QueryResult {
        try await send("POST", "/v1/query", body: input)
    }

    func patterns(_ input: PatternsInput) async throws -> PatternResult {
        try await send("POST", "/v1/patterns", body: input)
    }

    func surrounding(dataset: String, eventID: String, before: Int = 20, after: Int = 20) async throws -> [LogEvent] {
        try await list("/v1/datasets/\(dataset.pathEscaped)/events/\(eventID.pathEscaped)/surrounding",
                       query: [URLQueryItem(name: "before", value: String(before)), URLQueryItem(name: "after", value: String(after))])
    }

    func trace(dataset: String, traceID: String) async throws -> [LogEvent] {
        try await list("/v1/datasets/\(dataset.pathEscaped)/traces/\(traceID.pathEscaped)")
    }

    // MARK: Monitors

    func monitors() async throws -> [Monitor] { try await list("/v1/monitors") }

    func monitor(id: String) async throws -> Monitor { try await send("GET", "/v1/monitors/\(id.pathEscaped)") }

    func monitorHistory(id: String) async throws -> [MonitorCheck] {
        try await list("/v1/monitors/\(id.pathEscaped)/history")
    }

    func createMonitor(_ input: MonitorInput) async throws -> Monitor {
        try await send("POST", "/v1/monitors", body: input)
    }

    func updateMonitor(id: String, _ input: MonitorInput) async throws -> Monitor {
        try await send("PATCH", "/v1/monitors/\(id.pathEscaped)", body: input)
    }

    func setMonitor(id: String, enabled: Bool) async throws -> Monitor {
        try await send("PATCH", "/v1/monitors/\(id.pathEscaped)", body: MonitorEnabledPatch(enabled: enabled))
    }

    func deleteMonitor(id: String) async throws {
        try await sendEmpty("DELETE", "/v1/monitors/\(id.pathEscaped)", body: nil as String?)
    }

    func testMonitor(id: String) async throws -> MonitorTestResult {
        try await send("POST", "/v1/monitors/\(id.pathEscaped)/test", body: nil as String?)
    }

    // MARK: Live tail

    /// Streams new events. The stream ends when the server closes it or the task is cancelled.
    func tail(dataset: String, filter: String?) -> AsyncThrowingStream<LogEvent, any Error> {
        var items = [URLQueryItem(name: "dataset", value: dataset)]
        if let filter, !filter.isEmpty { items.append(URLQueryItem(name: "filter", value: filter)) }
        let request: URLRequest
        do {
            var r = try makeRequest("GET", "/v1/tail", query: items)
            r.setValue("text/event-stream", forHTTPHeaderField: "Accept")
            r.timeoutInterval = 90 // heartbeats arrive every 15 s
            request = r
        } catch {
            return AsyncThrowingStream { $0.finish(throwing: error) }
        }
        let session = session
        return AsyncThrowingStream { continuation in
            let task = Task {
                do {
                    let (bytes, response) = try await session.bytes(for: request)
                    if let http = response as? HTTPURLResponse, http.statusCode >= 300 {
                        var body = Data()
                        for try await b in bytes {
                            body.append(b)
                            if body.count > 65_536 { break }
                        }
                        throw Self.apiError(status: http.statusCode, data: body, response: http)
                    }
                    var parser = SSEParser()
                    var chunk: [UInt8] = []
                    chunk.reserveCapacity(4096)
                    for try await b in bytes {
                        chunk.append(b)
                        // Flush at each line end so events are delivered as they arrive.
                        guard b == 0x0A else { continue }
                        for m in parser.feed(chunk) where m.event == "log" || m.event == "message" {
                            if let event = try? JSONDecoder.lens.decode(LogEvent.self, from: Data(m.data.utf8)) {
                                continuation.yield(event)
                            }
                        }
                        chunk.removeAll(keepingCapacity: true)
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error is CancellationError ? nil : error.lens)
                }
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }

    // MARK: Transport

    func makeRequest(_ method: String, _ path: String, query: [URLQueryItem] = []) throws -> URLRequest {
        guard var components = URLComponents(url: baseURL, resolvingAgainstBaseURL: false) else {
            throw LensError.invalidServer("The server address is not valid.")
        }
        components.percentEncodedPath = components.percentEncodedPath.trimmingSuffix("/") + path
        if !query.isEmpty { components.queryItems = query }
        guard let url = components.url else { throw LensError.invalidServer("The server address is not valid.") }
        var r = URLRequest(url: url)
        r.httpMethod = method
        r.setValue("application/json", forHTTPHeaderField: "Accept")
        if let token { r.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization") }
        if let orgID { r.setValue(orgID, forHTTPHeaderField: "X-Lens-Org") }
        return r
    }

    private func list<T: Decodable & Sendable>(_ path: String, query: [URLQueryItem] = []) async throws -> [T] {
        let l: ItemList<T> = try await send("GET", path, query: query)
        return l.items
    }

    private func send<T: Decodable>(_ method: String, _ path: String, query: [URLQueryItem] = []) async throws -> T {
        try await send(method, path, query: query, body: nil as String?)
    }

    private func send<T: Decodable, B: Encodable>(_ method: String, _ path: String, query: [URLQueryItem] = [], body: B?) async throws -> T {
        let data = try await perform(method, path, query: query, body: body)
        do {
            return try JSONDecoder.lens.decode(T.self, from: data)
        } catch {
            throw LensError.badResponse("The server sent an answer this app does not understand.")
        }
    }

    private func sendEmpty<B: Encodable>(_ method: String, _ path: String, body: B?) async throws {
        _ = try await perform(method, path, query: [], body: body)
    }

    private func perform<B: Encodable>(_ method: String, _ path: String, query: [URLQueryItem], body: B?) async throws -> Data {
        var r = try makeRequest(method, path, query: query)
        if let body {
            r.setValue("application/json", forHTTPHeaderField: "Content-Type")
            r.httpBody = try JSONEncoder.lens.encode(body)
        }
        let data: Data
        let response: URLResponse
        do {
            (data, response) = try await session.data(for: r)
        } catch {
            throw error.lens
        }
        guard let http = response as? HTTPURLResponse else {
            throw LensError.badResponse("The server sent no HTTP answer.")
        }
        guard (200..<300).contains(http.statusCode) else {
            throw Self.apiError(status: http.statusCode, data: data, response: http)
        }
        return data
    }

    static func apiError(status: Int, data: Data, response: HTTPURLResponse) -> LensError {
        let retry = response.value(forHTTPHeaderField: "Retry-After").flatMap { Int($0) }
        if let body = try? JSONDecoder.lens.decode(APIErrorBody.self, from: data) {
            return .api(status: status, code: body.error.code, message: body.error.message,
                        hint: body.error.hint, position: body.error.position, retryAfter: retry)
        }
        if (300..<400).contains(status) {
            return .api(status: status, code: "redirect", message: "The server tried to redirect the request.",
                        hint: "Use the final address of the server, with https.", position: nil, retryAfter: nil)
        }
        return .api(status: status, code: "http_\(status)", message: "The server answered \(status).",
                    hint: "Check that the address points at a Lens server.", position: nil, retryAfter: retry)
    }
}

/// A redirect would resend the bearer token to another address, so none are followed.
private final class NoRedirects: NSObject, URLSessionTaskDelegate, Sendable {
    func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                    newRequest request: URLRequest) async -> URLRequest? {
        nil
    }
}

extension String {
    var pathEscaped: String {
        addingPercentEncoding(withAllowedCharacters: .urlPathAllowed.subtracting(CharacterSet(charactersIn: "/?#"))) ?? self
    }

    func trimmingSuffix(_ suffix: String) -> String {
        hasSuffix(suffix) ? String(dropLast(suffix.count)) : self
    }
}

extension Bundle {
    var shortVersion: String {
        object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "1.0"
    }
}
