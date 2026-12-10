package io.kilerstack.client

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Test
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertTrue

class FunctionsIT : IntegrationTest() {
    @AfterEach fun cleanUp() = close()

    @Serializable data class Echo(val method: String, val body: String, val contentType: String? = null, val hasAuth: Boolean = false)

    @Test fun `invoke with json, text and a signed-in user`() = runBlocking<Unit> {
        val (c, _) = signedIn("fn")
        val j = c.functions.invoke("echo", buildJsonObject { put("hello", "world") }).decode<Echo>()
        assertEquals("POST", j.method)
        assertEquals("""{"hello":"world"}""", j.body)
        assertEquals("application/json", j.contentType)
        assertTrue(j.hasAuth)
        val t = c.functions.invoke("echo", "plain text").decode<Echo>()
        assertEquals("plain text", t.body)
        assertTrue(t.contentType!!.startsWith("text/plain"))
        val g = anonClient().functions.invoke("echo", method = "GET").decode<Echo>()
        assertEquals("GET", g.method)
    }

    @Test fun `a function that fails raises FunctionsHttpException with its body`() = runBlocking<Unit> {
        val e = assertFailsWith<FunctionsHttpException> { anonClient().functions.invoke("boom") }
        assertEquals(500, e.status)
        assertTrue("boom" in e.body)
    }

    @Test fun `a missing function is a 404 error`() = runBlocking<Unit> {
        val e = assertFailsWith<FunctionsHttpException> { anonClient().functions.invoke("does-not-exist") }
        assertEquals(404, e.status)
    }
}
