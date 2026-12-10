import 'dart:typed_data';

import 'package:http/http.dart' as http;
import 'package:kilerstack/kilerstack.dart';
import 'package:test/test.dart';

import 'helpers.dart';

void main() {
  test('invoke sends JSON and decodes a JSON answer', () async {
    final f = Fake((r) => jsonRes({'hello': 'world'}));
    final c = clientWith(f);
    final res = await c.functions
        .invoke('hello', body: {'name': 'x'}, headers: {'x-custom': '1'});
    expect(f.last.method, 'POST');
    expect(f.last.url.path, '/functions/v1/hello');
    expect(f.last.headers['Content-Type'], 'application/json');
    expect(f.last.headers['x-custom'], '1');
    expect(f.last.headers['apikey'], anon);
    expect(f.lastBody, {'name': 'x'});
    expect(res.status, 200);
    expect(res.data, {'hello': 'world'});
    await c.dispose();
  });

  test('a String body is text, a Uint8List body is binary', () async {
    final f = Fake((r) => http.Response('pong', 200,
        headers: {'content-type': 'text/plain; charset=utf-8'}));
    final c = clientWith(f);
    final res = await c.functions.invoke('echo', body: 'ping');
    expect(f.last.headers['Content-Type'], startsWith('text/plain'));
    expect(f.last.body, 'ping');
    expect(res.data, 'pong');
    await c.functions.invoke('echo', body: Uint8List.fromList([1, 2, 3]));
    expect(f.last.headers['Content-Type'], 'application/octet-stream');
    expect(f.last.bodyBytes, [1, 2, 3]);
    await c.dispose();
  });

  test('a binary answer comes back as bytes', () async {
    final f = Fake((r) => http.Response.bytes([9, 8, 7], 200,
        headers: {'content-type': 'image/png'}));
    final c = clientWith(f);
    final res = await c.functions.invoke('img');
    expect(res.data, isA<Uint8List>());
    expect(res.data, [9, 8, 7]);
    await c.dispose();
  });

  test('method and query parameters', () async {
    final f = Fake((r) => jsonRes({}));
    final c = clientWith(f);
    await c.functions
        .invoke('q', method: HttpMethod.get, queryParameters: {'a': '1'});
    expect(f.last.method, 'GET');
    expect(f.last.url.queryParameters, {'a': '1'});
    await c.dispose();
  });

  test('a non-2xx answer throws FunctionException with the details', () async {
    final f = Fake((r) => jsonRes({'error': 'bad'}, 400));
    final c = clientWith(f);
    await expectLater(
        c.functions.invoke('x'),
        throwsA(isA<FunctionException>()
            .having((e) => e.status, 'status', 400)
            .having((e) => e.details, 'details', {'error': 'bad'})));
    await c.dispose();
  });

  test('x-relay-error is a FunctionRelayException', () async {
    final f = Fake(
        (r) => jsonRes({'message': 'down'}, 500, {'x-relay-error': 'true'}));
    final c = clientWith(f);
    await expectLater(
        c.functions.invoke('x'), throwsA(isA<FunctionRelayException>()));
    await c.dispose();
  });

  test('the function call carries the session token', () async {
    final f = Fake((r) =>
        r.url.path.contains('/auth/') ? jsonRes(sessionJson()) : jsonRes({}));
    final c = clientWith(f);
    final s = (await c.auth.signInWithPassword(email: 'a@b.co', password: 'pw'))
        .session!;
    await c.functions.invoke('x');
    expect(f.last.headers['Authorization'], 'Bearer ${s.accessToken}');
    await c.dispose();
  });
}
