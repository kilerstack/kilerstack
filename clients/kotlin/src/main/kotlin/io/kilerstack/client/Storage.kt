package io.kilerstack.client

import io.kilerstack.client.internal.RawResponse
import io.kilerstack.client.internal.TokenMode
import io.kilerstack.client.internal.Transport
import io.kilerstack.client.internal.parseObjectOrNull
import io.kilerstack.client.internal.putIfNotNull
import io.kilerstack.client.internal.string
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import kotlinx.serialization.json.putJsonArray
import kotlinx.serialization.json.jsonObject
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.MediaType
import okhttp3.MediaType.Companion.toMediaTypeOrNull
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okio.BufferedSink
import okio.source
import java.io.File
import java.io.InputStream
import java.util.concurrent.TimeUnit

/** Buckets and files (`/storage/v1`). */
public class Storage internal constructor(private val tx: Transport) {
    private val transferClient = tx.client.newBuilder().callTimeout(0, TimeUnit.MILLISECONDS).build()

    /** Work on the files of one bucket. */
    public fun from(bucket: String): StorageBucket = StorageBucket(tx, transferClient, bucket)

    public suspend fun listBuckets(): List<Bucket> {
        val r = tx.execute("GET", tx.url("storage/v1/bucket"))
        return tx.json.decodeFromString(ListSerializer(Bucket.serializer()), okText(r))
    }

    public suspend fun getBucket(id: String): Bucket =
        tx.json.decodeFromString(Bucket.serializer(), okText(tx.execute("GET", tx.url("storage/v1/bucket/$id"))))

    /** Create a bucket. [fileSizeLimit] is in bytes. Returns the bucket name. */
    public suspend fun createBucket(
        id: String,
        public: Boolean = false,
        fileSizeLimit: Long? = null,
        allowedMimeTypes: List<String>? = null,
    ): String {
        val r = tx.execute("POST", tx.url("storage/v1/bucket"), body = tx.jsonBody(bucketJson(id, public, fileSizeLimit, allowedMimeTypes, true)))
        return tx.json.parseObjectOrNull(okText(r))?.string("name") ?: id
    }

    public suspend fun updateBucket(id: String, public: Boolean, fileSizeLimit: Long? = null, allowedMimeTypes: List<String>? = null) {
        okText(tx.execute("PUT", tx.url("storage/v1/bucket/$id"), body = tx.jsonBody(bucketJson(id, public, fileSizeLimit, allowedMimeTypes, false))))
    }

    /** Delete all files of a bucket. */
    public suspend fun emptyBucket(id: String) {
        okText(tx.execute("POST", tx.url("storage/v1/bucket/$id/empty")))
    }

    /** Delete a bucket. It must be empty. */
    public suspend fun deleteBucket(id: String) {
        okText(tx.execute("DELETE", tx.url("storage/v1/bucket/$id")))
    }

    private fun bucketJson(id: String, public: Boolean, limit: Long?, mimes: List<String>?, withId: Boolean): JsonObject = buildJsonObject {
        if (withId) {
            put("id", id)
            put("name", id)
        }
        put("public", public)
        putIfNotNull("file_size_limit", limit)
        if (mimes != null) putJsonArray("allowed_mime_types") { mimes.forEach { add(JsonPrimitive(it)) } }
    }

    private fun okText(r: RawResponse): String {
        if (!r.ok) throw storageError(tx, r)
        return r.text
    }
}

internal fun storageError(tx: Transport, r: RawResponse): StorageException {
    val o = tx.json.parseObjectOrNull(r.text)
    val msg = o?.string("message") ?: o?.string("error") ?: r.text.ifBlank { "Storage request failed with HTTP ${r.status}" }
    return StorageException(msg, r.status, o?.string("error"), r.text)
}

/** Files of one bucket. Paths are relative to the bucket, for example `"avatars/ada.png"`. */
public class StorageBucket internal constructor(
    private val tx: Transport,
    private val transfer: okhttp3.OkHttpClient,
    public val bucket: String,
) {
    private fun objectUrl(kind: String?, path: String, query: List<Pair<String, String?>> = emptyList()): HttpUrl {
        val p = buildString {
            append("storage/v1/")
            if (kind != null) append(kind).append('/')
            append(bucket).append('/').append(path.trim('/'))
        }
        return tx.url(p, query)
    }

    private fun check(r: RawResponse): String {
        if (!r.ok) throw storageError(tx, r)
        return r.text
    }

    // ------------------------------------------------------------------ upload and download

    /** Upload bytes. Fails with 409 when the name exists, unless [UploadOptions.upsert] is set. */
    public suspend fun upload(path: String, data: ByteArray, options: UploadOptions = UploadOptions()): UploadResult =
        send("POST", path, data.toRequestBody(mediaType(options, path)), options)

    /** Upload a file from disk. It streams: the file is not loaded into memory. */
    public suspend fun upload(path: String, file: File, options: UploadOptions = UploadOptions()): UploadResult =
        send("POST", path, fileBody(file, mediaType(options, path)), options)

    /**
     * Upload from a stream. [open] is called once per attempt. When [length] is null the body is sent chunked.
     */
    public suspend fun upload(path: String, length: Long?, options: UploadOptions = UploadOptions(), open: () -> InputStream): UploadResult =
        send("POST", path, streamBody(open, length, mediaType(options, path)), options)

    /** Replace the content of an existing file. */
    public suspend fun update(path: String, data: ByteArray, options: UploadOptions = UploadOptions()): UploadResult =
        send("PUT", path, data.toRequestBody(mediaType(options, path)), options)

    private suspend fun send(method: String, path: String, body: RequestBody, o: UploadOptions): UploadResult {
        val r = tx.execute(
            method, objectUrl("object", path),
            headers = mapOf("cache-control" to "max-age=${o.cacheControl}", "x-upsert" to o.upsert.toString()),
            body = body, http = transfer,
        )
        val obj = tx.json.parseObjectOrNull(check(r))
        val clean = path.trim('/')
        return UploadResult(clean, obj?.string("Id"), obj?.string("Key") ?: "$bucket/$clean")
    }

    /** Download a file into memory. With [transform] the server resizes an image first. */
    public suspend fun download(path: String, transform: ImageTransform? = null): ByteArray {
        val r = tx.execute(
            "GET",
            if (transform == null) objectUrl("object/authenticated", path) else objectUrl("render/image/authenticated", path, transform.query()),
            http = transfer,
        )
        if (!r.ok) throw storageError(tx, r)
        return r.body
    }

    /** Download a file to disk. It streams. A failed download leaves no partial file. */
    public suspend fun downloadTo(path: String, target: File, transform: ImageTransform? = null) {
        val part = File(target.path + ".part")
        try {
            val r = tx.download(
                if (transform == null) objectUrl("object/authenticated", path) else objectUrl("render/image/authenticated", path, transform.query()),
                http = transfer,
            ) { input -> part.outputStream().use { input.copyTo(it) } }
            if (r.status !in 200..299) throw storageError(tx, r)
            if (!part.renameTo(target)) {
                part.copyTo(target, overwrite = true)
            }
        } finally {
            part.delete()
        }
    }

    /** True when the file exists and the caller may read it. */
    public suspend fun exists(path: String): Boolean {
        val r = tx.execute("HEAD", objectUrl("object/authenticated", path))
        return when {
            r.ok -> true
            r.status == 400 || r.status == 404 -> false
            else -> throw storageError(tx, r)
        }
    }

    /** Metadata of one file. */
    public suspend fun info(path: String): JsonObject = tx.json.parseToJsonElement(check(tx.execute("GET", objectUrl("object/info", path)))).jsonObject

    // ------------------------------------------------------------------ list, move, remove

    /** List a folder. [path] is the folder, empty for the root. */
    public suspend fun list(path: String = "", options: ListOptions = ListOptions()): List<FileObject> {
        val body = buildJsonObject {
            put("prefix", path.trim('/'))
            put("limit", options.limit)
            put("offset", options.offset)
            put("sortBy", buildJsonObject { put("column", options.sortBy); put("order", options.order.wire) })
            putIfNotNull("search", options.search)
        }
        val r = tx.execute("POST", tx.url("storage/v1/object/list/$bucket"), body = tx.jsonBody(body))
        return tx.json.decodeFromString(ListSerializer(FileObject.serializer()), check(r))
    }

    /** Delete files. Returns the files that were deleted. */
    public suspend fun remove(paths: List<String>): List<FileObject> {
        val body = buildJsonObject { putJsonArray("prefixes") { paths.forEach { add(JsonPrimitive(it.trim('/'))) } } }
        val r = tx.execute("DELETE", tx.url("storage/v1/object/$bucket"), body = tx.jsonBody(body))
        return tx.json.decodeFromString(ListSerializer(FileObject.serializer()), check(r))
    }

    public suspend fun move(from: String, to: String, destinationBucket: String? = null) {
        moveOrCopy("move", from, to, destinationBucket)
    }

    public suspend fun copy(from: String, to: String, destinationBucket: String? = null) {
        moveOrCopy("copy", from, to, destinationBucket)
    }

    private suspend fun moveOrCopy(op: String, from: String, to: String, destinationBucket: String?) {
        val body = buildJsonObject {
            put("bucketId", bucket)
            put("sourceKey", from.trim('/'))
            put("destinationKey", to.trim('/'))
            putIfNotNull("destinationBucket", destinationBucket)
        }
        check(tx.execute("POST", tx.url("storage/v1/object/$op"), body = tx.jsonBody(body)))
    }

    // ------------------------------------------------------------------ URLs

    /**
     * The URL of a file in a public bucket. It makes no request.
     * [download] adds `?download=`: pass a file name, or an empty string to keep the name.
     */
    public fun publicUrl(path: String, download: String? = null, transform: ImageTransform? = null): String {
        val q = mutableListOf<Pair<String, String?>>()
        if (transform != null) q += transform.query()
        if (download != null) q += "download" to download
        return objectUrl(if (transform == null) "object/public" else "render/image/public", path, q).toString()
    }

    /**
     * A URL that lets anyone read one file of a private bucket for [expiresInSeconds].
     * With [transform] the URL returns the changed image.
     */
    public suspend fun createSignedUrl(path: String, expiresInSeconds: Long, download: String? = null, transform: ImageTransform? = null): String {
        val body = buildJsonObject {
            put("expiresIn", expiresInSeconds)
            if (transform != null) {
                put("transform", buildJsonObject {
                    transform.width?.let { put("width", it) }
                    transform.height?.let { put("height", it) }
                    transform.resize?.let { put("resize", it.wire) }
                    transform.quality?.let { put("quality", it) }
                    transform.format?.let { put("format", it) }
                })
            }
        }
        val r = tx.execute("POST", objectUrl("object/sign", path), body = tx.jsonBody(body))
        val signed = tx.json.parseObjectOrNull(check(r))?.string("signedURL") ?: throw StorageException("The server sent no signed URL", r.status, null, r.text)
        return absolute(signed, download)
    }

    /** Signed URLs for many files. A file the caller cannot read has an [SignedUrlResult.error]. */
    public suspend fun createSignedUrls(paths: List<String>, expiresInSeconds: Long, download: String? = null): List<SignedUrlResult> {
        val body = buildJsonObject {
            put("expiresIn", expiresInSeconds)
            putJsonArray("paths") { paths.forEach { add(JsonPrimitive(it.trim('/'))) } }
        }
        val r = tx.execute("POST", tx.url("storage/v1/object/sign/$bucket"), body = tx.jsonBody(body))
        val arr = tx.json.parseToJsonElement(check(r)) as? JsonArray ?: JsonArray(emptyList())
        return arr.map { e ->
            val o = e.jsonObject
            val s = o["signedURL"]?.takeIf { it !is JsonNull }?.let { (it as JsonPrimitive).content }
            SignedUrlResult(o.string("path") ?: "", s?.let { absolute(it, download) }, o.string("error"))
        }
    }

    /** A one-time URL and token that let a client without rights upload one file. Needs INSERT rights. */
    public suspend fun createSignedUploadUrl(path: String, upsert: Boolean = false): SignedUploadUrl {
        val r = tx.execute("POST", objectUrl("object/upload/sign", path), headers = mapOf("x-upsert" to upsert.toString()))
        val o = tx.json.parseObjectOrNull(check(r))
        val rel = o?.string("url") ?: throw StorageException("The server sent no upload URL", r.status, null, r.text)
        val full = absolute(rel, null)
        val token = full.toHttpUrlOrNull()?.queryParameter("token") ?: o.string("token")
            ?: throw StorageException("The upload URL has no token", r.status, null, r.text)
        return SignedUploadUrl(full, token, path.trim('/'))
    }

    /** Upload with the token of [createSignedUploadUrl]. */
    public suspend fun uploadToSignedUrl(path: String, token: String, data: ByteArray, options: UploadOptions = UploadOptions()): UploadResult {
        val r = tx.execute(
            "PUT", objectUrl("object/upload/sign", path, listOf("token" to token)),
            headers = mapOf("cache-control" to "max-age=${options.cacheControl}", "x-upsert" to options.upsert.toString()),
            body = data.toRequestBody(mediaType(options, path)), http = transfer,
        )
        val obj = tx.json.parseObjectOrNull(check(r))
        val clean = path.trim('/')
        return UploadResult(clean, obj?.string("Id"), obj?.string("Key") ?: "$bucket/$clean")
    }

    private fun absolute(signed: String, download: String?): String {
        val base = tx.baseUrl.toString().trimEnd('/') + "/storage/v1"
        val url = if (signed.startsWith("http")) signed else base + (if (signed.startsWith("/")) signed else "/$signed")
        return if (download == null) url else url + (if ('?' in url) "&" else "?") + "download=" + java.net.URLEncoder.encode(download, "UTF-8").replace("+", "%20")
    }

    // ------------------------------------------------------------------ resumable (TUS)

    /**
     * Upload a big file in chunks with the TUS protocol. After a network error the upload asks the
     * server where it stopped and goes on from there. To resume after the app restarted, pass the
     * [ResumableUploadResult.uploadUrl] you kept as [resumeUrl].
     */
    public suspend fun uploadResumable(
        path: String,
        file: File,
        options: UploadOptions = UploadOptions(),
        chunkSize: Int = 6 * 1024 * 1024,
        resumeUrl: String? = null,
        onProgress: ((sent: Long, total: Long) -> Unit)? = null,
    ): ResumableUploadResult = Tus(tx, transfer).upload(
        bucket, path.trim('/'), options, chunkSize, resumeUrl, onProgress, file.length(),
    ) { offset, size ->
        java.io.RandomAccessFile(file, "r").use { f ->
            f.seek(offset)
            val buf = ByteArray(size)
            f.readFully(buf)
            buf
        }
    }

    public suspend fun uploadResumable(
        path: String,
        data: ByteArray,
        options: UploadOptions = UploadOptions(),
        chunkSize: Int = 6 * 1024 * 1024,
        resumeUrl: String? = null,
        onProgress: ((sent: Long, total: Long) -> Unit)? = null,
    ): ResumableUploadResult = Tus(tx, transfer).upload(
        bucket, path.trim('/'), options, chunkSize, resumeUrl, onProgress, data.size.toLong(),
    ) { offset, size -> data.copyOfRange(offset.toInt(), offset.toInt() + size) }

    // ------------------------------------------------------------------ bodies

    private fun mediaType(o: UploadOptions, path: String): MediaType? {
        val ct = o.contentType ?: java.net.URLConnection.guessContentTypeFromName(path) ?: "application/octet-stream"
        return ct.toMediaTypeOrNull()
    }

    private fun fileBody(file: File, type: MediaType?): RequestBody = object : RequestBody() {
        override fun contentType() = type
        override fun contentLength() = file.length()
        override fun writeTo(sink: BufferedSink) {
            file.source().use { sink.writeAll(it) }
        }
    }

    private fun streamBody(open: () -> InputStream, length: Long?, type: MediaType?): RequestBody = object : RequestBody() {
        override fun contentType() = type
        override fun contentLength() = length ?: -1L
        override fun writeTo(sink: BufferedSink) {
            open().source().use { sink.writeAll(it) }
        }
    }
}

