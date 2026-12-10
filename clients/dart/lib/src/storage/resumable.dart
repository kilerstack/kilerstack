import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:http/http.dart' as http;

import '../context.dart';
import '../errors.dart';
import 'models.dart';
import 'storage_client.dart' show storageError;

/// A resumable upload with the TUS 1.0.0 protocol.
///
/// ```dart
/// final up = client.storage.from('videos').resumable('a/b.mp4', bytes)
///   ..onProgress = (sent, total) => print('$sent / $total');
/// try {
///   await up.start();
/// } catch (_) {
///   await up.start(); // asks the server how far it got and sends the rest
/// }
/// ```
class ResumableUpload {
  ResumableUpload(
    this._ctx, {
    required this.bucketId,
    required this.path,
    required this.data,
    required this.options,
    required this.chunkSize,
  });

  final Context _ctx;
  final String bucketId;
  final String path;
  final Uint8List data;
  final FileOptions options;
  final int chunkSize;

  /// Called after each chunk with the sent and the total bytes.
  void Function(int sent, int total)? onProgress;

  /// The upload URL after the first call to [start].
  Uri? uploadUrl;

  /// The bytes the server has.
  int offset = 0;

  Uri get _endpoint => _ctx.uri('/storage/v1/upload/resumable');

  Future<Map<String, String>> _headers() async => {
        ...await _ctx.authHeaders(),
        'Tus-Resumable': '1.0.0',
      };

  String _meta(String v) => base64.encode(utf8.encode(v));

  /// Send the file. Call it again after an error to continue.
  Future<void> start({int retriesPerChunk = 2}) async {
    if (uploadUrl == null) {
      await _create();
    } else {
      await _syncOffset();
    }
    while (offset < data.length) {
      final end = (offset + chunkSize).clamp(0, data.length);
      var attempt = 0;
      while (true) {
        try {
          await _patch(end);
          break;
        } on StorageException {
          rethrow;
        } catch (_) {
          if (++attempt > retriesPerChunk) rethrow;
          await _syncOffset();
          if (offset >= end) break;
        }
      }
      onProgress?.call(offset, data.length);
    }
  }

  Future<void> _create() async {
    final headers = await _headers();
    headers.addAll({
      'Upload-Length': '${data.length}',
      'Upload-Metadata': [
        'bucketName ${_meta(bucketId)}',
        'objectName ${_meta(path)}',
        'contentType ${_meta(options.contentType ?? 'application/octet-stream')}',
        'cacheControl ${_meta(RegExp(r'^\d+$').hasMatch(options.cacheControl) ? 'max-age=${options.cacheControl}' : options.cacheControl)}',
        if (options.metadata != null)
          'metadata ${_meta(jsonEncode(options.metadata))}',
      ].join(','),
      'x-upsert': '${options.upsert}',
    });
    final res = await _ctx.transport.send('POST', _endpoint, headers: headers);
    if (res.statusCode != 201) throw storageError(res);
    final loc = res.headers['location'];
    if (loc == null) {
      throw const StorageException('The server sent no upload location');
    }
    uploadUrl = _endpoint.resolve(loc);
    offset = 0;
  }

  Future<void> _syncOffset() async {
    final res = await _ctx.transport
        .send('HEAD', uploadUrl!, headers: await _headers());
    if (res.statusCode >= 400) throw _tusError(res);
    offset = int.tryParse(res.headers['upload-offset'] ?? '') ?? offset;
  }

  Future<void> _patch(int end) async {
    final headers = await _headers();
    headers.addAll({
      'Content-Type': 'application/offset+octet-stream',
      'Upload-Offset': '$offset'
    });
    final res = await _ctx.transport.send('PATCH', uploadUrl!,
        headers: headers, body: Uint8List.sublistView(data, offset, end));
    if (res.statusCode >= 400) throw _tusError(res);
    offset = int.tryParse(res.headers['upload-offset'] ?? '') ?? end;
  }

  StorageException _tusError(http.Response res) {
    // 4xx answers are final: a retry cannot fix them.
    return storageError(res);
  }
}
