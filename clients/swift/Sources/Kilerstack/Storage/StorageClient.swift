import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

/// Buckets and files (`/storage/v1`).
public struct StorageClient: Sendable {
    let http: HTTPClient
    /// `https://host/p/ref/storage/v1`, without a trailing slash.
    let root: String

    /// Work with the files of one bucket.
    public func from(_ bucket: String) -> StorageFileAPI { StorageFileAPI(storage: self, bucket: bucket) }

    public func listBuckets() async throws -> [Bucket] {
        try decode(try await call(.get, "/bucket"))
    }

    public func getBucket(_ id: String) async throws -> Bucket {
        try decode(try await call(.get, "/bucket/\(URLEncoding.component(id))"))
    }

    public func createBucket(_ id: String, options: BucketOptions = BucketOptions()) async throws {
        _ = try await call(.post, "/bucket", body: bucketBody(id, options))
    }

    public func updateBucket(_ id: String, options: BucketOptions) async throws {
        _ = try await call(.put, "/bucket/\(URLEncoding.component(id))", body: bucketBody(id, options))
    }

    /// Delete every object of a bucket.
    public func emptyBucket(_ id: String) async throws {
        _ = try await call(.post, "/bucket/\(URLEncoding.component(id))/empty", body: [:])
    }

    /// Delete a bucket. The bucket must be empty.
    public func deleteBucket(_ id: String) async throws {
        _ = try await call(.delete, "/bucket/\(URLEncoding.component(id))")
    }

    private func bucketBody(_ id: String, _ o: BucketOptions) -> [String: JSONValue] {
        var b: [String: JSONValue] = ["id": .string(id), "name": .string(id), "public": .bool(o.isPublic)]
        if let v = o.fileSizeLimit { b["file_size_limit"] = .int(v) }
        if let v = o.allowedMimeTypes { b["allowed_mime_types"] = .array(v.map { .string($0) }) }
        return b
    }

    func call(_ method: HTTPMethod, _ path: String, query: [(String, String)] = [], headers: [String: String] = [:],
              body: [String: JSONValue]? = nil) async throws -> Data {
        var h = headers
        if body != nil { h["Content-Type"] = "application/json" }
        let (data, resp) = try await http.send(method, path, query: query, headers: h, body: try body.map { try http.json($0) })
        try Self.check(data, resp)
        return data
    }

    func decode<T: Decodable>(_ data: Data) throws -> T {
        do { return try KilerstackJSON.decoder().decode(T.self, from: data) }
        catch { throw KilerstackError.decoding("\(error)") }
    }

    static func check(_ data: Data, _ resp: HTTPURLResponse) throws {
        guard !(200..<300).contains(resp.statusCode) else { return }
        let o = (try? JSONDecoder().decode([String: JSONValue].self, from: data)) ?? [:]
        let message = o["message"]?.stringValue ?? o["error"]?.stringValue ?? String(data: data.prefix(200), encoding: .utf8) ?? "Request failed"
        throw StorageError(message: message, status: resp.statusCode, error: o["error"]?.stringValue)
    }
}

/// The files of one bucket.
public struct StorageFileAPI: Sendable {
    let storage: StorageClient
    public let bucket: String

    private var base: String { "/object/\(URLEncoding.component(bucket))" }
    private func objectPath(_ path: String) -> String { "\(base)/\(URLEncoding.path(path))" }

    // MARK: Upload

    /// Upload bytes. With `upsert: false` an existing path fails with status 409.
    @discardableResult
    public func upload(_ path: String, data: Data, options: FileOptions = FileOptions()) async throws -> FileUploadResponse {
        try await send(.post, path, data: data, file: nil, options: options)
    }

    /// Upload a local file without loading it into memory.
    @discardableResult
    public func upload(_ path: String, fileURL: URL, options: FileOptions = FileOptions()) async throws -> FileUploadResponse {
        try await send(.post, path, data: nil, file: fileURL, options: options)
    }

    /// Replace the bytes of an existing object.
    @discardableResult
    public func update(_ path: String, data: Data, options: FileOptions = FileOptions()) async throws -> FileUploadResponse {
        try await send(.put, path, data: data, file: nil, options: options)
    }

    private func send(_ method: HTTPMethod, _ path: String, data: Data?, file: URL?, options: FileOptions) async throws -> FileUploadResponse {
        var h = uploadHeaders(path, options, file: file)
        if method == .post, options.upsert { h["x-upsert"] = "true" }
        let (out, resp) = try await storage.http.send(method, objectPath(path), headers: h, body: data, bodyFile: file)
        try StorageClient.check(out, resp)
        let o = (try? JSONDecoder().decode([String: JSONValue].self, from: out)) ?? [:]
        return FileUploadResponse(id: o["Id"]?.stringValue, path: path, fullPath: o["Key"]?.stringValue ?? "\(bucket)/\(path)")
    }

    func uploadHeaders(_ path: String, _ o: FileOptions, file: URL?) -> [String: String] {
        var h: [String: String] = [:]
        let ext = file?.pathExtension.isEmpty == false ? file!.pathExtension : (path as NSString).pathExtension
        h["Content-Type"] = o.contentType ?? MIME.type(forExtension: ext)
        h["Cache-Control"] = Int(o.cacheControl) != nil ? "max-age=\(o.cacheControl)" : o.cacheControl
        if let m = o.metadata, let data = try? JSONEncoder().encode(m) { h["x-metadata"] = data.base64EncodedString() }
        return h
    }

    /// Ask for a one-time upload URL. Give the token to a client that has no session.
    public func createSignedUploadURL(_ path: String, upsert: Bool = false) async throws -> SignedUploadURL {
        let out = try await storage.call(.post, "/object/upload/sign/\(URLEncoding.component(bucket))/\(URLEncoding.path(path))",
                                         headers: upsert ? ["x-upsert": "true"] : [:])
        let o = (try? JSONDecoder().decode([String: JSONValue].self, from: out)) ?? [:]
        guard let rel = o["url"]?.stringValue, let comps = URLComponents(string: rel),
              let token = comps.queryItems?.first(where: { $0.name == "token" })?.value,
              let url = URL(string: storage.root + rel)
        else { throw KilerstackError.decoding("No upload URL in the answer") }
        return SignedUploadURL(url: url, token: token, path: path)
    }

    /// Upload with a token from `createSignedUploadURL`.
    @discardableResult
    public func uploadToSignedURL(_ path: String, token: String, data: Data, options: FileOptions = FileOptions()) async throws -> FileUploadResponse {
        let (out, resp) = try await storage.http.send(.put, "/object/upload/sign/\(URLEncoding.component(bucket))/\(URLEncoding.path(path))",
                                                      query: [("token", token)], headers: uploadHeaders(path, options, file: nil), body: data)
        try StorageClient.check(out, resp)
        let o = (try? JSONDecoder().decode([String: JSONValue].self, from: out)) ?? [:]
        return FileUploadResponse(id: o["Id"]?.stringValue, path: path, fullPath: o["Key"]?.stringValue ?? "\(bucket)/\(path)")
    }

    // MARK: Read

    /// Download an object. With `transform` the server resizes images.
    public func download(_ path: String, transform: TransformOptions? = nil) async throws -> Data {
        if let transform {
            let (out, resp) = try await storage.http.send(.get, "/render/image/authenticated/\(URLEncoding.component(bucket))/\(URLEncoding.path(path))",
                                                          query: transform.queryItems)
            try StorageClient.check(out, resp)
            return out
        }
        let (out, resp) = try await storage.http.send(.get, "/object/authenticated/\(URLEncoding.component(bucket))/\(URLEncoding.path(path))")
        try StorageClient.check(out, resp)
        return out
    }

    /// Read the details of one object.
    public func info(_ path: String) async throws -> FileObject {
        try storage.decode(try await storage.call(.get, "/object/info/\(URLEncoding.component(bucket))/\(URLEncoding.path(path))"))
    }

    public func exists(_ path: String) async throws -> Bool {
        let (out, resp) = try await storage.http.send(.head, "/object/authenticated/\(URLEncoding.component(bucket))/\(URLEncoding.path(path))")
        if resp.statusCode == 200 { return true }
        if resp.statusCode == 400 || resp.statusCode == 404 { return false }
        try StorageClient.check(out, resp)
        return false
    }

    /// List objects. `path` is a folder (a prefix).
    public func list(_ path: String = "", options: ListOptions = ListOptions()) async throws -> [FileObject] {
        var body: [String: JSONValue] = [
            "prefix": .string(path), "limit": .int(options.limit), "offset": .int(options.offset),
            "sortBy": .object(["column": .string(options.sortColumn), "order": .string(options.sortOrder.rawValue)]),
        ]
        if let s = options.search { body["search"] = .string(s) }
        return try storage.decode(try await storage.call(.post, "/object/list/\(URLEncoding.component(bucket))", body: body))
    }

    // MARK: Change

    /// Delete objects. Returns the objects that were deleted.
    @discardableResult
    public func remove(_ paths: [String]) async throws -> [FileObject] {
        try storage.decode(try await storage.call(.delete, base, body: ["prefixes": .array(paths.map { .string($0) })]))
    }

    public func move(from: String, to: String, destinationBucket: String? = nil) async throws {
        var body: [String: JSONValue] = ["bucketId": .string(bucket), "sourceKey": .string(from), "destinationKey": .string(to)]
        if let destinationBucket { body["destinationBucket"] = .string(destinationBucket) }
        _ = try await storage.call(.post, "/object/move", body: body)
    }

    @discardableResult
    public func copy(from: String, to: String, destinationBucket: String? = nil) async throws -> String {
        var body: [String: JSONValue] = ["bucketId": .string(bucket), "sourceKey": .string(from), "destinationKey": .string(to)]
        if let destinationBucket { body["destinationBucket"] = .string(destinationBucket) }
        let out = try await storage.call(.post, "/object/copy", body: body)
        let o = (try? JSONDecoder().decode([String: JSONValue].self, from: out)) ?? [:]
        return o["Key"]?.stringValue ?? "\(destinationBucket ?? bucket)/\(to)"
    }

    // MARK: URLs

    /// The URL of an object in a public bucket. It needs no key. With `transform` it points at the image route.
    public func publicURL(_ path: String, download: String? = nil, forceDownload: Bool = false, transform: TransformOptions? = nil) throws -> URL {
        var q: [(String, String)] = transform?.queryItems ?? []
        if let download { q.append(("download", download)) } else if forceDownload { q.append(("download", "")) }
        let kind = transform == nil ? "object" : "render/image"
        var s = "\(storage.root)/\(kind)/public/\(URLEncoding.component(bucket))/\(URLEncoding.path(path))"
        if !q.isEmpty { s += "?" + URLEncoding.queryString(q).replacingOccurrences(of: "download=&", with: "download&") }
        guard let url = URL(string: s) else { throw KilerstackError.invalidURL(s) }
        return url
    }

    /// A time-limited URL for a private object.
    public func createSignedURL(_ path: String, expiresIn: Int, download: String? = nil, forceDownload: Bool = false,
                                transform: TransformOptions? = nil) async throws -> URL {
        var body: [String: JSONValue] = ["expiresIn": .int(expiresIn)]
        if let transform { body["transform"] = transform.json }
        let out = try await storage.call(.post, "/object/sign/\(URLEncoding.component(bucket))/\(URLEncoding.path(path))", body: body)
        let o = (try? JSONDecoder().decode([String: JSONValue].self, from: out)) ?? [:]
        guard let rel = o["signedURL"]?.stringValue else { throw KilerstackError.decoding("No signedURL in the answer") }
        var s = storage.root + rel
        if let download { s += "&download=\(URLEncoding.query(download))" } else if forceDownload { s += "&download" }
        guard let url = URL(string: s) else { throw KilerstackError.invalidURL(s) }
        return url
    }

    /// Signed URLs for many paths at once.
    public func createSignedURLs(_ paths: [String], expiresIn: Int, download: String? = nil, forceDownload: Bool = false) async throws -> [SignedURLResult] {
        let out = try await storage.call(.post, "/object/sign/\(URLEncoding.component(bucket))",
                                         body: ["expiresIn": .int(expiresIn), "paths": .array(paths.map { .string($0) })])
        let arr = (try? JSONDecoder().decode([JSONValue].self, from: out)) ?? []
        return arr.map { item in
            var url: URL?
            if let rel = item["signedURL"]?.stringValue {
                var s = storage.root + rel
                if let download { s += "&download=\(URLEncoding.query(download))" } else if forceDownload { s += "&download" }
                url = URL(string: s)
            }
            return SignedURLResult(path: item["path"]?.stringValue ?? "", url: url, error: item["error"]?.stringValue)
        }
    }

    /// Start a resumable upload with the TUS protocol. Call `upload` on the result.
    public func resumable(_ path: String, options: FileOptions = FileOptions(), chunkSize: Int = 6 * 1024 * 1024) -> ResumableUpload {
        ResumableUpload(storage: storage, bucket: bucket, path: path, options: options, chunkSize: chunkSize)
    }
}

enum MIME {
    static func type(forExtension ext: String) -> String {
        switch ext.lowercased() {
        case "png": return "image/png"
        case "jpg", "jpeg": return "image/jpeg"
        case "gif": return "image/gif"
        case "webp": return "image/webp"
        case "svg": return "image/svg+xml"
        case "pdf": return "application/pdf"
        case "json": return "application/json"
        case "txt": return "text/plain"
        case "csv": return "text/csv"
        case "html", "htm": return "text/html"
        case "mp4": return "video/mp4"
        case "mov": return "video/quicktime"
        case "mp3": return "audio/mpeg"
        case "wav": return "audio/wav"
        case "zip": return "application/zip"
        default: return "application/octet-stream"
        }
    }
}
