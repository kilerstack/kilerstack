import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:http/http.dart' as http;

import 'context.dart';
import 'errors.dart';
import 'transport.dart';

/// The answer of an Edge Function.
class FunctionResponse {
  const FunctionResponse(
      {required this.status, required this.data, required this.headers});

  final int status;

  /// Decoded by `Content-Type`: JSON becomes a `Map` or `List`, text a `String`, anything else a `Uint8List`.
  final Object? data;
  final Map<String, String> headers;
}

enum HttpMethod { get, post, put, patch, delete }

/// Edge Functions of a project.
class FunctionsClient {
  FunctionsClient(this._ctx);

  final Context _ctx;

  /// Call a function.
  ///
  /// [body] may be a `Map` or a `List` (sent as JSON), a `String` (text) or a `Uint8List` (binary).
  /// A non-2xx answer throws [FunctionException].
  Future<FunctionResponse> invoke(
    String name, {
    Object? body,
    Map<String, String>? headers,
    HttpMethod method = HttpMethod.post,
    Map<String, String>? queryParameters,
    Future<void>? abortTrigger,
    Duration? timeout,
  }) async {
    final h = await _ctx.authHeaders();
    Object? payload;
    if (body is Uint8List) {
      h['Content-Type'] = 'application/octet-stream';
      payload = body;
    } else if (body is String) {
      h['Content-Type'] = 'text/plain';
      payload = body;
    } else if (body != null) {
      h['Content-Type'] = 'application/json';
      payload = jsonEncode(body);
    }
    if (headers != null) h.addAll(headers);
    final res = await _ctx.transport.send(
      method.name.toUpperCase(),
      _ctx.uri('/functions/v1/${Uri.encodeComponent(name)}', queryParameters),
      headers: h,
      body: payload,
      abortTrigger: abortTrigger,
      timeout: timeout,
    );
    final data = _decode(res);
    if (res.headers['x-relay-error'] == 'true') {
      throw FunctionRelayException(res.statusCode,
          details: data, reasonPhrase: res.reasonPhrase);
    }
    if (res.statusCode < 200 || res.statusCode >= 300) {
      throw FunctionException(res.statusCode,
          details: data, reasonPhrase: res.reasonPhrase);
    }
    return FunctionResponse(
        status: res.statusCode, data: data, headers: res.headers);
  }

  Object? _decode(http.Response res) {
    final type = (res.headers['content-type'] ?? 'text/plain')
        .split(';')
        .first
        .trim()
        .toLowerCase();
    if (type == 'application/json' || type.endsWith('+json')) {
      return res.body.isEmpty ? null : tryJson(res.body) ?? res.body;
    }
    if (type.startsWith('text/')) return res.body;
    return res.bodyBytes;
  }
}
