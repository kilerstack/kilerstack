import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:http/http.dart' as http;

import '../context.dart';
import '../errors.dart';
import '../transport.dart';
import 'models.dart';
import 'resumable.dart';

/// The Storage service of a project.
class StorageClient {
  StorageClient(this._ctx);

  final Context _ctx;

  /// Work with the files of one bucket.
  StorageFileApi from(String bucketId) => StorageFileApi(_ctx, bucketId);

  Future<List<Bucket>> listBuckets() async {
    final res = await _json('GET', '/bucket') as List;
    return res
        .map((e) => Bucket.fromJson((e as Map).cast<String, dynamic>()))
        .toList();
  }

  Future<Bucket> getBucket(String id) async => Bucket.fromJson(
      ((await _json('GET', '/bucket/${Uri.encodeComponent(id)}')) as Map)
          .cast<String, dynamic>());

  /// Create a bucket. Returns the bucket id.
  Future<String> createBucket(String id,
      [BucketOptions options = const BucketOptions()]) async {
    final res = await _json('POST', '/bucket', body: {
      'id': id,
      'name': id,
      'public': options.public,
      if (options.fileSizeLimit != null)
        'file_size_limit': options.fileSizeLimit,
      if (options.allowedMimeTypes != null)
        'allowed_mime_types': options.allowedMimeTypes,
    }) as Map;
    return (res['name'] as String?) ?? id;
  }

  Future<void> updateBucket(String id, BucketOptions options) async {
    await _json('PUT', '/bucket/${Uri.encodeComponent(id)}', body: {
      'public': options.public,
      if (options.fileSizeLimit != null)
        'file_size_limit': options.fileSizeLimit,
      if (options.allowedMimeTypes != null)
        'allowed_mime_types': options.allowedMimeTypes,
    });
  }

  /// Delete every file of a bucket.
  Future<void> emptyBucket(String id) async {
    await _json('POST', '/bucket/${Uri.encodeComponent(id)}/empty');
  }

  /// Delete a bucket. It must be empty.
  Future<void> deleteBucket(String id) async {
    await _json('DELETE', '/bucket/${Uri.encodeComponent(id)}');
  }

  Future<Object?> _json(String method, String path, {Object? body}) =>
      storageJson(_ctx, method, path, body: body);
}

/// Send a Storage call that answers JSON. Throws [StorageException].
Future<Object?> storageJson(
  Context ctx,
  String method,
  String path, {
  Object? body,
  Map<String, String>? extraHeaders,
  Map<String, Object?>? query,
}) async {
  final headers = await ctx.authHeaders();
  if (extraHeaders != null) headers.addAll(extraHeaders);
  if (body != null) headers['Content-Type'] = 'application/json';
  final res = await ctx.transport.send(
    method,
    ctx.uri('/storage/v1$path', query),
    headers: headers,
    body: body == null ? null : jsonEncode(body),
  );
  if (res.statusCode >= 400) throw storageError(res);
  return tryJson(res.body);
}

StorageException storageError(http.Response res) {
  final json = tryJson(res.body);
  if (json is Map) {
    return StorageException(
        '${json['message'] ?? json['error'] ?? 'Storage request failed'}',
        statusCode: int.tryParse('${json['statusCode'] ?? res.statusCode}') ??
            res.statusCode,
        error: json['error'] as String?);
  }
  return StorageException(
      res.body.isEmpty
          ? 'Storage request failed (${res.statusCode})'
          : res.body,
      statusCode: res.statusCode);
}

/// Encode each segment of an object path and keep the slashes.
String encodeObjectPath(String path) => path
    .split('/')
    .where((s) => s.isNotEmpty)
    .map(Uri.encodeComponent)
    .join('/');

/// The files of one bucket.
class StorageFileApi {
  StorageFileApi(this._ctx, this.bucketId);

  final Context _ctx;
  final String bucketId;

  String get _b => Uri.encodeComponent(bucketId);

  Map<String, String> _uploadHeaders(FileOptions o) => {
        'Content-Type': o.contentType ?? 'application/octet-stream',
        'Cache-Control': RegExp(r'^\d+$').hasMatch(o.cacheControl)
            ? 'max-age=${o.cacheControl}'
            : o.cacheControl,
        'x-upsert': '${o.upsert}',
        if (o.metadata != null)
          'x-metadata': base64.encode(utf8.encode(jsonEncode(o.metadata))),
      };

  Future<String> _put(String method, String path, Uint8List data, FileOptions o,
      {Map<String, Object?>? query}) async {
    final headers = await _ctx.authHeaders();
    headers.addAll(_uploadHeaders(o));
    final res = await _ctx.transport.send(
        method, _ctx.uri('/storage/v1$path', query),
        headers: headers, body: data);
    if (res.statusCode >= 400) throw storageError(res);
    final json = tryJson(res.body);
    return json is Map
        ? '${json['Key'] ?? '$bucketId/${path.split('/').skip(3).join('/')}'}'
        : '';
  }

  /// Upload bytes. Returns the key, `bucket/path`. An existing file fails unless `upsert` is set.
  Future<String> upload(String path, Uint8List data,
          [FileOptions options = const FileOptions()]) =>
      _put('POST', '/object/$_b/${encodeObjectPath(path)}', data, options);

  /// Upload a large file as a stream. [length] is the size in bytes.
  Future<String> uploadStream(String path, Stream<List<int>> data,
      {required int length, FileOptions options = const FileOptions()}) async {
    final headers = await _ctx.authHeaders();
    headers.addAll(_uploadHeaders(options));
    final res = await _ctx.transport.sendStream('POST',
        _ctx.uri('/storage/v1/object/$_b/${encodeObjectPath(path)}'), data,
        length: length, headers: headers, timeout: null);
    if (res.statusCode >= 400) throw storageError(res);
    final json = tryJson(res.body);
    return json is Map ? '${json['Key']}' : '$bucketId/$path';
  }

  /// Replace the bytes of an existing file.
  Future<String> update(String path, Uint8List data,
          [FileOptions options = const FileOptions()]) =>
      _put('PUT', '/object/$_b/${encodeObjectPath(path)}', data, options);

  /// Upload through a signed upload URL (see [createSignedUploadUrl]). This call sends no key.
  Future<String> uploadToSignedUrl(String path, String token, Uint8List data,
      [FileOptions options = const FileOptions()]) async {
    final headers = await _ctx.authHeaders();
    headers.addAll(_uploadHeaders(options));
    final res = await _ctx.transport.send(
        'PUT',
        _ctx.uri('/storage/v1/object/upload/sign/$_b/${encodeObjectPath(path)}',
            {'token': token}),
        headers: headers,
        body: data);
    if (res.statusCode >= 400) throw storageError(res);
    final json = tryJson(res.body);
    return json is Map
        ? '${json['Key'] ?? '$bucketId/$path'}'
        : '$bucketId/$path';
  }

  /// Download a file. With [transform] the server resizes an image first.
  Future<Uint8List> download(String path, {TransformOptions? transform}) async {
    final render = transform != null && !transform.isEmpty;
    final res = await _ctx.transport.send(
      'GET',
      _ctx.uri(
        '/storage/v1/${render ? 'render/image/authenticated' : 'object'}/$_b/${encodeObjectPath(path)}',
        render ? transform.toQuery() : null,
      ),
      headers: await _ctx.authHeaders(),
    );
    if (res.statusCode >= 400) throw storageError(res);
    return res.bodyBytes;
  }

  /// List the files and folders under [path].
  Future<List<FileObject>> list(
      [String path = '', SearchOptions options = const SearchOptions()]) async {
    final res = await storageJson(_ctx, 'POST', '/object/list/$_b', body: {
      'prefix': path.isEmpty || path.endsWith('/') ? path : '$path/',
      'limit': options.limit,
      'offset': options.offset,
      'sortBy': {
        'column': options.sortBy?.column ?? 'name',
        'order': options.sortBy?.order ?? 'asc'
      },
      if (options.search != null) 'search': options.search,
    }) as List;
    return res
        .map((e) => FileObject.fromJson((e as Map).cast<String, dynamic>()))
        .toList();
  }

  /// Delete files. Returns the deleted objects.
  Future<List<FileObject>> remove(List<String> paths) async {
    final res = await storageJson(_ctx, 'DELETE', '/object/$_b',
        body: {'prefixes': paths}) as List;
    return res
        .map((e) => FileObject.fromJson((e as Map).cast<String, dynamic>()))
        .toList();
  }

  /// Move a file, also to another bucket.
  Future<void> move(String from, String to, {String? destinationBucket}) async {
    await storageJson(_ctx, 'POST', '/object/move', body: {
      'bucketId': bucketId,
      'sourceKey': from,
      'destinationKey': to,
      if (destinationBucket != null) 'destinationBucket': destinationBucket,
    });
  }

  /// Copy a file. Returns the key of the copy.
  Future<String> copy(String from, String to,
      {String? destinationBucket}) async {
    final res = await storageJson(_ctx, 'POST', '/object/copy', body: {
      'bucketId': bucketId,
      'sourceKey': from,
      'destinationKey': to,
      if (destinationBucket != null) 'destinationBucket': destinationBucket,
    }) as Map;
    return '${res['Key']}';
  }

  /// The URL of a file in a public bucket. It makes no request.
  String getPublicUrl(String path,
      {TransformOptions? transform,
      bool download = false,
      String? downloadName}) {
    final render = transform != null && !transform.isEmpty;
    var u = _ctx
        .uri(
            '/storage/v1/${render ? 'render/image' : 'object'}/public/$_b/${encodeObjectPath(path)}',
            render ? transform.toQuery() : null)
        .toString();
    if (download || downloadName != null) {
      u +=
          '${u.contains('?') ? '&' : '?'}download=${Uri.encodeQueryComponent(downloadName ?? '')}';
    }
    return u;
  }

  /// A link that works without a key for [expiresIn] seconds.
  Future<String> createSignedUrl(String path, int expiresIn,
      {TransformOptions? transform,
      bool download = false,
      String? downloadName}) async {
    final res = await storageJson(
        _ctx, 'POST', '/object/sign/$_b/${encodeObjectPath(path)}',
        body: {
          'expiresIn': expiresIn,
          if (transform != null && !transform.isEmpty)
            'transform': transform.toJson(),
        }) as Map;
    return _absolute('${res['signedURL']}',
        download: download, downloadName: downloadName);
  }

  /// Signed links for many files. Each item has the link or an error.
  Future<List<SignedUrl>> createSignedUrls(List<String> paths, int expiresIn,
      {bool download = false, String? downloadName}) async {
    final res = await storageJson(_ctx, 'POST', '/object/sign/$_b',
        body: {'expiresIn': expiresIn, 'paths': paths}) as List;
    return res.map((e) {
      final m = (e as Map).cast<String, dynamic>();
      final u = m['signedURL'] as String?;
      return SignedUrl(
        path: '${m['path']}',
        signedUrl: u == null
            ? null
            : _absolute(u, download: download, downloadName: downloadName),
        error: m['error'] as String?,
      );
    }).toList();
  }

  /// Make a URL and a token that let someone without a key upload one file (valid for two hours).
  Future<SignedUploadUrl> createSignedUploadUrl(String path,
      {bool upsert = false}) async {
    final res = await storageJson(
        _ctx, 'POST', '/object/upload/sign/$_b/${encodeObjectPath(path)}',
        extraHeaders: {'x-upsert': '$upsert'}) as Map;
    final rel = '${res['url']}';
    final url = _absolute(rel);
    final token = Uri.parse(url).queryParameters['token'];
    if (token == null) {
      throw const StorageException('No token in the signed upload URL');
    }
    return SignedUploadUrl(signedUrl: url, token: token, path: path);
  }

  /// A resumable (TUS) upload: it sends the file in chunks and can continue after a break.
  ResumableUpload resumable(String path, Uint8List data,
          {FileOptions options = const FileOptions(),
          int chunkSize = 6 * 1024 * 1024}) =>
      ResumableUpload(_ctx,
          bucketId: bucketId,
          path: path,
          data: data,
          options: options,
          chunkSize: chunkSize);

  String _absolute(String rel, {bool download = false, String? downloadName}) {
    var u = '${_ctx.url}/storage/v1$rel';
    if (download || downloadName != null) {
      u +=
          '${u.contains('?') ? '&' : '?'}download=${Uri.encodeQueryComponent(downloadName ?? '')}';
    }
    return u;
  }
}
