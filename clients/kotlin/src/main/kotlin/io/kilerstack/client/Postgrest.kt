package io.kilerstack.client

import io.kilerstack.client.internal.TokenMode
import io.kilerstack.client.internal.Transport
import io.kilerstack.client.internal.parseObjectOrNull
import io.kilerstack.client.internal.string
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.serializer
import okhttp3.Headers

/** How the server counts rows (`Prefer: count=...`). */
public enum class Count(internal val wire: String) {
    /** Exact, but slow on big tables. */
    Exact("exact"),

    /** From the planner. Fast, can be off. */
    Planned("planned"),

    /** Exact for small tables, planned for big ones. */
    Estimated("estimated"),
}

/** Kind of full-text search for [PostgrestQuery.textSearch]. */
public enum class TextSearchType(internal val operator: String) {
    /** `to_tsquery` */
    Fts("fts"),

    /** `plainto_tsquery` */
    Plain("plfts"),

    /** `phraseto_tsquery` */
    Phrase("phfts"),

    /** `websearch_to_tsquery` */
    Websearch("wfts"),
}

/** The answer of a PostgREST call. */
public class PostgrestResponse internal constructor(
    public val status: Int,
    /** The raw body. It is empty for `return=minimal` and for HEAD. */
    public val body: String,
    /** The row count when you asked for one (`count`), else null. */
    public val count: Long?,
    public val headers: Headers,
    @PublishedApi internal val json: Json,
) {
    /** The body as a JSON tree. An empty body gives [JsonNull]. */
    public fun toJson(): JsonElement = if (body.isBlank()) JsonNull else json.parseToJsonElement(body)

    /** The body decoded as [T]. */
    public inline fun <reified T> decode(): T = json.decodeFromString(serializer<T>(), body)
}

/** `from()` and `rpc()` on one schema. Get it from [KilerstackClient.schema]. */
public class PostgrestClient internal constructor(private val tx: Transport, private val schema: String?) {
    /** Start a query on a table or a view. */
    public fun from(table: String): PostgrestTable = PostgrestTable(tx, schema, table)

    /**
     * Call a Postgres function. [params] is a JSON object. With [get] the call is a GET and the params
     * go into the URL (for stable and immutable functions). With [head] the call returns only the count.
     */
    public fun rpc(
        function: String,
        params: JsonElement? = null,
        head: Boolean = false,
        get: Boolean = false,
        count: Count? = null,
    ): PostgrestQuery {
        val method = if (head) "HEAD" else if (get) "GET" else "POST"
        val q = PostgrestQuery(tx, schema, "rpc/$function", method)
        if (count != null) q.prefer["count"] = count.wire
        if (method == "POST") {
            q.body = params ?: JsonObject(emptyMap())
        } else if (params is JsonObject) {
            for ((k, v) in params) q.query += k to rpcParam(v)
        }
        return q
    }

    /** Same as [rpc] with a typed params object. */
    public inline fun <reified P> rpc(function: String, params: P, get: Boolean = false, head: Boolean = false, count: Count? = null): PostgrestQuery =
        rpc(function, bodyEncoder().encodeToJsonElement(serializer<P>(), params), head, get, count)

    @PublishedApi
    internal fun bodyEncoder(): Json = tx.bodyJson

    private fun rpcParam(v: JsonElement): String = when (v) {
        is JsonArray -> v.joinToString(",", "{", "}") { rpcParam(it) }
        is JsonPrimitive -> v.content
        else -> v.toString()
    }
}

/** Starts a query on one table. */
public class PostgrestTable internal constructor(
    private val tx: Transport,
    private val schema: String?,
    private val table: String,
) {
    @PublishedApi
    internal val json: Json get() = tx.bodyJson

    /** Read rows. [columns] can embed other tables, for example `"id, author(name)"`. */
    public fun select(columns: String = "*", head: Boolean = false, count: Count? = null): PostgrestQuery {
        val q = PostgrestQuery(tx, schema, table, if (head) "HEAD" else "GET")
        q.query += "select" to PostgrestQuery.cleanColumns(columns)
        if (count != null) q.prefer["count"] = count.wire
        return q
    }

    /**
     * Insert one object or an array of objects. The answer has no rows until you call
     * [PostgrestQuery.select]. With [defaultToNull] false, a missing key takes the column default.
     *
     * A typed value sends every property that is not `null`, also those with a default value.
     * Give a column that the database fills (an `id`, a timestamp) a `null` default in your class.
     */
    public fun insert(values: JsonElement, count: Count? = null, defaultToNull: Boolean = true): PostgrestQuery {
        val q = PostgrestQuery(tx, schema, table, "POST")
        q.body = values
        if (count != null) q.prefer["count"] = count.wire
        if (!defaultToNull) q.prefer["missing"] = "default"
        addColumns(q, values)
        return q
    }

    public inline fun <reified T> insert(value: T, count: Count? = null, defaultToNull: Boolean = true): PostgrestQuery =
        insert(json.encodeToJsonElement(serializer<T>(), value), count, defaultToNull)

    /**
     * Insert, or update the row that has the same key. [onConflict] names the columns of the unique
     * constraint when it is not the primary key. With [ignoreDuplicates] an existing row stays as it is.
     */
    public fun upsert(
        values: JsonElement,
        onConflict: String? = null,
        ignoreDuplicates: Boolean = false,
        count: Count? = null,
        defaultToNull: Boolean = true,
    ): PostgrestQuery {
        val q = PostgrestQuery(tx, schema, table, "POST")
        q.body = values
        q.prefer["resolution"] = if (ignoreDuplicates) "ignore-duplicates" else "merge-duplicates"
        if (onConflict != null) q.query += "on_conflict" to onConflict
        if (count != null) q.prefer["count"] = count.wire
        if (!defaultToNull) q.prefer["missing"] = "default"
        addColumns(q, values)
        return q
    }

    public inline fun <reified T> upsert(
        value: T,
        onConflict: String? = null,
        ignoreDuplicates: Boolean = false,
        count: Count? = null,
        defaultToNull: Boolean = true,
    ): PostgrestQuery = upsert(json.encodeToJsonElement(serializer<T>(), value), onConflict, ignoreDuplicates, count, defaultToNull)

    /** Update the rows that match the filters you add next. Without a filter the server refuses. */
    public fun update(values: JsonElement, count: Count? = null): PostgrestQuery {
        val q = PostgrestQuery(tx, schema, table, "PATCH")
        q.body = values
        if (count != null) q.prefer["count"] = count.wire
        return q
    }

    public inline fun <reified T> update(value: T, count: Count? = null): PostgrestQuery =
        update(json.encodeToJsonElement(serializer<T>(), value), count)

    /** Delete the rows that match the filters you add next. Without a filter the server refuses. */
    public fun delete(count: Count? = null): PostgrestQuery {
        val q = PostgrestQuery(tx, schema, table, "DELETE")
        if (count != null) q.prefer["count"] = count.wire
        return q
    }

    private fun addColumns(q: PostgrestQuery, values: JsonElement) {
        if (values !is JsonArray) return
        val keys = LinkedHashSet<String>()
        values.forEach { if (it is JsonObject) keys.addAll(it.keys) }
        if (keys.isNotEmpty()) q.query += "columns" to keys.joinToString(",") { "\"$it\"" }
    }
}

/**
 * One request to PostgREST. Add filters and modifiers, then run it with [execute] or a `decode*` function.
 * A query is a mutable builder: build it, run it once.
 */
public class PostgrestQuery internal constructor(
    private val tx: Transport,
    private val schema: String?,
    private val path: String,
    private val method: String,
) {
    internal val query: MutableList<Pair<String, String>> = mutableListOf()
    internal val prefer: MutableMap<String, String> = linkedMapOf()
    internal var body: JsonElement? = null
    private val headers: MutableMap<String, String> = linkedMapOf()
    private var single = false
    private var maybeSingle = false
    private var csv = false

    @PublishedApi
    internal val json: Json get() = tx.json

    // ------------------------------------------------------------------ filters

    public fun filter(column: String, operator: String, value: Any?): PostgrestQuery = apply { query += column to "$operator.${scalar(value)}" }
    public fun eq(column: String, value: Any): PostgrestQuery = filter(column, "eq", value)
    public fun neq(column: String, value: Any): PostgrestQuery = filter(column, "neq", value)
    public fun gt(column: String, value: Any): PostgrestQuery = filter(column, "gt", value)
    public fun gte(column: String, value: Any): PostgrestQuery = filter(column, "gte", value)
    public fun lt(column: String, value: Any): PostgrestQuery = filter(column, "lt", value)
    public fun lte(column: String, value: Any): PostgrestQuery = filter(column, "lte", value)
    public fun like(column: String, pattern: String): PostgrestQuery = filter(column, "like", pattern)
    public fun ilike(column: String, pattern: String): PostgrestQuery = filter(column, "ilike", pattern)
    public fun likeAllOf(column: String, patterns: List<String>): PostgrestQuery = apply { query += column to "like(all).{${patterns.joinToString(",")}}" }
    public fun likeAnyOf(column: String, patterns: List<String>): PostgrestQuery = apply { query += column to "like(any).{${patterns.joinToString(",")}}" }

    /** `column IS value`. Use `null`, `true` or `false`. */
    public fun isFilter(column: String, value: Boolean?): PostgrestQuery = apply { query += column to "is.${value ?: "null"}" }
    public fun isNull(column: String): PostgrestQuery = isFilter(column, null)
    public fun isNotNull(column: String): PostgrestQuery = not(column, "is", "null")

    /** `column IN (values)`. */
    public fun inList(column: String, values: Collection<*>): PostgrestQuery =
        apply { query += column to "in.(${values.joinToString(",") { quoteIfNeeded(scalar(it)) }})" }

    /** Array or JSON column contains [value]. A collection becomes `{a,b}`. A string stays as it is (for ranges). */
    public fun contains(column: String, value: Any): PostgrestQuery = apply { query += column to "cs.${container(value)}" }
    public fun containedBy(column: String, value: Any): PostgrestQuery = apply { query += column to "cd.${container(value)}" }
    public fun overlaps(column: String, value: Any): PostgrestQuery = apply { query += column to "ov.${container(value)}" }
    public fun rangeGt(column: String, range: String): PostgrestQuery = filter(column, "sr", range)
    public fun rangeGte(column: String, range: String): PostgrestQuery = filter(column, "nxl", range)
    public fun rangeLt(column: String, range: String): PostgrestQuery = filter(column, "sl", range)
    public fun rangeLte(column: String, range: String): PostgrestQuery = filter(column, "nxr", range)
    public fun rangeAdjacent(column: String, range: String): PostgrestQuery = filter(column, "adj", range)

    /** Full-text search. [config] is the text search configuration, for example `english`. */
    public fun textSearch(column: String, query: String, config: String? = null, type: TextSearchType = TextSearchType.Fts): PostgrestQuery =
        apply { this.query += column to "${type.operator}${config?.let { "($it)" } ?: ""}.$query" }

    /** `eq` for every entry. */
    public fun match(values: Map<String, Any>): PostgrestQuery = apply { values.forEach { (k, v) -> eq(k, v) } }

    /** Negate an operator: `not("name", "eq", "x")` gives `name=not.eq.x`. */
    public fun not(column: String, operator: String, value: Any?): PostgrestQuery = apply { query += column to "not.$operator.${scalar(value)}" }

    /** `or` of filters in PostgREST syntax, for example `"id.eq.1,name.like.a*"`. */
    public fun or(filters: String, referencedTable: String? = null): PostgrestQuery =
        apply { query += (if (referencedTable != null) "$referencedTable.or" else "or") to "($filters)" }

    public fun and(filters: String, referencedTable: String? = null): PostgrestQuery =
        apply { query += (if (referencedTable != null) "$referencedTable.and" else "and") to "($filters)" }

    // ------------------------------------------------------------------ modifiers

    /** Sort. Call it again to add a second sort key. */
    public fun order(column: String, ascending: Boolean = true, nullsFirst: Boolean? = null, referencedTable: String? = null): PostgrestQuery = apply {
        val key = if (referencedTable != null) "$referencedTable.order" else "order"
        val term = column + "." + (if (ascending) "asc" else "desc") + (nullsFirst?.let { if (it) ".nullsfirst" else ".nullslast" } ?: "")
        val i = query.indexOfFirst { it.first == key }
        if (i >= 0) query[i] = key to (query[i].second + "," + term) else query += key to term
    }

    public fun limit(count: Int, referencedTable: String? = null): PostgrestQuery = apply {
        query += (if (referencedTable != null) "$referencedTable.limit" else "limit") to count.toString()
    }

    /** Rows [from] to [to], both included and counted from 0. */
    public fun range(from: Int, to: Int, referencedTable: String? = null): PostgrestQuery = apply {
        val p = if (referencedTable != null) "$referencedTable." else ""
        query += "${p}offset" to from.toString()
        query += "${p}limit" to (to - from + 1).toString()
    }

    /** Return the rows an insert, update, upsert or delete touched. Also changes the columns of a read. */
    public fun select(columns: String = "*"): PostgrestQuery = apply {
        val i = query.indexOfFirst { it.first == "select" }
        if (i >= 0) query[i] = "select" to cleanColumns(columns) else query += "select" to cleanColumns(columns)
        if (method != "GET" && method != "HEAD") prefer["return"] = "representation"
    }

    /** Count rows in the same call. Read it from [PostgrestResponse.count]. */
    public fun count(count: Count): PostgrestQuery = apply { prefer["count"] = count.wire }

    /** Expect exactly one row. Zero or many rows give a [PostgrestException] with code `PGRST116`. */
    public fun single(): PostgrestQuery = apply { single = true }

    /** Expect zero or one row. [decodeSingleOrNull] returns null for zero rows. Many rows give `PGRST116`. */
    public fun maybeSingle(): PostgrestQuery = apply { maybeSingle = true }

    /** Ask for CSV. The text is in [PostgrestResponse.body]. */
    public fun csv(): PostgrestQuery = apply { csv = true }

    /** Add a header to this request. */
    public fun header(name: String, value: String): PostgrestQuery = apply { headers[name] = value }

    // ------------------------------------------------------------------ run

    /** Send the request. Throws [PostgrestException] for a status outside 200..299. */
    public suspend fun execute(): PostgrestResponse {
        val h = LinkedHashMap<String, String>()
        if (schema != null && schema != "public") h[if (method == "GET" || method == "HEAD") "Accept-Profile" else "Content-Profile"] = schema
        if (prefer.isNotEmpty()) h["Prefer"] = prefer.entries.joinToString(",") { "${it.key}=${it.value}" }
        if (single) h["Accept"] = "application/vnd.pgrst.object+json"
        if (csv) h["Accept"] = "text/csv"
        h.putAll(headers)
        val b = body
        val r = tx.execute(
            method, tx.url("rest/v1/$path", query), h,
            body = b?.let { tx.jsonBody(it) },
            token = TokenMode.Session,
        )
        if (r.status !in 200..299) throw toError(r.status, r.text)
        var text = r.text
        if (maybeSingle && text.isNotBlank()) {
            val arr = tx.json.parseToJsonElement(text) as? JsonArray
            if (arr != null) {
                text = when (arr.size) {
                    0 -> "null"
                    1 -> arr[0].toString()
                    else -> throw PostgrestException(
                        "JSON object requested, multiple (or no) rows returned", 406, "PGRST116",
                        "The result contains ${arr.size} rows", null, text,
                    )
                }
            }
        }
        return PostgrestResponse(r.status, text, parseCount(r.headers["Content-Range"]), r.headers, tx.json)
    }

    /** Run and decode a list of rows. */
    public suspend inline fun <reified T> decodeList(): List<T> = execute().decode<List<T>>()

    /** Run [single] and decode the row. */
    public suspend inline fun <reified T> decodeSingle(): T {
        single()
        return execute().decode<T>()
    }

    /** Run [maybeSingle] and decode the row, or return null. */
    public suspend inline fun <reified T : Any> decodeSingleOrNull(): T? {
        maybeSingle()
        val r = execute()
        return if (r.body.isBlank() || r.body == "null") null else r.decode<T>()
    }

    /** Run and decode the body as [T], whatever its shape (for `rpc` with a scalar result). */
    public suspend inline fun <reified T> decodeAs(): T = execute().decode<T>()

    private fun toError(status: Int, text: String): PostgrestException {
        val o = tx.json.parseObjectOrNull(text)
        val msg = o?.string("message") ?: text.ifBlank { "HTTP $status" }
        return PostgrestException(msg, status, o?.string("code"), o?.string("details"), o?.string("hint"), text)
    }

    private fun parseCount(range: String?): Long? {
        val total = range?.substringAfterLast('/', "") ?: return null
        return total.toLongOrNull()
    }

    internal companion object {
        /** Remove whitespace outside double quotes. PostgREST rejects `id, name`. */
        fun cleanColumns(columns: String): String {
            val sb = StringBuilder()
            var quoted = false
            for (c in columns) {
                if (c == '"') quoted = !quoted
                if (!c.isWhitespace() || quoted) sb.append(c)
            }
            return sb.toString()
        }

        fun scalar(v: Any?): String = when (v) {
            null -> "null"
            is JsonPrimitive -> v.content
            else -> v.toString()
        }

        fun quoteIfNeeded(s: String): String =
            if (s.any { it == ',' || it == '(' || it == ')' || it == '"' || it == '\\' || it.isWhitespace() } || s.isEmpty()) {
                "\"" + s.replace("\\", "\\\\").replace("\"", "\\\"") + "\""
            } else {
                s
            }

        fun container(v: Any): String = when (v) {
            is Collection<*> -> v.joinToString(",", "{", "}") { quoteIfNeeded(scalar(it)) }
            is JsonElement -> v.toString()
            else -> v.toString()
        }
    }
}

