package io.kilerstack.client

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Job
import kotlinx.coroutines.TimeoutCancellationException
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.put
import kotlinx.serialization.serializer
import java.util.concurrent.CopyOnWriteArrayList
import kotlin.time.Duration
import kotlin.time.Duration.Companion.seconds

/**
 * One topic on the realtime socket: broadcast, presence and database changes.
 *
 * Add the bindings first, then [subscribe]:
 * ```kotlin
 * val ch = client.realtime.channel("room") { receiveOwnBroadcasts = true }
 * val inserts = ch.postgresChanges(PostgresEvent.Insert, table = "messages")
 * val pings = ch.broadcastFlow("ping")
 * launch(start = CoroutineStart.UNDISPATCHED) { inserts.collect { println(it.record) } }
 * ch.subscribe()
 * ch.broadcast("ping", buildJsonObject { put("n", 1) })
 * ```
 * Each flow is hot. Collect it before the events arrive. A slow collector loses the oldest events when 256 are waiting.
 */
public class RealtimeChannel internal constructor(
    private val rt: Realtime,
    public val name: String,
    private val config: ChannelConfig,
    private val joinTimeout: Duration,
) {
    /** The topic on the wire. */
    public val topic: String = "realtime:$name"

    private val statusFlow = MutableStateFlow(ChannelStatus.Unsubscribed)
    private val errorFlow = MutableSharedFlow<RealtimeException>(extraBufferCapacity = 16, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    private val presenceFlow = MutableSharedFlow<PresenceChange>(extraBufferCapacity = 256, onBufferOverflow = BufferOverflow.DROP_OLDEST)

    private class PgBinding(val event: PostgresEvent, val schema: String, val table: String, val filter: String?) {
        val flow = MutableSharedFlow<PostgresChange>(extraBufferCapacity = 256, onBufferOverflow = BufferOverflow.DROP_OLDEST)

        @Volatile var id: Long = -1
    }

    private class BroadcastBinding(val event: String) {
        val flow = MutableSharedFlow<BroadcastMessage>(extraBufferCapacity = 256, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    }

    private val pgBindings = CopyOnWriteArrayList<PgBinding>()
    private val bcastBindings = CopyOnWriteArrayList<BroadcastBinding>()
    private var presenceRequested = false

    @Volatile private var wanted = false

    @Volatile private var joinRef: String? = null

    @Volatile private var joinJob: Job? = null

    @Volatile private var waiter: CompletableDeferred<Unit>? = null

    @Volatile private var lastError: String? = null

    private val presenceLock = Any()
    private var presence: Map<String, List<JsonObject>> = emptyMap()

    /** State of the channel. */
    public val status: StateFlow<ChannelStatus> = statusFlow.asStateFlow()

    /** Errors the server reports for this channel (bad token, policy refusal, rate limit). */
    public val errors: SharedFlow<RealtimeException> = errorFlow.asSharedFlow()

    // ------------------------------------------------------------------ bindings

    /**
     * Listen to row changes. The table must be in the `supabase_realtime` publication.
     * [filter] uses the PostgREST syntax of one column, for example `"id=eq.7"`.
     * Call it before [subscribe].
     */
    public fun postgresChanges(
        event: PostgresEvent = PostgresEvent.All,
        schema: String = "public",
        table: String = "*",
        filter: String? = null,
    ): Flow<PostgresChange> {
        checkNotJoined()
        val b = PgBinding(event, schema, table, filter)
        pgBindings += b
        return b.flow
    }

    /** Listen to broadcasts named [event]. `"*"` takes every event. Call it before [subscribe]. */
    public fun broadcastFlow(event: String = "*"): Flow<BroadcastMessage> {
        checkNotJoined()
        val b = BroadcastBinding(event)
        bcastBindings += b
        return b.flow
    }

    /** Listen to joins and leaves. The first value is the state you joined into. Call it before [subscribe]. */
    public fun presenceChanges(): Flow<PresenceChange> {
        checkNotJoined()
        presenceRequested = true
        return presenceFlow.asSharedFlow()
    }

    /** Everybody who is present now, by key. */
    public fun presenceState(): Map<String, List<JsonObject>> = synchronized(presenceLock) { presence.mapValues { (_, v) -> v.map(::stripPhx) } }

    private fun checkNotJoined() {
        check(statusFlow.value == ChannelStatus.Unsubscribed) { "Add bindings before subscribe()" }
    }

    // ------------------------------------------------------------------ subscribe

    /**
     * Join the channel. It returns when the server confirmed, and throws [RealtimeException] when
     * that takes longer than [timeout]. A join that the server refuses is tried again with backoff
     * until the timeout ends (a cold realtime tenant can refuse the first join).
     */
    public suspend fun subscribe(timeout: Duration = 10.seconds) {
        if (statusFlow.value == ChannelStatus.Subscribed) return
        wanted = true
        lastError = null
        statusFlow.value = ChannelStatus.Subscribing
        val ready = CompletableDeferred<Unit>()
        waiter = ready
        try {
            rt.ensureConnected()
            startJoin()
            withTimeout(timeout) { ready.await() }
        } catch (e: TimeoutCancellationException) {
            abort()
            throw RealtimeException("Subscribe to $name timed out after $timeout" + (lastError?.let { ": $it" } ?: ""))
        } catch (e: Throwable) {
            abort()
            throw e
        }
    }

    /** Leave the channel. Your presence ends. The bindings stay, so you can [subscribe] again. */
    public suspend fun unsubscribe() {
        wanted = false
        joinJob?.cancel()
        if (statusFlow.value == ChannelStatus.Unsubscribed) return
        statusFlow.value = ChannelStatus.Unsubscribing
        try {
            if (rt.status.value == SocketStatus.Connected) rt.request(topic, "phx_leave", JsonObject(emptyMap()), joinRef, 2.seconds)
        } catch (_: RealtimeException) {
            // The socket is gone: the server leaves for us.
        }
        statusFlow.value = ChannelStatus.Unsubscribed
        synchronized(presenceLock) { presence = emptyMap() }
    }

    private fun abort() {
        wanted = false
        joinJob?.cancel()
        statusFlow.value = ChannelStatus.Unsubscribed
        if (rt.status.value == SocketStatus.Connected) {
            rt.sendFrame(topic, "phx_leave", JsonObject(emptyMap()), rt.nextRef(), joinRef)
        }
    }

    private fun startJoin() = synchronized(this) {
        val cur = joinJob
        if (cur != null && cur.isActive) return@synchronized
        joinJob = rt.scope.launch {
            var attempt = 0
            while (wanted && statusFlow.value != ChannelStatus.Subscribed) {
                try {
                    val ref = rt.nextRef()
                    joinRef = ref
                    val reply = rt.request(topic, "phx_join", joinPayload(), ref, joinTimeout, ref)
                    if (reply.ok) {
                        onJoined(reply)
                        return@launch
                    }
                    lastError = reply.reason
                    errorFlow.tryEmit(RealtimeException(reply.reason))
                } catch (e: RealtimeException) {
                    lastError = e.message
                    // No socket: the reconnect starts the join again.
                    if (rt.status.value != SocketStatus.Connected) return@launch
                }
                attempt++
                delay(minOf(1_000L shl minOf(attempt - 1, 4), 10_000L))
            }
        }
    }

    private suspend fun joinPayload(): JsonObject {
        val token = rt.tokenForJoin()
        return buildJsonObject {
            put("config", buildJsonObject {
                put("broadcast", buildJsonObject {
                    put("ack", config.acknowledgeBroadcasts)
                    put("self", config.receiveOwnBroadcasts)
                })
                put("presence", buildJsonObject {
                    put("key", config.presenceKey)
                    put("enabled", presenceRequested || config.enablePresence || config.presenceKey.isNotEmpty())
                })
                put("postgres_changes", buildJsonArray {
                    for (b in pgBindings) add(buildJsonObject {
                        put("event", b.event.wire)
                        put("schema", b.schema)
                        put("table", b.table)
                        if (b.filter != null) put("filter", b.filter)
                    })
                })
                put("private", config.private)
            })
            put("access_token", token)
        }
    }

    private fun onJoined(reply: Reply) {
        val ids = reply.response["postgres_changes"] as? JsonArray
        if (ids != null) {
            pgBindings.forEachIndexed { i, b ->
                val id = (ids.getOrNull(i) as? JsonObject)?.get("id") as? JsonPrimitive
                b.id = id?.contentOrNull?.toLongOrNull() ?: -1
            }
        }
        statusFlow.value = ChannelStatus.Subscribed
        waiter?.complete(Unit)
    }

    internal fun onSocketOpen() {
        if (wanted) {
            statusFlow.value = ChannelStatus.Subscribing
            startJoin()
        }
    }

    internal fun onSocketClosed() {
        joinJob?.cancel()
        statusFlow.value = if (wanted) ChannelStatus.Subscribing else ChannelStatus.Unsubscribed
    }

    // ------------------------------------------------------------------ send

    /**
     * Send a broadcast to the channel. With [ChannelConfig.acknowledgeBroadcasts] the call returns
     * after the server confirmed and throws when it refused.
     */
    public suspend fun broadcast(event: String, payload: JsonElement = JsonObject(emptyMap())) {
        requireSubscribed()
        val body = buildJsonObject {
            put("type", "broadcast")
            put("event", event)
            put("payload", payload)
        }
        if (config.acknowledgeBroadcasts) {
            val r = rt.request(topic, "broadcast", body, joinRef, 10.seconds)
            if (!r.ok) throw RealtimeException("Broadcast refused: ${r.reason}")
        } else if (!rt.sendFrame(topic, "broadcast", body, rt.nextRef(), joinRef)) {
            throw RealtimeException("The socket is not open")
        }
    }

    /** [broadcast] with a typed payload. */
    public suspend inline fun <reified T> broadcast(event: String, payload: T, json: Json = Json { encodeDefaults = true }) {
        broadcast(event, json.encodeToJsonElement(serializer<T>(), payload))
    }

    /** Announce yourself. Calling it again replaces your entry. */
    public suspend fun track(payload: JsonObject) {
        requireSubscribed()
        val r = rt.request(
            topic, "presence",
            buildJsonObject {
                put("type", "presence")
                put("event", "track")
                put("payload", payload)
            },
            joinRef, 10.seconds,
        )
        if (!r.ok) throw RealtimeException("Track refused: ${r.reason}")
    }

    /** Remove your presence entry. */
    public suspend fun untrack() {
        requireSubscribed()
        val r = rt.request(
            topic, "presence",
            buildJsonObject {
                put("type", "presence")
                put("event", "untrack")
            },
            joinRef, 10.seconds,
        )
        if (!r.ok) throw RealtimeException("Untrack refused: ${r.reason}")
    }

    internal fun pushToken(token: String) {
        if (statusFlow.value == ChannelStatus.Subscribed) {
            rt.sendFrame(topic, "access_token", buildJsonObject { put("access_token", token) }, rt.nextRef(), joinRef)
        }
    }

    private fun requireSubscribed() {
        if (statusFlow.value != ChannelStatus.Subscribed) throw RealtimeException("Channel \"$name\" is not subscribed")
    }

    // ------------------------------------------------------------------ receive

    internal fun onMessage(event: String, payload: JsonElement) {
        val p = payload as? JsonObject
        when (event) {
            "postgres_changes" -> onPostgres(p ?: return)
            "broadcast" -> {
                val ev = (p?.get("event") as? JsonPrimitive)?.contentOrNull ?: return
                val msg = BroadcastMessage(ev, p["payload"] ?: JsonNull)
                for (b in bcastBindings) if (b.event == "*" || b.event == ev) b.flow.tryEmit(msg)
            }
            "presence_state" -> if (p != null) syncState(p)
            "presence_diff" -> if (p != null) syncDiff(p)
            "system" -> {
                if ((p?.get("status") as? JsonPrimitive)?.contentOrNull == "error") {
                    val m = (p["message"] as? JsonPrimitive)?.contentOrNull ?: "system error"
                    lastError = m
                    errorFlow.tryEmit(RealtimeException(m))
                }
            }
            "phx_error" -> {
                errorFlow.tryEmit(RealtimeException("Channel \"$name\" crashed on the server"))
                if (wanted) {
                    statusFlow.value = ChannelStatus.Subscribing
                    startJoin()
                }
            }
            "phx_close" -> {
                // The server closed the channel (for example after a bad token). It stays closed.
                if (statusFlow.value != ChannelStatus.Unsubscribing) {
                    wanted = false
                    joinJob?.cancel()
                    statusFlow.value = ChannelStatus.Unsubscribed
                }
            }
        }
    }

    private fun onPostgres(p: JsonObject) {
        val data = p["data"] as? JsonObject ?: return
        val ids = (p["ids"] as? JsonArray)?.mapNotNull { (it as? JsonPrimitive)?.contentOrNull?.toLongOrNull() }?.toSet() ?: emptySet()
        fun obj(k: String) = data[k] as? JsonObject ?: JsonObject(emptyMap())
        val change = PostgresChange(
            type = (data["type"] as? JsonPrimitive)?.contentOrNull ?: "",
            schema = (data["schema"] as? JsonPrimitive)?.contentOrNull ?: "",
            table = (data["table"] as? JsonPrimitive)?.contentOrNull ?: "",
            commitTimestamp = (data["commit_timestamp"] as? JsonPrimitive)?.contentOrNull,
            record = obj("record"),
            oldRecord = obj("old_record"),
            columns = (data["columns"] as? JsonArray)?.mapNotNull { it as? JsonObject } ?: emptyList(),
            errors = data["errors"],
        )
        for (b in pgBindings) if (b.id in ids) b.flow.tryEmit(change)
    }

    // ------------------------------------------------------------------ presence (Phoenix.Presence merge)

    private fun metasOf(o: JsonObject): Map<String, List<JsonObject>> =
        o.mapValues { (_, v) -> ((v as? JsonObject)?.get("metas") as? JsonArray)?.mapNotNull { it as? JsonObject } ?: emptyList() }

    private fun ref(m: JsonObject) = (m["phx_ref"] as? JsonPrimitive)?.contentOrNull

    private fun syncState(state: JsonObject) {
        val next = metasOf(state).filterValues { it.isNotEmpty() }
        val joins = LinkedHashMap<String, List<JsonObject>>()
        val leaves = LinkedHashMap<String, List<JsonObject>>()
        synchronized(presenceLock) {
            val cur = presence
            for ((k, metas) in cur) if (k !in next) leaves[k] = metas
            for ((k, metas) in next) {
                val old = cur[k]
                if (old == null) {
                    joins[k] = metas
                } else {
                    val newRefs = metas.mapNotNull(::ref).toSet()
                    val oldRefs = old.mapNotNull(::ref).toSet()
                    val joined = metas.filter { ref(it) !in oldRefs }
                    val left = old.filter { ref(it) !in newRefs }
                    if (joined.isNotEmpty()) joins[k] = joined
                    if (left.isNotEmpty()) leaves[k] = left
                }
            }
            presence = next
        }
        presenceFlow.tryEmit(PresenceChange(joins.mapValues { (_, v) -> v.map(::stripPhx) }, leaves.mapValues { (_, v) -> v.map(::stripPhx) }))
    }

    private fun syncDiff(diff: JsonObject) {
        val joins = metasOf(diff["joins"] as? JsonObject ?: JsonObject(emptyMap()))
        val leaves = metasOf(diff["leaves"] as? JsonObject ?: JsonObject(emptyMap()))
        synchronized(presenceLock) {
            val s = presence.toMutableMap()
            for ((k, metas) in joins) {
                val joinedRefs = metas.mapNotNull(::ref).toSet()
                val keep = s[k].orEmpty().filter { ref(it) !in joinedRefs }
                s[k] = keep + metas
            }
            for ((k, metas) in leaves) {
                val cur = s[k] ?: continue
                val gone = metas.mapNotNull(::ref).toSet()
                val left = cur.filter { ref(it) !in gone }
                if (left.isEmpty()) s.remove(k) else s[k] = left
            }
            presence = s
        }
        presenceFlow.tryEmit(PresenceChange(joins.mapValues { (_, v) -> v.map(::stripPhx) }, leaves.mapValues { (_, v) -> v.map(::stripPhx) }))
    }

    private fun stripPhx(m: JsonObject): JsonObject = JsonObject(m.filterKeys { it != "phx_ref" && it != "phx_ref_prev" })
}

/** Decode the new row of a change as [T]. */
public inline fun <reified T> PostgresChange.decodeRecord(json: Json = Json { ignoreUnknownKeys = true }): T =
    json.decodeFromJsonElement(serializer<T>(), record)

/** Decode the old row of a change as [T]. */
public inline fun <reified T> PostgresChange.decodeOldRecord(json: Json = Json { ignoreUnknownKeys = true }): T =
    json.decodeFromJsonElement(serializer<T>(), oldRecord)

