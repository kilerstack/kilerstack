/// Base type of every error this package throws on purpose.
abstract class KilerstackException implements Exception {
  const KilerstackException(this.message);

  /// A short human-readable text from the server or the client.
  final String message;
}

/// An error from the Auth service (`/auth/v1`).
class AuthException extends KilerstackException {
  const AuthException(super.message, {this.statusCode, this.code});

  /// The HTTP status, when the error came from a response.
  final int? statusCode;

  /// The machine-readable code, for example `invalid_credentials`.
  final String? code;

  @override
  String toString() =>
      'AuthException(message: $message, statusCode: $statusCode, code: $code)';
}

/// Thrown when a call needs a session and there is none.
class AuthSessionMissingException extends AuthException {
  const AuthSessionMissingException()
      : super('Auth session missing', statusCode: 400, code: 'session_missing');
}

/// An error from the REST service (`/rest/v1`).
class PostgrestException extends KilerstackException {
  const PostgrestException(super.message,
      {this.code, this.details, this.hint, this.statusCode});

  /// The PostgREST or Postgres code, for example `PGRST116` or `23505`.
  final String? code;
  final Object? details;
  final String? hint;
  final int? statusCode;

  @override
  String toString() =>
      'PostgrestException(message: $message, code: $code, details: $details, hint: $hint, statusCode: $statusCode)';
}

/// An error from the Storage service (`/storage/v1`).
class StorageException extends KilerstackException {
  const StorageException(super.message, {this.statusCode, this.error});

  final int? statusCode;
  final String? error;

  @override
  String toString() =>
      'StorageException(message: $message, statusCode: $statusCode, error: $error)';
}

/// A non-2xx answer of an Edge Function.
class FunctionException extends KilerstackException {
  const FunctionException(this.status, {this.details, this.reasonPhrase})
      : super('Function returned status $status');

  final int status;
  final Object? details;
  final String? reasonPhrase;

  @override
  String toString() =>
      'FunctionException(status: $status, reasonPhrase: $reasonPhrase, details: $details)';
}

/// The gateway could not reach the function (header `x-relay-error`).
class FunctionRelayException extends FunctionException {
  const FunctionRelayException(super.status,
      {super.details, super.reasonPhrase});
}

/// An error of the Realtime socket or a channel.
class RealtimeException extends KilerstackException {
  const RealtimeException(super.message);

  @override
  String toString() => 'RealtimeException($message)';
}
