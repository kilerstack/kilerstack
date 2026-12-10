package io.kilerstack.client

import kotlinx.serialization.json.Json
import okhttp3.OkHttpClient
import kotlin.coroutines.CoroutineContext
import kotlin.time.Duration
import kotlin.time.Duration.Companion.seconds

/** Settings of a client. Set them in the block of [createKilerstackClient]. */
public class KilerstackConfig internal constructor(
    /** The project URL, for example `https://abc.base.example.com` or `http://127.0.0.1:8000/p/abc`. */
    public val url: String,
    /** The anon key (apps) or the service_role key (servers only). */
    public val key: String,
) {
    /** Bring your own OkHttp client to share pools, add interceptors or pin certificates. */
    public var httpClient: OkHttpClient? = null

    /** Where the session lives. The default keeps it in memory. */
    public var sessionStorage: SessionStorage = MemorySessionStorage()

    /** Refresh the access token before it ends. Turn it off in tests. */
    public var autoRefreshToken: Boolean = true

    /** Start the refresh this long before the access token ends. */
    public var refreshMargin: Duration = 60.seconds

    /** Total time of one request, without storage up- and downloads. Zero means no limit. */
    public var requestTimeout: Duration = 30.seconds

    /** Schema of `from()` and `rpc()`. Use `schema("name")` for one call. */
    public var defaultSchema: String = "public"

    /** Extra headers on every request. They never replace `apikey` and `Authorization`. */
    public val headers: MutableMap<String, String> = mutableMapOf()

    /** JSON settings used to decode answers. */
    public var json: Json = io.kilerstack.client.internal.defaultJson()

    /** Context of the background work: token refresh and the realtime socket. */
    public var coroutineContext: CoroutineContext = kotlinx.coroutines.Dispatchers.Default

    internal val realtimeConfig: RealtimeConfig = RealtimeConfig()

    /** Settings of the realtime socket. */
    public fun realtime(block: RealtimeConfig.() -> Unit) {
        realtimeConfig.block()
    }
}

/** Settings of the realtime socket. */
public class RealtimeConfig {
    /** Time between two heartbeats. */
    public var heartbeatInterval: Duration = 25.seconds

    /** Wait this long for the answer to a join. */
    public var joinTimeout: Duration = 10.seconds

    /** First wait before a reconnect. It doubles up to [reconnectMax]. */
    public var reconnectBase: Duration = 1.seconds

    public var reconnectMax: Duration = 10.seconds

    /** Reconnect by itself after the socket drops. */
    public var autoReconnect: Boolean = true
}
