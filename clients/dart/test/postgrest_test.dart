import 'dart:convert';

import 'package:http/http.dart' as http;
import 'package:kilerstack/kilerstack.dart';
import 'package:test/test.dart';

import 'helpers.dart';

void main() {
  late Fake f;
  late KilerstackClient c;
  http.Response Function(http.Request) answer = (r) => jsonRes([]);
  setUp(() {
    answer = (r) => jsonRes([
          {'id': 1}
        ]);
    f = Fake((r) => answer(r));
    c = clientWith(f);
  });
  tearDown(() => c.dispose());

  Map<String, List<String>> q() => f.last.url.queryParametersAll;

  group('select and filters', () {
    test('select sends GET with apikey and decodes rows', () async {
      final rows = await c.from('todos').select();
      expect(f.last.method, 'GET');
      expect(f.last.url.path, '/rest/v1/todos');
      expect(q()['select'], ['*']);
      expect(f.last.headers['apikey'], anon);
      expect(rows, [
        {'id': 1}
      ]);
    });

    test('columns lose spaces outside quotes and keep embedded resources',
        () async {
      await c
          .from('todos')
          .select('id, title, owner:users( name, "full name" )');
      expect(q()['select'], ['id,title,owner:users(name,"full name")']);
    });

    test('every filter makes the PostgREST query', () async {
      await c
          .from('t')
          .select()
          .eq('a', 1)
          .neq('b', 'x')
          .gt('c', 2)
          .gte('d', 3)
          .lt('e', 4)
          .lte('f', 5)
          .like('g', 'a%')
          .ilike('h', 'B%')
          .isFilter('i', null)
          .isFilter('j', true)
          .inFilter('k', [1, 'a b', 'c,d'])
          .contains('l', ['x', 'y'])
          .containedBy('m', {'k': 1})
          .overlaps('n', [1, 2])
          .textSearch('o', 'cat & dog',
              config: 'english', type: TextSearchType.websearch)
          .not('p', 'eq', 'z')
          .not('q', 'in', [1, 2])
          .or('r.eq.1,s.eq.2')
          .match({'t': 'u', 'v': 'w'})
          .filter('x', 'gte', 9);
      final m = q();
      expect(m['a'], ['eq.1']);
      expect(m['b'], ['neq.x']);
      expect(m['c'], ['gt.2']);
      expect(m['d'], ['gte.3']);
      expect(m['e'], ['lt.4']);
      expect(m['f'], ['lte.5']);
      expect(m['g'], ['like.a%']);
      expect(m['h'], ['ilike.B%']);
      expect(m['i'], ['is.null']);
      expect(m['j'], ['is.true']);
      expect(m['k'], ['in.(1,"a b","c,d")']);
      expect(m['l'], ['cs.{x,y}']);
      expect(m['m'], ['cd.{"k":1}']);
      expect(m['n'], ['ov.{1,2}']);
      expect(m['o'], ['wfts(english).cat & dog']);
      expect(m['p'], ['not.eq.z']);
      expect(m['q'], ['not.in.(1,2)']);
      expect(m['or'], ['(r.eq.1,s.eq.2)']);
      expect(m['t'], ['eq.u']);
      expect(m['v'], ['eq.w']);
      expect(m['x'], ['gte.9']);
    });

    test('two filters on one column both go to the server', () async {
      await c.from('t').select().gte('age', 18).lt('age', 65);
      expect(q()['age'], ['gte.18', 'lt.65']);
    });

    test('order, limit and range', () async {
      await c
          .from('t')
          .select()
          .order('a')
          .order('b', ascending: false, nullsFirst: true)
          .limit(5)
          .range(10, 19);
      expect(q()['order'], ['a.asc,b.desc.nullsfirst']);
      expect(q()['offset'], ['10']);
      expect(q()['limit'], ['10']);
      await c
          .from('t')
          .select('*, c(*)')
          .order('x', referencedTable: 'c')
          .limit(2, referencedTable: 'c');
      expect(q()['c.order'], ['x.asc']);
      expect(q()['c.limit'], ['2']);
    });

    test(
        'schema() sets Accept-Profile for reads and Content-Profile for writes',
        () async {
      await c.schema('private').from('t').select();
      expect(f.last.headers['Accept-Profile'], 'private');
      await c.schema('private').from('t').insert({'a': 1});
      expect(f.last.headers['Content-Profile'], 'private');
      expect(f.last.headers.containsKey('Accept-Profile'), isFalse);
    });

    test('the schema option applies to every call', () async {
      final c2 = clientWith(f,
          options:
              const KilerstackOptions(schema: 'api', autoRefreshToken: false));
      await c2.from('t').select();
      expect(f.last.headers['Accept-Profile'], 'api');
      await c2.dispose();
    });
  });

  group('writes', () {
    test('insert is minimal by default and returns null', () async {
      answer = (r) => http.Response('', 201);
      final r = await c.from('t').insert({'a': 1});
      expect(r, isNull);
      expect(f.last.method, 'POST');
      expect(f.last.headers['Prefer'], 'return=minimal');
      expect(f.last.headers['Content-Type'], 'application/json');
      expect(f.lastBody, {'a': 1});
    });

    test('insert().select() returns the rows', () async {
      answer = (r) => jsonRes([
            {'id': 7, 'a': 1}
          ], 201);
      final rows = await c.from('t').insert({'a': 1}).select('id, a');
      expect(f.last.headers['Prefer'], 'return=representation');
      expect(q()['select'], ['id,a']);
      expect(rows.single['id'], 7);
    });

    test('bulk insert sends the union of the keys as columns', () async {
      answer = (r) => http.Response('', 201);
      await c.from('t').insert([
        {'a': 1},
        {'b': 2}
      ], defaultToNull: false);
      expect(q()['columns'], ['"a","b"']);
      expect(f.last.headers['Prefer'], contains('missing=default'));
      expect(jsonDecode(f.last.body), hasLength(2));
    });

    test('upsert sets on_conflict and the merge resolution', () async {
      answer = (r) => http.Response('', 201);
      await c.from('t').upsert({'id': 1}, onConflict: 'id');
      expect(q()['on_conflict'], ['id']);
      expect(f.last.headers['Prefer'], contains('resolution=merge-duplicates'));
      await c.from('t').upsert({'id': 1}, ignoreDuplicates: true);
      expect(
          f.last.headers['Prefer'], contains('resolution=ignore-duplicates'));
    });

    test('update and delete use PATCH and DELETE with filters', () async {
      answer = (r) => http.Response('', 204);
      await c.from('t').update({'a': 2}).eq('id', 1);
      expect(f.last.method, 'PATCH');
      expect(q()['id'], ['eq.1']);
      expect(f.lastBody, {'a': 2});
      await c.from('t').delete().eq('id', 1);
      expect(f.last.method, 'DELETE');
    });
  });

  group('results', () {
    test('count comes from Content-Range', () async {
      answer = (r) => jsonRes(
          [
            {'id': 1}
          ],
          200,
          {'content-range': '0-0/573'});
      final r = await c.from('t').select().count(CountOption.exact).response();
      expect(f.last.headers['Prefer'], 'count=exact');
      expect(r.count, 573);
      expect(r.status, 200);
    });

    test('head and count send HEAD and return the count only', () async {
      answer =
          (r) => http.Response('', 200, headers: {'content-range': '*/12'});
      final r = await c
          .from('t')
          .select()
          .head()
          .count(CountOption.planned)
          .response();
      expect(f.last.method, 'HEAD');
      expect(r.count, 12);
      expect(r.data, isEmpty);
    });

    test('single() asks for one object', () async {
      answer = (r) => jsonRes({'id': 1});
      final row = await c.from('t').select().eq('id', 1).single();
      expect(f.last.headers['Accept'], 'application/vnd.pgrst.object+json');
      expect(row, {'id': 1});
    });

    test('single() throws PGRST116 when no row matches', () async {
      answer = (r) => jsonRes({
            'code': 'PGRST116',
            'details': 'The result contains 0 rows',
            'hint': null,
            'message': 'JSON object requested, multiple (or no) rows returned',
          }, 406);
      await expectLater(
          c.from('t').select().single(),
          throwsA(isA<PostgrestException>()
              .having((e) => e.code, 'code', 'PGRST116')
              .having((e) => e.statusCode, 'status', 406)));
    });

    test('maybeSingle() returns null for no row, and throws for many',
        () async {
      answer = (r) => jsonRes({
            'code': 'PGRST116',
            'details': 'The result contains 0 rows',
            'message': 'x'
          }, 406);
      expect(await c.from('t').select().maybeSingle(), isNull);
      answer = (r) => jsonRes({
            'code': 'PGRST116',
            'details': 'The result contains 2 rows',
            'message': 'x'
          }, 406);
      await expectLater(c.from('t').select().maybeSingle(),
          throwsA(isA<PostgrestException>()));
      answer = (r) => jsonRes({'id': 3});
      expect(await c.from('t').select().maybeSingle(), {'id': 3});
    });

    test('csv() returns text', () async {
      answer = (r) => http.Response('id,a\n1,x\n', 200,
          headers: {'content-type': 'text/csv'});
      final text = await c.from('t').select().csv();
      expect(f.last.headers['Accept'], 'text/csv');
      expect(text, 'id,a\n1,x\n');
    });

    test('an error becomes PostgrestException with all fields', () async {
      answer = (r) => jsonRes({
            'code': '23505',
            'details': 'Key (id)=(1) already exists.',
            'hint': null,
            'message': 'duplicate key'
          }, 409);
      await expectLater(
          c.from('t').insert({'id': 1}),
          throwsA(isA<PostgrestException>()
              .having((e) => e.code, 'code', '23505')
              .having((e) => e.message, 'message', 'duplicate key')
              .having((e) => e.details, 'details', contains('already exists'))
              .having((e) => e.statusCode, 'status', 409)));
    });

    test('a body that is not JSON still gives a PostgrestException', () async {
      answer = (r) => http.Response('Bad gateway', 502);
      await expectLater(
          c.from('t').select(),
          throwsA(isA<PostgrestException>()
              .having((e) => e.message, 'message', 'Bad gateway')));
    });

    test('the builder works with then, catchError and timeout like a Future',
        () async {
      answer = (r) => jsonRes([
            {'id': 1}
          ]);
      final n = await c.from('t').select().then((rows) => rows.length);
      expect(n, 1);
      answer = (r) => jsonRes({'message': 'no'}, 400);
      final e = await c
          .from('t')
          .select()
          .then<Object?>((v) => v)
          .catchError((Object e) => e);
      expect(e, isA<PostgrestException>());
      answer = (r) => jsonRes([]);
      expect(await c.from('t').select().timeout(const Duration(seconds: 2)),
          isEmpty);
    });

    test('no request goes out until you await', () async {
      final b = c.from('t').select().eq('a', 1);
      expect(b, isNotNull);
      expect(f.requests, isEmpty);
    });
  });

  group('rpc', () {
    test('POST with a JSON body', () async {
      answer = (r) => jsonRes(42);
      final v = await c.rpc('add', params: {'a': 1, 'b': 2});
      expect(f.last.method, 'POST');
      expect(f.last.url.path, '/rest/v1/rpc/add');
      expect(f.lastBody, {'a': 1, 'b': 2});
      expect(v, 42);
    });

    test('get: true puts the params in the URL, lists as arrays', () async {
      answer = (r) => jsonRes([]);
      await c.rpc('f',
          params: {
            'a': 1,
            'ids': [1, 2]
          },
          get: true);
      expect(f.last.method, 'GET');
      expect(q()['a'], ['1']);
      expect(q()['ids'], ['{1,2}']);
    });

    test('head: true and filters on a set-returning function', () async {
      answer = (r) => http.Response('', 200, headers: {'content-range': '*/3'});
      final r =
          await c.rpc('f', head: true, count: CountOption.exact).response();
      expect(f.last.method, 'HEAD');
      expect(r.count, 3);
      answer = (r) => jsonRes([
            {'id': 1}
          ]);
      await c.rpc('g').eq('id', 1).limit(1);
      expect(q()['id'], ['eq.1']);
    });
  });
}
