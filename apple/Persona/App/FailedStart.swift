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
        /// Resend went with its old id, and the hub still could not say whether it had started: the next one is a new start.
        var triedAgain: Bool? = nil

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
    /// Oldest first.
    private(set) var messages: [Message]

    private init() { messages = StateCache.load(Self.name, as: [Message].self) ?? [] }

    /// Holds `m` in place of the one from its page.
    func fail(_ m: Message) { set(messages.filter { !$0.samePage(m) } + [m]) }
    func clear(where gone: (Message) -> Bool) { if messages.contains(where: gone) { set(messages.filter { !gone($0) }) } }

    /// The failed first message of a space's page (Health's, a domain space's, #19500): its own, whichever manager was
    /// shown. The page draws it over its composer, and only it, or a start under way, holds that composer; another page's
    /// never does.
    func own(space: String) -> Message? { Self.own(messages, space: space) }

    nonisolated static func own(_ messages: [Message], space: String) -> Message? { messages.last { $0.space == space } }

    private func set(_ ms: [Message]) {
        messages = ms
        StateCache.save(Self.name, ms) // saved, not removed: two writes stay in order of arrival
    }

    /// Whether `error` leaves the start possibly done: the hub may have started it though the app was told otherwise.
    /// `before`: a try before it with the same id may have. Then only an answer the hub keeps for the id as a failure ends the
    /// doubt; the assistant restarting, say, refuses before anybody looks for the id.
    nonisolated static func mayHaveStarted(_ error: Error, before: Bool = false) -> Bool {
        if InboxHandOffModel.mayHaveGone(error) { return true } // a proxy's error without a word from the hub too
        if let e = error as? APIError, e.code != nil || (400..<500).contains(e.status) {
            return before && (e.status != 400 && e.status != 409 || e.hubCompat != nil)
        }
        return before || error.isGap || error.isOffline || error.isTimeout
    }

    /// How a failed first message goes again.
    nonisolated struct Again: Equatable, Sendable {
        var op: UUID
        /// Nothing was started under `op`: whether it becomes the main conversation goes by how things are now.
        var fresh: Bool
    }

    /// The op id Resend goes with. When it may have started, the hub is asked about the old id first, and that id stays in
    /// use, since one id opens one conversation: done (its answer is the conversation) or still running; no such op, or no
    /// answer (it starts now, or the hub has it after all; a new id opened a second conversation then); not known, once, as a
    /// manager that lost its reply finds the conversation again under the id. Only one that failed, or is not known after
    /// that try either, goes as a new start: the old id would get its first answer again.
    static func again(_ m: Message, api: APIClient, receipts: Bool) async -> Again {
        guard receipts, m.mayHaveStarted else { return Again(op: UUID(), fresh: true) }
        let state: String?
        do { state = try await api.opState(m.op) } catch { return Again(op: m.op, fresh: false) }
        if state == "failed" || state == "unknown" && m.triedAgain == true { return Again(op: UUID(), fresh: true) }
        return Again(op: m.op, fresh: state == nil)
    }

    /// Before the hub's first hello of a run nobody knows whether it can be asked (`AssistantStart.feature`), and a start that
    /// may have gone would open a second conversation.
    nonisolated static func canGoAgain(_ m: Message, features: Set<String>) -> Bool { !m.mayHaveStarted || !features.isEmpty }

    /// Whether a Resend with the old id (`op`) got an answer about the start, which the hub may give for the id from now on
    /// (`Message.triedAgain`), whatever its status: an unclear start comes as a 409 too. The assistant restarting, a start still
    /// running, a caller not let in, a request that found nobody or an error from something in front of the hub are none.
    nonisolated static func triedAgain(_ error: Error, op: UUID, resending: Message?) -> Bool? {
        guard let resending, resending.op == op else { return nil }
        guard let e = error as? APIError, e.code != nil || e.fields["delivered"] != nil, e.code != OpReceipt.pendingCode,
              e.status != 401, e.status != 403, e.hubCompat == nil, !CodedFailure.passesBySelf(e) else { return resending.triedAgain }
        return true
    }
}
