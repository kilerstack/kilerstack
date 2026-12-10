import 'transport.dart';

/// The library version, sent as `X-Client-Info`.
const clientInfo = 'kilerstack-dart/0.1.0';

/// What every service client shares: the project URL, the key, the transport
/// and the way to find the current access token.
class Context {
  Context({
    required this.url,
    required this.key,
    required this.transport,
    this.headers = const {},
    this.accessToken,
  });

  /// The project URL without a trailing slash.
  final String url;

  /// The anon or service_role key. Never logged.
  final String key;
  final Transport transport;

  /// Extra headers for every request.
  final Map<String, String> headers;

  /// Returns the access token of the session, or `null` without one.
  final Future<String?> Function()? accessToken;

  /// Headers with `apikey` and a Bearer token. [jwt] wins over the session token.
  Future<Map<String, String>> authHeaders(
      {String? jwt, bool useKeyAsToken = false}) async {
    final token =
        useKeyAsToken ? key : (jwt ?? await accessToken?.call() ?? key);
    return {
      ...headers,
      'X-Client-Info': clientInfo,
      'apikey': key,
      'Authorization': 'Bearer $token',
    };
  }

  Uri uri(String path, [Map<String, Object?>? query]) {
    final q = <String, dynamic>{};
    query?.forEach((k, v) {
      if (v != null) q[k] = v is Iterable ? v.map((e) => '$e').toList() : '$v';
    });
    final base = Uri.parse(joinUrl(url, path));
    return q.isEmpty ? base : base.replace(queryParameters: q);
  }
}
