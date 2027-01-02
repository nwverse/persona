import Foundation

/// The hints of one window share one read (#9487; the web's `SessionList.invalidate`, #9042). A busy hub broadcasts a
/// `sessions_list` hint for each working agent's update, about one a second; reading after each one kept a list's
/// requests going back to back while nobody looked at it. The first read after a quiet window starts at once; one asked
/// for less than the window after the last started waits for the window's end, and the hints that arrive meanwhile
/// share it. The owner supplies the length on each check so it can switch to a shorter window while a list is in sight.
/// A read nothing waits for closely may ask for a longer wait (`enter(within:)`); `hurry` takes that back.
@MainActor
public final class HintWindow {
    /// The web's window: long enough to merge a busy fleet's hints, short enough that nothing looks stale on return.
    public nonisolated static let length: Duration = .seconds(2)
    /// An Agents list in sight (#16758): a hint waits at most this long (about what a read already in flight cost before),
    /// so what is on screen stays within its 1 s limit's reach, while a busy fleet's hints share one read a second.
    public nonisolated static let inSight: Duration = .seconds(1)

    private let length: @MainActor () -> Duration
    private let now: @MainActor () -> ContinuousClock.Instant
    private let sleep: @MainActor (Duration) async throws -> Void
    private var last: ContinuousClock.Instant?
    private var waiters: [CheckedContinuation<Void, Never>] = []
    private var timer: Task<Void, Never>?
    /// When `timer` ends the wait.
    private var due: ContinuousClock.Instant?

    public init(length: @escaping @MainActor () -> Duration = { HintWindow.length },
                now: @escaping @MainActor () -> ContinuousClock.Instant = { .now },
                sleep: @escaping @MainActor (Duration) async throws -> Void = { try await Task.sleep(for: $0) }) {
        self.length = length
        self.now = now
        self.sleep = sleep
    }

    /// How long a read asked for now would wait: zero when the last one started a window or more ago (or none has).
    public var remaining: Duration { left(of: length()) }

    private func left(of length: Duration) -> Duration {
        guard let last, length > .zero else { return .zero }
        return max(.zero, last.advanced(by: length) - now())
    }

    /// Waits for the window's end (or `release`) if a read started inside it, then counts the caller's read as started.
    /// Throws when cancelled while waiting; that read is not counted. `longer`: how long after the last read this one may
    /// wait instead, where that is more than the window (until `hurry`).
    public func enter(within longer: Duration = .zero) async throws {
        let wait = left(of: max(longer, length()))
        if wait > .zero {
            await withTaskCancellationHandler {
                await withCheckedContinuation { waiter in
                    waiters.append(waiter)
                    arm(wait)
                }
            } onCancel: {
                Task { @MainActor [weak self] in self?.open() }
            }
            try Task.checkCancellation()
        }
        last = now()
    }

    /// The list is in sight again: a read waiting for the window goes now.
    public func release() { open() }

    /// Something that should not wait longer came: a read waiting past the window's own end goes at that end, now when
    /// it is over.
    public func hurry() {
        guard !waiters.isEmpty else { return }
        let wait = remaining
        if wait > .zero { arm(wait) } else { open() }
    }

    /// Ends the wait after `wait`, unless it ends sooner already.
    private func arm(_ wait: Duration) {
        let end = now().advanced(by: wait)
        if let due, due <= end { return }
        due = end
        timer?.cancel()
        timer = Task { [weak self] in
            do { try await self?.sleep(wait) } catch { return }
            guard !Task.isCancelled else { return }
            self?.open()
        }
    }

    /// A new query or hub: its first read is not held back by the old one's.
    public func reset() {
        last = nil
        open()
    }

    private func open() {
        timer?.cancel()
        timer = nil
        due = nil
        let all = waiters
        waiters = []
        for waiter in all { waiter.resume() }
    }
}
