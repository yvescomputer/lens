import Foundation

/// Non-secret settings shared by the app and the widget through the app group.
enum SharedSettings {
    static let defaultServer = URL(string: "https://lens.yves.computer")!

    static var defaults: UserDefaults {
        let group = Bundle.main.object(forInfoDictionaryKey: "LensAppGroup") as? String
        return group.flatMap(UserDefaults.init(suiteName:)) ?? .standard
    }

    private enum Key {
        static let server = "server"
        static let org = "org"
        static let dataset = "dataset"
        static let appLock = "appLock"
    }

    static var serverURL: URL {
        get { defaults.string(forKey: Key.server).flatMap(URL.init(string:)) ?? defaultServer }
        set { defaults.set(newValue.absoluteString, forKey: Key.server) }
    }

    static var orgID: String? {
        get { defaults.string(forKey: Key.org) }
        set { defaults.set(newValue, forKey: Key.org) }
    }

    static var dataset: String? {
        get { defaults.string(forKey: Key.dataset) }
        set { defaults.set(newValue, forKey: Key.dataset) }
    }

    static var appLock: Bool {
        get { defaults.bool(forKey: Key.appLock) }
        set { defaults.set(newValue, forKey: Key.appLock) }
    }

    static var sessionToken: String? { Keychain.read(account: Keychain.sessionAccount) }

    /// A client for whoever is signed in, or nil when nobody is.
    static func signedInClient() -> LensClient? {
        guard let token = sessionToken else { return nil }
        return LensClient(baseURL: serverURL, token: token, orgID: orgID)
    }

    static func clearAccount() {
        Keychain.delete(account: Keychain.sessionAccount)
        defaults.removeObject(forKey: Key.org)
        defaults.removeObject(forKey: Key.dataset)
        defaults.removeObject(forKey: Key.appLock)
    }
}

/// Checks a server address typed by a self-hoster.
enum ServerAddress {
    enum Problem: Error, Equatable, LocalizedError {
        case empty, notAURL, insecure, hasCredentials, hasPathOrQuery

        var errorDescription: String? {
            switch self {
            case .empty: "Enter the address of your Lens server."
            case .notAURL: "That is not a web address."
            case .insecure: "The address must start with https://."
            case .hasCredentials: "Leave the user name and password out of the address."
            case .hasPathOrQuery: "Use only the server's origin, like https://logs.example.com."
            }
        }
    }

    /// `allowLocalHTTP` permits http to this device only, for development builds.
    static func parse(_ text: String, allowLocalHTTP: Bool) throws(Problem) -> URL {
        var s = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !s.isEmpty else { throw .empty }
        if !s.contains("://") { s = "https://" + s }
        guard var c = URLComponents(string: s), let scheme = c.scheme?.lowercased(), let host = c.host, !host.isEmpty else {
            throw .notAURL
        }
        guard c.user == nil, c.password == nil else { throw .hasCredentials }
        guard c.query == nil, c.fragment == nil, c.path.isEmpty || c.path == "/" else { throw .hasPathOrQuery }
        switch scheme {
        case "https": break
        case "http":
            guard allowLocalHTTP, isLoopback(host) else { throw .insecure }
        default: throw .notAURL
        }
        c.scheme = scheme
        c.host = host.lowercased()
        c.path = ""
        guard let url = c.url else { throw .notAURL }
        return url
    }

    static func isLoopback(_ host: String) -> Bool {
        ["localhost", "127.0.0.1", "::1", "[::1]"].contains(host.lowercased())
    }

    static var allowsLocalHTTP: Bool {
        #if DEBUG
        true
        #else
        false
        #endif
    }
}
