import Foundation
import XCTest
@testable import Kilerstack

/// A transport that records requests and answers from a closure.
final class MockTransport: HTTPTransport, @unchecked Sendable {
    struct Answer {
        var status: Int = 200
        var body: Data = Data()
        var headers: [String: String] = [:]
        init(_ status: Int = 200, json: String = "", headers: [String: String] = [:]) {
            self.status = status; self.body = Data(json.utf8); self.headers = headers
        }
    }

    private let log = Locked<[URLRequest]>([])
    private let files = Locked<[URL?]>([])
    private let answer = Locked<@Sendable (URLRequest) -> Answer>({ _ in Answer() })

    var handler: @Sendable (URLRequest) -> Answer {
        get { answer.current }
        set { answer.withLock { $0 = newValue } }
    }
    var requests: [URLRequest] { log.current }
    var last: URLRequest { requests.last! }
    var bodyFiles: [URL?] { files.current }

    func send(_ request: URLRequest, bodyFile: URL?) async throws -> (Data, HTTPURLResponse) {
        log.withLock { $0.append(request) }
        files.withLock { $0.append(bodyFile) }
        let a = handler(request)
        let resp = HTTPURLResponse(url: request.url!, statusCode: a.status, httpVersion: "HTTP/1.1", headerFields: a.headers)!
        return (a.body, resp)
    }
}

extension URLRequest {
    var path: String { url!.path }
    var queryItems: [URLQueryItem] { URLComponents(url: url!, resolvingAgainstBaseURL: false)?.queryItems ?? [] }
    func query(_ name: String) -> String? { queryItems.first { $0.name == name }?.value }
    func header(_ name: String) -> String? { value(forHTTPHeaderField: name) }
    var bodyString: String { httpBody.flatMap { String(data: $0, encoding: .utf8) } ?? "" }
    var bodyJSON: JSONValue { httpBody.flatMap { try? JSONDecoder().decode(JSONValue.self, from: $0) } ?? .null }
    var rawQuery: String { url!.query ?? "" }
}

let testKey = "anon-key"
let projectURL = "http://localhost:8000/p/abc123"

func makeClient(_ mock: MockTransport, configure: (inout KilerstackClientOptions) -> Void = { _ in }) throws -> KilerstackClient {
    var o = KilerstackClientOptions()
    o.transport = mock
    o.autoRefreshToken = false
    configure(&o)
    return try KilerstackClient(url: projectURL, key: testKey, options: o)
}

func jwt(exp: Int, extra: String = "") -> String {
    func b64(_ s: String) -> String {
        Data(s.utf8).base64EncodedString().replacingOccurrences(of: "+", with: "-").replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }
    return "\(b64("{\"alg\":\"HS256\",\"typ\":\"JWT\"}")).\(b64("{\"role\":\"authenticated\",\"exp\":\(exp)\(extra)}")).sig"
}

let userJSON = """
{"id":"2d3a9b0e-6f4f-4f5e-9d5e-0f9e3a0b7c11","aud":"authenticated","role":"authenticated","email":"ada@example.com",
 "created_at":"2024-05-01T10:00:00.123456Z","app_metadata":{"provider":"email"},"user_metadata":{"full_name":"Ada"}}
"""

func sessionJSON(access: String, refresh: String = "r1", expiresIn: Int = 3600) -> String {
    let exp = Int(Date().timeIntervalSince1970) + expiresIn
    return "{\"access_token\":\"\(access)\",\"refresh_token\":\"\(refresh)\",\"token_type\":\"bearer\",\"expires_in\":\(expiresIn),\"expires_at\":\(exp),\"user\":\(userJSON)}"
}

/// Wait until a condition holds, or fail.
func eventually(_ message: String = "condition", timeout: TimeInterval = 3, file: StaticString = #filePath, line: UInt = #line,
                _ condition: @Sendable () async -> Bool) async {
    let end = Date().addingTimeInterval(timeout)
    while Date() < end {
        if await condition() { return }
        try? await Task.sleep(nanoseconds: 10_000_000)
    }
    XCTFail("Timed out waiting for \(message)", file: file, line: line)
}

/// Reads a stream in the background and keeps what it gets. An `AsyncStream` has one consumer, and it
/// ends when that consumer stops, so tests read each stream through one collector.
final class Collector<T: Sendable>: @unchecked Sendable {
    private let items = Locked<[T]>([])
    private let readCount = Locked(0)
    private var task: Task<Void, Never>?

    init(_ stream: AsyncStream<T>) {
        task = Task { [items] in
            for await v in stream { items.withLock { $0.append(v) } }
        }
    }

    deinit { task?.cancel() }

    var all: [T] { items.current }

    /// The next element that nobody has read yet, or nil after `timeout` seconds.
    func next(timeout: TimeInterval = 3) async -> T? {
        let end = Date().addingTimeInterval(timeout)
        while Date() < end {
            let value: T? = items.withLock { arr in
                let i = readCount.current
                guard i < arr.count else { return nil }
                readCount.withLock { $0 += 1 }
                return arr[i]
            }
            if let value { return value }
            try? await Task.sleep(nanoseconds: 5_000_000)
        }
        return nil
    }
}
