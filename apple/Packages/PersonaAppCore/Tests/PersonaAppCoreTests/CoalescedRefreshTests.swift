import PersonaAppCore
import Testing

/// A bounded scheduler drain, not a wall-clock delay or an unbounded polling loop.
@MainActor
private func waitForRefreshTest(_ condition: @MainActor () -> Bool) async throws {
    for _ in 0..<10_000 {
        if condition() { return }
        await Task.yield()
    }
    try #require(condition(), "The refresh did not reach its expected checkpoint")
}

@MainActor
private final class RefreshOperationGate {
    private(set) var starts = 0
    private var pending: [CheckedContinuation<Void, Never>] = []
    func read() async {
        starts += 1
        await withCheckedContinuation { pending.append($0) }
    }
    func finish() throws {
        let next = try #require(pending.first)
        pending.removeFirst()
        next.resume()
    }
    func close() {
        let remaining = pending
        pending = []
        for next in remaining { next.resume() }
    }
}

@MainActor
struct CoalescedRefreshTests {
    @Test func continuousInvalidationsShareReadsAndTheFinalDirtyReadLands() async throws {
        let gate = RefreshOperationGate()
        let reads = CoalescedRefresh()
        defer { reads.reset(); gate.close() }
        var firstFinished = false
        let first = reads.invalidate { await gate.read() }
        let observer = Task { await first.value; firstFinished = true }
        defer { observer.cancel() }
        try await waitForRefreshTest { gate.starts == 1 }
        for _ in 0..<50 { reads.invalidate { await gate.read() } }
        #expect(gate.starts == 1)
        try gate.finish()
        try await waitForRefreshTest { gate.starts == 2 }
        var final = first
        for _ in 0..<50 { final = reads.invalidate { await gate.read() } }
        #expect(gate.starts == 2)
        try gate.finish()
        try await waitForRefreshTest { firstFinished && gate.starts == 3 }
        // This caller ended despite more events arriving during its follow-up.
        #expect(firstFinished)
        try gate.finish()
        await final.value
        #expect(gate.starts == 3)
    }

    @Test func manualReadJoinsInFlightAndTheNextReadAddsNoDelay() async throws {
        let gate = RefreshOperationGate()
        let reads = CoalescedRefresh()
        defer { reads.reset(); gate.close() }
        let automatic = reads.invalidate { await gate.read() }
        try await waitForRefreshTest { gate.starts == 1 }
        var manualEntered = false
        let manual = Task {
            manualEntered = true
            await reads.refresh { await gate.read() }
        }
        defer { manual.cancel() }
        try await waitForRefreshTest { manualEntered }
        #expect(gate.starts == 1)
        try gate.finish()
        await automatic.value
        await manual.value
        #expect(gate.starts == 1)
        let nextAutomatic = reads.invalidate { await gate.read() }
        try await waitForRefreshTest { gate.starts == 2 }
        try gate.finish()
        await nextAutomatic.value
        #expect(gate.starts == 2)
    }

    @Test func manualJoinDoesNotReplaceThePendingDirtyOperation() async throws {
        let gate = RefreshOperationGate()
        let reads = CoalescedRefresh()
        defer { reads.reset(); gate.close() }
        let first = reads.invalidate { await gate.read() }
        try await waitForRefreshTest { gate.starts == 1 }
        var reconciled = 0
        let dirty = reads.invalidate { await gate.read(); reconciled += 1 }
        var entered = false
        var weakerLoads = 0
        let manual = Task {
            entered = true
            await reads.refresh { weakerLoads += 1 }
        }
        defer { manual.cancel() }
        try await waitForRefreshTest { entered }
        try gate.finish()
        try await waitForRefreshTest { gate.starts == 2 }
        try gate.finish()
        await first.value
        await dirty.value
        await manual.value
        #expect(reconciled == 1 && weakerLoads == 0)
    }

    @Test func writeConfirmationCannotJoinAPreWriteRead() async throws {
        let gate = RefreshOperationGate()
        let reads = CoalescedRefresh()
        defer { reads.reset(); gate.close() }
        let beforeWrite = reads.invalidate { await gate.read() }
        try await waitForRefreshTest { gate.starts == 1 }
        var confirmed = false
        var confirmationEntered = false
        let confirmation = Task {
            confirmationEntered = true
            await reads.refresh(afterCurrent: true) { await gate.read() }
            confirmed = true
        }
        defer { confirmation.cancel() }
        try await waitForRefreshTest { confirmationEntered }
        // An automatic invalidation arriving after the write shares the queued confirmation.
        reads.invalidate { await gate.read() }
        #expect(!confirmed && gate.starts == 1)
        try gate.finish()
        try await waitForRefreshTest { gate.starts == 2 }
        #expect(!confirmed)
        try gate.finish()
        await confirmation.value
        await beforeWrite.value
        #expect(confirmed && gate.starts == 2)
    }

    @Test func cancellingOneWaiterDoesNotCancelTheSharedRead() async throws {
        let gate = RefreshOperationGate()
        let reads = CoalescedRefresh()
        defer { reads.reset(); gate.close() }
        let automatic = reads.invalidate { await gate.read() }
        try await waitForRefreshTest { gate.starts == 1 }
        var manualEntered = false
        let manual = Task {
            manualEntered = true
            await reads.refresh { await gate.read() }
        }
        try await waitForRefreshTest { manualEntered }
        manual.cancel()
        await manual.value
        #expect(gate.starts == 1)
        try gate.finish()
        await automatic.value
        #expect(gate.starts == 1)
    }

    @Test func cancellingAnInvalidationWaitDoesNotDropItsDirtyRead() async throws {
        let gate = RefreshOperationGate()
        let reads = CoalescedRefresh()
        defer { reads.reset(); gate.close() }
        let first = reads.invalidate { await gate.read() }
        try await waitForRefreshTest { gate.starts == 1 }
        let cancelled = reads.invalidate { await gate.read() }
        cancelled.cancel()
        await cancelled.value
        #expect(gate.starts == 1)
        try gate.finish()
        try await waitForRefreshTest { gate.starts == 2 }
        var manualEntered = false
        let manual = Task {
            manualEntered = true
            await reads.refresh { await gate.read() }
        }
        defer { manual.cancel() }
        try await waitForRefreshTest { manualEntered }
        try gate.finish()
        await manual.value
        await first.value
        #expect(gate.starts == 2)
    }

    @Test func aCompletedWriteStillConfirmsWhenItsCallerIsAlreadyCancelled() async throws {
        let gate = RefreshOperationGate()
        let reads = CoalescedRefresh()
        defer { reads.reset(); gate.close() }
        let caller = Task { await reads.refresh(afterCurrent: true) { await gate.read() } }
        caller.cancel()
        await caller.value
        try await waitForRefreshTest { gate.starts == 1 }
        try gate.finish()
    }

    @Test func resetBeforeAQueuedOperationStartsDoesNotReadTheOldHub() async {
        let reads = CoalescedRefresh()
        var oldReads = 0
        var newReads = 0
        let old = reads.invalidate { oldReads += 1 }
        reads.reset()
        let new = reads.invalidate { newReads += 1 }
        await old.value
        await new.value
        #expect(oldReads == 0 && newReads == 1)
        reads.reset()
    }

    @Test func resetEndsWaitsWithoutWaitingForACancellationIgnoringOperation() async throws {
        let gate = RefreshOperationGate()
        let reads = CoalescedRefresh()
        defer { reads.reset(); gate.close() }
        let old = reads.invalidate { await gate.read() }
        try await waitForRefreshTest { gate.starts == 1 }
        reads.reset()
        await old.value
        let new = reads.invalidate { await gate.read() }
        try await waitForRefreshTest { gate.starts == 2 }
        try gate.finish() // Old operation finishes while the new one is still pending.
        var joinedEntered = false
        let joined = Task {
            joinedEntered = true
            await reads.refresh { await gate.read() }
        }
        defer { joined.cancel() }
        try await waitForRefreshTest { joinedEntered }
        #expect(gate.starts == 2)
        try gate.finish()
        await new.value
        await joined.value
        #expect(gate.starts == 2)
    }
}

@MainActor
struct HintWindowTests {
    @Test func cancellingAWaitDoesNotStartANewWindow() async throws {
        let timer = RefreshOperationGate()
        var now = ContinuousClock.now
        let window = HintWindow(now: { now }, sleep: { _ in await timer.read() })
        defer { window.reset(); timer.close() }
        try await window.enter()
        now = now.advanced(by: .milliseconds(500))
        var finished = false
        let waiting = Task {
            defer { finished = true }
            try await window.enter()
        }
        defer { waiting.cancel() }
        try await waitForRefreshTest { timer.starts == 1 }
        waiting.cancel() // The injected timer is still blocked. Cancellation must release the caller itself.
        try await waitForRefreshTest { finished }
        await #expect(throws: CancellationError.self) { try await waiting.value }
        #expect(window.remaining == HintWindow.length - .milliseconds(500))
    }

    /// A read that may wait longer does, until something that should not wait comes: then it goes at the window's own end.
    @Test func aLongerWaitLastsUntilItIsHurried() async throws {
        var now = ContinuousClock.now
        var asked: [Duration] = []
        var sleepers: [CheckedContinuation<Void, Never>] = []
        let window = HintWindow(now: { now }, sleep: { wait in
            asked.append(wait)
            await withCheckedContinuation { sleepers.append($0) }
        })
        defer { window.reset(); sleepers.forEach { $0.resume() } }
        try await window.enter(within: .seconds(5))
        #expect(asked.isEmpty, "the first read after a quiet spell starts at once, however long it may wait")
        window.hurry()
        #expect(asked.isEmpty, "nothing waits")

        now = now.advanced(by: .milliseconds(500))
        var entered = false
        let waiting = Task {
            try await window.enter(within: .seconds(5))
            entered = true
        }
        defer { waiting.cancel() }
        try await waitForRefreshTest { asked == [.milliseconds(4500)] }
        window.hurry()
        try await waitForRefreshTest { asked == [.milliseconds(4500), .milliseconds(1500)] }
        window.hurry()
        for _ in 0..<50 { await Task.yield() }
        #expect(asked.count == 2 && !entered, "hurried once, it waits for the window's end")
        now = now.advanced(by: .seconds(2))
        window.hurry()
        try await waiting.value
        #expect(entered && window.remaining == HintWindow.length, "past the window's end it goes at once")
    }

    /// Seeded runs of everything a caller does, against the rule in plain arithmetic: a read goes at the end of the longest
    /// wait it may have, `hurry` brings that to the window's own end, `release` and `reset` to now, a cancelled one never
    /// goes, and a timer that was replaced ends no later wait.
    @Test(arguments: 1...60) func everyReadGoesWhenItsWaitSays(seed: Int) async throws {
        var random = SeededGenerator(state: UInt64(seed))
        let clock = SteppedClock()
        let window = HintWindow(now: { clock.now }, sleep: { await clock.sleep($0) })
        defer { window.reset(); clock.finish() }
        let length = HintWindow.length, longer = Duration.seconds(5)
        var entered: [ContinuousClock.Instant] = []
        var expected: [ContinuousClock.Instant] = []
        var last: ContinuousClock.Instant?, due: ContinuousClock.Instant?
        var waiting: Task<Void, Never>?
        func goes(at instant: ContinuousClock.Instant) {
            expected.append(instant)
            last = instant
            due = nil
        }
        for step in 0..<80 {
            switch Int.random(in: 0..<10, using: &random) {
            case 0...2 where due == nil:
                let within = Bool.random(using: &random) ? longer : .zero
                let end = last.map { $0.advanced(by: max(within, length)) } ?? clock.now
                if end <= clock.now { goes(at: clock.now) } else { due = end }
                waiting = Task {
                    guard (try? await window.enter(within: within)) != nil else { return }
                    entered.append(clock.now)
                }
            case 3, 4:
                window.hurry()
                if let end = due, let last {
                    let hurried = min(end, max(clock.now, last.advanced(by: length)))
                    if hurried <= clock.now { goes(at: clock.now) } else { due = hurried }
                }
            case 5:
                if Bool.random(using: &random) { window.release() } else { window.reset(); last = nil }
                if due != nil { goes(at: clock.now) }
            case 6 where due != nil:
                waiting?.cancel()
                due = nil
            default:
                let end = clock.now.advanced(by: .milliseconds(Int.random(in: 1...2500, using: &random)))
                await clock.advance(to: end)
                if let instant = due, instant <= end { goes(at: instant) }
            }
            await SteppedClock.drain()
            try #require(entered == expected, "seed \(seed), step \(step)")
        }
    }
}

private struct SeededGenerator: RandomNumberGenerator {
    var state: UInt64
    mutating func next() -> UInt64 {
        state &+= 0x9E37_79B9_7F4A_7C15
        var z = state
        z = (z ^ (z >> 30)) &* 0xBF58_476D_1CE4_E5B9
        z = (z ^ (z >> 27)) &* 0x94D0_49BB_1331_11EB
        return z ^ (z >> 31)
    }
}

/// A clock the test moves. A sleep ends at its own deadline even when its task was cancelled, as a late timer would.
@MainActor private final class SteppedClock {
    private(set) var now = ContinuousClock.now
    private var sleepers: [(deadline: ContinuousClock.Instant, waiter: CheckedContinuation<Void, Never>)] = []

    func sleep(_ wait: Duration) async {
        let deadline = now.advanced(by: wait)
        await withCheckedContinuation { sleepers.append((deadline, $0)) }
    }

    func advance(to end: ContinuousClock.Instant) async {
        await Self.drain()
        while let next = sleepers.indices.min(by: { sleepers[$0].deadline < sleepers[$1].deadline }), sleepers[next].deadline <= end {
            let sleeper = sleepers.remove(at: next)
            now = sleeper.deadline
            sleeper.waiter.resume()
            await Self.drain()
        }
        now = end
    }

    func finish() { let all = sleepers; sleepers = []; for s in all { s.waiter.resume() } }
    static func drain() async { for _ in 0..<40 { await Task.yield() } }
}
