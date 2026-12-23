import Foundation

#if canImport(FoundationNetworking)
    import FoundationNetworking
#endif

let maxEventBytes = 1_000_000
private let maxStringBytes = 65_536
private let cutStringBytes = 65_000
private let maxDepth = 10
private let maxCauses = 5
private let coreKeys = ["service", "env", "trace_id", "span_id"]
private let reservedKeys: Set<String> = ["_id", "_time", "level", "message"]

/// An event as the bytes of one JSON object.
struct Event {
    let time: Date
    let level: Lens.Level
    let message: String
    let json: [UInt8]
    /// Where the fields start in `json`, after the comma. Equal to its length when there are none.
    let fieldsStart: Int
}

struct Encoder: Sendable {
    /// Nil turns redaction off.
    let redactor: Redactor?

    func event(level: Lens.Level, message: String, fields: Fields, at time: Date = Date()) -> Event {
        var head = Writer(redactor: redactor)
        head.raw(#"{"_id":""#)
        head.raw(newID(at: time))
        head.raw(#"","_time":""#)
        head.raw(rfc3339(time))
        head.raw(#"","level":""#)
        head.raw(level.rawValue)
        head.raw(#"","message":"#)
        head.string(message)

        var plain: [String: Any] = [:]
        for (key, value) in fields { plain[reservedKeys.contains(key) ? "field_" + key : key] = value }
        var out = head
        out.raw(",")
        let start = out.bytes.count
        out.members(plain, depth: 1)
        if out.bytes.count == start { out.bytes.removeLast() }
        out.raw("}")
        guard out.bytes.count > maxEventBytes else {
            return Event(time: time, level: level, message: message, json: out.bytes, fieldsStart: start)
        }
        var core = plain.filter { coreKeys.contains($0.key) && $0.value is String }
        core["lens_truncated"] = true
        core["lens_bytes"] = out.bytes.count
        head.raw(",")
        head.members(core, depth: 1)
        head.raw("}")
        return Event(time: time, level: level, message: message, json: head.bytes, fieldsStart: start)
    }
}

/// Appends any value as JSON. Never fails: what cannot be converted is named instead.
private struct Writer {
    let redactor: Redactor?
    var bytes: [UInt8] = []
    /// Objects that are being written, to stop at cycles.
    var open: Set<ObjectIdentifier> = []

    init(redactor: Redactor?) {
        self.redactor = redactor
        bytes.reserveCapacity(512)
    }

    mutating func raw(_ text: String) {
        bytes.append(contentsOf: text.utf8)
    }

    mutating func members(_ fields: [String: Any], depth: Int) {
        var first = true
        for key in fields.keys.sorted() {
            if !first { raw(",") }
            first = false
            string(key)
            raw(":")
            let verdict = redactor?.verdict(key) ?? .keep
            if verdict == .redact {
                raw(#""[redacted]""#)
                continue
            }
            let start = bytes.count
            value(fields[key]!, depth: depth)
            if verdict == .counter && !isCount(bytes[start...]) {
                bytes.removeSubrange(start...)
                raw(#""[redacted]""#)
            }
        }
    }

    /// Numbers, booleans, null, objects and strings of digits may stay under a counter key.
    private func isCount(_ json: ArraySlice<UInt8>) -> Bool {
        switch json.first {
        case UInt8(ascii: "["): return false
        case UInt8(ascii: "\""):
            let parts = json.dropFirst().dropLast().split(
                separator: UInt8(ascii: "."), maxSplits: 1, omittingEmptySubsequences: false)
            return parts.allSatisfy { !$0.isEmpty && $0.allSatisfy { (48...57).contains($0) } }
        default: return true
        }
    }

    /// `depth` is the depth of the container that holds the value.
    mutating func value(_ value: Any, depth: Int) {
        // By exact type first. On Apple platforms `as?` would turn an NSNumber into any of these.
        let type = type(of: value)
        if type == String.self { return string(value as! String) }
        if type == Bool.self { return raw(value as! Bool ? "true" : "false") }
        if type == Int.self { return raw(String(value as! Int)) }
        if type == Double.self { return number(value as! Double) }
        // Not with `as?` either, because an empty array of anything casts to this.
        if type == [UInt8].self { return string("[\((value as! [UInt8]).count) bytes]") }

        switch value {
        case let value as any AnyOptional:
            if let some = value.wrapped { self.value(some, depth: depth) } else { raw("null") }
        case let value as any BinaryInteger: integer(value)
        case let value as any BinaryFloatingPoint: number(value)
        case let value as any StringProtocol: string(String(value))
        case let value as Character: string(String(value))
        case let value as Date: string(rfc3339(value))
        case let value as Data: string("[\(value.count) bytes]")
        case let value as Decimal: string("\(value)")
        case let value as UUID: string(value.uuidString.lowercased())
        case let value as URL: string(value.absoluteString)
        case let value as Duration:
            number(Double(value.components.seconds) + Double(value.components.attoseconds) / 1e18)
        case let value as JSON: json(value, depth: depth)
        case let value as any Error:
            container(depth) { $0.error(value, depth: depth + 1) }
        case let value as [String: Any]:
            container(depth) { $0.object(value, depth: depth + 1) }
        case let value as [Any]:
            container(depth) { $0.list(value, depth: depth + 1) }
        case let value as NSNumber: number(value)
        default: other(value, depth: depth)
        }
    }

    private mutating func other(_ value: Any, depth: Int) {
        let mirror = Mirror(reflecting: value)
        switch mirror.displayStyle {
        case .dictionary:
            var fields: [String: Any] = [:]
            for (_, pair) in mirror.children {
                let parts = Array(Mirror(reflecting: pair).children)
                if parts.count == 2 { fields[String(describing: parts[0].value)] = parts[1].value }
            }
            container(depth) { $0.object(fields, depth: depth + 1) }
        case .collection, .set:
            container(depth) { $0.list(mirror.children.map(\.value), depth: depth + 1) }
        case .class where !(value is any CustomStringConvertible):
            // Not through Encodable, which does not end when objects point at each other.
            let id = ObjectIdentifier(value as AnyObject)
            guard open.insert(id).inserted else { return raw(#""[circular]""#) }
            defer { open.remove(id) }
            reflect(mirror, depth: depth)
        case .class: string(String(describing: value))
        default:
            if let value = value as? any Encodable {
                guard let plain = JSON(value) else { return raw(#""[unserializable]""#) }
                json(plain, depth: depth)
            } else if !mirror.children.isEmpty && !(value is any CustomStringConvertible) {
                reflect(mirror, depth: depth)
            } else {
                string(String(describing: value))
            }
        }
    }

    /// The stored properties of a type that offers no better form, so that redaction sees its keys.
    private mutating func reflect(_ mirror: Mirror, depth: Int) {
        var fields: [String: Any] = [:]
        var level: Mirror? = mirror
        while let current = level {
            for (label, value) in current.children {
                guard let label, !label.hasPrefix("_"), !label.hasPrefix("$") else { continue }
                fields[label.hasPrefix(".") ? String(label.dropFirst()) : label] = value
            }
            level = current.superclassMirror
        }
        container(depth) { $0.object(fields, depth: depth + 1) }
    }

    private mutating func container(_ depth: Int, _ write: (inout Writer) -> Void) {
        if depth >= maxDepth { raw(#""[too deep]""#) } else { write(&self) }
    }

    private mutating func object(_ fields: [String: Any], depth: Int) {
        raw("{")
        members(fields, depth: depth)
        raw("}")
    }

    private mutating func list(_ items: [Any], depth: Int) {
        raw("[")
        for (i, item) in items.enumerated() {
            if i > 0 { raw(",") }
            value(item, depth: depth)
        }
        raw("]")
    }

    private mutating func json(_ json: JSON, depth: Int) {
        switch json {
        case .null: raw("null")
        case .bool(let v): value(v, depth: depth)
        case .int(let v): integer(v)
        case .uint(let v): integer(v)
        case .double(let v): number(v)
        case .string(let v): string(v)
        case .array(let v): value(v as [Any], depth: depth)
        case .object(let v): value(v as [String: Any], depth: depth)
        }
    }

    private mutating func error(_ error: any Error, depth: Int, causes: Int = 0) {
        let info = ErrorInfo(error)
        raw(#"{"type":"#)
        string(info.type)
        raw(#","message":"#)
        string(info.message)
        if let code = info.code {
            raw(#","code":"#)
            integer(code)
        }
        if let cause = info.cause, causes < maxCauses {
            raw(#","cause":"#)
            container(depth) { $0.error(cause, depth: depth + 1, causes: causes + 1) }
        }
        raw("}")
    }

    private mutating func integer(_ value: some BinaryInteger) {
        let fits = Int64(exactly: value) != nil || UInt64(exactly: value) != nil
        raw(fits ? "\(value)" : "\"\(value)\"")
    }

    private mutating func number(_ value: some BinaryFloatingPoint) {
        if value.isNaN {
            raw(#""NaN""#)
        } else if value.isInfinite {
            raw(value < 0 ? #""-Infinity""# : #""Infinity""#)
        } else {
            raw("\(value)")
        }
    }

    private mutating func number(_ value: NSNumber) {
        switch String(cString: value.objCType) {
        case "c", "B": raw(value.boolValue ? "true" : "false")
        case "f", "d": number(value.doubleValue)
        default: raw(value.stringValue)
        }
    }

    mutating func string(_ text: String) {
        var text = text
        let count = text.utf8.count
        guard count > maxStringBytes else { return quote(&text) }
        text.withUTF8 { utf8 in
            var end = cutStringBytes
            while utf8[end] & 0xC0 == 0x80 { end -= 1 }
            quote(utf8[..<end], suffix: "... [cut, \(count) bytes]")
        }
    }

    private mutating func quote(_ text: inout String) {
        text.withUTF8 { quote($0[...]) }
    }

    private mutating func quote(_ utf8: Slice<UnsafeBufferPointer<UInt8>>, suffix: String = "") {
        bytes.append(UInt8(ascii: "\""))
        var from = utf8.startIndex
        for i in utf8.indices {
            let byte = utf8[i]
            if byte >= 0x20 && byte != UInt8(ascii: "\"") && byte != UInt8(ascii: "\\") { continue }
            bytes.append(contentsOf: utf8[from..<i])
            from = i + 1
            switch byte {
            case UInt8(ascii: "\""): raw(#"\""#)
            case UInt8(ascii: "\\"): raw(#"\\"#)
            case UInt8(ascii: "\n"): raw(#"\n"#)
            case UInt8(ascii: "\r"): raw(#"\r"#)
            case UInt8(ascii: "\t"): raw(#"\t"#)
            default:
                raw(byte < 16 ? #"\u000"# : #"\u00"#)
                raw(String(byte, radix: 16))
            }
        }
        bytes.append(contentsOf: utf8[from...])
        raw(suffix)
        bytes.append(UInt8(ascii: "\""))
    }
}

private protocol AnyOptional {
    var wrapped: Any? { get }
}

extension Optional: AnyOptional {
    fileprivate var wrapped: Any? { self }
}

/// The result of an Encodable's own encoding, read back so that redaction and limits apply inside it.
private indirect enum JSON: Decodable {
    case null
    case bool(Bool)
    case int(Int64)
    case uint(UInt64)
    case double(Double)
    case string(String)
    case array([JSON])
    case object([String: JSON])

    init?(_ value: any Encodable) {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .custom { date, encoder in
            var container = encoder.singleValueContainer()
            try container.encode(rfc3339(date))
        }
        encoder.dataEncodingStrategy = .custom { data, encoder in
            var container = encoder.singleValueContainer()
            try container.encode("[\(data.count) bytes]")
        }
        encoder.nonConformingFloatEncodingStrategy = .convertToString(
            positiveInfinity: "Infinity", negativeInfinity: "-Infinity", nan: "NaN")
        guard let data = try? encoder.encode(value), let json = try? JSONDecoder().decode(JSON.self, from: data) else {
            return nil
        }
        self = json
    }

    init(from decoder: any Decoder) throws {
        let container = try decoder.singleValueContainer()
        if container.decodeNil() {
            self = .null
        } else if let v = try? container.decode(Bool.self) {
            self = .bool(v)
        } else if let v = try? container.decode(Int64.self) {
            self = .int(v)
        } else if let v = try? container.decode(UInt64.self) {
            self = .uint(v)
        } else if let v = try? container.decode(Double.self) {
            self = .double(v)
        } else if let v = try? container.decode(String.self) {
            self = .string(v)
        } else if let v = try? container.decode([JSON].self) {
            self = .array(v)
        } else {
            self = .object(try container.decode([String: JSON].self))
        }
    }
}

struct ErrorInfo {
    let type: String
    let message: String
    let code: Int?
    let cause: (any Error)?

    init(_ error: any Error) {
        var info: [String: Any] = [:]
        if Swift.type(of: error) is NSError.Type {
            let error = error as NSError
            (type, message, code) = (error.domain, error.localizedDescription, error.code)
            info = error.userInfo
        } else {
            type = String(reflecting: Swift.type(of: error))
            switch error {
            case let error as URLError:
                (message, code) = (error.localizedDescription, error.errorCode)
            case let error as CocoaError:
                (message, code) = (error.localizedDescription, error.errorCode)
            default:
                message = (error as? any LocalizedError)?.errorDescription ?? String(describing: error)
                code = nil
            }
            info = (error as? any CustomNSError)?.errorUserInfo ?? [:]
        }
        cause = info[NSUnderlyingErrorKey] as? any Error
    }
}

/// 32 hex characters: milliseconds since the epoch, then 80 random bits.
func newID(at time: Date) -> String {
    let milliseconds = UInt64(max(0, time.timeIntervalSince1970 * 1000))
    return hex(milliseconds << 16 | UInt64(UInt16.random(in: .min ... .max))) + hex(.random(in: .min ... .max))
}

func hex(_ value: UInt64) -> String {
    let digits = String(value, radix: 16)
    return String(repeating: "0", count: 16 - digits.count) + digits
}

/// Written by hand, because the formatters of Foundation are slow and stop at milliseconds.
func rfc3339(_ date: Date) -> String {
    let seconds = min(max(date.timeIntervalSince1970, -62_135_596_800), 253_402_300_799)  // years 1 to 9999
    var micros = Int64((seconds * 1_000_000).rounded())
    var days = micros / 86_400_000_000
    micros %= 86_400_000_000
    if micros < 0 { (micros, days) = (micros + 86_400_000_000, days - 1) }
    // Days to a date in the Gregorian calendar, counted in eras of 400 years that start in March.
    let z = days + 719_468
    let era = (z >= 0 ? z : z - 146_096) / 146_097
    let dayOfEra = z - era * 146_097
    let yearOfEra = (dayOfEra - dayOfEra / 1460 + dayOfEra / 36_524 - dayOfEra / 146_096) / 365
    let dayOfYear = dayOfEra - (365 * yearOfEra + yearOfEra / 4 - yearOfEra / 100)
    let shifted = (5 * dayOfYear + 2) / 153
    let day = dayOfYear - (153 * shifted + 2) / 5 + 1
    let month = shifted < 10 ? shifted + 3 : shifted - 9
    let year = yearOfEra + era * 400 + (month <= 2 ? 1 : 0)

    func pad(_ value: Int64, _ width: Int) -> String {
        let digits = String(value)
        return String(repeating: "0", count: max(0, width - digits.count)) + digits
    }
    let secondOfDay = micros / 1_000_000
    return "\(pad(year, 4))-\(pad(month, 2))-\(pad(day, 2))T\(pad(secondOfDay / 3600, 2)):\(pad(secondOfDay / 60 % 60, 2)):"
        + "\(pad(secondOfDay % 60, 2)).\(pad(micros % 1_000_000, 6))Z"
}
