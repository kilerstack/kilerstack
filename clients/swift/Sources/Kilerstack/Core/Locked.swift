import Foundation

/// A small lock around a value. Every access runs inside the lock.
final class Locked<Value>: @unchecked Sendable {
    private let lock = NSLock()
    private var value: Value

    init(_ value: Value) { self.value = value }

    @discardableResult
    func withLock<R>(_ body: (inout Value) throws -> R) rethrows -> R {
        lock.lock()
        defer { lock.unlock() }
        return try body(&value)
    }

    var current: Value { withLock { $0 } }
}

/// An `AsyncStream` and its continuation, made without `AsyncStream.makeStream`, which needs a newer OS.
func makeAsyncStream<T: Sendable>(_ type: T.Type = T.self, buffering: AsyncStream<T>.Continuation.BufferingPolicy = .unbounded)
    -> (AsyncStream<T>, AsyncStream<T>.Continuation) {
    var continuation: AsyncStream<T>.Continuation!
    let stream = AsyncStream<T>(bufferingPolicy: buffering) { continuation = $0 }
    return (stream, continuation)
}
