import 'dart:convert';
import 'dart:typed_data';

import 'package:http/http.dart' as http;
import 'package:kilerstack/kilerstack.dart';
import 'package:test/test.dart';

import 'helpers.dart';

void main() {
  late Fake f;
  late KilerstackClient c;
  http.Response Function(http.Request) answer = (r) => jsonRes({});
  setUp(() {
    answer = (r) => jsonRes({});
    f = Fake((r) => answer(r));
    c = clientWith(f);
  });
  tearDown(() => c.dispose());

  group('buckets', () {
    test('create, get, list, update, empty, delete', () async {
      answer = (r) => jsonRes({'name': 'pics'});
      expect(
          await c.storage.createBucket(
              'pics',
              const BucketOptions(
                  public: true,
                  fileSizeLimit: 1000,
                  allowedMimeTypes: ['image/png'])),
          'pics');
      expect(f.last.url.path, '/storage/v1/bucket');
      expect(f.lastBody, {
        'id': 'pics',
        'name': 'pics',
        'public': true,
        'file_size_limit': 1000,
        'allowed_mime_types': ['image/png']
      });

      answer = (r) => jsonRes({
            'id': 'pics',
            'name': 'pics',
            'public': true,
            'file_size_limit': 5,
            'allowed_mime_types': ['image/png']
          });
      final b = await c.storage.getBucket('pics');
      expect(b.public, isTrue);
      expect(b.fileSizeLimit, 5);
      expect(b.allowedMimeTypes, ['image/png']);

      answer = (r) => jsonRes([
            {'id': 'a', 'name': 'a', 'public': false},
            {'id': 'b', 'name': 'b', 'public': true}
          ]);
      expect((await c.storage.listBuckets()).map((x) => x.id), ['a', 'b']);

      answer = (r) => jsonRes({'message': 'Successfully updated'});
      await c.storage.updateBucket('pics', const BucketOptions(public: false));
      expect(f.last.method, 'PUT');
      expect(f.lastBody['public'], false);

      await c.storage.emptyBucket('pics');
      expect(f.last.url.path, '/storage/v1/bucket/pics/empty');
      await c.storage.deleteBucket('pics');
      expect(f.last.method, 'DELETE');
    });

    test('an error becomes StorageException', () async {
      answer = (r) => jsonRes({
            'statusCode': '409',
            'error': 'Duplicate',
            'message': 'The resource already exists'
          }, 409);
      await expectLater(
          c.storage.createBucket('x'),
          throwsA(isA<StorageException>()
              .having((e) => e.statusCode, 'status', 409)
              .having(
                  (e) => e.message, 'message', contains('already exists'))));
    });
  });

  group('files', () {
    test('upload sends the bytes, headers and encodes the path', () async {
      answer = (r) => jsonRes({'Id': 'i', 'Key': 'pics/a b/c.png'});
      final key = await c.storage.from('pics').upload(
          'a b/c.png',
          Uint8List.fromList([1, 2, 3]),
          const FileOptions(
              contentType: 'image/png',
              upsert: true,
              cacheControl: '60',
              metadata: {'k': 'v'}));
      expect(key, 'pics/a b/c.png');
      expect(f.last.method, 'POST');
      expect(f.last.url.path, '/storage/v1/object/pics/a%20b/c.png');
      expect(f.last.bodyBytes, [1, 2, 3]);
      expect(f.last.headers['Content-Type'], 'image/png');
      expect(f.last.headers['x-upsert'], 'true');
      expect(f.last.headers['Cache-Control'], 'max-age=60');
      expect(
          jsonDecode(utf8.decode(base64.decode(f.last.headers['x-metadata']!))),
          {'k': 'v'});
    });

    test('uploadStream sends a stream with its length', () async {
      answer = (r) => jsonRes({'Key': 'pics/big.bin'});
      final data = Stream.fromIterable([
        [1, 2],
        [3, 4, 5]
      ]);
      await c.storage.from('pics').uploadStream('big.bin', data, length: 5);
      expect(f.last.bodyBytes, [1, 2, 3, 4, 5]);
    });

    test('update uses PUT; a 400 throws', () async {
      answer = (r) => jsonRes({'Key': 'pics/a'});
      await c.storage.from('pics').update('a', Uint8List(1));
      expect(f.last.method, 'PUT');
      answer = (r) => jsonRes({
            'statusCode': '400',
            'error': 'InvalidMimeType',
            'message': 'mime type not supported'
          }, 400);
      await expectLater(c.storage.from('pics').upload('a', Uint8List(1)),
          throwsA(isA<StorageException>()));
    });

    test('download returns bytes; with a transform it uses render/image',
        () async {
      answer = (r) => http.Response.bytes([7, 7], 200);
      expect(await c.storage.from('pics').download('a.png'), [7, 7]);
      expect(f.last.url.path, '/storage/v1/object/pics/a.png');
      await c.storage.from('pics').download('a.png',
          transform: const TransformOptions(
              width: 100, height: 50, resize: ResizeMode.contain, quality: 70));
      expect(
          f.last.url.path, '/storage/v1/render/image/authenticated/pics/a.png');
      expect(f.last.url.queryParameters, {
        'width': '100',
        'height': '50',
        'resize': 'contain',
        'quality': '70'
      });
    });

    test('list sends prefix, paging, sort and search', () async {
      answer = (r) => jsonRes([
            {
              'name': 'a.png',
              'id': 'x',
              'metadata': {'size': 3}
            },
            {'name': 'dir', 'id': null}
          ]);
      final r = await c.storage.from('pics').list(
          'folder',
          const SearchOptions(
              limit: 10,
              offset: 5,
              sortBy: SortBy(column: 'created_at', order: 'desc'),
              search: 'a'));
      expect(f.last.url.path, '/storage/v1/object/list/pics');
      expect(f.lastBody, {
        'prefix': 'folder/',
        'limit': 10,
        'offset': 5,
        'sortBy': {'column': 'created_at', 'order': 'desc'},
        'search': 'a'
      });
      expect(r.first.metadata!['size'], 3);
      expect(r.last.id, isNull);
    });

    test('remove, move and copy', () async {
      answer = (r) => jsonRes([
            {'name': 'a'}
          ]);
      final gone = await c.storage.from('pics').remove(['a', 'b']);
      expect(f.last.method, 'DELETE');
      expect(f.lastBody, {
        'prefixes': ['a', 'b']
      });
      expect(gone.single.name, 'a');

      answer = (r) => jsonRes({'message': 'Successfully moved'});
      await c.storage.from('pics').move('a', 'b', destinationBucket: 'other');
      expect(f.last.url.path, '/storage/v1/object/move');
      expect(f.lastBody, {
        'bucketId': 'pics',
        'sourceKey': 'a',
        'destinationKey': 'b',
        'destinationBucket': 'other'
      });

      answer = (r) => jsonRes({'Key': 'pics/b'});
      expect(await c.storage.from('pics').copy('a', 'b'), 'pics/b');
      expect(f.last.url.path, '/storage/v1/object/copy');
    });
  });

  group('URLs', () {
    test('getPublicUrl makes no request', () {
      final u = c.storage.from('pics').getPublicUrl('a b/c.png');
      expect(u, '$url/storage/v1/object/public/pics/a%20b/c.png');
      expect(f.requests, isEmpty);
    });

    test('getPublicUrl with transform and download', () {
      final u = Uri.parse(c.storage.from('pics').getPublicUrl('c.png',
          transform: const TransformOptions(width: 64), downloadName: 'x.png'));
      expect(u.path, '/storage/v1/render/image/public/pics/c.png');
      expect(u.queryParameters, {'width': '64', 'download': 'x.png'});
      final d = c.storage.from('pics').getPublicUrl('c.png', download: true);
      expect(d, endsWith('/object/public/pics/c.png?download='));
    });

    test('createSignedUrl builds a full URL from the relative one', () async {
      answer =
          (r) => jsonRes({'signedURL': '/object/sign/pics/a.png?token=tok'});
      final u = await c.storage
          .from('pics')
          .createSignedUrl('a.png', 60, download: true);
      expect(f.lastBody, {'expiresIn': 60});
      expect(u, '$url/storage/v1/object/sign/pics/a.png?token=tok&download=');
    });

    test('createSignedUrl with a transform sends it in the body', () async {
      answer = (r) =>
          jsonRes({'signedURL': '/render/image/sign/pics/a.png?token=tok'});
      final u = await c.storage.from('pics').createSignedUrl('a.png', 60,
          transform:
              const TransformOptions(width: 10, resize: ResizeMode.cover));
      expect(f.lastBody, {
        'expiresIn': 60,
        'transform': {'width': 10, 'resize': 'cover'}
      });
      expect(u, contains('/render/image/sign/'));
    });

    test('createSignedUrls returns one result per path, with errors', () async {
      answer = (r) => jsonRes([
            {
              'path': 'a',
              'signedURL': '/object/sign/pics/a?token=1',
              'error': null
            },
            {
              'path': 'b',
              'signedURL': null,
              'error': 'Either the object does not exist'
            }
          ]);
      final r = await c.storage.from('pics').createSignedUrls(['a', 'b'], 60);
      expect(f.lastBody, {
        'expiresIn': 60,
        'paths': ['a', 'b']
      });
      expect(r[0].signedUrl, '$url/storage/v1/object/sign/pics/a?token=1');
      expect(r[1].error, contains('does not exist'));
      expect(r[1].signedUrl, isNull);
    });

    test('createSignedUploadUrl and uploadToSignedUrl', () async {
      answer =
          (r) => jsonRes({'url': '/object/upload/sign/pics/new.txt?token=abc'});
      final s = await c.storage
          .from('pics')
          .createSignedUploadUrl('new.txt', upsert: true);
      expect(f.last.headers['x-upsert'], 'true');
      expect(s.token, 'abc');
      expect(s.signedUrl, startsWith(url));
      answer = (r) => jsonRes({'Key': 'pics/new.txt'});
      final key = await c.storage
          .from('pics')
          .uploadToSignedUrl('new.txt', s.token, Uint8List.fromList([1]));
      expect(f.last.method, 'PUT');
      expect(f.last.url.path, '/storage/v1/object/upload/sign/pics/new.txt');
      expect(f.last.url.queryParameters['token'], 'abc');
      expect(key, 'pics/new.txt');
    });
  });

  group('resumable (TUS)', () {
    test('creates the upload, sends chunks, reports progress', () async {
      final seen = <String>[];
      var offset = 0;
      answer = (r) {
        seen.add(r.method);
        if (r.method == 'POST') {
          return http.Response('', 201,
              headers: {'location': '/storage/v1/upload/resumable/up1'});
        }
        if (r.method == 'PATCH') {
          expect(r.headers['Upload-Offset'], '$offset');
          offset += r.bodyBytes.length;
          return http.Response('', 204, headers: {'upload-offset': '$offset'});
        }
        return http.Response('', 200);
      };
      final data = Uint8List.fromList(List.generate(10, (i) => i));
      final up = c.storage.from('vid').resumable('a/b.bin', data,
          options: const FileOptions(contentType: 'video/mp4', upsert: true),
          chunkSize: 4);
      final progress = <int>[];
      up.onProgress = (s, t) => progress.add(s);
      await up.start();
      expect(seen, ['POST', 'PATCH', 'PATCH', 'PATCH']);
      expect(progress, [4, 8, 10]);
      final post = f.requests.first;
      expect(post.headers['Tus-Resumable'], '1.0.0');
      expect(post.headers['Upload-Length'], '10');
      expect(post.headers['x-upsert'], 'true');
      final meta = {
        for (final kv in post.headers['Upload-Metadata']!.split(','))
          kv.split(' ')[0]: utf8.decode(base64.decode(kv.split(' ')[1]))
      };
      expect(meta['bucketName'], 'vid');
      expect(meta['objectName'], 'a/b.bin');
      expect(meta['contentType'], 'video/mp4');
      expect(f.requests[1].url.path, '/storage/v1/upload/resumable/up1');
      expect(f.requests[1].headers['Content-Type'],
          'application/offset+octet-stream');
    });

    test('start() again asks the server for the offset and sends the rest',
        () async {
      var failNext = true;
      var offset = 0;
      answer = (r) {
        if (r.method == 'POST') {
          return http.Response('', 201, headers: {'location': 'up2'});
        }
        if (r.method == 'HEAD') {
          return http.Response('', 200, headers: {'upload-offset': '$offset'});
        }
        if (failNext && offset >= 4) {
          throw http.ClientException('connection lost');
        }
        offset += r.bodyBytes.length;
        return http.Response('', 204, headers: {'upload-offset': '$offset'});
      };
      final up =
          c.storage.from('v').resumable('x', Uint8List(10), chunkSize: 4);
      await expectLater(
          up.start(retriesPerChunk: 0), throwsA(isA<http.ClientException>()));
      expect(up.offset, 4);
      failNext = false;
      await up.start();
      expect(up.offset, 10);
      expect(f.requests.where((r) => r.method == 'HEAD'), isNotEmpty);
    });

    test('a 4xx answer is final', () async {
      answer = (r) => jsonRes({
            'statusCode': '403',
            'error': 'Unauthorized',
            'message': 'new row violates row-level security policy'
          }, 403);
      final up = c.storage.from('v').resumable('x', Uint8List(2));
      await expectLater(
          up.start(),
          throwsA(isA<StorageException>()
              .having((e) => e.statusCode, 'status', 403)));
    });
  });
}
