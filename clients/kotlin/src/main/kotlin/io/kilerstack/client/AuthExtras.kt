package io.kilerstack.client

import io.kilerstack.client.internal.TokenMode
import io.kilerstack.client.internal.Transport
import io.kilerstack.client.internal.jwtClaims
import io.kilerstack.client.internal.putIfNotNull
import io.kilerstack.client.internal.string
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put

/** Time-based one-time passwords (authenticator apps) as a second factor. */
public class Mfa internal constructor(private val auth: Auth, private val tx: Transport) {
    /** Start the enrolment. Show [MfaEnrollment.qrCode] (an SVG data URI) or [MfaEnrollment.secret] to the user. */
    public suspend fun enroll(friendlyName: String? = null, issuer: String? = null): MfaEnrollment {
        val r = tx.execute(
            "POST", tx.url("auth/v1/factors"),
            body = tx.jsonBody(
                buildJsonObject {
                    put("factor_type", "totp")
                    putIfNotNull("friendly_name", friendlyName)
                    putIfNotNull("issuer", issuer)
                },
            ),
        )
        val o = auth.checked(r)
        val totp = o["totp"] as? JsonObject
        return MfaEnrollment(
            id = o.string("id") ?: throw AuthException("No factor id in the answer", r.status, null, r.text),
            type = o.string("type") ?: "totp",
            qrCode = totp?.string("qr_code"),
            secret = totp?.string("secret"),
            uri = totp?.string("uri"),
        )
    }

    /** Ask the server for a challenge of [factorId]. */
    public suspend fun challenge(factorId: String): MfaChallenge {
        val r = tx.execute("POST", tx.url("auth/v1/factors/$factorId/challenge"))
        val o = auth.checked(r)
        return MfaChallenge(o.string("id") ?: throw AuthException("No challenge id", r.status, null, r.text), o.string("expires_at")?.toLongOrNull())
    }

    /** Answer the challenge with the 6-digit [code]. The session becomes `aal2`. */
    public suspend fun verify(factorId: String, challengeId: String, code: String): Session {
        val r = tx.execute(
            "POST", tx.url("auth/v1/factors/$factorId/verify"),
            body = tx.jsonBody(
                buildJsonObject {
                    put("challenge_id", challengeId)
                    put("code", code)
                },
            ),
        )
        return auth.applyMfaSession(auth.checked(r))
    }

    /** [challenge] and [verify] in one call. */
    public suspend fun challengeAndVerify(factorId: String, code: String): Session =
        verify(factorId, challenge(factorId).id, code)

    /** Remove a factor. */
    public suspend fun unenroll(factorId: String) {
        auth.checked(tx.execute("DELETE", tx.url("auth/v1/factors/$factorId")))
    }

    /** The verified TOTP factors of the signed-in user. */
    public suspend fun listFactors(): List<Factor> =
        auth.getUser().factors.orEmpty().filter { it.status == "verified" && it.factorType == "totp" }

    /** Read `aal` from the access token. [AssuranceLevel.next] is `aal2` when the user has a verified factor. */
    public suspend fun getAuthenticatorAssuranceLevel(): AssuranceLevel {
        val s = auth.currentSession() ?: throw AuthSessionMissingException()
        val current = jwtClaims(s.accessToken)?.string("aal")
        val verified = s.user?.factors.orEmpty().any { it.status == "verified" }
        return AssuranceLevel(current, if (verified) "aal2" else current)
    }
}

/**
 * User management with the project key (`/auth/v1/admin`). Use it on a server with the service_role key.
 * The anon key gets `403`. Never put the service_role key into an app.
 */
public class AdminAuth internal constructor(private val tx: Transport) {
    private fun err(r: io.kilerstack.client.internal.RawResponse) = Auth.authError(tx.json, r)

    private fun obj(r: io.kilerstack.client.internal.RawResponse): JsonObject {
        if (!r.ok) throw err(r)
        return tx.json.parseToJsonElement(r.text).jsonObject
    }

    /** One page of users. [AdminUserList.nextPage] is null on the last page. */
    public suspend fun listUsers(page: Int = 1, perPage: Int = 50): AdminUserList {
        val r = tx.execute(
            "GET", tx.url("auth/v1/admin/users", listOf("page" to page.toString(), "per_page" to perPage.toString())),
            token = TokenMode.Key,
        )
        val o = obj(r)
        val users = (o["users"] as? JsonArray).orEmpty().map { tx.json.decodeFromJsonElement(User.serializer(), it) }
        val total = r.headers["x-total-count"]?.toLongOrNull()
        val next = r.headers["link"]?.let { link ->
            Regex("""<[^>]*[?&]page=(\d+)[^>]*>;\s*rel="next"""").find(link)?.groupValues?.get(1)?.toIntOrNull()
        }
        return AdminUserList(users, total, next)
    }

    public suspend fun getUserById(id: String): User =
        tx.json.decodeFromJsonElement(User.serializer(), obj(tx.execute("GET", tx.url("auth/v1/admin/users/$id"), token = TokenMode.Key)))

    public suspend fun createUser(attributes: AdminUserAttributes): User =
        tx.json.decodeFromJsonElement(
            User.serializer(),
            obj(tx.execute("POST", tx.url("auth/v1/admin/users"), body = tx.jsonBody(attributes.toJson()), token = TokenMode.Key)),
        )

    public suspend fun updateUserById(id: String, attributes: AdminUserAttributes): User =
        tx.json.decodeFromJsonElement(
            User.serializer(),
            obj(tx.execute("PUT", tx.url("auth/v1/admin/users/$id"), body = tx.jsonBody(attributes.toJson()), token = TokenMode.Key)),
        )

    /** Delete a user. With [softDelete] the row stays and the identity data goes. */
    public suspend fun deleteUser(id: String, softDelete: Boolean = false) {
        val r = tx.execute(
            "DELETE", tx.url("auth/v1/admin/users/$id"),
            body = tx.jsonBody(buildJsonObject { put("should_soft_delete", softDelete) }),
            token = TokenMode.Key,
        )
        if (!r.ok) throw err(r)
    }

    /** Make a link (and a code) without sending a mail. */
    public suspend fun generateLink(
        type: LinkType,
        email: String,
        password: String? = null,
        newEmail: String? = null,
        data: JsonObject? = null,
        redirectTo: String? = null,
    ): GeneratedLink {
        val o = obj(
            tx.execute(
                "POST", tx.url("auth/v1/admin/generate_link"),
                body = tx.jsonBody(
                    buildJsonObject {
                        put("type", type.wire)
                        put("email", email)
                        putIfNotNull("password", password)
                        putIfNotNull("new_email", newEmail)
                        putIfNotNull("data", data)
                        putIfNotNull("redirect_to", redirectTo)
                    },
                ),
                token = TokenMode.Key,
            ),
        )
        return GeneratedLink(
            actionLink = o.string("action_link"),
            emailOtp = o.string("email_otp"),
            hashedToken = o.string("hashed_token"),
            redirectTo = o.string("redirect_to"),
            verificationType = o.string("verification_type"),
            user = tx.json.decodeFromJsonElement(User.serializer(), o),
        )
    }

    /** Send an invitation mail. */
    public suspend fun inviteUserByEmail(email: String, data: JsonObject? = null, redirectTo: String? = null): User =
        tx.json.decodeFromJsonElement(
            User.serializer(),
            obj(
                tx.execute(
                    "POST", tx.url("auth/v1/invite", listOf("redirect_to" to redirectTo)),
                    body = tx.jsonBody(
                        buildJsonObject {
                            put("email", email)
                            putIfNotNull("data", data)
                        },
                    ),
                    token = TokenMode.Key,
                ),
            ),
        )

    private fun AdminUserAttributes.toJson(): JsonObject = buildJsonObject {
        putIfNotNull("email", email)
        putIfNotNull("phone", phone)
        putIfNotNull("password", password)
        putIfNotNull("email_confirm", emailConfirm)
        putIfNotNull("phone_confirm", phoneConfirm)
        putIfNotNull("user_metadata", userMetadata)
        putIfNotNull("app_metadata", appMetadata)
        putIfNotNull("role", role)
        putIfNotNull("ban_duration", banDuration)
    }
}

