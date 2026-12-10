import Foundation

struct RealtimeFrame: Codable, Sendable {
    var topic: String
    var event: String
    var payload: JSONValue
    var ref: String?
    var joinRef: String?

    enum CodingKeys: String, CodingKey { case topic, event, payload, ref, joinRef = "join_ref" }

    init(topic: String, event: String, payload: JSONValue, ref: String?, joinRef: String?) {
        self.topic = topic; self.event = event; self.payload = payload; self.ref = ref; self.joinRef = joinRef
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        topic = try c.decode(String.self, forKey: .topic)
        event = try c.decode(String.self, forKey: .event)
        payload = (try? c.decode(JSONValue.self, forKey: .payload)) ?? .null
        ref = Self.string(try? c.decode(JSONValue.self, forKey: .ref))
        joinRef = Self.string(try? c.decode(JSONValue.self, forKey: .joinRef))
    }

    private static func string(_ v: JSONValue?) -> String? {
        switch v {
        case .string(let s): return s
        case .int(let i): return String(i)
        default: return nil
        }
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(topic, forKey: .topic)
        try c.encode(event, forKey: .event)
        try c.encode(payload, forKey: .payload)
        if let ref { try c.encode(ref, forKey: .ref) } else { try c.encodeNil(forKey: .ref) }
        if let joinRef { try c.encode(joinRef, forKey: .joinRef) } else { try c.encodeNil(forKey: .joinRef) }
    }
}

/// The Phoenix channel protocol (JSON, version 1.0.0) over one WebSocket.
actor RealtimeEngine {
    struct Reply: Sendable {
        var status: String
        var response: JSONValue
        var reason: String { response["reason"]?.stringValue ?? response["reason"]?.description ?? "error" }
    }

    let socketURL: String
    let apiKey: String
    let options: RealtimeOptions
    let connector: any WebSocketConnector
    let tokenProvider: TokenProvider

    private var conn: (any WebSocketConnection)?
    private var connectionID = 0
    private var connecting: Task<Void, Error>?
    private var refCounter = 0
    private var pending: [String: CheckedContinuation<Reply, Error>] = [:]
    private var channels: [String: RealtimeChannel] = [:]
    private var tokenOverride: String?
    private var heartbeatPending: String?
    private var readTask: Task<Void, Never>?
    private var heartbeatTask: Task<Void, Never>?
    private var reconnectTask: Task<Void, Never>?
    private var intentionalClose = false

    init(socketURL: String, apiKey: String, options: RealtimeOptions, connector: any WebSocketConnector, tokenProvider: @escaping TokenProvider) {
        self.socketURL = socketURL
        self.apiKey = apiKey
        self.options = options
        self.connector = connector
        self.tokenProvider = tokenProvider
    }

    var isConnected: Bool { conn != nil }
    var activeChannels: [RealtimeChannel] { Array(channels.values) }

    private func nextRef() -> String {
        refCounter += 1
        return String(refCounter)
    }

    // MARK: Connection

    func ensureConnected() async throws {
        if conn != nil { return }
        if let connecting { return try await connecting.value }
        guard let url = URL(string: socketURL) else { throw KilerstackError.invalidURL(socketURL) }
        let task = Task<Void, Error> { [connector] in
            let c = try await connector.connect(url)
            self.opened(c)
        }
        connecting = task
        do {
            try await task.value
            connecting = nil
        } catch {
            connecting = nil
            throw error
        }
    }

    private func opened(_ c: any WebSocketConnection) {
        conn = c
        intentionalClose = false
        connectionID += 1
        let id = connectionID
        readTask = Task { await self.readLoop(c, id) }
        heartbeatTask = Task { await self.heartbeatLoop(id) }
    }

    private func readLoop(_ c: any WebSocketConnection, _ id: Int) async {
        while !Task.isCancelled {
            do {
                let text = try await c.receive()
                handle(text)
            } catch {
                connectionLost(id)
                return
            }
        }
    }

    private func heartbeatLoop(_ id: Int) async {
        while !Task.isCancelled {
            try? await Task.sleep(nanoseconds: UInt64(options.heartbeatInterval * 1_000_000_000))
            guard !Task.isCancelled, id == connectionID else { return }
            if heartbeatPending != nil {
                // The last heartbeat got no answer: the connection is dead.
                conn?.close()
                connectionLost(id)
                return
            }
            let ref = nextRef()
            heartbeatPending = ref
            await transmit(RealtimeFrame(topic: "phoenix", event: "heartbeat", payload: .object([:]), ref: ref, joinRef: nil))
        }
    }

    private func connectionLost(_ id: Int) {
        guard id == connectionID, conn != nil else { return }
        conn = nil
        readTask?.cancel(); heartbeatTask?.cancel()
        heartbeatPending = nil
        let waiting = pending
        pending = [:]
        for (_, cont) in waiting { cont.resume(throwing: RealtimeError.notConnected) }
        if intentionalClose { return }
        for ch in channels.values where ch.wantsJoin { ch.setStatus(.subscribing) }
        startReconnect()
    }

    private func startReconnect() {
        reconnectTask?.cancel()
        reconnectTask = Task {
            var attempt = 0
            while !Task.isCancelled, !self.intentionalClose {
                let delays = options.reconnectDelays.isEmpty ? [1] : options.reconnectDelays
                let delay = delays[min(attempt, delays.count - 1)]
                try? await Task.sleep(nanoseconds: UInt64(delay * 1_000_000_000))
                guard !Task.isCancelled, !self.intentionalClose else { return }
                do {
                    try await self.ensureConnected()
                    for ch in self.channels.values where ch.wantsJoin { try? await self.join(ch) }
                    return
                } catch {
                    attempt += 1
                }
            }
        }
    }

    func disconnect() {
        intentionalClose = true
        reconnectTask?.cancel(); readTask?.cancel(); heartbeatTask?.cancel()
        let c = conn
        conn = nil
        connectionID += 1
        heartbeatPending = nil
        let waiting = pending
        pending = [:]
        for (_, cont) in waiting { cont.resume(throwing: RealtimeError.closed) }
        c?.close()
    }

    // MARK: Channels

    func setAuth(_ token: String?) async {
        tokenOverride = token
        let t = await currentToken()
        for ch in channels.values where ch.status == .subscribed {
            await transmit(RealtimeFrame(topic: ch.topic, event: "access_token", payload: .object(["access_token": .string(t)]),
                                         ref: nextRef(), joinRef: ch.joinRef))
        }
    }

    private func currentToken() async -> String {
        if let tokenOverride { return tokenOverride }
        return await tokenProvider() ?? apiKey
    }

    func join(_ ch: RealtimeChannel) async throws {
        try await ensureConnected()
        channels[ch.topic] = ch
        ch.setStatus(.subscribing)
        let joinRef = nextRef()
        ch.setJoinRef(joinRef)
        let token = await currentToken()
        let reply: Reply
        do {
            reply = try await request(ch.topic, "phx_join", ch.joinPayload(accessToken: token), ref: joinRef, joinRef: joinRef, timeout: options.timeout)
        } catch {
            ch.setStatus(.failed("\(error)"))
            throw error
        }
        guard reply.status == "ok" else {
            ch.setStatus(.failed(reply.reason))
            throw RealtimeError.joinFailed(reply.reason)
        }
        ch.applyJoinReply(reply.response)
        ch.setStatus(.subscribed)
        if let tracked = ch.trackedPayload { _ = try? await track(ch, tracked) }
    }

    func leave(_ ch: RealtimeChannel) async {
        if conn != nil, ch.status != .unsubscribed {
            _ = try? await request(ch.topic, "phx_leave", .object([:]), ref: nextRef(), joinRef: ch.joinRef, timeout: 3)
        }
        channels.removeValue(forKey: ch.topic)
        ch.setStatus(.unsubscribed)
        if channels.isEmpty { disconnect() }
    }

    func forget(_ ch: RealtimeChannel) { channels.removeValue(forKey: ch.topic) }

    func sendBroadcast(_ ch: RealtimeChannel, event: String, payload: JSONValue, acknowledge: Bool) async throws {
        guard conn != nil else { throw RealtimeError.notConnected }
        guard ch.status == .subscribed else { throw RealtimeError.notSubscribed }
        let body: JSONValue = .object(["type": "broadcast", "event": .string(event), "payload": payload])
        if acknowledge {
            let reply = try await request(ch.topic, "broadcast", body, ref: nextRef(), joinRef: ch.joinRef, timeout: options.timeout)
            guard reply.status == "ok" else { throw RealtimeError.rejected(reply.reason) }
        } else {
            await transmit(RealtimeFrame(topic: ch.topic, event: "broadcast", payload: body, ref: nextRef(), joinRef: ch.joinRef))
        }
    }

    func track(_ ch: RealtimeChannel, _ payload: JSONValue) async throws {
        guard conn != nil else { throw RealtimeError.notConnected }
        guard ch.status == .subscribed else { throw RealtimeError.notSubscribed }
        let body: JSONValue = .object(["type": "presence", "event": "track", "payload": payload])
        let reply = try await request(ch.topic, "presence", body, ref: nextRef(), joinRef: ch.joinRef, timeout: options.timeout)
        guard reply.status == "ok" else { throw RealtimeError.rejected(reply.reason) }
    }

    func untrack(_ ch: RealtimeChannel) async throws {
        guard conn != nil else { throw RealtimeError.notConnected }
        guard ch.status == .subscribed else { throw RealtimeError.notSubscribed }
        let reply = try await request(ch.topic, "presence", .object(["type": "presence", "event": "untrack"]),
                                      ref: nextRef(), joinRef: ch.joinRef, timeout: options.timeout)
        guard reply.status == "ok" else { throw RealtimeError.rejected(reply.reason) }
    }

    // MARK: Wire

    private func request(_ topic: String, _ event: String, _ payload: JSONValue, ref: String, joinRef: String?, timeout: TimeInterval) async throws -> Reply {
        guard conn != nil else { throw RealtimeError.notConnected }
        let frame = RealtimeFrame(topic: topic, event: event, payload: payload, ref: ref, joinRef: joinRef)
        return try await withCheckedThrowingContinuation { (cont: CheckedContinuation<Reply, Error>) in
            pending[ref] = cont
            Task {
                await self.transmit(frame, failing: ref)
            }
            Task {
                try? await Task.sleep(nanoseconds: UInt64(timeout * 1_000_000_000))
                self.expire(ref)
            }
        }
    }

    private func expire(_ ref: String) {
        pending.removeValue(forKey: ref)?.resume(throwing: RealtimeError.timeout)
    }

    private func transmit(_ frame: RealtimeFrame, failing ref: String? = nil) async {
        guard let c = conn else {
            if let ref { pending.removeValue(forKey: ref)?.resume(throwing: RealtimeError.notConnected) }
            return
        }
        let id = connectionID
        do {
            let data = try JSONEncoder().encode(frame)
            try await c.send(String(decoding: data, as: UTF8.self))
        } catch {
            if let ref { pending.removeValue(forKey: ref)?.resume(throwing: error) }
            connectionLost(id)
        }
    }

    private func handle(_ text: String) {
        guard let frame = try? JSONDecoder().decode(RealtimeFrame.self, from: Data(text.utf8)) else { return }
        switch frame.event {
        case "phx_reply":
            if frame.topic == "phoenix" {
                if frame.ref == heartbeatPending { heartbeatPending = nil }
                return
            }
            guard let ref = frame.ref, let cont = pending.removeValue(forKey: ref) else { return }
            cont.resume(returning: Reply(status: frame.payload["status"]?.stringValue ?? "error", response: frame.payload["response"] ?? .null))
        case "phx_close":
            if let ch = channels[frame.topic], ch.status != .unsubscribed { ch.setStatus(.closed) }
        case "phx_error":
            if let ch = channels[frame.topic] {
                ch.setStatus(.failed("The server reported an error on the channel"))
                Task { await self.rejoin(ch) }
            }
        default:
            channels[frame.topic]?.handle(event: frame.event, payload: frame.payload)
        }
    }

    private func rejoin(_ ch: RealtimeChannel) async {
        try? await Task.sleep(nanoseconds: 1_000_000_000)
        guard channels[ch.topic] === ch, ch.wantsJoin, conn != nil else { return }
        try? await join(ch)
    }
}
