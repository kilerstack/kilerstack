/// A storage bucket.
class Bucket {
  const Bucket({
    required this.id,
    required this.name,
    required this.public,
    this.owner,
    this.fileSizeLimit,
    this.allowedMimeTypes,
    this.createdAt,
    this.updatedAt,
  });

  factory Bucket.fromJson(Map<String, dynamic> j) => Bucket(
        id: j['id'] as String,
        name: (j['name'] as String?) ?? j['id'] as String,
        public: j['public'] == true,
        owner: j['owner'] as String?,
        fileSizeLimit: (j['file_size_limit'] as num?)?.toInt(),
        allowedMimeTypes: (j['allowed_mime_types'] as List?)?.cast<String>(),
        createdAt: j['created_at'] as String?,
        updatedAt: j['updated_at'] as String?,
      );

  final String id;
  final String name;
  final bool public;
  final String? owner;

  /// The size limit in bytes, or `null` for the server default.
  final int? fileSizeLimit;
  final List<String>? allowedMimeTypes;
  final String? createdAt;
  final String? updatedAt;
}

/// Settings for `createBucket` and `updateBucket`.
class BucketOptions {
  const BucketOptions(
      {this.public = false, this.fileSizeLimit, this.allowedMimeTypes});

  final bool public;

  /// Bytes. Use `null` for no limit of your own.
  final int? fileSizeLimit;
  final List<String>? allowedMimeTypes;
}

/// A file or a folder in a list.
class FileObject {
  const FileObject({
    required this.name,
    this.id,
    this.updatedAt,
    this.createdAt,
    this.lastAccessedAt,
    this.metadata,
    this.bucketId,
  });

  factory FileObject.fromJson(Map<String, dynamic> j) => FileObject(
        name: j['name'] as String,
        id: j['id'] as String?,
        updatedAt: j['updated_at'] as String?,
        createdAt: j['created_at'] as String?,
        lastAccessedAt: j['last_accessed_at'] as String?,
        metadata: (j['metadata'] as Map?)?.cast<String, dynamic>(),
        bucketId: j['bucket_id'] as String?,
      );

  final String name;

  /// `null` for a folder.
  final String? id;
  final String? updatedAt;
  final String? createdAt;
  final String? lastAccessedAt;
  final Map<String, dynamic>? metadata;
  final String? bucketId;
}

/// Options of an upload.
class FileOptions {
  const FileOptions({
    this.cacheControl = '3600',
    this.upsert = false,
    this.contentType,
    this.metadata,
  });

  /// Seconds (`3600`) or a full header value (`max-age=60`).
  final String cacheControl;

  /// Replace an existing file instead of failing.
  final bool upsert;

  /// For example `image/png`. The default is `application/octet-stream`.
  final String? contentType;

  /// Your own metadata of the object.
  final Map<String, dynamic>? metadata;
}

/// How an image fits into width and height.
enum ResizeMode { cover, contain, fill }

/// Image transform. Needs a bucket with images and a server with image transforms.
class TransformOptions {
  const TransformOptions(
      {this.width, this.height, this.resize, this.quality, this.format});

  final int? width;
  final int? height;
  final ResizeMode? resize;

  /// 20 to 100. The server default is 80.
  final int? quality;

  /// `origin` is the only value the server accepts today.
  final String? format;

  Map<String, String> toQuery() => {
        if (width != null) 'width': '$width',
        if (height != null) 'height': '$height',
        if (resize != null) 'resize': resize!.name,
        if (quality != null) 'quality': '$quality',
        if (format != null) 'format': format!,
      };

  Map<String, dynamic> toJson() => {
        if (width != null) 'width': width,
        if (height != null) 'height': height,
        if (resize != null) 'resize': resize!.name,
        if (quality != null) 'quality': quality,
        if (format != null) 'format': format,
      };

  bool get isEmpty => toQuery().isEmpty;
}

/// Options of `list`.
class SearchOptions {
  const SearchOptions(
      {this.limit = 100, this.offset = 0, this.sortBy, this.search});

  final int limit;
  final int offset;
  final SortBy? sortBy;

  /// Only names that contain this text.
  final String? search;
}

class SortBy {
  const SortBy({this.column = 'name', this.order = 'asc'});

  final String column;
  final String order;
}

/// The answer of `createSignedUrls`, one per path.
class SignedUrl {
  const SignedUrl({required this.path, this.signedUrl, this.error});

  final String path;
  final String? signedUrl;
  final String? error;
}

/// An upload URL for a client that has no key.
class SignedUploadUrl {
  const SignedUploadUrl(
      {required this.signedUrl, required this.token, required this.path});

  final String signedUrl;
  final String token;
  final String path;
}
