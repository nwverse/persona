import Foundation
import Observation
import PersonaWire

/// A new conversation's first message that did not start one (#1368): it stays on the new-conversation page, drawn as
/// the chat draws a message that did not go (`PendingBubble`, failed), with the reason, Resend and Delete, and the
/// composer stays empty. Kept across launches, like the outbox (`StateCache`); one per page it was sent from (Health's,
/// each manager's Persona page), since a page takes no other first message while its own is there.
@MainActor @Observable
final class FailedStart {
    static let shared = FailedStart()

    nonisolated struct Choice: Codable, Equatable, Sendable {
        var launcher: String?
        var model: String?
        var effort: String?
        var permissionMode: String?
        var main: Bool
    }

    nonisolated struct Message: Codable, Equatable, Sendable {
        var text: String
        var images: [ImagePayload]
        /// The space it was started in (Health's), nil for Persona's own.
        var space: String?
        /// The op id it went with (`AssistantStart`).
        var op: UUID
        /// It is unclear whether the conversation started (cut off on the way, `202 unknown`, no answer at all):
        /// Resend asks the hub about `op` before choosing an op id.
        var mayHaveStarted: Bool
        /// Why, for the line over Persona's composer; nil when its readiness card says it (a refusal, `CodedFailure`,
        /// onboarding 5.2), as it does for a space's start too.
        var reason: String?
        /// A refusal's words for the space's own page (Health's, a domain space's, #19500), which has no readiness card;
        /// kept apart from `reason`, so Persona's page says them on its card alone (#19633).
        var refusal: String? = nil
        var at: Date
        /// The manager whose Persona page it was sent from (`AppModel.assistantManagerID`), nil for the default's: that
        /// page alone shows it and sends it again.
        var manager: String? = nil
        var choice: Choice? = nil
        /// Set while the start's request has not settled yet: written to disk before the first request leaves, cleared
        /// once it settles, and turned into a failed message at the next launch if the app ends meanwhile (#42382).
        var starting: Bool? = nil

        func samePage(_ o: Message) -> Bool { space == o.space && (space != nil || manager == o.manager) }

        /// What the space's own page says under it (`FailedFirstMessage`): the reason, or a refusal's words.
        var spaceReason: String? { reason ?? refusal }
    }

    /// What a failed start keeps to say why: `shown`, the error's words, is the line over Persona's composer unless its
    /// readiness card says them (`refused`, a refusal, with the card shown, `onCard`); a refusal sent from a space keeps
    /// its words apart for the space's own page, which has no card (#19500), so Persona's page does not say them twice
    /// (#19633).
    nonisolated static func why(_ shown: String?, refused: Bool, onCard: Bool, space: String?) -> (reason: String?, refusal: String?) {
        (refused && onCard ? nil : shown, refused && space != nil ? shown : nil)
    }

    private static let name = "assistant-failed-start"
    private let folder: URL?
    /// Oldest first.
    private(set) var messages: [Message]
    /// Starts whose request has not settled yet: kept off `messages` so the page shows the sending bubble while the
    /// request runs, written beside `messages` on disk, and turned into failed messages at the next launch (#42382).
    @ObservationIgnored private var inFlight: [Message] = []

    init(folder: URL? = nil) {
        self.folder = folder
        let stored = StateCache.load(Self.name, as: [Message].self, in: folder) ?? []
        var restored = stored.filter { $0.starting != true }
        var recovered = false
        for var m in stored where m.starting == true {
            m.starting = nil
            m.mayHaveStarted = true
            restored.removeAll { $0.samePage(m) }
            restored.append(m)
            recovered = true
        }
        messages = restored
        if recovered {
            StateCache.save(Self.name, restored, in: folder)
        }
    }

    /// Saves `m` on disk before its first request leaves, under the same op id (#42382). Callers wait for
    /// `CacheWrites.drain()` before sending so ending the app at any point afterwards keeps the message.
    func begin(_ m: Message) {
        var started = m
        started.starting = true
        started.mayHaveStarted = true
        inFlight = inFlight.filter { $0.op != started.op && !$0.samePage(started) } + [started]
        save(hurry: true)
    }

    /// Drops an in-flight start once it has settled without recording a failure (success or a stale completion).
    func settle(op: UUID) {
        guard inFlight.contains(where: { $0.op == op }) else { return }
        inFlight.removeAll { $0.op == op }
        save(hurry: true)
    }

    /// Drops an in-flight start and clears any matching failed message in one disk write.
    func settle(op: UUID, clearing gone: (Message) -> Bool) {
        let droppedInFlight = inFlight.contains { $0.op == op }
        if droppedInFlight { inFlight.removeAll { $0.op == op } }
        let droppedFailed = messages.contains(where: gone)
        if droppedFailed { messages.removeAll(where: gone) }
        if droppedInFlight || droppedFailed { save(hurry: true) }
    }

    /// Holds `m` in place of the one from its page.
    func fail(_ m: Message) {
        var failed = m
        failed.starting = nil
        inFlight.removeAll { $0.op == failed.op }
        messages = messages.filter { !$0.samePage(failed) } + [failed]
        save(hurry: true)
    }

    func clear(where gone: (Message) -> Bool) {
        guard messages.contains(where: gone) else { return }
        messages.removeAll(where: gone)
        save()
    }

    /// The failed first message of a space's page (Health's, a domain space's, #19500): its own, whichever manager was
    /// shown. The page draws it over its composer, and only it, or a start under way, holds that composer; another page's
    /// never does.
    func own(space: String) -> Message? { Self.own(messages, space: space) }

    nonisolated static func own(_ messages: [Message], space: String) -> Message? { messages.last { $0.space == space } }

    private func save(hurry: Bool = false) {
        StateCache.save(Self.name, messages + inFlight, in: folder) // saved, not removed: two writes stay in order of arrival
        if hurry { CacheWrites.hurry() }
    }

    /// Whether `error` leaves the start possibly done: the hub may have started it though the app was told otherwise.
    nonisolated static func mayHaveStarted(_ error: Error) -> Bool {
        if let e = error as? APIError {
            if e.fields["delivered"] == "unknown" || e.code == OpReceipt.unknownCode || e.code == OpReceipt.pendingCode { return true }
            if e.code != nil || (400..<500).contains(e.status) { return false }
        }
        return error.isGap || error.isOffline || error.isTimeout
    }

    /// The op id Resend goes with, as a chat's Resend chooses (`AppModel.retry`): when it may have started, the hub is
    /// asked about the old id first; done (its answer is the conversation) or still running keeps it, anything else is
    /// a new one, since the old id would be answered with its first outcome.
    static func resendOp(_ m: Message, api: APIClient, receipts: Bool) async -> UUID {
        guard receipts, m.mayHaveStarted, let state = try? await api.opState(m.op) else { return UUID() }
        return state == "done" || state == "pending" ? m.op : UUID()
    }
}
