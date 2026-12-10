import Foundation

public struct Bucket: Codable, Sendable, Equatable {
    public var id: String
    public var name: String
    public var owner: String?
    public var isPublic: Bool
    public var fileSizeLimit: Int?
    public var allowedMimeTypes: [String]?
    public var createdAt: Date?
    public var updatedAt: Date?

    enum CodingKeys: String, CodingKey {
        case id, name, owner
        case isPublic = "public"
        case fileSizeLimit = "file_size_limit"
        case allowedMimeTypes = "allowed_mime_types"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        name = (try? c.decode(String.self, forKey: .name)) ?? id
        owner = try? c.decodeIfPresent(String.self, forKey: .owner)
        isPublic = (try? c.decodeIfPresent(Bool.self, forKey: .isPublic)) ?? false
        fileSizeLimit = try? c.decodeIfPresent(Int.self, forKey: .fileSizeLimit)
        allowedMimeTypes = try? c.decodeIfPresent([String].self, forKey: .allowedMimeTypes)
        createdAt = try? c.decodeIfPresent(Date.self, forKey: .createdAt)
        updatedAt = try? c.decodeIfPresent(Date.self, forKey: .updatedAt)
    }
}

public struct BucketOptions: Sendable {
    public var isPublic: Bool
    /// The size limit in bytes of one file.
    public var fileSizeLimit: Int?
    public var allowedMimeTypes: [String]?
    public init(isPublic: Bool = false, fileSizeLimit: Int? = nil, allowedMimeTypes: [String]? = nil) {
        self.isPublic = isPublic; self.fileSizeLimit = fileSizeLimit; self.allowedMimeTypes = allowedMimeTypes
    }
}

public struct FileObject: Codable, Sendable, Equatable {
    public var name: String
    public var id: String?
    public var bucketId: String?
    public var updatedAt: Date?
    public var createdAt: Date?
    public var lastAccessedAt: Date?
    public var metadata: [String: JSONValue]?

    enum CodingKeys: String, CodingKey {
        case name, id, metadata
        case bucketId = "bucket_id"
        case updatedAt = "updated_at"
        case createdAt = "created_at"
        case lastAccessedAt = "last_accessed_at"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        name = try c.decode(String.self, forKey: .name)
        id = try? c.decodeIfPresent(String.self, forKey: .id)
        bucketId = try? c.decodeIfPresent(String.self, forKey: .bucketId)
        updatedAt = try? c.decodeIfPresent(Date.self, forKey: .updatedAt)
        createdAt = try? c.decodeIfPresent(Date.self, forKey: .createdAt)
        lastAccessedAt = try? c.decodeIfPresent(Date.self, forKey: .lastAccessedAt)
        metadata = try? c.decodeIfPresent([String: JSONValue].self, forKey: .metadata)
    }
}

public struct FileOptions: Sendable {
    /// Seconds a cache may keep the file, or a full `Cache-Control` value.
    public var cacheControl: String
    public var contentType: String?
    public var upsert: Bool
    /// Your own metadata for the object.
    public var metadata: [String: JSONValue]?
    public init(cacheControl: String = "3600", contentType: String? = nil, upsert: Bool = false, metadata: [String: JSONValue]? = nil) {
        self.cacheControl = cacheControl; self.contentType = contentType; self.upsert = upsert; self.metadata = metadata
    }
}

public struct FileUploadResponse: Sendable, Equatable {
    public var id: String?
    /// The path you used.
    public var path: String
    /// `bucket/path`.
    public var fullPath: String
}

public enum SortOrder: String, Sendable, Codable { case asc, desc }

public struct ListOptions: Sendable {
    public var limit: Int
    public var offset: Int
    public var sortColumn: String
    public var sortOrder: SortOrder
    public var search: String?
    public init(limit: Int = 100, offset: Int = 0, sortColumn: String = "name", sortOrder: SortOrder = .asc, search: String? = nil) {
        self.limit = limit; self.offset = offset; self.sortColumn = sortColumn; self.sortOrder = sortOrder; self.search = search
    }
}

public enum ResizeMode: String, Sendable { case cover, contain, fill }

/// Image transform options. kilerstack reads JPEG, PNG, GIF and WebP.
public struct TransformOptions: Sendable, Equatable {
    public var width: Int?
    public var height: Int?
    public var resize: ResizeMode?
    /// 20 to 100. Applies to JPEG only.
    public var quality: Int?
    /// The server accepts `origin` only.
    public var format: String?
    public init(width: Int? = nil, height: Int? = nil, resize: ResizeMode? = nil, quality: Int? = nil, format: String? = nil) {
        self.width = width; self.height = height; self.resize = resize; self.quality = quality; self.format = format
    }

    var queryItems: [(String, String)] {
        var q: [(String, String)] = []
        if let width { q.append(("width", String(width))) }
        if let height { q.append(("height", String(height))) }
        if let resize { q.append(("resize", resize.rawValue)) }
        if let quality { q.append(("quality", String(quality))) }
        if let format { q.append(("format", format)) }
        return q
    }

    var json: JSONValue {
        var o: [String: JSONValue] = [:]
        if let width { o["width"] = .int(width) }
        if let height { o["height"] = .int(height) }
        if let resize { o["resize"] = .string(resize.rawValue) }
        if let quality { o["quality"] = .int(quality) }
        if let format { o["format"] = .string(format) }
        return .object(o)
    }
}

public struct SignedURLResult: Sendable, Equatable {
    public var path: String
    public var url: URL?
    public var error: String?
}

public struct SignedUploadURL: Sendable, Equatable {
    public var url: URL
    public var token: String
    public var path: String
}
