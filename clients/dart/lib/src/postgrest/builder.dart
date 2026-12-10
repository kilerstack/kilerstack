import 'dart:async';
import 'dart:convert';

import 'package:http/http.dart' as http;

import '../context.dart';
import '../errors.dart';
import '../transport.dart';

/// A list of rows.
typedef PostgrestList = List<Map<String, dynamic>>;

/// One row.
typedef PostgrestMap = Map<String, dynamic>;

/// How the server counts rows. `exact` is exact and slow on big tables.
enum CountOption { exact, planned, estimated }

/// The kinds of full text search.
enum TextSearchType { plain, phrase, websearch }

/// The answer of a query with its metadata. Get it with [PostgrestBuilder.response].
class PostgrestResponse<T> {
  const PostgrestResponse(
      {required this.data, required this.status, this.count});

  final T data;
  final int status;

  /// The row count, when you asked for one with `count:`.
  final int? count;
}

enum _Mode { raw, list, single, maybeSingle, csv }

class _State {
  _State(this.method, this.path, {this.schema});

  String method;
  final String path;
  final String? schema;
  final Map<String, List<String>> params = {};
  final Map<String, String> headers = {};
  final List<String> prefer = [];
  Object? body;
  Future<void>? abort;

  void set(String k, String v) => params[k] = [v];
  void add(String k, String v) => (params[k] ??= []).add(v);
  void setPrefer(String key, String value) {
    prefer.removeWhere((p) => p.startsWith('$key='));
    prefer.add('$key=$value');
  }
}

/// A query. Chain filters and modifiers, then `await` it.
///
/// ```dart
/// final rows = await client.from('todos').select().eq('done', false).order('id').limit(10);
/// ```
///
/// The request starts when you await the builder.
class PostgrestBuilder<T> implements Future<T> {
  PostgrestBuilder._(this._ctx, this._s, this._mode);

  final Context _ctx;
  final _State _s;
  final _Mode _mode;
  Future<T>? _future;

  PostgrestBuilder<R> _as<R>(_Mode mode) =>
      PostgrestBuilder<R>._(_ctx, _s, mode);

  // ---------------------------------------------------------------- filters

  /// `column = value`
  PostgrestBuilder<T> eq(String column, Object value) =>
      filter(column, 'eq', value);
  PostgrestBuilder<T> neq(String column, Object value) =>
      filter(column, 'neq', value);
  PostgrestBuilder<T> gt(String column, Object value) =>
      filter(column, 'gt', value);
  PostgrestBuilder<T> gte(String column, Object value) =>
      filter(column, 'gte', value);
  PostgrestBuilder<T> lt(String column, Object value) =>
      filter(column, 'lt', value);
  PostgrestBuilder<T> lte(String column, Object value) =>
      filter(column, 'lte', value);

  /// `column LIKE pattern`, with `%` as the wildcard.
  PostgrestBuilder<T> like(String column, String pattern) =>
      filter(column, 'like', pattern);
  PostgrestBuilder<T> ilike(String column, String pattern) =>
      filter(column, 'ilike', pattern);
  PostgrestBuilder<T> likeAllOf(String column, List<String> patterns) =>
      filter(column, 'like(all)', '{${patterns.join(',')}}');
  PostgrestBuilder<T> likeAnyOf(String column, List<String> patterns) =>
      filter(column, 'like(any)', '{${patterns.join(',')}}');
  PostgrestBuilder<T> ilikeAllOf(String column, List<String> patterns) =>
      filter(column, 'ilike(all)', '{${patterns.join(',')}}');
  PostgrestBuilder<T> ilikeAnyOf(String column, List<String> patterns) =>
      filter(column, 'ilike(any)', '{${patterns.join(',')}}');

  /// `column IS value`, with `null`, `true` or `false`.
  PostgrestBuilder<T> isFilter(String column, bool? value) =>
      filter(column, 'is', value == null ? 'null' : '$value');

  /// `column IN (values)`
  PostgrestBuilder<T> inFilter(String column, List<Object> values) =>
      filter(column, 'in', '(${values.map(_quoteIfNeeded).join(',')})');

  /// `column @> value`. [value] is a `List`, a `Map` (jsonb) or a range `String`.
  PostgrestBuilder<T> contains(String column, Object value) =>
      filter(column, 'cs', _collection(value));

  /// `column <@ value`
  PostgrestBuilder<T> containedBy(String column, Object value) =>
      filter(column, 'cd', _collection(value));

  /// `column && value`
  PostgrestBuilder<T> overlaps(String column, Object value) =>
      filter(column, 'ov', _collection(value));

  PostgrestBuilder<T> rangeGt(String column, String range) =>
      filter(column, 'sr', range);
  PostgrestBuilder<T> rangeGte(String column, String range) =>
      filter(column, 'nxl', range);
  PostgrestBuilder<T> rangeLt(String column, String range) =>
      filter(column, 'sl', range);
  PostgrestBuilder<T> rangeLte(String column, String range) =>
      filter(column, 'nxr', range);
  PostgrestBuilder<T> rangeAdjacent(String column, String range) =>
      filter(column, 'adj', range);

  /// Full text search on a `tsvector` column.
  PostgrestBuilder<T> textSearch(String column, String query,
      {String? config, TextSearchType? type}) {
    final op = switch (type) {
      TextSearchType.plain => 'plfts',
      TextSearchType.phrase => 'phfts',
      TextSearchType.websearch => 'wfts',
      null => 'fts',
    };
    return filter(column, config == null ? op : '$op($config)', query);
  }

  /// Negate a filter: `not('status', 'eq', 'done')`.
  PostgrestBuilder<T> not(String column, String operator, Object? value) =>
      filter(
          column,
          'not.$operator',
          value is List
              ? '(${value.map(_quoteIfNeeded).join(',')})'
              : '$value');

  /// Match any of the filters, for example `or('a.eq.1,b.eq.2')`.
  PostgrestBuilder<T> or(String filters, {String? referencedTable}) {
    _s.add(
        referencedTable == null ? 'or' : '$referencedTable.or', '($filters)');
    return this;
  }

  /// Group filters with AND inside an `or`: `and('a.eq.1,b.eq.2')`.
  PostgrestBuilder<T> and(String filters, {String? referencedTable}) {
    _s.add(
        referencedTable == null ? 'and' : '$referencedTable.and', '($filters)');
    return this;
  }

  /// `eq` for every pair of the map.
  PostgrestBuilder<T> match(Map<String, Object> query) {
    query.forEach((k, v) => eq(k, v));
    return this;
  }

  /// Any PostgREST operator: `filter('age', 'gte', 18)`.
  PostgrestBuilder<T> filter(String column, String operator, Object value) {
    _s.add(column, '$operator.$value');
    return this;
  }

  // ---------------------------------------------------------------- modifiers

  /// After `insert`, `update`, `upsert` or `delete`: return the changed rows.
  PostgrestBuilder<PostgrestList> select([String columns = '*']) {
    _s.set('select', _cleanColumns(columns));
    _s.setPrefer('return', 'representation');
    return _as<PostgrestList>(_Mode.list);
  }

  /// Sort. Call it again to sort by more columns.
  PostgrestBuilder<T> order(String column,
      {bool ascending = true, bool? nullsFirst, String? referencedTable}) {
    final key = referencedTable == null ? 'order' : '$referencedTable.order';
    final term = '$column.${ascending ? 'asc' : 'desc'}'
        '${nullsFirst == null ? '' : (nullsFirst ? '.nullsfirst' : '.nullslast')}';
    final old = _s.params[key];
    _s.set(key, old == null || old.isEmpty ? term : '${old.first},$term');
    return this;
  }

  /// At most [count] rows.
  PostgrestBuilder<T> limit(int count, {String? referencedTable}) {
    _s.set(
        referencedTable == null ? 'limit' : '$referencedTable.limit', '$count');
    return this;
  }

  /// Rows [from] to [to], both included, counted from 0.
  PostgrestBuilder<T> range(int from, int to, {String? referencedTable}) {
    final p = referencedTable == null ? '' : '$referencedTable.';
    _s.set('${p}offset', '$from');
    _s.set('${p}limit', '${to - from + 1}');
    return this;
  }

  /// Exactly one row, as a map. Zero or many rows throw `PostgrestException` (code `PGRST116`).
  PostgrestBuilder<PostgrestMap> single() {
    _s.headers['Accept'] = 'application/vnd.pgrst.object+json';
    return _as<PostgrestMap>(_Mode.single);
  }

  /// One row or `null`. Many rows throw.
  PostgrestBuilder<PostgrestMap?> maybeSingle() {
    _s.headers['Accept'] = 'application/vnd.pgrst.object+json';
    return _as<PostgrestMap?>(_Mode.maybeSingle);
  }

  /// The answer as CSV text.
  PostgrestBuilder<String> csv() {
    _s.headers['Accept'] = 'text/csv';
    return _as<String>(_Mode.csv);
  }

  /// Ask the server to count the rows. Read the count with [response].
  PostgrestBuilder<T> count([CountOption option = CountOption.exact]) {
    _s.setPrefer('count', option.name);
    return this;
  }

  /// Send a HEAD request: no rows come back. Combine it with [count].
  PostgrestBuilder<T> head() {
    _s.method = 'HEAD';
    return this;
  }

  /// Abort the request when [trigger] completes.
  PostgrestBuilder<T> abortOn(Future<void> trigger) {
    _s.abort = trigger;
    return this;
  }

  // ---------------------------------------------------------------- run

  /// Run the query and return data, count and status.
  Future<PostgrestResponse<T>> response() async {
    final res = await _send();
    final count = _count(res);
    return PostgrestResponse<T>(
        data: _decode(res), status: res.statusCode, count: count);
  }

  Future<http.Response> _send() async {
    final s = _s;
    final headers = await _ctx.authHeaders();
    headers.addAll(s.headers);
    if (s.schema != null) {
      headers[s.method == 'GET' || s.method == 'HEAD'
          ? 'Accept-Profile'
          : 'Content-Profile'] = s.schema!;
    }
    if (s.prefer.isNotEmpty) headers['Prefer'] = s.prefer.join(',');
    String? body;
    if (s.body != null) {
      body = jsonEncode(s.body);
      headers['Content-Type'] = 'application/json';
    }
    final base = Uri.parse(joinUrl(_ctx.url, '/rest/v1/${s.path}'));
    final url =
        s.params.isEmpty ? base : base.replace(queryParameters: s.params);
    return _ctx.transport.send(s.method, url,
        headers: headers, body: body, abortTrigger: s.abort);
  }

  int? _count(http.Response res) {
    final range = res.headers['content-range'];
    if (range == null) return null;
    final slash = range.lastIndexOf('/');
    if (slash < 0) return null;
    return int.tryParse(range.substring(slash + 1));
  }

  T _decode(http.Response res) {
    if (res.statusCode >= 400) {
      final json = tryJson(res.body);
      if (_mode == _Mode.maybeSingle && res.statusCode == 406 && json is Map) {
        final d = '${json['details']}';
        if (json['code'] == 'PGRST116' && d.contains('0 rows')) {
          return null as T;
        }
      }
      throw _error(res, json);
    }
    if (_s.method == 'HEAD') {
      return (_mode == _Mode.list ? <PostgrestMap>[] : null) as T;
    }
    if (_mode == _Mode.csv) return res.body as T;
    final json = tryJson(res.body);
    switch (_mode) {
      case _Mode.list:
        return (json is List ? json.cast<PostgrestMap>() : <PostgrestMap>[])
            as T;
      case _Mode.single:
        return (json as Map).cast<String, dynamic>() as T;
      case _Mode.maybeSingle:
        return (json is Map ? json.cast<String, dynamic>() : null) as T;
      default:
        return json as T;
    }
  }

  PostgrestException _error(http.Response res, Object? json) {
    if (json is Map) {
      return PostgrestException(
        '${json['message'] ?? 'Request failed (${res.statusCode})'}',
        code: json['code'] == null ? null : '${json['code']}',
        details: json['details'],
        hint: json['hint'] as String?,
        statusCode: res.statusCode,
      );
    }
    return PostgrestException(
        res.body.isEmpty ? 'Request failed (${res.statusCode})' : res.body,
        statusCode: res.statusCode);
  }

  Future<T> _run() => _future ??= response().then((r) => r.data);

  @override
  Future<R> then<R>(FutureOr<R> Function(T value) onValue,
          {Function? onError}) =>
      _run().then(onValue, onError: onError);

  @override
  Future<T> catchError(Function onError, {bool Function(Object error)? test}) =>
      _run().catchError(onError, test: test);

  @override
  Future<T> whenComplete(FutureOr<void> Function() action) =>
      _run().whenComplete(action);

  @override
  Stream<T> asStream() => _run().asStream();

  @override
  Future<T> timeout(Duration timeLimit, {FutureOr<T> Function()? onTimeout}) =>
      _run().timeout(timeLimit, onTimeout: onTimeout);
}

String _collection(Object v) {
  if (v is String) return v;
  if (v is List) return '{${v.map(_quoteIfNeeded).join(',')}}';
  return jsonEncode(v);
}

final _reserved = RegExp(r'[,()"\\ ]');

String _quoteIfNeeded(Object? v) {
  final s = '$v';
  if (!_reserved.hasMatch(s)) return s;
  return '"${s.replaceAll(r'\', r'\\').replaceAll('"', r'\"')}"';
}

/// Remove spaces outside quotes: `a, b` becomes `a,b`.
String _cleanColumns(String columns) {
  var quoted = false;
  final out = StringBuffer();
  for (final c in columns.split('')) {
    if (c == '"') quoted = !quoted;
    if (!quoted && (c == ' ' || c == '\n' || c == '\t' || c == '\r')) continue;
    out.write(c);
  }
  return out.toString();
}

/// Entry for one table: `client.from('todos')`.
class PostgrestQueryBuilder {
  PostgrestQueryBuilder(this._ctx, this._table, this._schema);

  final Context _ctx;
  final String _table;
  final String? _schema;

  PostgrestBuilder<R> _b<R>(String method, _Mode mode, {CountOption? count}) {
    final s = _State(method, _table, schema: _schema);
    if (count != null) s.setPrefer('count', count.name);
    return PostgrestBuilder<R>._(_ctx, s, mode);
  }

  /// Read rows. Add `.count()` to count them, and `.head()` to skip the rows.
  PostgrestBuilder<PostgrestList> select([String columns = '*']) {
    final b = _b<PostgrestList>('GET', _Mode.list);
    b._s.set('select', _cleanColumns(columns));
    return b;
  }

  /// Add one row (a `Map`) or many rows (a `List` of maps). Add `.select()` to get them back.
  PostgrestBuilder<dynamic> insert(Object values,
      {CountOption? count, bool defaultToNull = true}) {
    final b = _b<dynamic>('POST', _Mode.raw, count: count);
    b._s.setPrefer('return', 'minimal');
    if (!defaultToNull) b._s.prefer.add('missing=default');
    b._s.body = values;
    _columns(b._s, values);
    return b;
  }

  /// Insert, or update when the row exists. [onConflict] names the unique columns, for example `'id'`.
  PostgrestBuilder<dynamic> upsert(Object values,
      {String? onConflict,
      bool ignoreDuplicates = false,
      CountOption? count,
      bool defaultToNull = true}) {
    final b = _b<dynamic>('POST', _Mode.raw, count: count);
    b._s.setPrefer('resolution',
        ignoreDuplicates ? 'ignore-duplicates' : 'merge-duplicates');
    b._s.setPrefer('return', 'minimal');
    if (!defaultToNull) b._s.prefer.add('missing=default');
    if (onConflict != null) b._s.set('on_conflict', onConflict);
    b._s.body = values;
    _columns(b._s, values);
    return b;
  }

  /// Change rows. Always add a filter, or every row changes.
  PostgrestBuilder<dynamic> update(Map<String, dynamic> values,
      {CountOption? count}) {
    final b = _b<dynamic>('PATCH', _Mode.raw, count: count);
    b._s.setPrefer('return', 'minimal');
    b._s.body = values;
    return b;
  }

  /// Delete rows. Always add a filter, or every row goes.
  PostgrestBuilder<dynamic> delete({CountOption? count}) {
    final b = _b<dynamic>('DELETE', _Mode.raw, count: count);
    b._s.setPrefer('return', 'minimal');
    return b;
  }

  void _columns(_State s, Object values) {
    if (values is! List) return;
    final keys = <String>{};
    for (final v in values) {
      if (v is Map) keys.addAll(v.keys.cast<String>());
    }
    if (keys.isNotEmpty) s.set('columns', keys.map((k) => '"$k"').join(','));
  }
}

/// The REST service of a project.
class PostgrestClient {
  PostgrestClient(this._ctx, {String? schema}) : _schema = schema;

  final Context _ctx;
  final String? _schema;

  /// Start a query on a table or a view.
  PostgrestQueryBuilder from(String table) =>
      PostgrestQueryBuilder(_ctx, table, _schema);

  /// Use another schema for the next calls: `client.schema('private').from('t')`.
  PostgrestClient schema(String name) => PostgrestClient(_ctx, schema: name);

  /// Call a Postgres function.
  ///
  /// With `get: true` the call is a GET and [params] go to the URL (for read-only functions).
  /// With `head: true` the call is a HEAD (use it for the count).
  PostgrestBuilder<dynamic> rpc(String fn,
      {Map<String, dynamic>? params,
      bool get = false,
      bool head = false,
      CountOption? count}) {
    final method = head ? 'HEAD' : (get ? 'GET' : 'POST');
    final s = _State(method, 'rpc/$fn', schema: _schema);
    if (count != null) s.setPrefer('count', count.name);
    if (method == 'POST') {
      s.body = params ?? const <String, dynamic>{};
    } else {
      params?.forEach((k, v) =>
          s.add(k, v is List ? '{${v.map(_quoteIfNeeded).join(',')}}' : '$v'));
    }
    return PostgrestBuilder<dynamic>._(_ctx, s, _Mode.raw);
  }
}
