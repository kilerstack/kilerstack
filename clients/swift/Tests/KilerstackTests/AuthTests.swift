import XCTest
@testable import Kilerstack

final class AuthTests: XCTestCase {
    func testSignInSendsPasswordGrantAndStoresSession() async throws {
        let mock = MockTransport()
        let access = jwt(exp: Int(Date().timeIntervalSince1970) + 3600)
        mock.handler = { _ in .init(200, json: sessionJSON(access: access)) }
        let client = try makeClient(mock)
        let s = try await client.auth.signIn(email: "ada@example.com", password: "pw")
        XCTAssertEqual(mock.last.httpMethod, "POST")
        XCTAssertEqual(mock.last.path, "/p/abc123/auth/v1/token")
        XCTAssertEqual(mock.last.query("grant_type"), "password")
        XCTAssertEqual(mock.last.bodyJSON["email"]?.stringValue, "ada@example.com")
        XCTAssertEqual(mock.last.header("apikey"), testKey)
        XCTAssertEqual(s.user.email, "ada@example.com")
        XCTAssertEqual(s.user.userMetadata["full_name"]?.stringValue, "Ada")
        XCTAssertNotNil(s.user.createdAt)
        XCTAssertEqual(client.auth.currentSession?.accessToken, access)
    }

    func testRequestsUseTheSessionToken() async throws {
        let mock = MockTransport()
        let access = jwt(exp: Int(Date().timeIntervalSince1970) + 3600)
        mock.handler = { req in req.path.hasSuffix("/token") ? .init(200, json: sessionJSON(access: access)) : .init(200, json: "[]") }
        let client = try makeClient(mock)
        try await client.auth.signIn(email: "a@b.c", password: "pw")
        _ = try await client.from("todos").select().execute()
        XCTAssertEqual(mock.last.header("Authorization"), "Bearer \(access)")
        XCTAssertEqual(mock.last.header("apikey"), testKey)
    }

    func testSignInErrorMapsToAuthError() async throws {
        let mock = MockTransport()
        mock.handler = { _ in .init(400, json: #"{"code":400,"error_code":"invalid_credentials","msg":"Invalid login credentials"}"#) }
        let client = try makeClient(mock)
        do {
            try await client.auth.signIn(email: "a@b.c", password: "bad")
            XCTFail("expected an error")
        } catch let e as AuthError {
            XCTAssertEqual(e.status, 400)
            XCTAssertEqual(e.code, "invalid_credentials")
            XCTAssertEqual(e.message, "Invalid login credentials")
        }
        XCTAssertNil(client.auth.currentSession)
    }

    func testSignUpWithSessionAndWithout() async throws {
        let mock = MockTransport()
        let access = jwt(exp: Int(Date().timeIntervalSince1970) + 3600)
        mock.handler = { _ in .init(200, json: sessionJSON(access: access)) }
        let client = try makeClient(mock)
        let a = try await client.auth.signUp(email: "a@b.c", password: "pw", data: ["name": "Ada"])
        XCTAssertNotNil(a.session)
        XCTAssertEqual(mock.last.bodyJSON["data"]?["name"]?.stringValue, "Ada")

        let mock2 = MockTransport()
        mock2.handler = { _ in .init(200, json: userJSON) }
        let client2 = try makeClient(mock2)
        let b = try await client2.auth.signUp(email: "a@b.c", password: "pw", redirectTo: URL(string: "myapp://cb")!)
        XCTAssertNil(b.session)
        XCTAssertEqual(b.user.email, "ada@example.com")
        XCTAssertEqual(mock2.last.query("redirect_to"), "myapp://cb")
        XCTAssertNil(client2.auth.currentSession)
    }

    func testAuthStateChangesAndSignOut() async throws {
        let mock = MockTransport()
        let access = jwt(exp: Int(Date().timeIntervalSince1970) + 3600)
        mock.handler = { req in req.path.hasSuffix("/logout") ? .init(401, json: #"{"msg":"jwt expired"}"#) : .init(200, json: sessionJSON(access: access)) }
        let client = try makeClient(mock)
        var it = client.auth.authStateChanges.makeAsyncIterator()
        let first = await it.next()
        XCTAssertEqual(first?.event, .initialSession)
        XCTAssertNil(first?.session)
        try await client.auth.signIn(email: "a@b.c", password: "pw")
        let second = await it.next()
        XCTAssertEqual(second?.event, .signedIn)
        // The server says 401 on logout. The local session still goes away.
        try await client.auth.signOut(scope: .local)
        XCTAssertEqual(mock.last.query("scope"), "local")
        let third = await it.next()
        XCTAssertEqual(third?.event, .signedOut)
        XCTAssertNil(client.auth.currentSession)
    }

    func testExpiredSessionRefreshesOnce() async throws {
        let mock = MockTransport()
        let storage = MemorySessionStorage()
        let old = jwt(exp: Int(Date().timeIntervalSince1970) - 10)
        let expired = Session(accessToken: old, refreshToken: "r-old", tokenType: "bearer", expiresIn: 3600,
                              expiresAt: Int(Date().timeIntervalSince1970) - 10,
                              user: try KilerstackJSON.decoder().decode(User.self, from: Data(userJSON.utf8)))
        storage.set("kilerstack.auth.abc123", try KilerstackJSON.encoder().encode(expired))
        let fresh = jwt(exp: Int(Date().timeIntervalSince1970) + 3600)
        mock.handler = { req in
            if req.query("grant_type") == "refresh_token" { return .init(200, json: sessionJSON(access: fresh, refresh: "r-new")) }
            return .init(200, json: "[]")
        }
        let client = try makeClient(mock) { $0.sessionStorage = storage; $0.autoRefreshToken = true }
        async let a: Void = { _ = try await client.from("t").select().execute() }()
        async let b: Void = { _ = try await client.from("t").select().execute() }()
        _ = try await (a, b)
        let refreshes = mock.requests.filter { $0.query("grant_type") == "refresh_token" }
        XCTAssertEqual(refreshes.count, 1, "two calls share one refresh")
        XCTAssertEqual(refreshes.first?.bodyJSON["refresh_token"]?.stringValue, "r-old")
        XCTAssertEqual(mock.last.header("Authorization"), "Bearer \(fresh)")
        XCTAssertEqual(client.auth.currentSession?.refreshToken, "r-new")
    }

    func testDeadRefreshTokenSignsOut() async throws {
        let mock = MockTransport()
        mock.handler = { _ in .init(400, json: #"{"error_code":"refresh_token_not_found","msg":"Invalid Refresh Token"}"#) }
        let client = try makeClient(mock)
        do {
            _ = try await client.auth.refreshSession(refreshToken: "dead")
            XCTFail("expected an error")
        } catch let e as AuthError { XCTAssertEqual(e.code, "refresh_token_not_found") }
        XCTAssertNil(client.auth.currentSession)
    }

    func testSessionPersistsAcrossClients() async throws {
        let mock = MockTransport()
        let storage = MemorySessionStorage()
        let access = jwt(exp: Int(Date().timeIntervalSince1970) + 3600)
        mock.handler = { _ in .init(200, json: sessionJSON(access: access)) }
        let one = try makeClient(mock) { $0.sessionStorage = storage }
        try await one.auth.signIn(email: "a@b.c", password: "pw")
        let two = try makeClient(mock) { $0.sessionStorage = storage }
        XCTAssertEqual(two.auth.currentSession?.accessToken, access)
        try await two.auth.signOut()
        XCTAssertNil(storage.get("kilerstack.auth.abc123"))
    }

    func testOtpAndVerify() async throws {
        let mock = MockTransport()
        let access = jwt(exp: Int(Date().timeIntervalSince1970) + 3600)
        mock.handler = { req in req.path.hasSuffix("/otp") ? .init(200, json: "{}") : .init(200, json: sessionJSON(access: access)) }
        let client = try makeClient(mock)
        try await client.auth.signInWithOTP(email: "a@b.c", shouldCreateUser: false)
        XCTAssertEqual(mock.last.bodyJSON["create_user"]?.boolValue, false)
        let s = try await client.auth.verifyOTP(email: "a@b.c", token: "123456")
        XCTAssertEqual(mock.last.bodyJSON["type"]?.stringValue, "email")
        XCTAssertEqual(mock.last.bodyJSON["token"]?.stringValue, "123456")
        XCTAssertEqual(s.accessToken, access)
    }

    func testOAuthURL() throws {
        let client = try makeClient(MockTransport())
        let url = try client.auth.oauthURL(provider: "google", redirectTo: URL(string: "myapp://callback")!, scopes: "email profile")
        XCTAssertEqual(url.path, "/p/abc123/auth/v1/authorize")
        let items = URLComponents(url: url, resolvingAgainstBaseURL: false)!.queryItems!
        XCTAssertEqual(items.first { $0.name == "provider" }?.value, "google")
        XCTAssertEqual(items.first { $0.name == "redirect_to" }?.value, "myapp://callback")
        XCTAssertEqual(items.first { $0.name == "scopes" }?.value, "email profile")
    }

    func testUpdateUserAndReset() async throws {
        let mock = MockTransport()
        let access = jwt(exp: Int(Date().timeIntervalSince1970) + 3600)
        mock.handler = { req in
            if req.path.hasSuffix("/token") { return .init(200, json: sessionJSON(access: access)) }
            if req.path.hasSuffix("/user") { return .init(200, json: userJSON.replacingOccurrences(of: "Ada", with: "Grace")) }
            return .init(200, json: "{}")
        }
        let client = try makeClient(mock)
        do { _ = try await client.auth.updateUser(UserAttributes(password: "x")); XCTFail() } catch let e as AuthError { XCTAssertEqual(e.code, "session_missing") }
        try await client.auth.signIn(email: "a@b.c", password: "pw")
        let u = try await client.auth.updateUser(UserAttributes(data: ["full_name": "Grace"]))
        XCTAssertEqual(mock.last.httpMethod, "PUT")
        XCTAssertEqual(mock.last.header("Authorization"), "Bearer \(access)")
        XCTAssertEqual(u.userMetadata["full_name"]?.stringValue, "Grace")
        XCTAssertEqual(client.auth.currentUser?.userMetadata["full_name"]?.stringValue, "Grace")
        try await client.auth.resetPasswordForEmail("a@b.c", redirectTo: URL(string: "myapp://reset"))
        XCTAssertEqual(mock.last.path, "/p/abc123/auth/v1/recover")
        XCTAssertEqual(mock.last.query("redirect_to"), "myapp://reset")
    }

    func testSetSessionWithFreshToken() async throws {
        let mock = MockTransport()
        mock.handler = { _ in .init(200, json: userJSON) }
        let client = try makeClient(mock)
        let access = jwt(exp: Int(Date().timeIntervalSince1970) + 3600)
        let s = try await client.auth.setSession(accessToken: access, refreshToken: "r")
        XCTAssertEqual(mock.last.path, "/p/abc123/auth/v1/user")
        XCTAssertEqual(s.refreshToken, "r")
        XCTAssertEqual(client.auth.currentSession?.accessToken, access)
    }

    func testAdminUsesTheClientKey() async throws {
        let mock = MockTransport()
        mock.handler = { req in
            if req.path.hasSuffix("/admin/users") && req.httpMethod == "GET" {
                return .init(200, json: "{\"users\":[\(userJSON)],\"aud\":\"authenticated\"}", headers: ["x-total-count": "7"])
            }
            if req.path.hasSuffix("/generate_link") {
                return .init(200, json: #"{"action_link":"http://x/verify?token=t","email_otp":"123456","hashed_token":"h","verification_type":"magiclink","redirect_to":"http://x"}"#)
            }
            return .init(200, json: userJSON)
        }
        let client = try makeClient(mock)
        let list = try await client.auth.admin.listUsers(page: 2, perPage: 10)
        XCTAssertEqual(list.users.count, 1)
        XCTAssertEqual(list.total, 7)
        XCTAssertEqual(mock.last.query("page"), "2")
        XCTAssertEqual(mock.last.query("per_page"), "10")
        XCTAssertEqual(mock.last.header("Authorization"), "Bearer \(testKey)")
        let u = try await client.auth.admin.createUser(AdminUserAttributes(email: "x@y.z", password: "pw", emailConfirm: true, userMetadata: ["a": 1]))
        XCTAssertEqual(mock.last.bodyJSON["email_confirm"]?.boolValue, true)
        XCTAssertEqual(mock.last.bodyJSON["user_metadata"]?["a"]?.intValue, 1)
        try await client.auth.admin.deleteUser(u.id)
        XCTAssertEqual(mock.last.httpMethod, "DELETE")
        XCTAssertEqual(mock.last.path, "/p/abc123/auth/v1/admin/users/\(u.id.uuidString.lowercased())")
        let link = try await client.auth.admin.generateLink(type: .magiclink, email: "x@y.z")
        XCTAssertEqual(link.emailOTP, "123456")
        XCTAssertEqual(link.actionLink, "http://x/verify?token=t")
    }

    func testMFAEnrollChallengeVerify() async throws {
        let mock = MockTransport()
        let access = jwt(exp: Int(Date().timeIntervalSince1970) + 3600)
        let aal2 = jwt(exp: Int(Date().timeIntervalSince1970) + 3600, extra: ",\"aal\":\"aal2\"")
        mock.handler = { req in
            switch true {
            case req.path.hasSuffix("/token"): return .init(200, json: sessionJSON(access: access))
            case req.path.hasSuffix("/factors"): return .init(200, json: #"{"id":"f1","type":"totp","totp":{"qr_code":"<svg/>","secret":"S","uri":"otpauth://x"}}"#)
            case req.path.hasSuffix("/challenge"): return .init(200, json: #"{"id":"c1","expires_at":1}"#)
            default: return .init(200, json: sessionJSON(access: aal2))
            }
        }
        let client = try makeClient(mock)
        try await client.auth.signIn(email: "a@b.c", password: "pw")
        let e = try await client.auth.mfa.enroll(friendlyName: "phone")
        XCTAssertEqual(e.id, "f1")
        XCTAssertEqual(e.totp.secret, "S")
        let s = try await client.auth.mfa.challengeAndVerify(factorId: e.id, code: "123456")
        XCTAssertEqual(mock.last.bodyJSON["challenge_id"]?.stringValue, "c1")
        XCTAssertEqual(mock.last.bodyJSON["code"]?.stringValue, "123456")
        XCTAssertEqual(s.accessToken, aal2)
        let aal = try await client.auth.mfa.authenticatorAssuranceLevel()
        XCTAssertEqual(aal.current, "aal2")
    }
}
