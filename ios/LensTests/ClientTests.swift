import Foundation
import Testing
@testable import Lens

/// Answers requests from a closure, and records them.
final class StubProtocol: URLProtocol, @unchecked Sendable {
    struct Reply {
        var status = 200
        var headers: [String: String] = ["Content-Type": "application/json"]
        var body = Data()
    }

    nonisolated(unsafe) static var handler: (URLRequest) -> Reply = { _ in Reply() }
    nonisolated(unsafe) static var requests: [URLRequest] = []

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        var r = request
        if r.httpBody == nil, let stream = r.httpBodyStream {
            stream.open()
            var data = Data()
            var buf = [UInt8](repeating: 0, count: 4096)
            while stream.hasBytesAvailable {
                let n = stream.read(&buf, maxLength: buf.count)
                if n <= 0 { break }
                data.append(buf, count: n)
            }
            stream.close()
            r.httpBody = data
        }
        Self.requests.append(r)
        let reply = Self.handler(r)
        let response = HTTPURLResponse(url: r.url!, statusCode: reply.status, httpVersion: "HTTP/1.1", headerFields: reply.headers)!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: reply.body)
        client?.urlProtocolDidFinishLoading(self)
    }

    override func stopLoading() {}
}

@Suite(.serialized)
struct ClientTests {
    private func client(token: String? = "lenss_test", org: String? = "org_1", _ handler: @escaping (URLRequest) -> StubProtocol.Reply) -> LensClient {
        StubProtocol.requests = []
        StubProtocol.handler = handler
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubProtocol.self]
        return LensClient(baseURL: URL(string: "https://lens.example.com")!, token: token, orgID: org, session: URLSession(configuration: config))
    }

    private func json(_ s: String, status: Int = 200, headers: [String: String] = [:]) -> StubProtocol.Reply {
        StubProtocol.Reply(status: status, headers: ["Content-Type": "application/json"].merging(headers) { $1 }, body: Data(s.utf8))
    }

    private func body(_ r: URLRequest) -> [String: Any] {
        (try? JSONSerialization.jsonObject(with: r.httpBody ?? Data())) as? [String: Any] ?? [:]
    }

    @Test func loginSendsIOSClientAndNoAuthHeaderWhenSignedOut() async throws {
        let c = client(token: nil, org: nil) { _ in
            self.json(#"{"status":"ok","user":{"id":"u","email":"a@b.c","name":"A","two_factor":false,"created_at":"2026-01-01T00:00:00Z"},"orgs":[{"id":"o","name":"O","role":"owner"}],"session_token":"lenss_abc"}"#)
        }
        let r = try await c.login(email: "a@b.c", password: "pw")
        #expect(r.sessionToken == "lenss_abc")
        #expect(r.orgs?.first?.id == "o")
        let req = try #require(StubProtocol.requests.first)
        #expect(req.httpMethod == "POST")
        #expect(req.url?.path == "/v1/auth/login")
        #expect(req.value(forHTTPHeaderField: "Authorization") == nil)
        #expect(body(req)["client"] as? String == "ios")
        #expect(body(req)["email"] as? String == "a@b.c")
    }

    @Test func twoFactorChallenge() async throws {
        let c = client(token: nil) { _ in self.json(#"{"status":"2fa_required","challenge":"chl_1"}"#) }
        let r = try await c.login(email: "a@b.c", password: "pw")
        #expect(r.status == "2fa_required")
        #expect(r.challenge == "chl_1")
        #expect(r.sessionToken == nil)
    }

    @Test func sessionHeaders() async throws {
        let c = client { _ in self.json(#"{"items":[]}"#) }
        _ = try await c.datasets()
        let req = try #require(StubProtocol.requests.first)
        #expect(req.value(forHTTPHeaderField: "Authorization") == "Bearer lenss_test")
        #expect(req.value(forHTTPHeaderField: "X-Lens-Org") == "org_1")
        #expect(req.value(forHTTPHeaderField: "Accept") == "application/json")
    }

    @Test func apiErrorsCarryCodeHintPositionAndRetryAfter() async throws {
        let c = client { _ in
            self.json(#"{"error":{"code":"invalid_query","message":"Unknown operator `whre`.","hint":"Did you mean `where`?","position":10}}"#, status: 400)
        }
        await #expect(throws: LensError.api(status: 400, code: "invalid_query", message: "Unknown operator `whre`.", hint: "Did you mean `where`?", position: 10, retryAfter: nil)) {
            _ = try await c.query(QueryInput(query: "['web'] | whre x", start: nil, end: nil, limit: nil))
        }
        let limited = client { _ in self.json(#"{"error":{"code":"rate_limited","message":"Too many requests."}}"#, status: 429, headers: ["Retry-After": "7"]) }
        do {
            _ = try await limited.me()
            Issue.record("expected an error")
        } catch let e as LensError {
            #expect(e.code == "rate_limited")
            #expect(e.hint == "Try again in 7 s.")
        }
    }

    @Test func unauthorizedAndNonJSONErrors() async throws {
        let c = client { _ in self.json(#"{"error":{"code":"unauthorized","message":"Session ended."}}"#, status: 401) }
        do {
            _ = try await c.me()
            Issue.record("expected an error")
        } catch let e as LensError {
            #expect(e.isUnauthorized)
        }
        let html = client { _ in StubProtocol.Reply(status: 502, headers: ["Content-Type": "text/html"], body: Data("<html>".utf8)) }
        do {
            _ = try await html.me()
            Issue.record("expected an error")
        } catch let e as LensError {
            #expect(e.code == "http_502")
        }
    }

    @Test func queryRowsBecomeEvents() async throws {
        let c = client { _ in
            self.json(#"""
            {"dataset":"web","start":"2026-12-23T11:00:00Z","end":"2026-12-23T12:00:00Z","truncated":true,
             "stats":{"elapsed_ms":3.5,"rows_scanned":10,"bytes_scanned":2048,"segments":1},
             "columns":[{"name":"_time","type":"datetime"},{"name":"_id","type":"string"},{"name":"level","type":"string"},
                        {"name":"service","type":"string"},{"name":"message","type":"string"},{"name":"trace_id","type":"string"},
                        {"name":"attrs","type":"dynamic"},{"name":"http.status","type":"long"}],
             "rows":[["2026-12-23T11:59:59.123456789Z","e1","error","api","boom","",{"user":{"id":"u1"},"big":9007199254740993},500]]}
            """#)
        }
        let r = try await c.query(QueryInput(query: "['web']", start: "now-1h", end: "now", limit: 10))
        #expect(r.isEventList)
        #expect(r.truncated)
        let e = try #require(r.events.first)
        #expect(e.id == "e1")
        #expect(e.level == .error)
        #expect(e.service == "api")
        #expect(e.traceID == nil)
        #expect(e.attrs["http.status"] == .int(500))
        #expect(e.attrs["big"] == .int(9_007_199_254_740_993))
        #expect(e.attrs["user"] == .object(["id": .string("u1")]))
        let sent = try #require(StubProtocol.requests.first)
        #expect(body(sent)["start"] as? String == "now-1h")
        #expect(body(sent)["limit"] as? Int == 10)
    }

    @Test func aggregationIsNotAnEventList() async throws {
        let c = client { _ in
            self.json(#"{"dataset":"web","columns":[{"name":"service","type":"string"},{"name":"n","type":"long"}],"rows":[["api",3]],"truncated":false}"#)
        }
        let r = try await c.query(QueryInput(query: "x", start: nil, end: nil, limit: nil))
        #expect(!r.isEventList)
        #expect(r.values(in: "n") == [.int(3)])
        #expect(r.values(in: "missing").isEmpty)
    }

    @Test func monitorsDecodeAndPatch() async throws {
        let c = client { req in
            if req.httpMethod == "PATCH" {
                return self.json(#"{"id":"m1","name":"M","query":"q","window":"5m","interval":"1m","op":">=","threshold":2,"notify":{"emails":[]},"enabled":false,"state":"ok","last_value":null,"last_checked_at":null,"state_since":null,"created_at":"2026-01-01T00:00:00Z"}"#)
            }
            return self.json(#"{"items":[{"id":"m1","name":"M","query":"q","window":"5m","interval":"1m","op":">","threshold":1.5,"notify":{"emails":["a@b.c"],"webhook":"https://h.example.com"},"enabled":true,"state":"firing","last_value":3,"last_checked_at":"2026-12-23T12:00:00Z","state_since":"2026-12-23T11:00:00Z","created_at":"2026-01-01T00:00:00Z"}]}"#)
        }
        let list = try await c.monitors()
        let m = try #require(list.first)
        #expect(m.state == .firing)
        #expect(m.op == .greater)
        #expect(m.threshold == 1.5)
        #expect(m.lastValue == 3)
        #expect(m.notify.webhook == "https://h.example.com")
        let off = try await c.setMonitor(id: "m1", enabled: false)
        #expect(!off.enabled)
        #expect(off.op == .greaterOrEqual)
        let patch = try #require(StubProtocol.requests.last)
        #expect(patch.url?.path == "/v1/monitors/m1")
        #expect(body(patch).keys.sorted() == ["enabled"])
    }

    @Test func pathsAreEscaped() async throws {
        let c = client { _ in self.json(#"{"items":[]}"#) }
        _ = try await c.surrounding(dataset: "web", eventID: "a/b c")
        let req = try #require(StubProtocol.requests.first)
        #expect(req.url?.absoluteString == "https://lens.example.com/v1/datasets/web/events/a%2Fb%20c/surrounding?before=20&after=20")
    }

    @Test func tokenCreateRevealsOnce() async throws {
        let c = client { _ in self.json(#"{"token":"lens_abc","id":"t1","name":"CI","prefix":"lens_abc","scopes":["ingest"],"datasets":[],"created_at":"2026-12-23T12:00:00Z"}"#) }
        let t = try await c.createToken(TokenInput(name: "CI", scopes: ["ingest"], datasets: nil, expiresInDays: 30))
        #expect(t.token == "lens_abc")
        let sent = body(try #require(StubProtocol.requests.first))
        #expect(sent["expires_in_days"] as? Int == 30)
        #expect(sent["datasets"] == nil)
    }

    @Test func tailParsesServerSentEvents() async throws {
        let stream = ": connected\n\nevent: log\ndata: {\"_id\":\"e1\",\"_time\":\"2026-12-23T12:00:00Z\",\"level\":\"warn\",\"message\":\"hi\"}\n\n: heartbeat\n\nevent: log\ndata: {\"_id\":\"e2\",\"_time\":\"2026-12-23T12:00:01Z\"}\n\n"
        let c = client { _ in StubProtocol.Reply(status: 200, headers: ["Content-Type": "text/event-stream"], body: Data(stream.utf8)) }
        var got: [LogEvent] = []
        for try await e in c.tail(dataset: "web", filter: "level in (\"warn\")") { got.append(e) }
        #expect(got.map(\.id) == ["e1", "e2"])
        #expect(got.first?.level == .warn)
        let req = try #require(StubProtocol.requests.first)
        let items = URLComponents(url: req.url!, resolvingAgainstBaseURL: false)?.queryItems ?? []
        #expect(items.first { $0.name == "dataset" }?.value == "web")
        #expect(items.first { $0.name == "filter" }?.value == "level in (\"warn\")")
        #expect(req.value(forHTTPHeaderField: "Accept") == "text/event-stream")
    }

    @Test func tailReportsHTTPErrors() async throws {
        let c = client { _ in self.json(#"{"error":{"code":"dataset_not_found","message":"No dataset x."}}"#, status: 404) }
        do {
            for try await _ in c.tail(dataset: "x", filter: nil) {}
            Issue.record("expected an error")
        } catch let e as LensError {
            #expect(e.code == "dataset_not_found")
        }
    }
}

struct ModelTests {
    @Test func eventJSONRoundTrip() throws {
        let e = LogEvent(id: "e1", time: Date(timeIntervalSince1970: 1_766_491_387.5), level: .info, service: "api", message: "m",
                         traceID: "t", attrs: ["n": .int(1)])
        let decoded = try JSONDecoder.lens.decode(LogEvent.self, from: Data(e.json.compactJSON.utf8))
        #expect(decoded == e)
    }

    @Test func queryWarningsDecode() throws {
        let body = #"{"dataset":"shop","columns":[{"name":"Count","type":"long"}],"rows":[[0]],"truncated":false,"warnings":["No event in this dataset has the field `x`, so it is null everywhere."]}"#
        let result = try JSONDecoder.lens.decode(QueryResult.self, from: Data(body.utf8))
        #expect(result.warnings == ["No event in this dataset has the field `x`, so it is null everywhere."])
        let without = try JSONDecoder.lens.decode(QueryResult.self, from: Data(#"{"dataset":"shop","columns":[],"rows":[],"truncated":false}"#.utf8))
        #expect(without.warnings == nil)
    }

    @Test func inlineCodeLosesItsBackticks() {
        let text = AttributedString(inline: "Unknown operator `whre`.")
        #expect(String(text.characters) == "Unknown operator whre.")
        #expect(String(AttributedString(inline: "no markup").characters) == "no markup")
    }

    @Test func emptyStringsAreUnset() throws {
        let e = try JSONDecoder.lens.decode(LogEvent.self, from: Data(#"{"_id":"x","_time":"2026-12-23T12:00:00Z","service":"","trace_id":"","level":"nonsense"}"#.utf8))
        #expect(e.service == nil)
        #expect(e.traceID == nil)
        #expect(e.level == nil)
    }

    @Test func usageWithNullLimits() throws {
        let u = try JSONDecoder.lens.decode(Usage.self, from: Data(#"{"period":"2026-12","ingested_bytes":1,"ingested_events":2,"stored_bytes":3,"limits":{"ingest_bytes_month":null,"retention_days":30,"datasets":null}}"#.utf8))
        #expect(u.limits.ingestBytesMonth == nil)
        #expect(u.limits.retentionDays == 30)
    }

    @Test func jsonValueTypes() throws {
        let v = try JSONDecoder().decode(JSONValue.self, from: Data(#"{"a":[1,2.5,"x",true,null]}"#.utf8))
        #expect(v == .object(["a": .array([.int(1), .double(2.5), .string("x"), .bool(true), .null])]))
        #expect(v.compactJSON == #"{"a":[1,2.5,"x",true,null]}"#)
    }

    @Test func jsonTreePaths() {
        let nodes = JSONNode.children(of: .object(["http": .object(["status": .int(500)]), "tags": .array([.string("a")])]), path: "")
        #expect(nodes.map(\.id) == ["http", "tags"])
        #expect(nodes[0].children?.first?.id == "http.status")
        #expect(nodes[0].children?.first?.fieldPath == "http.status")
        #expect(nodes[1].children?.first?.id == "tags[0]")
        #expect(nodes[1].children?.first?.fieldPath == nil)
    }
}
