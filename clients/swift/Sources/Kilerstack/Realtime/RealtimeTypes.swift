import Foundation

public struct RealtimeOptions: Sendable {
    /// Seconds between heartbeats.
    public var heartbeatInterval: TimeInterval = 25
    /// Seconds to wait for a reply to a join or a request.
    public var timeout: TimeInterval = 10
    /// Seconds to wait before each reconnect try. The last value repeats.
    public var reconnectDelays: [TimeInterval] = [1, 2, 5, 10]
    /// Replace the WebSocket, for example in tests.
    public var connector: (any WebSocketConnector)?
    public init() {}
}

public struct BroadcastOptions: Sendable, Equatable {
    /// Wait for the server to confirm each message sent with `send`.
    public var acknowledge: Bool
    /// Receive the messages you send yourself.
    public var receiveOwn: Bool
    public init(acknowledge: Bool = false, receiveOwn: Bool = false) {
        self.acknowledge = acknowledge; self.receiveOwn = receiveOwn
    }
}

public struct RealtimeChannelOptions: Sendable, Equatable {
    public var broadcast: BroadcastOptions
    /// Turn presence on with this key. An empty string lets the server pick a key.
    public var presenceKey: String?
    /// A private channel needs a policy on `realtime.messages`.
    public var isPrivate: Bool
    public init(broadcast: BroadcastOptions = BroadcastOptions(), presenceKey: String? = nil, isPrivate: Bool = false) {
        self.broadcast = broadcast; self.presenceKey = presenceKey; self.isPrivate = isPrivate
    }
}

public enum ChannelStatus: Sendable, Equatable {
    case unsubscribed
    case subscribing
    case subscribed
    case closed
    case failed(String)
}

public struct BroadcastMessage: Sendable, Equatable {
    public var event: String
    public var payload: JSONValue

    /// Decode the payload into your own type.
    public func decode<T: Decodable>(_ type: T.Type = T.self) throws -> T { try payload.decode(T.self) }
}

public struct PresenceEntry: Sendable, Equatable {
    /// The id the server gave this entry.
    public var presenceRef: String
    /// What the client sent with `track`.
    public var state: JSONValue

    public func decode<T: Decodable>(_ type: T.Type = T.self) throws -> T { try state.decode(T.self) }
}

public enum PresenceEvent: Sendable, Equatable {
    /// The full state changed. Read it with `channel.presenceState`.
    case sync
    case join(key: String, current: [PresenceEntry], new: [PresenceEntry])
    case leave(key: String, current: [PresenceEntry], left: [PresenceEntry])
}

public enum PostgresChangeEvent: String, Sendable {
    case all = "*", insert = "INSERT", update = "UPDATE", delete = "DELETE"
}

public struct PostgresChange: Sendable, Equatable {
    public struct Column: Sendable, Equatable { public var name: String; public var type: String }

    public var type: PostgresChangeEvent
    public var schema: String
    public var table: String
    public var commitTimestamp: String?
    public var columns: [Column]
    /// The new row, for INSERT and UPDATE.
    public var record: [String: JSONValue]
    /// The old row, for UPDATE and DELETE. By default it holds the key columns only.
    public var oldRecord: [String: JSONValue]

    public func decodeRecord<T: Decodable>(_ type: T.Type = T.self) throws -> T { try JSONValue.object(record).decode(T.self) }
    public func decodeOldRecord<T: Decodable>(_ type: T.Type = T.self) throws -> T { try JSONValue.object(oldRecord).decode(T.self) }
}
