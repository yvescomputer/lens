import Foundation

extension Lens {
    public enum Level: String, Sendable, CaseIterable, Comparable {
        case trace, debug, info, warn, error, fatal

        private var rank: Int { Self.allCases.firstIndex(of: self)! }

        public static func < (a: Level, b: Level) -> Bool { a.rank < b.rank }
    }

    /// Where events are printed locally.
    public enum Console: Sendable {
        /// `system` when there is no token, else `none`.
        case automatic
        case none
        /// The unified log on Apple platforms (Xcode console, Console.app, `log stream`), stderr elsewhere.
        case system
        /// A line for people, on stderr.
        case pretty
        /// One JSON object per line, on stderr.
        case json
    }

    /// Where events wait on disk when they cannot be sent. The files hold the redacted events, never the token.
    public enum Storage: Sendable {
        /// A folder in Application Support on Apple platforms, `none` elsewhere.
        case automatic
        /// Events live in memory only.
        case none
        /// A folder that one Lens at a time uses. Not in an app group container: iOS ends apps that hold a file
        /// lock there while suspended.
        case directory(URL)
    }

    public enum Redaction: Sendable {
        /// Redacts the values of keys such as password, token and cookie.
        case on
        /// The same and these keys, in any case.
        case including([String])
        case off
    }

    /// Everything has a default. Properties that are nil come from the environment.
    public struct Configuration: Sendable {
        /// API token with the ingest scope. Env: LENS_TOKEN. Without it nothing is sent.
        public var token: String?
        /// Env: LENS_DATASET. Default: default.
        public var dataset: String?
        /// Env: LENS_URL. Default: https://lens.yves.computer.
        public var url: URL?
        /// Env: LENS_SERVICE.
        public var service: String?
        /// Env: LENS_ENV.
        public var env: String?
        /// Fields for every event, for example the app version.
        public var fields: Fields = [:]
        /// Lowest level to record.
        public var level: Level = .trace
        public var console: Console = .automatic
        public var storage: Storage = .automatic
        public var redaction: Redaction = .on
        public var flushInterval: Duration = .seconds(1)
        public var maxBatchEvents = 500
        public var maxQueue = 10_000
        public var maxStorageBytes = 20_000_000
        public var retryBase: Duration = .milliseconds(500)
        public var closeTimeout: Duration = .seconds(5)

        public init(token: String? = nil, dataset: String? = nil, url: URL? = nil, service: String? = nil, env: String? = nil) {
            self.token = token
            self.dataset = dataset
            self.url = url
            self.service = service
            self.env = env
        }
    }
}
