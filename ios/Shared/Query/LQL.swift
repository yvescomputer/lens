import Foundation

enum LQL {
    /// A double-quoted LQL string literal.
    static func quote(_ s: String) -> String {
        var out = "\""
        for ch in s {
            switch ch {
            case "\\": out += "\\\\"
            case "\"": out += "\\\""
            case "\n": out += "\\n"
            case "\r": out += "\\r"
            case "\t": out += "\\t"
            default: out.append(ch)
            }
        }
        return out + "\""
    }

    /// `['name']`. Dataset names are limited to `[a-z0-9_-]`, but a stray quote is escaped anyway.
    static func source(_ dataset: String) -> String {
        "['" + dataset.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "'", with: "\\'") + "']"
    }

    /// A field reference: bare when it is a plain dotted path, bracketed otherwise.
    static func field(_ name: String) -> String {
        let plain = name.range(of: #"^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)*$"#, options: .regularExpression) != nil
        return plain ? name : "['" + name.replacingOccurrences(of: "'", with: "\\'") + "']"
    }

    static func list(_ values: [String]) -> String {
        "(" + values.map(quote).joined(separator: ", ") + ")"
    }

    /// Escapes regular expression syntax so the text matches literally.
    static func regexEscaped(_ s: String) -> String {
        var out = ""
        for ch in s {
            if "\\.^$|?*+()[]{}".contains(ch) { out.append("\\") }
            out.append(ch)
        }
        return out
    }

    /// Splits at `|` outside quotes and brackets.
    static func stages(_ query: String) -> [String] {
        var out: [String] = []
        var current = ""
        var quote: Character?
        var escaped = false
        var depth = 0
        for ch in query {
            if let q = quote {
                current.append(ch)
                if escaped { escaped = false } else if ch == "\\" { escaped = true } else if ch == q { quote = nil }
                continue
            }
            switch ch {
            case "\"", "'":
                quote = ch
                current.append(ch)
            case "(", "[":
                depth += 1
                current.append(ch)
            case ")", "]":
                depth = max(0, depth - 1)
                current.append(ch)
            case "|" where depth == 0:
                out.append(current)
                current = ""
            default:
                current.append(ch)
            }
        }
        out.append(current)
        return out.map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
    }

    /// The query with quoted strings blanked out, for keyword checks that must ignore literals.
    static func withoutLiterals(_ query: String) -> String {
        var out = ""
        var quote: Character?
        var escaped = false
        for ch in query {
            if let q = quote {
                if escaped { escaped = false } else if ch == "\\" { escaped = true } else if ch == q {
                    quote = nil
                    out.append(ch)
                }
                continue
            }
            if ch == "\"" || ch == "'" { quote = ch }
            out.append(ch)
        }
        return out
    }
}
