package io.kilerstack.client

import io.kilerstack.client.internal.Transport
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.put
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicLong
import kotlin.time.Duration
import kotlin.time.Duration.Companion.seconds

internal class Reply(val status: String, val response: JsonObject) {
    val ok: Boolean get() = status == "ok"
    val reason: String get() = (response["reason"] as? JsonPrimitive)?.contentOrNull ?: response.toString()
}

/**
 * The realtime socket (Phoenix channels, serializer 1.0.0, JSON text frames).
 * It connects on the first [RealtimeChannel.subscribe], sends a heartbeat, reconnects with backoff
 * and joins the channels again after a reconnect.
 */
public class Realtime internal constructor(
    private val tx: Transport,
    private val config: RealtimeConfig,
    private val auth: Auth,
    internal val scope: CoroutineScope,
) {
    private val socketClient: OkHttpClient = tx.client.newBuilder()
        .callTimeout(0, TimeUnit.MILLISECONDS).readTimeout(0, TimeUnit.MILLISECONDS).pingInterval(0, TimeUnit.MILLISECONDS).build()

    private val statusFlow = MutableStateFlow(SocketStatus.Disconnected)
    private val channels = ConcurrentHashMap<String, RealtimeChannel>()
    private val pending = ConcurrentHashMap<String, CompletableDeferred<Reply>>()
    private val refs = AtomicLong(0)
    private val connectLock = Mutex()

    @Volatile private var ws: WebSocket? = null

    @Volatile private var userClosed = false

    @Volatile private var opened: CompletableDeferred<Unit>? = null

    @Volatile private var heartbeatJob: Job? = null

    @Volatile private var reconnectJob: Job? = null

    @Volatile private var heartbeatRef: String? = null

    @Volatile private var explicitToken: String? = null

    /** State of the socket. */
    public val status: StateFlow<SocketStatus> = statusFlow.asStateFlow()

    init {
        scope.launch {
            auth.events.collect { e ->
                when (e) {
                    is AuthEvent.SignedIn -> setAuth(e.session.accessToken)
                    is AuthEvent.TokenRefreshed -> setAuth(e.session.accessToken)
                    AuthEvent.SignedOut -> setAuth(null)
                    is AuthEvent.UserUpdated -> Unit
                }
            }
        }
    }

    /**
     * Make a channel. [name] is the topic without the `realtime:` prefix.
     * Add bindings (`postgresChanges`, `broadcastFlow`, `presenceChanges`) before you call `subscribe`.
     * A name stays taken until [removeChannel].
     */
    public fun channel(name: String, configure: ChannelConfig.() -> Unit = {}): RealtimeChannel {
        val cfg = ChannelConfig().apply(configure)
        val ch = RealtimeChannel(this, name, cfg, config.joinTimeout)
        check(channels.putIfAbsent(ch.topic, ch) == null) { "A channel named \"$name\" exists. Call removeChannel first." }
        return ch
    }

    /** Leave the channel and forget it. */
    public suspend fun removeChannel(channel: RealtimeChannel) {
        channel.unsubscribe()
        channels.remove(channel.topic, channel)
    }

    public suspend fun removeAllChannels() {
        channels.values.toList().forEach { removeChannel(it) }
    }

    /**
     * Use [token] for the socket from now on, and tell every joined channel. Without [token] the
     * socket uses the session token, or the project key when nobody is signed in.
     */
    public suspend fun setAuth(token: String? = null) {
        explicitToken = token
        val t = token ?: auth.currentSessionOrNull?.accessToken ?: tx.apiKey
        channels.values.forEach { it.pushToken(t) }
    }

    internal suspend fun tokenForJoin(): String = explicitToken ?: auth.currentSession()?.accessToken ?: tx.apiKey

    /** Open the socket now. Subscribing does it for you. */
    public suspend fun connect() {
        ensureConnected()
    }

    /** Close the socket. Channels stay known and join again at the next [connect] or `subscribe`. */
    public fun disconnect() {
        userClosed = true
        teardown()
        ws?.close(1000, "bye")
        ws = null
        statusFlow.value = SocketStatus.Disconnected
    }

    internal fun close() {
        userClosed = true
        teardown()
        ws?.close(1000, "bye")
        ws = null
        statusFlow.value = SocketStatus.Disconnected
        channels.clear()
    }

    private fun teardown() {
        heartbeatJob?.cancel()
        reconnectJob?.cancel()
        failPending(RealtimeException("Socket closed"))
    }

    // ------------------------------------------------------------------ socket

    internal suspend fun ensureConnected() {
        if (statusFlow.value == SocketStatus.Connected) return
        connectLock.withLock {
            if (statusFlow.value == SocketStatus.Connected) return
            userClosed = false
            val done = openSocket()
            try {
                withTimeout(config.joinTimeout) { done.await() }
            } catch (e: kotlinx.coroutines.TimeoutCancellationException) {
                ws?.cancel()
                throw RealtimeException("Could not open the realtime socket within ${config.joinTimeout}")
            }
        }
    }

    private fun openSocket(): CompletableDeferred<Unit> {
        val done = CompletableDeferred<Unit>()
        opened = done
        statusFlow.value = SocketStatus.Connecting
        val url = tx.wsUrl("realtime/v1/websocket", listOf("apikey" to tx.apiKey, "vsn" to "1.0.0"))
        val socket = socketClient.newWebSocket(Request.Builder().url(url).build(), Listener(done))
        ws = socket
        return done
    }

    private inner class Listener(private val done: CompletableDeferred<Unit>) : WebSocketListener() {
        override fun onOpen(webSocket: WebSocket, response: Response) {
            if (ws !== webSocket) return
            statusFlow.value = SocketStatus.Connected
            reconnectAttempt = 0
            done.complete(Unit)
            startHeartbeat()
            channels.values.forEach { it.onSocketOpen() }
        }

        override fun onMessage(webSocket: WebSocket, text: String) {
            if (ws !== webSocket) return
            handle(text)
        }

        override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
            webSocket.close(code, reason)
        }

        override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
            dropped(webSocket, RealtimeException("Socket closed ($code)"))
        }

        override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
            dropped(webSocket, RealtimeException("Socket failed: ${t.message}", t))
        }
    }

    @Volatile private var reconnectAttempt = 0

    private fun dropped(socket: WebSocket, cause: RealtimeException) {
        if (ws !== socket) return
        ws = null
        heartbeatJob?.cancel()
        statusFlow.value = SocketStatus.Disconnected
        opened?.completeExceptionally(cause)
        failPending(cause)
        channels.values.forEach { it.onSocketClosed() }
        if (!userClosed && config.autoReconnect) scheduleReconnect()
    }

    private fun scheduleReconnect() {
        reconnectJob?.cancel()
        reconnectJob = scope.launch {
            val wait = minOf(config.reconnectBase.inWholeMilliseconds shl minOf(reconnectAttempt, 10), config.reconnectMax.inWholeMilliseconds)
            reconnectAttempt++
            delay(wait)
            if (userClosed || statusFlow.value != SocketStatus.Disconnected) return@launch
            connectLock.withLock {
                if (userClosed || statusFlow.value == SocketStatus.Connected) return@withLock
                openSocket()
            }
        }
    }

    private fun startHeartbeat() {
        heartbeatJob?.cancel()
        heartbeatRef = null
        heartbeatJob = scope.launch {
            while (true) {
                delay(config.heartbeatInterval)
                if (heartbeatRef != null) {
                    // The last heartbeat got no answer: the connection is dead.
                    ws?.cancel()
                    return@launch
                }
                val ref = nextRef()
                heartbeatRef = ref
                sendFrame("phoenix", "heartbeat", JsonObject(emptyMap()), ref, null)
            }
        }
    }

    // ------------------------------------------------------------------ frames

    internal fun nextRef(): String = refs.incrementAndGet().toString()

    internal fun sendFrame(topic: String, event: String, payload: JsonElement, ref: String?, joinRef: String?): Boolean {
        val frame = buildJsonObject {
            put("topic", topic)
            put("event", event)
            put("payload", payload)
            put("ref", ref?.let { JsonPrimitive(it) } ?: JsonNull)
            put("join_ref", joinRef?.let { JsonPrimitive(it) } ?: JsonNull)
        }
        val s = ws ?: return false
        return s.send(tx.json.encodeToString(JsonElement.serializer(), frame))
    }

    /** Send a frame and wait for its `phx_reply`. */
    internal suspend fun request(topic: String, event: String, payload: JsonElement, joinRef: String?, timeout: Duration, ref: String = nextRef()): Reply {
        val d = CompletableDeferred<Reply>()
        pending[ref] = d
        if (!sendFrame(topic, event, payload, ref, joinRef)) {
            pending.remove(ref)
            throw RealtimeException("The socket is not open")
        }
        try {
            return withTimeout(timeout) { d.await() }
        } catch (e: kotlinx.coroutines.TimeoutCancellationException) {
            throw RealtimeException("No answer to $event within $timeout")
        } finally {
            pending.remove(ref)
        }
    }

    private fun failPending(cause: Throwable) {
        val it = pending.entries.iterator()
        while (it.hasNext()) {
            val e = it.next()
            e.value.completeExceptionally(cause)
            it.remove()
        }
    }

    private fun handle(text: String) {
        val o = try {
            tx.json.parseToJsonElement(text) as? JsonObject
        } catch (_: Exception) {
            null
        } ?: return
        val topic = (o["topic"] as? JsonPrimitive)?.contentOrNull ?: return
        val event = (o["event"] as? JsonPrimitive)?.contentOrNull ?: return
        val ref = (o["ref"] as? JsonPrimitive)?.contentOrNull
        val payload = o["payload"] ?: JsonNull
        if (event == "phx_reply") {
            if (topic == "phoenix") {
                if (ref != null && ref == heartbeatRef) heartbeatRef = null
                return
            }
            val p = payload as? JsonObject
            val reply = Reply(
                (p?.get("status") as? JsonPrimitive)?.contentOrNull ?: "error",
                (p?.get("response") as? JsonObject) ?: JsonObject(emptyMap()),
            )
            if (ref != null) pending.remove(ref)?.complete(reply)
            return
        }
        channels[topic]?.onMessage(event, payload)
    }
}
