import Foundation
import XCTest

@testable import Lens

/// The cases every Lens SDK runs: sdks/conformance/cases.json.
final class ConformanceTests: XCTestCase {
    typealias Object = [String: Any]

    nonisolated(unsafe) static let cases: Object = {
        let file = URL(fileURLWithPath: #filePath).appendingPathComponent("../../../../conformance/cases.json").standardized
        return try! JSONSerialization.jsonObject(with: Data(contentsOf: file)) as! Object
    }()

    func testEvents() async throws {
        let known: Set = [
            "context", "error_argument", "error_cause", "circular", "shared", "nonfinite", "date", "bytes", "throws",
        ]
        let list = Self.cases["events"] as! [Object]
        for test in list {
            let name = test["name"] as! String
            XCTAssert(known.isSuperset(of: test["requires"] as? [String] ?? []), name)
            let server = Server()
            let log = make(test, server)
            for call in test["calls"] as! [Object] {
                var logger = log
                for fields in call["with"] as? [Object] ?? [] { logger = logger.with(build(fields) as! Fields) }
                let level = Lens.Level(rawValue: call["level"] as! String)!
                let message = LensMessage(build(call["message"]!) as! String)
                let fields = call["fields"].map(build)
                scoped(call["context"] as? [Object] ?? []) {
                    if let error = fields as? any Error {
                        logger.log(level, message, error: error)
                    } else {
                        logger.log(level, message, fields as? Fields ?? [:])
                    }
                }
            }
            await log.flush()
            await log.close()
            server.stop()
            let events = server.accepted
            let expect = test["expect"] as! [Object]
            XCTAssertEqual(events.count, expect.count, name)
            XCTAssertEqual(Set(events.map { $0["_id"] as! String }).count, events.count, name)
            for (event, want) in zip(events, expect) {
                checkForm(event, name)
                compare(event.filter { !["_id", "_time"].contains($0.key) }, want, name)
            }
        }
        XCTAssertGreaterThan(list.count, 20)
    }

    func testRedactionKeys() {
        let keys = Self.cases["redaction_keys"] as! [String: [String]]
        let redactor = Redactor(extra: [])
        for key in keys["redacted"]! { XCTAssertEqual(redactor.verdict(key), .redact, key) }
        for key in keys["kept"]! { XCTAssertNotEqual(redactor.verdict(key), .redact, key) }
    }

    func testTraceparent() {
        for test in Self.cases["traceparent"] as! [Object] {
            let header = test["header"] as! String
            let trace = TraceContext(traceparent: header)
            if test["invalid"] != nil {
                XCTAssertNil(trace, header)
            } else {
                XCTAssertEqual(trace?.traceID, test["trace_id"] as? String)
                XCTAssertEqual(trace?.spanID, test["span_id"] as? String)
                XCTAssertEqual(trace?.sampled, test["sampled"] as? Bool)
            }
        }
    }

    func testTransport() async throws {
        for test in Self.cases["transport"] as! [Object] {
            let name = test["name"] as! String
            let expect = test["expect"] as! Object
            let server = Server(
                (test["server"] as? [Object] ?? []).map {
                    Server.Answer(
                        status: $0["status"] as? Int ?? 0, headers: $0["headers"] as? [String: String] ?? [:],
                        reset: $0["reset"] as? Bool ?? false, hang: $0["hang"] as? Bool ?? false)
                })
            let errors = await capturingStandardError {
                let log = make(test, server)
                var sent = 0
                for step in test["steps"] as! [Object] {
                    let start = ContinuousClock.now
                    for _ in 0..<(step["log"] as? Int ?? 0) {
                        var fields: Fields = ["n": sent]
                        if let size = step["size"] as? Int { fields["pad"] = String(repeating: "a", count: size) }
                        log.info("m", fields)
                        sent += 1
                    }
                    if step["flush"] != nil { await log.flush() }
                    if step["close"] != nil { await log.close() }
                    let limit = (step["within_ms"] as? Int).map { Double($0) / 1000 }
                    if let count = step["wait_delivered"] as? Int {
                        let arrived = await server.wait(count, seconds: limit!)
                        XCTAssert(arrived, name)
                    }
                    if let limit { XCTAssertLessThanOrEqual(start.duration(to: .now), .seconds(limit), name) }
                }
                await log.close()
            }
            server.stop()

            let requests = server.requests
            if let count = expect["requests"] as? Int { XCTAssertEqual(requests.count, count, name) }
            XCTAssertGreaterThanOrEqual(requests.count, expect["min_requests"] as? Int ?? 0, name)
            let range = expect["delivered"] as! [Int]
            XCTAssertEqual(server.events.map { $0["n"] as! Int }, Array(range[0]..<range[1]), name)
            XCTAssertEqual(server.dropped, expect["dropped"] as? Int ?? 0, name)
            for event in server.accepted where event["message"] as? String == "lens.dropped" {
                checkForm(event, name)
                XCTAssertEqual(event["level"] as? String, "warn")
                XCTAssertEqual(event["service"] as? String, "conformance")
                XCTAssertEqual(event["env"] as? String, "test")
            }
            for request in requests {
                let logged = request.events.filter { $0["message"] as? String != "lens.dropped" }.count
                XCTAssertLessThanOrEqual(logged, expect["max_batch_events"] as? Int ?? 1000, name)
                XCTAssertLessThanOrEqual(request.text.count, expect["max_batch_bytes"] as? Int ?? 1 << 20, name)
                if expect["headers"] != nil {
                    XCTAssertEqual(request.method, "POST")
                    XCTAssertEqual(request.path, "/v1/ingest/app")
                    XCTAssertEqual(request.headers["authorization"], "Bearer lens_test_token")
                    XCTAssertEqual(request.headers["content-type"], "application/x-ndjson")
                    XCTAssertEqual(request.headers["content-encoding"], "gzip")
                    XCTAssertEqual(request.headers["user-agent"], "lens-swift/\(Lens.version)")
                }
            }
            if expect["same_ids"] != nil {
                XCTAssertEqual(Set(requests.map { $0.events.map { $0["_id"] as! String } }).count, 1, name)
            }
            if let gap = expect["min_gap_ms"] as? Int {
                XCTAssertGreaterThanOrEqual(requests[0].at.duration(to: requests[1].at), .milliseconds(gap), name)
            }
            if let count = expect["warnings"] as? Int {
                XCTAssertEqual(errors.split(separator: "\n").filter { $0.hasPrefix("lens:") }.count, count, name + errors)
            }
            XCTAssertFalse(errors.contains("lens_test_token"), name)
        }
    }

    private func make(_ test: Object, _ server: Server) -> Lens {
        let config = (Self.cases["defaults"] as! Object).merging(test["config"] as? Object ?? [:]) { $1 }
        var options = Lens.Configuration(url: server.url)
        options.console = .none
        options.storage = .none
        for (key, value) in config {
            func milliseconds() -> Duration { .milliseconds(value as! Int) }
            switch key {
            case "token": options.token = value as? String
            case "dataset": options.dataset = value as? String
            case "service": options.service = value as? String
            case "env": options.env = value as? String
            case "level": options.level = Lens.Level(rawValue: value as! String)!
            case "redact": options.redaction = (value as? [String]).map { .including($0) } ?? .off
            case "flush_interval_ms": options.flushInterval = milliseconds()
            case "max_batch_events": options.maxBatchEvents = value as! Int
            case "max_queue": options.maxQueue = value as! Int
            case "retry_base_ms": options.retryBase = milliseconds()
            case "close_timeout_ms": options.closeTimeout = milliseconds()
            default: XCTFail("unknown config \(key)")
            }
        }
        return Lens(options)
    }

    private func scoped(_ contexts: [Object], _ body: () -> Void) {
        guard let first = contexts.first else { return body() }
        Lens.withContext(build(first) as! Fields) { scoped(Array(contexts.dropFirst()), body) }
    }

    private func checkForm(_ event: Object, _ name: String) {
        XCTAssertNotNil((event["_id"] as! String).range(of: "^[0-9A-Za-z_-]{16,64}$", options: .regularExpression), name)
        let time = event["_time"] as! String
        XCTAssertNotNil(time.range(of: #"^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3,}Z$"#, options: .regularExpression), name)
        XCTAssertLessThan(abs(parse(time).timeIntervalSinceNow), 60, name)
    }

    private func parse(_ time: String) -> Date {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        // The formatter takes milliseconds only.
        return formatter.date(from: String(time.prefix(23)) + "Z")!
    }

    /// The Swift value a JSON value of the case file stands for.
    private func build(_ value: Any) -> any Sendable {
        if let list = value as? [Any] { return list.map(build) }
        guard let object = value as? Object else { return scalar(value) }
        guard let type = object["$type"] as? String else { return object.mapValues(build) }
        let count = object["count"] as? Int ?? 0
        switch type {
        case "error":
            XCTAssertEqual(object["name"] as? String, "DemoError")
            return DemoError(message: object["message"] as! String, cause: object["cause"].map { build($0) as! DemoError })
        case "circular":
            let node = Node(id: object["id"] as! Int)
            node.`self` = node
            return node
        case "shared":
            let item = build(object["value"]!)
            return [item, item]
        case "nan": return Double.nan
        case "inf": return Double.infinity
        case "-inf": return -Double.infinity
        case "date": return parse(object["value"] as! String)
        case "bytes": return Data(count: object["size"] as! Int)
        case "throws": return Throws()
        case "repeat": return String(repeating: object["value"] as! String, count: count) + (object["suffix"] as? String ?? "")
        case "list": return [any Sendable](repeating: build(object["value"]!), count: count)
        case "nest":
            var nested = build(object["leaf"] ?? 1)
            for _ in 0..<(object["depth"] as! Int) { nested = ["n": nested] as Fields }
            return nested
        default: fatalError("unknown $type \(type)")
        }
    }

    private func scalar(_ value: Any) -> any Sendable {
        if value is NSNull { return String?.none }
        if let text = value as? String { return text }
        let number = value as! NSNumber
        if isBool(number) { return number.boolValue }
        return number.doubleValue == Double(number.intValue) ? number.intValue : number.doubleValue
    }

    private func isBool(_ value: Any) -> Bool {
        (value as? NSNumber).map { ["c", "B"].contains(String(cString: $0.objCType)) } ?? false
    }

    private func compare(_ got: Any?, _ want: Any, _ at: String) {
        if let want = want as? Object, let match = want["$match"] as? String {
            switch match {
            case "type_name":
                let (type, name) = (got as? String ?? "", want["value"] as! String)
                XCTAssert(type == name || type.hasSuffix("." + name), "\(at): \(type)")
            case "stack": XCTAssertNil(got, at)  // Swift errors have none
            case "time":
                XCTAssertEqual(
                    parse(got as! String).timeIntervalSince1970, parse(want["value"] as! String).timeIntervalSince1970,
                    accuracy: 0.0005, at)
            case "number": XCTAssert(((want["min"] as! Int)...(want["max"] as! Int)).contains(got as? Int ?? -1), at)
            default: XCTFail("unknown $match \(match)")
            }
        } else if let want = want as? Object, want["$type"] == nil {
            guard let got = got as? Object else { return XCTFail("\(at): not an object") }
            let expected = want.filter { ($0.value as? Object)?["$match"] as? String != "stack" }
            XCTAssertEqual(got.keys.sorted(), expected.keys.sorted(), at)
            for (key, value) in want { compare(got[key], value, "\(at).\(key)") }
        } else if let want = want as? [Any] {
            guard let got = got as? [Any] else { return XCTFail("\(at): not a list") }
            XCTAssertEqual(got.count, want.count, at)
            for (i, pair) in zip(got, want).enumerated() { compare(pair.0, pair.1, "\(at)[\(i)]") }
        } else if want is Object {
            let built = build(want)
            if let text = built as? String { XCTAssertEqual(got as? String, text, at) } else { compare(got, plain(built), at) }
        } else if want is NSNull {
            XCTAssert(got is NSNull, at)
        } else {
            XCTAssertEqual(got as? NSObject, want as? NSObject, at)
            XCTAssertEqual(isBool(got as Any), isBool(want), at)
        }
    }

    /// Built values without `$type`, in the form JSONSerialization gives.
    private func plain(_ value: Any) -> Any {
        (value as? Fields)?.mapValues(plain) ?? value
    }
}

struct DemoError: LocalizedError, CustomNSError {
    let message: String
    private let causes: [DemoError]

    init(message: String, cause: DemoError? = nil) {
        self.message = message
        causes = cause.map { [$0] } ?? []
    }

    var errorDescription: String? { message }
    var errorUserInfo: [String: Any] { causes.first.map { [NSUnderlyingErrorKey: $0] } ?? [:] }
}

final class Node: @unchecked Sendable {
    let id: Int
    var `self`: Node?

    init(id: Int) { self.id = id }
}

struct Throws: Encodable, CustomStringConvertible {
    struct Problem: Error {}
    var description: String { fatalError("asked for a description") }
    func encode(to encoder: any Swift.Encoder) throws { throw Problem() }
}
