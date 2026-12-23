import Foundation

#if canImport(os)
    import os
#endif

#if canImport(Darwin)
    import Darwin
#elseif canImport(Glibc)
    import Glibc
#elseif canImport(Musl)
    import Musl
#endif

/// One write per line, so that lines of several threads do not mix.
func writeToStandardError(_ line: String) {
    var line = line + "\n"
    line.withUTF8 { _ = write(2, $0.baseAddress, $0.count) }
}

func warn(_ message: String) {
    writeToStandardError("lens: " + message)
}

struct Printer: Sendable {
    let style: Lens.Console
    #if canImport(os)
        private let logger: os.Logger
    #endif

    init(style: Lens.Console, service: String?) {
        self.style = style
        #if canImport(os)
            logger = os.Logger(subsystem: Bundle.main.bundleIdentifier ?? "lens", category: service ?? "lens")
        #endif
    }

    func print(_ event: Event) {
        switch style {
        case .automatic, .none: break
        case .json: writeToStandardError(String(decoding: event.json, as: UTF8.self))
        case .pretty: writeToStandardError(pretty(event))
        case .system:
            #if canImport(os)
                let type: OSLogType =
                    switch event.level {
                    case .trace, .debug: .debug
                    case .info: .info
                    case .warn: .default
                    case .error: .error
                    case .fatal: .fault
                    }
                // Public, because secrets are already redacted.
                logger.log(level: type, "\(event.message + fields(event), privacy: .public)")
            #else
                writeToStandardError(pretty(event))
            #endif
        }
    }

    private func pretty(_ event: Event) -> String {
        let level = event.level.rawValue.uppercased().padding(toLength: 5, withPad: " ", startingAt: 0)
        return "\(rfc3339(event.time).dropFirst(11).prefix(12)) \(level) \(event.message)\(fields(event))"
    }

    private func fields(_ event: Event) -> String {
        event.fieldsStart < event.json.count ? " {" + String(decoding: event.json[event.fieldsStart...], as: UTF8.self) : ""
    }
}
