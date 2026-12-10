import 'dart:async';
import 'dart:convert';

import 'package:http/http.dart' as http;

import '../context.dart';
import '../errors.dart';
import '../transport.dart';
import 'connection.dart';
import 'models.dart';

/// The Realtime service: Phoenix channels over one WebSocket.
///
/// ```dart
/// final ch = client.realtime.channel('room1')
///   ..onBroadcast(event: 'cursor', callback: (p) => print(p['payload']))
///   ..subscribe();
/// ```
class RealtimeClient {
  RealtimeClient(
    this._ctx, {
    RealtimeConnector? connector,
    this.heartbeatInterval = const Duration(seconds: 25),
    this.joinTimeout = const Duration(seconds: 10),
    this.reconnectDelays = const [
      Duration(seconds: 1),
      Duration(seconds: 2),
      Duration(seconds: 5),
      Duration(seconds: 10),
    ],
    this.autoReconnect = true,
  }) : _connector = connector ?? defaultConnector;

  final Context _ctx;
  final RealtimeConnector _connector;

  /// How often the client pings the server.
  final Duration heartbeatInterval;

  /// How long a channel waits for the answer to a join.
  final Duration joinTimeout;

  /// Waits between reconnect attempts. The last value repeats.
  final List<Duration> reconnectDelays;

  /// Reconnect and rejoin after a lost connection.
  final bool autoReconnect;

  final List<RealtimeChannel> _channels = [];
  RealtimeConnection? _conn;
  Future<void>? _connecting;
  StreamSubscription<String>? _sub;
  Timer? _heartbeat;
  Timer? _reconnectTimer;
  String? _hbRef;
  int _ref = 0;
  int _attempt = 0;
  bool _manualClose = false;
  String? _token;
  final Map<String, Completer<PhxReply>> _pending = {};

  /// The open channels.
  List<RealtimeChannel> get channels => List.unmodifiable(_channels);

  bool get isConnected => _conn != null;

  Uri get _url {
    final base = Uri.parse(_ctx.url);
    final scheme = base.scheme == 'https' ? 'wss' : 'ws';
    return base.replace(
      scheme: scheme,
      path: joinUrl(base.path, '/realtime/v1/websocket').replaceAll('//', '/'),
      queryParameters: {'apikey': _ctx.key, 'vsn': '1.0.0'},
    );
  }

  /// Make a channel. The topic is the name you use in every client of the same room.
  RealtimeChannel channel(String name,
      [RealtimeChannelConfig config = const RealtimeChannelConfig()]) {
    final topic = name.startsWith('realtime:') ? name : 'realtime:$name';
    final ch = RealtimeChannel._(this, topic, config);
    _channels.add(ch);
    return ch;
  }

  /// Open the socket. `subscribe` does it for you.
  Future<void> connect() {
    if (_conn != null) return Future.value();
    _manualClose = false;
    return _connecting ??= _open().whenComplete(() => _connecting = null);
  }

  Future<void> _open() async {
    final conn = await _connector(_url);
    _conn = conn;
    _attempt = 0;
    _sub = conn.messages.listen(_onMessage,
        onDone: () => _onClosed(conn), onError: (_) => _onClosed(conn));
    _heartbeat?.cancel();
    _heartbeat = Timer.periodic(heartbeatInterval, (_) => _beat());
    for (final c in List.of(_channels)) {
      c._onSocketOpen();
    }
  }

  void _beat() {
    if (_hbRef != null) {
      // No answer to the last ping: the connection is dead.
      _hbRef = null;
      unawaited(_conn?.close());
      return;
    }
    _hbRef = _nextRef();
    final ref = _hbRef!;
    _send({
      'topic': 'phoenix',
      'event': 'heartbeat',
      'payload': <String, dynamic>{},
      'ref': ref
    });
    _pending[ref] = Completer<PhxReply>()
      ..future.then((_) {
        if (_hbRef == ref) _hbRef = null;
      }, onError: (_) {});
  }

  String _nextRef() => '${++_ref}';

  void _send(Map<String, dynamic> frame) => _conn?.send(jsonEncode(frame));

  /// Send a frame and wait for its `phx_reply`.
  Future<PhxReply> _push(
      String topic, String event, Map<String, dynamic> payload,
      {String? joinRef, Duration? timeout}) async {
    if (_conn == null) {
      return const PhxReply('error', {'reason': 'socket closed'});
    }
    final ref = _nextRef();
    final c = Completer<PhxReply>();
    _pending[ref] = c;
    _send({
      'topic': topic,
      'event': event,
      'payload': payload,
      'ref': ref,
      'join_ref': joinRef
    });
    return c.future.timeout(timeout ?? joinTimeout, onTimeout: () {
      _pending.remove(ref);
      return const PhxReply('timeout', {});
    });
  }

  void _pushNoReply(String topic, String event, Map<String, dynamic> payload,
      {String? joinRef}) {
    if (_conn == null) return;
    _send({
      'topic': topic,
      'event': event,
      'payload': payload,
      'ref': _nextRef(),
      'join_ref': joinRef
    });
  }

  void _onMessage(String raw) {
    Map<String, dynamic> m;
    try {
      m = (jsonDecode(raw) as Map).cast<String, dynamic>();
    } catch (_) {
      return;
    }
    final event = m['event'] as String?;
    final payload =
        (m['payload'] as Map?)?.cast<String, dynamic>() ?? <String, dynamic>{};
    if (event == 'phx_reply') {
      final c = _pending.remove('${m['ref']}');
      c?.complete(PhxReply('${payload['status']}',
          (payload['response'] as Map?)?.cast<String, dynamic>() ?? {}));
    }
    final topic = m['topic'] as String?;
    if (topic == null || topic == 'phoenix') return;
    for (final ch in List.of(_channels)) {
      if (ch.topic == topic) ch._onEvent(event ?? '', payload, '${m['ref']}');
    }
  }

  void _onClosed(RealtimeConnection conn) {
    if (_conn != conn) return;
    _conn = null;
    _sub?.cancel();
    _sub = null;
    _heartbeat?.cancel();
    _hbRef = null;
    for (final c in _pending.values) {
      if (!c.isCompleted) {
        c.complete(const PhxReply('error', {'reason': 'socket closed'}));
      }
    }
    _pending.clear();
    for (final c in List.of(_channels)) {
      c._onSocketClosed();
    }
    if (!_manualClose && autoReconnect && _channels.any((c) => c._wantsJoin)) {
      _scheduleReconnect();
    }
  }

  void _scheduleReconnect() {
    _reconnectTimer?.cancel();
    final i = _attempt < reconnectDelays.length
        ? _attempt
        : reconnectDelays.length - 1;
    _attempt++;
    _reconnectTimer = Timer(reconnectDelays[i], () async {
      try {
        await connect();
      } catch (_) {
        if (!_manualClose) _scheduleReconnect();
      }
    });
  }

  /// Close the socket. Channels stay in the list but do not rejoin.
  Future<void> disconnect() async {
    _manualClose = true;
    _reconnectTimer?.cancel();
    final c = _conn;
    if (c != null) {
      _onClosed(c);
      await c.close();
    }
  }

  /// The token for private channels and database policies. `null` goes back to the key.
  /// The client calls this by itself when the auth session changes.
  void setAuth(String? token) {
    _token = token;
    for (final c in _channels) {
      c._sendToken();
    }
  }

  Future<String> _accessToken() async =>
      _token ?? await _ctx.accessToken?.call() ?? _ctx.key;

  /// Leave a channel and forget it. The socket closes when no channel is left.
  Future<void> removeChannel(RealtimeChannel channel) async {
    await channel.unsubscribe();
    _channels.remove(channel);
    if (_channels.isEmpty) await disconnect();
  }

  Future<void> removeAllChannels() async {
    for (final c in List.of(_channels)) {
      await c.unsubscribe();
    }
    _channels.clear();
    await disconnect();
  }

  /// Close everything and stop the timers.
  Future<void> dispose() => removeAllChannels();

  /// Send a broadcast without a subscribed channel, over HTTP.
  Future<ChannelResponse> _httpBroadcast(
      String topic, String event, Object? payload, bool isPrivate) async {
    final headers = await _ctx.authHeaders();
    final token = await _accessToken();
    headers['Authorization'] = 'Bearer $token';
    headers['Content-Type'] = 'application/json';
    final http.Response res = await _ctx.transport.send(
      'POST',
      _ctx.uri('/realtime/v1/api/broadcast'),
      headers: headers,
      body: jsonEncode({
        'messages': [
          {
            'topic': topic.replaceFirst('realtime:', ''),
            'event': event,
            'payload': payload,
            'private': isPrivate,
          }
        ]
      }),
    );
    return res.statusCode >= 200 && res.statusCode < 300
        ? ChannelResponse.ok
        : ChannelResponse.error;
  }
}

enum _ChannelState { closed, joining, joined, leaving }

class _Binding {
  _Binding(this.type, this.filter, this.callback);

  final String type;
  final Map<String, String> filter;
  final Function callback;
  int? serverId;
}

/// One room. Add the listeners first, then call [subscribe].
class RealtimeChannel {
  RealtimeChannel._(this._client, this.topic, this.config);

  final RealtimeClient _client;

  /// The full topic, `realtime:<name>`.
  final String topic;
  final RealtimeChannelConfig config;

  final List<_Binding> _bindings = [];
  final Map<String, List<Map<String, dynamic>>> _presence = {};
  _ChannelState _state = _ChannelState.closed;
  void Function(SubscribeStatus status, Object? error)? _onStatus;
  Completer<void>? _subscribed;
  String? _joinRef;
  Timer? _rejoinTimer;
  int _rejoinAttempt = 0;
  bool _wanted = false;
  bool _joinInFlight = false;
  bool _pgOk = false;
  String? _pgError;
  Completer<void>? _pgWait;

  bool get isJoined => _state == _ChannelState.joined;
  bool get _wantsJoin => _wanted;

  // ---------------------------------------------------------------- listeners

  /// Listen to messages that other clients (or the database) broadcast.
  /// [event] `*` matches all. The callback gets `{type, event, payload}`.
  RealtimeChannel onBroadcast(
      {required String event,
      required void Function(Map<String, dynamic> payload) callback}) {
    _bindings.add(_Binding('broadcast', {'event': event}, callback));
    return this;
  }

  /// Listen to changes of the table in the publication `supabase_realtime`.
  ///
  /// [filter] is `column=op.value`, for example `id=eq.5`.
  RealtimeChannel onPostgresChanges({
    required PostgresChangeEvent event,
    String schema = 'public',
    String? table,
    String? filter,
    required void Function(PostgresChangePayload payload) callback,
  }) {
    _bindings.add(_Binding(
        'postgres_changes',
        {
          'event': event.value,
          'schema': schema,
          if (table != null) 'table': table,
          if (filter != null) 'filter': filter,
        },
        callback));
    return this;
  }

  /// The presence state changed. Read it with [presenceState].
  RealtimeChannel onPresenceSync(void Function() callback) {
    _bindings.add(_Binding('presence', {'event': 'sync'}, callback));
    return this;
  }

  RealtimeChannel onPresenceJoin(
      void Function(PresenceJoinPayload payload) callback) {
    _bindings.add(_Binding('presence', {'event': 'join'}, callback));
    return this;
  }

  RealtimeChannel onPresenceLeave(
      void Function(PresenceLeavePayload payload) callback) {
    _bindings.add(_Binding('presence', {'event': 'leave'}, callback));
    return this;
  }

  /// Who is here, by presence key. The entries are what each client passed to [track].
  Map<String, List<Map<String, dynamic>>> presenceState() => {
        for (final e in _presence.entries) e.key: e.value.map(_clean).toList(),
      };

  // ---------------------------------------------------------------- join

  /// Join the channel. [callback] gets `subscribed` (again after a reconnect), `channelError`,
  /// `timedOut` and `closed`. Use [subscribeAndWait] to wait for the first result.
  RealtimeChannel subscribe(
      [void Function(SubscribeStatus status, Object? error)? callback]) {
    if (callback != null) _onStatus = callback;
    if (_state != _ChannelState.closed) return this;
    _wanted = true;
    _state = _ChannelState.joining;
    unawaited(_client.connect().then((_) => _join()).catchError((Object e) {
      _state = _ChannelState.closed;
      _fail(SubscribeStatus.channelError, e);
      if (_client.autoReconnect) _client._scheduleReconnect();
    }));
    return this;
  }

  /// Join and wait. Throws [RealtimeException] when the join fails or takes too long.
  Future<void> subscribeAndWait() {
    final c = _subscribed = Completer<void>();
    subscribe();
    return c.future;
  }

  Future<void> _join() async {
    if (!_wanted || _client._conn == null || _joinInFlight) return;
    _joinInFlight = true;
    try {
      await _doJoin();
    } finally {
      _joinInFlight = false;
    }
  }

  Future<void> _doJoin() async {
    _state = _ChannelState.joining;
    final ref = _joinRef = _client._nextRef();
    _pgOk = false;
    _pgError = null;
    final pgs = _bindings.where((b) => b.type == 'postgres_changes').toList();
    final token = await _client._accessToken();
    final hasPresence = _bindings.any((b) => b.type == 'presence');
    final reply = await _client._push(
      topic,
      'phx_join',
      {
        'config': {
          'broadcast': {'ack': config.ack, 'self': config.self},
          'presence': {'key': config.key, 'enabled': hasPresence},
          'postgres_changes': pgs.map((b) => b.filter).toList(),
          'private': config.isPrivate,
        },
        'access_token': token,
      },
      joinRef: ref,
    );
    if (!_wanted || _joinRef != ref) return;
    if (reply.isOk) {
      final server = (reply.response['postgres_changes'] as List?) ?? const [];
      if (server.length != pgs.length) {
        _state = _ChannelState.closed;
        _fail(SubscribeStatus.channelError,
            'Mismatch between the server and client bindings for postgres changes');
        return;
      }
      for (var i = 0; i < pgs.length; i++) {
        pgs[i].serverId = ((server[i] as Map)['id'] as num?)?.toInt();
      }
      _state = _ChannelState.joined;
      _rejoinAttempt = 0;
      if (pgs.isNotEmpty && !_pgOk && _pgError == null) {
        // The server starts the database stream after the join reply. Rows written before
        // its "Subscribed to PostgreSQL" message would be lost, so wait for it.
        final w = _pgWait = Completer<void>();
        await w.future.timeout(_client.joinTimeout, onTimeout: () {});
        _pgWait = null;
        if (!_wanted || _joinRef != ref) return;
      }
      if (_pgError != null) {
        _fail(SubscribeStatus.channelError, _pgError);
        return;
      }
      _onStatus?.call(SubscribeStatus.subscribed, null);
      final c = _subscribed;
      if (c != null && !c.isCompleted) c.complete();
      return;
    }
    _state = _ChannelState.closed;
    final reason = reply.status == 'timeout'
        ? 'timed out'
        : '${reply.response['reason'] ?? 'join failed'}';
    _fail(
        reply.status == 'timeout'
            ? SubscribeStatus.timedOut
            : SubscribeStatus.channelError,
        reason);
    _scheduleRejoin();
  }

  void _fail(SubscribeStatus status, Object? error) {
    _onStatus?.call(status, error);
    final c = _subscribed;
    if (c != null && !c.isCompleted) {
      c.completeError(RealtimeException('$error'));
    }
  }

  void _scheduleRejoin() {
    if (!_wanted || !_client.autoReconnect) return;
    _rejoinTimer?.cancel();
    final d = _client.reconnectDelays;
    final i = _rejoinAttempt < d.length ? _rejoinAttempt : d.length - 1;
    _rejoinAttempt++;
    _rejoinTimer = Timer(d[i], () {
      if (_wanted && _client._conn != null) unawaited(_join());
    });
  }

  void _onSocketOpen() {
    if (_wanted && _state != _ChannelState.joined) unawaited(_join());
  }

  void _onSocketClosed() {
    if (_state == _ChannelState.joined || _state == _ChannelState.joining) {
      _state = _ChannelState.closed;
    }
    _presence.clear();
  }

  void _sendToken() {
    if (_state != _ChannelState.joined) return;
    unawaited(_client._accessToken().then((t) {
      _client._pushNoReply(topic, 'access_token', {'access_token': t},
          joinRef: _joinRef);
    }));
  }

  // ---------------------------------------------------------------- send

  /// Send a message to the other clients of the channel.
  ///
  /// Without a joined channel the message goes over HTTP. Needs `ack: true` in the config to wait for the server.
  Future<ChannelResponse> sendBroadcastMessage(
      {required String event, required Object? payload}) async {
    if (!isJoined) {
      return _client._httpBroadcast(topic, event, payload, config.isPrivate);
    }
    final body = {'type': 'broadcast', 'event': event, 'payload': payload};
    if (!config.ack) {
      _client._pushNoReply(topic, 'broadcast', body, joinRef: _joinRef);
      return ChannelResponse.ok;
    }
    final r = await _client._push(topic, 'broadcast', body, joinRef: _joinRef);
    return _response(r);
  }

  /// Share your state with the channel (presence).
  Future<ChannelResponse> track(Map<String, dynamic> payload) async {
    if (!isJoined) return ChannelResponse.error;
    final r = await _client._push(topic, 'presence',
        {'type': 'presence', 'event': 'track', 'payload': payload},
        joinRef: _joinRef);
    return _response(r);
  }

  /// Remove your state from the channel.
  Future<ChannelResponse> untrack() async {
    if (!isJoined) return ChannelResponse.error;
    final r = await _client._push(
        topic, 'presence', {'type': 'presence', 'event': 'untrack'},
        joinRef: _joinRef);
    return _response(r);
  }

  ChannelResponse _response(PhxReply r) => switch (r.status) {
        'ok' => ChannelResponse.ok,
        'timeout' => ChannelResponse.timedOut,
        _ => ChannelResponse.error,
      };

  /// Leave the channel. Use `RealtimeClient.removeChannel` to forget it too.
  Future<void> unsubscribe() async {
    _wanted = false;
    _rejoinTimer?.cancel();
    final wasJoined = _state == _ChannelState.joined;
    _state = _ChannelState.leaving;
    if (wasJoined) {
      await _client._push(topic, 'phx_leave', <String, dynamic>{},
          joinRef: _joinRef, timeout: const Duration(seconds: 5));
    }
    _state = _ChannelState.closed;
    _presence.clear();
    if (wasJoined || _onStatus != null) {
      _onStatus?.call(SubscribeStatus.closed, null);
    }
  }

  // ---------------------------------------------------------------- incoming

  void _onEvent(String event, Map<String, dynamic> payload, String ref) {
    switch (event) {
      case 'broadcast':
        final name = payload['event'];
        for (final b in _bindings.where((b) => b.type == 'broadcast')) {
          final want = b.filter['event'];
          if (want == '*' || want == name) {
            (b.callback as void Function(Map<String, dynamic>))(payload);
          }
        }
      case 'postgres_changes':
        final ids = ((payload['ids'] as List?) ?? const [])
            .map((e) => (e as num).toInt())
            .toSet();
        final data = (payload['data'] as Map?)?.cast<String, dynamic>();
        if (data == null) return;
        final p = PostgresChangePayload.fromData(data);
        for (final b in _bindings.where(
            (b) => b.type == 'postgres_changes' && ids.contains(b.serverId))) {
          (b.callback as void Function(PostgresChangePayload))(p);
        }
      case 'presence_state':
        _presenceState(payload);
      case 'presence_diff':
        _presenceDiff(payload);
      case 'system':
        if (payload['extension'] == 'postgres_changes' ||
            payload['extension'] == null) {
          if (payload['status'] == 'ok') {
            _pgOk = true;
          } else if (payload['status'] == 'error') {
            _pgError = '${payload['message']}';
          }
          final w = _pgWait;
          if (w != null && !w.isCompleted) w.complete();
          if (w != null) return;
        }
        if (payload['status'] == 'error') {
          _onStatus?.call(SubscribeStatus.channelError, payload['message']);
        }
      case 'phx_error':
        _state = _ChannelState.closed;
        _onStatus?.call(SubscribeStatus.channelError, 'channel error');
        _scheduleRejoin();
      case 'phx_close':
        if (_state != _ChannelState.leaving) {
          _state = _ChannelState.closed;
          _onStatus?.call(SubscribeStatus.closed, null);
        }
    }
  }

  List<Map<String, dynamic>> _metas(Object? entry) =>
      ((entry as Map?)?['metas'] as List?)
          ?.map((e) => (e as Map).cast<String, dynamic>())
          .toList() ??
      const [];

  Map<String, dynamic> _clean(Map<String, dynamic> m) => Map.of(m)
    ..remove('phx_ref')
    ..remove('phx_ref_prev');

  void _presenceState(Map<String, dynamic> state) {
    final old = {for (final e in _presence.entries) e.key: List.of(e.value)};
    _presence
      ..clear()
      ..addAll(
          {for (final e in state.entries) e.key: List.of(_metas(e.value))});
    for (final e in _presence.entries) {
      if (!old.containsKey(e.key)) {
        _fire('join',
            PresenceJoinPayload(e.key, const [], e.value.map(_clean).toList()));
      }
    }
    for (final e in old.entries) {
      if (!_presence.containsKey(e.key)) {
        _fire(
            'leave',
            PresenceLeavePayload(
                e.key, const [], e.value.map(_clean).toList()));
      }
    }
    _fire('sync', null);
  }

  void _presenceDiff(Map<String, dynamic> diff) {
    final joins = (diff['joins'] as Map?)?.cast<String, dynamic>() ?? const {};
    final leaves =
        (diff['leaves'] as Map?)?.cast<String, dynamic>() ?? const {};
    for (final e in joins.entries) {
      final current =
          List.of(_presence[e.key] ?? const <Map<String, dynamic>>[]);
      final added = _metas(e.value);
      final refs = added.map((m) => m['phx_ref']).toSet();
      _presence[e.key] = [
        ...current.where((m) => !refs.contains(m['phx_ref'])),
        ...added
      ];
      _fire(
          'join',
          PresenceJoinPayload(
              e.key, current.map(_clean).toList(), added.map(_clean).toList()));
    }
    for (final e in leaves.entries) {
      final current = _presence[e.key];
      if (current == null) continue;
      final gone = _metas(e.value);
      final refs = gone.map((m) => m['phx_ref']).toSet();
      final left = current.where((m) => refs.contains(m['phx_ref'])).toList();
      final rest = current.where((m) => !refs.contains(m['phx_ref'])).toList();
      if (rest.isEmpty) {
        _presence.remove(e.key);
      } else {
        _presence[e.key] = rest;
      }
      _fire(
          'leave',
          PresenceLeavePayload(
              e.key, rest.map(_clean).toList(), left.map(_clean).toList()));
    }
    _fire('sync', null);
  }

  void _fire(String event, Object? arg) {
    for (final b in _bindings
        .where((b) => b.type == 'presence' && b.filter['event'] == event)) {
      if (event == 'sync') {
        (b.callback as void Function())();
      } else if (event == 'join') {
        (b.callback as void Function(
            PresenceJoinPayload))(arg as PresenceJoinPayload);
      } else {
        (b.callback as void Function(
            PresenceLeavePayload))(arg as PresenceLeavePayload);
      }
    }
  }
}
