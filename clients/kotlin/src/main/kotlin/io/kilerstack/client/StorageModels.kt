package io.kilerstack.client

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonObject

@Serializable
public data class Bucket(
    val id: String,
    val name: String = id,
    val owner: String? = null,
    @SerialName("public") val isPublic: Boolean = false,
    @SerialName("file_size_limit") val fileSizeLimit: Long? = null,
    @SerialName("allowed_mime_types") val allowedMimeTypes: List<String>? = null,
    @SerialName("created_at") val createdAt: String? = null,
    @SerialName("updated_at") val updatedAt: String? = null,
)

/** A file, or a folder (a folder has no [id]). */
@Serializable
public data class FileObject(
    val name: String,
    val id: String? = null,
    @SerialName("updated_at") val updatedAt: String? = null,
    @SerialName("created_at") val createdAt: String? = null,
    @SerialName("last_accessed_at") val lastAccessedAt: String? = null,
    val metadata: JsonObject? = null,
)

/** Resize mode of an [ImageTransform]. */
public enum class ResizeMode(internal val wire: String) {
    /** Fill the box and cut what sticks out. */
    Cover("cover"),

    /** Fit inside the box and keep the shape. */
    Contain("contain"),

    /** Stretch to the box. */
    Fill("fill"),
}

/** Server-side image changes (`/render/image`). Leave a field null to keep the original. */
public data class ImageTransform(
    val width: Int? = null,
    val height: Int? = null,
    val resize: ResizeMode? = null,
    /** 20 to 100. kilerstack applies it to JPEG only. */
    val quality: Int? = null,
    /** Only `origin` (keep the source format). kilerstack refuses other values. */
    val format: String? = null,
) {
    internal fun query(): List<Pair<String, String>> = buildList {
        width?.let { add("width" to it.toString()) }
        height?.let { add("height" to it.toString()) }
        resize?.let { add("resize" to it.wire) }
        quality?.let { add("quality" to it.toString()) }
        format?.let { add("format" to it) }
    }
}

public data class UploadOptions(
    /** `Content-Type` of the file. When null, the server guesses from the name. */
    val contentType: String? = null,
    /** Seconds the browser may cache the file. */
    val cacheControl: String = "3600",
    /** Replace an existing file. Without it an upload to a taken name fails with 409. */
    val upsert: Boolean = false,
)

public data class UploadResult(
    /** Path inside the bucket, as you passed it. */
    val path: String,
    val id: String?,
    /** `bucket/path`. */
    val fullPath: String,
)

public enum class SortOrder(internal val wire: String) { Asc("asc"), Desc("desc") }

public data class ListOptions(
    val limit: Int = 100,
    val offset: Int = 0,
    val sortBy: String = "name",
    val order: SortOrder = SortOrder.Asc,
    /** Only names that contain this text. */
    val search: String? = null,
)

public data class SignedUrlResult(val path: String, val signedUrl: String?, val error: String?)

public data class SignedUploadUrl(val url: String, val token: String, val path: String)

public data class ResumableUploadResult(
    /** The TUS URL. Keep it to resume after a restart of the app. */
    val uploadUrl: String,
    val path: String,
)
