package io.kilerstack.client

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import okhttp3.mockwebserver.MockResponse
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.io.File
import kotlin.test.assertContentEquals
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertNotNull
import kotlin.test.assertTrue

class StorageTest {
    @Test fun `bucket calls`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(
                json("""{"name":"pics"}"""), json("""[{"id":"pics","name":"pics","public":true,"file_size_limit":1000,"allowed_mime_types":["image/png"]}]"""),
                json("""{"id":"pics","name":"pics","public":true}"""), json("""{"message":"Successfully updated"}"""),
                json("""{"message":"Successfully emptied"}"""), json("""{"message":"Successfully deleted"}"""),
            )
            val st = s.client().storage
            assertEquals("pics", st.createBucket("pics", public = true, fileSizeLimit = 1000, allowedMimeTypes = listOf("image/png")))
            val create = s.take()
            assertEquals("/p/ref/storage/v1/bucket", create.path)
            val body = create.bodyJson()
            assertEquals("pics", body.str("id"))
            assertEquals("1000", body["file_size_limit"].toString())
            val list = st.listBuckets()
            assertTrue(list.single().isPublic)
            assertEquals(listOf("image/png"), list.single().allowedMimeTypes)
            s.take()
            assertTrue(st.getBucket("pics").isPublic)
            st.updateBucket("pics", public = false)
            s.take(); assertEquals("PUT", s.take().method)
            st.emptyBucket("pics")
            assertEquals("/p/ref/storage/v1/bucket/pics/empty", s.take().path)
            st.deleteBucket("pics")
            assertEquals("DELETE", s.take().method)
        }
    }

    @Test fun `upload sends the body, type, cache control and upsert`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""{"Key":"pics/a/b c.png","Id":"id-1"}"""))
            val r = s.client().storage.from("pics").upload("a/b c.png", byteArrayOf(1, 2, 3), UploadOptions(contentType = "image/png", cacheControl = "60", upsert = true))
            assertEquals(UploadResult("a/b c.png", "id-1", "pics/a/b c.png"), r)
            val req = s.take()
            assertEquals("POST", req.method)
            assertEquals("/p/ref/storage/v1/object/pics/a/b c.png", req.dpath)
            assertEquals("image/png", req.getHeader("Content-Type"))
            assertEquals("max-age=60", req.getHeader("cache-control"))
            assertEquals("true", req.getHeader("x-upsert"))
            assertContentEquals(byteArrayOf(1, 2, 3), req.body.readByteArray())
        }
    }

    @Test fun `upload a file and download to a file`(@TempDir dir: File) = runBlocking<Unit> {
        TestServer().use { s ->
            val src = File(dir, "src.txt").apply { writeText("hello file") }
            s.enqueue(json("""{"Key":"b/src.txt","Id":"i"}"""), MockResponse().setBody("downloaded").setHeader("Content-Type", "text/plain"), json("""{"message":"x"}""", 404))
            val bucket = s.client().storage.from("b")
            bucket.upload("src.txt", src)
            val up = s.take()
            assertEquals("hello file", up.body.readUtf8())
            assertTrue(up.getHeader("Content-Type")!!.startsWith("text/plain"))
            val target = File(dir, "out.txt")
            bucket.downloadTo("src.txt", target)
            assertEquals("downloaded", target.readText())
            assertEquals("/p/ref/storage/v1/object/authenticated/b/src.txt", s.take().path)
            val bad = File(dir, "bad.txt")
            assertFailsWith<StorageException> { bucket.downloadTo("nope.txt", bad) }
            assertFalse(bad.exists())
            assertFalse(File(dir, "bad.txt.part").exists())
        }
    }

    @Test fun `upload from a stream`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""{"Key":"b/s.bin","Id":"i"}"""))
            s.client().storage.from("b").upload("s.bin", 4L) { java.io.ByteArrayInputStream(byteArrayOf(9, 8, 7, 6)) }
            assertContentEquals(byteArrayOf(9, 8, 7, 6), s.take().body.readByteArray())
        }
    }

    @Test fun `a storage error keeps status, name and message`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""{"statusCode":"409","error":"Duplicate","message":"The resource already exists"}""", 409))
            val e = assertFailsWith<StorageException> { s.client().storage.from("b").upload("a.txt", byteArrayOf(1)) }
            assertEquals(409, e.status)
            assertEquals("Duplicate", e.error)
            assertEquals("The resource already exists", e.message)
        }
    }

    @Test fun `download with a transform uses the render route`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(MockResponse().setBody("img"))
            val bytes = s.client().storage.from("b").download("p.jpg", ImageTransform(width = 100, height = 50, resize = ResizeMode.Cover, quality = 70, format = "webp"))
            assertEquals("img", bytes.toString(Charsets.UTF_8))
            assertEquals("/p/ref/storage/v1/render/image/authenticated/b/p.jpg?width=100&height=50&resize=cover&quality=70&format=webp", s.take().dpath)
        }
    }

    @Test fun `list sends prefix, paging, sort and search`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""[{"name":"a.png","id":"1","metadata":{"size":3}},{"name":"folder","id":null}]"""))
            val files = s.client().storage.from("b").list("dir", ListOptions(limit = 10, offset = 5, sortBy = "created_at", order = SortOrder.Desc, search = "a"))
            assertEquals(listOf("a.png", "folder"), files.map { it.name })
            assertEquals(null, files[1].id)
            val body = s.take().bodyJson()
            assertEquals("dir", body.str("prefix"))
            assertEquals("10", body["limit"].toString())
            assertEquals("5", body["offset"].toString())
            assertEquals("a", body.str("search"))
            assertTrue("created_at" in body["sortBy"].toString() && "desc" in body["sortBy"].toString())
        }
    }

    @Test fun `remove, move and copy`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""[{"name":"a.txt"}]"""), json("""{"message":"Successfully moved"}"""), json("""{"Key":"b/c.txt"}"""))
            val b = s.client().storage.from("b")
            assertEquals("a.txt", b.remove(listOf("a.txt")).single().name)
            val rm = s.take()
            assertEquals("DELETE", rm.method)
            assertEquals("/p/ref/storage/v1/object/b", rm.path)
            assertEquals("""["a.txt"]""", rm.bodyJson()["prefixes"].toString())
            b.move("a.txt", "x/a.txt")
            val mv = s.take().bodyJson()
            assertEquals("b", mv.str("bucketId"))
            assertEquals("x/a.txt", mv.str("destinationKey"))
            b.copy("a.txt", "c.txt", destinationBucket = "other")
            val cp = s.take()
            assertEquals("/p/ref/storage/v1/object/copy", cp.path)
            assertEquals("other", cp.bodyJson().str("destinationBucket"))
        }
    }

    @Test fun `public url, with a transform and a download name`() {
        TestServer().use { s ->
            val b = s.client().storage.from("pics")
            assertEquals("${s.url}/storage/v1/object/public/pics/a/b.png", b.publicUrl("a/b.png"))
            assertEquals("${s.url}/storage/v1/object/public/pics/a.png?download=me.png", b.publicUrl("a.png", download = "me.png"))
            assertEquals(
                "${s.url}/storage/v1/render/image/public/pics/a.png?width=200&resize=contain",
                b.publicUrl("a.png", transform = ImageTransform(width = 200, resize = ResizeMode.Contain)),
            )
        }
    }

    @Test fun `signed urls are made absolute`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(
                json("""{"signedURL":"/object/sign/pics/a.png?token=T1"}"""),
                json("""[{"path":"a.png","signedURL":"/object/sign/pics/a.png?token=T2","error":null},{"path":"x.png","signedURL":null,"error":"Either the object does not exist or you do not have access to it"}]"""),
                json("""{"signedURL":"/render/image/sign/pics/a.png?token=T3"}"""),
            )
            val b = s.client().storage.from("pics")
            assertEquals("${s.url}/storage/v1/object/sign/pics/a.png?token=T1&download=a%20b.png", b.createSignedUrl("a.png", 60, download = "a b.png"))
            assertEquals("60", s.take().bodyJson()["expiresIn"].toString())
            val many = b.createSignedUrls(listOf("a.png", "x.png"), 60)
            assertEquals("${s.url}/storage/v1/object/sign/pics/a.png?token=T2", many[0].signedUrl)
            assertNotNull(many[1].error)
            assertEquals(null, many[1].signedUrl)
            s.take()
            val t = b.createSignedUrl("a.png", 60, transform = ImageTransform(width = 80))
            assertTrue("render/image/sign" in t)
            assertEquals("80", s.take().bodyJson()["transform"]!!.toString().let { Regex("""\"width\":(\d+)""").find(it)!!.groupValues[1] })
        }
    }

    @Test fun `signed upload url and upload to it`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""{"url":"/object/upload/sign/pics/n.png?token=UT"}"""), json("""{"Key":"pics/n.png","Id":"i"}"""))
            val b = s.client().storage.from("pics")
            val u = b.createSignedUploadUrl("n.png", upsert = true)
            assertEquals("UT", u.token)
            assertEquals("true", s.take().getHeader("x-upsert"))
            b.uploadToSignedUrl("n.png", u.token, byteArrayOf(5), UploadOptions(contentType = "image/png"))
            val put = s.take()
            assertEquals("PUT", put.method)
            assertEquals("/p/ref/storage/v1/object/upload/sign/pics/n.png?token=UT", put.path)
        }
    }

    @Test fun `exists uses HEAD and maps 400 and 404 to false`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(MockResponse().setResponseCode(200), MockResponse().setResponseCode(404), MockResponse().setResponseCode(400), MockResponse().setResponseCode(500))
            val b = s.client().storage.from("b")
            assertTrue(b.exists("a"))
            assertFalse(b.exists("b"))
            assertFalse(b.exists("c"))
            assertFailsWith<StorageException> { b.exists("d") }
            assertEquals("HEAD", s.take().method)
        }
    }

    @Test fun `resumable upload creates, patches in chunks and resumes after a failure`() = runBlocking<Unit> {
        TestServer().use { s ->
            val data = ByteArray(10) { it.toByte() }
            val d = object : okhttp3.mockwebserver.Dispatcher() {
                var patches = 0
                override fun dispatch(request: okhttp3.mockwebserver.RecordedRequest): MockResponse = when (request.method) {
                    "POST" -> MockResponse().setResponseCode(201).setHeader("Location", "resumable/abc").setHeader("Tus-Resumable", "1.0.0")
                    "HEAD" -> MockResponse().setResponseCode(200).setHeader("Upload-Offset", "4")
                    "PATCH" -> {
                        patches++
                        when (patches) {
                            1 -> MockResponse().setResponseCode(204).setHeader("Upload-Offset", "4")
                            2 -> MockResponse().setResponseCode(503) // the chunk fails: the client asks HEAD and goes on from 4
                            3 -> MockResponse().setResponseCode(204).setHeader("Upload-Offset", "8")
                            else -> MockResponse().setResponseCode(204).setHeader("Upload-Offset", "10")
                        }
                    }
                    else -> MockResponse().setResponseCode(500)
                }
            }
            s.server.dispatcher = d
            val progress = mutableListOf<Long>()
            val r = s.client().storage.from("b").uploadResumable("big.bin", data, UploadOptions(contentType = "application/octet-stream"), chunkSize = 4) { sent, _ -> progress += sent }
            assertTrue(r.uploadUrl.endsWith("/p/ref/storage/v1/upload/resumable/abc"), r.uploadUrl)
            val create = s.take()
            assertEquals("10", create.getHeader("Upload-Length"))
            assertEquals("1.0.0", create.getHeader("Tus-Resumable"))
            val meta = create.getHeader("Upload-Metadata")!!
            assertTrue(meta.contains("bucketName " + java.util.Base64.getEncoder().encodeToString("b".toByteArray())), meta)
            assertEquals(listOf(4L, 8L, 10L), progress)
        }
    }
}

class FunctionsTest {
    @Serializable data class Echo(val method: String? = null, val n: Int? = null)

    @Test fun `invoke json sends the body and decodes the answer`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""{"method":"POST","n":2}"""))
            val r = s.client().functions.invoke("echo", buildJsonObject { put("n", 2) }, mapOf("x-test" to "1"))
            assertEquals(Echo("POST", 2), r.decode<Echo>())
            val req = s.take()
            assertEquals("/p/ref/functions/v1/echo", req.path)
            assertEquals("application/json", req.getHeader("Content-Type"))
            assertEquals("1", req.getHeader("x-test"))
            assertEquals(ANON, req.getHeader("apikey"))
        }
    }

    @Test fun `text, bytes and no body`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(MockResponse().setBody("ok"), MockResponse().setBody("ok"), MockResponse().setBody("ok"))
            val f = s.client().functions
            f.invoke("a", "hi")
            assertTrue(s.take().getHeader("Content-Type")!!.startsWith("text/plain"))
            f.invoke("a", byteArrayOf(1))
            assertEquals("application/octet-stream", s.take().getHeader("Content-Type"))
            f.invoke("a", method = "GET")
            val g = s.take()
            assertEquals("GET", g.method)
        }
    }

    @Test fun `a custom content type wins`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(MockResponse().setBody("ok"))
            s.client().functions.invoke("a", "x=1", mapOf("Content-Type" to "application/x-www-form-urlencoded"))
            assertEquals("application/x-www-form-urlencoded", s.take().getHeader("Content-Type"))
        }
    }

    @Test fun `non 2xx raises FunctionsHttpException with the body`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(json("""{"error":"nope"}""", 500))
            val e = assertFailsWith<FunctionsHttpException> { s.client().functions.invoke("boom") }
            assertEquals(500, e.status)
            assertTrue("nope" in e.body)
            assertFalse(e is FunctionsRelayException)
        }
    }

    @Test fun `relay errors are a separate type`() = runBlocking<Unit> {
        TestServer().use { s ->
            s.enqueue(MockResponse().setResponseCode(404).setHeader("x-relay-error", "true").setBody("""{"message":"Function not found"}"""))
            assertFailsWith<FunctionsRelayException> { s.client().functions.invoke("missing") }
        }
    }

    @Test fun `an unsupported body type is refused`() {
        TestServer().use { s ->
            assertFailsWith<IllegalArgumentException> { runBlocking { s.client().functions.invoke("a", 42) } }
        }
    }
}
