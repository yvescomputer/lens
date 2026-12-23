import Foundation

/// What the user typed in the search box, and how it maps onto LQL.
enum SearchInput: Equatable, Sendable {
    case empty
    /// Free text, searched across the whole event.
    case text(String)
    /// A boolean expression such as `status >= 500 and path startswith "/api"`.
    case filter(String)
    /// Operators to run after the source, written starting with `|`.
    case pipeline(String)
    /// A complete query with its own source.
    case full(String)

    private static let comparison = ["==", "!=", "=~", "!~", ">=", "<=", ">", "<"]
    private static let wordOperators = ["has", "!has", "contains", "!contains", "contains_cs", "startswith", "!startswith",
                                        "endswith", "matches", "in", "!in", "in~", "between", "and", "or", "not"]
    private static let functions = ["isnull(", "isnotnull(", "isempty(", "isnotempty(", "not("]

    init(_ raw: String) {
        let s = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if s.isEmpty {
            self = .empty
            return
        }
        if s.hasPrefix("|") {
            self = .pipeline(s)
            return
        }
        let bare = LQL.withoutLiterals(s)
        let stages = LQL.stages(s)
        if s.hasPrefix("['") || (stages.count > 1 && stages[0].range(of: #"^[a-z0-9][a-z0-9_-]*$"#, options: .regularExpression) != nil) {
            self = .full(s)
            return
        }
        if Self.comparison.contains(where: bare.contains) || Self.functions.contains(where: bare.lowercased().contains) {
            self = .filter(s)
            return
        }
        let words = bare.split(whereSeparator: { $0 == " " || $0 == "\n" }).map(String.init)
        if words.count >= 3, words.dropFirst().dropLast().contains(where: { Self.wordOperators.contains($0) }) {
            self = .filter(s)
            return
        }
        self = .text(s)
    }

    var allowsTail: Bool {
        switch self {
        case .empty, .text, .filter: true
        case .pipeline, .full: false
        }
    }
}

/// Builds the LQL for the logs screen from the search box and the quick filters.
struct LogQuery: Equatable, Sendable {
    var dataset: String
    var search: String = ""
    var levels: Set<LogLevel> = []
    var services: Set<String> = []

    var input: SearchInput { SearchInput(search) }

    /// `where` stages for the quick filters, in a stable order.
    var filterStages: [String] {
        var out: [String] = []
        if !levels.isEmpty {
            out.append("where level in " + LQL.list(levels.sorted().map(\.rawValue)))
        }
        if !services.isEmpty {
            out.append("where service in " + LQL.list(services.sorted()))
        }
        return out
    }

    /// The query sent to `/v1/query`.
    var lql: String {
        let source = LQL.source(dataset)
        let filters = filterStages
        let newestFirst = "sort by _time desc"
        switch input {
        case .empty:
            return ([source] + filters + [newestFirst]).joined(separator: " | ")
        case .text(let t):
            return ([source, "search " + LQL.quote(t)] + filters + [newestFirst]).joined(separator: " | ")
        case .filter(let f):
            return ([source, "where " + f] + filters + [newestFirst]).joined(separator: " | ")
        case .pipeline(let p):
            var stages = [source] + filters + LQL.stages(String(p.dropFirst())).filter { !$0.isEmpty }
            if !Self.reshapes(stages) { stages.append(newestFirst) }
            return stages.joined(separator: " | ")
        case .full(let q):
            var stages = LQL.stages(q)
            stages.insert(contentsOf: filters, at: 1)
            return stages.joined(separator: " | ")
        }
    }

    /// The boolean expression for `/v1/tail`, or nil for no filter.
    var tailFilter: String? {
        var parts: [String] = []
        if !levels.isEmpty { parts.append("level in " + LQL.list(levels.sorted().map(\.rawValue))) }
        if !services.isEmpty { parts.append("service in " + LQL.list(services.sorted())) }
        switch input {
        case .text(let t): parts.append("message contains " + LQL.quote(t))
        case .filter(let f): parts.append(parts.isEmpty ? f : "(" + f + ")")
        case .empty, .pipeline, .full: break
        }
        return parts.isEmpty ? nil : parts.joined(separator: " and ")
    }

    /// True when the stages already order or aggregate, so adding a sort would be wrong.
    static func reshapes(_ stages: [String]) -> Bool {
        let ops = ["summarize", "count", "distinct", "sort", "order", "top", "project", "make-series"]
        return stages.contains { stage in
            let first = stage.split(separator: " ").first.map(String.init)?.lowercased() ?? ""
            return ops.contains(first)
        }
    }
}
