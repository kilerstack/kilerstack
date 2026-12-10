package io.kilerstack.client

import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import java.util.concurrent.TimeUnit
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.atomic.AtomicInteger
import kotlin.time.Duration.Companion.seconds

const val ANON = "anon-key-123"

fun nowSec() = System.currentTimeMillis() / 1000

fun sessionJson(
    access: String = "AT1",
    refresh: String = "RT1",
    expiresIn: Long = 3600,
    expiresAt: Long = nowSec() + expiresIn,
    userId: String = "u1",
) = """{"access_token":"$access","token_type":"bearer","expires_in":$expiresIn,"expires_at":$expiresAt,"refresh_token":"$refresh","user":{"id":"$userId","email":"a@b.c","app_metadata":{},"user_metadata":{}}}"""

fun json(body: String, status: Int = 200) = MockResponse().setResponseCode(status).setHeader("Content-Type", "application/json").setBody(body)

class TestServer : AutoCloseable {
    val server = MockWebServer().also { it.start() }
    val url: String get() = server.url("/p/ref").toString().trimEnd('/')

    fun enqueue(vararg r: MockResponse) = r.forEach { server.enqueue(it) }

    fun take(): RecordedRequest = server.takeRequest(5, TimeUnit.SECONDS) ?: error("no request arrived")

    fun client(configure: KilerstackConfig.() -> Unit = {}): KilerstackClient =
        createKilerstackClient(url, ANON) {
            autoRefreshToken = false
            configure()
        }

    private val phoenixes = mutableListOf<FakePhoenix>()

    /** Queue [n] websocket upgrades answered by one [FakePhoenix]. */
    fun phoenix(n: Int = 1): FakePhoenix = FakePhoenix().also { p ->
        phoenixes += p
        repeat(n) { enqueue(MockResponse().ws(p)) }
    }

    override fun close() {
        phoenixes.forEach { it.closeAll() }
        try {
            server.shutdown()
        } catch (_: java.io.IOException) {
            // A socket that is still closing must not fail the test.
        }
    }
}

inline fun <T> TestServer.use2(block: (TestServer) -> T): T = use(block)

/** Runs [block] and fails the test when it takes more than 20 seconds. */
suspend fun <T> within(block: suspend () -> T): T = withTimeout(20.seconds) { block() }

fun RecordedRequest.bodyJson(): JsonObject = Json.parseToJsonElement(body.readUtf8()).jsonObject

fun JsonObject.str(k: String) = this[k]!!.jsonPrimitive.content

/**
 * A Phoenix server in a few lines. It answers joins, heartbeats and leaves, and lets a test push frames.
 */
class FakePhoenix {
    val frames = LinkedBlockingQueue<JsonObject>()
    val connections = AtomicInteger(0)

    @Volatile var socket: WebSocket? = null
    private val all = java.util.concurrent.CopyOnWriteArrayList<WebSocket>()

    fun closeAll() {
        all.forEach { runCatching { it.close(1000, "test over") } }
    }

    @Volatile var joinReply: (JsonObject) -> String = { """{"status":"ok","response":{"postgres_changes":[]}}""" }

    @Volatile var answerHeartbeat = true

    private fun reply(m: JsonObject, payload: String) =
        """{"topic":"${m.str("topic")}","event":"phx_reply","payload":$payload,"ref":"${m.str("ref")}","join_ref":null}"""

    fun listener(): WebSocketListener = object : WebSocketListener() {
        override fun onOpen(webSocket: WebSocket, response: Response) {
            socket = webSocket
            all += webSocket
            connections.incrementAndGet()
        }

        override fun onMessage(webSocket: WebSocket, text: String) {
            val m = Json.parseToJsonElement(text).jsonObject
            frames.add(m)
            when (m.str("event")) {
                "heartbeat" -> if (answerHeartbeat) webSocket.send(reply(m, """{"status":"ok","response":{}}"""))
                "phx_join" -> webSocket.send(reply(m, joinReply(m)))
                "phx_leave" -> webSocket.send(reply(m, """{"status":"ok","response":{}}"""))
                "presence" -> webSocket.send(reply(m, """{"status":"ok","response":{}}"""))
                "broadcast" -> if (m["payload"]!!.jsonObject.containsKey("type") && m["ref"].toString() != "null") {
                    webSocket.send(reply(m, """{"status":"ok","response":{}}"""))
                }
            }
        }
    }

    fun push(frame: String) {
        socket!!.send(frame)
    }

    fun next(event: String): JsonObject {
        val end = System.currentTimeMillis() + 10_000
        while (System.currentTimeMillis() < end) {
            val f = frames.poll(200, TimeUnit.MILLISECONDS) ?: continue
            if (f.str("event") == event) return f
        }
        error("no $event frame")
    }
}

fun MockResponse.ws(p: FakePhoenix): MockResponse = withWebSocketUpgrade(p.listener())

/** The request path with the query decoded, so tests read `a=b,c` and not `a=b%2Cc`. */
val RecordedRequest.dpath: String get() = java.net.URLDecoder.decode(path!!, "UTF-8")
