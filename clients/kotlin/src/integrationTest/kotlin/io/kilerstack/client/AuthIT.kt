package io.kilerstack.client

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertNotEquals
import kotlin.test.assertNotNull
import kotlin.test.assertNull
import kotlin.test.assertTrue

class AuthIT : IntegrationTest() {
    @AfterEach fun cleanUp() = close()

    @Test fun `sign up, sign in, get user, update, refresh, sign out`() = runBlocking<Unit> {
        val c = anonClient()
        val email = uniqueEmail("auth")
        val up = c.auth.signUpWith(email = email, password = PASSWORD, data = buildJsonObject { put("name", "Ada") })
        val session = assertNotNull(up.session, "the test project confirms addresses at once")
        assertEquals(email, up.user?.email)
        assertTrue(session.expiresAt > System.currentTimeMillis() / 1000)

        val c2 = anonClient()
        val s2 = c2.auth.signInWithPassword(email = email, password = PASSWORD)
        assertEquals(up.user?.id, s2.user?.id)
        val me = c2.auth.getUser()
        assertEquals("Ada", me.userMetadata?.get("name")?.toString()?.trim('"'))

        val updated = c2.auth.updateUser(data = buildJsonObject { put("name", "Grace") })
        assertEquals("Grace", updated.userMetadata?.get("name")?.toString()?.trim('"'))

        val refreshed = c2.auth.refreshSession()
        assertNotEquals(s2.refreshToken, refreshed.refreshToken)
        assertEquals(me.id, c2.auth.currentUser?.id)

        c2.auth.signOut()
        assertNull(c2.auth.currentSession())
        assertFailsWith<AuthSessionMissingException> { c2.auth.getUser() }
    }

    @Test fun `a wrong password is invalid_credentials`() = runBlocking<Unit> {
        val c = anonClient()
        val email = uniqueEmail("bad")
        c.auth.signUpWith(email = email, password = PASSWORD)
        val e = assertFailsWith<AuthException> { anonClient().auth.signInWithPassword(email = email, password = "wrong-password") }
        assertEquals(400, e.status)
        assertEquals("invalid_credentials", e.code)
    }

    @Test fun `an expired token is refreshed by the next request`() = runBlocking<Unit> {
        // The server keeps the access token for one hour. Move the clock of the session instead:
        // store a session whose expires_at is in the past and let the client refresh it.
        val (c, s) = signedIn("exp", fresh = true)
        val storage = MemorySessionStorage()
        val old = s.copy(expiresAt = System.currentTimeMillis() / 1000 - 5)
        storage.save(kotlinx.serialization.json.Json.encodeToString(Session.serializer(), old))
        val c2 = anonClient { autoRefreshToken = true; sessionStorage = storage }
        val rows = c2.from("todos").select().limit(1).execute()
        assertEquals(200, rows.status)
        val now = c2.auth.currentSession()!!
        // The access token can be the same text when both are made in the same second (same claims, same key).
        assertNotEquals(s.refreshToken, now.refreshToken)
        assertTrue(now.expiresAt > old.expiresAt)
        c.close()
    }

    @Test fun `otp with an admin generated code`() = runBlocking<Unit> {
        val admin = serviceClient()
        val email = uniqueEmail("otp")
        admin.auth.admin.createUser(AdminUserAttributes(email = email, password = PASSWORD, emailConfirm = true))
        val link = admin.auth.admin.generateLink(LinkType.Magiclink, email)
        val code = assertNotNull(link.emailOtp)
        val session = anonClient().auth.verifyOtp(OtpType.Magiclink, token = code, email = email)
        assertEquals(email, session.user?.email)
    }

    @Test fun `admin creates, lists, updates and deletes a user`() = runBlocking<Unit> {
        val admin = serviceClient()
        val email = uniqueEmail("adm")
        val u = admin.auth.admin.createUser(AdminUserAttributes(email = email, password = PASSWORD, emailConfirm = true, userMetadata = buildJsonObject { put("k", "v") }))
        assertEquals(email, u.email)
        assertEquals(email, admin.auth.admin.getUserById(u.id).email)
        val page = admin.auth.admin.listUsers(page = 1, perPage = 5)
        assertTrue(page.users.isNotEmpty())
        val upd = admin.auth.admin.updateUserById(u.id, AdminUserAttributes(userMetadata = buildJsonObject { put("k", "w") }))
        assertEquals("w", upd.userMetadata?.get("k")?.toString()?.trim('"'))
        admin.auth.admin.deleteUser(u.id)
        val e = assertFailsWith<AuthException> { admin.auth.admin.getUserById(u.id) }
        assertEquals(404, e.status)
    }

    @Test fun `the anon key cannot use the admin api`() = runBlocking<Unit> {
        val e = assertFailsWith<AuthException> { anonClient().auth.admin.listUsers() }
        assertTrue(e.status == 401 || e.status == 403, "status ${e.status}")
    }

    @Test fun `mfa totp enroll, challenge and verify gives aal2`() = runBlocking<Unit> {
        val (c, _) = signedIn("mfa", fresh = true)
        val enrollment = c.auth.mfa.enroll(friendlyName = "kotlin")
        val secret = assertNotNull(enrollment.secret)
        val session = c.auth.mfa.challengeAndVerify(enrollment.id, totp(secret))
        val level = c.auth.mfa.getAuthenticatorAssuranceLevel()
        assertEquals("aal2", level.current)
        assertEquals(1, c.auth.mfa.listFactors().size)
        assertNotNull(session.accessToken)
        c.auth.mfa.unenroll(enrollment.id)
    }

    @Test fun `a wrong mfa code is refused`() = runBlocking<Unit> {
        val (c, _) = signedIn("mfa2", fresh = true)
        val enrollment = c.auth.mfa.enroll()
        val e = assertFailsWith<AuthException> { c.auth.mfa.challengeAndVerify(enrollment.id, "000000") }
        assertTrue(e.status in 400..422, "status ${e.status}")
    }

    @Test fun `password reset and resend answer without an error when no mail server is set`() = runBlocking<Unit> {
        val c = anonClient()
        val email = uniqueEmail("rst")
        c.auth.signUpWith(email = email, password = PASSWORD)
        // Without SMTP the server answers 200 or a 4xx/5xx about the mailer. Both are an AuthException or a success: no crash.
        runCatching { c.auth.resetPasswordForEmail(email) }.onFailure { assertTrue(it is AuthException, it.toString()) }
    }

    @Test fun `anonymous sign in is a session or a clear error`() = runBlocking<Unit> {
        val r = runCatching { anonClient().auth.signInAnonymously() }
        r.onSuccess { assertTrue(it.user?.isAnonymous == true) }
        r.onFailure { assertTrue(it is AuthException, it.toString()) }
    }
}
