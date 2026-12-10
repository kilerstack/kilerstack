import 'dart:convert';

import 'package:kilerstack/kilerstack.dart';
import 'package:test/test.dart';

import 'helpers.dart';

void main() {
  group('sign in and up', () {
    test('signInWithPassword posts to /token and keeps the session', () async {
      final f = Fake((r) => jsonRes(sessionJson()));
      final c = clientWith(f);
      final events = <AuthChangeEvent>[];
      c.auth.onAuthStateChange.listen((s) => events.add(s.event));

      final res =
          await c.auth.signInWithPassword(email: 'a@b.co', password: 'pw');

      expect(f.last.method, 'POST');
      expect(f.last.url.toString(), '$url/auth/v1/token?grant_type=password');
      expect(f.lastBody, {'email': 'a@b.co', 'password': 'pw'});
      expect(f.last.headers['apikey'], anon);
      expect(f.last.headers['Authorization'], 'Bearer $anon');
      expect(res.session!.user.email, 'a@b.co');
      expect(c.auth.currentUser!.id, 'u1');
      expect(events, [AuthChangeEvent.signedIn]);
      await c.dispose();
    });

    test('requests after sign-in carry the access token', () async {
      final f = Fake((r) => r.url.path.contains('/auth/')
          ? jsonRes(sessionJson(access: fakeJwt()))
          : jsonRes([]));
      final c = clientWith(f);
      final res =
          await c.auth.signInWithPassword(email: 'a@b.co', password: 'pw');
      await c.from('t').select();
      expect(f.last.headers['Authorization'],
          'Bearer ${res.session!.accessToken}');
      expect(f.last.headers['apikey'], anon);
      await c.dispose();
    });

    test('signUp with a session signs in; without one it returns the user only',
        () async {
      var withSession = true;
      final f =
          Fake((r) => jsonRes(withSession ? sessionJson() : userJson('u2')));
      final c = clientWith(f);
      final a = await c.auth.signUp(
          email: 'a@b.co',
          password: 'pw',
          data: {'n': 1},
          emailRedirectTo: 'myapp://cb');
      expect(f.last.url.queryParameters['redirect_to'], 'myapp://cb');
      expect(f.lastBody['data'], {'n': 1});
      expect(a.session, isNotNull);

      withSession = false;
      final c2 = clientWith(f);
      final b = await c2.auth.signUp(email: 'x@y.co', password: 'pw');
      expect(b.session, isNull);
      expect(b.user!.id, 'u2');
      expect(c2.auth.currentSession, isNull);
      await c.dispose();
      await c2.dispose();
    });

    test('email or phone is required, not both', () {
      final c = clientWith(Fake((r) => jsonRes({})));
      expect(
          () => c.auth.signInWithPassword(password: 'x'), throwsArgumentError);
      expect(
          () =>
              c.auth.signInWithPassword(email: 'a', phone: '1', password: 'x'),
          throwsArgumentError);
    });

    test('signInWithOtp, verifyOtp and resend use the right bodies', () async {
      final f = Fake((r) => r.url.path.endsWith('/verify')
          ? jsonRes(sessionJson())
          : jsonRes({}));
      final c = clientWith(f);
      await c.auth.signInWithOtp(
          email: 'a@b.co', shouldCreateUser: false, emailRedirectTo: 'x://y');
      expect(f.last.url.path, '/auth/v1/otp');
      expect(f.lastBody, {'email': 'a@b.co', 'create_user': false});
      await c.auth
          .verifyOtp(email: 'a@b.co', token: '123456', type: OtpType.email);
      expect(
          f.lastBody, {'email': 'a@b.co', 'token': '123456', 'type': 'email'});
      expect(c.auth.currentSession, isNotNull);
      await c.auth.resend(type: OtpType.signup, email: 'a@b.co');
      expect(f.last.url.path, '/auth/v1/resend');
      await c.dispose();
    });

    test('signInAnonymously posts an empty sign-up', () async {
      final f = Fake((r) => jsonRes(sessionJson()));
      final c = clientWith(f);
      await c.auth.signInAnonymously(data: {'k': 'v'});
      expect(f.last.url.path, '/auth/v1/signup');
      expect(f.lastBody, {
        'data': {'k': 'v'}
      });
      await c.dispose();
    });

    test('signInWithIdToken', () async {
      final f = Fake((r) => jsonRes(sessionJson()));
      final c = clientWith(f);
      await c.auth
          .signInWithIdToken(provider: 'google', idToken: 'tok', nonce: 'n');
      expect(f.last.url.toString(), '$url/auth/v1/token?grant_type=id_token');
      expect(
          f.lastBody, {'provider': 'google', 'id_token': 'tok', 'nonce': 'n'});
      await c.dispose();
    });
  });

  group('errors', () {
    test('a GoTrue error becomes AuthException with code and status', () async {
      final f = Fake((r) => jsonRes({
            'code': 400,
            'error_code': 'invalid_credentials',
            'msg': 'Invalid login credentials'
          }, 400));
      final c = clientWith(f);
      await expectLater(
        c.auth.signInWithPassword(email: 'a@b.co', password: 'bad'),
        throwsA(isA<AuthException>()
            .having((e) => e.code, 'code', 'invalid_credentials')
            .having((e) => e.statusCode, 'status', 400)
            .having((e) => e.message, 'message', 'Invalid login credentials')),
      );
      expect(c.auth.currentSession, isNull);
      await c.dispose();
    });

    test('the old error shape (error, error_description) works too', () async {
      final f = Fake((r) => jsonRes({
            'error': 'invalid_grant',
            'error_description': 'Invalid Refresh Token'
          }, 400));
      final c = clientWith(f);
      await expectLater(
          c.auth.refreshSession(refreshToken: 'x'),
          throwsA(isA<AuthException>()
              .having((e) => e.message, 'message', 'Invalid Refresh Token')));
      await c.dispose();
    });

    test('calls that need a session throw without one', () async {
      final c = clientWith(Fake((r) => jsonRes({})));
      await expectLater(c.auth.updateUser(password: 'x'),
          throwsA(isA<AuthSessionMissingException>()));
      await expectLater(
          c.auth.getUser(), throwsA(isA<AuthSessionMissingException>()));
      await expectLater(
          c.auth.refreshSession(), throwsA(isA<AuthSessionMissingException>()));
      await expectLater(
          c.auth.mfa.enroll(), throwsA(isA<AuthSessionMissingException>()));
      await c.dispose();
    });
  });

  group('session', () {
    test('refreshSession posts the refresh token and emits tokenRefreshed',
        () async {
      var n = 0;
      final f = Fake((r) => jsonRes(sessionJson(refresh: 'r${++n}')));
      final c = clientWith(f);
      await c.auth.signInWithPassword(email: 'a@b.co', password: 'pw');
      final events = <AuthChangeEvent>[];
      c.auth.onAuthStateChange.listen((s) => events.add(s.event));
      final s = await c.auth.refreshSession();
      expect(
          f.last.url.toString(), '$url/auth/v1/token?grant_type=refresh_token');
      expect(f.lastBody, {'refresh_token': 'r1'});
      expect(s.refreshToken, 'r2');
      expect(c.auth.currentSession!.refreshToken, 'r2');
      expect(events, [AuthChangeEvent.tokenRefreshed]);
      await c.dispose();
    });

    test('many refreshes at the same time share one request', () async {
      var refreshes = 0;
      final f = Fake((r) async {
        if (r.url.queryParameters['grant_type'] == 'refresh_token') {
          refreshes++;
          await Future<void>.delayed(const Duration(milliseconds: 30));
        }
        return jsonRes(sessionJson());
      });
      final c = clientWith(f);
      await c.auth.signInWithPassword(email: 'a@b.co', password: 'pw');
      await Future.wait([
        c.auth.refreshSession(),
        c.auth.refreshSession(),
        c.auth.refreshSession()
      ]);
      expect(refreshes, 1);
      await c.dispose();
    });

    test('accessToken() refreshes a token that is about to expire', () async {
      var refreshed = false;
      final f = Fake((r) {
        if (r.url.queryParameters['grant_type'] == 'refresh_token') {
          refreshed = true;
          return jsonRes(sessionJson(access: fakeJwt(extra: {'tag': 'new'})));
        }
        return jsonRes(sessionJson(expiresIn: 30));
      });
      final c = clientWith(f,
          options: const KilerstackOptions(autoRefreshToken: true));
      await c.auth.signInWithPassword(email: 'a@b.co', password: 'pw');
      final token = await c.auth.accessToken();
      expect(refreshed, isTrue);
      expect(jwtClaims(token!)!['tag'], 'new');
      await c.dispose();
    });

    test('the timer refreshes the token before it expires', () async {
      var refreshes = 0;
      final f = Fake((r) {
        if (r.url.queryParameters['grant_type'] == 'refresh_token') refreshes++;
        return jsonRes(sessionJson(expiresIn: 2));
      });
      final c = clientWith(f,
          options: const KilerstackOptions(
              autoRefreshToken: true, refreshMargin: Duration(seconds: 1)));
      await c.auth.signInWithPassword(email: 'a@b.co', password: 'pw');
      await until(() => refreshes >= 1, ms: 4000);
      await c.dispose();
    });

    test('autoRefreshToken: false never refreshes by itself', () async {
      final f = Fake((r) => jsonRes(sessionJson(expiresIn: 1)));
      final c = clientWith(f);
      await c.auth.signInWithPassword(email: 'a@b.co', password: 'pw');
      await Future<void>.delayed(const Duration(milliseconds: 1300));
      expect(f.requests.length, 1);
      await c.dispose();
    });

    test('signOut clears the session even when the server says 401', () async {
      final f = Fake((r) => r.url.path.endsWith('/logout')
          ? jsonRes({'msg': 'jwt expired'}, 401)
          : jsonRes(sessionJson()));
      final c = clientWith(f);
      await c.auth.signInWithPassword(email: 'a@b.co', password: 'pw');
      final events = <AuthChangeEvent>[];
      c.auth.onAuthStateChange.listen((s) => events.add(s.event));
      await c.auth.signOut(scope: SignOutScope.global);
      expect(f.last.url.toString(), '$url/auth/v1/logout?scope=global');
      expect(c.auth.currentSession, isNull);
      expect(events, [AuthChangeEvent.signedOut]);
      await c.dispose();
    });

    test(
        'updateUser sends PUT /user with the session token and emits userUpdated',
        () async {
      final f = Fake((r) => r.method == 'PUT'
          ? jsonRes({
              ...userJson(),
              'user_metadata': {'n': 2}
            })
          : jsonRes(sessionJson()));
      final c = clientWith(f);
      final s =
          (await c.auth.signInWithPassword(email: 'a@b.co', password: 'pw'))
              .session!;
      final events = <AuthChangeEvent>[];
      c.auth.onAuthStateChange.listen((e) => events.add(e.event));
      final u = await c.auth.updateUser(data: {'n': 2});
      expect(f.last.method, 'PUT');
      expect(f.last.headers['Authorization'], 'Bearer ${s.accessToken}');
      expect(u.userMetadata, {'n': 2});
      expect(c.auth.currentUser!.userMetadata, {'n': 2});
      expect(events, [AuthChangeEvent.userUpdated]);
      await c.dispose();
    });

    test('resetPasswordForEmail', () async {
      final f = Fake((r) => jsonRes({}));
      final c = clientWith(f);
      await c.auth.resetPasswordForEmail('a@b.co', redirectTo: 'myapp://reset');
      expect(f.last.url.toString(),
          '$url/auth/v1/recover?redirect_to=myapp%3A%2F%2Freset');
      expect(f.lastBody, {'email': 'a@b.co'});
      await c.dispose();
    });

    test('setSession with a valid token fetches the user', () async {
      final access = fakeJwt();
      final f = Fake((r) => jsonRes(userJson('u9')));
      final c = clientWith(f);
      final res = await c.auth.setSession(access, 'rt');
      expect(f.last.method, 'GET');
      expect(f.last.url.path, '/auth/v1/user');
      expect(f.last.headers['Authorization'], 'Bearer $access');
      expect(res.session!.user.id, 'u9');
      expect(c.auth.currentSession!.refreshToken, 'rt');
      await c.dispose();
    });

    test('setSession with an expired token refreshes', () async {
      final f = Fake((r) => jsonRes(sessionJson(id: 'u5')));
      final c = clientWith(f);
      final res = await c.auth.setSession(fakeJwt(exp: 1000), 'rt');
      expect(f.last.url.queryParameters['grant_type'], 'refresh_token');
      expect(res.user!.id, 'u5');
      await c.dispose();
    });
  });

  group('storage of the session', () {
    test('initialize loads a stored session and emits initialSession',
        () async {
      final store = MemorySessionStorage();
      final f = Fake((r) => jsonRes(sessionJson(id: 'u7')));
      final c1 = clientWith(f,
          options: KilerstackOptions(
              autoRefreshToken: false, sessionStorage: store));
      await c1.auth.signInWithPassword(email: 'a@b.co', password: 'pw');
      expect(await store.read(), isNotNull);
      await c1.dispose();

      final c2 = clientWith(f,
          options: KilerstackOptions(
              autoRefreshToken: false, sessionStorage: store));
      final events = <AuthState>[];
      c2.auth.onAuthStateChange.listen(events.add);
      await c2.initialize();
      expect(c2.auth.currentUser!.id, 'u7');
      expect(events.single.event, AuthChangeEvent.initialSession);
      await c2.dispose();
    });

    test('an expired stored session is refreshed; a dead one is dropped',
        () async {
      final store = MemorySessionStorage();
      await store.write(jsonEncode(
          Session.fromJson({...sessionJson(), 'expires_at': 1000}).toJson()));
      var ok = true;
      final f = Fake((r) => ok
          ? jsonRes(sessionJson(id: 'fresh'))
          : jsonRes({
              'error': 'invalid_grant',
              'error_description': 'Invalid Refresh Token'
            }, 400));
      var c = clientWith(f,
          options: KilerstackOptions(
              autoRefreshToken: false, sessionStorage: store));
      await c.initialize();
      expect(c.auth.currentUser!.id, 'fresh');
      await c.dispose();

      await store.write(jsonEncode(
          Session.fromJson({...sessionJson(), 'expires_at': 1000}).toJson()));
      ok = false;
      c = clientWith(f,
          options: KilerstackOptions(
              autoRefreshToken: false, sessionStorage: store));
      await c.initialize();
      expect(c.auth.currentSession, isNull);
      expect(await store.read(), isNull);
      await c.dispose();
    });

    test('a broken stored value is ignored', () async {
      final store = MemorySessionStorage();
      await store.write('not json');
      final c = clientWith(Fake((r) => jsonRes({})),
          options: KilerstackOptions(
              autoRefreshToken: false, sessionStorage: store));
      await c.initialize();
      expect(c.auth.currentSession, isNull);
      expect(await store.read(), isNull);
      await c.dispose();
    });

    test('toString never prints a token', () async {
      final s = Session.fromJson(
          sessionJson(access: fakeJwt(extra: {'secret': 'zzz'})));
      expect('$s', isNot(contains(s.accessToken)));
      expect('$s', isNot(contains('r1')));
    });
  });

  group('OAuth', () {
    test('signInWithOAuth builds the authorize URL and calls the launcher',
        () async {
      final c = clientWith(Fake((r) => jsonRes({})));
      Uri? launched;
      final res = await c.auth.signInWithOAuth(OAuthProvider.google,
          redirectTo: 'myapp://cb',
          scopes: 'email profile',
          queryParams: {'prompt': 'consent'}, launcher: (u) async {
        launched = u;
        return true;
      });
      expect(res.url.path, '/auth/v1/authorize');
      expect(res.url.queryParameters, {
        'provider': 'google',
        'redirect_to': 'myapp://cb',
        'scopes': 'email profile',
        'prompt': 'consent',
      });
      expect(launched, res.url);
      await c.dispose();
    });

    test('getSessionFromUrl reads the fragment', () async {
      final access = fakeJwt();
      final f = Fake((r) => jsonRes(userJson('g1')));
      final c = clientWith(f);
      final s = await c.auth.getSessionFromUrl(Uri.parse(
          'myapp://cb#access_token=$access&refresh_token=rr&expires_in=3600&token_type=bearer'));
      expect(s.user.id, 'g1');
      expect(s.refreshToken, 'rr');
      expect(c.auth.currentSession, isNotNull);
      await c.dispose();
    });

    test('getSessionFromUrl throws the provider error', () async {
      final c = clientWith(Fake((r) => jsonRes({})));
      await expectLater(
        c.auth.getSessionFromUrl(Uri.parse(
            'myapp://cb?error=access_denied&error_description=User+denied')),
        throwsA(isA<AuthException>()
            .having((e) => e.message, 'message', 'User denied')),
      );
      await expectLater(c.auth.getSessionFromUrl(Uri.parse('myapp://cb')),
          throwsA(isA<AuthException>()));
      await c.dispose();
    });
  });

  group('MFA', () {
    late Fake f;
    late KilerstackClient c;
    setUp(() async {
      f = Fake((r) {
        final p = r.url.path;
        if (p.endsWith('/factors')) {
          return jsonRes({
            'id': 'f1',
            'type': 'totp',
            'totp': {'qr_code': '<svg/>', 'secret': 'SEC', 'uri': 'otpauth://x'}
          });
        }
        if (p.endsWith('/challenge')) {
          return jsonRes({'id': 'c1', 'expires_at': 99});
        }
        if (p.endsWith('/verify')) {
          return jsonRes(sessionJson(access: fakeJwt(extra: {'aal': 'aal2'})));
        }
        if (r.method == 'DELETE') return jsonRes({'id': 'f1'});
        return jsonRes(sessionJson());
      });
      c = clientWith(f);
      await c.auth.signInWithPassword(email: 'a@b.co', password: 'pw');
    });
    tearDown(() => c.dispose());

    test('enroll, challenge, verify, unenroll', () async {
      final e = await c.auth.mfa.enroll(friendlyName: 'phone', issuer: 'App');
      expect(f.lastBody,
          {'factor_type': 'totp', 'friendly_name': 'phone', 'issuer': 'App'});
      expect(e.id, 'f1');
      expect(e.totp!.secret, 'SEC');
      final ch = await c.auth.mfa.challenge('f1');
      expect(ch.id, 'c1');
      expect(f.last.url.path, '/auth/v1/factors/f1/challenge');
      final v = await c.auth.mfa
          .verify(factorId: 'f1', challengeId: 'c1', code: '123456');
      expect(f.lastBody, {'challenge_id': 'c1', 'code': '123456'});
      expect(v.session, isNotNull);
      expect(c.auth.mfa.getAuthenticatorAssuranceLevel().currentLevel, 'aal2');
      await c.auth.mfa.unenroll('f1');
      expect(f.last.method, 'DELETE');
      expect(f.last.url.path, '/auth/v1/factors/f1');
    });
  });

  group('admin', () {
    test('admin calls use the key, not the session token', () async {
      final f = Fake((r) {
        if (r.url.path.endsWith('/admin/users') && r.method == 'GET') {
          return jsonRes({
            'users': [userJson('a'), userJson('b')],
            'aud': 'x'
          });
        }
        if (r.url.path.endsWith('/generate_link')) {
          return jsonRes({
            ...userJson(),
            'action_link': 'https://x/verify?token=t',
            'email_otp': '123456',
            'hashed_token': 'h'
          });
        }
        if (r.method == 'DELETE') return jsonRes({});
        return jsonRes(userJson('new'));
      });
      final c = KilerstackClient(url, 'service-key',
          httpClient: f.client,
          options: const KilerstackOptions(autoRefreshToken: false));
      final users = await c.auth.admin.listUsers(page: 2, perPage: 10);
      expect(users.map((u) => u.id), ['a', 'b']);
      expect(f.last.url.queryParameters, {'page': '2', 'per_page': '10'});
      expect(f.last.headers['Authorization'], 'Bearer service-key');

      final u = await c.auth.admin.createUser(const AdminUserAttributes(
          email: 'n@b.co',
          password: 'pw',
          emailConfirm: true,
          userMetadata: {'a': 1}));
      expect(f.lastBody, {
        'email': 'n@b.co',
        'password': 'pw',
        'email_confirm': true,
        'user_metadata': {'a': 1}
      });
      expect(u.id, 'new');

      await c.auth.admin
          .updateUserById('new', const AdminUserAttributes(banDuration: '24h'));
      expect(f.last.method, 'PUT');
      expect(f.last.url.path, '/auth/v1/admin/users/new');

      await c.auth.admin.deleteUser('new');
      expect(f.last.method, 'DELETE');
      expect(f.lastBody, {'should_soft_delete': false});

      final link = await c.auth.admin
          .generateLink(type: GenerateLinkType.magiclink, email: 'n@b.co');
      expect(f.lastBody, {'type': 'magiclink', 'email': 'n@b.co'});
      expect(link.emailOtp, '123456');
      expect(link.actionLink, contains('token=t'));
      await c.dispose();
    });
  });
}
