import Foundation

/// One Realtime channel: broadcast, presence and database changes.
///
/// Ask for the streams you need first, then call `subscribe()`. The server learns what you listen to when you join.
public final class RealtimeChannel: Sendable {
    struct PGBinding {
        var event: PostgresChangeEvent
        var schema: String
        var table: String?
        var filter: String?
        var serverID: Int?
        var continuation: AsyncStream<PostgresChange>.Continuation
    }

    struct State {
        var status: ChannelStatus = .unsubscribed
        var wantsJoin = false
        var joinRef: String?
        var broadcast: [UUID: (event: String, cont: AsyncStream<BroadcastMessage>.Continuation)] = [:]
        var pg: [UUID: PGBinding] = [:]
        var pgOrder: [UUID] = []
        var presenceListeners: [UUID: AsyncStream<PresenceEvent>.Continuation] = [:]
        var statusListeners: [UUID: AsyncStream<ChannelStatus>.Continuation] = [:]
        var presence: [String: [PresenceEntry]] = [:]
        var tracked: JSONValue?
        var usesPresence = false
    }

    public let name: String
    public let options: RealtimeChannelOptions
    let engine: RealtimeEngine
    let state = Locked(State())

    init(name: String, options: RealtimeChannelOptions, engine: RealtimeEngine) {
        self.name = name
        self.options = options
        self.engine = engine
        state.withLock { $0.usesPresence = options.presenceKey != nil }
    }

    var topic: String { "realtime:" + name }
    var status: ChannelStatus { state.current.status }
    var wantsJoin: Bool { state.current.wantsJoin }
    var joinRef: String? { state.current.joinRef }
    var trackedPayload: JSONValue? { state.current.tracked }

    /// The state of this channel now.
    public var currentStatus: ChannelStatus { status }

    // MARK: Listen

    /// Messages that other clients (or the database) send to this channel. Use `"*"` for every event.
    public func broadcasts(event: String = "*") -> AsyncStream<BroadcastMessage> {
        let id = UUID()
        let (stream, cont) = makeAsyncStream(BroadcastMessage.self)
        state.withLock { $0.broadcast[id] = (event, cont) }
        cont.onTermination = { [weak self] _ in self?.state.withLock { _ = $0.broadcast.removeValue(forKey: id) } }
        return stream
    }

    /// Row changes of a table. The table must be in the `supabase_realtime` publication.
    /// `filter` follows PostgREST: `"id=eq.7"`.
    public func postgresChanges(_ event: PostgresChangeEvent = .all, schema: String = "public", table: String? = nil,
                                filter: String? = nil) -> AsyncStream<PostgresChange> {
        let id = UUID()
        let (stream, cont) = makeAsyncStream(PostgresChange.self)
        state.withLock {
            $0.pg[id] = PGBinding(event: event, schema: schema, table: table, filter: filter, serverID: nil, continuation: cont)
            $0.pgOrder.append(id)
        }
        cont.onTermination = { [weak self] _ in
            self?.state.withLock {
                $0.pg.removeValue(forKey: id)
                $0.pgOrder.removeAll { $0 == id }
            }
        }
        return stream
    }

    /// Presence events: `sync`, `join` and `leave`. Asking for this turns presence on for the channel.
    public func presenceChanges() -> AsyncStream<PresenceEvent> {
        let id = UUID()
        let (stream, cont) = makeAsyncStream(PresenceEvent.self)
        state.withLock {
            $0.presenceListeners[id] = cont
            $0.usesPresence = true
        }
        cont.onTermination = { [weak self] _ in self?.state.withLock { _ = $0.presenceListeners.removeValue(forKey: id) } }
        return stream
    }

    /// Changes of the channel state. The first value is the state at the time of the call.
    public var statusChanges: AsyncStream<ChannelStatus> {
        let id = UUID()
        let (stream, cont) = makeAsyncStream(ChannelStatus.self)
        let now = state.withLock { st -> ChannelStatus in
            st.statusListeners[id] = cont
            return st.status
        }
        cont.yield(now)
        cont.onTermination = { [weak self] _ in self?.state.withLock { _ = $0.statusListeners.removeValue(forKey: id) } }
        return stream
    }

    /// Everyone who is present, by key.
    public var presenceState: [String: [PresenceEntry]] { state.current.presence }

    // MARK: Actions

    /// Join the channel. This returns when the server accepts it. It throws when the server refuses or does not answer.
    public func subscribe() async throws {
        state.withLock { $0.wantsJoin = true }
        do { try await engine.join(self) }
        catch {
            state.withLock { $0.wantsJoin = false }
            throw error
        }
    }

    /// Leave the channel. Your listeners stay, so you can subscribe again.
    public func unsubscribe() async {
        state.withLock { $0.wantsJoin = false }
        await engine.leave(self)
    }

    /// Send a message to everyone on the channel. With `acknowledge` the call waits for the server.
    public func send(event: String, payload: JSONValue = .object([:])) async throws {
        try await engine.sendBroadcast(self, event: event, payload: payload, acknowledge: options.broadcast.acknowledge)
    }

    /// Send an `Encodable` payload.
    public func send<T: Encodable>(event: String, payload: T) async throws {
        let v = try JSONDecoder().decode(JSONValue.self, from: try KilerstackJSON.encoder().encode(payload))
        try await send(event: event, payload: v)
    }

    /// Say that you are present, with some state. Call it again to change the state.
    public func track(_ payload: JSONValue) async throws {
        state.withLock { $0.tracked = payload }
        try await engine.track(self, payload)
    }

    public func track<T: Encodable>(_ payload: T) async throws {
        try await track(try JSONDecoder().decode(JSONValue.self, from: try KilerstackJSON.encoder().encode(payload)))
    }

    /// Say that you left, but stay on the channel.
    public func untrack() async throws {
        state.withLock { $0.tracked = nil }
        try await engine.untrack(self)
    }

    // MARK: Engine hooks

    func setStatus(_ s: ChannelStatus) {
        let ls = state.withLock { st -> [AsyncStream<ChannelStatus>.Continuation] in
            guard st.status != s else { return [] }
            st.status = s
            return Array(st.statusListeners.values)
        }
        for l in ls { l.yield(s) }
    }

    func setJoinRef(_ r: String) { state.withLock { $0.joinRef = r } }

    func joinPayload(accessToken: String) -> JSONValue {
        let (pg, presence) = state.withLock { st -> ([JSONValue], Bool) in
            let list: [JSONValue] = st.pgOrder.compactMap { id in
                guard let b = st.pg[id] else { return nil }
                var o: [String: JSONValue] = ["event": .string(b.event.rawValue), "schema": .string(b.schema)]
                if let t = b.table { o["table"] = .string(t) }
                if let f = b.filter { o["filter"] = .string(f) }
                return .object(o)
            }
            return (list, st.usesPresence)
        }
        return .object([
            "config": .object([
                "broadcast": .object(["ack": .bool(options.broadcast.acknowledge), "self": .bool(options.broadcast.receiveOwn)]),
                "presence": .object(["key": .string(options.presenceKey ?? ""), "enabled": .bool(presence)]),
                "postgres_changes": .array(pg),
                "private": .bool(options.isPrivate),
            ]),
            "access_token": .string(accessToken),
        ])
    }

    /// Match the ids the server gave to the bindings we sent, in the same order.
    func applyJoinReply(_ response: JSONValue) {
        guard let list = response["postgres_changes"]?.arrayValue else { return }
        state.withLock { st in
            for (i, id) in st.pgOrder.enumerated() where i < list.count {
                st.pg[id]?.serverID = list[i]["id"]?.intValue
            }
        }
    }

    func handle(event: String, payload: JSONValue) {
        switch event {
        case "broadcast":
            guard let name = payload["event"]?.stringValue else { return }
            let msg = BroadcastMessage(event: name, payload: payload["payload"] ?? .null)
            let targets = state.withLock { st in st.broadcast.values.filter { $0.event == "*" || $0.event == name }.map(\.cont) }
            for t in targets { t.yield(msg) }
        case "presence_state":
            applyPresenceState(payload)
        case "presence_diff":
            applyPresenceDiff(payload)
        case "postgres_changes":
            applyChange(payload)
        default:
            break
        }
    }

    private func applyChange(_ payload: JSONValue) {
        guard let data = payload["data"], let ids = payload["ids"]?.arrayValue?.compactMap(\.intValue),
              let typeName = data["type"]?.stringValue, let type = PostgresChangeEvent(rawValue: typeName) else { return }
        let columns = (data["columns"]?.arrayValue ?? []).compactMap { c -> PostgresChange.Column? in
            guard let n = c["name"]?.stringValue else { return nil }
            return PostgresChange.Column(name: n, type: c["type"]?.stringValue ?? "")
        }
        let change = PostgresChange(
            type: type, schema: data["schema"]?.stringValue ?? "", table: data["table"]?.stringValue ?? "",
            commitTimestamp: data["commit_timestamp"]?.stringValue, columns: columns,
            record: data["record"]?.objectValue ?? [:], oldRecord: data["old_record"]?.objectValue ?? [:])
        let targets = state.withLock { st in st.pg.values.filter { b in b.serverID.map(ids.contains) ?? false }.map(\.continuation) }
        for t in targets { t.yield(change) }
    }

    // MARK: Presence

    private static func entries(_ v: JSONValue?) -> [PresenceEntry] {
        (v?["metas"]?.arrayValue ?? []).map { meta in
            var o = meta.objectValue ?? [:]
            let ref = o.removeValue(forKey: "phx_ref")?.stringValue ?? ""
            o.removeValue(forKey: "phx_ref_prev")
            return PresenceEntry(presenceRef: ref, state: .object(o))
        }
    }

    private func applyPresenceState(_ payload: JSONValue) {
        var next: [String: [PresenceEntry]] = [:]
        for (k, v) in payload.objectValue ?? [:] { next[k] = Self.entries(v) }
        var events: [PresenceEvent] = []
        let listeners = state.withLock { st -> [AsyncStream<PresenceEvent>.Continuation] in
            let old = st.presence
            for (k, entries) in next {
                let oldRefs = Set((old[k] ?? []).map(\.presenceRef))
                let joined = entries.filter { !oldRefs.contains($0.presenceRef) }
                if !joined.isEmpty { events.append(.join(key: k, current: old[k] ?? [], new: joined)) }
            }
            for (k, entries) in old {
                let newRefs = Set((next[k] ?? []).map(\.presenceRef))
                let left = entries.filter { !newRefs.contains($0.presenceRef) }
                if !left.isEmpty { events.append(.leave(key: k, current: next[k] ?? [], left: left)) }
            }
            st.presence = next
            return Array(st.presenceListeners.values)
        }
        events.append(.sync)
        for l in listeners { for e in events { l.yield(e) } }
    }

    private func applyPresenceDiff(_ payload: JSONValue) {
        var events: [PresenceEvent] = []
        let listeners = state.withLock { st -> [AsyncStream<PresenceEvent>.Continuation] in
            for (k, v) in payload["joins"]?.objectValue ?? [:] {
                let new = Self.entries(v)
                let refs = Set(new.map(\.presenceRef))
                var cur = st.presence[k] ?? []
                // A join can replace an entry that has the same ref.
                cur.removeAll { refs.contains($0.presenceRef) }
                let before = cur
                cur.append(contentsOf: new)
                st.presence[k] = cur
                events.append(.join(key: k, current: before, new: new))
            }
            for (k, v) in payload["leaves"]?.objectValue ?? [:] {
                let left = Self.entries(v)
                let refs = Set(left.map(\.presenceRef))
                var cur = st.presence[k] ?? []
                cur.removeAll { refs.contains($0.presenceRef) }
                if cur.isEmpty { st.presence.removeValue(forKey: k) } else { st.presence[k] = cur }
                events.append(.leave(key: k, current: cur, left: left))
            }
            return Array(st.presenceListeners.values)
        }
        events.append(.sync)
        for l in listeners { for e in events { l.yield(e) } }
    }
}
