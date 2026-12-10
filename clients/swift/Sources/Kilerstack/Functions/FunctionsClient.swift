import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

/// The body of a function call.
public enum FunctionBody: Sendable {
    case json(JSONValue)
    case text(String)
    case data(Data, contentType: String)

    /// Encode any `Encodable` value as JSON.
    public static func encoded<T: Encodable>(_ value: T) throws -> FunctionBody {
        .json(try JSONDecoder().decode(JSONValue.self, from: try KilerstackJSON.encoder().encode(value)))
    }
}

/// The answer of a function.
public struct FunctionResponse: Sendable {
    public let data: Data
    public let status: Int
    public let headers: [String: String]

    public var contentType: String? { headers["content-type"] }
    public var text: String { String(data: data, encoding: .utf8) ?? "" }

    /// Decode a JSON body.
    public func value<T: Decodable>(_ type: T.Type = T.self) throws -> T {
        do { return try KilerstackJSON.decoder().decode(T.self, from: data) }
        catch { throw KilerstackError.decoding("\(error)") }
    }

    public var json: JSONValue { (try? JSONDecoder().decode(JSONValue.self, from: data)) ?? .null }
}

/// Edge Functions (`/functions/v1`).
public struct FunctionsClient: Sendable {
    let http: HTTPClient

    /// Call a function. A status outside 200-299 throws `FunctionsError`.
    public func invoke(_ name: String, method: HTTPMethod = .post, headers: [String: String] = [:],
                       body: FunctionBody? = nil, timeout: TimeInterval? = nil) async throws -> FunctionResponse {
        var h = headers
        var data: Data?
        switch body {
        case .json(let v):
            data = try JSONEncoder().encode(v)
            if h["Content-Type"] == nil { h["Content-Type"] = "application/json" }
        case .text(let t):
            data = Data(t.utf8)
            if h["Content-Type"] == nil { h["Content-Type"] = "text/plain" }
        case .data(let d, let ct):
            data = d
            if h["Content-Type"] == nil { h["Content-Type"] = ct }
        case nil: break
        }
        // A name may carry a query string, as in supabase-js: `invoke("fn?mode=test")`.
        let parts = name.split(separator: "?", maxSplits: 1, omittingEmptySubsequences: false)
        let path = "/" + URLEncoding.component(String(parts[0]))
        var url = path
        if parts.count == 2 { url += "?" + parts[1] }
        let (out, resp) = try await http.send(method, url, headers: h, body: data, timeout: timeout)
        var all: [String: String] = [:]
        for (k, v) in resp.allHeaderFields { if let k = k as? String, let v = v as? String { all[k.lowercased()] = v } }
        if resp.header("x-relay-error") == "true" {
            throw FunctionsError.relayError(status: resp.statusCode, message: String(data: out.prefix(300), encoding: .utf8) ?? "")
        }
        guard (200..<300).contains(resp.statusCode) else { throw FunctionsError.httpError(status: resp.statusCode, data: out) }
        return FunctionResponse(data: out, status: resp.statusCode, headers: all)
    }

    /// Call a function with an `Encodable` body and decode the JSON answer.
    public func invoke<In: Encodable, Out: Decodable>(_ name: String, body: In, as type: Out.Type = Out.self,
                                                       headers: [String: String] = [:]) async throws -> Out {
        try await invoke(name, headers: headers, body: try .encoded(body)).value(Out.self)
    }
}
