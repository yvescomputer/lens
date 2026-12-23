import Foundation

/// A fake Lens API with generated data, following docs/ARCHITECTURE.md closely enough to
/// drive every screen of the app. It understands only the LQL shapes the app sends.
///
/// Accounts (any password works for none of them except the one listed):
/// - `demo@example.com` / `lens-demo-pass`: signs straight in
/// - `twofa@example.com` / `lens-demo-pass`: asks for a code; `123456` works
/// - `new@example.com` / `lens-demo-pass`: unverified; the email code is `123456`
final class MockLens: @unchecked Sendable {
    static let password = "lens-demo-pass"
    static let code = "123456"

    private let lock = NSLock()
    private let now = Date()
    private var events: [String: [MockEvent]] = [:]
    private var sessions: [String: String] = [:] // token -> email
    private var challenges: [String: String] = [:]
    private var monitors: [[String: Any]] = []
    private var tokens: [[String: Any]] = []
    private var twoFactor: Set<String> = ["twofa@example.com"]
    private var names: [String: String] = ["demo@example.com": "Ada Demo", "twofa@example.com": "Grace Demo", "new@example.com": "New Demo"]
    private var rng = SplitMix(seed: 7)
    private var tailCounter = 0

    init() {
        for (name, count) in [("web", 3000), ("worker", 1200), ("billing", 400)] {
            events[name] = generate(dataset: name, count: count)
        }
        monitors = [
            monitor(id: "mon_checkout", name: "Checkout errors", query: "['web'] | where path == \"/api/checkout\" and level == \"error\" | count",
                    op: ">", threshold: 5, state: "firing", value: 14, enabled: true),
            monitor(id: "mon_latency", name: "Slow API", query: "['web'] | summarize p95 = percentile(duration_ms, 95)",
                    op: ">", threshold: 800, state: "ok", value: 412, enabled: true),
            monitor(id: "mon_queue", name: "Worker queue depth", query: "['worker'] | where message startswith \"queue depth\" | count",
                    op: ">=", threshold: 100, state: "pending", value: nil, enabled: false),
        ]
        tokens = [
            ["id": "tok_1", "name": "Production backend", "prefix": "lens_Xq3v", "scopes": ["ingest"], "datasets": ["web"],
             "created_at": iso(now.addingTimeInterval(-40 * 86400)), "last_used_at": iso(now.addingTimeInterval(-90)), "expires_at": NSNull(), "created_by": "usr_demo"],
            ["id": "tok_2", "name": "Claude agent", "prefix": "lens_9TfA", "scopes": ["query"], "datasets": [],
             "created_at": iso(now.addingTimeInterval(-3 * 86400)), "last_used_at": NSNull(), "expires_at": iso(now.addingTimeInterval(27 * 86400)), "created_by": "usr_demo"],
        ]
    }

    // MARK: Routing

    func handle(_ r: MockHTTPServer.Request) -> MockHTTPServer.Response {
        lock.lock()
        defer { lock.unlock() }
        let p = r.path
        if p == "/healthz" { return .json(200, ["status": "ok"]) }
        if p.hasPrefix("/v1/auth/") { return auth(r) }
        guard let token = r.bearer, let email = sessions[token] else {
            return error(401, "unauthorized", "You are not signed in.", "Sign in again.")
        }
        let (key, args) = Self.route(r.method, p)
        switch key {
        case "GET v1/me": return .json(200, me(email))
        case "PATCH v1/me":
            if let n = r.json["name"] as? String { names[email] = n }
            return .json(200, me(email))
        case "DELETE v1/me":
            guard r.json["password"] as? String == Self.password else { return error(403, "wrong_password", "The password is wrong.", nil) }
            sessions = sessions.filter { $0.value != email }
            return .empty(204)
        case "GET v1/me/sessions":
            return .json(200, ["items": [
                ["id": "ses_this", "client": "ios", "ip": "127.0.0.1", "user_agent": "lens-ios/1.0", "created_at": iso(now.addingTimeInterval(-600)), "last_seen_at": iso(now), "current": true],
                ["id": "ses_web", "client": "web", "ip": "127.0.0.1", "user_agent": "Safari on macOS", "created_at": iso(now.addingTimeInterval(-86400 * 2)), "last_seen_at": iso(now.addingTimeInterval(-3600)), "current": false],
                ["id": "ses_cli", "client": "cli", "ip": "127.0.0.1", "user_agent": "lens-cli/1.0", "created_at": iso(now.addingTimeInterval(-86400 * 9)), "last_seen_at": iso(now.addingTimeInterval(-86400)), "current": false],
            ]])
        case "DELETE v1/me/sessions/*": return .empty(204)
        case "POST v1/me/2fa/setup":
            guard r.json["password"] as? String == Self.password else { return error(403, "wrong_password", "The password is wrong.", nil) }
            return .json(200, ["secret": "JBSWY3DPEHPK3PXP", "otpauth_uri": "otpauth://totp/Lens:\(email)?secret=JBSWY3DPEHPK3PXP&issuer=Lens"])
        case "POST v1/me/2fa/enable":
            guard r.json["code"] as? String == Self.code else { return error(400, "wrong_code", "That code is not valid.", "Use the current code from your app.") }
            twoFactor.insert(email)
            return .json(200, ["recovery_codes": (1...10).map { String(format: "rc%02d-7k4m-2p9x", $0) }])
        case "POST v1/me/2fa/disable":
            twoFactor.remove(email)
            return .empty(204)
        case "POST v1/me/2fa/recovery-codes":
            return .json(200, ["recovery_codes": (1...10).map { String(format: "rn%02d-5h8q-3w6z", $0) }])
        case "GET v1/tokens": return .json(200, ["items": tokens])
        case "POST v1/tokens":
            let id = "tok_\(tokens.count + 1)"
            let t: [String: Any] = ["id": id, "name": r.json["name"] ?? "token", "prefix": "lens_New\(tokens.count)", "scopes": r.json["scopes"] ?? [],
                                    "datasets": r.json["datasets"] ?? [], "created_at": iso(Date()), "last_used_at": NSNull(), "expires_at": NSNull(), "created_by": "usr_demo"]
            tokens.append(t)
            var out = t
            out["token"] = "lens_" + String(repeating: "A", count: 20) + "mockTokenValue123456789"
            return .json(201, out)
        case "DELETE v1/tokens/*":
            let id = args[0]
            tokens.removeAll { $0["id"] as? String == id }
            return .empty(204)
        case "GET v1/usage":
            return .json(200, ["period": "2026-12", "ingested_bytes": 1_840_000_000, "ingested_events": 9_412_330, "stored_bytes": 212_000_000,
                               "limits": ["ingest_bytes_month": 5_000_000_000, "retention_days": 30, "datasets": 20]])
        case "GET v1/datasets":
            return .json(200, ["items": events.keys.sorted().map(dataset)])
        case "GET v1/datasets/*/fields":
            let name = args[0]
            let n = events[name]?.count ?? 0
            return .json(200, ["items": [["name": "http.status", "type": "long", "count": n], ["name": "path", "type": "string", "count": n],
                                         ["name": "duration_ms", "type": "long", "count": n], ["name": "user.id", "type": "string", "count": n]]])
        case "GET v1/datasets/*/events/*/surrounding":
            let name = args[0]
            let id = args[1]
            guard let list = events[name], let i = list.firstIndex(where: { $0.id == id }) else { return error(404, "event_not_found", "No event with that ID.", nil) }
            let slice = list[max(0, i - 20)...min(list.count - 1, i + 20)]
            return .json(200, ["items": slice.sorted { $0.time < $1.time }.map(\.json)])
        case "GET v1/datasets/*/traces/*":
            let name = args[0]
            let trace = args[1]
            let list = (events[name] ?? []).filter { $0.traceID == trace }.sorted { $0.time < $1.time }
            return .json(200, ["items": list.map(\.json)])
        case "POST v1/query": return query(r.json)
        case "POST v1/patterns": return patterns(r.json)
        case "GET v1/tail": return tail(dataset: r.query["dataset"] ?? "web", filter: r.query["filter"] ?? "")
        case "GET v1/monitors": return .json(200, ["items": monitors])
        case "POST v1/monitors":
            var m = r.json
            m["id"] = "mon_\(monitors.count + 1)"
            m["state"] = "pending"
            m["last_value"] = NSNull()
            m["last_checked_at"] = NSNull()
            m["state_since"] = NSNull()
            m["created_at"] = iso(Date())
            monitors.append(m)
            return .json(201, m)
        case "GET v1/monitors/*":
            let id = args[0]
            guard let m = monitors.first(where: { $0["id"] as? String == id }) else { return error(404, "monitor_not_found", "No monitor with that ID.", nil) }
            return .json(200, m)
        case "PATCH v1/monitors/*":
            let id = args[0]
            guard let i = monitors.firstIndex(where: { $0["id"] as? String == id }) else { return error(404, "monitor_not_found", "No monitor with that ID.", nil) }
            for (k, v) in r.json { monitors[i][k] = v }
            return .json(200, monitors[i])
        case "DELETE v1/monitors/*":
            let id = args[0]
            monitors.removeAll { $0["id"] as? String == id }
            return .empty(204)
        case "GET v1/monitors/*/history":
            return .json(200, ["items": history(args[0])])
        case "POST v1/monitors/*/test":
            let id = args[0]
            let m = monitors.first { $0["id"] as? String == id } ?? [:]
            return .json(200, ["value": 14, "threshold": m["threshold"] ?? 0, "op": m["op"] ?? ">", "state": "firing"])
        default:
            return error(404, "not_found", "No route \(r.method) \(p).", nil)
        }
    }

    /// `GET /v1/monitors/abc/history` becomes `GET v1/monitors/*/history` with `["abc"]`.
    static func route(_ method: String, _ path: String) -> (String, [String]) {
        let parts = path.split(separator: "/").map(String.init)
        let dynamicAfter: Set<String> = ["sessions", "tokens", "datasets", "events", "traces", "monitors"]
        var key: [String] = []
        var args: [String] = []
        for (i, part) in parts.enumerated() {
            if i > 1, dynamicAfter.contains(parts[i - 1]) {
                key.append("*")
                args.append(part)
            } else {
                key.append(part)
            }
        }
        return (method + " " + key.joined(separator: "/"), args)
    }

    // MARK: Auth

    private func auth(_ r: MockHTTPServer.Request) -> MockHTTPServer.Response {
        let b = r.json
        let email = (b["email"] as? String ?? "").lowercased()
        switch r.path {
        case "/v1/auth/login":
            guard names[email] != nil, b["password"] as? String == Self.password else {
                return error(401, "invalid_credentials", "Wrong email or password.", "Check both, or reset your password.")
            }
            if email == "new@example.com" { return error(403, "email_unverified", "Confirm your email first.", "We sent a new code.") }
            if twoFactor.contains(email) {
                let c = "chl_" + String(rng.next() % 1_000_000)
                challenges[c] = email
                return .json(200, ["status": "2fa_required", "challenge": c])
            }
            return session(email, client: b["client"] as? String)
        case "/v1/auth/login/2fa":
            guard let c = b["challenge"] as? String, let email = challenges[c] else { return error(400, "challenge_expired", "The sign-in expired.", "Sign in again.") }
            guard b["code"] as? String == Self.code else { return error(400, "wrong_code", "That code is not valid.", "Use the current code from your app.") }
            challenges[c] = nil
            return session(email, client: b["client"] as? String)
        case "/v1/auth/verify-email":
            guard b["code"] as? String == Self.code else { return error(400, "wrong_code", "That code is not valid.", "Codes work for 15 minutes.") }
            if names[email] == nil { names[email] = "New Demo" }
            return session(email, client: b["client"] as? String)
        case "/v1/auth/signup":
            if names[email] == nil { names[email] = b["name"] as? String ?? "" }
            return .json(202, ["status": "verify_email"])
        case "/v1/auth/verify-email/resend", "/v1/auth/forgot":
            return .json(202, ["status": "ok"])
        case "/v1/auth/logout":
            if let t = r.bearer { sessions[t] = nil }
            return .empty(204)
        default:
            return error(404, "not_found", "No route \(r.path).", nil)
        }
    }

    private func session(_ email: String, client: String?) -> MockHTTPServer.Response {
        var out = me(email)
        out["status"] = "ok"
        if client == "ios" || client == "cli" {
            let alphabet = Array("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_")
            let token = "lenss_" + String((0..<43).map { _ in alphabet[Int(rng.next() % 64)] })
            sessions[token] = email
            out["session_token"] = token
        }
        return .json(200, out)
    }

    private func me(_ email: String) -> [String: Any] {
        ["user": ["id": "usr_demo", "email": email, "name": names[email] ?? "", "two_factor": twoFactor.contains(email), "created_at": iso(now.addingTimeInterval(-90 * 86400))],
         "orgs": [["id": "org_demo", "name": "Demo", "role": "owner"]]]
    }

    // MARK: Data

    private func dataset(_ name: String) -> [String: Any] {
        let list = events[name] ?? []
        return ["name": name, "description": "", "retention_days": 30, "created_at": iso(now.addingTimeInterval(-60 * 86400)),
                "stats": ["events": list.count, "stored_bytes": list.count * 180, "raw_bytes": list.count * 620,
                          "first_event": list.last.map { iso($0.time) as Any } ?? NSNull(), "last_event": list.first.map { iso($0.time) as Any } ?? NSNull(), "pending_in_memory": 0]]
    }

    private func query(_ b: [String: Any]) -> MockHTTPServer.Response {
        let q = b["query"] as? String ?? ""
        if let r = q.range(of: "whre") {
            return error(400, "invalid_query", "Unknown operator `whre`.", "Did you mean `where`?", position: q.utf8.distance(from: q.utf8.startIndex, to: r.lowerBound.samePosition(in: q.utf8)!))
        }
        let name = Self.match(q, #"\['([a-z0-9_-]+)'\]"#) ?? "web"
        guard let all = events[name] else { return error(404, "dataset_not_found", "No dataset \(name).", "Datasets: \(events.keys.sorted().joined(separator: ", ")).") }
        let start = parseTime(b["start"] as? String, default: now.addingTimeInterval(-3600))
        let end = parseTime(b["end"] as? String, default: Date())
        let limit = b["limit"] as? Int ?? 1000
        let rows = filter(all, q).filter { $0.time >= start && $0.time < end }
        var range: [String: Any] = ["dataset": name, "start": iso(start), "end": iso(end), "truncated": false,
                                    "stats": ["elapsed_ms": 12.4, "rows_scanned": rows.count, "bytes_scanned": rows.count * 180, "segments": 3]]
        // Like the server, warn about a compared field that no event has.
        if let field = Self.match(q, #"where ([a-z_]+) =="#), !Self.knownFields.contains(field) {
            range["warnings"] = ["No event in this dataset has the field `\(field)`, so it is null everywhere."]
        }
        if q.contains("summarize") {
            var out = range
            if q.contains("bin(_time") {
                let step = Self.binSeconds(Self.match(q, #"bin\(_time, ([0-9]+[smhd])\)"#) ?? "1h")
                var counts: [String: Int] = [:]
                for e in rows {
                    let bucket = floor(e.time.timeIntervalSince1970 / step) * step
                    counts["\(bucket)|\(e.level)", default: 0] += 1
                }
                out["columns"] = [["name": "_time", "type": "datetime"], ["name": "level", "type": "string"], ["name": "n", "type": "long"]]
                out["rows"] = counts.keys.sorted().map { k -> [Any] in
                    let parts = k.split(separator: "|")
                    return [iso(Date(timeIntervalSince1970: Double(parts[0])!)), String(parts[1]), counts[k]!]
                }
            } else if q.contains("by service") {
                var counts: [String: Int] = [:]
                for e in rows { counts[e.service, default: 0] += 1 }
                out["columns"] = [["name": "service", "type": "string"], ["name": "n", "type": "long"]]
                out["rows"] = counts.sorted { $0.value > $1.value }.map { [$0.key, $0.value] }
            } else {
                out["columns"] = [["name": "n", "type": "long"]]
                out["rows"] = [[rows.count]]
            }
            return .json(200, out)
        }
        var out = range
        out["columns"] = ["_time", "_id", "level", "service", "message", "trace_id", "span_id", "attrs"].map { ["name": $0, "type": $0 == "_time" ? "datetime" : $0 == "attrs" ? "dynamic" : "string"] }
        out["rows"] = rows.prefix(limit).map(\.row)
        out["truncated"] = rows.count > limit
        return .json(200, out)
    }

    static let knownFields: Set<String> = ["_time", "_id", "level", "service", "message", "trace_id", "span_id",
                                           "http", "path", "duration_ms", "user", "region"]

    /// Applies the filters the app writes: level/service lists, search text, `field == value`.
    private func filter(_ list: [MockEvent], _ q: String) -> [MockEvent] {
        var out = list
        if let levels = Self.match(q, #"level in \(([^)]*)\)"#) {
            let set = Set(levels.split(separator: ",").map { $0.trimmingCharacters(in: CharacterSet(charactersIn: " \"")) })
            out = out.filter { set.contains($0.level) }
        } else if let level = Self.match(q, #"level == "([a-z]+)""#) {
            out = out.filter { $0.level == level }
        }
        if let services = Self.match(q, #"service in \(([^)]*)\)"#) {
            let set = Set(services.split(separator: ",").map { $0.trimmingCharacters(in: CharacterSet(charactersIn: " \"")) })
            out = out.filter { set.contains($0.service) }
        }
        if let text = Self.match(q, #"(?:search|contains) "([^"]*)""#) {
            out = out.filter { $0.message.localizedCaseInsensitiveContains(text) }
        }
        if let path = Self.match(q, #"path == "([^"]*)""#) {
            out = out.filter { $0.path == path }
        }
        if let regex = Self.match(q, #"matches regex "((?:[^"\\]|\\.)*)""#) {
            let pattern = regex.replacingOccurrences(of: "\\\\", with: "\\")
            if let re = try? NSRegularExpression(pattern: pattern) {
                out = out.filter { re.firstMatch(in: $0.message, range: NSRange($0.message.startIndex..., in: $0.message)) != nil }
            }
        }
        return out
    }

    private func patterns(_ b: [String: Any]) -> MockHTTPServer.Response {
        let name = b["dataset"] as? String ?? "web"
        let start = parseTime(b["start"] as? String, default: now.addingTimeInterval(-3600))
        let end = parseTime(b["end"] as? String, default: Date())
        var list = (events[name] ?? []).filter { $0.time >= start && $0.time < end }
        if let f = b["filter"] as? String, !f.isEmpty { list = filter(list, f) }
        let span = max(1, end.timeIntervalSince(start))
        var groups: [String: [MockEvent]] = [:]
        for e in list { groups[e.template, default: []].append(e) }
        let limit = b["limit"] as? Int ?? 20
        let items: [[String: Any]] = groups.sorted { $0.value.count > $1.value.count }.prefix(limit).map { template, evs in
            var histo = [Int](repeating: 0, count: 24)
            for e in evs { histo[min(23, Int(e.time.timeIntervalSince(start) / span * 24))] += 1 }
            return ["template": template, "count": evs.count, "share": Double(evs.count) / Double(max(1, list.count)),
                    "levels": Array(Set(evs.map(\.level))).sorted(), "services": Array(Set(evs.map(\.service))).sorted(),
                    "first_seen": iso(evs.last!.time), "last_seen": iso(evs.first!.time), "sample_id": evs[0].id, "sample": evs[0].message, "histogram": histo]
        }
        return .json(200, ["patterns": items, "matched": list.count, "sampled": false])
    }

    private func tail(dataset: String, filter: String) -> MockHTTPServer.Response {
        .stream(interval: 0.4) { [weak self] in
            guard let self else { return [] }
            self.lock.lock()
            defer { self.lock.unlock() }
            self.tailCounter += 1
            var e = self.make(dataset: dataset, at: Date(), index: 100_000 + self.tailCounter)
            if let levels = Self.match(filter, #"level in \(([^)]*)\)"#) {
                let allowed = levels.split(separator: ",").map { $0.trimmingCharacters(in: CharacterSet(charactersIn: " \"")) }
                for _ in 0..<200 where !allowed.contains(e.level) {
                    e = self.make(dataset: dataset, at: Date(), index: 100_000 + self.tailCounter)
                }
                if !allowed.contains(e.level) { return [] }
            }
            let data = (try? JSONSerialization.data(withJSONObject: e.json, options: [.sortedKeys])) ?? Data()
            return ["event: log\ndata: " + String(decoding: data, as: UTF8.self) + "\n\n"]
        }
    }

    private func history(_ id: String) -> [[String: Any]] {
        let m = monitors.first { $0["id"] as? String == id } ?? [:]
        let threshold = m["threshold"] as? Double ?? 0
        var gen = SplitMix(seed: id.utf8.reduce(0) { $0 &* 31 &+ UInt64($1) })
        return (0..<48).map { i in
            let firing = id == "mon_checkout" && i > 40
            let v = firing ? threshold + Double(gen.next() % 12) + 1 : max(0, threshold - Double(gen.next() % 6) - 1)
            return ["time": iso(now.addingTimeInterval(Double(i - 48) * 60)), "state": firing ? "firing" : "ok", "value": v, "notified": i == 41]
        }
    }

    // MARK: Helpers

    private func monitor(id: String, name: String, query: String, op: String, threshold: Double, state: String, value: Double?, enabled: Bool) -> [String: Any] {
        ["id": id, "name": name, "query": query, "window": "5m", "interval": "1m", "op": op, "threshold": threshold,
         "notify": ["emails": ["demo@example.com"]], "enabled": enabled, "state": state, "last_value": value ?? NSNull(),
         "last_checked_at": iso(now.addingTimeInterval(-40)), "state_since": iso(now.addingTimeInterval(-1800)), "created_at": iso(now.addingTimeInterval(-86400 * 10))]
    }

    private func error(_ status: Int, _ code: String, _ message: String, _ hint: String?, position: Int? = nil) -> MockHTTPServer.Response {
        var e: [String: Any] = ["code": code, "message": message]
        if let hint { e["hint"] = hint }
        if let position { e["position"] = position }
        return .json(status, ["error": e])
    }

    private func parseTime(_ s: String?, default d: Date) -> Date {
        guard let s, !s.isEmpty else { return d }
        if s == "now" { return Date() }
        if s.hasPrefix("now-") { return Date().addingTimeInterval(-Self.binSeconds(String(s.dropFirst(4)))) }
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f.date(from: s) ?? ISO8601DateFormatter().date(from: s) ?? d
    }

    static func binSeconds(_ s: String) -> Double {
        guard let unit = s.last, let n = Double(s.dropLast()) else { return 3600 }
        switch unit {
        case "s": return n
        case "m": return n * 60
        case "h": return n * 3600
        case "d": return n * 86400
        default: return 3600
        }
    }

    static func match(_ s: String, _ pattern: String) -> String? {
        guard let re = try? NSRegularExpression(pattern: pattern),
              let m = re.firstMatch(in: s, range: NSRange(s.startIndex..., in: s)), m.numberOfRanges > 1,
              let r = Range(m.range(at: 1), in: s) else { return nil }
        return String(s[r])
    }

    private func generate(dataset: String, count: Int) -> [MockEvent] {
        // Newest first, spread over the last 24 hours with a busier recent hour.
        var out: [MockEvent] = []
        var t = now.addingTimeInterval(-2)
        for i in 0..<count {
            out.append(make(dataset: dataset, at: t, index: i))
            let gap = i < count / 5 ? 4.0 : 40.0
            t = t.addingTimeInterval(-(gap * Double(rng.next() % 100 + 50) / 100))
        }
        return out
    }

    private func make(dataset: String, at time: Date, index: Int) -> MockEvent {
        let roll = rng.next() % 100
        let level = roll < 4 ? "error" : roll < 5 ? "fatal" : roll < 14 ? "warn" : roll < 24 ? "debug" : "info"
        let shapes = MockEvent.shapes[dataset] ?? MockEvent.shapes["web"]!
        let candidates = shapes.filter { $0.levels.contains(level) }
        let shape = candidates.isEmpty ? shapes[0] : candidates[Int(rng.next() % UInt64(candidates.count))]
        let n1 = Int(rng.next() % 9000 + 100)
        let n2 = Int(rng.next() % 1900 + 3)
        let message = shape.template.replacingOccurrences(of: "<*>", with: "\(n1)", options: [], range: shape.template.range(of: "<*>"))
            .replacingOccurrences(of: "<*>", with: "\(n2)")
        return MockEvent(id: "\(dataset)_\(index)", time: time, level: level, service: shape.service, message: message, template: shape.template,
                         traceID: Self.hex(dataset, index / 3, digits: 32), path: shape.path, status: level == "error" || level == "fatal" ? 500 : 200, duration: n2, user: n1)
    }

    private func iso(_ d: Date) -> String { MockEvent.iso(d) }

    /// A stable random-looking hex ID.
    static func hex(_ salt: String, _ n: Int, digits: Int) -> String {
        var g = SplitMix(seed: salt.utf8.reduce(UInt64(n)) { $0 &* 131 &+ UInt64($1) })
        var s = ""
        while s.count < digits { s += String(format: "%016llx", g.next()) }
        return String(s.prefix(digits))
    }
}

struct MockEvent {
    let id: String
    let time: Date
    var level: String
    let service: String
    let message: String
    let template: String
    let traceID: String
    let path: String
    let status: Int
    let duration: Int
    let user: Int

    var attrs: [String: Any] {
        ["http": ["method": path.contains("checkout") ? "POST" : "GET", "status": status], "path": path, "duration_ms": duration,
         "user": ["id": "u_\(user)", "plan": user % 3 == 0 ? "team" : "free"], "region": "eu-central"]
    }

    var json: [String: Any] {
        ["_id": id, "_time": Self.iso(time), "level": level, "service": service, "message": message, "trace_id": traceID,
         "span_id": MockLens.hex(id, 0, digits: 16), "attrs": attrs]
    }

    var row: [Any] { [Self.iso(time), id, level, service, message, traceID, MockLens.hex(id, 0, digits: 16), attrs] }

    struct Shape {
        let service: String
        let template: String
        let path: String
        let levels: Set<String>
    }

    static let shapes: [String: [Shape]] = [
        "web": [
            Shape(service: "api", template: "GET /api/orders/<*> 200 in <*> ms", path: "/api/orders", levels: ["info", "debug"]),
            Shape(service: "api", template: "user <*> signed in from <*> devices", path: "/api/session", levels: ["info"]),
            Shape(service: "api", template: "POST /api/checkout 500: payment provider timeout after <*> ms", path: "/api/checkout", levels: ["error", "fatal"]),
            Shape(service: "api", template: "slow query on orders took <*> ms for <*> rows", path: "/api/orders", levels: ["warn"]),
            Shape(service: "edge", template: "cache miss for key product:<*> (<*> bytes)", path: "/products", levels: ["debug", "info"]),
            Shape(service: "edge", template: "rate limit hit for token lens_<*> after <*> requests", path: "/api/ingest", levels: ["warn"]),
            Shape(service: "auth", template: "session <*> refreshed in <*> ms", path: "/api/session", levels: ["info", "debug"]),
            Shape(service: "auth", template: "login failed for user <*>: wrong password, attempt <*>", path: "/api/login", levels: ["warn", "error"]),
        ],
        "worker": [
            Shape(service: "jobs", template: "job <*> finished in <*> ms", path: "/jobs", levels: ["info", "debug"]),
            Shape(service: "jobs", template: "job <*> failed: connection reset by peer after <*> ms", path: "/jobs", levels: ["error", "fatal"]),
            Shape(service: "queue", template: "queue depth <*> with <*> workers", path: "/queue", levels: ["info", "warn"]),
        ],
        "billing": [
            Shape(service: "invoices", template: "invoice <*> created for <*> EUR", path: "/invoices", levels: ["info", "debug"]),
            Shape(service: "charges", template: "charge declined for customer <*>: code <*>", path: "/charges", levels: ["warn", "error", "fatal"]),
        ],
    ]

    static func iso(_ d: Date) -> String { formatter.string(from: d) }

    nonisolated(unsafe) private static let formatter: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }()
}

/// Small deterministic generator so every run shows the same data.
struct SplitMix {
    var state: UInt64
    init(seed: UInt64) { state = seed }
    mutating func next() -> UInt64 {
        state &+= 0x9E37_79B9_7F4A_7C15
        var z = state
        z = (z ^ (z >> 30)) &* 0xBF58_476D_1CE4_E5B9
        z = (z ^ (z >> 27)) &* 0x94D0_49BB_1331_11EB
        return z ^ (z >> 31)
    }
}
