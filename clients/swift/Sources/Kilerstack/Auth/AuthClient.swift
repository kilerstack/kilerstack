import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

/// Sign-in, sessions and users (`/auth/v1`).
public final class AuthClient: Sendable {
    struct State {
        var session: Session?
        var refreshTask: Task<Session, Error>?
        var timer: Task<Void, Never>?
        var listeners: [UUID: AsyncStream<AuthStateChange>.Continuation] = [:]
    }

    let http: HTTPClient
    let storage: (any SessionStorage)?
    let storageKey: String
    let autoRefresh: Bool
    let refreshMargin: TimeInterval
    let state = Locked(State())

    /// Calls for a `service_role` key: list, create, update and delete users.
    public let admin: AuthAdminClient
    /// Multi-factor authentication (TOTP).
    public let mfa: AuthMFAClient

    init(http: HTTPClient, storage: (any SessionStorage)?, storageKey: String, autoRefresh: Bool, refreshMargin: TimeInterval = 60) {
        self.http = http
        self.storage = storage
        self.storageKey = storageKey
        self.autoRefresh = autoRefresh
        self.refreshMargin = refreshMargin
        self.admin = AuthAdminClient(http: http)
        self.mfa = AuthMFAClient()
        self.mfa.auth = self
        if let data = storage?.get(storageKey), let s = try? KilerstackJSON.decoder().decode(Session.self, from: data) {
            state.withLock { $0.session = s }
            scheduleRefresh(for: s)
        }
    }

    deinit { state.withLock { $0.timer?.cancel() } }

    // MARK: Session

    /// The session in memory. It may be expired. Use `session()` to get a fresh one.
    public var currentSession: Session? { state.current.session }

    /// The signed-in user in memory.
    public var currentUser: User? { state.current.session?.user }

    /// The current session. This refreshes the access token when it is about to expire.
    public func session() async throws -> Session {
        guard let s = state.current.session else { throw AuthError.sessionMissing }
        if s.isExpired(margin: refreshMargin) { return try await refresh(token: s.refreshToken) }
        return s
    }

    /// The token other modules send. Falls back to nil, so the key is used.
    func accessToken() async -> String? {
        guard let s = state.current.session else { return nil }
        if s.isExpired(margin: autoRefresh ? refreshMargin : 0) && autoRefresh {
            if let fresh = try? await refresh(token: s.refreshToken) { return fresh.accessToken }
        }
        return s.accessToken
    }

    /// Stream the sign-in changes. The first value is the session at the time of the call.
    public var authStateChanges: AsyncStream<AuthStateChange> {
        let id = UUID()
        let (stream, cont) = makeAsyncStream(AuthStateChange.self)
        let current = state.withLock { st -> Session? in
            st.listeners[id] = cont
            return st.session
        }
        cont.yield(AuthStateChange(event: .initialSession, session: current))
        cont.onTermination = { [weak self] _ in self?.state.withLock { _ = $0.listeners.removeValue(forKey: id) } }
        return stream
    }

    private func emit(_ event: AuthChangeEvent, _ session: Session?) {
        let ls = state.withLock { Array($0.listeners.values) }
        for l in ls { l.yield(AuthStateChange(event: event, session: session)) }
    }

    func save(_ s: Session, event: AuthChangeEvent) {
        var s = s
        if s.expiresAt == nil { s.expiresAt = Int(Date().timeIntervalSince1970) + s.expiresIn }
        state.withLock { $0.session = s }
        if let storage, let data = try? KilerstackJSON.encoder().encode(s) { storage.set(storageKey, data) }
        scheduleRefresh(for: s)
        emit(event, s)
    }

    private func clear(event: AuthChangeEvent = .signedOut) {
        state.withLock {
            $0.session = nil
            $0.timer?.cancel()
            $0.timer = nil
        }
        storage?.remove(storageKey)
        emit(event, nil)
    }

    private func scheduleRefresh(for s: Session) {
        guard autoRefresh, let exp = s.expirationDate else { return }
        let delay = max(1, exp.timeIntervalSinceNow - refreshMargin)
        let task = Task { [weak self] in
            var wait = delay
            while !Task.isCancelled {
                try? await Task.sleep(nanoseconds: UInt64(wait * 1_000_000_000))
                guard !Task.isCancelled, let self, let cur = self.state.current.session else { return }
                do {
                    _ = try await self.refresh(token: cur.refreshToken)
                    return
                } catch let e as AuthError where (400..<500).contains(e.status) {
                    return // The refresh token is dead. `refresh` already signed the user out.
                } catch {
                    wait = 30 // Network error: try again later.
                }
            }
        }
        state.withLock {
            $0.timer?.cancel()
            $0.timer = task
        }
    }

    @discardableResult
    private func refresh(token: String) async throws -> Session {
        let task: Task<Session, Error> = state.withLock { st in
            if let t = st.refreshTask { return t }
            let t = Task<Session, Error> { [self] in
                defer { self.state.withLock { $0.refreshTask = nil } }
                do {
                    let (data, resp) = try await http.send(.post, "/token", query: [("grant_type", "refresh_token")],
                                                           headers: ["Content-Type": "application/json"],
                                                           body: try http.json(["refresh_token": token]), bearer: http.apiKey)
                    try Self.check(data, resp)
                    let s = try KilerstackJSON.decoder().decode(Session.self, from: data)
                    self.save(s, event: .tokenRefreshed)
                    return s
                } catch let e as AuthError where (400..<500).contains(e.status) {
                    self.clear()
                    throw e
                }
            }
            st.refreshTask = t
            return t
        }
        return try await task.value
    }

    // MARK: Sign up and sign in

    /// Create a user. With "confirm email" on, `session` is nil until the user opens the link.
    @discardableResult
    public func signUp(
        email: String? = nil, phone: String? = nil, password: String,
        data: [String: JSONValue]? = nil, redirectTo: URL? = nil
    ) async throws -> SignUpResult {
        var body: [String: JSONValue] = ["password": .string(password)]
        if let email { body["email"] = .string(email) }
        if let phone { body["phone"] = .string(phone) }
        if let data { body["data"] = .object(data) }
        let query = redirectTo.map { [("redirect_to", $0.absoluteString)] } ?? []
        let raw = try await post("/signup", query: query, body: body)
        return try parseSignUp(raw)
    }

    /// Sign in with an email and a password.
    @discardableResult
    public func signIn(email: String, password: String) async throws -> Session {
        try await tokenGrant("password", body: ["email": .string(email), "password": .string(password)])
    }

    /// Sign in with a phone number and a password.
    @discardableResult
    public func signIn(phone: String, password: String) async throws -> Session {
        try await tokenGrant("password", body: ["phone": .string(phone), "password": .string(password)])
    }

    /// Sign in with an ID token from Apple, Google and others.
    @discardableResult
    public func signInWithIdToken(provider: String, idToken: String, nonce: String? = nil, accessToken: String? = nil) async throws -> Session {
        var body: [String: JSONValue] = ["provider": .string(provider), "id_token": .string(idToken)]
        if let nonce { body["nonce"] = .string(nonce) }
        if let accessToken { body["access_token"] = .string(accessToken) }
        return try await tokenGrant("id_token", body: body)
    }

    /// Send a magic link or a code to an email address.
    public func signInWithOTP(email: String, shouldCreateUser: Bool = true, redirectTo: URL? = nil, data: [String: JSONValue]? = nil) async throws {
        var body: [String: JSONValue] = ["email": .string(email), "create_user": .bool(shouldCreateUser)]
        if let data { body["data"] = .object(data) }
        let query = redirectTo.map { [("redirect_to", $0.absoluteString)] } ?? []
        _ = try await post("/otp", query: query, body: body)
    }

    /// Send a code by SMS.
    public func signInWithOTP(phone: String, shouldCreateUser: Bool = true) async throws {
        _ = try await post("/otp", body: ["phone": .string(phone), "create_user": .bool(shouldCreateUser)])
    }

    /// Check the code from `signInWithOTP` and sign in.
    @discardableResult
    public func verifyOTP(email: String, token: String, type: OTPType = .email) async throws -> Session {
        try await verify(["email": .string(email), "token": .string(token), "type": .string(type.rawValue)])
    }

    @discardableResult
    public func verifyOTP(phone: String, token: String, type: OTPType = .sms) async throws -> Session {
        try await verify(["phone": .string(phone), "token": .string(token), "type": .string(type.rawValue)])
    }

    @discardableResult
    public func verifyOTP(tokenHash: String, type: OTPType) async throws -> Session {
        try await verify(["token_hash": .string(tokenHash), "type": .string(type.rawValue)])
    }

    private func verify(_ body: [String: JSONValue]) async throws -> Session {
        let raw = try await post("/verify", body: body)
        let s = try KilerstackJSON.decoder().decode(Session.self, from: raw)
        save(s, event: .signedIn)
        return s
    }

    /// Create an anonymous user. The project must allow anonymous sign-ins.
    @discardableResult
    public func signInAnonymously(data: [String: JSONValue]? = nil) async throws -> Session {
        let raw = try await post("/signup", body: data.map { ["data": .object($0)] } ?? [:])
        let s = try KilerstackJSON.decoder().decode(Session.self, from: raw)
        save(s, event: .signedIn)
        return s
    }

    /// Build the URL that starts a sign-in with an OAuth provider. Open it in a web view or a browser.
    public func oauthURL(provider: String, redirectTo: URL? = nil, scopes: String? = nil, queryParams: [String: String] = [:]) throws -> URL {
        var q: [(String, String)] = [("provider", provider)]
        if let redirectTo { q.append(("redirect_to", redirectTo.absoluteString)) }
        if let scopes { q.append(("scopes", scopes)) }
        for (k, v) in queryParams.sorted(by: { $0.key < $1.key }) { q.append((k, v)) }
        return try http.url("/authorize", query: q)
    }

    /// Send the confirmation mail or SMS again.
    public func resend(email: String, type: OTPType = .signup) async throws {
        _ = try await post("/resend", body: ["email": .string(email), "type": .string(type.rawValue)])
    }

    private func tokenGrant(_ grant: String, body: [String: JSONValue]) async throws -> Session {
        let raw = try await post("/token", query: [("grant_type", grant)], body: body)
        let s = try KilerstackJSON.decoder().decode(Session.self, from: raw)
        save(s, event: .signedIn)
        return s
    }

    private func parseSignUp(_ raw: Data) throws -> SignUpResult {
        let d = KilerstackJSON.decoder()
        if let obj = try? JSONDecoder().decode([String: JSONValue].self, from: raw), obj["access_token"] != nil {
            let s = try d.decode(Session.self, from: raw)
            save(s, event: .signedIn)
            return SignUpResult(user: s.user, session: s)
        }
        if let obj = try? JSONDecoder().decode([String: JSONValue].self, from: raw), let u = obj["user"], obj["id"] == nil {
            return SignUpResult(user: try u.decode(User.self), session: nil)
        }
        return SignUpResult(user: try d.decode(User.self, from: raw), session: nil)
    }

    // MARK: Sign out, user, refresh

    /// End the session. The local session goes away even when the server call fails.
    public func signOut(scope: SignOutScope = .global) async throws {
        let token = state.current.session?.accessToken
        defer { clear() }
        guard let token else { return }
        let (data, resp) = try await http.send(.post, "/logout", query: [("scope", scope.rawValue)], bearer: token)
        if ![401, 403, 404].contains(resp.statusCode) { try Self.check(data, resp) }
    }

    /// Read the user from the server.
    public func user() async throws -> User {
        let token = try await session().accessToken
        let (data, resp) = try await http.send(.get, "/user", bearer: token)
        try Self.check(data, resp)
        return try KilerstackJSON.decoder().decode(User.self, from: data)
    }

    /// Change the user: email, phone, password or metadata.
    @discardableResult
    public func updateUser(_ attrs: UserAttributes, emailRedirectTo: URL? = nil) async throws -> User {
        let token = try await session().accessToken
        var body: [String: JSONValue] = [:]
        if let v = attrs.email { body["email"] = .string(v) }
        if let v = attrs.phone { body["phone"] = .string(v) }
        if let v = attrs.password { body["password"] = .string(v) }
        if let v = attrs.data { body["data"] = .object(v) }
        let query = emailRedirectTo.map { [("redirect_to", $0.absoluteString)] } ?? []
        let (data, resp) = try await http.send(.put, "/user", query: query, headers: ["Content-Type": "application/json"],
                                               body: try http.json(body), bearer: token)
        try Self.check(data, resp)
        let user = try KilerstackJSON.decoder().decode(User.self, from: data)
        if var s = state.current.session {
            s.user = user
            save(s, event: .userUpdated)
        }
        return user
    }

    /// Send a password reset mail.
    public func resetPasswordForEmail(_ email: String, redirectTo: URL? = nil) async throws {
        let query = redirectTo.map { [("redirect_to", $0.absoluteString)] } ?? []
        _ = try await post("/recover", query: query, body: ["email": .string(email)])
    }

    /// Start a session from tokens you got elsewhere, for example from a deep link.
    @discardableResult
    public func setSession(accessToken: String, refreshToken: String) async throws -> Session {
        if let exp = JWT.expiry(accessToken), Double(exp) > Date().timeIntervalSince1970 + refreshMargin {
            let (data, resp) = try await http.send(.get, "/user", bearer: accessToken)
            try Self.check(data, resp)
            let user = try KilerstackJSON.decoder().decode(User.self, from: data)
            let s = Session(accessToken: accessToken, refreshToken: refreshToken, tokenType: "bearer",
                            expiresIn: max(0, exp - Int(Date().timeIntervalSince1970)), expiresAt: exp, user: user)
            save(s, event: .signedIn)
            return s
        }
        return try await refresh(token: refreshToken)
    }

    /// Get a new access token with a refresh token. Without an argument it uses the current session.
    @discardableResult
    public func refreshSession(refreshToken: String? = nil) async throws -> Session {
        guard let token = refreshToken ?? state.current.session?.refreshToken else { throw AuthError.sessionMissing }
        return try await refresh(token: token)
    }

    // MARK: Plumbing

    func post(_ path: String, query: [(String, String)] = [], body: [String: JSONValue]) async throws -> Data {
        let (data, resp) = try await http.send(.post, path, query: query, headers: ["Content-Type": "application/json"],
                                               body: try http.json(body), bearer: http.apiKey)
        try Self.check(data, resp)
        return data
    }

    static func check(_ data: Data, _ resp: HTTPURLResponse) throws {
        guard !(200..<300).contains(resp.statusCode) else { return }
        throw error(from: data, status: resp.statusCode)
    }

    static func error(from data: Data, status: Int) -> AuthError {
        let o = (try? JSONDecoder().decode([String: JSONValue].self, from: data)) ?? [:]
        let message = o["msg"]?.stringValue ?? o["message"]?.stringValue ?? o["error_description"]?.stringValue
            ?? o["error"]?.stringValue ?? String(data: data.prefix(200), encoding: .utf8) ?? "Request failed"
        let code = o["error_code"]?.stringValue ?? o["code"]?.stringValue
        return AuthError(message: message, status: status, code: code)
    }
}

// MARK: - MFA

/// Time-based one-time passwords (an authenticator app).
public final class AuthMFAClient: @unchecked Sendable {
    weak var auth: AuthClient?

    /// Start to enroll a TOTP factor. Show `totp.uri` as a QR code, then call `challenge` and `verify`.
    public func enroll(friendlyName: String? = nil, issuer: String? = nil) async throws -> TOTPEnrollment {
        var body: [String: JSONValue] = ["factor_type": "totp"]
        if let friendlyName { body["friendly_name"] = .string(friendlyName) }
        if let issuer { body["issuer"] = .string(issuer) }
        return try await call(.post, "/factors", body: body)
    }

    public func challenge(factorId: String) async throws -> MFAChallenge {
        try await call(.post, "/factors/\(URLEncoding.component(factorId))/challenge", body: [:])
    }

    /// Check the 6 digit code. The session becomes `aal2`.
    @discardableResult
    public func verify(factorId: String, challengeId: String, code: String) async throws -> Session {
        guard let auth else { throw AuthError.sessionMissing }
        let s: Session = try await call(.post, "/factors/\(URLEncoding.component(factorId))/verify",
                                        body: ["challenge_id": .string(challengeId), "code": .string(code)])
        auth.save(s, event: .mfaChallengeVerified)
        return s
    }

    /// Challenge and verify in one call.
    @discardableResult
    public func challengeAndVerify(factorId: String, code: String) async throws -> Session {
        let c = try await challenge(factorId: factorId)
        return try await verify(factorId: factorId, challengeId: c.id, code: code)
    }

    public func unenroll(factorId: String) async throws {
        guard let auth else { throw AuthError.sessionMissing }
        let token = try await auth.session().accessToken
        let (data, resp) = try await auth.http.send(.delete, "/factors/\(URLEncoding.component(factorId))", bearer: token)
        try AuthClient.check(data, resp)
    }

    /// Read the assurance level from the claims of the access token.
    public func authenticatorAssuranceLevel() async throws -> AuthenticatorAssuranceLevels {
        guard let auth else { throw AuthError.sessionMissing }
        let s = try await auth.session()
        let current = JWT.claims(s.accessToken)?["aal"]?.stringValue
        let hasVerified = s.user.factors?.contains { $0.status == "verified" } ?? false
        return AuthenticatorAssuranceLevels(current: current, next: hasVerified ? "aal2" : current)
    }

    private func call<T: Decodable>(_ method: HTTPMethod, _ path: String, body: [String: JSONValue]) async throws -> T {
        guard let auth else { throw AuthError.sessionMissing }
        let token = try await auth.session().accessToken
        let (data, resp) = try await auth.http.send(method, path, headers: ["Content-Type": "application/json"],
                                                    body: try auth.http.json(body), bearer: token)
        try AuthClient.check(data, resp)
        return try KilerstackJSON.decoder().decode(T.self, from: data)
    }
}
