import XCTest
@testable import Kilerstack
#if canImport(CryptoKit)
import CryptoKit
#endif
#if canImport(ImageIO) && canImport(CoreGraphics)
import ImageIO
import CoreGraphics
#endif

/// These tests talk to a real kilerstack project. Set these variables, or they are skipped:
///
///     KILERSTACK_TEST_URL, KILERSTACK_TEST_ANON_KEY, KILERSTACK_TEST_SERVICE_KEY
///
/// `Scripts/integration-server.sh up` starts a server and prints them. The project needs the schema of that script.
class IntegrationCase: XCTestCase {
    var url = ""
    var anonKey = ""
    var serviceKey = ""

    override func setUpWithError() throws {
        let env = ProcessInfo.processInfo.environment
        guard let u = env["KILERSTACK_TEST_URL"], let a = env["KILERSTACK_TEST_ANON_KEY"], let s = env["KILERSTACK_TEST_SERVICE_KEY"] else {
            throw XCTSkip("Set KILERSTACK_TEST_URL, KILERSTACK_TEST_ANON_KEY and KILERSTACK_TEST_SERVICE_KEY to run the integration tests.")
        }
        url = u; anonKey = a; serviceKey = s
    }

    func makeAnon(configure: (inout KilerstackClientOptions) -> Void = { _ in }) throws -> KilerstackClient {
        var o = KilerstackClientOptions()
        o.realtime.timeout = 15
        configure(&o)
        return try KilerstackClient(url: url, key: anonKey, options: o)
    }

    func makeService() throws -> KilerstackClient { try KilerstackClient(url: url, key: serviceKey) }

    /// A user that is signed in on a fresh client.
    func signedInClient(_ tag: String = "u") async throws -> (KilerstackClient, Session, String) {
        // Create the user with the admin API. Sign-ups have a tight limit per minute on the gateway.
        let c = try makeAnon()
        let email = "swift-\(tag)-\(UUID().uuidString.prefix(8).lowercased())@example.com"
        _ = try await makeService().auth.admin.createUser(AdminUserAttributes(email: email, password: "Passw0rd!swift", emailConfirm: true))
        let session = try await c.auth.signIn(email: email, password: "Passw0rd!swift")
        return (c, session, email)
    }

    func unique(_ prefix: String) -> String { "\(prefix)-\(UUID().uuidString.prefix(8).lowercased())" }
}

final class IntegrationAuthTests: IntegrationCase {
    func testSignUpSignInUpdateRefreshSignOut() async throws {
        let c = try makeAnon()
        let email = "swift-auth-\(UUID().uuidString.prefix(8).lowercased())@example.com"
        var events: [AuthChangeEvent] = []
        let collector = Collector(c.auth.authStateChanges)

        let up = try await c.auth.signUp(email: email, password: "Passw0rd!swift", data: ["full_name": "Ada"])
        XCTAssertEqual(up.user.email, email)
        XCTAssertNotNil(up.session, "this project confirms addresses at once")
        XCTAssertEqual(up.user.userMetadata["full_name"]?.stringValue, "Ada")

        let again = try await c.auth.session()
        XCTAssertEqual(again.user.id, up.user.id)
        let me = try await c.auth.user()
        XCTAssertEqual(me.email, email)

        let updated = try await c.auth.updateUser(UserAttributes(data: ["full_name": "Ada L."]))
        XCTAssertEqual(updated.userMetadata["full_name"]?.stringValue, "Ada L.")

        let old = c.auth.currentSession!.refreshToken
        let refreshed = try await c.auth.refreshSession()
        XCTAssertNotEqual(refreshed.refreshToken, old)
        XCTAssertEqual(refreshed.user.id, up.user.id)

        // The new token works against REST.
        _ = try await c.from("todos").select().limit(1).execute()

        try await c.auth.signOut()
        XCTAssertNil(c.auth.currentSession)
        do { _ = try await c.auth.user(); XCTFail() } catch let e as AuthError { XCTAssertEqual(e.code, "session_missing") }

        let back = try await c.auth.signIn(email: email, password: "Passw0rd!swift")
        XCTAssertEqual(back.user.id, up.user.id)

        // Wrong password.
        let c2 = try makeAnon()
        do { try await c2.auth.signIn(email: email, password: "wrong"); XCTFail() } catch let e as AuthError {
            XCTAssertEqual(e.status, 400)
            XCTAssertEqual(e.code, "invalid_credentials")
        }
        await eventually("auth events") { collector.all.count >= 6 }
        events = collector.all.map(\.event)
        XCTAssertEqual(events.prefix(4), [.initialSession, .signedIn, .userUpdated, .tokenRefreshed])
        XCTAssertTrue(events.contains(.signedOut))

        let service = try makeService()
        try await service.auth.admin.deleteUser(up.user.id)
    }

    func testSessionSurvivesANewClientThroughStorage() async throws {
        let storage = MemorySessionStorage()
        let c = try makeAnon { $0.sessionStorage = storage }
        let email = "swift-store-\(UUID().uuidString.prefix(8).lowercased())@example.com"
        let up = try await c.auth.signUp(email: email, password: "Passw0rd!swift")
        let c2 = try makeAnon { $0.sessionStorage = storage }
        XCTAssertEqual(c2.auth.currentUser?.id, up.user.id)
        let me = try await c2.auth.user()
        XCTAssertEqual(me.email, email)
        try await makeService().auth.admin.deleteUser(up.user.id)
    }

    func testAdminUsersAndMagicLink() async throws {
        let service = try makeService()
        let email = "swift-admin-\(UUID().uuidString.prefix(8).lowercased())@example.com"
        let created = try await service.auth.admin.createUser(AdminUserAttributes(
            email: email, password: "Passw0rd!swift", emailConfirm: true, userMetadata: ["plan": "pro"], appMetadata: ["tier": 2]))
        XCTAssertEqual(created.email, email)
        XCTAssertEqual(created.userMetadata["plan"]?.stringValue, "pro")

        let fetched = try await service.auth.admin.getUserById(created.id)
        XCTAssertEqual(fetched.id, created.id)
        let list = try await service.auth.admin.listUsers(page: 1, perPage: 100)
        XCTAssertTrue(list.users.contains { $0.id == created.id })

        let changed = try await service.auth.admin.updateUserById(created.id, AdminUserAttributes(userMetadata: ["plan": "free"]))
        XCTAssertEqual(changed.userMetadata["plan"]?.stringValue, "free")

        // A magic link code works without any mail server.
        let link = try await service.auth.admin.generateLink(type: .magiclink, email: email)
        XCTAssertFalse(link.actionLink.isEmpty)
        let code = try XCTUnwrap(link.emailOTP)
        let anon = try makeAnon()
        let s = try await anon.auth.verifyOTP(email: email, token: code, type: .email)
        XCTAssertEqual(s.user.id, created.id)

        // The anon key may not use admin calls.
        do { _ = try await anon.auth.admin.listUsers(); XCTFail() } catch let e as AuthError { XCTAssertTrue([401, 403].contains(e.status), "status \(e.status)") }

        try await service.auth.admin.deleteUser(created.id)
        do { _ = try await service.auth.admin.getUserById(created.id); XCTFail() } catch is AuthError {}
    }

    func testOAuthURLAndAnonymous() async throws {
        let c = try makeAnon()
        let u = try c.auth.oauthURL(provider: "github", redirectTo: URL(string: "myapp://cb"))
        XCTAssertTrue(u.absoluteString.hasPrefix(url + "/auth/v1/authorize?provider=github"))
        do {
            let s = try await c.auth.signInAnonymously()
            XCTAssertTrue(s.user.isAnonymous)
            try await makeService().auth.admin.deleteUser(s.user.id)
        } catch let e as AuthError {
            // Anonymous sign-ins are off in some projects. That is a valid answer, not a bug.
            XCTAssertTrue([400, 403, 422].contains(e.status), "status \(e.status): \(e.message)")
        }
    }

    #if canImport(CryptoKit)
    func testMFATOTP() async throws {
        let (c, _, _) = try await signedInClient("mfa")
        let factor = try await c.auth.mfa.enroll(friendlyName: "swift")
        XCTAssertTrue(factor.totp.uri.hasPrefix("otpauth://totp/"))
        let code = TOTP.code(secret: factor.totp.secret)
        let s = try await c.auth.mfa.challengeAndVerify(factorId: factor.id, code: code)
        let aal = try await c.auth.mfa.authenticatorAssuranceLevel()
        XCTAssertEqual(aal.current, "aal2")
        XCTAssertEqual(s.user.id, c.auth.currentUser?.id)
        do {
            _ = try await c.auth.mfa.challengeAndVerify(factorId: factor.id, code: "000000")
            XCTFail("a wrong code must fail")
        } catch is AuthError {}
        try await c.auth.mfa.unenroll(factorId: factor.id)
        if let id = c.auth.currentUser?.id { try await makeService().auth.admin.deleteUser(id) }
    }
    #endif
}

#if canImport(CryptoKit)
enum TOTP {
    static func base32Decode(_ s: String) -> Data {
        let alphabet = Array("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567")
        var bits = 0, value = 0
        var out = Data()
        for ch in s.uppercased() where ch != "=" {
            guard let idx = alphabet.firstIndex(of: ch) else { continue }
            value = (value << 5) | idx
            bits += 5
            if bits >= 8 { out.append(UInt8((value >> (bits - 8)) & 0xff)); bits -= 8 }
        }
        return out
    }

    static func code(secret: String, date: Date = Date()) -> String {
        let counter = UInt64(date.timeIntervalSince1970 / 30)
        var be = counter.bigEndian
        let msg = Data(bytes: &be, count: 8)
        let mac = Array(HMAC<Insecure.SHA1>.authenticationCode(for: msg, using: SymmetricKey(data: base32Decode(secret))))
        let off = Int(mac[mac.count - 1] & 0x0f)
        let bin = (UInt32(mac[off] & 0x7f) << 24) | (UInt32(mac[off + 1]) << 16) | (UInt32(mac[off + 2]) << 8) | UInt32(mac[off + 3])
        return String(format: "%06d", bin % 1_000_000)
    }
}
#endif

final class IntegrationRESTTests: IntegrationCase {
    struct Todo: Codable, Equatable {
        var id: Int?
        var title: String
        var done: Bool?
        var tags: [String]?
    }

    func testCRUDFiltersAndModifiers() async throws {
        let c = try makeAnon()
        let tag = unique("crud")
        let inserted = try await c.from("todos")
            .insert([Todo(id: nil, title: "\(tag)-a", done: false, tags: ["x", "y"]), Todo(id: nil, title: "\(tag)-b", done: true, tags: ["y"]),
                     Todo(id: nil, title: "\(tag)-c", done: false, tags: [])])
            .select().execute(as: [Todo].self)
        XCTAssertEqual(inserted.count, 3)
        let ids = inserted.compactMap(\.id)

        let open = try await c.from("todos").select().like("title", pattern: "\(tag)-%").eq("done", false).order("title", ascending: false)
            .execute(as: [Todo].self)
        XCTAssertEqual(open.map(\.title), ["\(tag)-c", "\(tag)-a"])

        let ys = try await c.from("todos").select().in("id", ids).contains("tags", ["y"]).order("id").execute(as: [Todo].self)
        XCTAssertEqual(ys.map(\.title), ["\(tag)-a", "\(tag)-b"])

        let page = try await c.from("todos").select().in("id", ids).order("id").range(from: 1, to: 2).execute(as: [Todo].self)
        XCTAssertEqual(page.map(\.id), [ids[1], ids[2]])

        let counted = try await c.from("todos").select("id", count: .exact).in("id", ids).limit(1).execute()
        XCTAssertEqual(counted.count, 3)
        XCTAssertEqual(try counted.value([JSONValue].self).count, 1)
        let head = try await c.from("todos").select("id", head: true, count: .exact).in("id", ids).execute()
        XCTAssertEqual(head.count, 3)

        let orFilter = try await c.from("todos").select().in("id", ids).or("done.eq.true,title.eq.\(tag)-c").execute(as: [Todo].self)
        XCTAssertEqual(Set(orFilter.map(\.title)), ["\(tag)-b", "\(tag)-c"])
        let notDone = try await c.from("todos").select().in("id", ids).not("done", "eq", true).execute(as: [Todo].self)
        XCTAssertEqual(notDone.count, 2)
        let matched = try await c.from("todos").select().match(["title": JSONValue.string("\(tag)-a"), "done": JSONValue.bool(false)]).execute(as: [Todo].self)
        XCTAssertEqual(matched.count, 1)

        let one = try await c.from("todos").select().eq("id", ids[0]).single().execute(as: Todo.self)
        XCTAssertEqual(one.title, "\(tag)-a")
        let maybe = try await c.from("todos").select().eq("id", -1).maybeSingle().execute(as: Todo?.self)
        XCTAssertNil(maybe)
        do { _ = try await c.from("todos").select().eq("id", -1).single().execute(); XCTFail() } catch let e as PostgrestError {
            XCTAssertEqual(e.code, "PGRST116")
            XCTAssertEqual(e.status, 406)
        }

        let updated = try await c.from("todos").update(["done": true]).eq("id", ids[0]).select().execute(as: [Todo].self)
        XCTAssertEqual(updated.first?.done, true)

        let upserted = try await c.from("todos").upsert(Todo(id: ids[0], title: "\(tag)-a2", done: false, tags: nil), onConflict: "id").select()
            .execute(as: [Todo].self)
        XCTAssertEqual(upserted.first?.title, "\(tag)-a2")

        let csv = try await c.from("todos").select("id,title").eq("id", ids[1]).csv().execute()
        XCTAssertTrue(csv.string.hasPrefix("id,title"))
        XCTAssertTrue(csv.string.contains("\(tag)-b"))

        let deleted = try await c.from("todos").delete(count: .exact).in("id", ids).execute()
        XCTAssertEqual(deleted.count, 3)
        let gone = try await c.from("todos").select().in("id", ids).execute(as: [Todo].self)
        XCTAssertTrue(gone.isEmpty)
    }

    func testErrorsAndRPCAndSchema() async throws {
        let c = try makeAnon()
        do {
            _ = try await c.from("todos").insert(["done": true]).execute()
            XCTFail("title is not null")
        } catch let e as PostgrestError {
            XCTAssertEqual(e.code, "23502")
            XCTAssertEqual(e.status, 400)
        }
        do { _ = try await c.from("no_such_table").select().execute(); XCTFail() } catch let e as PostgrestError {
            XCTAssertEqual(e.status, 404)
        }
        struct Args: Encodable { var a: Int; var b: Int }
        let sum = try await c.rpc("add_numbers", params: Args(a: 40, b: 2)).execute(as: Int.self)
        XCTAssertEqual(sum, 42)
        let viaGet = try await c.rpc("add_numbers", params: Args(a: 1, b: 2), get: true).execute(as: Int.self)
        XCTAssertEqual(viaGet, 3)
        let pub = try await c.schema("public").from("todos").select().limit(1).execute()
        XCTAssertEqual(pub.status, 200)
        // Only exposed schemas answer. The project exposes `public`.
        do { _ = try await c.schema("private").from("notes").select().execute(); XCTFail() } catch let e as PostgrestError {
            XCTAssertEqual(e.code, "PGRST106")
            XCTAssertEqual(e.status, 406)
        }
    }

    func testRLSDecidesByRole() async throws {
        // The todos policy lets anon and authenticated in. A table without a grant keeps anon out.
        let c = try makeAnon()
        do { _ = try await c.from("pg_catalog_denied").select().execute(); XCTFail() } catch is PostgrestError {}
        let (signed, session, _) = try await signedInClient("rls")
        let row = try await signed.from("todos").insert(["title": unique("rls")]).select("id,owner").execute()
        XCTAssertEqual(row.json[0]?["owner"]?.stringValue?.lowercased(), session.user.id.uuidString.lowercased(),
                       "auth.uid() in the column default is the signed-in user")
        if let id = row.json[0]?["id"]?.intValue { _ = try await signed.from("todos").delete().eq("id", id).execute() }
        try await makeService().auth.admin.deleteUser(session.user.id)
    }
}

final class IntegrationStorageTests: IntegrationCase {
    func testBucketsAndObjectLifecycle() async throws {
        let (c, session, _) = try await signedInClient("st")
        let service = try makeService()
        let bucket = unique("swift")
        try await service.storage.createBucket(bucket, options: BucketOptions(isPublic: false, fileSizeLimit: 1_000_000, allowedMimeTypes: ["text/plain", "image/png", "application/octet-stream"]))
        defer { Task { try? await service.storage.emptyBucket(bucket); try? await service.storage.deleteBucket(bucket) } }

        let info = try await service.storage.getBucket(bucket)
        XCTAssertEqual(info.id, bucket)
        XCTAssertFalse(info.isPublic)
        XCTAssertEqual(info.fileSizeLimit, 1_000_000)
        let all = try await service.storage.listBuckets()
        XCTAssertTrue(all.contains { $0.id == bucket })

        let files = service.storage.from(bucket)
        let up = try await files.upload("docs/hello.txt", data: Data("hello kilerstack".utf8), options: FileOptions(cacheControl: "120"))
        XCTAssertEqual(up.fullPath, "\(bucket)/docs/hello.txt")
        // The same path again fails, unless upsert is on.
        do { try await files.upload("docs/hello.txt", data: Data("x".utf8)); XCTFail() } catch let e as StorageError { XCTAssertEqual(e.status, 409) }
        try await files.upload("docs/hello.txt", data: Data("hello again".utf8), options: FileOptions(upsert: true))
        let text = try await files.download("docs/hello.txt")
        XCTAssertEqual(String(data: text, encoding: .utf8), "hello again")
        let upd = try await files.update("docs/hello.txt", data: Data("third".utf8))
        XCTAssertEqual(upd.path, "docs/hello.txt")

        let list = try await files.list("docs")
        XCTAssertEqual(list.map(\.name), ["hello.txt"])
        let root = try await files.list()
        XCTAssertTrue(root.contains { $0.name == "docs" })
        let found = try await files.list("docs", options: ListOptions(search: "hel"))
        XCTAssertEqual(found.count, 1)
        let exists = try await files.exists("docs/hello.txt")
        let missing = try await files.exists("docs/nope.txt")
        XCTAssertTrue(exists)
        XCTAssertFalse(missing)
        let meta = try await files.info("docs/hello.txt")
        XCTAssertEqual(meta.name, "docs/hello.txt")

        // A signed-in user without a policy cannot read a private bucket.
        do { _ = try await c.storage.from(bucket).download("docs/hello.txt"); XCTFail("no policy, no access") } catch is StorageError {}

        // Signed URL: no key needed.
        let signed = try await files.createSignedURL("docs/hello.txt", expiresIn: 60)
        let (data, resp) = try await URLSession.shared.data(from: signed)
        XCTAssertEqual((resp as? HTTPURLResponse)?.statusCode, 200)
        XCTAssertEqual(String(data: data, encoding: .utf8), "third")
        let many = try await files.createSignedURLs(["docs/hello.txt", "docs/ghost.txt"], expiresIn: 60)
        XCTAssertNotNil(many[0].url)
        XCTAssertNil(many[1].url)

        try await files.copy(from: "docs/hello.txt", to: "docs/copy.txt")
        try await files.move(from: "docs/copy.txt", to: "moved/copy.txt")
        let moved = try await files.download("moved/copy.txt")
        XCTAssertEqual(String(data: moved, encoding: .utf8), "third")
        let removed = try await files.remove(["docs/hello.txt", "moved/copy.txt"])
        XCTAssertEqual(removed.count, 2)
        let after = try await files.exists("docs/hello.txt")
        XCTAssertFalse(after)

        // The size limit and the mime list are enforced.
        do { try await files.upload("big.bin", data: Data(count: 1_100_000), options: FileOptions(contentType: "application/octet-stream")); XCTFail() }
        catch let e as StorageError { XCTAssertTrue([400, 413].contains(e.status), "status \(e.status)") }
        do { try await files.upload("a.html", data: Data("<b/>".utf8), options: FileOptions(contentType: "text/html")); XCTFail() }
        catch is StorageError {}

        try await service.storage.emptyBucket(bucket)
        try await service.storage.deleteBucket(bucket)
        do { _ = try await service.storage.getBucket(bucket); XCTFail() } catch let e as StorageError { XCTAssertEqual(e.status, 404) }
        try await service.auth.admin.deleteUser(session.user.id)
    }

    func testPublicBucketAndFileUploads() async throws {
        let service = try makeService()
        let bucket = unique("swiftpub")
        try await service.storage.createBucket(bucket, options: BucketOptions(isPublic: true))
        let files = service.storage.from(bucket)
        defer { Task { try? await service.storage.emptyBucket(bucket); try? await service.storage.deleteBucket(bucket) } }

        let tmp = FileManager.default.temporaryDirectory.appendingPathComponent("kilerstack-it-\(UUID().uuidString).json")
        try Data(#"{"ok":true}"#.utf8).write(to: tmp)
        defer { try? FileManager.default.removeItem(at: tmp) }
        try await files.upload("a b/ü.json", fileURL: tmp)
        let pub = try files.publicURL("a b/ü.json")
        let (data, resp) = try await URLSession.shared.data(from: pub)
        let http = resp as! HTTPURLResponse
        XCTAssertEqual(http.statusCode, 200)
        XCTAssertEqual(http.value(forHTTPHeaderField: "Content-Type"), "application/json")
        XCTAssertEqual(String(data: data, encoding: .utf8), #"{"ok":true}"#)
        let forced = try files.publicURL("a b/ü.json", download: "save.json")
        let (_, r2) = try await URLSession.shared.data(from: forced)
        XCTAssertTrue((r2 as? HTTPURLResponse)?.value(forHTTPHeaderField: "Content-Disposition")?.contains("save.json") ?? false)

        // A signed upload URL lets a client without a session upload one object.
        let su = try await files.createSignedUploadURL("signed/up.txt")
        let anon = try makeAnon()
        let r = try await anon.storage.from(bucket).uploadToSignedURL("signed/up.txt", token: su.token, data: Data("via token".utf8))
        XCTAssertEqual(r.fullPath, "\(bucket)/signed/up.txt")
        let got = try await files.download("signed/up.txt")
        XCTAssertEqual(String(data: got, encoding: .utf8), "via token")
    }

    #if canImport(ImageIO) && canImport(CoreGraphics)
    func testImageTransform() async throws {
        let service = try makeService()
        let bucket = unique("swiftimg")
        try await service.storage.createBucket(bucket, options: BucketOptions(isPublic: true))
        defer { Task { try? await service.storage.emptyBucket(bucket); try? await service.storage.deleteBucket(bucket) } }
        let png = try Self.makePNG(width: 400, height: 200)
        let files = service.storage.from(bucket)
        try await files.upload("p.png", data: png)

        func size(_ data: Data) -> (Int, Int)? {
            guard let src = CGImageSourceCreateWithData(data as CFData, nil), let img = CGImageSourceCreateImageAtIndex(src, 0, nil) else { return nil }
            return (img.width, img.height)
        }
        let a = try await files.download("p.png", transform: TransformOptions(width: 100))
        XCTAssertEqual(size(a)?.0, 100)
        XCTAssertEqual(size(a)?.1, 50)
        let b = try await files.download("p.png", transform: TransformOptions(width: 100, height: 100, resize: .fill))
        XCTAssertEqual(size(b)?.0, 100)
        XCTAssertEqual(size(b)?.1, 100)

        let pubURL = try files.publicURL("p.png", transform: TransformOptions(width: 40, height: 40, resize: .contain))
        let (data, _) = try await URLSession.shared.data(from: pubURL)
        XCTAssertEqual(size(data)?.0, 40)
        XCTAssertEqual(size(data)?.1, 20)

        let signed = try await files.createSignedURL("p.png", expiresIn: 60, transform: TransformOptions(width: 20))
        XCTAssertTrue(signed.path.contains("/render/image/sign/"))
        let (sd, _) = try await URLSession.shared.data(from: signed)
        XCTAssertEqual(size(sd)?.0, 20)
    }

    static func makePNG(width: Int, height: Int) throws -> Data {
        let space = CGColorSpaceCreateDeviceRGB()
        guard let ctx = CGContext(data: nil, width: width, height: height, bitsPerComponent: 8, bytesPerRow: 0, space: space,
                                  bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else { throw KilerstackError.invalidResponse }
        ctx.setFillColor(CGColor(red: 0.2, green: 0.5, blue: 0.9, alpha: 1))
        ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
        ctx.setFillColor(CGColor(red: 1, green: 0.8, blue: 0, alpha: 1))
        ctx.fill(CGRect(x: 0, y: 0, width: width / 2, height: height / 2))
        guard let img = ctx.makeImage() else { throw KilerstackError.invalidResponse }
        let out = NSMutableData()
        guard let dest = CGImageDestinationCreateWithData(out, "public.png" as CFString, 1, nil) else { throw KilerstackError.invalidResponse }
        CGImageDestinationAddImage(dest, img, nil)
        CGImageDestinationFinalize(dest)
        return out as Data
    }
    #endif

    func testResumableUploadAndResume() async throws {
        let service = try makeService()
        let bucket = unique("swifttus")
        try await service.storage.createBucket(bucket, options: BucketOptions(isPublic: false))
        defer { Task { try? await service.storage.emptyBucket(bucket); try? await service.storage.deleteBucket(bucket) } }
        let files = service.storage.from(bucket)
        var payload = Data()
        for i in 0..<300_000 { payload.append(UInt8(truncatingIfNeeded: i &* 31)) }

        let sent = Locked<[Int]>([])
        let up = files.resumable("big/data.bin", options: FileOptions(contentType: "application/octet-stream"), chunkSize: 100_000)
        _ = try await up.upload(.data(payload)) { n, _ in sent.withLock { $0.append(n) } }
        XCTAssertEqual(sent.current, [100_000, 200_000, 300_000])
        let back = try await files.download("big/data.bin")
        XCTAssertEqual(back, payload)

        // Resume: send the first chunk by hand, then let the library continue from the server offset.
        let up2 = files.resumable("big/resumed.bin", options: FileOptions(contentType: "application/octet-stream"), chunkSize: 100_000)
        let location = try await up2.create(total: payload.count)
        let c = try makeService()
        var req = try await c.storage.http.makeRequest(.patch, "", headers: ["Tus-Resumable": "1.0.0", "Content-Type": "application/offset+octet-stream", "Upload-Offset": "0"],
                                                       body: payload.prefix(100_000))
        req.url = location
        let (_, r) = try await c.storage.http.transport.send(req, bodyFile: nil)
        XCTAssertEqual(r.statusCode, 204)
        let sent2 = Locked<[Int]>([])
        _ = try await up2.upload(.data(payload), resumeFrom: location) { n, _ in sent2.withLock { $0.append(n) } }
        XCTAssertEqual(sent2.current, [200_000, 300_000], "the upload skipped the first chunk")
        let back2 = try await files.download("big/resumed.bin")
        XCTAssertEqual(back2, payload)

        // A file on disk works too.
        let tmp = FileManager.default.temporaryDirectory.appendingPathComponent("kilerstack-tus-\(UUID().uuidString).bin")
        try payload.write(to: tmp)
        defer { try? FileManager.default.removeItem(at: tmp) }
        _ = try await files.resumable("big/file.bin", options: FileOptions(contentType: "application/octet-stream"), chunkSize: 128_000).upload(.file(tmp))
        let back3 = try await files.download("big/file.bin")
        XCTAssertEqual(back3, payload)
    }
}

final class IntegrationFunctionsTests: IntegrationCase {
    func testInvokeJSONTextAndErrors() async throws {
        let anon = try makeAnon()
        let r = try await anon.functions.invoke("hello", body: .json(["name": "Ada"]))
        XCTAssertEqual(r.json["message"]?.stringValue, "Hello Ada")
        XCTAssertEqual(r.json["method"]?.stringValue, "POST")
        XCTAssertEqual(r.status, 200)

        struct In: Encodable { var name: String }
        struct Out: Decodable { var message: String }
        let typed: Out = try await anon.functions.invoke("hello", body: In(name: "Grace"))
        XCTAssertEqual(typed.message, "Hello Grace")

        let text = try await anon.functions.invoke("echo", body: .text("plain words"))
        XCTAssertEqual(text.text, "plain words")
        XCTAssertEqual(text.headers["x-echo"], "yes")
        let bin = try await anon.functions.invoke("echo", body: .data(Data([0, 1, 2, 255]), contentType: "application/octet-stream"))
        XCTAssertEqual(bin.data, Data([0, 1, 2, 255]))

        do { _ = try await anon.functions.invoke("echo?fail=1"); XCTFail() } catch FunctionsError.httpError(let status, let data) {
            XCTAssertEqual(status, 418)
            XCTAssertEqual(String(data: data, encoding: .utf8), "boom")
        }
        do { _ = try await anon.functions.invoke("does-not-exist"); XCTFail() } catch FunctionsError.httpError(let status, _) {
            XCTAssertEqual(status, 404)
        } catch FunctionsError.relayError(let status, _) { XCTAssertEqual(status, 404) }
    }

    func testRequestKeepsTheUserToken() async throws {
        let (c, session, _) = try await signedInClient("fn")
        let r = try await c.functions.invoke("hello", body: .json([:]))
        XCTAssertEqual(r.json["auth"]?.stringValue, "yes")
        try await makeService().auth.admin.deleteUser(session.user.id)
    }
}

final class IntegrationRealtimeTests: IntegrationCase {
    func testBroadcastBetweenTwoClients() async throws {
        let a = try makeAnon(), b = try makeAnon()
        let topic = unique("room")
        let chA = a.realtime.channel(topic, options: RealtimeChannelOptions(broadcast: BroadcastOptions(acknowledge: true)))
        let chB = b.realtime.channel(topic)
        let inbox = Collector(chB.broadcasts(event: "ping"))
        try await chB.subscribe()
        try await chA.subscribe()
        XCTAssertEqual(chA.currentStatus, .subscribed)
        try await chA.send(event: "ping", payload: ["n": 7, "who": "A"])
        let m = await inbox.next(timeout: 10)
        XCTAssertEqual(m?.payload["n"]?.intValue, 7)
        XCTAssertEqual(m?.payload["who"]?.stringValue, "A")

        // The HTTP endpoint reaches the same listeners.
        try await a.realtime.broadcastOverHTTP(topic: topic, event: "ping", payload: ["n": 8])
        let m2 = await inbox.next(timeout: 10)
        XCTAssertEqual(m2?.payload["n"]?.intValue, 8)

        // `receiveOwn` echoes your own message.
        let c = try makeAnon()
        let own = c.realtime.channel(topic + "-own", options: RealtimeChannelOptions(broadcast: BroadcastOptions(acknowledge: true, receiveOwn: true)))
        let ownBox = Collector(own.broadcasts())
        try await own.subscribe()
        try await own.send(event: "me", payload: "x")
        let mine = await ownBox.next(timeout: 10)
        XCTAssertEqual(mine?.event, "me")

        await chA.unsubscribe()
        await chB.unsubscribe()
        await own.unsubscribe()
        await a.realtime.disconnect(); await b.realtime.disconnect(); await c.realtime.disconnect()
    }

    func testPresence() async throws {
        let a = try makeAnon(), b = try makeAnon()
        let topic = unique("presence")
        let chA = a.realtime.channel(topic, options: RealtimeChannelOptions(presenceKey: "alice"))
        let chB = b.realtime.channel(topic, options: RealtimeChannelOptions(presenceKey: "bob"))
        let seenByB = Collector(chB.presenceChanges())
        _ = chA.presenceChanges()
        try await chB.subscribe()
        try await chA.subscribe()
        try await chA.track(["name": "Alice", "online": true])
        await eventually("bob sees alice", timeout: 10) { chB.presenceState["alice"] != nil }
        XCTAssertEqual(chB.presenceState["alice"]?.first?.state["name"]?.stringValue, "Alice")
        XCTAssertTrue(seenByB.all.contains { if case .join(let k, _, _) = $0 { return k == "alice" } else { return false } })

        try await chA.untrack()
        await eventually("alice is gone", timeout: 10) { chB.presenceState["alice"] == nil }
        XCTAssertTrue(seenByB.all.contains { if case .leave(let k, _, _) = $0 { return k == "alice" } else { return false } })
        await chA.unsubscribe(); await chB.unsubscribe()
        await a.realtime.disconnect(); await b.realtime.disconnect()
    }

    func testPostgresChanges() async throws {
        let c = try makeAnon()
        let writer = try makeAnon()
        let tag = unique("rt")
        let ch = c.realtime.channel("db-\(tag)")
        let inserts = Collector(ch.postgresChanges(.insert, schema: "public", table: "todos"))
        let filtered = Collector(ch.postgresChanges(.insert, schema: "public", table: "todos", filter: "title=eq.\(tag)-upd"))
        let everything = Collector(ch.postgresChanges(.all, schema: "public", table: "todos"))
        try await ch.subscribe()

        // A cold Realtime tenant can miss the first rows: write until one arrives.
        var n = 0
        let end = Date().addingTimeInterval(20)
        while inserts.all.isEmpty && Date() < end {
            n += 1
            try await writer.from("todos").insert(["title": "\(tag)-probe-\(n)"]).execute()
            try? await Task.sleep(nanoseconds: 400_000_000)
        }
        let first = try XCTUnwrap(inserts.all.first, "no INSERT event arrived")
        XCTAssertEqual(first.type, .insert)
        XCTAssertEqual(first.table, "todos")
        XCTAssertEqual(first.schema, "public")
        XCTAssertTrue(first.columns.contains { $0.name == "title" && $0.type == "text" })
        struct Row: Decodable { var id: Int; var title: String }
        XCTAssertTrue(try first.decodeRecord(Row.self).title.hasPrefix("\(tag)-probe"))

        let row = try await writer.from("todos").insert(["title": "\(tag)-upd"]).select().execute(as: [Row].self)
        let id = try XCTUnwrap(row.first?.id)
        // With RLS on, Realtime checks the live row. Give each change time before the next one.
        try await Task.sleep(nanoseconds: 700_000_000)
        _ = try await writer.from("todos").update(["done": true]).eq("id", id).execute()
        try await Task.sleep(nanoseconds: 700_000_000)
        _ = try await writer.from("todos").delete().eq("id", id).execute()
        let mine: @Sendable (PostgresChange) -> Bool = { $0.record["id"]?.intValue == id || $0.oldRecord["id"]?.intValue == id }
        await eventually("insert, update and delete of the row", timeout: 15) { everything.all.filter(mine).count >= 3 }
        let events = everything.all.filter(mine)
        XCTAssertEqual(events.map(\.type), [.insert, .update, .delete])
        if events.count == 3 { XCTAssertEqual(events[2].oldRecord["id"]?.intValue, id) }
        XCTAssertEqual(filtered.all.count, 1, "the filter passes the one INSERT with this title")
        XCTAssertEqual(filtered.all.first?.record["title"]?.stringValue, "\(tag)-upd")

        _ = try await writer.from("todos").delete().like("title", pattern: "\(tag)-%").execute()
        await ch.unsubscribe()
        await c.realtime.disconnect()
    }

    func testPrivateChannelNeedsAPolicy() async throws {
        let (c, session, _) = try await signedInClient("rtp")
        let ch = c.realtime.channel("secret-room-\(UUID().uuidString.prefix(6))", options: RealtimeChannelOptions(isPrivate: true))
        do {
            try await ch.subscribe()
            XCTFail("a private channel without a policy must refuse the join")
        } catch RealtimeError.joinFailed(let reason) {
            XCTAssertTrue(reason.contains("Unauthorized"), reason)
        }
        await c.realtime.disconnect()
        try await makeService().auth.admin.deleteUser(session.user.id)
    }
}
