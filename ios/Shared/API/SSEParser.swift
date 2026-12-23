import Foundation

/// One server-sent event.
struct SSEMessage: Sendable, Equatable {
    var event: String
    var data: String
    var id: String?
}

/// Incremental parser for text/event-stream (WHATWG HTML, "Server-sent events").
/// Feed it bytes in any chunking; it returns the events completed by each chunk.
struct SSEParser: Sendable {
    private var line: [UInt8] = []
    private var event = ""
    private var data: [String] = []
    private var hasData = false
    private var lastID: String?
    private var lastWasCR = false

    mutating func feed(_ bytes: some Sequence<UInt8>) -> [SSEMessage] {
        var out: [SSEMessage] = []
        for b in bytes {
            if b == 0x0A, lastWasCR {
                lastWasCR = false
                continue
            }
            lastWasCR = (b == 0x0D)
            if b == 0x0A || b == 0x0D {
                if let m = processLine() { out.append(m) }
                line.removeAll(keepingCapacity: true)
            } else {
                line.append(b)
            }
        }
        return out
    }

    private mutating func processLine() -> SSEMessage? {
        if line.isEmpty { return dispatch() }
        if line.first == 0x3A { return nil } // ":" comment, used for heartbeats
        let text = String(decoding: line, as: UTF8.self)
        let field: Substring
        var value: Substring
        if let colon = text.firstIndex(of: ":") {
            field = text[..<colon]
            value = text[text.index(after: colon)...]
            if value.first == " " { value = value.dropFirst() }
        } else {
            field = Substring(text)
            value = ""
        }
        switch field {
        case "event": event = String(value)
        case "data":
            data.append(String(value))
            hasData = true
        case "id":
            if !value.contains("\0") { lastID = String(value) }
        default: break
        }
        return nil
    }

    private mutating func dispatch() -> SSEMessage? {
        defer {
            event = ""
            data.removeAll()
            hasData = false
        }
        guard hasData else { return nil }
        return SSEMessage(event: event.isEmpty ? "message" : event, data: data.joined(separator: "\n"), id: lastID)
    }
}
