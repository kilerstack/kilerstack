import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

/// How PostgREST counts rows.
public enum CountOption: String, Sendable { case exact, planned, estimated }

/// The text search function: `plfts`, `phfts`, `wfts` or plain `fts`.
public enum TextSearchType: Sendable {
    case plain, phrase, websearch, none
    var op: String {
        switch self {
        case .plain: return "plfts"
        case .phrase: return "phfts"
        case .websearch: return "wfts"
        case .none: return "fts"
        }
    }
}

/// The answer of a request. Decode it with `value()` or read the raw bytes.
public struct PostgrestResponse: Sendable {
    public let data: Data
    public let status: Int
    /// The row count, when you asked for one with `count:`.
    public let count: Int?
    public let headers: [String: String]

    /// Decode the body into a `Decodable` type.
    public func value<T: Decodable>(_ type: T.Type = T.self) throws -> T {
        do { return try KilerstackJSON.decoder().decode(T.self, from: data) }
        catch { throw KilerstackError.decoding("\(error)") }
    }

    /// The body as a `JSONValue`.
    public var json: JSONValue { (try? JSONDecoder().decode(JSONValue.self, from: data)) ?? .null }

    /// The body as text. Use it for `csv()`.
    public var string: String { String(data: data, encoding: .utf8) ?? "" }
}

/// A query on one table or function. Every filter returns a new builder, so you can keep one and reuse it.
public struct PostgrestFilterBuilder: Sendable {
    let http: HTTPClient
    var method: HTTPMethod
    var path: String
    var query: [(String, String)]
    var headers: [String: String]
    var body: Data?
    var prefer: [String]
    var maybeSingleMode = false
    var schema: String?

    // MARK: Filters

    private func add(_ column: String, _ op: String, _ value: String) -> Self {
        var c = self
        c.query.append((column, "\(op).\(value)"))
        return c
    }

    public func eq(_ column: String, _ value: some PostgrestFilterValue) -> Self { add(column, "eq", value.postgrestString) }
    public func neq(_ column: String, _ value: some PostgrestFilterValue) -> Self { add(column, "neq", value.postgrestString) }
    public func gt(_ column: String, _ value: some PostgrestFilterValue) -> Self { add(column, "gt", value.postgrestString) }
    public func gte(_ column: String, _ value: some PostgrestFilterValue) -> Self { add(column, "gte", value.postgrestString) }
    public func lt(_ column: String, _ value: some PostgrestFilterValue) -> Self { add(column, "lt", value.postgrestString) }
    public func lte(_ column: String, _ value: some PostgrestFilterValue) -> Self { add(column, "lte", value.postgrestString) }
    public func like(_ column: String, pattern: String) -> Self { add(column, "like", pattern) }
    public func ilike(_ column: String, pattern: String) -> Self { add(column, "ilike", pattern) }
    public func likeAllOf(_ column: String, patterns: [String]) -> Self { add(column, "like(all)", "{" + patterns.map(Postgrest.listItem).joined(separator: ",") + "}") }
    public func likeAnyOf(_ column: String, patterns: [String]) -> Self { add(column, "like(any)", "{" + patterns.map(Postgrest.listItem).joined(separator: ",") + "}") }
    public func ilikeAllOf(_ column: String, patterns: [String]) -> Self { add(column, "ilike(all)", "{" + patterns.map(Postgrest.listItem).joined(separator: ",") + "}") }
    public func ilikeAnyOf(_ column: String, patterns: [String]) -> Self { add(column, "ilike(any)", "{" + patterns.map(Postgrest.listItem).joined(separator: ",") + "}") }
    public func regexMatch(_ column: String, pattern: String) -> Self { add(column, "match", pattern) }
    public func regexIMatch(_ column: String, pattern: String) -> Self { add(column, "imatch", pattern) }

    /// `is.null`, `is.true` or `is.false`. Pass nil for null.
    public func `is`(_ column: String, _ value: Bool?) -> Self {
        add(column, "is", value.map { $0 ? "true" : "false" } ?? "null")
    }

    public func `in`(_ column: String, _ values: [some PostgrestFilterValue]) -> Self {
        add(column, "in", "(" + values.map { Postgrest.listItem($0.postgrestString) }.joined(separator: ",") + ")")
    }

    /// Array or range contains. For an array column pass the values.
    public func contains(_ column: String, _ values: [some PostgrestFilterValue]) -> Self {
        add(column, "cs", "{" + values.map { Postgrest.listItem($0.postgrestString) }.joined(separator: ",") + "}")
    }
    /// jsonb contains.
    public func contains(_ column: String, json: JSONValue) -> Self { add(column, "cs", json.description) }
    /// Range contains, for example `"[2024-01-01,2024-02-01)"`.
    public func contains(_ column: String, range: String) -> Self { add(column, "cs", range) }

    public func containedBy(_ column: String, _ values: [some PostgrestFilterValue]) -> Self {
        add(column, "cd", "{" + values.map { Postgrest.listItem($0.postgrestString) }.joined(separator: ",") + "}")
    }
    public func containedBy(_ column: String, json: JSONValue) -> Self { add(column, "cd", json.description) }
    public func containedBy(_ column: String, range: String) -> Self { add(column, "cd", range) }

    public func overlaps(_ column: String, _ values: [some PostgrestFilterValue]) -> Self {
        add(column, "ov", "{" + values.map { Postgrest.listItem($0.postgrestString) }.joined(separator: ",") + "}")
    }
    public func overlaps(_ column: String, range: String) -> Self { add(column, "ov", range) }

    public func rangeLt(_ column: String, _ range: String) -> Self { add(column, "sl", range) }
    public func rangeGt(_ column: String, _ range: String) -> Self { add(column, "sr", range) }
    public func rangeGte(_ column: String, _ range: String) -> Self { add(column, "nxl", range) }
    public func rangeLte(_ column: String, _ range: String) -> Self { add(column, "nxr", range) }
    public func rangeAdjacent(_ column: String, _ range: String) -> Self { add(column, "adj", range) }

    public func textSearch(_ column: String, query text: String, config: String? = nil, type: TextSearchType = .none) -> Self {
        add(column, config.map { "\(type.op)(\($0))" } ?? type.op, text)
    }

    /// Negate a filter, for example `.not("name", "is", "null")`. The operator is the PostgREST name.
    public func not(_ column: String, _ op: String, _ value: some PostgrestFilterValue) -> Self {
        add(column, "not." + op, value.postgrestString)
    }

    /// Combine filters with OR. Pass the PostgREST syntax, for example `"age.lt.18,age.gt.65"`.
    public func or(_ filters: String, referencedTable: String? = nil) -> Self {
        var c = self
        c.query.append(((referencedTable.map { $0 + "." } ?? "") + "or", "(\(filters))"))
        return c
    }

    /// The same as several `eq` calls.
    public func match(_ values: [String: some PostgrestFilterValue]) -> Self {
        var c = self
        for (k, v) in values.sorted(by: { $0.key < $1.key }) { c = c.eq(k, v) }
        return c
    }

    /// Any operator by its PostgREST name, for example `.filter("id", "gte", 5)`.
    public func filter(_ column: String, _ op: String, _ value: some PostgrestFilterValue) -> Self {
        add(column, op, value.postgrestString)
    }

    // MARK: Modifiers

    public func order(_ column: String, ascending: Bool = true, nullsFirst: Bool? = nil, referencedTable: String? = nil) -> Self {
        var c = self
        let key = (referencedTable.map { $0 + "." } ?? "") + "order"
        var term = column + "." + (ascending ? "asc" : "desc")
        if let nullsFirst { term += nullsFirst ? ".nullsfirst" : ".nullslast" }
        if let i = c.query.firstIndex(where: { $0.0 == key }) { c.query[i].1 += "," + term } else { c.query.append((key, term)) }
        return c
    }

    public func limit(_ count: Int, referencedTable: String? = nil) -> Self {
        var c = self
        c.query.append(((referencedTable.map { $0 + "." } ?? "") + "limit", String(count)))
        return c
    }

    /// Rows `from` to `to`, both included, counted from 0.
    public func range(from: Int, to: Int, referencedTable: String? = nil) -> Self {
        var c = self
        let p = referencedTable.map { $0 + "." } ?? ""
        c.query.append((p + "offset", String(from)))
        c.query.append((p + "limit", String(to - from + 1)))
        return c
    }

    /// Return the rows the write changed. Use it after `insert`, `update`, `upsert` or `delete`.
    public func select(_ columns: String = "*") -> Self {
        var c = self
        c.query.removeAll { $0.0 == "select" }
        let cols = Self.stripSpaces(columns)
        c.query.append(("select", cols.isEmpty ? "*" : cols))
        c.prefer.removeAll { $0.hasPrefix("return=") }
        c.prefer.append("return=representation")
        return c
    }

    /// Expect exactly one row. Zero or many rows give a `PostgrestError` with the code `PGRST116`.
    public func single() -> Self {
        var c = self
        c.headers["Accept"] = "application/vnd.pgrst.object+json"
        return c
    }

    /// Expect zero or one row. The result is `null` when no row matches.
    public func maybeSingle() -> Self {
        var c = single()
        c.maybeSingleMode = true
        return c
    }

    /// Ask for CSV text. Read it with `response.string`.
    public func csv() -> Self {
        var c = self
        c.headers["Accept"] = "text/csv"
        return c
    }

    /// Ask for a GeoJSON answer.
    public func geojson() -> Self {
        var c = self
        c.headers["Accept"] = "application/geo+json"
        return c
    }

    /// Count rows with the request. The count comes back in `response.count`.
    public func count(_ option: CountOption) -> Self {
        var c = self
        c.prefer.removeAll { $0.hasPrefix("count=") }
        c.prefer.append("count=\(option.rawValue)")
        return c
    }

    static func stripSpaces(_ s: String) -> String {
        var out = ""
        var quoted = false
        for ch in s {
            if ch == "\"" { quoted.toggle() }
            if ch.isWhitespace && !quoted { continue }
            out.append(ch)
        }
        return out
    }

    // MARK: Run

    /// Send the request.
    @discardableResult
    public func execute() async throws -> PostgrestResponse {
        var h = headers
        if !prefer.isEmpty { h["Prefer"] = prefer.joined(separator: ",") }
        if let schema {
            h[(method == .get || method == .head) ? "Accept-Profile" : "Content-Profile"] = schema
        }
        if body != nil { h["Content-Type"] = "application/json" }
        let (data, resp) = try await http.send(method, path, query: query, headers: h, body: body)
        var allHeaders: [String: String] = [:]
        for (k, v) in resp.allHeaderFields { if let k = k as? String, let v = v as? String { allHeaders[k.lowercased()] = v } }
        guard (200..<300).contains(resp.statusCode) else {
            let err = Self.error(from: data, status: resp.statusCode)
            if maybeSingleMode, err.code == "PGRST116", (err.details ?? "").contains("0 rows") {
                return PostgrestResponse(data: Data("null".utf8), status: 200, count: nil, headers: allHeaders)
            }
            throw err
        }
        var count: Int?
        if let range = resp.header("content-range"), let slash = range.lastIndex(of: "/") {
            count = Int(range[range.index(after: slash)...])
        }
        return PostgrestResponse(data: data, status: resp.statusCode, count: count, headers: allHeaders)
    }

    /// Send the request and decode the body. For `maybeSingle()` use an optional type.
    public func execute<T: Decodable>(as type: T.Type) async throws -> T {
        try await execute().value(T.self)
    }

    static func error(from data: Data, status: Int) -> PostgrestError {
        let o = (try? JSONDecoder().decode([String: JSONValue].self, from: data)) ?? [:]
        let message = o["message"]?.stringValue ?? String(data: data.prefix(200), encoding: .utf8) ?? "Request failed"
        return PostgrestError(message: message, details: o["details"]?.stringValue, hint: o["hint"]?.stringValue,
                              code: o["code"]?.stringValue, status: status)
    }
}

/// The entry point for one table. Get it with `client.from("table")`.
public struct PostgrestQueryBuilder: Sendable {
    let http: HTTPClient
    let table: String
    let schema: String?

    private func builder(_ method: HTTPMethod, query: [(String, String)] = [], body: Data? = nil, prefer: [String] = []) -> PostgrestFilterBuilder {
        PostgrestFilterBuilder(http: http, method: method, path: "/\(URLEncoding.component(table))", query: query,
                               headers: ["Accept": "application/json"], body: body, prefer: prefer, schema: schema)
    }

    /// Read rows. `columns` follows the PostgREST syntax, including embedded tables: `"id,name,posts(id,title)"`.
    public func select(_ columns: String = "*", head: Bool = false, count: CountOption? = nil) -> PostgrestFilterBuilder {
        var b = builder(head ? .head : .get, query: [("select", PostgrestFilterBuilder.stripSpaces(columns))])
        if let count { b.prefer.append("count=\(count.rawValue)") }
        return b
    }

    /// Insert one row or many rows. Chain `select()` to get them back.
    public func insert<T: Encodable>(_ values: T, count: CountOption? = nil, defaultToNull: Bool = true) throws -> PostgrestFilterBuilder {
        var prefer = ["return=minimal"]
        if let count { prefer.append("count=\(count.rawValue)") }
        if !defaultToNull { prefer.append("missing=default") }
        return builder(.post, body: try http.json(values), prefer: prefer)
    }

    /// Insert rows, or update them when the `onConflict` columns match.
    public func upsert<T: Encodable>(_ values: T, onConflict: String? = nil, ignoreDuplicates: Bool = false,
                                     count: CountOption? = nil, defaultToNull: Bool = true) throws -> PostgrestFilterBuilder {
        var prefer = ["resolution=\(ignoreDuplicates ? "ignore" : "merge")-duplicates", "return=minimal"]
        if let count { prefer.append("count=\(count.rawValue)") }
        if !defaultToNull { prefer.append("missing=default") }
        var q: [(String, String)] = []
        if let onConflict { q.append(("on_conflict", onConflict)) }
        return builder(.post, query: q, body: try http.json(values), prefer: prefer)
    }

    /// Change rows. Add a filter, or the server refuses the update.
    public func update<T: Encodable>(_ values: T, count: CountOption? = nil) throws -> PostgrestFilterBuilder {
        var prefer = ["return=minimal"]
        if let count { prefer.append("count=\(count.rawValue)") }
        return builder(.patch, body: try http.json(values), prefer: prefer)
    }

    /// Delete rows. Add a filter, or the server refuses the delete.
    public func delete(count: CountOption? = nil) -> PostgrestFilterBuilder {
        var prefer = ["return=minimal"]
        if let count { prefer.append("count=\(count.rawValue)") }
        return builder(.delete, prefer: prefer)
    }
}

/// A view of the REST API of one project. `KilerstackClient` has the same calls for the default schema.
public struct PostgrestClient: Sendable {
    let http: HTTPClient
    let schemaName: String?

    public func from(_ table: String) -> PostgrestQueryBuilder {
        PostgrestQueryBuilder(http: http, table: table, schema: schemaName)
    }

    /// Use another schema, for example `client.schema("private")`.
    public func schema(_ name: String) -> PostgrestClient { PostgrestClient(http: http, schemaName: name) }

    /// Call a database function. With `get: true` the arguments go in the query string.
    public func rpc<T: Encodable>(_ fn: String, params: T, get: Bool = false, head: Bool = false,
                                  count: CountOption? = nil) throws -> PostgrestFilterBuilder {
        try buildRPC(fn, encoded: try http.json(params), get: get, head: head, count: count)
    }

    /// Call a function without arguments.
    public func rpc(_ fn: String, get: Bool = false, head: Bool = false, count: CountOption? = nil) throws -> PostgrestFilterBuilder {
        try buildRPC(fn, encoded: Data("{}".utf8), get: get, head: head, count: count)
    }

    private func buildRPC(_ fn: String, encoded: Data, get: Bool, head: Bool, count: CountOption?) throws -> PostgrestFilterBuilder {
        var prefer: [String] = []
        if let count { prefer.append("count=\(count.rawValue)") }
        let method: HTTPMethod = head ? .head : (get ? .get : .post)
        var query: [(String, String)] = []
        var body: Data?
        if method == .post {
            body = encoded
        } else if let obj = try JSONDecoder().decode(JSONValue.self, from: encoded).objectValue {
            for (k, v) in obj.sorted(by: { $0.key < $1.key }) {
                if case .array(let a) = v {
                    query.append((k, "{" + a.map { Postgrest.listItem($0.postgrestString) }.joined(separator: ",") + "}"))
                } else {
                    query.append((k, v.postgrestString))
                }
            }
        }
        return PostgrestFilterBuilder(http: http, method: method, path: "/rpc/\(URLEncoding.component(fn))", query: query,
                                      headers: ["Accept": "application/json"], body: body, prefer: prefer, schema: schemaName)
    }
}
