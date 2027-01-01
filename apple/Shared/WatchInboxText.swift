import Foundation

/// Steps of sending an inbox draft reply from the watch. The first Send opens an explicit full-text confirmation
/// step; only the confirmation's Send sends, so no long draft leaves the wrist unseen (U1 A8).
nonisolated enum WatchReplySendPhase: Equatable, Sendable {
    case review
    case confirming
    case sending
}

/// What the watch says about inbox items (pure: the words only, unit-tested on the phone's tests).
nonisolated enum WatchInboxText {
    /// Advances one explicit tap: the first Send only opens the full-text confirmation step; the confirmation's Send
    /// sends, and a tap while sending keeps the sending phase.
    static func sendTapped(from phase: WatchReplySendPhase) -> WatchReplySendPhase {
        switch phase {
        case .review: .confirming
        case .confirming: .sending
        case .sending: .sending
        }
    }

    /// Whether the watch may send this draft at the current phase: blank drafts never send and a send in flight cannot
    /// be re-triggered.
    static func canSend(_ draft: String, phase: WatchReplySendPhase) -> Bool {
        phase != .sending && !draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    /// A connector's item's source line: its connector's name and the label it gave the item (Example Chat · @Me), each
    /// only when there is one; the connector's id when it has neither.
    static func connectorSource(_ item: InboxItem) -> String {
        let parts = [item.accountName, item.connector?.label ?? ""].map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }
        return parts.isEmpty ? item.source : parts.joined(separator: " · ")
    }

    /// A reply drafted on the watch does not inherit the Inbox suggestion's publisher.
    static func replyPublisher(for draft: String, in item: InboxItem) -> String? {
        guard draft == item.agentDraft else { return nil }
        return item.suggestion?.replyPublisher
    }
}
