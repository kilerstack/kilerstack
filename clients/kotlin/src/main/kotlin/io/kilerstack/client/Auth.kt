package io.kilerstack.client

import io.kilerstack.client.internal.RawResponse
import io.kilerstack.client.internal.TokenMode
import io.kilerstack.client.internal.Transport
import io.kilerstack.client.internal.jwtClaims
import io.kilerstack.client.internal.long
import io.kilerstack.client.internal.parseObjectOrNull
import io.kilerstack.client.internal.putIfNotNull
import io.kilerstack.client.internal.string
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put

/**
 * Sign-in, sessions and users (`/auth/v1`).
 *
 * The session lives in a [SessionStorage]. When [KilerstackConfig.autoRefreshToken] is on, the
 * access token is refreshed before it ends, and every request of the client uses the fresh token.
 */
public class Auth internal constructor(
    private val tx: Transport,
    private val config: KilerstackConfig,
    private val scope: CoroutineScope,
) {
    private val mutex = Mutex()
    private val state = MutableStateFlow<Session?>(null)
    private val eventFlow = MutableSharedFlow<AuthEvent>(extraBufferCapacity = 64)
    private var loaded = false
    private var refreshJob: Job? = null

    /** What happens to the session: sign-in, sign-out, refresh, user change. */
    public val events: SharedFlow<AuthEvent> = eventFlow.asSharedFlow()

    /** The current session. It starts as null until the storage was read (call [currentSession] once). */
    public val sessionFlow: StateFlow<Session?> = state.asStateFlow()

    /** The session as last seen, without touching the storage or the network. */
    public val currentSessionOrNull: Session? get() = state.value

    /** The user of [currentSessionOrNull]. */
    public val currentUser: User? get() = state.value?.user

    /** Two-factor methods. */
    public val mfa: Mfa = Mfa(this, tx)

    /** User management with the project key. It works only with the service_role key. */
    public val admin: AdminAuth = AdminAuth(tx)

    init {
        tx.accessToken = { accessTokenOrNull() }
    }

    // ------------------------------------------------------------------ sign up and sign in

    /**
     * Create a user. Pass [email] or [phone].
     * When the server confirms addresses by mail, [SignUpResult.session] is null until the user confirms.
     */
    public suspend fun signUpWith(
        email: String? = null,
        phone: String? = null,
        password: String,
        data: JsonObject? = null,
        redirectTo: String? = null,
        captchaToken: String? = null,
    ): SignUpResult {
        requireOne(email, phone)
        val r = tx.execute(
            "POST", tx.url("auth/v1/signup", listOf("redirect_to" to redirectTo)),
            body = tx.jsonBody(
                buildJsonObject {
                    putIfNotNull("email", email)
                    putIfNotNull("phone", phone)
                    put("password", password)
                    putIfNotNull("data", data)
                    captcha(captchaToken)
                },
            ),
            token = TokenMode.Key,
        )
        val obj = checked(r)
        return if (obj.containsKey("access_token")) {
            val s = toSession(obj)
            applySession(s, AuthEvent.SignedIn(s))
            SignUpResult(s.user, s)
        } else {
            SignUpResult(tx.json.decodeFromJsonElement(User.serializer(), obj), null)
        }
    }

    /** Sign in with an email or phone and a password. */
    public suspend fun signInWithPassword(
        email: String? = null,
        phone: String? = null,
        password: String,
        captchaToken: String? = null,
    ): Session {
        requireOne(email, phone)
        val r = tx.execute(
            "POST", tx.url("auth/v1/token", listOf("grant_type" to "password")),
            body = tx.jsonBody(
                buildJsonObject {
                    putIfNotNull("email", email)
                    putIfNotNull("phone", phone)
                    put("password", password)
                    captcha(captchaToken)
                },
            ),
            token = TokenMode.Key,
        )
        val s = toSession(checked(r))
        applySession(s, AuthEvent.SignedIn(s))
        return s
    }

    /** Sign in without a password. The server sends a magic link or a code to [email] or [phone]. */
    public suspend fun signInWithOtp(
        email: String? = null,
        phone: String? = null,
        createUser: Boolean = true,
        data: JsonObject? = null,
        redirectTo: String? = null,
        channel: String? = null,
        captchaToken: String? = null,
    ) {
        requireOne(email, phone)
        val r = tx.execute(
            "POST", tx.url("auth/v1/otp", listOf("redirect_to" to redirectTo)),
            body = tx.jsonBody(
                buildJsonObject {
                    putIfNotNull("email", email)
                    putIfNotNull("phone", phone)
                    put("create_user", createUser)
                    putIfNotNull("data", data)
                    putIfNotNull("channel", channel)
                    captcha(captchaToken)
                },
            ),
            token = TokenMode.Key,
        )
        checked(r)
    }

    /** Check the code of a mail or an SMS (or the `token_hash` of a link) and sign in. */
    public suspend fun verifyOtp(
        type: OtpType,
        token: String? = null,
        tokenHash: String? = null,
        email: String? = null,
        phone: String? = null,
        redirectTo: String? = null,
    ): Session {
        val r = tx.execute(
            "POST", tx.url("auth/v1/verify", listOf("redirect_to" to redirectTo)),
            body = tx.jsonBody(
                buildJsonObject {
                    put("type", type.wire)
                    putIfNotNull("token", token)
                    putIfNotNull("token_hash", tokenHash)
                    putIfNotNull("email", email)
                    putIfNotNull("phone", phone)
                },
            ),
            token = TokenMode.Key,
        )
        val obj = checked(r)
        if (!obj.containsKey("access_token")) throw AuthException("The server sent no session", r.status, null, r.text)
        val s = toSession(obj)
        applySession(s, AuthEvent.SignedIn(s))
        return s
    }

    /** Make a user without email or phone. The server must allow anonymous sign-ins. */
    public suspend fun signInAnonymously(data: JsonObject? = null, captchaToken: String? = null): Session {
        val r = tx.execute(
            "POST", tx.url("auth/v1/signup"),
            body = tx.jsonBody(
                buildJsonObject {
                    putIfNotNull("data", data)
                    captcha(captchaToken)
                },
            ),
            token = TokenMode.Key,
        )
        val s = toSession(checked(r))
        applySession(s, AuthEvent.SignedIn(s))
        return s
    }

    /**
     * Build the URL that starts a sign-in with an OAuth [provider]. Open it in a browser.
     * The browser comes back to [redirectTo] with the tokens in the URL fragment.
     * Give that URL to [signInWithRedirectUrl].
     */
    public fun oauthUrl(
        provider: OAuthProvider,
        redirectTo: String? = null,
        scopes: String? = null,
        queryParams: Map<String, String> = emptyMap(),
    ): String {
        val q = mutableListOf<Pair<String, String?>>("provider" to provider, "redirect_to" to redirectTo, "scopes" to scopes)
        queryParams.forEach { (k, v) -> q += k to v }
        return tx.url("auth/v1/authorize", q).toString()
    }

    /** Finish an OAuth or magic-link sign-in from the URL the browser came back to. */
    public suspend fun signInWithRedirectUrl(url: String): Session {
        // The redirect URL can use a custom scheme (myapp://cb), so parse by hand.
        val hash = url.indexOf('#')
        val fragment = if (hash >= 0) url.substring(hash + 1) else ""
        val beforeHash = if (hash >= 0) url.substring(0, hash) else url
        val queryStart = beforeHash.indexOf('?')
        val query = if (queryStart >= 0) beforeHash.substring(queryStart + 1) else ""
        val params = HashMap<String, String>()
        fun addAll(raw: String) {
            for (pair in raw.split('&')) {
                if (pair.isEmpty()) continue
                val i = pair.indexOf('=')
                val k = java.net.URLDecoder.decode(if (i >= 0) pair.substring(0, i) else pair, "UTF-8")
                val v = if (i >= 0) java.net.URLDecoder.decode(pair.substring(i + 1), "UTF-8") else ""
                params[k] = v
            }
        }
        addAll(query)
        addAll(fragment)
        params["error_description"]?.let { throw AuthException(it, 400, params["error_code"] ?: params["error"]) }
        val access = params["access_token"] ?: throw AuthException("The URL has no access_token", 400, null)
        val refresh = params["refresh_token"] ?: throw AuthException("The URL has no refresh_token", 400, null)
        return setSession(access, refresh)
    }

    // ------------------------------------------------------------------ session

    /**
     * The session, read from the storage on first use. When the access token ended and
     * [KilerstackConfig.autoRefreshToken] is on, the call refreshes it first. Returns null when nobody is signed in.
     */
    public suspend fun currentSession(): Session? {
        accessTokenOrNull()
        return state.value
    }

    /** Ask the server for the user of the current token. Throws [AuthSessionMissingException] without a session. */
    public suspend fun getUser(): User {
        if (currentSession() == null) throw AuthSessionMissingException()
        val r = tx.execute("GET", tx.url("auth/v1/user"))
        val user = tx.json.decodeFromJsonElement(User.serializer(), checked(r))
        state.value?.let { s -> applySession(s.copy(user = user), null) }
        return user
    }

    /** Change email, password, phone or the user metadata of the signed-in user. */
    public suspend fun updateUser(
        email: String? = null,
        password: String? = null,
        phone: String? = null,
        data: JsonObject? = null,
        nonce: String? = null,
    ): User {
        if (currentSession() == null) throw AuthSessionMissingException()
        val r = tx.execute(
            "PUT", tx.url("auth/v1/user"),
            body = tx.jsonBody(
                buildJsonObject {
                    putIfNotNull("email", email)
                    putIfNotNull("password", password)
                    putIfNotNull("phone", phone)
                    putIfNotNull("data", data)
                    putIfNotNull("nonce", nonce)
                },
            ),
        )
        val user = tx.json.decodeFromJsonElement(User.serializer(), checked(r))
        state.value?.let { s -> applySession(s.copy(user = user), AuthEvent.UserUpdated(user)) }
        return user
    }

    /** Get a new access token with the refresh token (the given one, or the one of the session). */
    public suspend fun refreshSession(refreshToken: String? = null): Session = mutex.withLock {
        loadLocked()
        val token = refreshToken ?: state.value?.refreshToken ?: throw AuthSessionMissingException()
        refreshLocked(token)
    }

    /**
     * Use tokens you got elsewhere (for example from a server or a deep link).
     * An access token that ended, or ends soon, is replaced by a refresh.
     */
    public suspend fun setSession(accessToken: String, refreshToken: String): Session {
        val exp = jwtClaims(accessToken)?.long("exp") ?: 0L
        if (exp - nowSeconds() <= EXPIRY_SLACK_SECONDS) return refreshSession(refreshToken)
        val r = tx.execute("GET", tx.url("auth/v1/user"), bearer = accessToken)
        val user = tx.json.decodeFromJsonElement(User.serializer(), checked(r))
        val s = Session(accessToken, refreshToken, expiresIn = exp - nowSeconds(), expiresAt = exp, user = user)
        applySession(s, AuthEvent.SignedIn(s))
        return s
    }

    /**
     * Sign out. The local session ends in every case, also when the server cannot be reached.
     * With [SignOutScope.Others] the local session stays.
     */
    public suspend fun signOut(scope: SignOutScope = SignOutScope.Global) {
        val s = currentSession()
        var failure: Throwable? = null
        if (s != null) {
            try {
                val r = tx.execute("POST", tx.url("auth/v1/logout", listOf("scope" to scope.wire)))
                if (!r.ok && r.status !in IGNORED_LOGOUT) failure = authError(r)
            } catch (e: NetworkException) {
                failure = e
            }
        }
        if (scope != SignOutScope.Others) clearSession(emit = s != null)
        if (failure != null && failure is AuthException) throw failure
    }

    /** Send the password-reset mail. */
    public suspend fun resetPasswordForEmail(email: String, redirectTo: String? = null, captchaToken: String? = null) {
        val r = tx.execute(
            "POST", tx.url("auth/v1/recover", listOf("redirect_to" to redirectTo)),
            body = tx.jsonBody(
                buildJsonObject {
                    put("email", email)
                    captcha(captchaToken)
                },
            ),
            token = TokenMode.Key,
        )
        checked(r)
    }

    /** Send a confirmation mail or SMS again. [type] is `signup`, `email_change`, `sms` or `phone_change`. */
    public suspend fun resend(type: String, email: String? = null, phone: String? = null, redirectTo: String? = null) {
        requireOne(email, phone)
        val r = tx.execute(
            "POST", tx.url("auth/v1/resend", listOf("redirect_to" to redirectTo)),
            body = tx.jsonBody(
                buildJsonObject {
                    put("type", type)
                    putIfNotNull("email", email)
                    putIfNotNull("phone", phone)
                },
            ),
            token = TokenMode.Key,
        )
        checked(r)
    }

    // ------------------------------------------------------------------ internals

    internal suspend fun applyMfaSession(obj: JsonObject): Session {
        val s = toSession(obj)
        applySession(s, AuthEvent.TokenRefreshed(s))
        return s
    }

    internal fun checked(r: RawResponse): JsonObject {
        if (!r.ok) throw authError(r)
        if (r.body.isEmpty()) return JsonObject(emptyMap())
        return when (val e: JsonElement = tx.json.parseToJsonElement(r.text)) {
            is JsonObject -> e
            else -> throw AuthException("Unexpected answer of the server", r.status, null, r.text)
        }
    }

    internal fun authError(r: RawResponse): AuthException = authError(tx.json, r)

    private fun toSession(obj: JsonObject): Session {
        val s = tx.json.decodeFromJsonElement(Session.serializer(), obj)
        return if (s.expiresAt == 0L) s.copy(expiresAt = nowSeconds() + s.expiresIn) else s
    }

    private suspend fun accessTokenOrNull(): String? {
        if (!loaded) mutex.withLock { loadLocked() }
        val s = state.value ?: return null
        if (!config.autoRefreshToken || s.expiresAt - nowSeconds() > EXPIRY_SLACK_SECONDS) return s.accessToken
        return mutex.withLock {
            val cur = state.value ?: return@withLock null
            if (cur.expiresAt - nowSeconds() > EXPIRY_SLACK_SECONDS) {
                cur.accessToken
            } else {
                try {
                    refreshLocked(cur.refreshToken).accessToken
                } catch (e: AuthException) {
                    // The refresh token is dead. Stay signed in locally only when the server could not decide.
                    if (e.status in 400..499) cur.accessToken else throw e
                }
            }
        }
    }

    private suspend fun loadLocked() {
        if (loaded) return
        loaded = true
        val raw = config.sessionStorage.load() ?: return
        try {
            val s = tx.json.decodeFromString(Session.serializer(), raw)
            state.value = s
            scheduleRefresh(s)
        } catch (_: Exception) {
            config.sessionStorage.remove()
        }
    }

    /** Calls the refresh endpoint. The caller holds [mutex]. */
    private suspend fun refreshLocked(refreshToken: String): Session {
        val r = tx.execute(
            "POST", tx.url("auth/v1/token", listOf("grant_type" to "refresh_token")),
            body = tx.jsonBody(buildJsonObject { put("refresh_token", refreshToken) }),
            token = TokenMode.Key,
        )
        if (!r.ok) {
            val e = authError(r)
            // The server said no: the refresh token is used up, unknown or the user is gone.
            if (r.status in 400..403) clearSessionLocked(emit = state.value != null)
            throw e
        }
        val s = toSession(checked(r))
        applySessionLocked(s, AuthEvent.TokenRefreshed(s))
        return s
    }

    private suspend fun applySession(s: Session, event: AuthEvent?) {
        loaded = true
        applySessionLocked(s, event)
    }

    private suspend fun applySessionLocked(s: Session, event: AuthEvent?) {
        state.value = s
        loaded = true
        config.sessionStorage.save(tx.json.encodeToString(Session.serializer(), s))
        if (event != null) eventFlow.tryEmit(event)
        scheduleRefresh(s)
    }

    private suspend fun clearSession(emit: Boolean) {
        loaded = true
        clearSessionLocked(emit)
    }

    private suspend fun clearSessionLocked(emit: Boolean) {
        refreshJob?.cancel()
        state.value = null
        config.sessionStorage.remove()
        if (emit) eventFlow.tryEmit(AuthEvent.SignedOut)
    }

    private fun scheduleRefresh(s: Session) {
        refreshJob?.cancel()
        if (!config.autoRefreshToken) return
        refreshJob = scope.launch {
            val waitMs = (s.expiresAt - nowSeconds()) * 1000 - config.refreshMargin.inWholeMilliseconds
            if (waitMs > 0) delay(waitMs)
            while (isActive) {
                try {
                    mutex.withLock {
                        val cur = state.value
                        // Another path may have refreshed already.
                        if (cur != null && cur.refreshToken == s.refreshToken) refreshLocked(cur.refreshToken)
                    }
                    return@launch
                } catch (_: AuthException) {
                    return@launch
                } catch (_: NetworkException) {
                    delay(RETRY_MS)
                }
            }
        }
    }

    internal fun stop() {
        refreshJob?.cancel()
    }

    private fun requireOne(email: String?, phone: String?) {
        require((email == null) != (phone == null)) { "Pass either email or phone" }
    }

    private fun kotlinx.serialization.json.JsonObjectBuilder.captcha(token: String?) {
        if (token != null) put("gotrue_meta_security", buildJsonObject { put("captcha_token", token) })
    }

    internal companion object {
        const val EXPIRY_SLACK_SECONDS = 10L
        const val RETRY_MS = 5_000L
        val IGNORED_LOGOUT = setOf(401, 403, 404)

        fun nowSeconds(): Long = System.currentTimeMillis() / 1000

        fun authError(json: kotlinx.serialization.json.Json, r: RawResponse): AuthException {
            val o = json.parseObjectOrNull(r.text)
            val msg = o?.string("msg") ?: o?.string("message") ?: o?.string("error_description") ?: o?.string("error")
                ?: "Auth request failed with HTTP ${r.status}"
            val code = o?.string("error_code") ?: o?.string("error")
            return AuthException(msg, r.status, code, r.text)
        }
    }
}
