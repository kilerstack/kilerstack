package io.kilerstack.client

import io.kilerstack.client.internal.TokenMode
import io.kilerstack.client.internal.Transport
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.serializer
import okhttp3.Headers
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody

/** The answer of a function. */
public class FunctionResponse internal constructor(
    public val status: Int,
    public val headers: Headers,
    public val bytes: ByteArray,
    @PublishedApi internal val json: Json,
) {
    /** The body as text. */
    public val text: String get() = bytes.toString(Charsets.UTF_8)

    /** The body as a JSON tree. */
    public fun toJson(): JsonElement = json.parseToJsonElement(text)

    /** The body decoded as [T]. */
    public inline fun <reified T> decode(): T = json.decodeFromString(serializer<T>(), text)
}

/** Edge Functions (`/functions/v1/<name>`). */
public class Functions internal constructor(private val tx: Transport) {
    /**
     * Call a function. The body type decides the `Content-Type`:
     * [JsonElement] and `Map`-like values you encode yourself as JSON, a [String] as `text/plain`,
     * a [ByteArray] as `application/octet-stream`, `null` sends no body.
     * Pass your own `Content-Type` in [headers] to override.
     * Throws [FunctionsHttpException] for a status outside 200..299, and [FunctionsRelayException]
     * when the platform (not the function) refused the call.
     */
    public suspend fun invoke(
        name: String,
        body: Any? = null,
        headers: Map<String, String> = emptyMap(),
        method: String = "POST",
    ): FunctionResponse {
        val h = LinkedHashMap<String, String>()
        val rb: RequestBody? = when (body) {
            null -> null
            is JsonElement -> {
                h["Content-Type"] = "application/json"
                tx.jsonBody(body)
            }
            is String -> {
                h["Content-Type"] = "text/plain"
                body.toRequestBody("text/plain; charset=utf-8".toMediaType())
            }
            is ByteArray -> {
                h["Content-Type"] = "application/octet-stream"
                body.toRequestBody("application/octet-stream".toMediaType())
            }
            else -> throw IllegalArgumentException("Body must be JsonElement, String, ByteArray or null (got ${body::class.simpleName})")
        }
        h.putAll(headers)
        val ct = h.entries.firstOrNull { it.key.equals("content-type", true) }?.value
        val finalBody = if (rb != null && ct != null) rb.bytesAs(ct) else rb
        val r = tx.execute(method.uppercase(), tx.url("functions/v1/$name"), h, finalBody, TokenMode.Session)
        if (r.headers["x-relay-error"] == "true") throw FunctionsRelayException(r.status, r.text)
        if (!r.ok) throw FunctionsHttpException(r.status, r.text)
        return FunctionResponse(r.status, r.headers, r.body, tx.json)
    }

    /** [invoke] with a typed body, encoded as JSON. */
    public suspend inline fun <reified B> invokeJson(
        name: String,
        body: B,
        headers: Map<String, String> = emptyMap(),
        method: String = "POST",
    ): FunctionResponse = invoke(name, jsonOf(serializer<B>(), body), headers, method)

    @PublishedApi
    internal fun <B> jsonOf(s: kotlinx.serialization.KSerializer<B>, v: B): JsonElement = tx.bodyJson.encodeToJsonElement(s, v)

    private fun RequestBody.bytesAs(contentType: String): RequestBody {
        val buf = okio.Buffer()
        writeTo(buf)
        return buf.readByteArray().toRequestBody(contentType.toMediaType())
    }
}
