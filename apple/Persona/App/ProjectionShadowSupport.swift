#if DEBUG && os(iOS) // PersonaCore is linked into the iPhone app only (apple/project.yml)
import Foundation
import PersonaWire

/// A latest-only serial queue shared by the DEBUG projection shadows. The worker runs off the main actor on a utility
/// queue and production never waits for it.
nonisolated final class ProjectionShadowQueue<Payload: Sendable>: @unchecked Sendable {
    private let lock = NSLock()
    private var queued: Payload?
    private var running = false
    private let compare: @Sendable (Payload) -> Void
    private let drained: @Sendable () -> Void

    init(compare: @escaping @Sendable (Payload) -> Void, drained: @escaping @Sendable () -> Void = {}) {
        self.compare = compare
        self.drained = drained
    }

    var isIdle: Bool {
        lock.lock()
        defer { lock.unlock() }
        return !running && queued == nil
    }

    func submit(_ payload: Payload) {
        lock.lock()
        queued = payload
        guard !running else {
            lock.unlock()
            return
        }
        running = true
        lock.unlock()
        DispatchQueue.global(qos: .utility).async { self.drain() }
    }

    private func drain() {
        lock.lock()
        guard let payload = queued else {
            running = false
            lock.unlock()
            drained()
            return
        }
        queued = nil
        lock.unlock()
        compare(payload)
        drain()
    }
}

/// Fractional-second RFC 3339, the timestamp precision the shared core's parser keeps.
nonisolated func shadowJSONEncoder() -> JSONEncoder {
    let encoder = JSONEncoder()
    encoder.dateEncodingStrategy = .custom { date, encoder in
        var container = encoder.singleValueContainer()
        try container.encode(JSON.formatISO8601(date, fractional: true))
    }
    return encoder
}
#endif
