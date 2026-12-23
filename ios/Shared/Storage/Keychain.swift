import Foundation
import Security

/// The session token lives only here: a generic password, this device only, readable after
/// first unlock so the widget can refresh in the background. Shared with the widget through
/// a keychain access group.
enum Keychain {
    private static let service = "computer.yves.lens.session"

    /// `$(AppIdentifierPrefix)computer.yves.lens.shared`, written into Info.plist at build time.
    static var accessGroup: String? {
        Bundle.main.object(forInfoDictionaryKey: "LensKeychainGroup") as? String
    }

    private static func base(account: String) -> [String: Any] {
        var q: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecUseDataProtectionKeychain as String: true,
        ]
        if let accessGroup { q[kSecAttrAccessGroup as String] = accessGroup }
        return q
    }

    static func save(_ value: String, account: String) throws {
        let data = Data(value.utf8)
        let query = base(account: account)
        let attrs: [String: Any] = [
            kSecValueData as String: data,
            kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
        ]
        var status = SecItemUpdate(query as CFDictionary, attrs as CFDictionary)
        if status == errSecItemNotFound {
            status = SecItemAdd(query.merging(attrs) { $1 } as CFDictionary, nil)
        }
        guard status == errSecSuccess else { throw KeychainError(status: status) }
    }

    static func read(account: String) -> String? {
        var q = base(account: account)
        q[kSecReturnData as String] = true
        q[kSecMatchLimit as String] = kSecMatchLimitOne
        var out: CFTypeRef?
        guard SecItemCopyMatching(q as CFDictionary, &out) == errSecSuccess, let data = out as? Data else { return nil }
        return String(data: data, encoding: .utf8)
    }

    static func delete(account: String) {
        SecItemDelete(base(account: account) as CFDictionary)
    }

    static let sessionAccount = "session"
}

struct KeychainError: LocalizedError {
    let status: OSStatus
    var errorDescription: String? {
        "The session could not be stored in the keychain (\(status))."
    }
}
