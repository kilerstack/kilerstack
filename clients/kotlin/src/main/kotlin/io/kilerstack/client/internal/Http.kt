package io.kilerstack.client.internal

import io.kilerstack.client.NetworkException
import kotlinx.coroutines.CancellableContinuation
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import okhttp3.Call
import okhttp3.Callback
import okhttp3.Headers
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import java.io.IOException
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException

internal val JSON_MEDIA = "application/json; charset=utf-8".toMediaType()

internal fun defaultJson(): Json = Json {
    ignoreUnknownKeys = true
    explicitNulls = false
    isLenient = true
    coerceInputValues = true
}

/** Which bearer token a request carries. */
internal enum class TokenMode {
    /** The access token of the session, or the project key when nobody is signed in. */
    Session,

    /** Always the project key (for the admin API of auth). */
    Key,

    /** No `Authorization` header (signed URLs carry their own proof). */
    None,
}

internal class RawResponse(val status: Int, val headers: Headers, val body: ByteArray) {
    val ok: Boolean get() = status in 200..299
    val text: String get() = body.toString(Charsets.UTF_8)
}

/**
 * One place that adds `apikey` and `Authorization`, runs the call as a suspend function and turns
 * cancellation of the coroutine into `Call.cancel()`.
 */
internal class Transport(
    val client: OkHttpClient,
    val json: Json,
    val baseUrl: HttpUrl,
    val apiKey: String,
    private val extraHeaders: Map<String, String>,
) {
    /** Set by the auth module: returns a fresh access token, or null when nobody is signed in. */
    @Volatile
    var accessToken: suspend () -> String? = { null }

    /**
     * Encodes request bodies of typed values. Properties with a default value are sent (a default of
     * `false` must reach the server), `null` properties are left out (the database default applies).
     */
    val bodyJson: Json = Json(from = json) { encodeDefaults = true; explicitNulls = false }

    fun url(path: String, query: List<Pair<String, String?>> = emptyList()): HttpUrl {
        val b = baseUrl.newBuilder().addPathSegments(path.trimStart('/'))
        for ((k, v) in query) if (v != null) b.addQueryParameter(k, v)
        return b.build()
    }

    fun wsUrl(path: String, query: List<Pair<String, String>>): String =
        url(path, query).toString().replaceFirst("http", "ws")

    suspend fun execute(
        method: String,
        url: HttpUrl,
        headers: Map<String, String> = emptyMap(),
        body: RequestBody? = null,
        token: TokenMode = TokenMode.Session,
        http: OkHttpClient = client,
        bearer: String? = null,
    ): RawResponse {
        val rb = Request.Builder().url(url)
        rb.header("apikey", apiKey)
        when (token) {
            TokenMode.Session -> rb.header("Authorization", "Bearer " + (bearer ?: accessToken() ?: apiKey))
            TokenMode.Key -> rb.header("Authorization", "Bearer $apiKey")
            TokenMode.None -> rb.removeHeader("apikey")
        }
        for ((k, v) in extraHeaders) rb.header(k, v)
        for ((k, v) in headers) rb.header(k, v)
        rb.method(method, body ?: if (permitsBody(method)) ByteArray(0).toRequestBody(null) else null)
        return http.newCall(rb.build()).await().use { r ->
            RawResponse(r.code, r.headers, r.body?.bytes() ?: ByteArray(0))
        }
    }

    /** Streams the body to [sink] without holding it in memory. Returns status and headers. */
    suspend fun download(
        url: HttpUrl,
        headers: Map<String, String> = emptyMap(),
        token: TokenMode = TokenMode.Session,
        http: OkHttpClient = client,
        sink: (java.io.InputStream) -> Unit,
    ): RawResponse {
        val rb = Request.Builder().url(url).get()
        rb.header("apikey", apiKey)
        when (token) {
            TokenMode.Session -> rb.header("Authorization", "Bearer " + (accessToken() ?: apiKey))
            TokenMode.Key -> rb.header("Authorization", "Bearer $apiKey")
            TokenMode.None -> rb.removeHeader("apikey")
        }
        for ((k, v) in extraHeaders) rb.header(k, v)
        for ((k, v) in headers) rb.header(k, v)
        return http.newCall(rb.build()).await().use { r ->
            if (r.isSuccessful) {
                r.body!!.byteStream().use(sink)
                RawResponse(r.code, r.headers, ByteArray(0))
            } else {
                RawResponse(r.code, r.headers, r.body?.bytes() ?: ByteArray(0))
            }
        }
    }

    fun jsonBody(value: JsonElement): RequestBody = json.encodeToString(JsonElement.serializer(), value).toRequestBody(JSON_MEDIA)

    private fun permitsBody(method: String) = method == "POST" || method == "PUT" || method == "PATCH"
}

internal suspend fun Call.await(): Response = suspendCancellableCoroutine { cont: CancellableContinuation<Response> ->
    cont.invokeOnCancellation { cancel() }
    enqueue(object : Callback {
        override fun onFailure(call: Call, e: IOException) {
            if (cont.isCancelled) return
            cont.resumeWithException(NetworkException(e.message ?: "Network error", e))
        }

        override fun onResponse(call: Call, response: Response) {
            cont.resume(response) { _, value, _ -> value.close() }
        }
    })
}
