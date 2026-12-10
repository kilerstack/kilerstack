package io.kilerstack.client

import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import okhttp3.Request
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.io.TempDir
import java.awt.image.BufferedImage
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.File
import java.security.MessageDigest
import java.util.UUID
import javax.imageio.ImageIO
import kotlin.test.assertContentEquals
import kotlin.test.assertEquals
import kotlin.test.assertFailsWith
import kotlin.test.assertFalse
import kotlin.test.assertNotNull
import kotlin.test.assertTrue

class StorageIT : IntegrationTest() {
    @AfterEach fun cleanUp() = close()

    private val http = OkHttpClient()
    private fun bucketName() = "kt-" + UUID.randomUUID().toString().take(8)

    private fun fetch(url: String): Pair<Int, ByteArray> =
        http.newCall(Request.Builder().url(url).build()).execute().use { it.code to (it.body?.bytes() ?: ByteArray(0)) }

    private fun png(w: Int, h: Int): ByteArray {
        val img = BufferedImage(w, h, BufferedImage.TYPE_INT_RGB)
        for (x in 0 until w) for (y in 0 until h) img.setRGB(x, y, (x * 255 / w shl 16) or (y * 255 / h shl 8) or 0x40)
        return ByteArrayOutputStream().also { ImageIO.write(img, "png", it) }.toByteArray()
    }

    @Test fun `bucket lifecycle`() = runBlocking<Unit> {
        val st = serviceClient().storage
        val name = bucketName()
        assertEquals(name, st.createBucket(name, public = true, fileSizeLimit = 5_000_000, allowedMimeTypes = listOf("image/png", "text/plain")))
        val b = st.getBucket(name)
        assertTrue(b.isPublic)
        assertEquals(5_000_000, b.fileSizeLimit)
        assertTrue(st.listBuckets().any { it.id == name })
        st.updateBucket(name, public = false, fileSizeLimit = 5_000_000, allowedMimeTypes = listOf("image/png", "text/plain"))
        assertFalse(st.getBucket(name).isPublic)
        st.from(name).upload("a.txt", "hi".toByteArray(), UploadOptions(contentType = "text/plain"))
        assertFailsWith<StorageException> { st.deleteBucket(name) }.also { assertTrue(it.status in 400..409) }
        st.emptyBucket(name)
        assertTrue(st.from(name).list().isEmpty())
        st.deleteBucket(name)
        assertFailsWith<StorageException> { st.getBucket(name) }.also { assertEquals(404, it.status) }
    }

    @Test fun `upload, list, download, exists, move, copy, remove`(@TempDir dir: File) = runBlocking<Unit> {
        val st = serviceClient().storage
        val name = bucketName()
        st.createBucket(name)
        val b = st.from(name)
        val up = b.upload("docs/a.txt", "hello".toByteArray(), UploadOptions(contentType = "text/plain"))
        assertEquals("docs/a.txt", up.path)
        assertNotNull(up.id)
        assertFailsWith<StorageException> { b.upload("docs/a.txt", "again".toByteArray()) }.also { assertEquals(409, it.status) }
        b.upload("docs/a.txt", "again".toByteArray(), UploadOptions(upsert = true, contentType = "text/plain"))
        assertEquals("again", b.download("docs/a.txt").toString(Charsets.UTF_8))

        val file = File(dir, "f.bin").apply { writeBytes(ByteArray(2000) { (it % 251).toByte() }) }
        b.upload("docs/f.bin", file)
        b.upload("docs/s.bin", 3L) { ByteArrayInputStream(byteArrayOf(1, 2, 3)) }
        val out = File(dir, "out.bin")
        b.downloadTo("docs/f.bin", out)
        assertContentEquals(file.readBytes(), out.readBytes())

        val names = b.list("docs").map { it.name }
        assertEquals(listOf("a.txt", "f.bin", "s.bin"), names)
        assertEquals(listOf("f.bin"), b.list("docs", ListOptions(search = "f.b")).map { it.name })
        assertEquals(listOf("s.bin", "f.bin"), b.list("docs", ListOptions(limit = 2, sortBy = "name", order = SortOrder.Desc)).map { it.name })
        assertTrue(b.list("").any { it.name == "docs" && it.id == null }, "a folder has no id")

        assertTrue(b.exists("docs/a.txt"))
        assertFalse(b.exists("docs/missing.txt"))
        assertEquals(3L, b.info("docs/s.bin").get("size")?.toString()?.toLong())

        b.move("docs/a.txt", "moved/a.txt")
        assertFalse(b.exists("docs/a.txt"))
        b.copy("moved/a.txt", "copied/a.txt")
        assertTrue(b.exists("copied/a.txt") && b.exists("moved/a.txt"))
        val removed = b.remove(listOf("moved/a.txt", "copied/a.txt"))
        assertEquals(2, removed.size)
        assertFailsWith<StorageException> { b.download("moved/a.txt") }.also { assertTrue(it.status in 400..404) }
        st.emptyBucket(name)
        st.deleteBucket(name)
    }

    @Test fun `size and type limits answer with a StorageException`() = runBlocking<Unit> {
        val st = serviceClient().storage
        val name = bucketName()
        st.createBucket(name, fileSizeLimit = 100, allowedMimeTypes = listOf("text/plain"))
        val b = st.from(name)
        b.upload("ok.txt", ByteArray(50) { 65 }, UploadOptions(contentType = "text/plain"))
        assertFailsWith<StorageException> { b.upload("big.txt", ByteArray(500) { 65 }, UploadOptions(contentType = "text/plain")) }.also { assertEquals(413, it.status) }
        assertFailsWith<StorageException> { b.upload("x.png", png(2, 2), UploadOptions(contentType = "image/png")) }.also { assertTrue(it.status in listOf(400, 415), "status ${it.status}") }
        st.emptyBucket(name)
        st.deleteBucket(name)
    }

    @Test fun `public and signed urls`() = runBlocking<Unit> {
        val st = serviceClient().storage
        val pub = bucketName()
        val priv = bucketName()
        st.createBucket(pub, public = true)
        st.createBucket(priv)
        st.from(pub).upload("p.txt", "public".toByteArray(), UploadOptions(contentType = "text/plain"))
        st.from(priv).upload("s.txt", "secret".toByteArray(), UploadOptions(contentType = "text/plain"))

        val (code, body) = fetch(st.from(pub).publicUrl("p.txt"))
        assertEquals(200, code)
        assertEquals("public", body.toString(Charsets.UTF_8))
        assertEquals(404, fetch(st.from(priv).publicUrl("s.txt")).first)

        val signed = st.from(priv).createSignedUrl("s.txt", 60)
        assertEquals("secret", fetch(signed).second.toString(Charsets.UTF_8))
        val many = st.from(priv).createSignedUrls(listOf("s.txt", "nope.txt"), 60)
        assertNotNull(many[0].signedUrl)
        assertNotNull(many[1].error)
        val dl = st.from(priv).createSignedUrl("s.txt", 60, download = "name with space.txt")
        http.newCall(Request.Builder().url(dl).build()).execute().use {
            assertEquals(200, it.code)
            assertTrue("name with space.txt" in (it.header("Content-Disposition") ?: ""), it.headers.toString())
        }

        listOf(pub, priv).forEach { st.emptyBucket(it); st.deleteBucket(it) }
    }

    @Test fun `signed upload url lets a client without rights upload`() = runBlocking<Unit> {
        val admin = serviceClient().storage
        val name = bucketName()
        admin.createBucket(name)
        val u = admin.from(name).createSignedUploadUrl("up/n.txt")
        // An anon client has no policy, but the token is the proof.
        anonClient().storage.from(name).uploadToSignedUrl("up/n.txt", u.token, "from token".toByteArray(), UploadOptions(contentType = "text/plain"))
        assertEquals("from token", admin.from(name).download("up/n.txt").toString(Charsets.UTF_8))
        assertFailsWith<StorageException> { anonClient().storage.from(name).uploadToSignedUrl("up/other.txt", u.token, byteArrayOf(1)) }
        admin.emptyBucket(name)
        admin.deleteBucket(name)
    }

    @Test fun `policies decide for a signed-in user and for anon`() = runBlocking<Unit> {
        val admin = serviceClient().storage
        // The bucket kt-user has a policy for signed-in users (it/schema.sql). Create it once.
        runCatching { admin.createBucket("kt-user") }
        val (user, _) = signedIn("stor")
        val f = "u-${UUID.randomUUID().toString().take(6)}.txt"
        user.storage.from("kt-user").upload(f, "mine".toByteArray(), UploadOptions(contentType = "text/plain"))
        assertEquals("mine", user.storage.from("kt-user").download(f).toString(Charsets.UTF_8))
        val e = assertFailsWith<StorageException> { anonClient().storage.from("kt-user").upload(f + "x", byteArrayOf(1)) }
        assertTrue(e.status == 400 || e.status == 401 || e.status == 403, "status ${e.status}: ${e.message}")
        user.storage.from("kt-user").remove(listOf(f))
    }

    @Test fun `image transforms resize on the server`() = runBlocking<Unit> {
        val st = serviceClient().storage
        val name = bucketName()
        st.createBucket(name, public = true)
        val b = st.from(name)
        b.upload("p.png", png(80, 40), UploadOptions(contentType = "image/png"))

        fun size(bytes: ByteArray) = ImageIO.read(ByteArrayInputStream(bytes)).let { it.width to it.height }
        assertEquals(40 to 20, size(b.download("p.png", ImageTransform(width = 40, resize = ResizeMode.Contain))))
        assertEquals(30 to 30, size(b.download("p.png", ImageTransform(width = 30, height = 30, resize = ResizeMode.Fill))))
        // Not bigger than the original.
        assertEquals(true, size(b.download("p.png", ImageTransform(width = 800))).first <= 80)
        val small = http.newCall(Request.Builder().url(b.publicUrl("p.png", transform = ImageTransform(width = 20, format = "origin"))).build()).execute().use {
            assertEquals(200, it.code)
            it.header("Content-Type") to it.body!!.bytes()
        }
        assertTrue(small.first!!.contains("png"), small.first)
        assertEquals(20, size(small.second).first)
        // The server keeps the source format: any other value is refused.
        assertFailsWith<StorageException> { b.download("p.png", ImageTransform(width = 20, format = "webp")) }.also { assertEquals(400, it.status) }

        val signed = b.createSignedUrl("p.png", 60, transform = ImageTransform(width = 16))
        assertEquals(16, size(fetch(signed).second).first)
        st.emptyBucket(name)
        st.deleteBucket(name)
    }

    @Test fun `resumable upload of a big file in chunks`(@TempDir dir: File) = runBlocking<Unit> {
        val st = serviceClient().storage
        val name = bucketName()
        st.createBucket(name)
        val data = ByteArray(5 * 1024 * 1024 + 123) { ((it * 31) % 256).toByte() }
        val file = File(dir, "big.bin").apply { writeBytes(data) }
        val progress = mutableListOf<Long>()
        val r = st.from(name).uploadResumable("big/big.bin", file, UploadOptions(contentType = "application/octet-stream"), chunkSize = 2 * 1024 * 1024) { sent, _ -> progress += sent }
        assertTrue(r.uploadUrl.contains("/storage/v1/upload/resumable/"), r.uploadUrl)
        assertEquals(data.size.toLong(), progress.last())
        assertEquals(3, progress.size)
        val back = st.from(name).download("big/big.bin")
        assertEquals(hex(MessageDigest.getInstance("SHA-256").digest(data)), hex(MessageDigest.getInstance("SHA-256").digest(back)))
        // Bytes variant and an existing name without upsert.
        assertFailsWith<StorageException> { st.from(name).uploadResumable("big/big.bin", ByteArray(10), UploadOptions()) }
        st.from(name).uploadResumable("small.bin", ByteArray(10) { it.toByte() })
        assertEquals(10, st.from(name).download("small.bin").size)
        st.emptyBucket(name)
        st.deleteBucket(name)
    }

    private fun hex(b: ByteArray) = b.joinToString("") { "%02x".format(it) }
}
