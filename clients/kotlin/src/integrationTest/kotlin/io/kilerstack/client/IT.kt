package io.kilerstack.client

import kotlinx.coroutines.delay
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withTimeout
import org.junit.jupiter.api.Assumptions
import org.junit.jupiter.api.BeforeEach
import java.util.UUID
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec
import kotlin.time.Duration.Companion.seconds

/** Settings of the real server. The tests skip when the environment is empty. */
object Env {
    val url: String? = System.getenv("KILERSTACK_IT_URL")
    val anon: String? = System.getenv("KILERSTACK_IT_ANON_KEY")
    val service: String? = System.getenv("KILERSTACK_IT_SERVICE_KEY")
    val available: Boolean get() = url != null && anon != null && service != null
}

abstract class IntegrationTest {
    private val opened = mutableListOf<KilerstackClient>()

    @BeforeEach
    fun needServer() {
        Assumptions.assumeTrue(Env.available, "Set KILERSTACK_IT_URL, KILERSTACK_IT_ANON_KEY and KILERSTACK_IT_SERVICE_KEY (scripts/it.sh does it)")
    }

    fun anonClient(configure: KilerstackConfig.() -> Unit = {}): KilerstackClient =
        createKilerstackClient(Env.url!!, Env.anon!!) {
            autoRefreshToken = false
            configure()
        }.also { opened += it }

    fun serviceClient(): KilerstackClient = createKilerstackClient(Env.url!!, Env.service!!) { autoRefreshToken = false }.also { opened += it }

    /**
     * A client that is signed in. The gateway allows 10 sign-ups per minute per IP for the anon key,
     * so users come from the admin API. With [fresh] the user and the session are new: use it for
     * tests that refresh, sign out or add a second factor. Without it, all tests share one session.
     */
    suspend fun signedIn(label: String = "kt", fresh: Boolean = false, configure: KilerstackConfig.() -> Unit = {}): Pair<KilerstackClient, Session> {
        val session = if (fresh) SharedUser.create(label) else SharedUser.session()
        val storage = MemorySessionStorage()
        storage.save(kotlinx.serialization.json.Json.encodeToString(Session.serializer(), session))
        val c = anonClient {
            sessionStorage = storage
            configure()
        }
        c.auth.currentSession()
        return c to session
    }

    fun close() {
        opened.forEach { it.close() }
        opened.clear()
    }

    companion object {
        const val PASSWORD = "Passw0rd!kotlin-it"
        fun uniqueEmail(label: String) = "$label-${UUID.randomUUID().toString().take(8)}@example.com"
    }
}

/** Retry [block] until it returns non-null, for at most [seconds]. For things that happen a moment later. */
suspend fun <T : Any> eventually(seconds: Int = 20, block: suspend () -> T?): T = withTimeout(seconds.seconds + 5.seconds) {
    val end = System.currentTimeMillis() + seconds * 1000L
    var last: Throwable? = null
    while (System.currentTimeMillis() < end) {
        try {
            block()?.let { return@withTimeout it }
        } catch (e: Exception) {
            last = e
        }
        delay(250)
    }
    throw AssertionError("Condition not met in $seconds s", last)
}

/** RFC 6238 TOTP (SHA-1, 30 s, 6 digits) from a Base32 secret. */
fun totp(secretBase32: String, atMillis: Long = System.currentTimeMillis()): String {
    val alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
    var bits = 0
    var value = 0
    val out = java.io.ByteArrayOutputStream()
    for (ch in secretBase32.uppercase().filter { it in alphabet }) {
        value = (value shl 5) or alphabet.indexOf(ch)
        bits += 5
        if (bits >= 8) {
            out.write((value shr (bits - 8)) and 0xff)
            bits -= 8
        }
    }
    val counter = atMillis / 1000 / 30
    val msg = java.nio.ByteBuffer.allocate(8).putLong(counter).array()
    val mac = Mac.getInstance("HmacSHA1").apply { init(SecretKeySpec(out.toByteArray(), "HmacSHA1")) }.doFinal(msg)
    val off = mac.last().toInt() and 0x0f
    val bin = ((mac[off].toInt() and 0x7f) shl 24) or ((mac[off + 1].toInt() and 0xff) shl 16) or ((mac[off + 2].toInt() and 0xff) shl 8) or (mac[off + 3].toInt() and 0xff)
    return (bin % 1_000_000).toString().padStart(6, '0')
}

/** One user for all tests that only read and write data. Made through the admin API (not rate limited). */
object SharedUser {
    private val lock = kotlinx.coroutines.sync.Mutex()
    private var shared: Session? = null

    suspend fun session(): Session = lock.withLock { shared ?: create("shared").also { shared = it } }

    suspend fun create(label: String): Session {
        val admin = createKilerstackClient(Env.url!!, Env.service!!) { autoRefreshToken = false }
        val anon = createKilerstackClient(Env.url!!, Env.anon!!) { autoRefreshToken = false }
        try {
            val email = IntegrationTest.uniqueEmail(label)
            admin.auth.admin.createUser(AdminUserAttributes(email = email, password = IntegrationTest.PASSWORD, emailConfirm = true))
            return anon.auth.signInWithPassword(email = email, password = IntegrationTest.PASSWORD)
        } finally {
            admin.close()
            anon.close()
        }
    }
}
