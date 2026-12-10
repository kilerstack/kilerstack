import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

/// Sends HTTP requests. Replace it in tests, or to add your own policy.
public protocol HTTPTransport: Sendable {
    /// Send a request. When `bodyFile` is set, stream that file as the body.
    func send(_ request: URLRequest, bodyFile: URL?) async throws -> (Data, HTTPURLResponse)
}

/// The default transport, built on `URLSession`.
public struct URLSessionTransport: HTTPTransport, @unchecked Sendable {
    public let session: URLSession

    /// Without an argument it uses its own session with no URL cache and no cookies.
    /// A cache keyed by URL could give one user the private answer of another user.
    public init(session: URLSession? = nil) {
        if let session {
            self.session = session
        } else {
            let config = URLSessionConfiguration.ephemeral
            config.urlCache = nil
            config.requestCachePolicy = .reloadIgnoringLocalCacheData
            config.httpCookieStorage = nil
            config.httpShouldSetCookies = false
            self.session = URLSession(configuration: config)
        }
    }

    public func send(_ request: URLRequest, bodyFile: URL?) async throws -> (Data, HTTPURLResponse) {
        let data: Data
        let response: URLResponse
        if let bodyFile {
            (data, response) = try await session.upload(for: request, fromFile: bodyFile)
        } else {
            (data, response) = try await session.data(for: request)
        }
        guard let http = response as? HTTPURLResponse else { throw KilerstackError.invalidResponse }
        return (data, http)
    }
}

/// The HTTP verbs the library uses.
public enum HTTPMethod: String, Sendable {
    case get = "GET", post = "POST", put = "PUT", patch = "PATCH", delete = "DELETE", head = "HEAD", options = "OPTIONS"
}

typealias TokenProvider = @Sendable () async -> String?

/// Builds requests for one service of one project.
struct HTTPClient: Sendable {
    let baseURL: String
    let apiKey: String
    let headers: [String: String]
    let transport: any HTTPTransport
    let timeout: TimeInterval
    let token: TokenProvider

    func url(_ path: String, query: [(String, String)] = []) throws -> URL {
        var s = baseURL + path
        if !query.isEmpty { s += (s.contains("?") ? "&" : "?") + URLEncoding.queryString(query) }
        guard let u = URL(string: s) else { throw KilerstackError.invalidURL(s) }
        return u
    }

    func makeRequest(
        _ method: HTTPMethod, _ path: String, query: [(String, String)] = [],
        headers extra: [String: String] = [:], body: Data? = nil, bearer: String? = nil, timeout: TimeInterval? = nil
    ) async throws -> URLRequest {
        var req = URLRequest(url: try url(path, query: query))
        req.httpMethod = method.rawValue
        req.timeoutInterval = timeout ?? self.timeout
        for (k, v) in headers { req.setValue(v, forHTTPHeaderField: k) }
        req.setValue(apiKey, forHTTPHeaderField: "apikey")
        let t: String
        if let bearer { t = bearer } else { t = await token() ?? apiKey }
        req.setValue("Bearer \(t)", forHTTPHeaderField: "Authorization")
        for (k, v) in extra { req.setValue(v, forHTTPHeaderField: k) }
        req.httpBody = body
        return req
    }

    func send(
        _ method: HTTPMethod, _ path: String, query: [(String, String)] = [],
        headers extra: [String: String] = [:], body: Data? = nil, bodyFile: URL? = nil,
        bearer: String? = nil, timeout: TimeInterval? = nil
    ) async throws -> (Data, HTTPURLResponse) {
        let req = try await makeRequest(method, path, query: query, headers: extra, body: bodyFile == nil ? body : nil, bearer: bearer, timeout: timeout)
        try Task.checkCancellation()
        return try await transport.send(req, bodyFile: bodyFile)
    }

    func json<T: Encodable>(_ value: T) throws -> Data { try KilerstackJSON.encoder().encode(value) }
}

extension HTTPURLResponse {
    /// A header value, looked up without regard to case.
    func header(_ name: String) -> String? { value(forHTTPHeaderField: name) }
}
