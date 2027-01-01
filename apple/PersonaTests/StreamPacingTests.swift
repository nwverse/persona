import Foundation
import PersonaKit
import Testing
@testable import Persona

/// The host prewarms only the unfinished block and skips redundant Live Activity updates.
struct StreamPacingTests {
    /// What `StreamingText` looks up is what the prewarm parsed: the block being written, after the finished ones.
    @Test func thePrewarmKeyIsTheTail() {
        let text = "第一段。\n\n第二段正在写"
        let parts = StreamChunks.split(text)
        #expect(parts.done == ["第一段。"])
        #expect(parts.tail == "第二段正在写")
    }

    @Test func theActivityIsNotRedrawnWithTheSame() {
        let now = Date(timeIntervalSinceReferenceDate: 1000)
        let a = FleetState(phase: .working, working: 1)
        var b = a
        b.working = 2
        #expect(!LiveActivityController.worthUpdating(a, staleDate: now.addingTimeInterval(14 * 60), to: a, now: now))
        #expect(LiveActivityController.worthUpdating(a, staleDate: now.addingTimeInterval(14 * 60), to: b, now: now))
        #expect(LiveActivityController.worthUpdating(a, staleDate: now.addingTimeInterval(4 * 60), to: a, now: now)) // near stale
    }
}
