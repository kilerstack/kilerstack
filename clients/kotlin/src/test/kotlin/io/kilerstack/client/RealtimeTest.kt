package io.kilerstack.client

import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.async
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.take
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import okhttp3.mockwebserver.MockResponse
import org.junit.jupiter.api.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertTrue
import kotlin.time.Duration.Companion.milliseconds
import kotlin.time.Duration.Companion.seconds

class RealtimeTest {
    private fun frame(topic: String, event: String, payload: String) = """{"topic":"$topic","event":"$event","payload":$payload,"ref":null,"join_ref":null}"""

    @Test fun `join carries the config and the key as token`() = runBlocking<Unit> {
        TestServer().use { s ->
            val p = s.phoenix()
            val c = s.client { realtime { heartbeatInterval = 60.seconds } }
            val ch = c.realtime.channel("room") {
                receiveOwnBroadcasts = true
                acknowledgeBroadcasts = true
                presenceKey = "me"
                private = true
            }
            ch.postgresChanges(PostgresEvent.Insert, table = "notes", filter = "id=gt.5")
            ch.subscribe()
            assertEquals(ChannelStatus.Subscribed, ch.status.value)
            val up = s.take()
            val url = up.path!!
            assertTrue(url.startsWith("/p/ref/realtime/v1/websocket?") && "vsn=1.0.0" in url && "apikey=$ANON" in url, url)
            assertEquals("websocket", up.getHeader("Upgrade"))
            val join = p.next("phx_join")
            assertEquals("realtime:room", join.str("topic"))
            val payload = join["payload"]!!.jsonObject
            assertEquals(ANON, payload.str("access_token"))
            val cfg = payload["config"]!!.jsonObject
            assertEquals("true", cfg["broadcast"]!!.jsonObject["self"].toString())
            assertEquals("true", cfg["broadcast"]!!.jsonObject["ack"].toString())
            assertEquals("me", cfg["presence"]!!.jsonObject.str("key"))
            assertEquals("true", cfg["presence"]!!.jsonObject["enabled"].toString())
            assertEquals("true", cfg["private"].toString())
            val pg = cfg["postgres_changes"]!!.jsonArray.single().jsonObject
            assertEquals("INSERT", pg.str("event"))
            assertEquals("public", pg.str("schema"))
            assertEquals("notes", pg.str("table"))
            assertEquals("id=gt.5", pg.str("filter"))
            c.close()
        }
    }

    @Test fun `postgres changes reach the binding with the matching id`() = runBlocking<Unit> {
        TestServer().use { s ->
            val p = s.phoenix()
            p.joinReply = { """{"status":"ok","response":{"postgres_changes":[{"id":11,"event":"INSERT","schema":"public","table":"notes"},{"id":12,"event":"*","schema":"public","table":"other"}]}}""" }
            val c = s.client()
            val ch = c.realtime.channel("db")
            val inserts = ch.postgresChanges(PostgresEvent.Insert, table = "notes")
            val others = ch.postgresChanges(table = "other")
            val got = async(start = CoroutineStart.UNDISPATCHED) { inserts.first() }
            val got2 = async(start = CoroutineStart.UNDISPATCHED) { others.first() }
            ch.subscribe()
            p.push(
                frame(
                    "realtime:db", "postgres_changes",
                    """{"ids":[11],"data":{"schema":"public","table":"notes","commit_timestamp":"2026-01-01T00:00:00Z","type":"INSERT","columns":[{"name":"id","type":"int4"}],"record":{"id":7,"body":"hi"},"old_record":{},"errors":null}}""",
                ),
            )
            val ev = within { got.await() }
            assertEquals("INSERT", ev.type)
            assertEquals("notes", ev.table)
            assertEquals("hi", ev.record.str("body"))
            assertEquals("int4", ev.columns.single().str("type"))
            // The other binding saw nothing.
            delay(100)
            assertTrue(got2.isActive)
            p.push(frame("realtime:db", "postgres_changes", """{"ids":[12],"data":{"schema":"public","table":"other","type":"DELETE","record":{},"old_record":{"id":1}}}"""))
            assertEquals("DELETE", within { got2.await() }.type)
            c.close()
        }
    }

    @Test fun `broadcast receive, send and send with acknowledgement`() = runBlocking<Unit> {
        TestServer().use { s ->
            val p = s.phoenix()
            val c = s.client()
            val ch = c.realtime.channel("room") { acknowledgeBroadcasts = true }
            val pings = ch.broadcastFlow("ping")
            val all = ch.broadcastFlow()
            val first = async(start = CoroutineStart.UNDISPATCHED) { pings.first() }
            val two = async(start = CoroutineStart.UNDISPATCHED) { all.take(2).toList() }
            ch.subscribe()
            p.push(frame("realtime:room", "broadcast", """{"type":"broadcast","event":"ping","payload":{"n":1}}"""))
            p.push(frame("realtime:room", "broadcast", """{"type":"broadcast","event":"other","payload":"x"}"""))
            assertEquals("1", within { first.await() }.payload.jsonObject["n"].toString())
            assertEquals(listOf("ping", "other"), within { two.await() }.map { it.event })
            ch.broadcast("hello", buildJsonObject { put("a", 1) })
            val sent = p.next("broadcast")
            assertEquals("broadcast", sent["payload"]!!.jsonObject.str("type"))
            assertEquals("hello", sent["payload"]!!.jsonObject.str("event"))
            c.close()
        }
    }

    @Test fun `presence state and diff merge`() = runBlocking<Unit> {
        TestServer().use { s ->
            val p = s.phoenix()
            val c = s.client()
            val ch = c.realtime.channel("room") { presenceKey = "me" }
            val changes = ch.presenceChanges()
            val three = async(start = CoroutineStart.UNDISPATCHED) { changes.take(3).toList() }
            ch.subscribe()
            p.push(frame("realtime:room", "presence_state", """{"a":{"metas":[{"phx_ref":"r1","name":"Ada"}]}}"""))
            p.push(frame("realtime:room", "presence_diff", """{"joins":{"b":{"metas":[{"phx_ref":"r2","name":"Bob"}]}},"leaves":{}}"""))
            p.push(frame("realtime:room", "presence_diff", """{"joins":{},"leaves":{"a":{"metas":[{"phx_ref":"r1"}]}}}"""))
            val list = within { three.await() }
            assertEquals(setOf("a"), list[0].joins.keys)
            assertEquals("Ada", list[0].joins["a"]!!.single().str("name"))
            assertEquals("Bob", list[1].joins["b"]!!.single().str("name"))
            assertEquals(setOf("a"), list[2].leaves.keys)
            assertEquals(setOf("b"), ch.presenceState().keys)
            assertTrue("phx_ref" !in ch.presenceState()["b"]!!.single(), "phoenix bookkeeping is hidden")
            ch.track(buildJsonObject { put("name", "me") })
            val tr = p.next("presence")
            assertEquals("track", tr["payload"]!!.jsonObject.str("event"))
            ch.untrack()
            assertEquals("untrack", p.next("presence")["payload"]!!.jsonObject.str("event"))
            c.close()
        }
    }

    @Test fun `heartbeats are sent`() = runBlocking<Unit> {
        TestServer().use { s ->
            val p = s.phoenix()
            val c = s.client { realtime { heartbeatInterval = 150.milliseconds } }
            c.realtime.connect()
            val hb = p.next("heartbeat")
            assertEquals("phoenix", hb.str("topic"))
            p.next("heartbeat")
            c.close()
        }
    }

    @Test fun `a socket without heartbeat answers is dropped and opened again`() = runBlocking<Unit> {
        TestServer().use { s ->
            val p = s.phoenix(2)
            p.answerHeartbeat = false
            val c = s.client { realtime { heartbeatInterval = 150.milliseconds; reconnectBase = 50.milliseconds } }
            c.realtime.connect()
            val end = System.currentTimeMillis() + 10_000
            while (p.connections.get() < 2 && System.currentTimeMillis() < end) delay(50)
            assertEquals(2, p.connections.get())
            c.close()
        }
    }

    @Test fun `the channel joins again after the server closes the socket`() = runBlocking<Unit> {
        TestServer().use { s ->
            val p = s.phoenix(2)
            val c = s.client { realtime { reconnectBase = 50.milliseconds } }
            val ch = c.realtime.channel("room")
            ch.subscribe()
            p.next("phx_join")
            p.socket!!.close(1011, "restart")
            val end = System.currentTimeMillis() + 10_000
            while (p.connections.get() < 2 && System.currentTimeMillis() < end) delay(50)
            assertEquals(2, p.connections.get())
            p.next("phx_join")
            val e2 = System.currentTimeMillis() + 5_000
            while (ch.status.value != ChannelStatus.Subscribed && System.currentTimeMillis() < e2) delay(25)
            assertEquals(ChannelStatus.Subscribed, ch.status.value)
            c.close()
        }
    }

    @Test fun `a refused join is tried again`() = runBlocking<Unit> {
        TestServer().use { s ->
            val p = s.phoenix()
            var n = 0
            p.joinReply = { if (n++ == 0) """{"status":"error","response":{"reason":"cold tenant"}}""" else """{"status":"ok","response":{"postgres_changes":[]}}""" }
            val c = s.client()
            val ch = c.realtime.channel("room")
            ch.subscribe(timeout = 10.seconds)
            assertEquals(ChannelStatus.Subscribed, ch.status.value)
            assertTrue(n >= 2)
            c.close()
        }
    }

    @Test fun `subscribe fails after the timeout with the last reason`() = runBlocking<Unit> {
        TestServer().use { s ->
            val p = s.phoenix()
            p.joinReply = { """{"status":"error","response":{"reason":"InvalidJWTToken: Token has expired 5 seconds ago"}}""" }
            val c = s.client()
            val ch = c.realtime.channel("room")
            val e = assertFailsWith<RealtimeException> { ch.subscribe(timeout = 500.milliseconds) }
            assertTrue("InvalidJWTToken" in e.message!!, e.message)
            assertEquals(ChannelStatus.Unsubscribed, ch.status.value)
            c.close()
        }
    }

    @Test fun `setAuth pushes the token to joined channels`() = runBlocking<Unit> {
        TestServer().use { s ->
            val p = s.phoenix()
            val c = s.client()
            val ch = c.realtime.channel("room")
            ch.subscribe()
            c.realtime.setAuth("NEW-TOKEN")
            val f = p.next("access_token")
            assertEquals("NEW-TOKEN", f["payload"]!!.jsonObject.str("access_token"))
            c.close()
        }
    }

    @Test fun `signing in updates the socket token by itself`() = runBlocking<Unit> {
        TestServer().use { s ->
            val p = s.phoenix()
            s.enqueue(json(sessionJson(access = "SESSION-TOKEN")))
            val c = s.client()
            val ch = c.realtime.channel("room")
            ch.subscribe()
            c.auth.signInWithPassword(email = "a@b.c", password = "pw")
            assertEquals("SESSION-TOKEN", p.next("access_token")["payload"]!!.jsonObject.str("access_token"))
            c.close()
        }
    }

    @Test fun `a join after sign in uses the session token`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json(sessionJson(access = "SESSION-TOKEN")))
            val p = s.phoenix()
            val c = s.client()
            c.auth.signInWithPassword(email = "a@b.c", password = "pw")
            c.realtime.channel("room").subscribe()
            assertEquals("SESSION-TOKEN", p.next("phx_join")["payload"]!!.jsonObject.str("access_token"))
            c.close()
        }
    }

    @Test fun `the server closing a channel ends it and reports system errors`() = runBlocking<Unit> {
        TestServer().use { s ->
            val p = s.phoenix()
            val c = s.client()
            val ch = c.realtime.channel("room")
            val err = async(start = CoroutineStart.UNDISPATCHED) { ch.errors.first() }
            ch.subscribe()
            p.push(frame("realtime:room", "system", """{"message":"The token provided is not a valid JWT","status":"error","extension":"system","channel":"room"}"""))
            assertEquals("The token provided is not a valid JWT", within { err.await() }.message)
            p.push(frame("realtime:room", "phx_close", "{}"))
            val end = System.currentTimeMillis() + 5_000
            while (ch.status.value != ChannelStatus.Unsubscribed && System.currentTimeMillis() < end) delay(25)
            assertEquals(ChannelStatus.Unsubscribed, ch.status.value)
            assertFailsWith<RealtimeException> { ch.broadcast("x") }
            c.close()
        }
    }

    @Test fun `unsubscribe sends phx_leave and removeChannel frees the name`() = runBlocking<Unit> {
        TestServer().use { s ->
            val p = s.phoenix()
            val c = s.client()
            val ch = c.realtime.channel("room")
            ch.subscribe()
            c.realtime.removeChannel(ch)
            p.next("phx_leave")
            assertEquals(ChannelStatus.Unsubscribed, ch.status.value)
            c.realtime.channel("room") // the name is free again
            assertFailsWith<IllegalStateException> { c.realtime.channel("room") }
            c.close()
        }
    }

    @Test fun `bindings must come before subscribe`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.phoenix()
            val c = s.client()
            val ch = c.realtime.channel("room")
            ch.subscribe()
            assertFailsWith<IllegalStateException> { ch.broadcastFlow("late") }
            c.close()
        }
    }

    @Test fun `connect failure raises RealtimeException`() = runBlocking<Unit> {
        val s = TestServer()
        val c = s.client { realtime { joinTimeout = 2.seconds } }
        s.close()
        assertFailsWith<RealtimeException> { c.realtime.channel("room").subscribe(timeout = 3.seconds) }
        c.close()
    }
}
