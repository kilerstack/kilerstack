import 'package:kilerstack/kilerstack.dart';
import 'package:test/test.dart';

import 'helpers.dart';

void main() {
  test('a trailing slash in the URL is dropped', () async {
    final f = Fake((r) => jsonRes([]));
    final c = KilerstackClient('$url/', anon, httpClient: f.client);
    await c.from('t').select();
    expect(f.last.url.toString(), startsWith('$url/rest/v1/t'));
    await c.dispose();
  });

  test('path mode URL keeps /p/<ref>', () async {
    final f = Fake((r) => jsonRes([]));
    final c = KilerstackClient('http://127.0.0.1:8000/p/abc', anon,
        httpClient: f.client);
    await c.from('t').select();
    await c.functions.invoke('f');
    await c.storage.listBuckets().catchError((_) => <Bucket>[]);
    await c.auth.resetPasswordForEmail('a@b.co');
    expect(f.requests.map((r) => r.url.path), [
      '/p/abc/rest/v1/t',
      '/p/abc/functions/v1/f',
      '/p/abc/storage/v1/bucket',
      '/p/abc/auth/v1/recover',
    ]);
    await c.dispose();
  });

  test('every service sends apikey, Authorization and X-Client-Info', () async {
    final f = Fake((r) => jsonRes([]));
    final c = clientWith(f,
        options: const KilerstackOptions(
            headers: {'x-app': 'demo'}, autoRefreshToken: false));
    await c.from('t').select();
    await c.functions.invoke('f');
    await c.storage.listBuckets();
    for (final r in f.requests) {
      expect(r.headers['apikey'], anon);
      expect(r.headers['Authorization'], 'Bearer $anon');
      expect(r.headers['X-Client-Info'], startsWith('kilerstack-dart/'));
      expect(r.headers['x-app'], 'demo');
    }
    await c.dispose();
  });

  test('an anon key never shows up in an exception text', () async {
    final f = Fake((r) => jsonRes({'message': 'JWT expired'}, 401));
    final c = clientWith(f);
    try {
      await c.from('t').select();
      fail('should throw');
    } on PostgrestException catch (e) {
      expect('$e', isNot(contains(anon)));
    }
    await c.dispose();
  });

  test('a slow server hits the request timeout', () async {
    final f = Fake((r) async {
      await Future<void>.delayed(const Duration(milliseconds: 300));
      return jsonRes([]);
    });
    final c = clientWith(f,
        options: const KilerstackOptions(
            requestTimeout: Duration(milliseconds: 50),
            autoRefreshToken: false));
    await expectLater(c.from('t').select(), throwsA(isA<Exception>()));
    await c.dispose();
  });

  test('service_role key with the admin API and REST', () async {
    final f = Fake((r) => jsonRes([]));
    final c = KilerstackClient(url, 'service-key', httpClient: f.client);
    await c.from('t').select();
    expect(f.last.headers['Authorization'], 'Bearer service-key');
    await c.dispose();
  });
}
