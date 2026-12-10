/// Where the client keeps the session between app starts.
///
/// The default is [MemorySessionStorage]. In an app, write an adapter for
/// `shared_preferences` or a secure store. The value is a JSON string that
/// holds the tokens: treat it as a secret.
abstract class SessionStorage {
  Future<String?> read();
  Future<void> write(String value);
  Future<void> delete();
}

/// Keeps the session in memory only.
class MemorySessionStorage implements SessionStorage {
  String? _value;

  @override
  Future<String?> read() async => _value;

  @override
  Future<void> write(String value) async => _value = value;

  @override
  Future<void> delete() async => _value = null;
}
