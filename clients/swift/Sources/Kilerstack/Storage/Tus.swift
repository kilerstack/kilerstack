import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

/// Where a resumable upload reads its bytes.
public enum ResumableSource: Sendable {
    case data(Data)
    case file(URL)
}

/// A resumable upload with the TUS 1.0.0 protocol. Create it with `storage.from("bucket").resumable("path")`.
public struct ResumableUpload: Sendable {
    let storage: StorageClient
    let bucket: String
    let path: String
    let options: FileOptions
    let chunkSize: Int

    /// How many times one chunk is tried again after a network error.
    public var retries = 3

    init(storage: StorageClient, bucket: String, path: String, options: FileOptions, chunkSize: Int) {
        self.storage = storage; self.bucket = bucket; self.path = path; self.options = options; self.chunkSize = max(1, chunkSize)
    }

    private var endpoint: String { "/upload/resumable" }

    /// Upload everything. `progress` gets the bytes sent and the total.
    /// Pass `resumeFrom` (a URL from an earlier try) to continue an upload.
    @discardableResult
    public func upload(_ source: ResumableSource, resumeFrom location: URL? = nil,
                       progress: (@Sendable (Int, Int) -> Void)? = nil) async throws -> FileUploadResponse {
        let total: Int
        switch source {
        case .data(let d): total = d.count
        case .file(let u):
            let attrs = try FileManager.default.attributesOfItem(atPath: u.path)
            total = (attrs[.size] as? NSNumber)?.intValue ?? 0
        }
        let loc: URL
        var offset = 0
        if let location {
            loc = location
            offset = try await currentOffset(loc)
        } else {
            loc = try await create(total: total)
        }
        let reader = try ChunkReader(source)
        defer { reader.close() }
        var attempt = 0
        while offset < total {
            try Task.checkCancellation()
            let chunk = try reader.read(offset: offset, length: min(chunkSize, total - offset))
            do {
                offset = try await patch(loc, offset: offset, chunk: chunk)
                attempt = 0
                progress?(offset, total)
            } catch is URLError where attempt < retries {
                attempt += 1
                try await Task.sleep(nanoseconds: UInt64(attempt) * 500_000_000)
                // Ask the server where it stopped, then continue from there.
                offset = (try? await currentOffset(loc)) ?? offset
            }
        }
        if total == 0 { progress?(0, 0) }
        return FileUploadResponse(id: nil, path: path, fullPath: "\(bucket)/\(path)")
    }

    /// Start an upload on the server and return its URL. Keep the URL to resume later.
    public func create(total: Int) async throws -> URL {
        var meta: [(String, String)] = [("bucketName", bucket), ("objectName", path)]
        meta.append(("contentType", options.contentType ?? MIME.type(forExtension: (path as NSString).pathExtension)))
        let cc = Int(options.cacheControl) != nil ? "max-age=\(options.cacheControl)" : options.cacheControl
        meta.append(("cacheControl", cc))
        let encoded = meta.map { "\($0.0) \(Data($0.1.utf8).base64EncodedString())" }.joined(separator: ",")
        var h = ["Tus-Resumable": "1.0.0", "Upload-Length": String(total), "Upload-Metadata": encoded]
        if options.upsert { h["x-upsert"] = "true" }
        let (data, resp) = try await storage.http.send(.post, endpoint, headers: h)
        try StorageClient.check(data, resp)
        guard let location = resp.header("Location") else { throw KilerstackError.decoding("The server sent no Location header") }
        return try resolve(location)
    }

    func currentOffset(_ location: URL) async throws -> Int {
        let req = try await storage.http.makeRequest(.head, "", headers: ["Tus-Resumable": "1.0.0"])
        var r = req
        r.url = location
        let (data, resp) = try await storage.http.transport.send(r, bodyFile: nil)
        try StorageClient.check(data, resp)
        return resp.header("Upload-Offset").flatMap(Int.init) ?? 0
    }

    private func patch(_ location: URL, offset: Int, chunk: Data) async throws -> Int {
        var r = try await storage.http.makeRequest(.patch, "", headers: [
            "Tus-Resumable": "1.0.0", "Content-Type": "application/offset+octet-stream", "Upload-Offset": String(offset),
        ], body: chunk)
        r.url = location
        let (data, resp) = try await storage.http.transport.send(r, bodyFile: nil)
        try StorageClient.check(data, resp)
        return resp.header("Upload-Offset").flatMap(Int.init) ?? (offset + chunk.count)
    }

    /// The server may send a relative `Location`. It is relative to the URL that created the upload.
    private func resolve(_ location: String) throws -> URL {
        if let u = URL(string: location), u.scheme != nil { return u }
        guard let base = URL(string: storage.http.baseURL + endpoint), let u = URL(string: location, relativeTo: base) else {
            throw KilerstackError.invalidURL(location)
        }
        return u.absoluteURL
    }
}

private final class ChunkReader: @unchecked Sendable {
    private let data: Data?
    private let handle: FileHandle?

    init(_ source: ResumableSource) throws {
        switch source {
        case .data(let d): data = d; handle = nil
        case .file(let u): data = nil; handle = try FileHandle(forReadingFrom: u)
        }
    }

    func read(offset: Int, length: Int) throws -> Data {
        if let data { return data.subdata(in: offset..<(offset + length)) }
        try handle?.seek(toOffset: UInt64(offset))
        return try handle?.read(upToCount: length) ?? Data()
    }

    func close() { try? handle?.close() }
}
