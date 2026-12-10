package io.kilerstack.client.internal

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonObjectBuilder
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlin.io.encoding.Base64
import kotlin.io.encoding.ExperimentalEncodingApi

internal fun JsonObjectBuilder.putIfNotNull(key: String, value: String?) {
    if (value != null) put(key, JsonPrimitive(value))
}

internal fun JsonObjectBuilder.putIfNotNull(key: String, value: Boolean?) {
    if (value != null) put(key, JsonPrimitive(value))
}

internal fun JsonObjectBuilder.putIfNotNull(key: String, value: Number?) {
    if (value != null) put(key, JsonPrimitive(value))
}

internal fun JsonObjectBuilder.putIfNotNull(key: String, value: JsonElement?) {
    if (value != null) put(key, value)
}

internal fun JsonObject.string(key: String): String? = (this[key] as? JsonPrimitive)?.takeIf { it !is JsonNull }?.contentOrNull

internal fun Json.parseObjectOrNull(text: String): JsonObject? =
    try {
        parseToJsonElement(text) as? JsonObject
    } catch (_: Exception) {
        null
    }

/** The claims of a JWT, or null when [token] is not a JWT. The signature is not checked. */
@OptIn(ExperimentalEncodingApi::class)
internal fun jwtClaims(token: String): JsonObject? {
    val parts = token.split('.')
    if (parts.size != 3) return null
    return try {
        val bytes = Base64.UrlSafe.withPadding(Base64.PaddingOption.ABSENT_OPTIONAL).decode(parts[1])
        Json.parseToJsonElement(bytes.toString(Charsets.UTF_8)).jsonObject
    } catch (_: Exception) {
        null
    }
}

internal fun JsonObject.long(key: String): Long? = try {
    this[key]?.jsonPrimitive?.contentOrNull?.toLongOrNull()
} catch (_: Exception) {
    null
}
