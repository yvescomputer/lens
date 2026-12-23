/// Decides by key which values are secrets. See the rules in sdks/conformance/README.md.
final class Redactor: Sendable {
    enum Verdict {
        case keep, redact
        /// Looks like a secret but counts something, such as max_tokens.
        case counter
    }

    private let extra: Set<String>
    private let known = Locked<[String: Verdict]>([:])

    init(extra: [String]) {
        self.extra = Set(extra.map { $0.lowercased() })
    }

    func verdict(_ key: String) -> Verdict {
        if let verdict = known.withLock({ $0[key] }) { return verdict }
        let lower = key.lowercased()
        let verdict: Verdict
        if extra.contains(lower) {
            verdict = .redact
        } else {
            let bytes = Array(lower.utf8)
            verdict = !Self.hasSecret(bytes) ? .keep : Self.hasSecret(Self.withoutCounters(bytes)) ? .redact : .counter
        }
        known.withLock {
            if $0.count >= 4096 { $0.removeAll() }  // keys can come from user input
            $0[key] = verdict
        }
        return verdict
    }

    /// Words, and pairs of words that may have a `-` or `_` between them.
    private static let secrets: [([UInt8], [UInt8])] = [
        ("password", ""), ("passwd", ""), ("secret", ""), ("token", ""), ("authorization", ""), ("cookie", ""),
        ("api", "key"), ("private", "key"), ("credit", "card"),
    ].map { (Array($0.0.utf8), Array($0.1.utf8)) }

    private static let counters: [([UInt8], [UInt8])] = [
        ("tokens", ""), ("token", "count"), ("token", "usage"), ("token", "limit"), ("token", "budget"),
    ].map { (Array($0.0.utf8), Array($0.1.utf8)) }

    private static func hasSecret(_ key: [UInt8]) -> Bool {
        key.indices.contains { match(secrets, in: key, at: $0) != nil }
    }

    private static func withoutCounters(_ key: [UInt8]) -> [UInt8] {
        var rest: [UInt8] = []
        var i = 0
        while i < key.count {
            if let end = match(counters, in: key, at: i) {
                i = end
            } else {
                rest.append(key[i])
                i += 1
            }
        }
        return rest
    }

    /// The end of the first pattern that matches at `start`.
    private static func match(_ patterns: [([UInt8], [UInt8])], in key: [UInt8], at start: Int) -> Int? {
        for (first, second) in patterns where key[start...].starts(with: first) {
            var end = start + first.count
            if second.isEmpty { return end }
            if end < key.count, key[end] == UInt8(ascii: "-") || key[end] == UInt8(ascii: "_") { end += 1 }
            if key[end...].starts(with: second) { return end + second.count }
        }
        return nil
    }
}
