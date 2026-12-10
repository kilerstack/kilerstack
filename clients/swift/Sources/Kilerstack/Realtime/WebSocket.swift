import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

/// One open WebSocket.
public protocol WebSocketConnection: Sendable {
    func send(_ text: String) async throws
    /// Wait for the next text message. Throw when the socket closes.
    func receive() async throws -> String
    func close()
}

/// Opens WebSockets.
public protocol WebSocketConnector: Sendable {
    func connect(_ url: URL) async throws -> any WebSocketConnection
}

/// The default connector, built on `URLSessionWebSocketTask`.
public struct URLSessionWebSocketConnector: WebSocketConnector, @unchecked Sendable {
    let session: URLSession
    public init(session: URLSession? = nil) { self.session = session ?? URLSession(configuration: .ephemeral) }

    public func connect(_ url: URL) async throws -> any WebSocketConnection {
        let task = session.webSocketTask(with: url)
        task.resume()
        // A ping answers only after the handshake. It proves that the socket is open.
        try await withCheckedThrowingContinuation { (cont: CheckedContinuation<Void, Error>) in
            task.sendPing { error in
                if let error { cont.resume(throwing: error) } else { cont.resume() }
            }
        }
        return URLSessionWebSocketConnection(task: task)
    }
}

final class URLSessionWebSocketConnection: WebSocketConnection, @unchecked Sendable {
    let task: URLSessionWebSocketTask
    init(task: URLSessionWebSocketTask) { self.task = task }

    func send(_ text: String) async throws { try await task.send(.string(text)) }

    func receive() async throws -> String {
        switch try await task.receive() {
        case .string(let s): return s
        case .data(let d): return String(decoding: d, as: UTF8.self)
        @unknown default: return ""
        }
    }

    func close() { task.cancel(with: .normalClosure, reason: nil) }
}
