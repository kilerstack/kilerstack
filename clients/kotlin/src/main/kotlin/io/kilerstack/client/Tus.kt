package io.kilerstack.client

import io.kilerstack.client.internal.Transport
import kotlinx.coroutines.delay
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.RequestBody.Companion.toRequestBody
import kotlin.io.encoding.Base64
import kotlin.io.encoding.ExperimentalEncodingApi

/** Client side of TUS 1.0.0 (`/storage/v1/upload/resumable`). Creation, HEAD, PATCH. No extensions. */
@OptIn(ExperimentalEncodingApi::class)
internal class Tus(private val tx: Transport, private val http: OkHttpClient) {
    suspend fun upload(
        bucket: String,
        path: String,
        options: UploadOptions,
        chunkSize: Int,
        resumeUrl: String?,
        onProgress: ((Long, Long) -> Unit)?,
        total: Long,
        read: (offset: Long, size: Int) -> ByteArray,
    ): ResumableUploadResult {
        require(chunkSize > 0) { "chunkSize must be positive" }
        val createUrl = tx.url("storage/v1/upload/resumable")
        var location = resumeUrl ?: create(createUrl, bucket, path, options, total)
        var offset = if (resumeUrl != null) head(location) else 0L
        var failures = 0
        while (true) {
            if (offset >= total && total > 0) break
            val size = minOf(chunkSize.toLong(), total - offset).toInt()
            val chunk = if (total == 0L) ByteArray(0) else read(offset, size)
            try {
                val r = tx.execute(
                    "PATCH", location.toHttpUrlOrThrow(),
                    headers = mapOf("Tus-Resumable" to VERSION, "Upload-Offset" to offset.toString(), "Content-Type" to "application/offset+octet-stream"),
                    body = chunk.toRequestBody("application/offset+octet-stream".toMediaType()),
                    http = http,
                )
                when {
                    r.status == 204 || r.status == 200 -> {
                        offset = r.headers["Upload-Offset"]?.toLongOrNull() ?: (offset + chunk.size)
                        failures = 0
                        onProgress?.invoke(offset, total)
                        if (total == 0L) break
                    }
                    r.status == 409 -> offset = head(location) // the server is at another offset: realign
                    r.status in 500..599 -> throw NetworkException("TUS server error ${r.status}")
                    else -> throw storageError(tx, r)
                }
            } catch (e: NetworkException) {
                if (++failures > MAX_RETRIES) throw e
                delay(minOf(500L shl failures, 8_000L))
                offset = try {
                    head(location)
                } catch (_: NetworkException) {
                    offset
                }
            }
        }
        return ResumableUploadResult(location, path)
    }

    private suspend fun create(url: okhttp3.HttpUrl, bucket: String, path: String, o: UploadOptions, total: Long): String {
        val ct = o.contentType ?: java.net.URLConnection.guessContentTypeFromName(path) ?: "application/octet-stream"
        val meta = listOf("bucketName" to bucket, "objectName" to path, "contentType" to ct, "cacheControl" to "max-age=${o.cacheControl}")
            .joinToString(",") { (k, v) -> k + " " + Base64.encode(v.toByteArray()) }
        val r = tx.execute(
            "POST", url,
            headers = mapOf(
                "Tus-Resumable" to VERSION, "Upload-Length" to total.toString(), "Upload-Metadata" to meta,
                "x-upsert" to o.upsert.toString(),
            ),
            http = http,
        )
        if (r.status != 201) throw storageError(tx, r)
        val loc = r.headers["Location"] ?: throw StorageException("The server sent no upload location", r.status, null, r.text)
        return url.resolve(loc)?.toString() ?: loc
    }

    private suspend fun head(location: String): Long {
        val r = tx.execute("HEAD", location.toHttpUrlOrThrow(), headers = mapOf("Tus-Resumable" to VERSION), http = http)
        if (!r.ok) throw storageError(tx, r)
        return r.headers["Upload-Offset"]?.toLongOrNull() ?: throw StorageException("The server sent no Upload-Offset", r.status, null, "")
    }

    private fun String.toHttpUrlOrThrow(): okhttp3.HttpUrl =
        toHttpUrlOrNull() ?: throw IllegalArgumentException("Bad upload URL")

    private companion object {
        const val VERSION = "1.0.0"
        const val MAX_RETRIES = 5
    }
}

