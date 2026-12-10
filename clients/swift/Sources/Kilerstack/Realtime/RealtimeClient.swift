import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

/// Realtime for one project (`/realtime/v1`).
public final class RealtimeClient: Sendable {
    let engine: RealtimeEngine
    let http: HTTPClient

    init(baseURL: String, apiKey: String, options: RealtimeOptions, http: HTTPClient, tokenProvider: @escaping TokenProvider) {
        let ws = baseURL.replacingOccurrences(of: "https://", with: "wss://", options: [.anchored])
            .replacingOccurrences(of: "http://", with: "ws://", options: [.anchored])
        let url = "\(ws)/realtime/v1/websocket?apikey=\(URLEncoding.query(apiKey))&vsn=1.0.0"
        self.engine = RealtimeEngine(socketURL: url, apiKey: apiKey, options: options,
                                     connector: options.connector ?? URLSessionWebSocketConnector(), tokenProvider: tokenProvider)
        self.http = http
    }

    /// Make a channel. Add your streams, then call `subscribe()`.
    public func channel(_ name: String, options: RealtimeChannelOptions = RealtimeChannelOptions()) -> RealtimeChannel {
        RealtimeChannel(name: name, options: options, engine: engine)
    }

    /// Give the socket a token. Pass nil to go back to the session token, or the key.
    public func setAuth(_ token: String?) async { await engine.setAuth(token) }

    /// Leave a channel and forget it.
    public func removeChannel(_ channel: RealtimeChannel) async { await channel.unsubscribe() }

    /// Leave every channel and close the socket.
    public func removeAllChannels() async {
        for ch in await engine.activeChannels { await ch.unsubscribe() }
        await engine.disconnect()
    }

    /// Close the socket. Channels stay known, so `subscribe()` on them connects again.
    public func disconnect() async { await engine.disconnect() }

    public var isConnected: Bool { get async { await engine.isConnected } }

    /// Send a broadcast message with one HTTP request. You do not need a socket for it.
    public func broadcastOverHTTP(topic: String, event: String, payload: JSONValue, isPrivate: Bool = false) async throws {
        let msg: JSONValue = .object(["topic": .string(topic), "event": .string(event), "payload": payload, "private": .bool(isPrivate)])
        let body = try JSONEncoder().encode(JSONValue.object(["messages": .array([msg])]))
        let (data, resp) = try await http.send(.post, "/api/broadcast", headers: ["Content-Type": "application/json"], body: body)
        guard (200..<300).contains(resp.statusCode) else {
            throw RealtimeError.rejected(String(data: data.prefix(200), encoding: .utf8) ?? "HTTP \(resp.statusCode)")
        }
    }
}
