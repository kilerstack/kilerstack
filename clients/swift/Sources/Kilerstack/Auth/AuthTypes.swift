import Foundation

/// A user of a project.
public struct User: Codable, Sendable, Equatable, Identifiable {
    public var id: UUID
    public var aud: String?
    public var role: String?
    public var email: String?
    public var phone: String?
    public var emailConfirmedAt: Date?
    public var phoneConfirmedAt: Date?
    public var confirmedAt: Date?
    public var lastSignInAt: Date?
    public var createdAt: Date?
    public var updatedAt: Date?
    public var bannedUntil: Date?
    public var isAnonymous: Bool
    public var appMetadata: [String: JSONValue]
    public var userMetadata: [String: JSONValue]
    public var identities: [UserIdentity]?
    public var factors: [Factor]?

    enum CodingKeys: String, CodingKey {
        case id, aud, role, email, phone, identities, factors
        case emailConfirmedAt = "email_confirmed_at"
        case phoneConfirmedAt = "phone_confirmed_at"
        case confirmedAt = "confirmed_at"
        case lastSignInAt = "last_sign_in_at"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
        case bannedUntil = "banned_until"
        case isAnonymous = "is_anonymous"
        case appMetadata = "app_metadata"
        case userMetadata = "user_metadata"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(UUID.self, forKey: .id)
        aud = try c.decodeIfPresent(String.self, forKey: .aud)
        role = try c.decodeIfPresent(String.self, forKey: .role)
        email = try c.decodeIfPresent(String.self, forKey: .email)
        phone = try c.decodeIfPresent(String.self, forKey: .phone)
        emailConfirmedAt = try? c.decodeIfPresent(Date.self, forKey: .emailConfirmedAt)
        phoneConfirmedAt = try? c.decodeIfPresent(Date.self, forKey: .phoneConfirmedAt)
        confirmedAt = try? c.decodeIfPresent(Date.self, forKey: .confirmedAt)
        lastSignInAt = try? c.decodeIfPresent(Date.self, forKey: .lastSignInAt)
        createdAt = try? c.decodeIfPresent(Date.self, forKey: .createdAt)
        updatedAt = try? c.decodeIfPresent(Date.self, forKey: .updatedAt)
        bannedUntil = try? c.decodeIfPresent(Date.self, forKey: .bannedUntil)
        isAnonymous = (try? c.decodeIfPresent(Bool.self, forKey: .isAnonymous)) ?? false
        appMetadata = (try? c.decodeIfPresent([String: JSONValue].self, forKey: .appMetadata)) ?? [:]
        userMetadata = (try? c.decodeIfPresent([String: JSONValue].self, forKey: .userMetadata)) ?? [:]
        identities = try? c.decodeIfPresent([UserIdentity].self, forKey: .identities)
        factors = try? c.decodeIfPresent([Factor].self, forKey: .factors)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(id, forKey: .id)
        try c.encodeIfPresent(aud, forKey: .aud)
        try c.encodeIfPresent(role, forKey: .role)
        try c.encodeIfPresent(email, forKey: .email)
        try c.encodeIfPresent(phone, forKey: .phone)
        try c.encodeIfPresent(emailConfirmedAt, forKey: .emailConfirmedAt)
        try c.encodeIfPresent(phoneConfirmedAt, forKey: .phoneConfirmedAt)
        try c.encodeIfPresent(confirmedAt, forKey: .confirmedAt)
        try c.encodeIfPresent(lastSignInAt, forKey: .lastSignInAt)
        try c.encodeIfPresent(createdAt, forKey: .createdAt)
        try c.encodeIfPresent(updatedAt, forKey: .updatedAt)
        try c.encodeIfPresent(bannedUntil, forKey: .bannedUntil)
        try c.encode(isAnonymous, forKey: .isAnonymous)
        try c.encode(appMetadata, forKey: .appMetadata)
        try c.encode(userMetadata, forKey: .userMetadata)
        try c.encodeIfPresent(identities, forKey: .identities)
        try c.encodeIfPresent(factors, forKey: .factors)
    }
}

public struct UserIdentity: Codable, Sendable, Equatable {
    public var id: String?
    public var userId: String?
    public var provider: String?
    public var identityData: [String: JSONValue]?
    enum CodingKeys: String, CodingKey {
        case id, provider
        case userId = "user_id"
        case identityData = "identity_data"
    }
}

/// A multi-factor authentication factor.
public struct Factor: Codable, Sendable, Equatable {
    public var id: String
    public var friendlyName: String?
    public var factorType: String
    public var status: String
    enum CodingKeys: String, CodingKey {
        case id, status
        case friendlyName = "friendly_name"
        case factorType = "factor_type"
    }
}

/// The tokens of a signed-in user.
public struct Session: Codable, Sendable, Equatable {
    public var accessToken: String
    public var refreshToken: String
    public var tokenType: String
    /// Seconds the access token lives, counted from when the server issued it.
    public var expiresIn: Int
    /// Unix time in seconds when the access token expires.
    public var expiresAt: Int?
    public var user: User

    enum CodingKeys: String, CodingKey {
        case user
        case accessToken = "access_token"
        case refreshToken = "refresh_token"
        case tokenType = "token_type"
        case expiresIn = "expires_in"
        case expiresAt = "expires_at"
    }

    /// The time the access token stops working.
    public var expirationDate: Date? {
        let seconds = expiresAt ?? JWT.expiry(accessToken)
        return seconds.map { Date(timeIntervalSince1970: TimeInterval($0)) }
    }

    /// True when the access token expires within `margin` seconds.
    public func isExpired(margin: TimeInterval = 0, now: Date = Date()) -> Bool {
        guard let exp = expirationDate else { return false }
        return exp.timeIntervalSince(now) <= margin
    }
}

/// The result of `signUp`.
public struct SignUpResult: Sendable, Equatable {
    public var user: User
    /// Nil when the project waits for the user to confirm the address.
    public var session: Session?
}

public enum AuthChangeEvent: String, Sendable, Equatable {
    case initialSession, signedIn, signedOut, tokenRefreshed, userUpdated, passwordRecovery, mfaChallengeVerified
}

/// One change of the signed-in state.
public struct AuthStateChange: Sendable, Equatable {
    public var event: AuthChangeEvent
    public var session: Session?
}

public enum OTPType: String, Sendable {
    case email, sms, signup, invite, magiclink, recovery
    case emailChange = "email_change"
    case phoneChange = "phone_change"
}

public enum SignOutScope: String, Sendable { case global, local, others }

/// Attributes for `updateUser`. Leave a field nil to keep it.
public struct UserAttributes: Sendable {
    public var email: String?
    public var phone: String?
    public var password: String?
    public var data: [String: JSONValue]?
    public init(email: String? = nil, phone: String? = nil, password: String? = nil, data: [String: JSONValue]? = nil) {
        self.email = email; self.phone = phone; self.password = password; self.data = data
    }
}

/// A TOTP factor that was just enrolled.
public struct TOTPEnrollment: Codable, Sendable, Equatable {
    public struct TOTP: Codable, Sendable, Equatable {
        public var qrCode: String
        public var secret: String
        public var uri: String
        enum CodingKeys: String, CodingKey { case qrCode = "qr_code", secret, uri }
    }
    public var id: String
    public var type: String
    public var totp: TOTP
}

public struct MFAChallenge: Codable, Sendable, Equatable {
    public var id: String
    public var expiresAt: Int?
    enum CodingKeys: String, CodingKey { case id, expiresAt = "expires_at" }
}

public struct AuthenticatorAssuranceLevels: Sendable, Equatable {
    public var current: String?
    public var next: String?
}

// MARK: - JWT helpers

enum JWT {
    static func claims(_ token: String) -> [String: JSONValue]? {
        let parts = token.split(separator: ".")
        guard parts.count >= 2 else { return nil }
        var b64 = String(parts[1]).replacingOccurrences(of: "-", with: "+").replacingOccurrences(of: "_", with: "/")
        while b64.count % 4 != 0 { b64 += "=" }
        guard let data = Data(base64Encoded: b64) else { return nil }
        return try? JSONDecoder().decode([String: JSONValue].self, from: data)
    }

    static func expiry(_ token: String) -> Int? { claims(token)?["exp"]?.intValue }
}
