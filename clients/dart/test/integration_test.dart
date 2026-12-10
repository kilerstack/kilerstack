@Tags(['integration'])
@TestOn('vm')
library;

// Runs against a real kilerstack project. `tool/integration.sh` makes the project and sets the variables.

import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:math';
import 'dart:typed_data';

import 'package:crypto/crypto.dart';
import 'package:http/http.dart' as http;
import 'package:kilerstack/kilerstack.dart';
import 'package:test/test.dart';

final _env = Platform.environment;
final _url = _env['KILERSTACK_TEST_URL'];
final _anon = _env['KILERSTACK_TEST_ANON'] ?? '';
final _service = _env['KILERSTACK_TEST_SERVICE'] ?? '';
final _stamp = DateTime.now().millisecondsSinceEpoch;
const _password = 'Passw0rd!dart-it';

KilerstackClient _anonClient() => KilerstackClient(_url!, _anon,
    options: const KilerstackOptions(autoRefreshToken: false));
KilerstackClient _serviceClient() => KilerstackClient(_url!, _service,
    options: const KilerstackOptions(autoRefreshToken: false));

Future<KilerstackClient> _user(String tag) async {
  final c = _anonClient();
  final r = await c.auth
      .signUp(email: 'dart-$tag-$_stamp@example.com', password: _password);
  expect(r.session, isNotNull,
      reason: 'the project confirms e-mail addresses at once (no SMTP)');
  return c;
}

void main() {
  if (_url == null) {
    test('integration tests need KILERSTACK_TEST_URL (run tool/integration.sh)',
        () {},
        skip: 'no server');
    return;
  }

  group('auth', () {
    test('sign up, read the user, update it, sign out, sign in again',
        () async {
      final c = _anonClient();
      final email = 'a-$_stamp@example.com';
      final events = <AuthChangeEvent>[];
      c.auth.onAuthStateChange.listen((s) => events.add(s.event));
      final up = await c.auth
          .signUp(email: email, password: _password, data: {'nick': 'dart'});
      expect(up.session!.accessToken, isNotEmpty);
      expect(up.user!.email, email);
      expect(up.user!.userMetadata['nick'], 'dart');

      final fresh = await c.auth.getUser();
      expect(fresh.id, up.user!.id);

      final upd = await c.auth.updateUser(data: {'nick': 'changed'});
      expect(upd.userMetadata['nick'], 'changed');

      await c.auth.signOut();
      expect(c.auth.currentSession, isNull);

      final back =
          await c.auth.signInWithPassword(email: email, password: _password);
      expect(back.user!.id, up.user!.id);
      expect(events, [
        AuthChangeEvent.signedIn,
        AuthChangeEvent.userUpdated,
        AuthChangeEvent.signedOut,
        AuthChangeEvent.signedIn
      ]);

      final r = await c.auth.refreshSession();
      expect(r.refreshToken, isNot(back.session!.refreshToken));
      await c.dispose();
    });

    test('a wrong password is invalid_credentials', () async {
      final c = _anonClient();
      await expectLater(
        c.auth.signInWithPassword(
            email: 'nobody-$_stamp@example.com', password: 'wrong-password'),
        throwsA(isA<AuthException>()
            .having((e) => e.code, 'code', 'invalid_credentials')
            .having((e) => e.statusCode, 'status', 400)),
      );
      await c.dispose();
    });

    test('anonymous sign-in is off by default and says so', () async {
      final c = _anonClient();
      await expectLater(
          c.auth.signInAnonymously(),
          throwsA(isA<AuthException>()
              .having((e) => e.code, 'code', 'anonymous_provider_disabled')));
      await c.dispose();
    });

    test('setSession with tokens from another client', () async {
      final a = await _user('setsession');
      final s = a.auth.currentSession!;
      final b = _anonClient();
      final res = await b.auth.setSession(s.accessToken, s.refreshToken);
      expect(res.user!.id, s.user.id);
      await a.dispose();
      await b.dispose();
    });

    test(
        'the session lives in a SessionStorage and comes back after initialize',
        () async {
      final store = MemorySessionStorage();
      final a = KilerstackClient(_url!, _anon,
          options: KilerstackOptions(
              sessionStorage: store, autoRefreshToken: false));
      final r = await a.auth
          .signUp(email: 'store-$_stamp@example.com', password: _password);
      await a.dispose();
      final b = KilerstackClient(_url!, _anon,
          options: KilerstackOptions(
              sessionStorage: store, autoRefreshToken: false));
      await b.initialize();
      expect(b.auth.currentUser!.id, r.user!.id);
      await b.dispose();
    });

    test('the timer refreshes a session by itself', () async {
      // The token lives one hour, so move the margin to just below the lifetime.
      final c = KilerstackClient(_url!, _anon,
          options: const KilerstackOptions(
              refreshMargin: Duration(minutes: 59, seconds: 58)));
      final events = <AuthChangeEvent>[];
      c.auth.onAuthStateChange.listen((s) => events.add(s.event));
      await c.auth
          .signUp(email: 'timer-$_stamp@example.com', password: _password);
      await until(() => events.contains(AuthChangeEvent.tokenRefreshed),
          ms: 15000);
      await c.dispose();
    });

    test(
        'admin: create, list, update and delete a user with the service_role key',
        () async {
      final admin = _serviceClient();
      final email = 'adm-$_stamp@example.com';
      final u = await admin.auth.admin.createUser(AdminUserAttributes(
          email: email,
          password: _password,
          emailConfirm: true,
          userMetadata: const {'k': 'v'}));
      expect(u.email, email);
      final list = await admin.auth.admin.listUsers(perPage: 200);
      expect(list.map((x) => x.id), contains(u.id));
      final upd = await admin.auth.admin.updateUserById(
          u.id, const AdminUserAttributes(userMetadata: {'k': 'w'}));
      expect(upd.userMetadata['k'], 'w');
      final link = await admin.auth.admin
          .generateLink(type: GenerateLinkType.magiclink, email: email);
      expect(link.actionLink, contains('token'));
      expect(link.emailOtp, hasLength(6));
      await admin.auth.admin.deleteUser(u.id);
      final c = _anonClient();
      await expectLater(
          c.auth.signInWithPassword(email: email, password: _password),
          throwsA(isA<AuthException>()));
      await admin.dispose();
      await c.dispose();
    });

    test('admin calls with the anon key are refused', () async {
      final c = _anonClient();
      await expectLater(
          c.auth.admin.listUsers(), throwsA(isA<AuthException>()));
      await c.dispose();
    });

    test('verifyOtp with a magic-link code signs in', () async {
      final admin = _serviceClient();
      final email = 'otp-$_stamp@example.com';
      await admin.auth.admin.createUser(AdminUserAttributes(
          email: email, password: _password, emailConfirm: true));
      final link = await admin.auth.admin
          .generateLink(type: GenerateLinkType.magiclink, email: email);
      final c = _anonClient();
      final res = await c.auth.verifyOtp(
          email: email, token: link.emailOtp, type: OtpType.magiclink);
      expect(res.session, isNotNull);
      expect(c.auth.currentUser!.email, email);
      await admin.dispose();
      await c.dispose();
    });

    test('MFA: enroll a TOTP factor, verify it, reach aal2', () async {
      final c = await _user('mfa');
      final e = await c.auth.mfa.enroll(friendlyName: 'phone');
      expect(e.totp!.secret, isNotEmpty);
      final res = await c.auth.mfa
          .challengeAndVerify(factorId: e.id, code: _totp(e.totp!.secret));
      expect(res.session, isNotNull);
      expect(c.auth.mfa.getAuthenticatorAssuranceLevel().currentLevel, 'aal2');
      final factors = await c.auth.mfa.listFactors();
      expect(factors.single['status'], 'verified');
      await c.dispose();
    });
  });

  group('REST', () {
    test(
        'service role: insert, select with filters, count, single, update, delete',
        () async {
      final c = _serviceClient();
      final rows = await c.from('items').insert([
        {
          'name': 'rest-a-$_stamp',
          'tags': ['x', 'y'],
          'meta': {'n': 1}
        },
        {
          'name': 'rest-b-$_stamp',
          'tags': ['y'],
          'meta': {'n': 2}
        },
        {
          'name': 'rest-c-$_stamp',
          'tags': [],
          'meta': {'n': 3}
        },
      ]).select();
      expect(rows, hasLength(3));
      final ids = rows.map((r) => r['id'] as int).toList();

      final filtered = await c
          .from('items')
          .select('id, name')
          .inFilter('id', ids)
          .ilike('name', 'REST-%')
          .order('id', ascending: false)
          .limit(2);
      expect(filtered.map((r) => r['id']), [ids[2], ids[1]]);

      expect(
          (await c
                  .from('items')
                  .select()
                  .inFilter('id', ids)
                  .contains('tags', ['y']))
              .length,
          2);
      expect(
          (await c
                  .from('items')
                  .select()
                  .inFilter('id', ids)
                  .filter('meta->>n', 'gte', 2))
              .length,
          2);
      expect(
          (await c
                  .from('items')
                  .select()
                  .inFilter('id', ids)
                  .or('name.eq.rest-a-$_stamp,name.eq.rest-c-$_stamp'))
              .length,
          2);
      expect(
          (await c
                  .from('items')
                  .select()
                  .inFilter('id', ids)
                  .not('name', 'eq', 'rest-a-$_stamp'))
              .length,
          2);
      expect(
          (await c.from('items').select().inFilter('id', ids).range(1, 1))
              .single['id'],
          ids[1]);

      final r = await c
          .from('items')
          .select()
          .inFilter('id', ids)
          .count(CountOption.exact)
          .limit(1)
          .response();
      expect(r.count, 3);
      expect(r.data, hasLength(1));
      final h = await c
          .from('items')
          .select()
          .inFilter('id', ids)
          .head()
          .count()
          .response();
      expect(h.count, 3);

      final one = await c.from('items').select().eq('id', ids[0]).single();
      expect(one['name'], 'rest-a-$_stamp');
      expect(await c.from('items').select().eq('id', 0).maybeSingle(), isNull);
      await expectLater(
          c.from('items').select().eq('id', 0).single(),
          throwsA(isA<PostgrestException>()
              .having((e) => e.code, 'code', 'PGRST116')));

      final up = await c
          .from('items')
          .update({'name': 'rest-a2-$_stamp'})
          .eq('id', ids[0])
          .select();
      expect(up.single['name'], 'rest-a2-$_stamp');
      final ups = await c.from('items').upsert(
          {'id': ids[0], 'name': 'rest-a3-$_stamp'},
          onConflict: 'id').select();
      expect(ups.single['name'], 'rest-a3-$_stamp');

      final csv =
          await c.from('items').select('id,name').eq('id', ids[0]).csv();
      expect(csv, contains('rest-a3-$_stamp'));

      final del = await c.from('items').delete().inFilter('id', ids).select();
      expect(del, hasLength(3));
      await c.dispose();
    });

    test('rpc, with POST and with GET', () async {
      final c = _anonClient();
      expect(await c.rpc('add', params: {'a': 2, 'b': 3}), 5);
      expect(await c.rpc('add', params: {'a': 4, 'b': 5}, get: true), 9);
      await c.dispose();
    });

    test('row level security: anon reads, only the owner writes', () async {
      final a = await _user('rls-a');
      final b = await _user('rls-b');
      final anon = _anonClient();
      final mine =
          (await a.from('items').insert({'name': 'rls-$_stamp'}).select())
              .single;
      expect(mine['owner'], a.auth.currentUser!.id);
      expect(
          await anon.from('items').select().eq('id', mine['id']), hasLength(1));
      await expectLater(
          anon.from('items').insert({'name': 'anon-$_stamp'}),
          throwsA(isA<PostgrestException>()
              .having((e) => e.code, 'code', '42501')));
      final other = await b
          .from('items')
          .update({'name': 'hacked'})
          .eq('id', mine['id'])
          .select();
      expect(other, isEmpty, reason: 'b cannot see the row to update');
      await a.from('items').delete().eq('id', mine['id']);
      await a.dispose();
      await b.dispose();
      await anon.dispose();
    });

    test('a missing table is a PostgrestException', () async {
      final c = _anonClient();
      await expectLater(
          c.from('nope_$_stamp').select(),
          throwsA(isA<PostgrestException>()
              .having((e) => e.statusCode, 'status', 404)));
      await c.dispose();
    });

    test('a unique violation carries the Postgres code', () async {
      final c = _serviceClient();
      final r =
          (await c.from('items').insert({'name': 'uniq-$_stamp'}).select())
              .single;
      await expectLater(
          c.from('items').insert({'id': r['id'], 'name': 'again'}),
          throwsA(isA<PostgrestException>()
              .having((e) => e.code, 'code', '23505')));
      await c.from('items').delete().eq('id', r['id']);
      await c.dispose();
    });
  });

  group('storage', () {
    late KilerstackClient svc;
    final priv = 'dart-priv-$_stamp';
    final pub = 'dart-pub-$_stamp';
    setUpAll(() async {
      svc = _serviceClient();
      await svc.storage.createBucket(priv, const BucketOptions(public: false));
      await svc.storage.createBucket(
          pub,
          const BucketOptions(
              public: true, allowedMimeTypes: ['image/png', 'text/plain']));
    });
    tearDownAll(() async {
      for (final b in [priv, pub]) {
        try {
          await svc.storage.emptyBucket(b);
          await svc.storage.deleteBucket(b);
        } catch (_) {}
      }
      await svc.dispose();
    });

    test('buckets: get, list, update', () async {
      final b = await svc.storage.getBucket(pub);
      expect(b.public, isTrue);
      expect(b.allowedMimeTypes, containsAll(['image/png', 'text/plain']));
      expect((await svc.storage.listBuckets()).map((x) => x.id),
          containsAll([priv, pub]));
      await svc.storage.updateBucket(priv,
          const BucketOptions(public: false, fileSizeLimit: 5 * 1024 * 1024));
      expect(
          (await svc.storage.getBucket(priv)).fileSizeLimit, 5 * 1024 * 1024);
      await expectLater(svc.storage.getBucket('nope-$_stamp'),
          throwsA(isA<StorageException>()));
    });

    test('upload, download, list, move, copy, remove', () async {
      final f = svc.storage.from(priv);
      final data = Uint8List.fromList(utf8.encode('hello dart'));
      final key = await f.upload(
          'dir/a b.txt', data, const FileOptions(contentType: 'text/plain'));
      expect(key, '$priv/dir/a b.txt');
      expect(await f.download('dir/a b.txt'), data);
      await expectLater(
          f.upload('dir/a b.txt', data),
          throwsA(isA<StorageException>()
              .having((e) => e.statusCode, 'status', 409)));
      await f.upload('dir/a b.txt', Uint8List.fromList(utf8.encode('v2')),
          const FileOptions(upsert: true));
      expect(utf8.decode(await f.download('dir/a b.txt')), 'v2');
      await f.update('dir/a b.txt', Uint8List.fromList(utf8.encode('v3')));
      expect(utf8.decode(await f.download('dir/a b.txt')), 'v3');

      final listed = await f.list('dir');
      expect(listed.map((o) => o.name), ['a b.txt']);
      expect(
          (await f.list('', const SearchOptions(search: 'dir')))
              .map((o) => o.name),
          ['dir']);

      await f.move('dir/a b.txt', 'dir/moved.txt');
      expect((await f.list('dir')).map((o) => o.name), ['moved.txt']);
      expect(
          await f.copy('dir/moved.txt', 'dir/copy.txt'), '$priv/dir/copy.txt');
      final removed = await f.remove(['dir/moved.txt', 'dir/copy.txt']);
      expect(removed.map((o) => o.name),
          unorderedEquals(['dir/moved.txt', 'dir/copy.txt']));
      await expectLater(
          f.download('dir/moved.txt'),
          throwsA(isA<StorageException>()
              .having((e) => e.statusCode, 'status', 404)));
    });

    test('an upload of a mime type the bucket does not allow fails', () async {
      await expectLater(
          svc.storage.from(pub).upload('x.bin', Uint8List(4),
              const FileOptions(contentType: 'application/zip')),
          throwsA(isA<StorageException>()));
    });

    test('anon cannot upload to a private bucket', () async {
      final anon = _anonClient();
      await expectLater(
          anon.storage.from(priv).upload('a.txt', Uint8List(2),
              const FileOptions(contentType: 'text/plain')),
          throwsA(isA<StorageException>()
              .having((e) => e.statusCode, 'status', anyOf(401, 403))));
      await anon.dispose();
    });

    test('public and signed URLs work without a key', () async {
      final data = Uint8List.fromList(utf8.encode('public file'));
      await svc.storage.from(pub).upload(
          'pub.txt', data, const FileOptions(contentType: 'text/plain'));
      final pubUrl = svc.storage.from(pub).getPublicUrl('pub.txt');
      expect((await http.get(Uri.parse(pubUrl))).bodyBytes, data);

      await svc.storage.from(priv).upload(
          'sec.txt', data, const FileOptions(contentType: 'text/plain'));
      expect(
          (await http.get(
                  Uri.parse(svc.storage.from(priv).getPublicUrl('sec.txt'))))
              .statusCode,
          404);
      final signed =
          await svc.storage.from(priv).createSignedUrl('sec.txt', 60);
      expect((await http.get(Uri.parse(signed))).bodyBytes, data);
      final dl = await svc.storage
          .from(priv)
          .createSignedUrl('sec.txt', 60, downloadName: 'x.txt');
      expect((await http.get(Uri.parse(dl))).headers['content-disposition'],
          contains('x.txt'));

      final many = await svc.storage
          .from(priv)
          .createSignedUrls(['sec.txt', 'missing.txt'], 60);
      expect(many[0].signedUrl, isNotNull);
      expect(many[1].error, isNotNull);
    });

    test('signed upload URL lets a client without a key upload one file',
        () async {
      final s =
          await svc.storage.from(priv).createSignedUploadUrl('signed-up.txt');
      final anon = _anonClient();
      await anon.storage.from(priv).uploadToSignedUrl(
          'signed-up.txt',
          s.token,
          Uint8List.fromList(utf8.encode('via token')),
          const FileOptions(contentType: 'text/plain'));
      expect(
          utf8.decode(await svc.storage.from(priv).download('signed-up.txt')),
          'via token');
      await anon.dispose();
    });

    test('image transform: width and height change', () async {
      final png = _makePng(64, 32);
      await svc.storage
          .from(pub)
          .upload('img.png', png, const FileOptions(contentType: 'image/png'));
      final small = await svc.storage.from(pub).download('img.png',
          transform: const TransformOptions(
              width: 16, height: 8, resize: ResizeMode.fill));
      expect(_pngSize(small), (16, 8));
      expect(
          _pngSize(await svc.storage.from(pub).download('img.png')), (64, 32));
      final url = svc.storage.from(pub).getPublicUrl('img.png',
          transform: const TransformOptions(width: 32));
      expect(_pngSize((await http.get(Uri.parse(url))).bodyBytes).$1, 32);
      final signed = await svc.storage.from(pub).createSignedUrl('img.png', 60,
          transform: const TransformOptions(
              width: 8, height: 8, resize: ResizeMode.cover));
      expect(_pngSize((await http.get(Uri.parse(signed))).bodyBytes), (8, 8));
    });

    test('uploadStream sends a large file', () async {
      final rnd = Random(1);
      final data = Uint8List.fromList(
          List.generate(700 * 1024, (_) => rnd.nextInt(256)));
      await svc.storage.from(priv).uploadStream(
          'stream.bin',
          Stream.fromIterable([
            for (var i = 0; i < data.length; i += 65536)
              data.sublist(i, min(i + 65536, data.length))
          ]),
          length: data.length);
      expect(await svc.storage.from(priv).download('stream.bin'), data);
    });

    test('resumable upload in chunks, and resume after a break', () async {
      final rnd = Random(2);
      final data = Uint8List.fromList(
          List.generate(1024 * 1024 + 123, (_) => rnd.nextInt(256)));
      final up = svc.storage.from(priv).resumable('tus.bin', data,
          options: const FileOptions(contentType: 'application/octet-stream'),
          chunkSize: 256 * 1024);
      final progress = <int>[];
      up.onProgress = (s, t) => progress.add(s);
      await up.start();
      expect(progress.length, 5);
      expect(progress.last, data.length);
      expect(await svc.storage.from(priv).download('tus.bin'), data);

      // Break the upload after one chunk (a second Upload object with the same URL), then continue.
      final first = svc.storage
          .from(priv)
          .resumable('tus2.bin', data, chunkSize: 300 * 1024);
      var chunks = 0;
      first.onProgress = (s, t) {
        if (++chunks == 1) throw const _Stop();
      };
      await expectLater(first.start(retriesPerChunk: 0), throwsA(isA<_Stop>()));
      expect(first.offset, 300 * 1024);
      first.onProgress = null;
      await first.start();
      expect(await svc.storage.from(priv).download('tus2.bin'), data);
    });
  });

  group('functions', () {
    test('invoke sends JSON and the session token, and reads JSON back',
        () async {
      final c = await _user('fn');
      final res = await c.functions
          .invoke('echo', body: {'a': 1}, headers: {'x-custom': 'yes'});
      final data = res.data as Map;
      expect(data['method'], 'POST');
      expect(data['body'], {'a': 1});
      expect(data['hasAuth'], isTrue);
      expect(data['custom'], 'yes');
      final get = await c.functions
          .invoke('echo', method: HttpMethod.get, queryParameters: {'q': '1'});
      expect((get.data as Map)['query'], {'q': '1'});
      await c.dispose();
    });

    test('a non-2xx answer is a FunctionException with the body', () async {
      final c = _anonClient();
      await expectLater(
          c.functions.invoke('echo', queryParameters: {'fail': '1'}),
          throwsA(isA<FunctionException>()
              .having((e) => e.status, 'status', 418)
              .having(
                  (e) => e.details, 'details', {'error': 'asked to fail'})));
      await c.dispose();
    });

    test('an unknown function is a 404 FunctionException', () async {
      final c = _anonClient();
      await expectLater(
          c.functions.invoke('nope-$_stamp'),
          throwsA(
              isA<FunctionException>().having((e) => e.status, 'status', 404)));
      await c.dispose();
    });
  });

  group('realtime', () {
    test('broadcast with self, between two clients, and by HTTP', () async {
      final a = _anonClient();
      final b = _anonClient();
      final got = <Map<String, dynamic>>[];
      final self = <Map<String, dynamic>>[];
      final chB = b.realtime
          .channel('bc-$_stamp')
          .onBroadcast(event: 'ping', callback: got.add);
      await chB.subscribeAndWait();
      final chA = a.realtime
          .channel(
              'bc-$_stamp', const RealtimeChannelConfig(self: true, ack: true))
          .onBroadcast(event: 'ping', callback: self.add);
      await chA.subscribeAndWait();
      expect(await chA.sendBroadcastMessage(event: 'ping', payload: {'n': 1}),
          ChannelResponse.ok);
      await until(() => got.isNotEmpty && self.isNotEmpty);
      expect(got.single['payload'], {'n': 1});
      expect(self.single['payload'], {'n': 1});

      // A channel that is not joined sends over HTTP.
      final c = _anonClient();
      expect(
          await c.realtime
              .channel('bc-$_stamp')
              .sendBroadcastMessage(event: 'ping', payload: {'n': 2}),
          ChannelResponse.ok);
      await until(() => got.length == 2);
      expect(got.last['payload'], {'n': 2});
      await a.dispose();
      await b.dispose();
      await c.dispose();
    });

    test('presence: track, sync, join, leave', () async {
      final a = _anonClient();
      final b = _anonClient();
      final joined = <String>[];
      final left = <String>[];
      var syncs = 0;
      final chB = b.realtime
          .channel('pr-$_stamp', const RealtimeChannelConfig(key: 'bob'))
          .onPresenceSync(() => syncs++)
          .onPresenceJoin((p) => joined.add(p.key))
          .onPresenceLeave((p) => left.add(p.key));
      await chB.subscribeAndWait();
      final chA = a.realtime
          .channel('pr-$_stamp', const RealtimeChannelConfig(key: 'ann'))
          .onPresenceSync(() {});
      await chA.subscribeAndWait();
      expect(await chA.track({'status': 'online'}), ChannelResponse.ok);
      await until(() => joined.contains('ann'));
      expect(chB.presenceState()['ann'], [
        {'status': 'online'}
      ]);
      expect(syncs, greaterThan(0));
      expect(await chA.untrack(), ChannelResponse.ok);
      await until(() => left.contains('ann'));
      expect(chB.presenceState().containsKey('ann'), isFalse);
      await a.dispose();
      await b.dispose();
    });

    test('postgres_changes: insert, update and delete arrive', () async {
      final rt = _anonClient();
      final svc = _serviceClient();
      final events = <PostgresChangePayload>[];
      // DELETE events carry only the primary key of the old row, so a filter on another column drops them.
      final ch = rt.realtime.channel('pg-$_stamp').onPostgresChanges(
            event: PostgresChangeEvent.all,
            table: 'items',
            callback: events.add,
          );
      await ch.subscribeAndWait();
      final row =
          (await svc.from('items').insert({'name': 'rt-$_stamp'}).select())
              .single;
      final id = row['id'];
      bool mine(PostgresChangePayload e, PostgresChangeEvent t) =>
          e.eventType == t && (e.newRecord['id'] ?? e.oldRecord['id']) == id;
      await until(() => events.any((e) => mine(e, PostgresChangeEvent.insert)));
      expect(
          events
              .firstWhere((e) => mine(e, PostgresChangeEvent.insert))
              .newRecord['name'],
          'rt-$_stamp');
      await svc.from('items').update({
        'meta': {'k': 1}
      }).eq('id', id);
      await until(() => events.any((e) => mine(e, PostgresChangeEvent.update)));
      expect(
          events
              .firstWhere((e) => mine(e, PostgresChangeEvent.update))
              .newRecord['meta'],
          {'k': 1});
      await svc.from('items').delete().eq('id', id);
      await until(() => events.any((e) => mine(e, PostgresChangeEvent.delete)));
      await rt.dispose();
      await svc.dispose();
    });

    test('postgres_changes: a filter keeps other rows out', () async {
      final rt = _anonClient();
      final svc = _serviceClient();
      final events = <PostgresChangePayload>[];
      final ch = rt.realtime.channel('pgf-$_stamp').onPostgresChanges(
            event: PostgresChangeEvent.insert,
            table: 'items',
            filter: 'name=eq.keep-$_stamp',
            callback: events.add,
          );
      await ch.subscribeAndWait();
      final other =
          (await svc.from('items').insert({'name': 'other-$_stamp'}).select())
              .single;
      final keep =
          (await svc.from('items').insert({'name': 'keep-$_stamp'}).select())
              .single;
      await until(() => events.isNotEmpty);
      await Future<void>.delayed(const Duration(milliseconds: 300));
      expect(events.map((e) => e.newRecord['id']), [keep['id']]);
      await svc
          .from('items')
          .delete()
          .inFilter('id', [other['id'], keep['id']]);
      await rt.dispose();
      await svc.dispose();
    });

    test('a bad access token fails the join with the server message', () async {
      final c = _anonClient();
      c.realtime.setAuth('not-a-jwt');
      final errors = <Object?>[];
      c.realtime.channel('bad-$_stamp').subscribe((s, e) {
        if (s == SubscribeStatus.channelError) errors.add(e);
      });
      await until(() => errors.isNotEmpty, ms: 8000);
      expect(errors.first, contains('MalformedJWT'));
      await c.dispose();
    });

    test('a bad apikey is refused when the socket opens', () async {
      final c = KilerstackClient(_url!, 'not-a-jwt',
          options: const KilerstackOptions(autoRefreshToken: false));
      final errors = <Object?>[];
      c.realtime.channel('bad2-$_stamp').subscribe((s, e) {
        if (s == SubscribeStatus.channelError) errors.add(e);
      });
      await until(() => errors.isNotEmpty, ms: 8000);
      expect(errors.first, isNotNull);
      await c.dispose();
    });

    test('a binding on a table that is not published is a channelError',
        () async {
      final c = _anonClient();
      final errors = <Object?>[];
      final ch = c.realtime.channel('np-$_stamp').onPostgresChanges(
          event: PostgresChangeEvent.all,
          table: 'no_such_table_$_stamp',
          callback: (_) {});
      ch.subscribe((s, e) {
        if (s == SubscribeStatus.channelError) errors.add(e);
      });
      await until(() => errors.isNotEmpty, ms: 12000);
      expect(errors.first, contains('Unable to subscribe to changes'));
      await c.dispose();
    });

    test('signing in on a joined client keeps the channel working', () async {
      final c = _anonClient();
      final got = <Map<String, dynamic>>[];
      final ch = c.realtime
          .channel('tok-$_stamp', const RealtimeChannelConfig(self: true))
          .onBroadcast(event: 'e', callback: got.add);
      await ch.subscribeAndWait();
      await c.auth.signUp(email: 'rt-$_stamp@example.com', password: _password);
      // The client sends the new token to the open channel by itself.
      await Future<void>.delayed(const Duration(milliseconds: 300));
      expect(ch.isJoined, isTrue);
      await ch.sendBroadcastMessage(event: 'e', payload: {'after': 'sign-in'});
      await until(() => got.isNotEmpty);
      expect(got.single['payload'], {'after': 'sign-in'});
      await c.dispose();
    });
  });
}

class _Stop implements Exception {
  const _Stop();
}

/// Poll until [cond] holds.
Future<void> until(bool Function() cond, {int ms = 10000}) async {
  final end = DateTime.now().add(Duration(milliseconds: ms));
  while (!cond()) {
    if (DateTime.now().isAfter(end)) {
      throw StateError('condition not met within $ms ms');
    }
    await Future<void>.delayed(const Duration(milliseconds: 25));
  }
}

// ---------------------------------------------------------------- helpers

String _totp(String base32Secret) {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
  var bits = 0, value = 0;
  final key = <int>[];
  for (final ch in base32Secret.toUpperCase().replaceAll('=', '').split('')) {
    value = (value << 5) | alphabet.indexOf(ch);
    bits += 5;
    if (bits >= 8) {
      key.add((value >> (bits - 8)) & 0xff);
      bits -= 8;
    }
  }
  final counter = DateTime.now().millisecondsSinceEpoch ~/ 1000 ~/ 30;
  final msg = ByteData(8)..setUint64(0, counter);
  final h = Hmac(sha1, key).convert(msg.buffer.asUint8List()).bytes;
  final o = h.last & 0xf;
  final bin =
      ((h[o] & 0x7f) << 24) | (h[o + 1] << 16) | (h[o + 2] << 8) | h[o + 3];
  return (bin % 1000000).toString().padLeft(6, '0');
}

Uint8List _makePng(int w, int h) {
  final raw = BytesBuilder();
  for (var y = 0; y < h; y++) {
    raw.addByte(0);
    for (var x = 0; x < w; x++) {
      raw.add([x * 255 ~/ w, y * 255 ~/ h, 128]);
    }
  }
  final crcTable = List<int>.generate(256, (n) {
    var c = n;
    for (var k = 0; k < 8; k++) {
      c = (c & 1) != 0 ? 0xedb88320 ^ (c >> 1) : c >> 1;
    }
    return c;
  });
  int crc(List<int> bytes) {
    var c = 0xffffffff;
    for (final b in bytes) {
      c = crcTable[(c ^ b) & 0xff] ^ (c >> 8);
    }
    return c ^ 0xffffffff;
  }

  List<int> chunk(String type, List<int> data) {
    final body = [...ascii.encode(type), ...data];
    final len = ByteData(4)..setUint32(0, data.length);
    final c = ByteData(4)..setUint32(0, crc(body));
    return [...len.buffer.asUint8List(), ...body, ...c.buffer.asUint8List()];
  }

  final ihdr = ByteData(13)
    ..setUint32(0, w)
    ..setUint32(4, h)
    ..setUint8(8, 8)
    ..setUint8(9, 2);
  return Uint8List.fromList([
    0x89,
    0x50,
    0x4e,
    0x47,
    0x0d,
    0x0a,
    0x1a,
    0x0a,
    ...chunk('IHDR', ihdr.buffer.asUint8List()),
    ...chunk('IDAT', ZLibCodec().encode(raw.toBytes())),
    ...chunk('IEND', const []),
  ]);
}

(int, int) _pngSize(List<int> bytes) {
  expect(bytes.sublist(1, 4), ascii.encode('PNG'),
      reason: 'the answer is a PNG');
  final d = ByteData.sublistView(Uint8List.fromList(bytes.sublist(16, 24)));
  return (d.getUint32(0), d.getUint32(4));
}
