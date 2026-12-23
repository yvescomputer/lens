import Foundation

/// RFC 3339 times as the server writes them (Go's RFC3339Nano: up to nine fraction digits, `Z` or an offset).
enum RFC3339 {
    static func parse(_ text: String) -> Date? {
        var s = Substring(text.trimmingCharacters(in: .whitespaces))
        guard s.count >= 20 else { return nil }
        var fraction = 0.0
        if let dot = s.firstIndex(of: "."), s.distance(from: s.startIndex, to: dot) == 19 {
            var end = s.index(after: dot)
            while end < s.endIndex, s[end].isASCII, s[end].isNumber { end = s.index(after: end) }
            let digits = s[s.index(after: dot)..<end]
            guard !digits.isEmpty else { return nil }
            fraction = Double("0." + digits) ?? 0
            s = s[..<dot] + s[end...]
        }
        guard let base = plain.date(from: String(s).replacingOccurrences(of: "z", with: "Z")) else { return nil }
        return base.addingTimeInterval(fraction)
    }

    static func string(_ date: Date) -> String {
        withFraction.string(from: date)
    }

    nonisolated(unsafe) private static let plain: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime]
        return f
    }()

    nonisolated(unsafe) private static let withFraction: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }()
}

extension JSONDecoder {
    static let lens: JSONDecoder = {
        let d = JSONDecoder()
        d.dateDecodingStrategy = .custom { decoder in
            let c = try decoder.singleValueContainer()
            let s = try c.decode(String.self)
            guard let date = RFC3339.parse(s) else {
                throw DecodingError.dataCorruptedError(in: c, debugDescription: "Not an RFC 3339 time: \(s)")
            }
            return date
        }
        return d
    }()
}

extension JSONEncoder {
    static let lens: JSONEncoder = {
        let e = JSONEncoder()
        e.dateEncodingStrategy = .custom { date, encoder in
            var c = encoder.singleValueContainer()
            try c.encode(RFC3339.string(date))
        }
        return e
    }()
}
