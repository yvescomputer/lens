import Foundation

/// Text for times, counts and sizes. Times show in the device's time zone.
enum Format {
    /// `14:03:07.412` for log rows.
    static func logTime(_ date: Date) -> String {
        date.formatted(.dateTime.hour(.twoDigits(amPM: .omitted)).minute(.twoDigits).second(.twoDigits)
            .secondFraction(.fractional(3)).locale(Locale(identifier: "en_GB")))
    }

    /// `December 2026` for a usage period like `2026-12`; other text is shown as sent.
    static func month(_ period: String, locale: Locale = .current) -> String {
        let parts = period.split(separator: "-")
        guard parts.count == 2, let y = Int(parts[0]), let m = Int(parts[1]), (1...12).contains(m),
              let date = Calendar(identifier: .gregorian).date(from: DateComponents(timeZone: .gmt, year: y, month: m, day: 15))
        else { return period }
        return date.formatted(Date.FormatStyle(timeZone: .gmt).month(.wide).year().locale(locale))
    }

    /// `Dec 23` above rows when the day changes.
    static func day(_ date: Date) -> String {
        date.formatted(.dateTime.month(.abbreviated).day())
    }

    /// Full time for detail views: `2026-12-23 14:03:07.412 +01:00`.
    static func fullTime(_ date: Date, timeZone: TimeZone = .current) -> String {
        let f = DateFormatter()
        f.locale = Locale(identifier: "en_US_POSIX")
        f.timeZone = timeZone
        f.dateFormat = "yyyy-MM-dd HH:mm:ss.SSS xxx"
        return f.string(from: date)
    }

    /// `3m ago`, `2h ago`, `just now`.
    static func ago(_ date: Date, now: Date = .now) -> String {
        let s = Int(now.timeIntervalSince(date))
        if s < 0 { return "in the future" }
        if s < 10 { return "just now" }
        if s < 60 { return "\(s)s ago" }
        if s < 3600 { return "\(s / 60)m ago" }
        if s < 86400 { return "\(s / 3600)h ago" }
        return "\(s / 86400)d ago"
    }

    static func shortRange(_ a: Date, _ b: Date) -> String {
        let style = Date.FormatStyle.dateTime.month(.abbreviated).day().hour().minute()
        return a.formatted(style) + " to " + b.formatted(style)
    }

    /// `1,234` below 10,000, then `12.3k`, `4.5M`, `1.2B`.
    static func count(_ n: Int64) -> String {
        let v = Double(n)
        switch abs(v) {
        case ..<10_000: return n.formatted(.number.locale(Locale(identifier: "en_US")))
        case ..<1_000_000: return trim(v / 1_000) + "k"
        case ..<1_000_000_000: return trim(v / 1_000_000) + "M"
        default: return trim(v / 1_000_000_000) + "B"
        }
    }

    /// Bytes in powers of 1000: `512 B`, `3.4 MB`, `1.2 GB`.
    static func bytes(_ n: Int64) -> String {
        let units = ["B", "KB", "MB", "GB", "TB", "PB"]
        var v = Double(n)
        var i = 0
        while abs(v) >= 1000, i < units.count - 1 {
            v /= 1000
            i += 1
        }
        return (i == 0 ? String(Int64(v)) : trim(v)) + " " + units[i]
    }

    static func percent(_ share: Double) -> String {
        if share > 0, share < 0.001 { return "<0.1%" }
        return trim(share * 100) + "%"
    }

    static func number(_ d: Double) -> String {
        if d.rounded() == d, abs(d) < 1e15 { return Int64(d).formatted(.number.locale(Locale(identifier: "en_US"))) }
        return d.formatted(.number.precision(.fractionLength(0...3)).locale(Locale(identifier: "en_US")))
    }

    /// One decimal below 100, none above; no trailing `.0`.
    private static func trim(_ v: Double) -> String {
        let s = abs(v) < 100 ? String(format: "%.1f", v) : String(format: "%.0f", v)
        return s.hasSuffix(".0") ? String(s.dropLast(2)) : s
    }
}
