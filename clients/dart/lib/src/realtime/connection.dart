import 'dart:async';

import 'package:web_socket_channel/web_socket_channel.dart';

/// One open WebSocket. Tests give the client a fake one.
abstract class RealtimeConnection {
  /// Text frames. The stream ends when the socket closes.
  Stream<String> get messages;

  void send(String data);

  Future<void> close();
}

/// Opens a connection. The default uses `package:web_socket_channel`, which works
/// in Flutter (mobile, desktop, web) and on the Dart VM.
typedef RealtimeConnector = Future<RealtimeConnection> Function(Uri url);

Future<RealtimeConnection> defaultConnector(Uri url) async {
  final ch = WebSocketChannel.connect(url);
  await ch.ready;
  return _WsConnection(ch);
}

class _WsConnection implements RealtimeConnection {
  _WsConnection(this._ch);

  final WebSocketChannel _ch;

  @override
  Stream<String> get messages =>
      _ch.stream.where((e) => e is String).cast<String>();

  @override
  void send(String data) => _ch.sink.add(data);

  @override
  Future<void> close() => _ch.sink.close();
}
