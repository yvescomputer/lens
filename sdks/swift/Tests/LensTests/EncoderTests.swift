import Foundation
import XCTest

@testable import Lens

#if canImport(FoundationNetworking)
    import FoundationNetworking
#endif

final class EncoderTests: XCTestCase {
    private func encode(_ value: any Sendable, extra: [String] = []) -> NSObject? {
        encode(all: ["v": value], extra: extra)["v"]
    }

    private func encode(all fields: Fields, extra: [String] = []) -> [String: NSObject] {
        let event = Encoder(redactor: Redactor(extra: extra)).event(level: .info, message: "m", fields: fields)
        return try! JSONSerialization.jsonObject(with: Data(event.json)) as! [String: NSObject]
    }

    func testValues() {
        enum Plan: String, Encodable { case pro }
        enum Place {
            case here
            case room(number: Int)
        }
        struct User: Encodable {
            var name = "ann"
            var password = "hunter2"
            var active = true
            var balance = 1.5
            var joined = Date(timeIntervalSince1970: 0)
            var manager: String?
            var visits: UInt64 = .max
        }
        struct Point { let x = 1, y = 2, secret = "s" }
        struct Described: CustomStringConvertible { var description: String { "described" } }

        let cases: [(any Sendable, Any)] = [
            (Int8(-3), -3), (UInt64.max, UInt64.max), (Float(0.1), 0.1), (1e300, 1e300), (true, true),
            ("sub/str".dropFirst(4), "str"), (Character("é"), "é"), (Decimal(string: "1.10")!, "1.1"),
            (Int?.none, NSNull()), (Int?.some(5), 5), (Int??.some(.none), NSNull()),
            (URL(string: "https://example.com/a?b=c")!, "https://example.com/a?b=c"),
            (UUID(uuidString: "E621E1F8-C36C-495A-93FC-0C247A3E6E5F")!, "e621e1f8-c36c-495a-93fc-0c247a3e6e5f"),
            ([UInt8](repeating: 1, count: 3), "[3 bytes]"), (Duration.milliseconds(1500), 1.5),
            ([1, nil, 3], [1, NSNull(), 3] as [Any]), (Set([7]), [7]), ([1: "a"], ["1": "a"]), ([String: Int](), [String: Any]()),
            (["a": ["b": ["token": "x"]]], ["a": ["b": ["token": "[redacted]"]]]),
            (Plan.pro, "pro"), (Place.here, "here"), (Place.room(number: 4), ["room": ["number": 4]]),
            (
                User(),
                [
                    "name": "ann", "password": "[redacted]", "active": true, "balance": 1.5,
                    "joined": "1970-01-01T00:00:00.000000Z", "visits": UInt64.max,
                ] as [String: Any]
            ),
            (Point(), ["x": 1, "y": 2, "secret": "[redacted]"] as [String: Any]), (Described(), "described"),
            ([User](), [Any]()), ((1, "two"), ["0": 1, "1": "two"] as [String: Any]),
        ]
        for (value, want) in cases { XCTAssertEqual(encode(value), want as? NSObject, "\(type(of: value))") }
        let json = Encoder(redactor: nil).event(level: .info, message: "m", fields: ["on": true, "one": 1, "user": User()]).json
        let text = String(decoding: json, as: UTF8.self)
        XCTAssert(text.contains(#""on":true,"one":1,"#), text)
        XCTAssert(text.contains(#""active":true"#), text)
        XCTAssert(text.contains(#""password":"hunter2""#), text)
    }

    func testControlCharacters() {
        let all = String(String.UnicodeScalarView((0..<128).map { Unicode.Scalar($0)! })) + "\u{2028}é\u{1F30D}"
        XCTAssertEqual(encode(all), all as NSString as NSObject)
    }

    func testReservedKeysDoNotCollide() {
        let event = encode(all: ["level": "mine", "field_level": "also", "message": 1])
        XCTAssertEqual(event["level"], "info" as NSString)
        XCTAssertEqual(event["message"], "m" as NSString)
        XCTAssertNotNil(event["field_level"])
    }

    func testCounters() {
        let event = encode(all: [
            "max_tokens": "12", "tokens": "1.5", "token_count": "12a", "used_tokens": ["a"], "tokens_used": ".",
        ])
        XCTAssertEqual(event["max_tokens"], "12" as NSString)
        XCTAssertEqual(event["tokens"], "1.5" as NSString)
        for key in ["token_count", "used_tokens", "tokens_used"] { XCTAssertEqual(event[key], "[redacted]" as NSString, key) }
    }

    func testErrors() {
        enum Problem: Error { case notFound(id: Int) }
        XCTAssertEqual((encode(Problem.notFound(id: 4)) as? [String: String])?["message"], "notFound(id: 4)")

        let inner = NSError(domain: "inner", code: 2)
        let outer = NSError(
            domain: "NSURLErrorDomain", code: -1009,
            userInfo: [NSLocalizedDescriptionKey: "offline", NSUnderlyingErrorKey: inner])
        let error = encode(outer) as? [String: Any]
        XCTAssertEqual(error?["type"] as? String, "NSURLErrorDomain")
        XCTAssertEqual(error?["message"] as? String, "offline")
        XCTAssertEqual(error?["code"] as? Int, -1009)
        XCTAssertEqual((error?["cause"] as? [String: Any])?["type"] as? String, "inner")

        let url = encode(URLError(.timedOut)) as? [String: Any]
        XCTAssertEqual(url?["code"] as? Int, URLError.Code.timedOut.rawValue)

        var chain = DemoError(message: "0")
        for n in 1...20 { chain = DemoError(message: "\(n)", cause: chain) }
        var (depth, node) = (0, encode(chain) as? [String: Any])
        while let current = node { (depth, node) = (depth + 1, current["cause"] as? [String: Any]) }
        XCTAssertEqual(depth, 6)
    }

    func testDates() {
        for (seconds, want) in [
            (0.0, "1970-01-01T00:00:00.000000Z"), (951_782_400, "2000-02-29T00:00:00.000000Z"),
            (-1, "1969-12-31T23:59:59.000000Z"), (4_107_542_399.5, "2100-02-28T23:59:59.500000Z"),
            (-.infinity, "0001-01-01T00:00:00.000000Z"), (.infinity, "9999-12-31T23:59:59.000000Z"),
        ] {
            XCTAssertEqual(rfc3339(Date(timeIntervalSince1970: seconds)), want)
        }
        let formatter = ISO8601DateFormatter()  // switches to the Julian calendar before 1582, RFC 3339 does not
        for _ in 0..<2000 {
            let date = Date(timeIntervalSince1970: Double(Int.random(in: -12_000_000_000...100_000_000_000)))
            XCTAssertEqual(rfc3339(date).replacingOccurrences(of: ".000000", with: ""), formatter.string(from: date))
        }
    }

    func testIDsAreUniqueAndSortByTime() {
        XCTAssertEqual(Set((0..<10_000).map { _ in newID(at: Date()) }).count, 10_000)
        XCTAssertLessThan(newID(at: Date(timeIntervalSince1970: 1)), newID(at: Date()))
    }

    func testRetryAfter() {
        XCTAssertEqual(retryAfter("7"), .seconds(7))
        XCTAssertEqual(retryAfter("999"), .seconds(60))
        XCTAssertEqual(retryAfter("Thu, 01 Jan 1970 00:00:00 GMT"), .zero)
        XCTAssertEqual(retryAfter("Thu, 01 Jan 2099 00:00:00 GMT"), .seconds(60))
        XCTAssertNil(retryAfter("soon"))
        XCTAssertNil(retryAfter(nil))
    }

    func testMessagePrivacy() {
        let (email, id, nickname) = ("a@example.com", 42, String?.none)
        let message: LensMessage = "user \(id) \(email, privacy: .private) \(nickname) \(Optional(3))"
        XCTAssertEqual(message.text, "user 42 [redacted] nil 3")
    }
}
