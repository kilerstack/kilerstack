import XCTest
@testable import Kilerstack

final class StorageTests: XCTestCase {
    func client(_ handler: @escaping @Sendable (URLRequest) -> MockTransport.Answer) throws -> (KilerstackClient, MockTransport) {
        let mock = MockTransport()
        mock.handler = handler
        return (try makeClient(mock), mock)
    }

    func testBuckets() async throws {
        let (c, mock) = try client { req in
            switch (req.httpMethod!, req.path) {
            case ("GET", "/p/abc123/storage/v1/bucket"):
                return .init(200, json: #"[{"id":"a","name":"a","public":true,"file_size_limit":1000,"allowed_mime_types":["image/png"],"created_at":"2024-05-01T10:00:00.000Z"}]"#)
            case ("GET", _): return .init(200, json: #"{"id":"a","name":"a","public":false}"#)
            default: return .init(200, json: #"{"message":"Successfully created"}"#)
            }
        }
        let list = try await c.storage.listBuckets()
        XCTAssertEqual(list.first?.isPublic, true)
        XCTAssertEqual(list.first?.fileSizeLimit, 1000)
        XCTAssertEqual(list.first?.allowedMimeTypes, ["image/png"])
        let b = try await c.storage.getBucket("a")
        XCTAssertFalse(b.isPublic)
        try await c.storage.createBucket("pics", options: BucketOptions(isPublic: true, fileSizeLimit: 5, allowedMimeTypes: ["image/*"]))
        XCTAssertEqual(mock.last.httpMethod, "POST")
        XCTAssertEqual(mock.last.bodyJSON["public"]?.boolValue, true)
        XCTAssertEqual(mock.last.bodyJSON["file_size_limit"]?.intValue, 5)
        XCTAssertEqual(mock.last.bodyJSON["allowed_mime_types"]?[0]?.stringValue, "image/*")
        try await c.storage.updateBucket("pics", options: BucketOptions(isPublic: false))
        XCTAssertEqual(mock.last.httpMethod, "PUT")
        try await c.storage.emptyBucket("pics")
        XCTAssertEqual(mock.last.path, "/p/abc123/storage/v1/bucket/pics/empty")
        try await c.storage.deleteBucket("pics")
        XCTAssertEqual(mock.last.httpMethod, "DELETE")
    }

    func testUploadHeadersAndResponse() async throws {
        let (c, mock) = try client { _ in .init(200, json: #"{"Id":"obj-1","Key":"pics/ada/face.png"}"#) }
        let r = try await c.storage.from("pics").upload("ada/face.png", data: Data([1, 2, 3]),
                                                        options: FileOptions(cacheControl: "60", upsert: true, metadata: ["k": "v"]))
        XCTAssertEqual(mock.last.httpMethod, "POST")
        XCTAssertEqual(mock.last.path, "/p/abc123/storage/v1/object/pics/ada/face.png")
        XCTAssertEqual(mock.last.header("Content-Type"), "image/png")
        XCTAssertEqual(mock.last.header("Cache-Control"), "max-age=60")
        XCTAssertEqual(mock.last.header("x-upsert"), "true")
        XCTAssertNotNil(mock.last.header("x-metadata"))
        XCTAssertEqual(mock.last.httpBody, Data([1, 2, 3]))
        XCTAssertEqual(r.id, "obj-1")
        XCTAssertEqual(r.fullPath, "pics/ada/face.png")
        _ = try await c.storage.from("pics").update("ada/face.png", data: Data([9]), options: FileOptions(contentType: "image/x-custom"))
        XCTAssertEqual(mock.last.httpMethod, "PUT")
        XCTAssertEqual(mock.last.header("Content-Type"), "image/x-custom")
    }

    func testUploadFileStreamsFromDisk() async throws {
        let (c, mock) = try client { _ in .init(200, json: #"{"Id":"x","Key":"b/f.txt"}"#) }
        let url = FileManager.default.temporaryDirectory.appendingPathComponent("kilerstack-\(UUID().uuidString).txt")
        try Data("hello".utf8).write(to: url)
        defer { try? FileManager.default.removeItem(at: url) }
        _ = try await c.storage.from("b").upload("f.txt", fileURL: url)
        XCTAssertEqual(mock.bodyFiles.last ?? nil, url)
        XCTAssertNil(mock.last.httpBody)
        XCTAssertEqual(mock.last.header("Content-Type"), "text/plain")
    }

    func testUploadErrorMapsToStorageError() async throws {
        let (c, _) = try client { _ in .init(409, json: #"{"statusCode":"409","error":"Duplicate","message":"The resource already exists"}"#) }
        do {
            try await c.storage.from("b").upload("f", data: Data())
            XCTFail("expected an error")
        } catch let e as StorageError {
            XCTAssertEqual(e.status, 409)
            XCTAssertEqual(e.message, "The resource already exists")
            XCTAssertEqual(e.error, "Duplicate")
        }
    }

    func testDownloadAndTransform() async throws {
        let (c, mock) = try client { _ in .init(200, json: "bytes") }
        let d = try await c.storage.from("b").download("a b/c.png")
        XCTAssertEqual(String(data: d, encoding: .utf8), "bytes")
        XCTAssertEqual(mock.last.path, "/p/abc123/storage/v1/object/authenticated/b/a b/c.png")
        XCTAssertTrue(mock.last.url!.absoluteString.contains("a%20b/c.png"))
        _ = try await c.storage.from("b").download("c.png", transform: TransformOptions(width: 100, height: 50, resize: .contain, quality: 70))
        XCTAssertEqual(mock.last.path, "/p/abc123/storage/v1/render/image/authenticated/b/c.png")
        XCTAssertEqual(mock.last.query("width"), "100")
        XCTAssertEqual(mock.last.query("resize"), "contain")
        XCTAssertEqual(mock.last.query("quality"), "70")
    }

    func testListBody() async throws {
        let (c, mock) = try client { _ in .init(200, json: #"[{"name":"a.png","id":"1","updated_at":"2024-05-01T10:00:00.000Z","metadata":{"size":3}},{"name":"folder","id":null}]"#) }
        let items = try await c.storage.from("b").list("ada", options: ListOptions(limit: 10, offset: 5, sortColumn: "created_at", sortOrder: .desc, search: "a"))
        XCTAssertEqual(mock.last.path, "/p/abc123/storage/v1/object/list/b")
        XCTAssertEqual(mock.last.bodyJSON["prefix"]?.stringValue, "ada")
        XCTAssertEqual(mock.last.bodyJSON["limit"]?.intValue, 10)
        XCTAssertEqual(mock.last.bodyJSON["offset"]?.intValue, 5)
        XCTAssertEqual(mock.last.bodyJSON["sortBy"]?["order"]?.stringValue, "desc")
        XCTAssertEqual(mock.last.bodyJSON["search"]?.stringValue, "a")
        XCTAssertEqual(items.count, 2)
        XCTAssertEqual(items[0].metadata?["size"]?.intValue, 3)
    }

    func testRemoveMoveCopy() async throws {
        let (c, mock) = try client { req in
            req.path.hasSuffix("/copy") ? .init(200, json: #"{"Key":"b/new.png"}"#) : .init(200, json: #"[{"name":"a.png"}]"#)
        }
        let removed = try await c.storage.from("b").remove(["a.png", "b.png"])
        XCTAssertEqual(mock.requests.last?.httpMethod, "DELETE")
        XCTAssertEqual(mock.last.bodyJSON["prefixes"]?.arrayValue?.count, 2)
        XCTAssertEqual(removed.first?.name, "a.png")
        try await c.storage.from("b").move(from: "a", to: "z", destinationBucket: "other")
        XCTAssertEqual(mock.last.path, "/p/abc123/storage/v1/object/move")
        XCTAssertEqual(mock.last.bodyJSON["sourceKey"]?.stringValue, "a")
        XCTAssertEqual(mock.last.bodyJSON["destinationBucket"]?.stringValue, "other")
        let key = try await c.storage.from("b").copy(from: "a", to: "new.png")
        XCTAssertEqual(key, "b/new.png")
    }

    func testPublicURLs() throws {
        let (c, _) = try client { _ in .init() }
        let f = c.storage.from("pics")
        XCTAssertEqual(try f.publicURL("a/b c.png").absoluteString, "http://localhost:8000/p/abc123/storage/v1/object/public/pics/a/b%20c.png")
        XCTAssertEqual(try f.publicURL("a.png", download: "me.png").absoluteString.hasSuffix("?download=me.png"), true)
        let t = try f.publicURL("a.png", transform: TransformOptions(width: 200, height: 100, resize: .cover))
        XCTAssertEqual(t.absoluteString, "http://localhost:8000/p/abc123/storage/v1/render/image/public/pics/a.png?width=200&height=100&resize=cover")
    }

    func testSignedURLs() async throws {
        let (c, mock) = try client { req in
            if req.path.hasSuffix("/sign/b") {
                return .init(200, json: #"[{"path":"a","signedURL":"/object/sign/b/a?token=T1"},{"path":"x","signedURL":null,"error":"Object not found"}]"#)
            }
            return .init(200, json: #"{"signedURL":"/object/sign/b/a.png?token=T"}"#)
        }
        let u = try await c.storage.from("b").createSignedURL("a.png", expiresIn: 60, download: "x.png")
        XCTAssertEqual(mock.last.bodyJSON["expiresIn"]?.intValue, 60)
        XCTAssertEqual(u.absoluteString, "http://localhost:8000/p/abc123/storage/v1/object/sign/b/a.png?token=T&download=x.png")
        _ = try await c.storage.from("b").createSignedURL("a.png", expiresIn: 60, transform: TransformOptions(width: 10))
        XCTAssertEqual(mock.last.bodyJSON["transform"]?["width"]?.intValue, 10)
        let many = try await c.storage.from("b").createSignedURLs(["a", "x"], expiresIn: 30)
        XCTAssertEqual(many[0].url?.absoluteString, "http://localhost:8000/p/abc123/storage/v1/object/sign/b/a?token=T1")
        XCTAssertEqual(many[1].error, "Object not found")
        XCTAssertNil(many[1].url)
    }

    func testSignedUploadURL() async throws {
        let (c, mock) = try client { req in
            req.httpMethod == "POST"
                ? .init(200, json: #"{"url":"/object/upload/sign/b/up.txt?token=TOK"}"#)
                : .init(200, json: #"{"Id":"i","Key":"b/up.txt"}"#)
        }
        let s = try await c.storage.from("b").createSignedUploadURL("up.txt", upsert: true)
        XCTAssertEqual(s.token, "TOK")
        XCTAssertEqual(mock.last.header("x-upsert"), "true")
        let r = try await c.storage.from("b").uploadToSignedURL("up.txt", token: s.token, data: Data("x".utf8))
        XCTAssertEqual(mock.last.httpMethod, "PUT")
        XCTAssertEqual(mock.last.query("token"), "TOK")
        XCTAssertEqual(r.fullPath, "b/up.txt")
    }

    func testResumableUploadFlow() async throws {
        let offset = Locked(0)
        let (c, mock) = try client { req in
            switch req.httpMethod! {
            case "POST":
                return .init(201, headers: ["Location": "http://localhost:8000/p/abc123/storage/v1/upload/resumable/UP1"])
            case "PATCH":
                let n = req.httpBody?.count ?? 0
                let o = offset.withLock { $0 += n; return $0 }
                return .init(204, headers: ["Upload-Offset": String(o)])
            default:
                return .init(200, headers: ["Upload-Offset": String(offset.current)])
            }
        }
        let progress = Locked<[Int]>([])
        let up = c.storage.from("b").resumable("big.bin", options: FileOptions(upsert: true), chunkSize: 4)
        _ = try await up.upload(.data(Data(repeating: 7, count: 10))) { sent, _ in progress.withLock { $0.append(sent) } }
        let reqs = mock.requests
        XCTAssertEqual(reqs.map(\.httpMethod), ["POST", "PATCH", "PATCH", "PATCH"])
        XCTAssertEqual(reqs[0].header("Upload-Length"), "10")
        XCTAssertEqual(reqs[0].header("Tus-Resumable"), "1.0.0")
        XCTAssertEqual(reqs[0].header("x-upsert"), "true")
        let meta = reqs[0].header("Upload-Metadata") ?? ""
        XCTAssertTrue(meta.contains("bucketName " + Data("b".utf8).base64EncodedString()))
        XCTAssertTrue(meta.contains("objectName " + Data("big.bin".utf8).base64EncodedString()))
        XCTAssertEqual(reqs.dropFirst().map { $0.header("Upload-Offset") }, ["0", "4", "8"])
        XCTAssertEqual(reqs[1].header("Content-Type"), "application/offset+octet-stream")
        XCTAssertEqual(progress.current, [4, 8, 10])
    }

    func testResumableUploadWithARelativeLocation() async throws {
        let (c, mock) = try client { req in
            switch req.httpMethod! {
            case "POST": return .init(201, headers: ["Location": "resumable/ABC"])
            default: return .init(204, headers: ["Upload-Offset": "3"])
            }
        }
        _ = try await c.storage.from("b").resumable("a.bin").upload(.data(Data([1, 2, 3])))
        XCTAssertEqual(mock.requests.last?.url?.absoluteString, "http://localhost:8000/p/abc123/storage/v1/upload/resumable/ABC")
    }

    func testExistsAndInfo() async throws {
        let (c, _) = try client { req in
            if req.httpMethod == "HEAD" { return .init(req.path.hasSuffix("yes.png") ? 200 : 400) }
            return .init(200, json: #"{"name":"yes.png","id":"1","bucket_id":"b"}"#)
        }
        let ok = try await c.storage.from("b").exists("yes.png")
        let no = try await c.storage.from("b").exists("no.png")
        XCTAssertTrue(ok)
        XCTAssertFalse(no)
        let info = try await c.storage.from("b").info("yes.png")
        XCTAssertEqual(info.bucketId, "b")
    }
}

final class FunctionsTests: XCTestCase {
    func testInvokeJSON() async throws {
        let mock = MockTransport()
        mock.handler = { _ in .init(200, json: #"{"ok":true,"n":2}"#, headers: ["Content-Type": "application/json"]) }
        let c = try makeClient(mock)
        struct Out: Decodable { var ok: Bool; var n: Int }
        let r = try await c.functions.invoke("hello world", headers: ["x-a": "1"], body: .json(["name": "Ada"]))
        XCTAssertTrue(mock.last.url!.absoluteString.hasSuffix("/p/abc123/functions/v1/hello%20world"))
        XCTAssertEqual(mock.last.httpMethod, "POST")
        XCTAssertEqual(mock.last.header("Content-Type"), "application/json")
        XCTAssertEqual(mock.last.header("x-a"), "1")
        XCTAssertEqual(mock.last.bodyJSON["name"]?.stringValue, "Ada")
        XCTAssertEqual(try r.value(Out.self).n, 2)
        XCTAssertEqual(r.contentType, "application/json")
        struct In: Encodable { var name: String }
        let out: Out = try await c.functions.invoke("hello", body: In(name: "x"))
        XCTAssertTrue(out.ok)
    }

    func testInvokeTextBinaryAndMethod() async throws {
        let mock = MockTransport()
        mock.handler = { _ in .init(200, json: "pong") }
        let c = try makeClient(mock)
        let r = try await c.functions.invoke("p", method: .get)
        XCTAssertEqual(mock.last.httpMethod, "GET")
        XCTAssertEqual(r.text, "pong")
        _ = try await c.functions.invoke("p", body: .text("hi"))
        XCTAssertEqual(mock.last.header("Content-Type"), "text/plain")
        _ = try await c.functions.invoke("p", body: .data(Data([1, 2]), contentType: "application/octet-stream"))
        XCTAssertEqual(mock.last.httpBody, Data([1, 2]))
    }

    func testErrors() async throws {
        let mock = MockTransport()
        mock.handler = { _ in .init(500, json: #"{"error":"boom"}"#) }
        let c = try makeClient(mock)
        do { _ = try await c.functions.invoke("f"); XCTFail() } catch FunctionsError.httpError(let status, let data) {
            XCTAssertEqual(status, 500)
            XCTAssertTrue(String(data: data, encoding: .utf8)!.contains("boom"))
        }
        mock.handler = { _ in .init(503, json: "worker failed", headers: ["x-relay-error": "true"]) }
        do { _ = try await c.functions.invoke("f"); XCTFail() } catch FunctionsError.relayError(let status, _) { XCTAssertEqual(status, 503) }
    }
}
