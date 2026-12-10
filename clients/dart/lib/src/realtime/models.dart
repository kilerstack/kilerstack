/// What `subscribe` reports.
enum SubscribeStatus { subscribed, channelError, timedOut, closed }

/// The kinds of database change.
enum PostgresChangeEvent {
  all('*'),
  insert('INSERT'),
  update('UPDATE'),
  delete('DELETE');

  const PostgresChangeEvent(this.value);
  final String value;

  static PostgresChangeEvent from(String? v) => PostgresChangeEvent.values
      .firstWhere((e) => e.value == v, orElse: () => PostgresChangeEvent.all);
}

/// Settings of a channel.
class RealtimeChannelConfig {
  const RealtimeChannelConfig({
    this.self = false,
    this.ack = false,
    this.key = '',
    this.isPrivate = false,
  });

  /// Receive your own broadcast messages.
  final bool self;

  /// Wait for the server to confirm each broadcast.
  final bool ack;

  /// The presence key. An empty key lets the server make one.
  final String key;

  /// A private channel checks the policies on `realtime.messages`.
  final bool isPrivate;
}

/// The answer of `track`, `untrack` and `sendBroadcastMessage`.
enum ChannelResponse { ok, timedOut, error }

/// A database change.
class PostgresChangePayload {
  const PostgresChangePayload({
    required this.schema,
    required this.table,
    required this.commitTimestamp,
    required this.eventType,
    required this.newRecord,
    required this.oldRecord,
    required this.errors,
  });

  factory PostgresChangePayload.fromData(Map<String, dynamic> d) =>
      PostgresChangePayload(
        schema: '${d['schema']}',
        table: '${d['table']}',
        commitTimestamp: d['commit_timestamp'] as String?,
        eventType: PostgresChangeEvent.from(d['type'] as String?),
        newRecord: (d['record'] as Map?)?.cast<String, dynamic>() ?? const {},
        oldRecord:
            (d['old_record'] as Map?)?.cast<String, dynamic>() ?? const {},
        errors: d['errors'],
      );

  final String schema;
  final String table;
  final String? commitTimestamp;
  final PostgresChangeEvent eventType;

  /// The row after the change. Empty for a delete.
  final Map<String, dynamic> newRecord;

  /// The old row. For an update it has the primary key unless the table has `REPLICA IDENTITY FULL`.
  final Map<String, dynamic> oldRecord;
  final Object? errors;
}

/// Who joined a presence channel.
class PresenceJoinPayload {
  const PresenceJoinPayload(this.key, this.currentPresences, this.newPresences);

  final String key;
  final List<Map<String, dynamic>> currentPresences;
  final List<Map<String, dynamic>> newPresences;
}

/// Who left a presence channel.
class PresenceLeavePayload {
  const PresenceLeavePayload(
      this.key, this.currentPresences, this.leftPresences);

  final String key;
  final List<Map<String, dynamic>> currentPresences;
  final List<Map<String, dynamic>> leftPresences;
}

/// A reply of the server to a push.
class PhxReply {
  const PhxReply(this.status, this.response);

  final String status;
  final Map<String, dynamic> response;

  bool get isOk => status == 'ok';
}
