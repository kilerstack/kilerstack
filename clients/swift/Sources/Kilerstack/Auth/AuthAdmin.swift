import Foundation

/// Attributes for creating or changing a user with the admin API.
public struct AdminUserAttributes: Sendable {
    public var email: String?
    public var phone: String?
    public var password: String?
    public var emailConfirm: Bool?
    public var phoneConfirm: Bool?
    public var userMetadata: [String: JSONValue]?
    public var appMetadata: [String: JSONValue]?
    /// For example `"24h"`, or `"none"` to lift a ban.
    public var banDuration: String?

    public init(email: String? = nil, phone: String? = nil, password: String? = nil, emailConfirm: Bool? = nil,
                phoneConfirm: Bool? = nil, userMetadata: [String: JSONValue]? = nil,
                appMetadata: [String: JSONValue]? = nil, banDuration: String? = nil) {
        self.email = email; self.phone = phone; self.password = password; self.emailConfirm = emailConfirm
        self.phoneConfirm = phoneConfirm; self.userMetadata = userMetadata; self.appMetadata = appMetadata
        self.banDuration = banDuration
    }

    var json: [String: JSONValue] {
        var o: [String: JSONValue] = [:]
        if let email { o["email"] = .string(email) }
        if let phone { o["phone"] = .string(phone) }
        if let password { o["password"] = .string(password) }
        if let emailConfirm { o["email_confirm"] = .bool(emailConfirm) }
        if let phoneConfirm { o["phone_confirm"] = .bool(phoneConfirm) }
        if let userMetadata { o["user_metadata"] = .object(userMetadata) }
        if let appMetadata { o["app_metadata"] = .object(appMetadata) }
        if let banDuration { o["ban_duration"] = .string(banDuration) }
        return o
    }
}

public struct UserList: Sendable, Equatable {
    public var users: [User]
    /// The total count, when the server sends it.
    public var total: Int?
}

public enum GenerateLinkType: String, Sendable {
    case signup, invite, magiclink, recovery
    case emailChangeCurrent = "email_change_current"
    case emailChangeNew = "email_change_new"
}

public struct GeneratedLink: Sendable, Equatable {
    public var actionLink: String
    public var emailOTP: String?
    public var hashedToken: String?
    public var redirectTo: String?
    public var verificationType: String?
    public var user: User?
}

/// Admin calls. They need the `service_role` key as the client key. Never ship that key in an app.
public final class AuthAdminClient: Sendable {
    let http: HTTPClient
    init(http: HTTPClient) { self.http = http }

    public func listUsers(page: Int = 1, perPage: Int = 50) async throws -> UserList {
        let (data, resp) = try await call(.get, "/admin/users", query: [("page", String(page)), ("per_page", String(perPage))])
        struct Wrapper: Decodable { var users: [User] }
        let w = try KilerstackJSON.decoder().decode(Wrapper.self, from: data)
        return UserList(users: w.users, total: resp.header("x-total-count").flatMap(Int.init))
    }

    public func getUserById(_ id: UUID) async throws -> User {
        let (data, _) = try await call(.get, "/admin/users/\(id.uuidString.lowercased())")
        return try KilerstackJSON.decoder().decode(User.self, from: data)
    }

    public func createUser(_ attrs: AdminUserAttributes) async throws -> User {
        let (data, _) = try await call(.post, "/admin/users", body: attrs.json)
        return try KilerstackJSON.decoder().decode(User.self, from: data)
    }

    @discardableResult
    public func updateUserById(_ id: UUID, _ attrs: AdminUserAttributes) async throws -> User {
        let (data, _) = try await call(.put, "/admin/users/\(id.uuidString.lowercased())", body: attrs.json)
        return try KilerstackJSON.decoder().decode(User.self, from: data)
    }

    public func deleteUser(_ id: UUID, shouldSoftDelete: Bool = false) async throws {
        _ = try await call(.delete, "/admin/users/\(id.uuidString.lowercased())", body: ["should_soft_delete": .bool(shouldSoftDelete)])
    }

    @discardableResult
    public func inviteUser(email: String, data: [String: JSONValue]? = nil, redirectTo: URL? = nil) async throws -> User {
        var body: [String: JSONValue] = ["email": .string(email)]
        if let data { body["data"] = .object(data) }
        let q = redirectTo.map { [("redirect_to", $0.absoluteString)] } ?? []
        let (out, _) = try await call(.post, "/invite", query: q, body: body)
        return try KilerstackJSON.decoder().decode(User.self, from: out)
    }

    public func generateLink(type: GenerateLinkType, email: String, password: String? = nil, newEmail: String? = nil,
                             redirectTo: URL? = nil, data: [String: JSONValue]? = nil) async throws -> GeneratedLink {
        var body: [String: JSONValue] = ["type": .string(type.rawValue), "email": .string(email)]
        if let password { body["password"] = .string(password) }
        if let newEmail { body["new_email"] = .string(newEmail) }
        if let redirectTo { body["redirect_to"] = .string(redirectTo.absoluteString) }
        if let data { body["data"] = .object(data) }
        let (out, _) = try await call(.post, "/admin/generate_link", body: body)
        let o = try JSONDecoder().decode([String: JSONValue].self, from: out)
        guard let link = o["action_link"]?.stringValue else { throw KilerstackError.decoding("No action_link in the answer") }
        let user: User? = try? KilerstackJSON.decoder().decode(User.self, from: out)
        return GeneratedLink(actionLink: link, emailOTP: o["email_otp"]?.stringValue, hashedToken: o["hashed_token"]?.stringValue,
                             redirectTo: o["redirect_to"]?.stringValue, verificationType: o["verification_type"]?.stringValue, user: user)
    }

    /// Sign every session of a user out.
    public func signOut(jwt: String, scope: SignOutScope = .global) async throws {
        _ = try await call(.post, "/logout", query: [("scope", scope.rawValue)], bearer: jwt)
    }

    private func call(_ method: HTTPMethod, _ path: String, query: [(String, String)] = [], body: [String: JSONValue]? = nil,
                      bearer: String? = nil) async throws -> (Data, HTTPURLResponse) {
        let (data, resp) = try await http.send(method, path, query: query,
                                               headers: body == nil ? [:] : ["Content-Type": "application/json"],
                                               body: try body.map { try http.json($0) }, bearer: bearer ?? http.apiKey)
        try AuthClient.check(data, resp)
        return (data, resp)
    }
}
