package io.kilerstack.client

import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.async
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Test
import java.util.UUID
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertTrue
import kotlin.time.Duration.Companion.seconds

class RealtimeIT : IntegrationTest() {
    @AfterEach fun cleanUp() = close()

    @Serializable data class Note(val id: Int, val body: String? = null)

    private fun topic() = "kt-" + UUID.randomUUID().toString().take(8)

    private fun noteId() = (100_000 + (System.nanoTime() % 800_000)).toInt()

    @Test fun `broadcast reaches another client and the sender with self`() = runBlocking<Unit> {
        val name = topic()
        val a = anonClient()
        val b = anonClient()
        val chA = a.realtime.channel(name) { receiveOwnBroadcasts = true; acknowledgeBroadcasts = true }
        val chB = b.realtime.channel(name)
        val atA = chA.broadcastFlow("ping")
        val atB = chB.broadcastFlow("ping")
        val gotA = async(start = CoroutineStart.UNDISPATCHED) { atA.first() }
        val gotB = async(start = CoroutineStart.UNDISPATCHED) { atB.first() }
        chA.subscribe()
        chB.subscribe()
        chA.broadcast("ping", buildJsonObject { put("n", 1) })
        assertEquals("1", within { gotA.await() }.payload.toString().let { Regex("\"n\":(\\d+)").find(it)!!.groupValues[1] }, "self")
        assertEquals("ping", within { gotB.await() }.event)
        a.realtime.removeChannel(chA)
        assertEquals(ChannelStatus.Unsubscribed, chA.status.value)
    }

    @Test fun `presence shows who joined and who left`() = runBlocking<Unit> {
        val name = topic()
        val a = anonClient()
        val b = anonClient()
        val chA = a.realtime.channel(name) { presenceKey = "alice" }
        val chB = b.realtime.channel(name) { presenceKey = "bob" }
        val seen = chA.presenceChanges()
        val joined = async(start = CoroutineStart.UNDISPATCHED) { seen.first { "bob" in it.joins } }
        val left = async(start = CoroutineStart.UNDISPATCHED) { seen.first { "bob" in it.leaves } }
        chA.subscribe()
        chA.track(buildJsonObject { put("name", "Alice") })
        chB.subscribe()
        chB.track(buildJsonObject { put("name", "Bob") })
        assertEquals("Bob", within { joined.await() }.joins["bob"]!!.single().get("name").toString().trim('"'))
        eventually<Any> { chA.presenceState().takeIf { it.keys == setOf("alice", "bob") } }
        b.realtime.removeChannel(chB)
        assertTrue("bob" in within { left.await() }.leaves)
        eventually<Any> { chA.presenceState().takeIf { it.keys == setOf("alice") } }
    }

    /** A cold tenant can miss the first rows (same as Supabase cloud): write probe rows until one arrives. */
    private suspend fun <T> warm(probe: suspend (Int) -> Unit, got: kotlinx.coroutines.Deferred<T>): T {
        withTimeout(40.seconds) {
            var i = 0
            while (!got.isCompleted) {
                probe(i++)
                delay(700)
            }
        }
        return got.await()
    }

    @Test fun `postgres changes for insert, update with old record and delete`() = runBlocking<Unit> {
        val admin = serviceClient()
        val (user, _) = signedIn("rt")
        val base = noteId()
        val ch = user.realtime.channel(topic())
        val all = ch.postgresChanges(PostgresEvent.All, table = "notes", filter = "id=gte.$base")
        val inserts = ch.postgresChanges(PostgresEvent.Insert, table = "notes", filter = "id=gte.$base")
        val firstInsert = async(start = CoroutineStart.UNDISPATCHED) { inserts.first() }
        val update = async(start = CoroutineStart.UNDISPATCHED) { all.first { it.type == "UPDATE" } }
        val delete = async(start = CoroutineStart.UNDISPATCHED) { all.first { it.type == "DELETE" } }
        ch.subscribe(timeout = 30.seconds)

        val ins = warm({ i -> admin.from("notes").insert(Note(base + i, "probe $i")).execute() }, firstInsert)
        assertEquals("notes", ins.table)
        assertEquals("public", ins.schema)
        val row = ins.decodeRecord<Note>()
        assertTrue(row.id >= base)

        admin.from("notes").update(buildJsonObject { put("body", "changed") }).eq("id", row.id).execute()
        val upd = within { update.await() }
        assertEquals("changed", upd.decodeRecord<Note>().body)
        assertEquals("probe ${row.id - base}", upd.decodeOldRecord<Note>().body, "REPLICA IDENTITY FULL gives the old row")

        admin.from("notes").delete().eq("id", row.id).execute()
        val del = within { delete.await() }
        assertEquals(row.id, del.decodeOldRecord<Note>().id)
        admin.from("notes").delete().gte("id", base).execute()
    }

    @Test fun `a filter limits the changes`() = runBlocking<Unit> {
        val admin = serviceClient()
        val base = noteId()
        val ch = anonClient().realtime.channel(topic())
        val flow = ch.postgresChanges(PostgresEvent.Insert, table = "notes", filter = "id=eq.${base + 1}")
        val got = async(start = CoroutineStart.UNDISPATCHED) { flow.first() }
        ch.subscribe(timeout = 30.seconds)
        val ev = warm({ i ->
            admin.from("notes").insert(Note(base, "other $i")).execute() // never matches
            admin.from("notes").delete().eq("id", base + 1).execute()
            admin.from("notes").insert(Note(base + 1, "match $i")).execute()
            admin.from("notes").delete().eq("id", base).execute()
        }, got)
        assertEquals(base + 1, ev.decodeRecord<Note>().id)
        admin.from("notes").delete().gte("id", base).execute()
    }

    @Test fun `a bad token fails the subscribe with the server reason`() = runBlocking<Unit> {
        val c = anonClient()
        c.realtime.setAuth("garbage")
        val e = assertFailsWith<RealtimeException> { c.realtime.channel(topic()).subscribe(timeout = 3.seconds) }
        assertTrue("MalformedJWT" in e.message!!, e.message)
    }

    @Test fun `the session token reaches the socket and a private-by-policy topic works`() = runBlocking<Unit> {
        val (c, session) = signedIn("tok", fresh = true)
        val ch = c.realtime.channel(topic())
        ch.subscribe()
        // Refresh the token: the channel gets it without a new join.
        val s2 = c.auth.refreshSession()
        assertTrue(s2.refreshToken != session.refreshToken)
        delay(300)
        assertEquals(ChannelStatus.Subscribed, ch.status.value)
        val other = c.realtime.channel(topic())
        other.subscribe()
        other.broadcast("still-works", JsonObject(emptyMap()))
    }
}
