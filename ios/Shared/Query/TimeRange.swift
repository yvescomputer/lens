import Foundation

/// A query time range: a relative preset the server resolves, or fixed times.
enum TimeRange: Hashable, Sendable {
    case last(Preset)
    case between(Date, Date)

    enum Preset: String, CaseIterable, Sendable, Identifiable {
        case m15 = "15m", h1 = "1h", h6 = "6h", h24 = "24h", d7 = "7d", d30 = "30d"

        var id: String { rawValue }

        var seconds: TimeInterval {
            switch self {
            case .m15: 900
            case .h1: 3600
            case .h6: 6 * 3600
            case .h24: 86400
            case .d7: 7 * 86400
            case .d30: 30 * 86400
            }
        }

        var title: String {
            switch self {
            case .m15: "Last 15 minutes"
            case .h1: "Last hour"
            case .h6: "Last 6 hours"
            case .h24: "Last 24 hours"
            case .d7: "Last 7 days"
            case .d30: "Last 30 days"
            }
        }
    }

    static let `default` = TimeRange.last(.h1)

    /// `now-1h`, or an RFC 3339 time.
    var start: String {
        switch self {
        case .last(let p): "now-" + p.rawValue
        case .between(let a, _): RFC3339.string(a)
        }
    }

    var end: String {
        switch self {
        case .last: "now"
        case .between(_, let b): RFC3339.string(b)
        }
    }

    var duration: TimeInterval {
        switch self {
        case .last(let p): p.seconds
        case .between(let a, let b): max(1, b.timeIntervalSince(a))
        }
    }

    var shortLabel: String {
        switch self {
        case .last(let p): p.rawValue
        case .between(let a, let b): Format.shortRange(a, b)
        }
    }

    var title: String {
        switch self {
        case .last(let p): p.title
        case .between(let a, let b): Format.shortRange(a, b)
        }
    }

    /// A bin size for `bin(_time, …)` that gives about 60 buckets.
    var bin: String {
        let target = duration / 60
        let steps: [(TimeInterval, String)] = [
            (10, "10s"), (30, "30s"), (60, "1m"), (300, "5m"), (600, "10m"), (1800, "30m"),
            (3600, "1h"), (3 * 3600, "3h"), (6 * 3600, "6h"), (12 * 3600, "12h"), (86400, "1d"),
        ]
        return steps.first { $0.0 >= target }?.1 ?? "1d"
    }
}

/// Monitor durations like `5m`, `1h`.
enum SpanText {
    static func seconds(_ s: String) -> TimeInterval? {
        let t = s.trimmingCharacters(in: .whitespaces)
        guard let unit = t.last, let n = Double(t.dropLast()), n > 0 else { return nil }
        switch unit {
        case "s": return n
        case "m": return n * 60
        case "h": return n * 3600
        case "d": return n * 86400
        case "w": return n * 7 * 86400
        default: return nil
        }
    }

    static func isValid(_ s: String, minimum: TimeInterval = 1) -> Bool {
        guard let v = seconds(s) else { return false }
        return v >= minimum
    }
}
