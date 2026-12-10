package io.kilerstack.client

import io.kilerstack.client.internal.Transport
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.serialization.json.JsonElement
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.OkHttpClient
import java.util.concurrent.TimeUnit

/**
 * Make a client for one kilerstack project.
 *
 * ```kotlin
 * val client = createKilerstackClient("http://127.0.0.1:8000/p/<ref>", "<anon key>")
 * client.auth.signInWithPassword(email = "me@example.com", password = "…")
 * val rows = client.from("todos").select().decodeList<Todo>()
 * ```
 *
 * Call [KilerstackClient.close] when you are done: it stops the token refresh and the realtime socket.
 */
public fun createKilerstackClient(url: String, key: String, configure: KilerstackConfig.() -> Unit = {}): KilerstackClient {
    val config = KilerstackConfig(url, key).apply(configure)
    return KilerstackClient(config)
}

/** One project: auth, REST, storage, functions and realtime. */
public class KilerstackClient internal constructor(config: KilerstackConfig) : AutoCloseable {
    private val scope = CoroutineScope(SupervisorJob() + config.coroutineContext)
    private val tx: Transport
    private val rest: PostgrestClient

    /** Sign-in, sessions and users. */
    public val auth: Auth

    /** Buckets and files. */
    public val storage: Storage

    /** Edge Functions. */
    public val functions: Functions

    /** Broadcast, presence and database changes. */
    public val realtime: Realtime

    init {
        val base = config.url.trimEnd('/').toHttpUrl()
        val http = (config.httpClient ?: OkHttpClient()).newBuilder().apply {
            callTimeout(config.requestTimeout.inWholeMilliseconds, TimeUnit.MILLISECONDS)
        }.build()
        tx = Transport(http, config.json, base, config.key, config.headers.toMap())
        auth = Auth(tx, config, scope)
        rest = PostgrestClient(tx, config.defaultSchema)
        storage = Storage(tx)
        functions = Functions(tx)
        realtime = Realtime(tx, config.realtimeConfig, auth, scope)
    }

    /** Start a query on a table or a view of the default schema. */
    public fun from(table: String): PostgrestTable = rest.from(table)

    /** Call a Postgres function of the default schema. See [PostgrestClient.rpc]. */
    public fun rpc(function: String, params: JsonElement? = null, head: Boolean = false, get: Boolean = false, count: Count? = null): PostgrestQuery =
        rest.rpc(function, params, head, get, count)

    /** `from()` and `rpc()` on another schema. The schema must be exposed in the Data API settings. */
    public fun schema(name: String): PostgrestClient = PostgrestClient(tx_(), name)

    private fun tx_(): Transport = tx

    /** Stop the token refresh and close the realtime socket. The HTTP pool of a shared OkHttp client stays open. */
    override fun close() {
        realtime.close()
        auth.stop()
        scope.cancel()
    }
}
