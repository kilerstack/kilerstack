package io.kilerstack.client

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import okhttp3.mockwebserver.MockResponse
import org.junit.jupiter.api.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertNull
import kotlin.test.assertTrue

class PostgrestTest {
    @Serializable
    data class Todo(val id: Long, val title: String, val done: Boolean = false)

    @Serializable
    data class Draft(val id: Long? = null, val title: String, val done: Boolean = false, val note: String? = null)

    private fun TestServer.path() = take().dpath

    @Test fun `select with filters builds the query`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""[{"id":1,"title":"a","done":false}]"""))
            val rows = s.client().from("todos").select("id, title,done")
                .eq("done", false).gte("id", 3).ilike("title", "%a%").order("id", ascending = false, nullsFirst = false).order("title")
                .limit(5).decodeList<Todo>()
            assertEquals(listOf(Todo(1, "a")), rows)
            val r = s.take()
            assertEquals("GET", r.method)
            assertEquals(
                "/p/ref/rest/v1/todos?select=id,title,done&done=eq.false&id=gte.3&title=ilike.%a%&order=id.desc.nullslast,title.asc&limit=5",
                r.dpath,
            )
            assertEquals(ANON, r.getHeader("apikey"))
        }
    }

    @Test fun `in, contains, or, not, is, match, textSearch`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("[]"))
            s.client().from("t").select()
                .inList("id", listOf(1, 2, 3)).inList("name", listOf("a,b", "c d", "plain"))
                .contains("tags", listOf("x", "y")).containedBy("tags", listOf("x")).overlaps("tags", listOf("z"))
                .or("a.eq.1,b.eq.2").not("c", "eq", "x").isNull("d").isNotNull("e").isFilter("f", true)
                .match(mapOf("g" to 1, "h" to "i")).textSearch("body", "cat & dog", config = "english", type = TextSearchType.Websearch)
                .execute()
            val q = s.path()
            for (part in listOf(
                "id=in.(1,2,3)", "name=in.(\"a,b\",\"c d\",plain)", "tags=cs.{x,y}", "tags=cd.{x}", "tags=ov.{z}",
                "or=(a.eq.1,b.eq.2)", "c=not.eq.x", "d=is.null", "e=not.is.null", "f=is.true", "g=eq.1", "h=eq.i",
                "body=wfts(english).cat & dog",
            )) assertTrue(part in q, "missing $part in $q")
        }
    }

    @Test fun `embedded resources and referenced table modifiers`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("[]"))
            s.client().from("authors").select("name, books(title)").order("title", referencedTable = "books").limit(2, referencedTable = "books").execute()
            assertEquals("/p/ref/rest/v1/authors?select=name,books(title)&books.order=title.asc&books.limit=2", s.path())
        }
    }

    @Test fun `range sets offset and limit`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("[]"))
            s.client().from("t").select().range(10, 19).execute()
            assertEquals("/p/ref/rest/v1/t?select=*&offset=10&limit=10", s.path())
        }
    }

    @Test fun `insert returns nothing until select is called`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("", 201), json("""[{"id":2,"title":"b","done":false}]""", 201))
            val c = s.client()
            val a = c.from("todos").insert(Todo(1, "a")).execute()
            assertEquals("", a.body)
            val r1 = s.take()
            assertEquals("POST", r1.method)
            assertNull(r1.getHeader("Prefer"))
            assertEquals("a", r1.bodyJson().str("title"))
            val rows = c.from("todos").insert(buildJsonObject { put("title", "b") }).select().decodeList<Todo>()
            assertEquals("b", rows.single().title)
            val r2 = s.take()
            assertEquals("return=representation", r2.getHeader("Prefer"))
            assertTrue("select=*" in r2.path!!)
        }
    }

    @Test fun `bulk insert adds the columns parameter`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("", 201))
            val rows = buildJsonArray {
                add(buildJsonObject { put("a", 1) })
                add(buildJsonObject { put("b", 2) })
            }
            s.client().from("t").insert(rows, defaultToNull = false).execute()
            val r = s.take()
            assertTrue(r.dpath.contains("columns=\"a\",\"b\""), r.path)
            assertEquals("missing=default", r.getHeader("Prefer"))
        }
    }

    @Test fun `upsert sets resolution, on_conflict and count`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("", 201), json("", 201))
            val c = s.client()
            c.from("t").upsert(buildJsonObject { put("id", 1) }, onConflict = "id", count = Count.Exact).execute()
            val a = s.take()
            assertTrue("on_conflict=id" in a.path!!)
            assertEquals("resolution=merge-duplicates,count=exact", a.getHeader("Prefer"))
            c.from("t").upsert(buildJsonObject { put("id", 1) }, ignoreDuplicates = true).execute()
            assertEquals("resolution=ignore-duplicates", s.take().getHeader("Prefer"))
        }
    }

    @Test fun `update and delete`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""[{"id":1,"title":"z","done":true}]"""), json("", 204))
            val c = s.client()
            val u = c.from("todos").update(buildJsonObject { put("done", true) }).eq("id", 1).select().decodeList<Todo>()
            assertTrue(u.single().done)
            val r1 = s.take()
            assertEquals("PATCH", r1.method)
            assertEquals("/p/ref/rest/v1/todos?id=eq.1&select=*", r1.dpath)
            c.from("todos").delete().eq("id", 1).execute()
            assertEquals("DELETE", s.take().method)
        }
    }

    @Test fun `single asks for an object and surfaces PGRST116`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""{"id":1,"title":"a","done":false}"""), json("""{"code":"PGRST116","details":"The result contains 0 rows","hint":null,"message":"JSON object requested, multiple (or no) rows returned"}""", 406))
            val c = s.client()
            assertEquals(1, c.from("t").select().eq("id", 1).decodeSingle<Todo>().id)
            assertEquals("application/vnd.pgrst.object+json", s.take().getHeader("Accept"))
            val e = assertFailsWith<PostgrestException> { c.from("t").select().eq("id", 2).decodeSingle<Todo>() }
            assertEquals("PGRST116", e.code)
            assertEquals(406, e.status)
            assertEquals("The result contains 0 rows", e.details)
        }
    }

    @Test fun `maybeSingle gives null for no rows and fails for many`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("[]"), json("""[{"id":1,"title":"a"}]"""), json("""[{"id":1,"title":"a"},{"id":2,"title":"b"}]"""))
            val c = s.client()
            assertNull(c.from("t").select().decodeSingleOrNull<Todo>())
            assertEquals(1, c.from("t").select().decodeSingleOrNull<Todo>()?.id)
            val e = assertFailsWith<PostgrestException> { c.from("t").select().decodeSingleOrNull<Todo>() }
            assertEquals("PGRST116", e.code)
        }
    }

    @Test fun `count is read from Content-Range, head sends HEAD`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("[]").setHeader("Content-Range", "0-9/42"), MockResponse().setResponseCode(200).setHeader("Content-Range", "*/7"))
            val c = s.client()
            val a = c.from("t").select(count = Count.Exact).limit(10).execute()
            assertEquals(42, a.count)
            assertEquals("count=exact", s.take().getHeader("Prefer"))
            val b = c.from("t").select(head = true, count = Count.Planned).execute()
            assertEquals(7, b.count)
            assertEquals("HEAD", s.take().method)
        }
    }

    @Test fun `csv asks for text csv`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(MockResponse().setBody("id,title\n1,a\n").setHeader("Content-Type", "text/csv"))
            val r = s.client().from("t").select().csv().execute()
            assertEquals("id,title\n1,a\n", r.body)
            assertEquals("text/csv", s.take().getHeader("Accept"))
        }
    }

    @Test fun `schema picks the profile headers`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("[]"), json("", 201))
            val c = s.client()
            c.schema("app").from("t").select().execute()
            assertEquals("app", s.take().getHeader("Accept-Profile"))
            c.schema("app").from("t").insert(buildJsonObject { put("a", 1) }).execute()
            val w = s.take()
            assertEquals("app", w.getHeader("Content-Profile"))
            assertNull(w.getHeader("Accept-Profile"))
        }
    }

    @Test fun `rpc post, get and head`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("3"), json("""[1,2]"""), MockResponse().setHeader("Content-Range", "*/2"))
            val c = s.client()
            val sum = c.rpc("add", buildJsonObject { put("a", 1); put("b", 2) }).decodeAs<Int>()
            assertEquals(3, sum)
            val post = s.take()
            assertEquals("POST", post.method)
            assertEquals("/p/ref/rest/v1/rpc/add", post.path)
            assertEquals(2, post.bodyJson()["b"].toString().toInt())
            c.rpc("ids", buildJsonObject { put("tags", JsonArray(listOf(JsonPrimitive("x"), JsonPrimitive("y")))) }, get = true).execute()
            assertEquals("/p/ref/rest/v1/rpc/ids?tags={x,y}", s.take().dpath)
            assertEquals(2, c.rpc("ids", head = true, count = Count.Exact).execute().count)
        }
    }

    @Test fun `errors carry message, details, hint and code`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""{"code":"23505","details":"Key (id)=(1) already exists.","hint":null,"message":"duplicate key value violates unique constraint"}""", 409))
            val e = assertFailsWith<PostgrestException> { s.client().from("t").insert(buildJsonObject { put("id", 1) }).execute() }
            assertEquals(409, e.status)
            assertEquals("23505", e.code)
            assertEquals("Key (id)=(1) already exists.", e.details)
            assertNull(e.hint)
        }
    }

    @Test fun `a non JSON error still gives a message`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(MockResponse().setResponseCode(502).setBody("Bad Gateway"))
            val e = assertFailsWith<PostgrestException> { s.client().from("t").select().execute() }
            assertEquals("Bad Gateway", e.message)
            assertEquals(502, e.status)
        }
    }

    @Test fun `default schema other than public sends the profile header`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("[]"))
            s.client { defaultSchema = "app" }.from("t").select().execute()
            assertEquals("app", s.take().getHeader("Accept-Profile"))
        }
    }

    @Test fun `a typed insert sends default values but leaves null out`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("", 201))
            s.client().from("todos").insert(Draft(title = "x")).execute()
            val body = s.take().bodyJson()
            assertEquals("x", body.str("title"))
            assertEquals("false", body["done"].toString(), "a default of false must reach the server")
            assertTrue("id" !in body && "note" !in body, body.toString())
        }
    }
}
