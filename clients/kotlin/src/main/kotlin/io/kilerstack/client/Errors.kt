package io.kilerstack.client

/** Base class of every error this library throws on purpose. */
public open class KilerstackException(message: String, cause: Throwable? = null) : RuntimeException(message, cause)

/** The request never got an answer: DNS, connect, TLS or a timeout. */
public class NetworkException(message: String, cause: Throwable? = null) : KilerstackException(message, cause)

/** The server answered with a status outside 200..299. */
public open class HttpRequestException(
    message: String,
    /** HTTP status code. */
    public val status: Int,
    /** Raw response body, for diagnosis. It can hold user data, so do not log it blindly. */
    public val body: String,
) : KilerstackException(message)

/** An error of `/auth/v1`. [code] is the GoTrue `error_code` (for example `invalid_credentials`). */
public class AuthException(
    message: String,
    status: Int,
    public val code: String?,
    body: String = "",
) : HttpRequestException(message, status, body)

/** The call needs a session and there is none, or the session cannot be refreshed. */
public class AuthSessionMissingException(message: String = "No session. Sign in first.") : KilerstackException(message)

/** An error of `/rest/v1` (PostgREST). The fields follow the PostgREST error object. */
public class PostgrestException(
    message: String,
    status: Int,
    public val code: String?,
    public val details: String?,
    public val hint: String?,
    body: String = "",
) : HttpRequestException(message, status, body)

/** An error of `/storage/v1`. [error] is the short error name, for example `not_found`. */
public class StorageException(
    message: String,
    status: Int,
    public val error: String?,
    body: String = "",
) : HttpRequestException(message, status, body)

/** A function answered with a status outside 200..299. */
public open class FunctionsHttpException(status: Int, body: String) :
    HttpRequestException("Function returned HTTP $status", status, body)

/** The platform, not the function, refused the call (header `x-relay-error`). */
public class FunctionsRelayException(status: Int, body: String) : FunctionsHttpException(status, body)

/** An error of the realtime socket or of a channel. */
public class RealtimeException(message: String, cause: Throwable? = null) : KilerstackException(message, cause)
