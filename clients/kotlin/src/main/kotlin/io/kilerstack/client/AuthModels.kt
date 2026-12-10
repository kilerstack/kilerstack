package io.kilerstack.client

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonObject

/** A user of the project (`auth.users`). */
@Serializable
public data class User(
    val id: String,
    val aud: String? = null,
    val role: String? = null,
    val email: String? = null,
    val phone: String? = null,
    @SerialName("email_confirmed_at") val emailConfirmedAt: String? = null,
    @SerialName("phone_confirmed_at") val phoneConfirmedAt: String? = null,
    @SerialName("confirmed_at") val confirmedAt: String? = null,
    @SerialName("last_sign_in_at") val lastSignInAt: String? = null,
    @SerialName("created_at") val createdAt: String? = null,
    @SerialName("updated_at") val updatedAt: String? = null,
    @SerialName("banned_until") val bannedUntil: String? = null,
    @SerialName("app_metadata") val appMetadata: JsonObject? = null,
    @SerialName("user_metadata") val userMetadata: JsonObject? = null,
    @SerialName("is_anonymous") val isAnonymous: Boolean = false,
    val identities: List<UserIdentity>? = null,
    val factors: List<Factor>? = null,
)

@Serializable
public data class UserIdentity(
    val id: String? = null,
    @SerialName("user_id") val userId: String? = null,
    val provider: String? = null,
    @SerialName("identity_data") val identityData: JsonObject? = null,
    @SerialName("created_at") val createdAt: String? = null,
)

/** A multi-factor method of a user. */
@Serializable
public data class Factor(
    val id: String,
    @SerialName("factor_type") val factorType: String? = null,
    @SerialName("friendly_name") val friendlyName: String? = null,
    val status: String? = null,
)

/**
 * A login. [expiresAt] is in seconds since the Unix epoch.
 * The tokens are secrets: this class hides them in [toString].
 */
@Serializable
public data class Session(
    @SerialName("access_token") val accessToken: String,
    @SerialName("refresh_token") val refreshToken: String,
    @SerialName("token_type") val tokenType: String = "bearer",
    @SerialName("expires_in") val expiresIn: Long = 0,
    @SerialName("expires_at") val expiresAt: Long = 0,
    val user: User? = null,
) {
    override fun toString(): String = "Session(user=${user?.id}, expiresAt=$expiresAt, tokens=<hidden>)"
}

/** Answer of [Auth.signUpWith]. [session] is null when the server wants the address confirmed first. */
public data class SignUpResult(val user: User?, val session: Session?)

/** What happens to the other sessions of the user when you sign out. */
public enum class SignOutScope(internal val wire: String) {
    /** All sessions of the user. */
    Global("global"),

    /** Only this session. */
    Local("local"),

    /** All sessions except this one. */
    Others("others"),
}

/** The `type` of [Auth.verifyOtp]. */
public enum class OtpType(internal val wire: String) {
    Signup("signup"),
    Invite("invite"),
    Magiclink("magiclink"),
    Recovery("recovery"),
    EmailChange("email_change"),
    Email("email"),
    Sms("sms"),
    PhoneChange("phone_change"),
}

/** Something that happened to the session. See [Auth.events]. */
public sealed interface AuthEvent {
    public data class SignedIn(val session: Session) : AuthEvent
    public data object SignedOut : AuthEvent
    public data class TokenRefreshed(val session: Session) : AuthEvent
    public data class UserUpdated(val user: User) : AuthEvent
}

/** An OAuth provider name as the server knows it, for example `google` or `github`. */
public typealias OAuthProvider = String

/** A pluggable place for the session. Android apps can back it with EncryptedSharedPreferences. */
public interface SessionStorage {
    public suspend fun load(): String?
    public suspend fun save(value: String)
    public suspend fun remove()
}

/** Keeps the session in memory only. This is the default. */
public class MemorySessionStorage : SessionStorage {
    @Volatile
    private var value: String? = null
    override suspend fun load(): String? = value
    override suspend fun save(value: String) {
        this.value = value
    }

    override suspend fun remove() {
        value = null
    }
}

/** Fields of [AdminAuth.createUser] and [AdminAuth.updateUserById]. A null field is left out. */
public data class AdminUserAttributes(
    val email: String? = null,
    val phone: String? = null,
    val password: String? = null,
    val emailConfirm: Boolean? = null,
    val phoneConfirm: Boolean? = null,
    val userMetadata: JsonObject? = null,
    val appMetadata: JsonObject? = null,
    val role: String? = null,
    /** For example `"24h"`, or `"none"` to lift a ban. */
    val banDuration: String? = null,
)

public data class AdminUserList(val users: List<User>, val total: Long?, val nextPage: Int?)

/** Type of a link of [AdminAuth.generateLink]. */
public enum class LinkType(internal val wire: String) {
    Signup("signup"),
    Invite("invite"),
    Magiclink("magiclink"),
    Recovery("recovery"),
    EmailChangeCurrent("email_change_current"),
    EmailChangeNew("email_change_new"),
}

public data class GeneratedLink(
    val actionLink: String?,
    val emailOtp: String?,
    val hashedToken: String?,
    val redirectTo: String?,
    val verificationType: String?,
    val user: User?,
)

/** Result of [Mfa.enroll]. The secret and the QR code are shown once. */
public data class MfaEnrollment(val id: String, val type: String, val qrCode: String?, val secret: String?, val uri: String?) {
    override fun toString(): String = "MfaEnrollment(id=$id, type=$type, secret=<hidden>)"
}

public data class MfaChallenge(val id: String, val expiresAt: Long?)

/** `aal1` (password) or `aal2` (password and second factor), read from the access token. */
public data class AssuranceLevel(val current: String?, val next: String?)
