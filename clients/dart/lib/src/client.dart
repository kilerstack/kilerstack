import 'dart:async';

import 'package:http/http.dart' as http;

import 'auth/auth_client.dart';
import 'auth/models.dart';
import 'auth/storage.dart';
import 'context.dart';
import 'functions.dart';
import 'postgrest/builder.dart';
import 'realtime/connection.dart';
import 'realtime/realtime_client.dart';
import 'storage/storage_client.dart';
import 'transport.dart';

/// Settings of a [KilerstackClient].
class KilerstackOptions {
  const KilerstackOptions({
    this.schema,
    this.headers = const {},
    this.requestTimeout = const Duration(seconds: 60),
    this.autoRefreshToken = true,
    this.sessionStorage,
    this.refreshMargin = const Duration(seconds: 60),
    this.realtimeConnector,
    this.heartbeatInterval = const Duration(seconds: 25),
  });

  /// The default schema of REST calls. The server default is `public`.
  final String? schema;

  /// Extra headers on every request.
  final Map<String, String> headers;

  /// Timeout of a request. `null` for none.
  final Duration? requestTimeout;

  /// Refresh the access token before it expires.
  final bool autoRefreshToken;

  /// Where the session lives between app starts. The default keeps it in memory.
  final SessionStorage? sessionStorage;

  /// How long before the expiry the token refreshes.
  final Duration refreshMargin;

  /// A custom WebSocket opener (tests, special platforms).
  final RealtimeConnector? realtimeConnector;

  final Duration heartbeatInterval;
}

/// The client of one kilerstack project.
///
/// ```dart
/// final client = KilerstackClient('https://abc.base.example.com', anonKey);
/// await client.auth.signInWithPassword(email: 'me@example.com', password: 'secret');
/// final todos = await client.from('todos').select().eq('done', false);
/// ```
///
/// [url] is the project root, with no `/rest/v1` or other suffix:
/// `https://<ref>.<base domain>` or `http://<server>/p/<ref>`.
/// [key] is the anon key, or the service_role key on a server.
class KilerstackClient {
  KilerstackClient(String url, String key,
      {KilerstackOptions options = const KilerstackOptions(),
      http.Client? httpClient})
      : this._(url.endsWith('/') ? url.substring(0, url.length - 1) : url, key,
            options, httpClient ?? http.Client());

  KilerstackClient._(this.url, this._key, this.options, http.Client httpClient)
      : _http = httpClient {
    final transport = Transport(httpClient, timeout: options.requestTimeout);
    // The context asks the auth client for the token. The auth client is made right after.
    late final AuthClient authClient;
    final ctx = Context(
      url: url,
      key: _key,
      transport: transport,
      headers: options.headers,
      accessToken: () => authClient.accessToken(),
    );
    authClient = AuthClient(
      ctx,
      storage: options.sessionStorage,
      autoRefreshToken: options.autoRefreshToken,
      refreshMargin: options.refreshMargin,
    );
    auth = authClient;
    functions = FunctionsClient(ctx);
    storage = StorageClient(ctx);
    realtime = RealtimeClient(ctx,
        connector: options.realtimeConnector,
        heartbeatInterval: options.heartbeatInterval);
    _postgrest = PostgrestClient(ctx, schema: options.schema);
    _authSub = auth.onAuthStateChange.listen((s) {
      if (s.event == AuthChangeEvent.signedIn ||
          s.event == AuthChangeEvent.tokenRefreshed ||
          s.event == AuthChangeEvent.signedOut) {
        realtime.setAuth(s.session?.accessToken);
      }
    });
  }

  /// The project URL.
  final String url;
  final KilerstackOptions options;

  final String _key;
  final http.Client _http;
  late final PostgrestClient _postgrest;
  StreamSubscription<AuthState>? _authSub;

  /// Sign-up, sign-in, sessions, MFA and the admin API.
  late final AuthClient auth;

  /// Edge Functions.
  late final FunctionsClient functions;

  /// Buckets and files.
  late final StorageClient storage;

  /// Broadcast, presence and database changes.
  late final RealtimeClient realtime;

  /// Start a query on a table or a view.
  PostgrestQueryBuilder from(String table) => _postgrest.from(table);

  /// Call a Postgres function.
  PostgrestBuilder<dynamic> rpc(String fn,
          {Map<String, dynamic>? params,
          bool get = false,
          bool head = false,
          CountOption? count}) =>
      _postgrest.rpc(fn, params: params, get: get, head: head, count: count);

  /// A client for another schema: `client.schema('private').from('t')`.
  PostgrestClient schema(String name) => _postgrest.schema(name);

  /// Load a stored session. Call it once at start-up when you use a [SessionStorage].
  Future<void> initialize() => auth.initialize();

  /// Close the sockets, stop the timers and close the HTTP client.
  Future<void> dispose() async {
    await _authSub?.cancel();
    await realtime.dispose();
    await auth.dispose();
    _http.close();
  }
}
