import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

/// Settings for `KilerstackClient`.
public struct KilerstackClientOptions: Sendable {
    /// Headers sent with every request.
    public var headers: [String: String] = [:]
    /// Refresh the access token before it expires.
    public var autoRefreshToken = true
    /// Seconds before expiry when the refresh starts.
    public var refreshMargin: TimeInterval = 60
    /// Where the session lives. `nil` keeps it in memory.
    public var sessionStorage: (any SessionStorage)?
    /// The default schema for `from()` and `rpc()`. `nil` uses the server default.
    public var schema: String?
    /// Seconds before a request times out.
    public var requestTimeout: TimeInterval = 60
    /// Replace the HTTP layer, for example in tests.
    public var transport: (any HTTPTransport)?
    public var realtime = RealtimeOptions()

    public init() {}
}

/// The entry point. Make one client per project and keep it for the life of the app.
///
/// ```swift
/// let client = try KilerstackClient(url: "https://myproject.base.example.com", key: anonKey)
/// try await client.auth.signIn(email: "ada@example.com", password: "secret")
/// let todos: [Todo] = try await client.from("todos").select().execute(as: [Todo].self)
/// ```
public final class KilerstackClient: Sendable {
    public let url: URL
    public let auth: AuthClient
    public let storage: StorageClient
    public let functions: FunctionsClient
    public let realtime: RealtimeClient
    private let rest: PostgrestClient
    private let observer: Locked<Task<Void, Never>?> = Locked(nil)

    /// - Parameters:
    ///   - url: The project URL: `https://<ref>.<base domain>` or `http://<server>/p/<ref>`.
    ///   - key: The `anon` key in an app. The `service_role` key only on a server you control.
    public init(url: String, key: String, options: KilerstackClientOptions = KilerstackClientOptions()) throws {
        var trimmed = url
        while trimmed.hasSuffix("/") { trimmed.removeLast() }
        guard let parsed = URL(string: trimmed), let scheme = parsed.scheme, ["http", "https"].contains(scheme), parsed.host != nil else {
            throw KilerstackError.invalidURL(url)
        }
        self.url = parsed

        var headers = options.headers
        headers["X-Client-Info"] = headers["X-Client-Info"] ?? "kilerstack-swift/\(KilerstackVersion.current)"
        let transport = options.transport ?? URLSessionTransport()

        func make(_ prefix: String, token: @escaping TokenProvider) -> HTTPClient {
            HTTPClient(baseURL: trimmed + prefix, apiKey: key, headers: headers, transport: transport,
                       timeout: options.requestTimeout, token: token)
        }

        let auth = AuthClient(http: make("/auth/v1") { nil }, storage: options.sessionStorage ?? MemorySessionStorage(),
                              storageKey: Self.storageKey(for: parsed), autoRefresh: options.autoRefreshToken,
                              refreshMargin: options.refreshMargin)
        self.auth = auth
        let token: TokenProvider = { [auth] in await auth.accessToken() }
        self.rest = PostgrestClient(http: make("/rest/v1", token: token), schemaName: options.schema)
        self.storage = StorageClient(http: make("/storage/v1", token: token), root: trimmed + "/storage/v1")
        self.functions = FunctionsClient(http: make("/functions/v1", token: token))
        self.realtime = RealtimeClient(baseURL: trimmed, apiKey: key, options: options.realtime,
                                       http: make("/realtime/v1", token: token), tokenProvider: token)

        // Keep the Realtime socket on the token of the signed-in user.
        let rt = self.realtime
        let changes = auth.authStateChanges
        observer.withLock {
            $0 = Task { [weak rt] in
                for await change in changes {
                    guard let rt else { return }
                    switch change.event {
                    case .signedIn, .tokenRefreshed, .mfaChallengeVerified: await rt.setAuth(change.session?.accessToken)
                    case .signedOut: await rt.setAuth(nil)
                    default: break
                    }
                }
            }
        }
    }

    deinit { observer.withLock { $0?.cancel() } }

    // MARK: REST

    /// Work with one table.
    public func from(_ table: String) -> PostgrestQueryBuilder { rest.from(table) }

    /// Use another schema for the next calls.
    public func schema(_ name: String) -> PostgrestClient { rest.schema(name) }

    /// Call a database function.
    public func rpc<T: Encodable>(_ fn: String, params: T, get: Bool = false, head: Bool = false, count: CountOption? = nil) throws -> PostgrestFilterBuilder {
        try rest.rpc(fn, params: params, get: get, head: head, count: count)
    }

    public func rpc(_ fn: String, get: Bool = false, head: Bool = false, count: CountOption? = nil) throws -> PostgrestFilterBuilder {
        try rest.rpc(fn, get: get, head: head, count: count)
    }

    /// `kilerstack.auth.<ref or host label>`: one key per project.
    static func storageKey(for url: URL) -> String {
        let parts = url.pathComponents
        if let i = parts.firstIndex(of: "p"), i + 1 < parts.count { return "kilerstack.auth.\(parts[i + 1])" }
        let label = url.host?.split(separator: ".").first.map(String.init) ?? "project"
        return "kilerstack.auth.\(label)"
    }
}

public enum KilerstackVersion {
    public static let current = "0.1.0"
}
