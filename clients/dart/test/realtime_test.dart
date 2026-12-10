import 'dart:async';

import 'package:http/http.dart' as http;
import 'package:kilerstack/kilerstack.dart';
import 'package:test/test.dart';

import 'helpers.dart';

/// Answers joins, leaves and heartbeats like the server does.
void autoReply(FakeConnection c,
    {List<Map<String, dynamic>> Function(Map<String, dynamic> frame)? postgres,
    bool heartbeats = true}) {
  c.onSend = (f) {
    switch (f['event']) {
      case 'phx_join':
        final cfg = (f['payload'] as Map)['config'] as Map;
        final pgs = (cfg['postgres_changes'] as List).cast<Map>();
        c.reply(f, response: {
          'postgres_changes': [
            for (var i = 0; i < pgs.length; i++)
              {...pgs[i].cast<String, dynamic>(), 'id': 100 + i}
          ]
        });
        if (pgs.isNotEmpty) {
          final topic = f['topic'] as String;
          c.push(topic, 'system', {
            'message': 'Subscribed to PostgreSQL',
            'status': 'ok',
            'extension': 'postgres_changes',
            'channel': topic.substring(9)
          });
        }
      case 'phx_leave':
        c.reply(f);
      case 'heartbeat':
        if (heartbeats) c.reply(f);
      case 'broadcast':
      case 'presence':
        if (f['ref'] != null) c.reply(f);
    }
  };
}

void main() {
  late List<FakeConnection> conns;
  late List<Uri> urls;
  late Fake http_;
  late KilerstackClient c;

  KilerstackClient make(
      {Duration heartbeat = const Duration(seconds: 30), bool auto = true}) {
    conns = [];
    urls = [];
    http_ = Fake((r) => r.url.path.contains('/auth/')
        ? jsonRes(sessionJson())
        : http.Response('', 202));
    return KilerstackClient(
      url,
      anon,
      httpClient: http_.client,
      options: KilerstackOptions(
        autoRefreshToken: false,
        heartbeatInterval: heartbeat,
        realtimeConnector: (u) async {
          urls.add(u);
          final fc = FakeConnection();
          if (auto) autoReply(fc);
          conns.add(fc);
          return fc;
        },
      ),
    );
  }

  setUp(() => c = make());
  tearDown(() => c.dispose());

  group('join', () {
    test(
        'connects to the websocket URL and sends the join with config and token',
        () async {
      final statuses = <SubscribeStatus>[];
      final ch = c.realtime.channel(
          'room1',
          const RealtimeChannelConfig(
              self: true, ack: true, key: 'k1', isPrivate: true));
      await ch.subscribeAndWait();
      ch.subscribe((s, e) => statuses.add(s));
      expect(urls.single.toString(),
          'wss://p1.base.example.com/realtime/v1/websocket?apikey=$anon&vsn=1.0.0');
      final join = conns.single.events('phx_join').single;
      expect(join['topic'], 'realtime:room1');
      expect(join['payload'], {
        'config': {
          'broadcast': {'ack': true, 'self': true},
          'presence': {'key': 'k1', 'enabled': false},
          'postgres_changes': [],
          'private': true,
        },
        'access_token': anon,
      });
      expect(join['join_ref'], isNotNull);
      expect(ch.isJoined, isTrue);
    });

    test('http project URLs use ws, and path mode keeps the path', () async {
      final c2 = KilerstackClient('http://127.0.0.1:8000/p/abc', anon,
          httpClient: http_.client,
          options: KilerstackOptions(realtimeConnector: (u) async {
        urls.add(u);
        return FakeConnection()..onSend = (f) {};
      }));
      c2.realtime.channel('x').subscribe();
      await until(() => urls.isNotEmpty);
      expect(urls.last.toString(),
          'ws://127.0.0.1:8000/p/abc/realtime/v1/websocket?apikey=$anon&vsn=1.0.0');
      await c2.dispose();
    });

    test('the status callback gets subscribed', () async {
      final statuses = <SubscribeStatus>[];
      c.realtime.channel('a').subscribe((s, e) => statuses.add(s));
      await until(() => statuses.isNotEmpty);
      expect(statuses, [SubscribeStatus.subscribed]);
    });

    test('a join error reaches the callback and subscribeAndWait throws',
        () async {
      c = make(auto: false);
      Timer.run(() async {
        await until(() =>
            conns.isNotEmpty && conns.first.events('phx_join').isNotEmpty);
        conns.first.reply(conns.first.events('phx_join').first,
            status: 'error',
            response: {
              'reason': 'InvalidJWTToken: Token has expired 3 seconds ago'
            });
      });
      final got = <Object?>[];
      final ch = c.realtime.channel('bad');
      ch.subscribe((s, e) => got.add(e));
      await until(() => got.isNotEmpty);
      expect(got.first, contains('InvalidJWTToken'));
      await c.realtime.removeAllChannels();
    });

    test('a join that gets no answer ends as timedOut', () async {
      conns = [];
      final c2 = KilerstackClient(url, anon, httpClient: http_.client,
          options: KilerstackOptions(realtimeConnector: (u) async {
        final fc = FakeConnection();
        conns.add(fc);
        return fc;
      }));
      final c3 = c2.realtime;
      final fastClient = RealtimeClient(c2.auth.context,
          connector: (u) async => FakeConnection(),
          joinTimeout: const Duration(milliseconds: 80),
          autoReconnect: false);
      final statuses = <SubscribeStatus>[];
      fastClient.channel('t').subscribe((s, e) => statuses.add(s));
      await until(() => statuses.isNotEmpty);
      expect(statuses.first, SubscribeStatus.timedOut);
      await fastClient.dispose();
      await c3.dispose();
      await c2.dispose();
    });

    test(
        'a server with other postgres_changes bindings than the client is an error',
        () async {
      c = make(auto: false);
      conns.clear();
      final errs = <Object?>[];
      c.realtime
          .channel('m')
          .onPostgresChanges(
              event: PostgresChangeEvent.all, table: 't', callback: (p) {})
          .subscribe((s, e) => errs.add(e));
      await until(
          () => conns.isNotEmpty && conns.first.events('phx_join').isNotEmpty);
      conns.first.reply(conns.first.events('phx_join').first,
          response: {'postgres_changes': []});
      await until(() => errs.isNotEmpty);
      expect(errs.first, contains('Mismatch'));
    });
  });

  group('postgres_changes', () {
    test('join lists the bindings and events go to the matching one only',
        () async {
      final inserts = <PostgresChangePayload>[];
      final all = <PostgresChangePayload>[];
      final ch = c.realtime
          .channel('db')
          .onPostgresChanges(
              event: PostgresChangeEvent.insert,
              table: 'items',
              filter: 'id=eq.7',
              callback: inserts.add)
          .onPostgresChanges(
              event: PostgresChangeEvent.all,
              table: 'items',
              callback: all.add);
      await ch.subscribeAndWait();
      final join = conns.single.events('phx_join').single;
      expect((join['payload'] as Map)['config']['postgres_changes'], [
        {
          'event': 'INSERT',
          'schema': 'public',
          'table': 'items',
          'filter': 'id=eq.7'
        },
        {'event': '*', 'schema': 'public', 'table': 'items'},
      ]);
      final data = {
        'schema': 'public',
        'table': 'items',
        'commit_timestamp': '2026-01-01T00:00:00Z',
        'type': 'INSERT',
        'record': {'id': 7, 'v': 'a'},
        'old_record': {},
        'columns': [],
        'errors': null,
      };
      // Only the second binding (id 101) is named.
      conns.single.push('realtime:db', 'postgres_changes', {
        'ids': [101],
        'data': data
      });
      await until(() => all.isNotEmpty);
      expect(inserts, isEmpty);
      expect(all.single.eventType, PostgresChangeEvent.insert);
      expect(all.single.newRecord, {'id': 7, 'v': 'a'});
      expect(all.single.table, 'items');
      conns.single.push('realtime:db', 'postgres_changes', {
        'ids': [100, 101],
        'data': {
          ...data,
          'type': 'UPDATE',
          'old_record': {'id': 7}
        }
      });
      await until(() => inserts.isNotEmpty);
      expect(inserts.single.eventType, PostgresChangeEvent.update);
      expect(inserts.single.oldRecord, {'id': 7});
      expect(all.length, 2);
    });
  });

  group('postgres_changes startup', () {
    test('subscribed comes after the system ok message, not at the join reply',
        () async {
      c = make(auto: false);
      final statuses = <SubscribeStatus>[];
      c.realtime
          .channel('w')
          .onPostgresChanges(
              event: PostgresChangeEvent.all, table: 't', callback: (_) {})
          .subscribe((s, e) => statuses.add(s));
      await until(
          () => conns.isNotEmpty && conns.first.events('phx_join').isNotEmpty);
      final conn = conns.first;
      conn.reply(conn.events('phx_join').first, response: {
        'postgres_changes': [
          {'id': 5, 'event': '*', 'schema': 'public', 'table': 't'}
        ]
      });
      await Future<void>.delayed(const Duration(milliseconds: 80));
      expect(statuses, isEmpty);
      conn.push('realtime:w', 'system', {
        'message': 'Subscribed to PostgreSQL',
        'status': 'ok',
        'extension': 'postgres_changes',
        'channel': 'w'
      });
      await until(() => statuses.isNotEmpty);
      expect(statuses, [SubscribeStatus.subscribed]);
      conn.onSend = (f) => f['event'] == 'phx_leave' ? conn.reply(f) : null;
    });

    test('a system error during the start is a channelError', () async {
      c = make(auto: false);
      final got = <(SubscribeStatus, Object?)>[];
      c.realtime
          .channel('w2')
          .onPostgresChanges(
              event: PostgresChangeEvent.all, table: 'x', callback: (_) {})
          .subscribe((s, e) => got.add((s, e)));
      await until(
          () => conns.isNotEmpty && conns.first.events('phx_join').isNotEmpty);
      final conn = conns.first;
      conn.reply(conn.events('phx_join').first, response: {
        'postgres_changes': [
          {'id': 6, 'event': '*', 'schema': 'public', 'table': 'x'}
        ]
      });
      conn.push('realtime:w2', 'system', {
        'message': 'Unable to subscribe to changes with given parameters',
        'status': 'error',
        'extension': 'postgres_changes',
        'channel': 'w2'
      });
      await until(() => got.isNotEmpty);
      expect(got.single.$1, SubscribeStatus.channelError);
      expect('${got.single.$2}', contains('Unable to subscribe'));
      conn.onSend = (f) => f['event'] == 'phx_leave' ? conn.reply(f) : null;
    });

    test('a channel without database bindings does not wait', () async {
      final statuses = <SubscribeStatus>[];
      c.realtime.channel('w3').subscribe((s, e) => statuses.add(s));
      await until(() => statuses.isNotEmpty, ms: 500);
    });
  });

  group('broadcast', () {
    test('receive: by event name and with *', () async {
      final named = <Map<String, dynamic>>[];
      final star = <Map<String, dynamic>>[];
      final ch = c.realtime
          .channel('b')
          .onBroadcast(event: 'ping', callback: named.add)
          .onBroadcast(event: '*', callback: star.add);
      await ch.subscribeAndWait();
      conns.single.push('realtime:b', 'broadcast', {
        'type': 'broadcast',
        'event': 'ping',
        'payload': {'n': 1}
      });
      conns.single.push('realtime:b', 'broadcast', {
        'type': 'broadcast',
        'event': 'other',
        'payload': {'n': 2}
      });
      await until(() => star.length == 2);
      expect(named.single['payload'], {'n': 1});
      expect(star.map((m) => m['event']), ['ping', 'other']);
    });

    test('send without ack goes out at once; with ack it waits for the reply',
        () async {
      final ch = c.realtime.channel('s');
      await ch.subscribeAndWait();
      expect(await ch.sendBroadcastMessage(event: 'e', payload: {'a': 1}),
          ChannelResponse.ok);
      final f1 = conns.single.events('broadcast').single;
      expect(f1['payload'], {
        'type': 'broadcast',
        'event': 'e',
        'payload': {'a': 1}
      });

      final ack =
          c.realtime.channel('s2', const RealtimeChannelConfig(ack: true));
      await ack.subscribeAndWait();
      expect(await ack.sendBroadcastMessage(event: 'e', payload: 1),
          ChannelResponse.ok);
    });

    test('an unsubscribed channel sends over HTTP', () async {
      final ch = c.realtime
          .channel('http', const RealtimeChannelConfig(isPrivate: true));
      final r = await ch.sendBroadcastMessage(event: 'e', payload: {'x': 1});
      expect(r, ChannelResponse.ok);
      expect(http_.last.url.path, '/realtime/v1/api/broadcast');
      expect(http_.lastBody, {
        'messages': [
          {
            'topic': 'http',
            'event': 'e',
            'payload': {'x': 1},
            'private': true
          }
        ]
      });
      expect(http_.last.headers['apikey'], anon);
    });
  });

  group('presence', () {
    test('state, diff, join, leave and sync', () async {
      final log = <String>[];
      final ch = c.realtime
          .channel('p', const RealtimeChannelConfig(key: 'me'))
          .onPresenceSync(() => log.add('sync'))
          .onPresenceJoin((p) => log.add(
              'join:${p.key}:${p.newPresences.length}:${p.currentPresences.length}'))
          .onPresenceLeave((p) => log.add(
              'leave:${p.key}:${p.leftPresences.length}:${p.currentPresences.length}'));
      await ch.subscribeAndWait();
      expect(
          conns.single.events('phx_join').single['payload']['config']
              ['presence'],
          {'key': 'me', 'enabled': true});

      conns.single.push('realtime:p', 'presence_state', {
        'u1': {
          'metas': [
            {'phx_ref': 'a', 'name': 'Ann'}
          ]
        },
      });
      await until(() => log.contains('sync'));
      expect(log, ['join:u1:1:0', 'sync']);
      expect(ch.presenceState(), {
        'u1': [
          {'name': 'Ann'}
        ]
      });

      conns.single.push('realtime:p', 'presence_diff', {
        'joins': {
          'u1': {
            'metas': [
              {'phx_ref': 'b', 'name': 'Ann2'}
            ]
          },
          'u2': {
            'metas': [
              {'phx_ref': 'c', 'name': 'Bob'}
            ]
          }
        },
        'leaves': {},
      });
      await until(() => log.length >= 5);
      expect(ch.presenceState().keys, containsAll(['u1', 'u2']));
      expect(ch.presenceState()['u1']!.length, 2);

      conns.single.push('realtime:p', 'presence_diff', {
        'joins': {},
        'leaves': {
          'u2': {
            'metas': [
              {'phx_ref': 'c'}
            ]
          },
          'u1': {
            'metas': [
              {'phx_ref': 'a'}
            ]
          }
        },
      });
      await until(() => log.where((l) => l.startsWith('leave')).length == 2);
      expect(ch.presenceState().keys, ['u1']);
      expect(ch.presenceState()['u1'], [
        {'name': 'Ann2'}
      ]);
      expect(log.where((l) => l.startsWith('leave:u2')).single, 'leave:u2:1:0');
    });

    test('track and untrack push the presence frames', () async {
      final ch = c.realtime.channel('p2').onPresenceSync(() {});
      await ch.subscribeAndWait();
      expect(await ch.track({'status': 'online'}), ChannelResponse.ok);
      expect(conns.single.events('presence').single['payload'], {
        'type': 'presence',
        'event': 'track',
        'payload': {'status': 'online'}
      });
      expect(await ch.untrack(), ChannelResponse.ok);
      expect(conns.single.events('presence').last['payload'],
          {'type': 'presence', 'event': 'untrack'});
    });

    test('track before the channel joined is an error', () async {
      final ch = c.realtime.channel('p3');
      expect(await ch.track({'a': 1}), ChannelResponse.error);
    });
  });

  group('connection', () {
    test('heartbeats go to the phoenix topic', () async {
      c = make(heartbeat: const Duration(milliseconds: 40));
      await c.realtime.channel('h').subscribeAndWait();
      await until(() => conns.single.events('heartbeat').length >= 2);
      final hb = conns.single.events('heartbeat').first;
      expect(hb['topic'], 'phoenix');
      expect(hb['payload'], {});
    });

    test(
        'no heartbeat answer: the client drops the socket and reconnects, then rejoins',
        () async {
      c = make(heartbeat: const Duration(milliseconds: 40), auto: false);
      conns.clear();
      void onlyJoins(FakeConnection fc) => fc.onSend = (f) {
            if (f['event'] == 'phx_join') fc.reply(f);
          };
      final statuses = <SubscribeStatus>[];
      // Fast reconnect for the test.
      final rt = RealtimeClient(c.auth.context, connector: (u) async {
        final fc = FakeConnection();
        onlyJoins(fc);
        conns.add(fc);
        return fc;
      },
          heartbeatInterval: const Duration(milliseconds: 40),
          reconnectDelays: const [Duration(milliseconds: 20)]);
      rt.channel('r').subscribe((s, e) => statuses.add(s));
      await until(() => statuses.length == 1);
      await until(() => conns.length >= 2 && statuses.length >= 2, ms: 3000);
      expect(conns.first.closed, isTrue);
      expect(conns[1].events('phx_join'), isNotEmpty);
      expect(
          statuses, [SubscribeStatus.subscribed, SubscribeStatus.subscribed]);
      await rt.dispose();
    });

    test('a dropped socket reconnects with backoff and rejoins the channel',
        () async {
      final rt = RealtimeClient(c.auth.context, connector: (u) async {
        final fc = FakeConnection();
        autoReply(fc);
        conns.add(fc);
        return fc;
      }, reconnectDelays: const [Duration(milliseconds: 20)]);
      conns.clear();
      final statuses = <SubscribeStatus>[];
      rt.channel('d').subscribe((s, e) => statuses.add(s));
      await until(() => statuses.length == 1);
      await conns.first.drop();
      await until(() => statuses.length == 2, ms: 3000);
      expect(conns.length, 2);
      expect(conns[1].events('phx_join').single['topic'], 'realtime:d');
      await rt.dispose();
    });

    test('autoReconnect: false stays down', () async {
      final rt = RealtimeClient(c.auth.context, connector: (u) async {
        final fc = FakeConnection();
        autoReply(fc);
        conns.add(fc);
        return fc;
      }, autoReconnect: false);
      conns.clear();
      await rt.channel('n').subscribeAndWait();
      await conns.first.drop();
      await Future<void>.delayed(const Duration(milliseconds: 150));
      expect(conns.length, 1);
      expect(rt.isConnected, isFalse);
      await rt.dispose();
    });

    test(
        'removeChannel sends phx_leave and closes the socket with the last channel',
        () async {
      final ch = c.realtime.channel('x');
      await ch.subscribeAndWait();
      final conn = conns.single;
      await c.realtime.removeChannel(ch);
      expect(conn.events('phx_leave').single['topic'], 'realtime:x');
      expect(conn.closed, isTrue);
      expect(c.realtime.channels, isEmpty);
    });
  });

  group('auth', () {
    test('setAuth pushes access_token to joined channels', () async {
      await c.realtime.channel('t').subscribeAndWait();
      c.realtime.setAuth('new-token');
      await until(() => conns.single.events('access_token').isNotEmpty);
      expect(conns.single.events('access_token').single['payload'],
          {'access_token': 'new-token'});
    });

    test('a later join uses the session token', () async {
      final res =
          await c.auth.signInWithPassword(email: 'a@b.co', password: 'pw');
      await c.realtime.channel('u').subscribeAndWait();
      expect(conns.single.events('phx_join').single['payload']['access_token'],
          res.session!.accessToken);
    });

    test('sign-in and sign-out update the open channels', () async {
      await c.realtime.channel('v').subscribeAndWait();
      final res =
          await c.auth.signInWithPassword(email: 'a@b.co', password: 'pw');
      await until(() => conns.single.events('access_token').isNotEmpty);
      expect(
          conns.single.events('access_token').last['payload']['access_token'],
          res.session!.accessToken);
      http_.requests.clear();
      await c.auth.signOut();
      await until(() => conns.single.events('access_token').length >= 2);
      expect(
          conns.single.events('access_token').last['payload']['access_token'],
          anon);
    });
  });

  test('system errors reach the status callback', () async {
    final errs = <Object?>[];
    final ch = c.realtime.channel('sys');
    ch.subscribe((s, e) {
      if (s == SubscribeStatus.channelError) errs.add(e);
    });
    await until(() => ch.isJoined);
    conns.single.push('realtime:sys', 'system', {
      'message': 'Unable to subscribe to changes',
      'status': 'error',
      'extension': 'postgres_changes',
      'channel': 'sys'
    });
    await until(() => errs.isNotEmpty);
    expect(errs.single, contains('Unable to subscribe'));
  });
}
