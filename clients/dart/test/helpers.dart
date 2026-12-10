import 'dart:async';
import 'dart:convert';

import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:kilerstack/kilerstack.dart';

const url = 'https://p1.base.example.com';
const anon = 'anon-key';

/// Records every request and answers with [handler].
class Fake {
  Fake(this.handler) {
    client = MockClient((req) async {
      requests.add(req);
      return handler(req);
    });
  }

  final FutureOr<http.Response> Function(http.Request req) handler;
  late final MockClient client;
  final List<http.Request> requests = [];

  http.Request get last => requests.last;
  Map<String, dynamic> get lastBody =>
      jsonDecode(last.body) as Map<String, dynamic>;
}

http.Response jsonRes(Object? body,
        [int status = 200, Map<String, String> headers = const {}]) =>
    http.Response(jsonEncode(body), status,
        headers: {'content-type': 'application/json', ...headers});

String fakeJwt({int? exp, Map<String, dynamic> extra = const {}}) {
  String b(Object o) =>
      base64Url.encode(utf8.encode(jsonEncode(o))).replaceAll('=', '');
  return '${b({'alg': 'HS256', 'typ': 'JWT'})}.${b({
        'role': 'authenticated',
        'exp': exp ?? (DateTime.now().millisecondsSinceEpoch ~/ 1000 + 3600),
        ...extra
      })}.sig';
}

Map<String, dynamic> userJson([String id = 'u1', String email = 'a@b.co']) => {
      'id': id,
      'aud': 'authenticated',
      'role': 'authenticated',
      'email': email,
      'user_metadata': {},
      'app_metadata': {}
    };

Map<String, dynamic> sessionJson(
        {String id = 'u1',
        int expiresIn = 3600,
        String? access,
        String refresh = 'r1'}) =>
    {
      'access_token': access ??
          fakeJwt(
              exp: DateTime.now().millisecondsSinceEpoch ~/ 1000 + expiresIn),
      'refresh_token': refresh,
      'expires_in': expiresIn,
      'token_type': 'bearer',
      'user': userJson(id),
    };

KilerstackClient clientWith(Fake f, {KilerstackOptions? options}) =>
    KilerstackClient(
      url,
      anon,
      httpClient: f.client,
      options: options ?? const KilerstackOptions(autoRefreshToken: false),
    );

/// A fake WebSocket. Tests read what the client sent and push frames to it.
class FakeConnection implements RealtimeConnection {
  final _in = StreamController<String>();
  final List<Map<String, dynamic>> sent = [];
  bool closed = false;
  void Function(Map<String, dynamic> frame)? onSend;

  @override
  Stream<String> get messages => _in.stream;

  @override
  void send(String data) {
    final m = (jsonDecode(data) as Map).cast<String, dynamic>();
    sent.add(m);
    onSend?.call(m);
  }

  @override
  Future<void> close() async {
    closed = true;
    if (!_in.isClosed) await _in.close();
  }

  /// A frame from the server.
  void push(String topic, String event, Map<String, dynamic> payload,
          {String? ref}) =>
      _in.add(jsonEncode({
        'topic': topic,
        'event': event,
        'payload': payload,
        'ref': ref,
        'join_ref': null
      }));

  void reply(Map<String, dynamic> frame,
          {String status = 'ok', Map<String, dynamic> response = const {}}) =>
      push(frame['topic'] as String, 'phx_reply',
          {'status': status, 'response': response},
          ref: frame['ref'] as String?);

  /// Frames of one event.
  List<Map<String, dynamic>> events(String event) =>
      sent.where((f) => f['event'] == event).toList();

  /// The server drops the connection.
  Future<void> drop() => _in.close();
}

/// Waits until [cond] is true. Fails after [ms].
Future<void> until(bool Function() cond, {int ms = 3000}) async {
  final end = DateTime.now().add(Duration(milliseconds: ms));
  while (!cond()) {
    if (DateTime.now().isAfter(end)) {
      throw StateError('condition not met within $ms ms');
    }
    await Future<void>.delayed(const Duration(milliseconds: 5));
  }
}
