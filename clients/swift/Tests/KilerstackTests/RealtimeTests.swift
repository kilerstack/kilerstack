import XCTest
@testable import Kilerstack

/// A scripted Realtime server on the other end of a fake socket.
final class FakeSocket: WebSocketConnection, @unchecked Sendable {
    private let incoming: AsyncThrowingStream<String, Error>
    private let push: AsyncThrowingStream<String, Error>.Continuation
    private let sentFrames = Locked<[JSONValue]>([])
    /// Called for each frame the client sends. Use `reply` to answer.
    var onFrame: (@Sendable (JSONValue, FakeSocket) -> Void)?
    private var iterator: AsyncThrowingStream<String, Error>.AsyncIterator

    init() {
        var c: AsyncThrowingStream<String, Error>.Continuation!
        incoming = AsyncThrowingStream { c = $0 }
        push = c
        iterator = incoming.makeAsyncIterator()
    }

    var frames: [JSONValue] { sentFrames.current }

    func send(_ text: String) async throws {
        let v = try JSONDecoder().decode(JSONValue.self, from: Data(text.utf8))
        sentFrames.withLock { $0.append(v) }
        onFrame?(v, self)
    }

    func receive() async throws -> String {
        guard let next = try await iterator.next() else { throw URLError(.networkConnectionLost) }
        return next
    }

    func close() { push.finish(throwing: URLError(.networkConnectionLost)) }

    /// Make the connection break.
    func drop() { push.finish(throwing: URLError(.networkConnectionLost)) }

    func emit(_ topic: String, _ event: String, _ payload: JSONValue, ref: String? = nil, joinRef: String? = nil) {
        var o: [String: JSONValue] = ["topic": .string(topic), "event": .string(event), "payload": payload]
        o["ref"] = ref.map { .string($0) } ?? .null
        o["join_ref"] = joinRef.map { .string($0) } ?? .null
        push.yield(JSONValue.object(o).description)
    }

    func reply(to frame: JSONValue, status: String = "ok", response: JSONValue = .object([:])) {
        emit(frame["topic"]?.stringValue ?? "", "phx_reply", ["status": .string(status), "response": response],
             ref: frame["ref"]?.stringValue, joinRef: frame["join_ref"]?.stringValue)
    }
}

final class FakeConnector: WebSocketConnector, @unchecked Sendable {
    private let sockets = Locked<[FakeSocket]>([])
    private let urls = Locked<[URL]>([])
    var failNext = Locked(0)
    /// Set before `connect`: how new sockets behave.
    var script: @Sendable (JSONValue, FakeSocket) -> Void = { frame, socket in
        // The default server: accept every join and presence/broadcast push, answer heartbeats.
        socket.reply(to: frame)
    }

    var all: [FakeSocket] { sockets.current }
    var connectedURLs: [URL] { urls.current }

    func connect(_ url: URL) async throws -> any WebSocketConnection {
        let fail = failNext.withLock { n -> Bool in if n > 0 { n -= 1; return true } else { return false } }
        if fail { throw URLError(.cannotConnectToHost) }
        let s = FakeSocket()
        let script = self.script
        s.onFrame = { frame, socket in script(frame, socket) }
        sockets.withLock { $0.append(s) }
        urls.withLock { $0.append(url) }
        return s
    }
}

final class RealtimeTests: XCTestCase {
    func makeRealtime(_ connector: FakeConnector, heartbeat: TimeInterval = 25, timeout: TimeInterval = 2) throws -> KilerstackClient {
        let mock = MockTransport()
        mock.handler = { _ in .init(202) }
        return try makeClient(mock) {
            $0.realtime.connector = connector
            $0.realtime.heartbeatInterval = heartbeat
            $0.realtime.timeout = timeout
            $0.realtime.reconnectDelays = [0.05]
        }
    }

    func testSocketURLAndJoinFrame() async throws {
        let connector = FakeConnector()
        let c = try makeRealtime(connector)
        let ch = c.realtime.channel("room:1", options: RealtimeChannelOptions(broadcast: BroadcastOptions(acknowledge: true, receiveOwn: true),
                                                                              presenceKey: "u1", isPrivate: true))
        let changes = ch.postgresChanges(.insert, schema: "public", table: "todos", filter: "id=eq.7")
        defer { withExtendedLifetime(changes) {} }
        try await ch.subscribe()
        XCTAssertEqual(connector.connectedURLs.first?.absoluteString, "ws://localhost:8000/p/abc123/realtime/v1/websocket?apikey=\(testKey)&vsn=1.0.0")
        let join = connector.all[0].frames.first { $0["event"]?.stringValue == "phx_join" }!
        XCTAssertEqual(join["topic"]?.stringValue, "realtime:room:1")
        XCTAssertEqual(join["ref"], join["join_ref"])
        let cfg = join["payload"]?["config"]
        XCTAssertEqual(cfg?["broadcast"]?["ack"]?.boolValue, true)
        XCTAssertEqual(cfg?["broadcast"]?["self"]?.boolValue, true)
        XCTAssertEqual(cfg?["presence"]?["key"]?.stringValue, "u1")
        XCTAssertEqual(cfg?["presence"]?["enabled"]?.boolValue, true)
        XCTAssertEqual(cfg?["private"]?.boolValue, true)
        XCTAssertEqual(cfg?["postgres_changes"]?[0]?["table"]?.stringValue, "todos")
        XCTAssertEqual(cfg?["postgres_changes"]?[0]?["filter"]?.stringValue, "id=eq.7")
        XCTAssertEqual(cfg?["postgres_changes"]?[0]?["event"]?.stringValue, "INSERT")
        XCTAssertEqual(join["payload"]?["access_token"]?.stringValue, testKey)
        XCTAssertEqual(ch.currentStatus, .subscribed)
    }

    func testJoinErrorThrowsWithReason() async throws {
        let connector = FakeConnector()
        connector.script = { frame, socket in
            socket.reply(to: frame, status: "error", response: ["reason": "Unauthorized: You do not have permissions to read from this Channel topic: x"])
        }
        let c = try makeRealtime(connector)
        let ch = c.realtime.channel("x", options: RealtimeChannelOptions(isPrivate: true))
        do {
            try await ch.subscribe()
            XCTFail("expected an error")
        } catch RealtimeError.joinFailed(let reason) {
            XCTAssertTrue(reason.hasPrefix("Unauthorized"))
        }
        if case .failed = ch.currentStatus {} else { XCTFail("status \(ch.currentStatus)") }
    }

    func testJoinTimeout() async throws {
        let connector = FakeConnector()
        connector.script = { _, _ in }
        let c = try makeRealtime(connector, timeout: 0.2)
        let ch = c.realtime.channel("x")
        do { try await ch.subscribe(); XCTFail() } catch RealtimeError.timeout {}
    }

    func testBroadcastReceiveAndSend() async throws {
        let connector = FakeConnector()
        let c = try makeRealtime(connector)
        let ch = c.realtime.channel("r", options: RealtimeChannelOptions(broadcast: BroadcastOptions(acknowledge: true, receiveOwn: false)))
        let pings = Collector(ch.broadcasts(event: "ping"))
        let all = Collector(ch.broadcasts())
        try await ch.subscribe()
        let socket = connector.all[0]
        socket.emit("realtime:r", "broadcast", ["type": "broadcast", "event": "ping", "payload": ["n": 1]])
        socket.emit("realtime:r", "broadcast", ["type": "broadcast", "event": "other", "payload": "x"])
        let m = await pings.next()
        XCTAssertEqual(m?.event, "ping")
        XCTAssertEqual(m?.payload["n"]?.intValue, 1)
        _ = await all.next()
        let second = await all.next()
        XCTAssertEqual(second?.event, "other")
        XCTAssertEqual(pings.all.count, 1, "the other event does not reach the filtered stream")

        try await ch.send(event: "hello", payload: ["a": 1])
        let sent = socket.frames.last { $0["event"]?.stringValue == "broadcast" }!
        XCTAssertEqual(sent["payload"]?["type"]?.stringValue, "broadcast")
        XCTAssertEqual(sent["payload"]?["event"]?.stringValue, "hello")
        XCTAssertEqual(sent["payload"]?["payload"]?["a"]?.intValue, 1)
    }

    func testSendNeedsSubscribeAndAckRefusalThrows() async throws {
        let connector = FakeConnector()
        let c = try makeRealtime(connector)
        let ch = c.realtime.channel("r", options: RealtimeChannelOptions(broadcast: BroadcastOptions(acknowledge: true)))
        do { try await ch.send(event: "e"); XCTFail() } catch RealtimeError.notConnected {}
        connector.script = { frame, socket in
            if frame["event"]?.stringValue == "broadcast" { socket.reply(to: frame, status: "error", response: ["reason": "nope"]) } else { socket.reply(to: frame) }
        }
        try await ch.subscribe()
        do { try await ch.send(event: "e"); XCTFail() } catch RealtimeError.rejected(let r) { XCTAssertEqual(r, "nope") }
    }

    func testPostgresChangesRouting() async throws {
        let connector = FakeConnector()
        connector.script = { frame, socket in
            if frame["event"]?.stringValue == "phx_join" {
                socket.reply(to: frame, response: ["postgres_changes": [["id": 111, "event": "*", "schema": "public", "table": "todos"],
                                                                        ["id": 222, "event": "INSERT", "schema": "public", "table": "todos", "filter": "id=eq.7"]]])
            } else { socket.reply(to: frame) }
        }
        let c = try makeRealtime(connector)
        let ch = c.realtime.channel("db")
        let everything = Collector(ch.postgresChanges(table: "todos"))
        let seven = Collector(ch.postgresChanges(.insert, table: "todos", filter: "id=eq.7"))
        try await ch.subscribe()
        let data: JSONValue = ["schema": "public", "table": "todos", "type": "INSERT", "commit_timestamp": "2024-05-01T10:00:00Z",
                               "columns": [["name": "id", "type": "int8"]], "record": ["id": 7, "title": "milk"], "errors": nil]
        connector.all[0].emit("realtime:db", "postgres_changes", ["ids": [111, 222], "data": data])
        let a = await everything.next()
        let b = await seven.next()
        XCTAssertEqual(a?.type, .insert)
        XCTAssertEqual(a?.record["title"]?.stringValue, "milk")
        XCTAssertEqual(a?.columns.first?.name, "id")
        XCTAssertEqual(b?.table, "todos")
        struct Row: Decodable { var id: Int; var title: String }
        XCTAssertEqual(try a?.decodeRecord(Row.self).title, "milk")
        // A change that only matches the first binding does not reach the second.
        var upd = data.objectValue!
        upd["type"] = "UPDATE"
        upd["old_record"] = ["id": 7]
        connector.all[0].emit("realtime:db", "postgres_changes", ["ids": [111], "data": .object(upd)])
        let u2 = await everything.next()
        XCTAssertEqual(u2?.type, .update)
        XCTAssertEqual(u2?.oldRecord["id"]?.intValue, 7)
        let none = await seven.next(timeout: 0.2)
        XCTAssertNil(none)
    }

    func testPresenceStateAndDiff() async throws {
        let connector = FakeConnector()
        let c = try makeRealtime(connector)
        let ch = c.realtime.channel("p", options: RealtimeChannelOptions(presenceKey: "me"))
        let events = Collector(ch.presenceChanges())
        try await ch.subscribe()
        let s = connector.all[0]
        s.emit("realtime:p", "presence_state", ["a": ["metas": [["phx_ref": "r1", "name": "Ada"]]]])
        var first: [PresenceEvent] = []
        for _ in 0..<2 { if let e = await events.next() { first.append(e) } }
        XCTAssertEqual(first.last, .sync)
        guard case .join(let key, _, let new) = first[0] else { return XCTFail("\(first)") }
        XCTAssertEqual(key, "a")
        XCTAssertEqual(new.first?.state["name"]?.stringValue, "Ada")
        XCTAssertEqual(new.first?.presenceRef, "r1")
        XCTAssertNil(new.first?.state["phx_ref"])
        XCTAssertEqual(ch.presenceState["a"]?.count, 1)

        s.emit("realtime:p", "presence_diff", ["joins": ["b": ["metas": [["phx_ref": "r2", "name": "Bob"]]]], "leaves": ["a": ["metas": [["phx_ref": "r1"]]]]])
        var got: [PresenceEvent] = []
        for _ in 0..<3 { if let e = await events.next() { got.append(e) } }
        XCTAssertEqual(got.last, .sync)
        XCTAssertNil(ch.presenceState["a"])
        XCTAssertEqual(ch.presenceState["b"]?.first?.state["name"]?.stringValue, "Bob")
        XCTAssertTrue(got.contains { if case .leave(let k, _, let left) = $0 { return k == "a" && left.count == 1 } else { return false } })
    }

    func testTrackAndUntrackFrames() async throws {
        let connector = FakeConnector()
        let c = try makeRealtime(connector)
        let ch = c.realtime.channel("p", options: RealtimeChannelOptions(presenceKey: "me"))
        try await ch.subscribe()
        try await ch.track(["name": "Ada"])
        var f = connector.all[0].frames.last { $0["event"]?.stringValue == "presence" }!
        XCTAssertEqual(f["payload"]?["type"]?.stringValue, "presence")
        XCTAssertEqual(f["payload"]?["event"]?.stringValue, "track")
        XCTAssertEqual(f["payload"]?["payload"]?["name"]?.stringValue, "Ada")
        try await ch.untrack()
        f = connector.all[0].frames.last { $0["event"]?.stringValue == "presence" }!
        XCTAssertEqual(f["payload"]?["event"]?.stringValue, "untrack")
    }

    func testHeartbeatAndSetAuth() async throws {
        let connector = FakeConnector()
        let c = try makeRealtime(connector, heartbeat: 0.1)
        let ch = c.realtime.channel("h")
        try await ch.subscribe()
        await eventually("a heartbeat") { connector.all[0].frames.contains { $0["event"]?.stringValue == "heartbeat" } }
        let hb = connector.all[0].frames.first { $0["event"]?.stringValue == "heartbeat" }!
        XCTAssertEqual(hb["topic"]?.stringValue, "phoenix")
        await c.realtime.setAuth("new-token")
        let t = connector.all[0].frames.last { $0["event"]?.stringValue == "access_token" }
        XCTAssertEqual(t?["payload"]?["access_token"]?.stringValue, "new-token")
        XCTAssertEqual(t?["topic"]?.stringValue, "realtime:h")
    }

    func testMissedHeartbeatReconnectsAndRejoins() async throws {
        let connector = FakeConnector()
        // Answer joins, but never answer heartbeats.
        connector.script = { frame, socket in
            if frame["event"]?.stringValue == "phx_join" { socket.reply(to: frame) }
        }
        let c = try makeRealtime(connector, heartbeat: 0.1)
        let ch = c.realtime.channel("h")
        let statuses = Collector(ch.statusChanges)
        try await ch.subscribe()
        await eventually("a second socket", timeout: 5) { connector.all.count >= 2 }
        await eventually("a rejoin", timeout: 5) { connector.all[1].frames.contains { $0["event"]?.stringValue == "phx_join" } }
        await eventually("a status change back to subscribed") { statuses.all.contains(.subscribing) && statuses.all.last == .subscribed }
        let seen = statuses.all
        XCTAssertTrue(seen.contains(.subscribing))
    }

    func testReconnectAfterDropRejoinsAndRetracks() async throws {
        let connector = FakeConnector()
        let c = try makeRealtime(connector)
        let ch = c.realtime.channel("d", options: RealtimeChannelOptions(presenceKey: "k"))
        try await ch.subscribe()
        try await ch.track(["n": 1])
        connector.all[0].drop()
        await eventually("reconnect", timeout: 5) { connector.all.count == 2 }
        await eventually("rejoin and track", timeout: 5) {
            let f = connector.all[1].frames
            return f.contains { $0["event"]?.stringValue == "phx_join" } && f.contains { $0["payload"]?["event"]?.stringValue == "track" }
        }
        await eventually("subscribed again") { ch.currentStatus == .subscribed }
    }

    func testReconnectRetriesWhileTheServerIsDown() async throws {
        let connector = FakeConnector()
        let c = try makeRealtime(connector)
        let ch = c.realtime.channel("d")
        try await ch.subscribe()
        connector.failNext.withLock { $0 = 2 }
        connector.all[0].drop()
        await eventually("a new socket after two failures", timeout: 5) { connector.all.count == 2 }
    }

    func testUnsubscribeSendsLeaveAndClosesSocket() async throws {
        let connector = FakeConnector()
        let c = try makeRealtime(connector)
        let ch = c.realtime.channel("l")
        try await ch.subscribe()
        await ch.unsubscribe()
        XCTAssertTrue(connector.all[0].frames.contains { $0["event"]?.stringValue == "phx_leave" })
        XCTAssertEqual(ch.currentStatus, .unsubscribed)
        let connected = await c.realtime.isConnected
        XCTAssertFalse(connected, "the last channel closes the socket")
        // Subscribing again opens a new socket.
        try await ch.subscribe()
        XCTAssertEqual(connector.all.count, 2)
    }

    func testServerCloseAndError() async throws {
        let connector = FakeConnector()
        let c = try makeRealtime(connector)
        let ch = c.realtime.channel("e")
        try await ch.subscribe()
        connector.all[0].emit("realtime:e", "phx_close", .object([:]))
        await eventually("closed") { ch.currentStatus == .closed }
    }

    func testHTTPBroadcast() async throws {
        let mock = MockTransport()
        mock.handler = { _ in .init(202) }
        let c = try makeClient(mock)
        try await c.realtime.broadcastOverHTTP(topic: "room", event: "e", payload: ["a": 1], isPrivate: true)
        XCTAssertEqual(mock.last.path, "/p/abc123/realtime/v1/api/broadcast")
        XCTAssertEqual(mock.last.bodyJSON["messages"]?[0]?["topic"]?.stringValue, "room")
        XCTAssertEqual(mock.last.bodyJSON["messages"]?[0]?["private"]?.boolValue, true)
        mock.handler = { _ in .init(401, json: "bad") }
        do { try await c.realtime.broadcastOverHTTP(topic: "r", event: "e", payload: .null); XCTFail() } catch RealtimeError.rejected {}
    }

    func testSignInMovesTheSocketToTheUserToken() async throws {
        let connector = FakeConnector()
        let mock = MockTransport()
        let access = jwt(exp: Int(Date().timeIntervalSince1970) + 3600)
        mock.handler = { _ in .init(200, json: sessionJSON(access: access)) }
        let c = try makeClient(mock) { $0.realtime.connector = connector; $0.realtime.timeout = 2 }
        let ch = c.realtime.channel("auth")
        try await ch.subscribe()
        try await c.auth.signIn(email: "a@b.c", password: "pw")
        await eventually("an access_token frame") {
            connector.all[0].frames.contains { $0["event"]?.stringValue == "access_token" && $0["payload"]?["access_token"]?.stringValue == access }
        }
    }
}
