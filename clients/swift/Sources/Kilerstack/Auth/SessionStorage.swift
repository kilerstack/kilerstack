import Foundation
#if canImport(Security)
import Security
#endif

/// Where the library keeps the session. Implement it to store the session your own way.
public protocol SessionStorage: Sendable {
    func get(_ key: String) -> Data?
    func set(_ key: String, _ value: Data)
    func remove(_ key: String)
}

/// Keeps the session in memory. It is lost when the process ends.
public final class MemorySessionStorage: SessionStorage {
    private let items = Locked<[String: Data]>([:])
    public init() {}
    public func get(_ key: String) -> Data? { items.withLock { $0[key] } }
    public func set(_ key: String, _ value: Data) { items.withLock { $0[key] = value } }
    public func remove(_ key: String) { items.withLock { _ = $0.removeValue(forKey: key) } }
}

#if canImport(Security)
/// Keeps the session in the Keychain of the app.
public struct KeychainSessionStorage: SessionStorage {
    public let service: String
    public let accessGroup: String?

    public init(service: String = "dev.kilerstack.session", accessGroup: String? = nil) {
        self.service = service
        self.accessGroup = accessGroup
    }

    private func query(_ key: String) -> [String: Any] {
        var q: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: key,
        ]
        if let accessGroup { q[kSecAttrAccessGroup as String] = accessGroup }
        return q
    }

    public func get(_ key: String) -> Data? {
        var q = query(key)
        q[kSecReturnData as String] = true
        q[kSecMatchLimit as String] = kSecMatchLimitOne
        var out: CFTypeRef?
        guard SecItemCopyMatching(q as CFDictionary, &out) == errSecSuccess else { return nil }
        return out as? Data
    }

    public func set(_ key: String, _ value: Data) {
        let attrs: [String: Any] = [
            kSecValueData as String: value,
            kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlock,
        ]
        if SecItemUpdate(query(key) as CFDictionary, attrs as CFDictionary) == errSecItemNotFound {
            var add = query(key)
            for (k, v) in attrs { add[k] = v }
            SecItemAdd(add as CFDictionary, nil)
        }
    }

    public func remove(_ key: String) {
        SecItemDelete(query(key) as CFDictionary)
    }
}
#endif
