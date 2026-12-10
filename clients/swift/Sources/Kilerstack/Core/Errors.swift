import Foundation

/// Errors that do not belong to one module.
public enum KilerstackError: Error, Sendable, Equatable, LocalizedError {
    case invalidURL(String)
    case invalidResponse
    case decoding(String)

    public var errorDescription: String? {
        switch self {
        case .invalidURL(let s): return "Invalid URL: \(s)"
        case .invalidResponse: return "The server answered with something that is not HTTP."
        case .decoding(let s): return "Could not decode the response: \(s)"
        }
    }
}

/// An error from PostgREST (`/rest/v1`).
public struct PostgrestError: Error, Sendable, Equatable, LocalizedError {
    public var message: String
    public var details: String?
    public var hint: String?
    public var code: String?
    public var status: Int

    public init(message: String, details: String? = nil, hint: String? = nil, code: String? = nil, status: Int = 0) {
        self.message = message
        self.details = details
        self.hint = hint
        self.code = code
        self.status = status
    }

    public var errorDescription: String? { message }
}

/// An error from the auth service (`/auth/v1`).
public struct AuthError: Error, Sendable, Equatable, LocalizedError {
    public var message: String
    public var status: Int
    /// The machine readable code, for example `invalid_credentials`.
    public var code: String?

    public init(message: String, status: Int = 0, code: String? = nil) {
        self.message = message
        self.status = status
        self.code = code
    }

    public var errorDescription: String? { message }

    /// There is no signed-in user.
    public static let sessionMissing = AuthError(message: "Auth session missing", status: 400, code: "session_missing")
}

/// An error from Storage (`/storage/v1`).
public struct StorageError: Error, Sendable, Equatable, LocalizedError {
    public var message: String
    public var status: Int
    /// The short error name of the server, for example `Bucket not found`.
    public var error: String?

    public init(message: String, status: Int = 0, error: String? = nil) {
        self.message = message
        self.status = status
        self.error = error
    }

    public var errorDescription: String? { message }
}

/// An error from an Edge Function call.
public enum FunctionsError: Error, Sendable, Equatable, LocalizedError {
    /// The function answered with a status outside 200-299.
    case httpError(status: Int, data: Data)
    /// The gateway or runtime failed before the function code ran (`x-relay-error`).
    case relayError(status: Int, message: String)

    public var errorDescription: String? {
        switch self {
        case .httpError(let status, let data):
            let body = String(data: data.prefix(300), encoding: .utf8) ?? ""
            return "Function returned status \(status): \(body)"
        case .relayError(let status, let message):
            return "Function relay error (\(status)): \(message)"
        }
    }
}

/// An error from Realtime.
public enum RealtimeError: Error, Sendable, Equatable, LocalizedError {
    case joinFailed(String)
    case timeout
    case notConnected
    case notSubscribed
    case rejected(String)
    case closed

    public var errorDescription: String? {
        switch self {
        case .joinFailed(let r): return "Could not join the channel: \(r)"
        case .timeout: return "The server did not answer in time."
        case .notConnected: return "The socket is not connected."
        case .notSubscribed: return "The channel is not subscribed."
        case .rejected(let r): return "The server refused the message: \(r)"
        case .closed: return "The channel closed."
        }
    }
}
