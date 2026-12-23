import Foundation

// Types follow docs/ARCHITECTURE.md and internal/core. Keys are spelled out because
// the server mixes snake_case with `_id`/`_time`.

struct ItemList<T: Decodable & Sendable>: Decodable, Sendable {
    let items: [T]
}

// MARK: Identity

struct User: Codable, Sendable, Hashable {
    let id: String
    let email: String
    let name: String
    let twoFactor: Bool
    let createdAt: Date?

    enum CodingKeys: String, CodingKey {
        case id, email, name
        case twoFactor = "two_factor"
        case createdAt = "created_at"
    }
}

struct Org: Codable, Sendable, Hashable, Identifiable {
    let id: String
    let name: String
    let role: String
}

struct Me: Codable, Sendable, Hashable {
    let user: User
    let orgs: [Org]
}

/// Answer of login, 2FA, and email verification.
struct AuthResult: Decodable, Sendable {
    let status: String
    let user: User?
    let orgs: [Org]?
    let sessionToken: String?
    let challenge: String?

    enum CodingKeys: String, CodingKey {
        case status, user, orgs, challenge
        case sessionToken = "session_token"
    }
}

struct StatusResponse: Decodable, Sendable {
    let status: String
}

struct SessionInfo: Decodable, Sendable, Identifiable, Hashable {
    let id: String
    let client: String
    let ip: String?
    let userAgent: String?
    let createdAt: Date
    let lastSeenAt: Date?
    let current: Bool

    enum CodingKeys: String, CodingKey {
        case id, client, ip, current
        case userAgent = "user_agent"
        case createdAt = "created_at"
        case lastSeenAt = "last_seen_at"
    }
}

struct TwoFactorSetup: Decodable, Sendable {
    let secret: String
    let otpauthURI: String

    enum CodingKeys: String, CodingKey {
        case secret
        case otpauthURI = "otpauth_uri"
    }
}

struct RecoveryCodes: Decodable, Sendable {
    let recoveryCodes: [String]

    enum CodingKeys: String, CodingKey {
        case recoveryCodes = "recovery_codes"
    }
}

enum TokenScope: String, CaseIterable, Sendable, Codable {
    case ingest, query, manage

    var summary: String {
        switch self {
        case .ingest: "Send events"
        case .query: "Read events, monitors and dashboards"
        case .manage: "Change datasets, monitors and dashboards"
        }
    }
}

struct APIToken: Decodable, Sendable, Identifiable, Hashable {
    let id: String
    let name: String
    let prefix: String
    let scopes: [String]
    let datasets: [String]
    let createdAt: Date
    let lastUsedAt: Date?
    let expiresAt: Date?

    enum CodingKeys: String, CodingKey {
        case id, name, prefix, scopes, datasets
        case createdAt = "created_at"
        case lastUsedAt = "last_used_at"
        case expiresAt = "expires_at"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        name = try c.decode(String.self, forKey: .name)
        prefix = try c.decodeIfPresent(String.self, forKey: .prefix) ?? ""
        scopes = try c.decodeIfPresent([String].self, forKey: .scopes) ?? []
        datasets = try c.decodeIfPresent([String].self, forKey: .datasets) ?? []
        createdAt = try c.decode(Date.self, forKey: .createdAt)
        lastUsedAt = try c.decodeIfPresent(Date.self, forKey: .lastUsedAt)
        expiresAt = try c.decodeIfPresent(Date.self, forKey: .expiresAt)
    }
}

/// The create answer: the full token once, plus the stored fields.
struct CreatedToken: Decodable, Sendable {
    let token: String
    let id: String?
    let name: String?
}

struct TokenInput: Encodable, Sendable {
    let name: String
    let scopes: [String]
    let datasets: [String]?
    let expiresInDays: Int?

    enum CodingKeys: String, CodingKey {
        case name, scopes, datasets
        case expiresInDays = "expires_in_days"
    }
}

// MARK: Data

struct DatasetStats: Decodable, Sendable, Hashable {
    let events: Int64
    let storedBytes: Int64
    let rawBytes: Int64
    let firstEvent: Date?
    let lastEvent: Date?

    enum CodingKeys: String, CodingKey {
        case events
        case storedBytes = "stored_bytes"
        case rawBytes = "raw_bytes"
        case firstEvent = "first_event"
        case lastEvent = "last_event"
    }
}

struct Dataset: Decodable, Sendable, Hashable, Identifiable {
    let name: String
    let description: String
    let retentionDays: Int
    let createdAt: Date?
    let stats: DatasetStats?

    var id: String { name }

    enum CodingKeys: String, CodingKey {
        case name, description, stats
        case retentionDays = "retention_days"
        case createdAt = "created_at"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        name = try c.decode(String.self, forKey: .name)
        description = try c.decodeIfPresent(String.self, forKey: .description) ?? ""
        retentionDays = try c.decodeIfPresent(Int.self, forKey: .retentionDays) ?? 0
        createdAt = try c.decodeIfPresent(Date.self, forKey: .createdAt)
        stats = try c.decodeIfPresent(DatasetStats.self, forKey: .stats)
    }
}

struct Field: Decodable, Sendable, Hashable, Identifiable {
    let name: String
    let type: String
    let count: Int64
    let examples: [String]?
    var id: String { name }
}

struct Column: Decodable, Sendable, Hashable {
    let name: String
    let type: String
}

struct QueryStats: Decodable, Sendable, Hashable {
    let elapsedMS: Double
    let rowsScanned: Int64
    let bytesScanned: Int64

    enum CodingKeys: String, CodingKey {
        case elapsedMS = "elapsed_ms"
        case rowsScanned = "rows_scanned"
        case bytesScanned = "bytes_scanned"
    }
}

struct QueryResult: Decodable, Sendable {
    let dataset: String
    let start: Date?
    let end: Date?
    let columns: [Column]
    let rows: [[JSONValue]]
    let truncated: Bool
    let stats: QueryStats?
    /// Likely mistakes in a query that ran, such as a field no event has. Missing when there are none.
    let warnings: [String]?

    /// True when every row is an event (it has the core `_time` column and no aggregation reshaped it).
    var isEventList: Bool {
        let names = Set(columns.map(\.name))
        return names.contains("_time") && (names.contains("message") || names.contains("_id"))
    }

    var events: [LogEvent] {
        let names = columns.map(\.name)
        return rows.enumerated().map { LogEvent(columns: names, row: $0.element, fallbackID: "row-\($0.offset)") }
    }

    func values(in column: String) -> [JSONValue] {
        guard let i = columns.firstIndex(where: { $0.name == column }) else { return [] }
        return rows.map { i < $0.count ? $0[i] : .null }
    }
}

struct QueryInput: Encodable, Sendable {
    let query: String
    let start: String?
    let end: String?
    let limit: Int?
}

struct LogEvent: Decodable, Sendable, Hashable, Identifiable {
    let id: String
    let time: Date
    let level: LogLevel?
    let service: String?
    let message: String?
    let traceID: String?
    let spanID: String?
    let attrs: [String: JSONValue]

    enum CodingKeys: String, CodingKey {
        case id = "_id"
        case time = "_time"
        case level, service, message, attrs
        case traceID = "trace_id"
        case spanID = "span_id"
    }

    init(id: String, time: Date, level: LogLevel?, service: String?, message: String?, traceID: String? = nil, spanID: String? = nil, attrs: [String: JSONValue] = [:]) {
        self.id = id
        self.time = time
        self.level = level
        self.service = service
        self.message = message
        self.traceID = traceID
        self.spanID = spanID
        self.attrs = attrs
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        time = try c.decode(Date.self, forKey: .time)
        level = LogLevel(rawValue: try c.decodeIfPresent(String.self, forKey: .level) ?? "")
        service = try c.decodeIfPresent(String.self, forKey: .service).nonEmpty
        message = try c.decodeIfPresent(String.self, forKey: .message)
        traceID = try c.decodeIfPresent(String.self, forKey: .traceID).nonEmpty
        spanID = try c.decodeIfPresent(String.self, forKey: .spanID).nonEmpty
        attrs = try c.decodeIfPresent([String: JSONValue].self, forKey: .attrs) ?? [:]
    }

    /// Builds an event from one query row. Columns other than the core ones become attributes;
    /// an `attrs` object column is merged in as is.
    init(columns: [String], row: [JSONValue], fallbackID: String) {
        var id: String?
        var time: Date?
        var level: LogLevel?
        var service: String?
        var message: String?
        var traceID: String?
        var spanID: String?
        var attrs: [String: JSONValue] = [:]
        for (i, name) in columns.enumerated() where i < row.count {
            let v = row[i]
            switch name {
            case "_id": id = v.stringValue
            case "_time": time = v.stringValue.flatMap(RFC3339.parse)
            case "level": level = v.stringValue.flatMap(LogLevel.init(rawValue:))
            case "service": service = v.stringValue.nonEmpty
            case "message": message = v.stringValue
            case "trace_id": traceID = v.stringValue.nonEmpty
            case "span_id": spanID = v.stringValue.nonEmpty
            case "attrs":
                if let o = v.objectValue { attrs.merge(o) { a, _ in a } }
            default:
                if !v.isNull { attrs[name] = v }
            }
        }
        self.init(id: id ?? fallbackID, time: time ?? .distantPast, level: level, service: service,
                  message: message, traceID: traceID, spanID: spanID, attrs: attrs)
    }

    /// The whole event as the server would send it.
    var json: JSONValue {
        var o: [String: JSONValue] = ["_id": .string(id), "_time": .string(RFC3339.string(time))]
        if let level { o["level"] = .string(level.rawValue) }
        if let service { o["service"] = .string(service) }
        if let message { o["message"] = .string(message) }
        if let traceID { o["trace_id"] = .string(traceID) }
        if let spanID { o["span_id"] = .string(spanID) }
        if !attrs.isEmpty { o["attrs"] = .object(attrs) }
        return .object(o)
    }

    /// One line for lists: the message, or the attributes when there is none.
    var summary: String {
        if let message, !message.isEmpty { return message }
        if attrs.isEmpty { return "" }
        return JSONValue.object(attrs).compactJSON
    }
}

enum LogLevel: String, CaseIterable, Sendable, Codable, Hashable, Comparable {
    case trace, debug, info, warn, error, fatal

    var label: String { rawValue.uppercased() }

    var isProblem: Bool { self == .error || self == .fatal }

    private var rank: Int { Self.allCases.firstIndex(of: self) ?? 0 }
    static func < (a: LogLevel, b: LogLevel) -> Bool { a.rank < b.rank }
}

struct PatternsInput: Encodable, Sendable {
    let dataset: String
    let filter: String?
    let start: String?
    let end: String?
    let limit: Int?
}

struct Pattern: Decodable, Sendable, Hashable, Identifiable {
    let template: String
    let count: Int64
    let share: Double
    let levels: [String]
    let services: [String]
    let firstSeen: Date?
    let lastSeen: Date?
    let sampleID: String?
    let sample: String?
    let histogram: [Int64]

    var id: String { template }

    enum CodingKeys: String, CodingKey {
        case template, count, share, levels, services, sample, histogram
        case firstSeen = "first_seen"
        case lastSeen = "last_seen"
        case sampleID = "sample_id"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        template = try c.decode(String.self, forKey: .template)
        count = try c.decode(Int64.self, forKey: .count)
        share = try c.decodeIfPresent(Double.self, forKey: .share) ?? 0
        levels = try c.decodeIfPresent([String].self, forKey: .levels) ?? []
        services = try c.decodeIfPresent([String].self, forKey: .services) ?? []
        firstSeen = try c.decodeIfPresent(Date.self, forKey: .firstSeen)
        lastSeen = try c.decodeIfPresent(Date.self, forKey: .lastSeen)
        sampleID = try c.decodeIfPresent(String.self, forKey: .sampleID)
        sample = try c.decodeIfPresent(String.self, forKey: .sample)
        histogram = try c.decodeIfPresent([Int64].self, forKey: .histogram) ?? []
    }

    var worstLevel: LogLevel? { levels.compactMap(LogLevel.init(rawValue:)).max() }
}

struct PatternResult: Decodable, Sendable {
    let patterns: [Pattern]
    let matched: Int64
    let sampled: Bool
}

// MARK: Monitors

enum MonitorState: String, Sendable, Codable, Hashable {
    case ok, firing, error, pending

    var label: String {
        switch self {
        case .ok: "OK"
        case .firing: "Firing"
        case .error: "Error"
        case .pending: "Pending"
        }
    }
}

enum ComparisonOp: String, CaseIterable, Sendable, Codable, Hashable {
    case greater = ">"
    case greaterOrEqual = ">="
    case less = "<"
    case lessOrEqual = "<="
    case equal = "=="
}

struct MonitorNotify: Codable, Sendable, Hashable {
    var emails: [String]
    var webhook: String?

    init(emails: [String] = [], webhook: String? = nil) {
        self.emails = emails
        self.webhook = webhook
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        emails = try c.decodeIfPresent([String].self, forKey: .emails) ?? []
        webhook = try c.decodeIfPresent(String.self, forKey: .webhook).nonEmpty
    }
}

struct Monitor: Decodable, Sendable, Hashable, Identifiable {
    let id: String
    let name: String
    let query: String
    let window: String
    let interval: String
    let op: ComparisonOp
    let threshold: Double
    let notify: MonitorNotify
    let enabled: Bool
    let state: MonitorState
    let lastValue: Double?
    let lastCheckedAt: Date?
    let lastError: String?
    let stateSince: Date?

    enum CodingKeys: String, CodingKey {
        case id, name, query, window, interval, op, threshold, notify, enabled, state
        case lastValue = "last_value"
        case lastCheckedAt = "last_checked_at"
        case lastError = "last_error"
        case stateSince = "state_since"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        name = try c.decode(String.self, forKey: .name)
        query = try c.decode(String.self, forKey: .query)
        window = try c.decodeIfPresent(String.self, forKey: .window) ?? "5m"
        interval = try c.decodeIfPresent(String.self, forKey: .interval) ?? "1m"
        op = ComparisonOp(rawValue: try c.decodeIfPresent(String.self, forKey: .op) ?? ">") ?? .greater
        threshold = try c.decodeIfPresent(Double.self, forKey: .threshold) ?? 0
        notify = try c.decodeIfPresent(MonitorNotify.self, forKey: .notify) ?? MonitorNotify()
        enabled = try c.decodeIfPresent(Bool.self, forKey: .enabled) ?? true
        state = MonitorState(rawValue: try c.decodeIfPresent(String.self, forKey: .state) ?? "") ?? .pending
        lastValue = try c.decodeIfPresent(Double.self, forKey: .lastValue)
        lastCheckedAt = try c.decodeIfPresent(Date.self, forKey: .lastCheckedAt)
        lastError = try c.decodeIfPresent(String.self, forKey: .lastError).nonEmpty
        stateSince = try c.decodeIfPresent(Date.self, forKey: .stateSince)
    }

    var conditionText: String {
        "\(op.rawValue) \(JSONValue.format(threshold)) over \(window), every \(interval)"
    }
}

struct MonitorInput: Encodable, Sendable, Hashable {
    var name: String
    var query: String
    var window: String
    var interval: String
    var op: ComparisonOp
    var threshold: Double
    var notify: MonitorNotify
    var enabled: Bool
}

struct MonitorEnabledPatch: Encodable, Sendable {
    let enabled: Bool
}

struct MonitorCheck: Decodable, Sendable, Hashable, Identifiable {
    let time: Date
    let state: MonitorState
    let value: Double?
    let error: String?
    let notified: Bool

    var id: Date { time }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        time = try c.decode(Date.self, forKey: .time)
        state = MonitorState(rawValue: try c.decodeIfPresent(String.self, forKey: .state) ?? "") ?? .pending
        value = try c.decodeIfPresent(Double.self, forKey: .value)
        error = try c.decodeIfPresent(String.self, forKey: .error).nonEmpty
        notified = try c.decodeIfPresent(Bool.self, forKey: .notified) ?? false
    }

    enum CodingKeys: String, CodingKey {
        case time, state, value, error, notified
    }
}

struct MonitorTestResult: Decodable, Sendable {
    let value: Double?
    let threshold: Double
    let op: String
    let state: String
    let error: String?
}

// MARK: Usage

struct UsageLimits: Decodable, Sendable, Hashable {
    let ingestBytesMonth: Int64?
    let retentionDays: Int?
    let datasets: Int?

    enum CodingKeys: String, CodingKey {
        case ingestBytesMonth = "ingest_bytes_month"
        case retentionDays = "retention_days"
        case datasets
    }
}

struct Usage: Decodable, Sendable, Hashable {
    let period: String
    let ingestedBytes: Int64
    let ingestedEvents: Int64
    let storedBytes: Int64
    let limits: UsageLimits

    enum CodingKeys: String, CodingKey {
        case period, limits
        case ingestedBytes = "ingested_bytes"
        case ingestedEvents = "ingested_events"
        case storedBytes = "stored_bytes"
    }
}

extension Optional where Wrapped == String {
    /// nil for nil and for the empty string, which the server uses for "not set".
    var nonEmpty: String? {
        guard let s = self, !s.isEmpty else { return nil }
        return s
    }
}
