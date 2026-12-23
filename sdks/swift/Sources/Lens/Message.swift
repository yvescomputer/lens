/// The text of an event. Write it as a string literal, and hide single values as with OSLog:
///
///     log.info("signed in as \(email, privacy: .private)")
public struct LensMessage: ExpressibleByStringInterpolation, Sendable {
    public enum Privacy: Sendable {
        case `public`
        /// The value is replaced by `[redacted]` before it is stored or sent.
        case `private`
    }

    public struct StringInterpolation: StringInterpolationProtocol, Sendable {
        fileprivate var text = ""

        public init(literalCapacity: Int, interpolationCount: Int) {
            text.reserveCapacity(literalCapacity + interpolationCount * 8)
        }

        public mutating func appendLiteral(_ literal: String) {
            text += literal
        }

        public mutating func appendInterpolation<T>(_ value: T, privacy: Privacy = .public) {
            text += privacy == .private ? "[redacted]" : String(describing: value)
        }

        /// Prints an optional without `Optional(...)`.
        public mutating func appendInterpolation<T>(_ value: T?, privacy: Privacy = .public) {
            appendInterpolation(value.map { String(describing: $0) } ?? "nil", privacy: privacy)
        }
    }

    let text: String

    /// For text that is only known at run time.
    public init(_ text: String) {
        self.text = text
    }

    public init(stringLiteral value: String) {
        text = value
    }

    public init(stringInterpolation: StringInterpolation) {
        text = stringInterpolation.text
    }
}
