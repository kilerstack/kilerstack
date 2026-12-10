package io.kilerstack.client

import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import okhttp3.mockwebserver.MockResponse
import org.junit.jupiter.api.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertNotNull
import kotlin.test.assertNull
import kotlin.test.assertTrue
import kotlin.time.Duration.Companion.seconds

class AuthTest {
    @Test fun `sign in sends the key and keeps the session`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json(sessionJson()))
            val c = s.client()
            val session = c.auth.signInWithPassword(email = "a@b.c", password = "pw")
            val req = s.take()
            assertEquals("/p/ref/auth/v1/token?grant_type=password", req.path)
            assertEquals(ANON, req.getHeader("apikey"))
            assertEquals("Bearer $ANON", req.getHeader("Authorization"))
            assertEquals("a@b.c", req.bodyJson().str("email"))
            assertEquals("AT1", session.accessToken)
            assertEquals("u1", c.auth.currentUser?.id)
            // The next request carries the access token.
            s.enqueue(json("[]"))
            c.from("t").select().execute()
            assertEquals("Bearer AT1", s.take().getHeader("Authorization"))
        }
    }

    @Test fun `a wrong password becomes an AuthException with the error code`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""{"code":400,"error_code":"invalid_credentials","msg":"Invalid login credentials"}""", 400))
            val e = assertFailsWith<AuthException> { s.client().auth.signInWithPassword(email = "a@b.c", password = "bad") }
            assertEquals(400, e.status)
            assertEquals("invalid_credentials", e.code)
            assertEquals("Invalid login credentials", e.message)
        }
    }

    @Test fun `sign up without a session returns the user only`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""{"id":"u9","email":"new@b.c","aud":"authenticated"}"""))
            val r = s.client().auth.signUpWith(email = "new@b.c", password = "pw", redirectTo = "myapp://cb")
            assertNull(r.session)
            assertEquals("u9", r.user?.id)
            assertEquals("/p/ref/auth/v1/signup?redirect_to=myapp://cb", s.take().dpath)
        }
    }

    @Test fun `sign up with auto confirm returns a session and signs in`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json(sessionJson(userId = "u2")))
            val c = s.client()
            val r = c.auth.signUpWith(email = "x@b.c", password = "pw")
            assertNotNull(r.session)
            assertEquals("u2", c.auth.currentUser?.id)
        }
    }

    @Test fun `email or phone is required, not both`() {
        TestServer().use { s ->
            val c = s.client()
            assertFailsWith<IllegalArgumentException> { runBlocking { c.auth.signInWithPassword(password = "x") } }
            assertFailsWith<IllegalArgumentException> { runBlocking { c.auth.signInWithPassword(email = "a", phone = "1", password = "x") } }
        }
    }

    @Test fun `otp and verify`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("{}"), json(sessionJson(access = "AT-otp")))
            val c = s.client()
            c.auth.signInWithOtp(email = "a@b.c", createUser = false)
            val otp = s.take()
            assertEquals("/p/ref/auth/v1/otp", otp.path)
            assertEquals(false, otp.bodyJson()["create_user"]!!.toString().toBoolean())
            val session = c.auth.verifyOtp(OtpType.Email, token = "123456", email = "a@b.c")
            val v = s.take().bodyJson()
            assertEquals("email", v.str("type"))
            assertEquals("123456", v.str("token"))
            assertEquals("AT-otp", session.accessToken)
        }
    }

    @Test fun `oauthUrl builds the authorize URL`() {
        TestServer().use { s ->
            val u = s.client().auth.oauthUrl("google", redirectTo = "myapp://cb", scopes = "email profile", queryParams = mapOf("prompt" to "consent"))
            assertTrue(u.startsWith("${s.url}/auth/v1/authorize?provider=google"), u)
            assertTrue("redirect_to=myapp%3A%2F%2Fcb" in u || "redirect_to=myapp://cb" in u, u)
            assertTrue("prompt=consent" in u, u)
        }
    }

    @Test fun `signInWithRedirectUrl reads the fragment`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""{"id":"u1","email":"a@b.c"}"""))
            val c = s.client()
            val exp = nowSec() + 3000
            // A JWT with only an exp claim. The library reads exp and asks the server for the user.
            val jwt = fakeJwt(exp)
            val session = c.auth.signInWithRedirectUrl("myapp://cb#access_token=$jwt&refresh_token=RT9&expires_in=3000&token_type=bearer")
            assertEquals(jwt, session.accessToken)
            assertEquals("RT9", session.refreshToken)
            assertEquals("Bearer $jwt", s.take().getHeader("Authorization"))
        }
    }

    @Test fun `signInWithRedirectUrl raises the error of the URL`() = runBlocking<Unit> {
        TestServer().use { s ->
            val e = assertFailsWith<AuthException> {
                s.client().auth.signInWithRedirectUrl("myapp://cb#error=access_denied&error_description=User+denied")
            }
            assertEquals("User denied", e.message)
        }
    }

    @Test fun `an expired access token is refreshed before the next request`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json(sessionJson(access = "OLD", expiresIn = 3, refresh = "R-old")))
            val c = s.client { autoRefreshToken = true }
            c.auth.signInWithPassword(email = "a@b.c", password = "pw")
            s.take()
            s.enqueue(json(sessionJson(access = "NEW", refresh = "R-new")), json("[]"))
            c.from("t").select().execute()
            val refresh = s.take()
            assertEquals("/p/ref/auth/v1/token?grant_type=refresh_token", refresh.path)
            assertEquals("R-old", refresh.bodyJson().str("refresh_token"))
            assertEquals("Bearer NEW", s.take().getHeader("Authorization"))
            assertEquals("NEW", c.auth.currentSessionOrNull?.accessToken)
        }
    }

    @Test fun `with autoRefreshToken off an old token stays`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json(sessionJson(access = "OLD", expiresIn = 3)), json("[]"))
            val c = s.client()
            c.auth.signInWithPassword(email = "a@b.c", password = "pw")
            s.take()
            c.from("t").select().execute()
            assertEquals("Bearer OLD", s.take().getHeader("Authorization"))
        }
    }

    @Test fun `parallel requests refresh once`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json(sessionJson(access = "OLD", expiresIn = 3)))
            val c = s.client { autoRefreshToken = true }
            c.auth.signInWithPassword(email = "a@b.c", password = "pw")
            s.take()
            s.server.dispatcher = object : okhttp3.mockwebserver.Dispatcher() {
                override fun dispatch(request: okhttp3.mockwebserver.RecordedRequest): MockResponse =
                    if (request.path!!.contains("grant_type=refresh_token")) json(sessionJson(access = "NEW")) else json("[]")
            }
            (1..5).map { async { c.from("t").select().execute() } }.awaitAll()
            val paths = (1..6).map { s.take().path!! }
            assertEquals(1, paths.count { "refresh_token" in it }, paths.toString())
        }
    }

    @Test fun `the background job refreshes before the token ends`() = runBlocking<Unit> {
        TestServer().use { s ->
            // 12 s left and a margin of 11 s: the job fires after about 1 s.
            s.enqueue(json(sessionJson(access = "OLD", expiresIn = 12)), json(sessionJson(access = "NEW")))
            val c = s.client {
                autoRefreshToken = true
                refreshMargin = 11.seconds
            }
            val events = async { c.auth.events.first { it is AuthEvent.TokenRefreshed } }
            c.auth.signInWithPassword(email = "a@b.c", password = "pw")
            val ev = within { events.await() } as AuthEvent.TokenRefreshed
            assertEquals("NEW", ev.session.accessToken)
            c.close()
        }
    }

    @Test fun `a refresh that the server refuses ends the session`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json(sessionJson(expiresIn = 3)))
            val c = s.client { autoRefreshToken = true }
            c.auth.signInWithPassword(email = "a@b.c", password = "pw")
            s.take()
            s.enqueue(json("""{"error_code":"refresh_token_already_used","msg":"Invalid Refresh Token"}""", 400), json("[]"))
            c.from("t").select().execute()
            assertNull(c.auth.currentSessionOrNull)
            s.take()
            // The request that followed used the key again.
            assertEquals("Bearer $ANON", s.take().getHeader("Authorization"))
        }
    }

    @Test fun `the session survives in a storage and loads in a new client`() = runBlocking<Unit> {
        TestServer().use { s ->
            val storage = MemorySessionStorage()
            s.enqueue(json(sessionJson(access = "PERSIST")))
            s.client { sessionStorage = storage }.auth.signInWithPassword(email = "a@b.c", password = "pw")
            val c2 = s.client { sessionStorage = storage }
            assertEquals("PERSIST", c2.auth.currentSession()?.accessToken)
            assertFalse(c2.auth.currentSession()!!.toString().contains("PERSIST"), "toString hides the token")
        }
    }

    @Test fun `signOut clears the local session even when the server says 401`() = runBlocking<Unit> {
        TestServer().use { s ->
            val storage = MemorySessionStorage()
            s.enqueue(json(sessionJson()), json("{}", 401))
            val c = s.client { sessionStorage = storage }
            c.auth.signInWithPassword(email = "a@b.c", password = "pw")
            val out = async { c.auth.events.first { it is AuthEvent.SignedOut } }
            c.auth.signOut()
            within { out.await() }
            assertNull(c.auth.currentSession())
            assertNull(storage.load())
            s.take()
            assertEquals("/p/ref/auth/v1/logout?scope=global", s.take().path)
        }
    }

    @Test fun `updateUser changes the user and emits an event`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json(sessionJson()), json("""{"id":"u1","email":"a@b.c","user_metadata":{"name":"Ada"}}"""))
            val c = s.client()
            c.auth.signInWithPassword(email = "a@b.c", password = "pw")
            val ev = async { c.auth.events.first { it is AuthEvent.UserUpdated } }
            val u = c.auth.updateUser(data = buildJsonObject { put("name", "Ada") })
            assertEquals("Ada", u.userMetadata?.get("name")?.toString()?.trim('"'))
            assertTrue(within { ev.await() } is AuthEvent.UserUpdated)
            s.take()
            val put = s.take()
            assertEquals("PUT", put.method)
            assertEquals("Ada", put.bodyJson()["data"]!!.let { (it as kotlinx.serialization.json.JsonObject).str("name") })
        }
    }

    @Test fun `password reset sends redirect_to as a query`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("{}"))
            s.client().auth.resetPasswordForEmail("a@b.c", redirectTo = "https://app/reset")
            val r = s.take()
            assertEquals("/p/ref/auth/v1/recover?redirect_to=https://app/reset", r.dpath)
        }
    }

    @Test fun `anonymous sign in posts an empty signup`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json(sessionJson(userId = "anon")))
            val session = s.client().auth.signInAnonymously()
            assertEquals("anon", session.user?.id)
            assertEquals("/p/ref/auth/v1/signup", s.take().path)
        }
    }

    @Test fun `mfa enroll challenge verify`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(
                json(sessionJson()),
                json("""{"id":"f1","type":"totp","totp":{"qr_code":"<svg/>","secret":"SECRET","uri":"otpauth://x"}}"""),
                json("""{"id":"ch1","expires_at":1893456000}"""),
                json(sessionJson(access = "AAL2")),
            )
            val c = s.client()
            c.auth.signInWithPassword(email = "a@b.c", password = "pw")
            val e = c.mfa().enroll("phone")
            assertEquals("f1", e.id)
            assertEquals("SECRET", e.secret)
            assertFalse(e.toString().contains("SECRET"))
            val ch = c.auth.mfa.challenge("f1")
            assertEquals("ch1", ch.id)
            val s2 = c.auth.mfa.verify("f1", "ch1", "123456")
            assertEquals("AAL2", s2.accessToken)
            s.take()
            assertEquals("totp", s.take().bodyJson().str("factor_type"))
            assertEquals("/p/ref/auth/v1/factors/f1/challenge", s.take().path)
            val v = s.take()
            assertEquals("/p/ref/auth/v1/factors/f1/verify", v.path)
            assertEquals("123456", v.bodyJson().str("code"))
        }
    }

    @Test fun `admin calls use the project key, not the session`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(
                json(sessionJson()),
                json("""{"users":[{"id":"a"},{"id":"b"}],"aud":"authenticated"}""").setHeader("x-total-count", "5")
                    .setHeader("link", """<https://x/auth/v1/admin/users?page=2&per_page=2>; rel="next", <https://x/auth/v1/admin/users?page=3&per_page=2>; rel="last""""),
                json("""{"id":"n1","email":"new@b.c"}"""),
                json("{}"),
                json("""{"action_link":"https://x/verify?token=t","email_otp":"123456","hashed_token":"h","verification_type":"magiclink","id":"u1","email":"a@b.c"}"""),
            )
            val c = s.client()
            c.auth.signInWithPassword(email = "a@b.c", password = "pw")
            s.take()
            val page = c.auth.admin.listUsers(page = 1, perPage = 2)
            assertEquals(listOf("a", "b"), page.users.map { it.id })
            assertEquals(5, page.total)
            assertEquals(2, page.nextPage)
            assertEquals("Bearer $ANON", s.take().getHeader("Authorization"))
            val created = c.auth.admin.createUser(AdminUserAttributes(email = "new@b.c", password = "pw", emailConfirm = true))
            assertEquals("n1", created.id)
            val cr = s.take().bodyJson()
            assertEquals("true", cr["email_confirm"].toString())
            c.auth.admin.deleteUser("n1", softDelete = true)
            val del = s.take()
            assertEquals("DELETE", del.method)
            assertEquals("/p/ref/auth/v1/admin/users/n1", del.path)
            val link = c.auth.admin.generateLink(LinkType.Magiclink, "a@b.c")
            assertEquals("123456", link.emailOtp)
            assertEquals("https://x/verify?token=t", link.actionLink)
            assertEquals("u1", link.user?.id)
        }
    }

    @Test fun `network errors are NetworkException`() = runBlocking<Unit> {
        val s = TestServer()
        val c = s.client()
        s.close()
        assertFailsWith<NetworkException> { c.auth.signInWithPassword(email = "a@b.c", password = "pw") }
        delay(1)
    }

    private fun KilerstackClient.mfa() = auth.mfa

    private fun fakeJwt(exp: Long): String {
        val enc = java.util.Base64.getUrlEncoder().withoutPadding()
        val h = enc.encodeToString("""{"alg":"HS256"}""".toByteArray())
        val p = enc.encodeToString("""{"exp":$exp,"role":"authenticated"}""".toByteArray())
        return "$h.$p.sig"
    }
}
