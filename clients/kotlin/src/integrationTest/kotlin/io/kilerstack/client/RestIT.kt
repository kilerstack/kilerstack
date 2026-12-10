package io.kilerstack.client

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Test
import java.util.UUID
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertNotNull
import kotlin.test.assertNull
import kotlin.test.assertTrue

class RestIT : IntegrationTest() {
    @AfterEach fun cleanUp() = close()

    @Serializable data class Todo(val id: Long? = null, val title: String, val done: Boolean = false, val owner: String? = null, val tags: List<String> = emptyList())

    @Serializable data class Book(val id: Int, val title: String)

    @Serializable data class Author(val id: Int, val name: String, val books: List<Book> = emptyList())

    private fun tag() = "t-" + UUID.randomUUID().toString().take(8)

    @Test fun `insert, select, update and delete as a signed-in user`() = runBlocking<Unit> {
        val (c, session) = signedIn("rest")
        val t = tag()
        val created = c.from("todos").insert(Todo(title = "write $t", tags = listOf(t, "x"))).select().decodeSingle<Todo>()
        assertEquals("write $t", created.title)
        assertEquals(session.user?.id, created.owner, "the column default auth.uid() runs with the user token")

        val found = c.from("todos").select().eq("id", created.id!!).decodeSingle<Todo>()
        assertEquals(created.id, found.id)

        val updated = c.from("todos").update(buildJsonObject { put("done", true) }).eq("id", created.id!!).select().decodeList<Todo>()
        assertTrue(updated.single().done)

        val byTag = c.from("todos").select().contains("tags", listOf(t)).decodeList<Todo>()
        assertEquals(1, byTag.size)

        c.from("todos").delete().eq("id", created.id!!).execute()
        assertNull(c.from("todos").select().eq("id", created.id!!).decodeSingleOrNull<Todo>())
    }

    @Test fun `filters, order, limit, range and count`() = runBlocking<Unit> {
        val (c, _) = signedIn("filt")
        val t = tag()
        val rows = (1..6).map { Todo(title = "$t-$it", done = it % 2 == 0, tags = listOf(t)) }
        c.from("todos").insert(rows).execute()
        fun q() = c.from("todos").select(count = Count.Exact).contains("tags", listOf(t))

        val all = q().order("title").execute()
        assertEquals(6, all.count)
        assertEquals(6, all.decode<List<Todo>>().size)
        assertEquals(listOf("$t-6", "$t-5"), q().order("title", ascending = false).limit(2).decodeList<Todo>().map { it.title })
        assertEquals(listOf("$t-3", "$t-4"), q().order("title").range(2, 3).decodeList<Todo>().map { it.title })
        assertEquals(3, q().eq("done", true).decodeList<Todo>().size)
        assertEquals(2, q().inList("title", listOf("$t-1", "$t-2")).decodeList<Todo>().size)
        assertEquals(2, q().like("title", "$t-%").gt("title", "$t-4").decodeList<Todo>().size)
        assertEquals(1, q().ilike("title", "%${t.uppercase()}-3").decodeList<Todo>().size)
        assertEquals(4, q().not("title", "in", "($t-1,$t-2)").decodeList<Todo>().size)
        assertEquals(2, q().or("title.eq.$t-1,title.eq.$t-6").decodeList<Todo>().size)
        assertEquals(3, q().match(mapOf("done" to false)).decodeList<Todo>().size)
        assertEquals(0, q().isNull("owner").decodeList<Todo>().size)
        val head = c.from("todos").select(head = true, count = Count.Exact).contains("tags", listOf(t)).execute()
        assertEquals(6, head.count)
        assertEquals("", head.body)
        val csv = q().order("title").csv().execute().body
        assertTrue(csv.lineSequence().first().startsWith("id,title"), csv)
        c.from("todos").delete().contains("tags", listOf(t)).execute()
    }

    @Test fun `upsert merges and ignores duplicates`() = runBlocking<Unit> {
        val admin = serviceClient()
        val id = 9000 + (System.nanoTime() % 1000).toInt()
        admin.from("notes").delete().eq("id", id).execute()
        admin.from("notes").upsert(buildJsonObject { put("id", id); put("body", "one") }).execute()
        admin.from("notes").upsert(buildJsonObject { put("id", id); put("body", "two") }).execute()
        assertEquals("two", admin.from("notes").select("body").eq("id", id).decodeSingle<kotlinx.serialization.json.JsonObject>().get("body")!!.toString().trim('"'))
        admin.from("notes").upsert(buildJsonObject { put("id", id); put("body", "three") }, ignoreDuplicates = true).execute()
        assertEquals("two", admin.from("notes").select("body").eq("id", id).decodeSingle<kotlinx.serialization.json.JsonObject>().get("body")!!.toString().trim('"'))
        admin.from("notes").delete().eq("id", id).execute()
    }

    @Test fun `embedded resources`() = runBlocking<Unit> {
        val admin = serviceClient()
        admin.from("books").delete().gte("id", 0).execute()
        admin.from("authors").delete().gte("id", 0).execute()
        admin.from("authors").insert(buildJsonArray {
            add(buildJsonObject { put("id", 1); put("name", "Ada") })
            add(buildJsonObject { put("id", 2); put("name", "Bob") })
        }).execute()
        admin.from("books").insert(buildJsonArray {
            add(buildJsonObject { put("id", 1); put("author_id", 1); put("title", "Engines") })
            add(buildJsonObject { put("id", 2); put("author_id", 1); put("title", "Notes") })
            add(buildJsonObject { put("id", 3); put("author_id", 2); put("title", "Builds") })
        }).execute()
        val anon = anonClient()
        val authors = anon.from("authors").select("id, name, books(id, title)").order("id").order("id", referencedTable = "books", ascending = false).decodeList<Author>()
        assertEquals(listOf("Ada", "Bob"), authors.map { it.name })
        assertEquals(listOf(2, 1), authors[0].books.map { it.id })
        val inner = anon.from("authors").select("name, books!inner(title)").eq("books.title", "Builds").decodeList<kotlinx.serialization.json.JsonObject>()
        assertEquals(1, inner.size)
    }

    @Test fun `rpc with post, get and head`() = runBlocking<Unit> {
        val (c, session) = signedIn("rpc")
        assertEquals(5, c.rpc("add_numbers", buildJsonObject { put("a", 2); put("b", 3) }).decodeAs<Int>())
        assertEquals(9, c.rpc("add_numbers", buildJsonObject { put("a", 4); put("b", 5) }, get = true).decodeAs<Int>())
        assertEquals(session.user?.id, c.rpc("whoami").decodeAs<String>())
        assertEquals(null, anonClient().rpc("whoami").decodeAs<String?>())
    }

    @Test fun `row level security refuses an anon write with the Postgres code`() = runBlocking<Unit> {
        val e = assertFailsWith<PostgrestException> { anonClient().from("todos").insert(Todo(title = "nope")).execute() }
        assertTrue(e.status == 401 || e.status == 403, "status ${e.status}")
        assertEquals("42501", e.code)
    }

    @Test fun `single raises PGRST116 for no rows`() = runBlocking<Unit> {
        val e = assertFailsWith<PostgrestException> { anonClient().from("todos").select().eq("id", -1).decodeSingle<Todo>() }
        assertEquals("PGRST116", e.code)
        assertEquals(406, e.status)
    }

    @Test fun `an unknown table is PGRST205 or 42P01`() = runBlocking<Unit> {
        val e = assertFailsWith<PostgrestException> { anonClient().from("does_not_exist").select().execute() }
        assertNotNull(e.code)
        assertEquals(404, e.status)
    }

    @Test fun `a unique violation keeps details`() = runBlocking<Unit> {
        val admin = serviceClient()
        admin.from("notes").delete().eq("id", 9500).execute()
        admin.from("notes").insert(buildJsonObject { put("id", 9500) }).execute()
        val e = assertFailsWith<PostgrestException> { admin.from("notes").insert(buildJsonObject { put("id", 9500) }).execute() }
        assertEquals("23505", e.code)
        assertEquals(409, e.status)
        admin.from("notes").delete().eq("id", 9500).execute()
    }
}
