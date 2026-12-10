import XCTest
import Kilerstack

/// The code of the docs page and the README, written out so that the compiler checks it.
/// The function is never called: this test fails to build when the API and the docs drift apart.
final class DocsSnippetsCompileTests: XCTestCase {
    struct Todo: Codable { var id: Int?; var title: String; var done: Bool? }
    struct Args: Encodable { var a: Int; var b: Int }
    struct In: Encodable { var name: String }
    struct Out: Decodable { var message: String }
    struct Row: Decodable { var id: Int; var title: String }

    func testSnippetsCompile() { XCTAssertTrue(true) }

    #if os(macOS) || os(iOS)
    func keychain() -> any SessionStorage { KeychainSessionStorage(service: "com.example.myapp") }
    #endif

    func snippets(url: String, key: String, pngData: Data, localURL: URL, imageData: Data, access: String, refresh: String, size: Int) async throws {
        var options = KilerstackClientOptions()
        options.autoRefreshToken = true
        options.sessionStorage = MemorySessionStorage()
        options.schema = "public"
        options.headers = ["x-app-version": "1.4"]
        options.requestTimeout = 30
        options.realtime.heartbeatInterval = 25
        options.realtime.timeout = 10
        options.realtime.reconnectDelays = [1, 2, 5, 10]
        let client = try KilerstackClient(url: url, key: key, options: options)

        // Auth
        let result = try await client.auth.signUp(email: "ada@example.com", password: "a-long-password", data: ["full_name": "Ada"])
        _ = result.session
        let session = try await client.auth.signIn(email: "ada@example.com", password: "a-long-password")
        print(session.user.id, session.user.email ?? "")
        try await client.auth.signInWithOTP(email: "ada@example.com")
        _ = try await client.auth.verifyOTP(email: "ada@example.com", token: "123456")
        try await client.auth.signInWithIdToken(provider: "apple", idToken: "t", nonce: "n")
        try await client.auth.signInAnonymously()
        let oauth = try client.auth.oauthURL(provider: "google", redirectTo: URL(string: "myapp://callback"))
        _ = oauth
        try await client.auth.setSession(accessToken: access, refreshToken: refresh)
        _ = try await client.auth.session()
        _ = try await client.auth.user()
        _ = client.auth.currentSession
        try await client.auth.updateUser(UserAttributes(data: ["full_name": "Ada L."]))
        try await client.auth.resetPasswordForEmail("ada@example.com", redirectTo: URL(string: "myapp://reset"))
        try await client.auth.signOut()
        for await change in client.auth.authStateChanges {
            switch change.event {
            case .initialSession, .signedIn, .tokenRefreshed, .userUpdated: print("user", change.session?.user.id as Any)
            case .signedOut: print("signed out")
            default: break
            }
            break
        }
        let factor = try await client.auth.mfa.enroll(friendlyName: "iPhone")
        _ = factor.totp.uri
        try await client.auth.mfa.challengeAndVerify(factorId: factor.id, code: "123456")
        _ = try await client.auth.mfa.authenticatorAssuranceLevel()
        try await client.auth.mfa.unenroll(factorId: factor.id)
        do { try await client.auth.signIn(email: "a", password: "wrong") }
        catch let e as AuthError where e.code == "invalid_credentials" { print("Wrong password", e.status, e.message) }

        let admin = try KilerstackClient(url: url, key: key).auth.admin
        let user = try await admin.createUser(AdminUserAttributes(email: "x@example.com", password: "pw", emailConfirm: true))
        _ = try await admin.listUsers(page: 1, perPage: 50)
        try await admin.updateUserById(user.id, AdminUserAttributes(userMetadata: ["plan": "pro"]))
        let link = try await admin.generateLink(type: .magiclink, email: "x@example.com")
        _ = link.emailOTP
        try await admin.deleteUser(user.id)

        // REST
        let todos = try await client.from("todos").select().eq("done", false).order("id", ascending: false).limit(20).execute(as: [Todo].self)
        _ = todos
        let created = try await client.from("todos").insert(Todo(title: "Buy milk")).select().execute(as: [Todo].self)
        _ = created
        try await client.from("todos").insert(Todo(title: "Buy milk")).execute()
        try await client.from("todos").update(["done": true]).eq("id", 1).execute()
        try await client.from("todos").upsert(Todo(id: 1, title: "Buy oat milk"), onConflict: "id").execute()
        try await client.from("todos").delete().eq("id", 1).execute()
        try await client.from("todos").select().in("id", [1, 2, 3]).not("done", "eq", true).execute()
        try await client.from("todos").select().or("done.eq.true,title.ilike.%milk%").execute()
        try await client.from("todos").select().contains("tags", ["home"]).execute()
        try await client.from("posts").select().textSearch("body", query: "cat & dog", config: "english", type: .websearch).execute()
        try await client.from("posts").select("id, title, author:users(id, name)").execute()
        try await client.from("t").select().order("created_at", ascending: false, nullsFirst: false).limit(10).range(from: 20, to: 29).execute()
        _ = try await client.from("t").select().single().execute()
        _ = try await client.from("t").select().maybeSingle().execute(as: Todo?.self)
        _ = try await client.from("t").select().csv().execute().string
        let page = try await client.from("todos").select("id", count: .exact).range(from: 0, to: 9).execute()
        print(page.count as Any)
        _ = try await client.from("todos").select(head: true, count: .exact).execute()
        let sum = try await client.rpc("add_numbers", params: Args(a: 1, b: 2)).execute(as: Int.self)
        _ = sum
        _ = try await client.schema("billing").from("invoices").select().execute()
        do { try await client.from("todos").insert(["done": true]).execute() }
        catch let e as PostgrestError { print(e.status, e.code ?? "", e.message, e.details ?? "", e.hint ?? "") }

        // Storage
        let files = client.storage.from("avatars")
        try await files.upload("ada/face.png", data: pngData, options: FileOptions(cacheControl: "3600", upsert: true))
        try await files.upload("videos/clip.mp4", fileURL: localURL)
        _ = try await files.download("ada/face.png")
        _ = try await files.list("ada", options: ListOptions(limit: 50, sortColumn: "name"))
        try await files.move(from: "ada/face.png", to: "ada/avatar.png")
        try await files.copy(from: "ada/avatar.png", to: "backup/avatar.png")
        try await files.remove(["ada/avatar.png"])
        try await client.storage.createBucket("avatars", options: BucketOptions(isPublic: true, fileSizeLimit: 5_000_000, allowedMimeTypes: ["image/png"]))
        _ = try await client.storage.listBuckets()
        try await client.storage.emptyBucket("avatars")
        try await client.storage.deleteBucket("avatars")
        _ = try files.publicURL("ada/face.png")
        _ = try await files.createSignedURL("ada/face.png", expiresIn: 3600)
        _ = try await files.createSignedURLs(["a.png", "b.png"], expiresIn: 600)
        let up = try await files.createSignedUploadURL("incoming/file.bin")
        try await files.uploadToSignedURL("incoming/file.bin", token: up.token, data: pngData)
        _ = try files.publicURL("ada/face.png", transform: TransformOptions(width: 200, height: 200, resize: .cover))
        _ = try await files.download("ada/face.png", transform: TransformOptions(width: 64))
        _ = try await files.createSignedURL("ada/face.png", expiresIn: 600, transform: TransformOptions(width: 128))
        _ = try client.storage.from("avatars").publicURL("ada.png", transform: TransformOptions(width: 200, height: 200))
        let upload = files.resumable("videos/big.mov", options: FileOptions(contentType: "video/quicktime"), chunkSize: 6 * 1024 * 1024)
        try await upload.upload(.file(localURL)) { sent, total in print("\(sent)/\(total)") }
        let location = try await upload.create(total: size)
        try await upload.upload(.file(localURL), resumeFrom: location)

        // Functions
        let out: Out = try await client.functions.invoke("hello", body: In(name: "Ada"))
        _ = out
        let r = try await client.functions.invoke("echo", method: .post, headers: ["x-trace": "1"], body: .text("plain words"))
        print(r.status, r.text, r.headers["content-type"] ?? "")
        _ = try await client.functions.invoke("resize", body: .data(imageData, contentType: "image/png"))
        _ = try await client.functions.invoke("hello", body: .json(["name": "Ada"]))
        do { _ = try await client.functions.invoke("x") }
        catch FunctionsError.httpError(let status, let data) { print(status, data) }
        catch FunctionsError.relayError(let status, let message) { print(status, message) }

        // Realtime
        let channel = client.realtime.channel("room-1", options: RealtimeChannelOptions(broadcast: BroadcastOptions(acknowledge: true, receiveOwn: false)))
        let pings = channel.broadcasts(event: "ping")
        try await channel.subscribe()
        try await channel.send(event: "ping", payload: ["x": 1, "y": 2])
        for await message in pings { print(message.event, message.payload); break }
        try await client.realtime.broadcastOverHTTP(topic: "room-1", event: "ping", payload: ["n": 1])

        let room = client.realtime.channel("lobby", options: RealtimeChannelOptions(presenceKey: "user-1"))
        let events = room.presenceChanges()
        try await room.subscribe()
        try await room.track(["name": "Ada", "status": "online"])
        for await event in events { if case .sync = event { print(room.presenceState.keys) }; break }
        try await room.untrack()

        let feed = client.realtime.channel("todos-feed")
        let inserts = feed.postgresChanges(.insert, schema: "public", table: "todos")
        _ = feed.postgresChanges(.all, schema: "public", table: "todos", filter: "id=eq.7")
        try await feed.subscribe()
        for await change in inserts { let row = try change.decodeRecord(Row.self); print(change.type, row); break }

        let secret = client.realtime.channel("room-private", options: RealtimeChannelOptions(isPrivate: true))
        do { try await secret.subscribe() } catch RealtimeError.joinFailed(let reason) { print(reason) }
        for await status in channel.statusChanges { print(status); break }
        await client.realtime.removeAllChannels()
    }
}

struct FileSessionStorage: SessionStorage {
    func get(_ key: String) -> Data? { nil }
    func set(_ key: String, _ value: Data) {}
    func remove(_ key: String) {}
}

struct Stub: HTTPTransport {
    func send(_ request: URLRequest, bodyFile: URL?) async throws -> (Data, HTTPURLResponse) {
        let body = Data(#"[{"id":1,"title":"x"}]"#.utf8)
        return (body, HTTPURLResponse(url: request.url!, statusCode: 200, httpVersion: nil, headerFields: nil)!)
    }
}
