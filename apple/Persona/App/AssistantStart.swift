import Foundation

/// A new conversation's first message (#1349): one op id for it, the same on every try, so the hub starts the
/// conversation once however often the request arrives. On a hub with `assistant_start_ops`, a try that died on the way
/// (no network, a timeout, the hub restarting, `202 pending`) goes again with that id for up to `OpRetry.limit`; an older
/// hub gets no id and no such retries, since a repeat there would start a second conversation. Either way the assistant
/// restarting (`assistant_offline`: nothing reached it) is waited out a few times without a word
/// (docs/assistant/onboarding.md 4.6). `receipts` is nil before the hub's first hello of a run, when nobody knows whether it
/// has the feature: the id goes, so that a hub that has it knows the start, and there are no tries through a gap.
enum AssistantStart {
    static let feature = "assistant_start_ops"

    /// `start` sends the request with the op id it is given (nil: none). `restartWait` sleeps before the n-th try after
    /// `assistant_offline`, `gapWait` between tries through a gap (tests pass ones that don't sleep). `keepTrying`: no
    /// try after it says stop, nor once the task is cancelled (a call from the new-conversation page that was hung up,
    /// or ran out of time, #31254); the last failure is thrown then. `unclear`: told of each try that may have started it, which
    /// the last failure need not say (the assistant restarting refuses before anybody looks for the id).
    static func run(receipts: Bool?, op: UUID = UUID(), keepTrying: @escaping () -> Bool = { true },
                    restartWait: (Int) async throws -> Void = { try await Task.sleep(for: .seconds(2 * $0)) },
                    gapWait: @escaping (TimeInterval, _ keepTrying: @escaping () -> Bool) async -> Void = { await OpRetry.sleep($0, while: $1) },
                    unclear: (() -> Void)? = nil,
                    _ request: (UUID?) async throws -> Session) async throws -> Session {
        let going = { keepTrying() && !Task.isCancelled }
        func start(_ op: UUID?) async throws -> Session {
            do { return try await request(op) } catch {
                if FailedStart.mayHaveStarted(error) { unclear?() }
                throw error
            }
        }
        var restarts = 0
        while true {
            do {
                guard let receipts else { return try await start(op) }
                guard receipts else { return try await start(nil) }
                return try await OpRetry.untilDelivered(keepTrying: going, wait: gapWait) { try await start(op) }
            } catch {
                guard CodedFailure.passesBySelf(error), restarts < 3, going() else { throw error }
                restarts += 1
                try await restartWait(restarts)
                guard going() else { throw error }
            }
        }
    }
}
