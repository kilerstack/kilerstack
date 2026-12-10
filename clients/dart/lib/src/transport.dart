import 'dart:async';
import 'dart:convert';

import 'package:http/http.dart' as http;

/// A thin wrapper over `package:http`: one place for timeouts and aborts.
class Transport {
  Transport(this.client, {this.timeout = const Duration(seconds: 60)});

  final http.Client client;

  /// The default timeout of a request. Use `null` for none.
  final Duration? timeout;

  /// Send one request and buffer the answer.
  ///
  /// [body] is a `String`, a `List<int>` or `null`. A [Stream] of bytes goes
  /// through [sendStream]. When [abortTrigger] completes, the request aborts.
  Future<http.Response> send(
    String method,
    Uri url, {
    Map<String, String>? headers,
    Object? body,
    Future<void>? abortTrigger,
    Duration? timeout,
  }) async {
    final req = http.AbortableRequest(method, url, abortTrigger: abortTrigger);
    if (headers != null) req.headers.addAll(headers);
    if (body is String) {
      req.body = body;
    } else if (body is List<int>) {
      req.bodyBytes = body;
    } else if (body != null) {
      throw ArgumentError('body must be a String, a List<int> or null');
    }
    return _finish(client.send(req), timeout ?? this.timeout);
  }

  /// Send a request whose body is a byte stream (large uploads).
  Future<http.Response> sendStream(
    String method,
    Uri url,
    Stream<List<int>> body, {
    required int length,
    Map<String, String>? headers,
    Future<void>? abortTrigger,
    Duration? timeout,
  }) async {
    final req =
        http.AbortableStreamedRequest(method, url, abortTrigger: abortTrigger);
    if (headers != null) req.headers.addAll(headers);
    req.contentLength = length;
    // ignore: unawaited_futures
    req.sink.addStream(body).whenComplete(req.sink.close);
    return _finish(client.send(req), timeout ?? this.timeout);
  }

  Future<http.Response> _finish(
      Future<http.StreamedResponse> f, Duration? t) async {
    final streamed = t == null ? await f : await f.timeout(t);
    final res = await http.Response.fromStream(streamed);
    return res;
  }

  void close() => client.close();
}

/// Decode a JSON body. Returns `null` for an empty body or a body that is not JSON.
Object? tryJson(String body) {
  if (body.isEmpty) return null;
  try {
    return jsonDecode(body);
  } on FormatException {
    return null;
  }
}

/// The URL path join used by every service: no double slash.
String joinUrl(String base, String path) {
  final b = base.endsWith('/') ? base.substring(0, base.length - 1) : base;
  final p = path.startsWith('/') ? path : '/$path';
  return '$b$p';
}
