import 'dart:async';
import 'dart:convert';

import 'package:http/http.dart' as http;

import '../context.dart';
import '../errors.dart';
import '../transport.dart';
import 'admin.dart';
import 'mfa.dart';
import 'models.dart';
import 'storage.dart';

/// The Auth service (GoTrue) of a project.
class AuthClient {
  AuthClient(
    this._ctx, {
    SessionStorage? storage,
    this.autoRefreshToken = true,
    this.refreshMargin = const Duration(seconds: 60),
    DateTime Function()? now,
  })  : _storage = storage ?? MemorySessionStorage(),
        _now = now ?? DateTime.now {
    mfa = MfaClient(this);
    admin = AdminAuthClient(this);
  }

  final Context _ctx;
  final SessionStorage _storage;
  final DateTime Function() _now;

  /// Refresh the token before it expires. Turn it off in tests.
  final bool autoRefreshToken;

  /// How long before the expiry the token refreshes.
  final Duration refreshMargin;

  late final MfaClient mfa;
  late final AdminAuthClient admin;

  Session? _session;
  Timer? _timer;
  Future<Session>? _refreshing;
  bool _disposed = false;
  final _events = StreamController<AuthState>.broadcast(sync: true);

  Context get context => _ctx;

  Session? get currentSession => _session;
  User? get currentUser => _session?.user;

  /// Changes of the auth state: sign-in, sign-out, refresh, user update.
  Stream<AuthState> get onAuthStateChange => _events.stream;

  // ---------------------------------------------------------------- start

  /// Load the session from the [SessionStorage] and refresh it when needed.
  /// Call it once at start-up. It emits `initialSession`.
  Future<void> initialize() async {
    final raw = await _storage.read();
    if (raw != null) {
      try {
        final s =
            Session.fromJson((jsonDecode(raw) as Map).cast<String, dynamic>());
        if (s.isExpiring(now: _now())) {
          if (s.refreshToken.isNotEmpty) {
            _session = s;
            try {
              await refreshSession();
            } on AuthException catch (e) {
              if (_isFatalRefresh(e)) await _clear(emit: false);
            }
          } else {
            await _storage.delete();
          }
        } else {
          _session = s;
          _schedule();
        }
      } catch (_) {
        await _storage.delete();
      }
    }
    _emit(AuthChangeEvent.initialSession, _session);
  }

  /// The access token for other services. Refreshes a token that is about to expire.
  Future<String?> accessToken() async {
    final s = _session;
    if (s == null) return null;
    if (autoRefreshToken &&
        s.isExpiring(margin: refreshMargin, now: _now()) &&
        s.refreshToken.isNotEmpty) {
      try {
        return (await refreshSession()).accessToken;
      } on AuthException {
        // Use the old token. The server answers 401 if it is dead.
      }
    }
    return s.accessToken;
  }

  /// Stop the timer and close the event stream.
  Future<void> dispose() async {
    _disposed = true;
    _timer?.cancel();
    await _events.close();
  }

  // ---------------------------------------------------------------- sign up and in

  /// Create a user with an e-mail or a phone number and a password.
  ///
  /// With e-mail confirmation on, the answer has a user and no session.
  Future<AuthResponse> signUp({
    String? email,
    String? phone,
    required String password,
    Map<String, dynamic>? data,
    String? emailRedirectTo,
    String? captchaToken,
  }) async {
    _needOne(email, phone);
    final res = await _fetch('POST', '/signup', query: {
      'redirect_to': emailRedirectTo
    }, body: {
      if (email != null) 'email': email else 'phone': phone,
      'password': password,
      if (data != null) 'data': data,
      if (captchaToken != null)
        'gotrue_meta_security': {'captcha_token': captchaToken},
    });
    return _authResponse(res, _Emit.signedIn);
  }

  /// Sign in with e-mail or phone and a password.
  Future<AuthResponse> signInWithPassword({
    String? email,
    String? phone,
    required String password,
    String? captchaToken,
  }) async {
    _needOne(email, phone);
    final res = await _fetch('POST', '/token', query: {
      'grant_type': 'password'
    }, body: {
      if (email != null) 'email': email else 'phone': phone,
      'password': password,
      if (captchaToken != null)
        'gotrue_meta_security': {'captcha_token': captchaToken},
    });
    return _authResponse(res, _Emit.signedIn);
  }

  /// Send a magic link or a one-time code (e-mail), or an SMS code (phone).
  Future<void> signInWithOtp({
    String? email,
    String? phone,
    bool shouldCreateUser = true,
    String? emailRedirectTo,
    Map<String, dynamic>? data,
    String? captchaToken,
  }) async {
    _needOne(email, phone);
    await _fetch('POST', '/otp', query: {
      'redirect_to': emailRedirectTo
    }, body: {
      if (email != null) 'email': email else 'phone': phone,
      'create_user': shouldCreateUser,
      if (data != null) 'data': data,
      if (captchaToken != null)
        'gotrue_meta_security': {'captcha_token': captchaToken},
    });
  }

  /// Check a code or a token hash. A good answer signs the user in.
  Future<AuthResponse> verifyOtp({
    String? email,
    String? phone,
    String? token,
    String? tokenHash,
    required OtpType type,
    String? redirectTo,
    String? captchaToken,
  }) async {
    final res = await _fetch('POST', '/verify', query: {
      'redirect_to': redirectTo
    }, body: {
      if (email != null) 'email': email,
      if (phone != null) 'phone': phone,
      if (token != null) 'token': token,
      if (tokenHash != null) 'token_hash': tokenHash,
      'type': otpTypeName(type),
      if (captchaToken != null)
        'gotrue_meta_security': {'captcha_token': captchaToken},
    });
    return _authResponse(res, _Emit.signedIn);
  }

  /// Send a confirmation mail or SMS again.
  Future<void> resend(
      {required OtpType type,
      String? email,
      String? phone,
      String? emailRedirectTo}) async {
    _needOne(email, phone);
    await _fetch('POST', '/resend', query: {
      'redirect_to': emailRedirectTo
    }, body: {
      'type': otpTypeName(type),
      if (email != null) 'email': email else 'phone': phone,
    });
  }

  /// Sign in as a guest. The server must allow anonymous sign-ins; by default it does not
  /// and answers with the code `anonymous_provider_disabled`.
  Future<AuthResponse> signInAnonymously(
      {Map<String, dynamic>? data, String? captchaToken}) async {
    final res = await _fetch('POST', '/signup', body: {
      if (data != null) 'data': data,
      if (captchaToken != null)
        'gotrue_meta_security': {'captcha_token': captchaToken},
    });
    return _authResponse(res, _Emit.signedIn);
  }

  /// Sign in with an ID token of Google or Apple (native sign-in).
  Future<AuthResponse> signInWithIdToken({
    required String provider,
    required String idToken,
    String? accessToken,
    String? nonce,
  }) async {
    final res = await _fetch('POST', '/token', query: {
      'grant_type': 'id_token'
    }, body: {
      'provider': provider,
      'id_token': idToken,
      if (accessToken != null) 'access_token': accessToken,
      if (nonce != null) 'nonce': nonce,
    });
    return _authResponse(res, _Emit.signedIn);
  }

  // ---------------------------------------------------------------- OAuth

  /// Build the URL of a social sign-in. The client opens no browser itself.
  ///
  /// Pass [launcher] to open the URL (for example with `url_launcher`).
  /// After the redirect, give the callback URL to [getSessionFromUrl].
  Future<OAuthResponse> signInWithOAuth(
    String provider, {
    String? redirectTo,
    String? scopes,
    Map<String, String>? queryParams,
    Future<bool> Function(Uri url)? launcher,
  }) async {
    final url = _ctx.uri('/auth/v1/authorize', {
      'provider': provider,
      'redirect_to': redirectTo,
      'scopes': scopes,
      ...?queryParams,
    });
    if (launcher != null) await launcher(url);
    return OAuthResponse(provider, url);
  }

  /// Read the session from the URL the provider redirected to
  /// (`...#access_token=...&refresh_token=...`) and sign in.
  Future<Session> getSessionFromUrl(Uri callback) async {
    final params = {
      ...callback.queryParameters,
      if (callback.fragment.contains('='))
        ...Uri.splitQueryString(callback.fragment),
    };
    final err = params['error_description'] ?? params['error'];
    if (err != null) {
      throw AuthException(err, code: params['error_code'] ?? params['error']);
    }
    final access = params['access_token'];
    final refresh = params['refresh_token'];
    if (access == null || refresh == null) {
      throw const AuthException('No session in the URL',
          statusCode: 400, code: 'no_session_in_url');
    }
    final userJson = await _fetch('GET', '/user', jwt: access);
    final session = Session.fromJson({
      'access_token': access,
      'refresh_token': refresh,
      'expires_in': int.tryParse(params['expires_in'] ?? ''),
      'expires_at': int.tryParse(params['expires_at'] ?? ''),
      'token_type': params['token_type'] ?? 'bearer',
      'user': userJson,
    }, now: _now());
    await _setSession(session);
    _emit(AuthChangeEvent.signedIn, session);
    return session;
  }

  // ---------------------------------------------------------------- session

  /// Use tokens you got elsewhere. An expired access token refreshes at once.
  Future<AuthResponse> setSession(
      String accessToken, String refreshToken) async {
    final exp = jwtExpiry(accessToken);
    if (exp != null && exp <= _now().millisecondsSinceEpoch ~/ 1000) {
      final res = await _fetch('POST', '/token',
          query: {'grant_type': 'refresh_token'},
          body: {'refresh_token': refreshToken});
      return _authResponse(res, _Emit.signedIn);
    }
    final userJson = await _fetch('GET', '/user', jwt: accessToken);
    final session = Session.fromJson({
      'access_token': accessToken,
      'refresh_token': refreshToken,
      'expires_at': exp,
      'user': userJson,
    }, now: _now());
    await _setSession(session);
    _emit(AuthChangeEvent.signedIn, session);
    return AuthResponse(user: session.user, session: session);
  }

  /// Get a new access token. Many calls at the same time share one request.
  Future<Session> refreshSession({String? refreshToken}) {
    final token = refreshToken ?? _session?.refreshToken;
    if (token == null || token.isEmpty) {
      return Future.error(const AuthSessionMissingException());
    }
    return _refreshing ??=
        _doRefresh(token).whenComplete(() => _refreshing = null);
  }

  Future<Session> _doRefresh(String token) async {
    final res = await _fetch('POST', '/token',
        query: {'grant_type': 'refresh_token'}, body: {'refresh_token': token});
    final r = await _authResponse(res, _Emit.none);
    final s = r.session!;
    _emit(AuthChangeEvent.tokenRefreshed, s);
    return s;
  }

  /// Ask the server for the current user. Without [jwt] it uses the session.
  Future<User> getUser([String? jwt]) async {
    final token = jwt ?? _session?.accessToken;
    if (token == null) throw const AuthSessionMissingException();
    final res = await _fetch('GET', '/user', jwt: token);
    return User.fromJson((res as Map).cast<String, dynamic>());
  }

  /// Change the e-mail, phone, password or metadata of the signed-in user.
  Future<User> updateUser({
    String? email,
    String? phone,
    String? password,
    Map<String, dynamic>? data,
    String? nonce,
    String? emailRedirectTo,
  }) async {
    final s = _session;
    if (s == null) throw const AuthSessionMissingException();
    final res = await _fetch('PUT', '/user', jwt: s.accessToken, query: {
      'redirect_to': emailRedirectTo
    }, body: {
      if (email != null) 'email': email,
      if (phone != null) 'phone': phone,
      if (password != null) 'password': password,
      if (data != null) 'data': data,
      if (nonce != null) 'nonce': nonce,
    });
    final user = User.fromJson((res as Map).cast<String, dynamic>());
    final next = s.copyWith(user: user);
    await _setSession(next);
    _emit(AuthChangeEvent.userUpdated, next);
    return user;
  }

  /// Send the password reset mail.
  Future<void> resetPasswordForEmail(String email,
      {String? redirectTo, String? captchaToken}) async {
    await _fetch('POST', '/recover', query: {
      'redirect_to': redirectTo
    }, body: {
      'email': email,
      if (captchaToken != null)
        'gotrue_meta_security': {'captcha_token': captchaToken},
    });
  }

  /// End the session. The local session goes away even if the server call fails.
  Future<void> signOut({SignOutScope scope = SignOutScope.local}) async {
    final s = _session;
    if (s != null) {
      try {
        await _fetch('POST', '/logout',
            jwt: s.accessToken, query: {'scope': scope.name});
      } on AuthException catch (e) {
        if (e.statusCode != null && ![401, 403, 404].contains(e.statusCode)) {
          rethrow;
        }
      } finally {
        if (scope != SignOutScope.others) await _clear();
      }
    }
  }

  // ---------------------------------------------------------------- internals

  void _needOne(String? email, String? phone) {
    if ((email == null) == (phone == null)) {
      throw ArgumentError('Pass either email or phone');
    }
  }

  Future<AuthResponse> _authResponse(Object? json, _Emit when) async {
    final m = (json as Map?)?.cast<String, dynamic>() ?? const {};
    if (m['access_token'] != null) {
      final s = Session.fromJson(m, now: _now());
      await _setSession(s);
      if (when != _Emit.none) _emit(AuthChangeEvent.signedIn, s);
      return AuthResponse(user: s.user, session: s);
    }
    if (m['id'] != null) return AuthResponse(user: User.fromJson(m));
    if (m['user'] is Map) {
      return AuthResponse(
          user: User.fromJson((m['user'] as Map).cast<String, dynamic>()));
    }
    return const AuthResponse();
  }

  Future<void> _setSession(Session s) async {
    _session = s;
    try {
      await _storage.write(jsonEncode(s.toJson()));
    } catch (_) {
      // A broken storage must not break sign-in.
    }
    _schedule();
  }

  Future<void> _clear({bool emit = true}) async {
    _timer?.cancel();
    _session = null;
    try {
      await _storage.delete();
    } catch (_) {}
    if (emit) _emit(AuthChangeEvent.signedOut, null);
  }

  void _emit(AuthChangeEvent e, Session? s) {
    if (!_disposed && !_events.isClosed) _events.add(AuthState(e, s));
  }

  bool _isFatalRefresh(AuthException e) =>
      e.statusCode != null && e.statusCode! >= 400 && e.statusCode! < 500;

  void _schedule() {
    _timer?.cancel();
    final s = _session;
    if (!autoRefreshToken || s == null || s.refreshToken.isEmpty || _disposed) {
      return;
    }
    var wait = s.expiresAt -
        refreshMargin.inSeconds -
        _now().millisecondsSinceEpoch ~/ 1000;
    if (wait < 1) wait = 1;
    _timer = Timer(Duration(seconds: wait), () async {
      try {
        await refreshSession();
      } on AuthException catch (e) {
        if (_isFatalRefresh(e)) {
          await _clear();
        } else {
          _timer = Timer(const Duration(seconds: 10), _schedule);
        }
      } catch (_) {
        _timer = Timer(const Duration(seconds: 10), _schedule);
      }
    });
  }

  /// Make a session from a token answer (used after MFA verify).
  Future<Session> adoptSession(Map<String, dynamic> json) async {
    final s = Session.fromJson(json, now: _now());
    await _setSession(s);
    _emit(AuthChangeEvent.tokenRefreshed, s);
    return s;
  }

  /// Call the Auth API. Used by [MfaClient] and [AdminAuthClient] too.
  Future<Object?> fetch(
    String method,
    String path, {
    Map<String, Object?>? query,
    Object? body,
    String? jwt,
    bool useKey = false,
  }) =>
      _fetch(method, path, query: query, body: body, jwt: jwt, useKey: useKey);

  Future<Object?> _fetch(
    String method,
    String path, {
    Map<String, Object?>? query,
    Object? body,
    String? jwt,
    bool useKey = false,
  }) async {
    // Sign-up, sign-in and recovery go with the key. Calls on the user use the session token.
    final needsUserToken = jwt != null || (!useKey && _userCall(path));
    if (needsUserToken && jwt == null && _session == null) {
      throw const AuthSessionMissingException();
    }
    final headers = await _ctx.authHeaders(
      jwt: jwt ?? (needsUserToken ? _session?.accessToken : null),
      useKeyAsToken: !needsUserToken,
    );
    if (body != null) headers['Content-Type'] = 'application/json';
    final http.Response res = await _ctx.transport.send(
      method,
      _ctx.uri('/auth/v1$path', query),
      headers: headers,
      body: body == null ? null : jsonEncode(body),
    );
    final json = tryJson(res.body);
    if (res.statusCode >= 400) throw _error(res, json);
    return json;
  }

  bool _userCall(String path) =>
      path.startsWith('/factors') ||
      path == '/user' ||
      path == '/logout' ||
      path == '/reauthenticate';

  AuthException _error(http.Response res, Object? json) {
    if (json is Map) {
      final msg = json['msg'] ??
          json['message'] ??
          json['error_description'] ??
          json['error'];
      final code = json['error_code'] ?? json['code'] ?? json['error'];
      return AuthException(
        msg is String ? msg : 'Auth request failed (${res.statusCode})',
        statusCode: res.statusCode,
        code: code is String ? code : null,
      );
    }
    return AuthException(
        res.body.isEmpty ? 'Auth request failed (${res.statusCode})' : res.body,
        statusCode: res.statusCode);
  }
}

/// Whether a call emits `signedIn`.
enum _Emit { signedIn, none }
