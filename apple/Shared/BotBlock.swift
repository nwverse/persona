import Foundation
import os

// A bot whose folder the user has blocked on its computer (#50237; docs/protocol/protocol.md, `bot.blocked`): Persona goes
// on listing it, and only Orca reads and answers its chats. The hub says so on the bot's row, on a session's or a card's
// `bot`, or by refusing a request. A computer that is away, a hidden folder and a field an older hub does not send say
// nothing of it.

nonisolated enum BotBlocked {
    /// The hub's refusal, HTTP 403 or the `error` frame of a chat's subscription. It is about that request alone: what became of an earlier try
    /// with the same id it does not say.
    static let code = "bot_blocked"
    static var words: String { String(localized: "Handle it in Orca") }

    /// What a request gets that this device does not send, in the hub's own shape, so a caller tells no difference.
    static func refusal(_ path: String) -> APIError {
        APIError(status: 403, message: words, fields: ["code": code, "delivered": "none"], requestPath: path)
    }

    static func refused(_ error: Error) -> Bool { (error as? APIError)?.code == code }
}

/// What a request can be about that is a bot's: one of its chats, its row on the Bots page, or a card of its.
nonisolated enum BotSubject: Hashable, Sendable {
    case chat(SessionKey)
    case row(String, group: String)
    /// By `Interaction.uid`.
    case card(String)

    /// Its group; a card's is in its `uid`, and its chat says it.
    var group: String? {
        switch self {
        case .chat(let key): key.group
        case .row(_, let group): group
        case .card: nil
        }
    }

    /// The subject of `path`; nil for one that names no session, row or card.
    init?(_ path: String, group: String) { self.init(parts: Self.parts(path), group: group) }

    /// The subject of a request the hub refuses for a blocked bot. Nil for every other: stopping it, taking back what has not
    /// gone, and Persona's own marks (seen, hidden, archived) stay with the user.
    init?(refusing method: String, _ path: String, group: String) {
        let parts = Self.parts(path)
        guard let subject = Self(parts: parts, group: group) else { return nil }
        switch subject {
        case .chat:
            let rest = Array(parts.dropFirst(5))
            guard let first = rest.first, !Self.marks.contains(first), rest != ["queue", "withdraw"],
                  !(first == "held" && method == "DELETE") else { return nil }
        case .row:
            guard parts.count > 5, parts[5] == "chats" || parts[5] == "messages" && method != "DELETE" else { return nil }
        case .card:
            guard parts.count == 5, ["resolve", "clarify"].contains(parts[4]) else { return nil }
        }
        self = subject
    }

    private static let marks: Set<String> = ["interrupt", "seen", "hide", "unhide", "snooze", "unsnooze", "archive", "unarchive"]

    private static func parts(_ path: String) -> [String] {
        path.prefix { $0 != "?" }.split(separator: "/").map { $0.removingPercentEncoding ?? String($0) }
    }

    private init?(parts: [String], group: String) {
        guard parts.count > 3, parts[0] == "api", parts[1] == "v1" else { return nil }
        switch parts[2] {
        case "sessions" where parts.count > 4: self = .chat(SessionKey(group: group, machineID: parts[3], sessionID: parts[4]))
        case "agents" where parts[3] == "sessions" && parts.count > 4: self = .row(parts[4], group: group)
        case "interactions": self = .card(group.isEmpty ? parts[3] : group + "|" + parts[3])
        default: return nil
        }
    }
}

/// What the app knows of blocked bots, as a request sees it. The app's own (`BotBlocks`); the extensions and the watch have
/// none and leave it to the hub.
nonisolated protocol BotGate: AnyObject, Sendable {
    /// Whether the subject is known to be a blocked bot's: the request is not sent then.
    func shuts(_ subject: BotSubject) -> Bool
    /// The hub refused a request about it.
    func refused(_ subject: BotSubject)
}

/// The subjects a request may not be about now, read from any thread.
nonisolated final class ShutSubjects: Sendable {
    private let held = OSAllocatedUnfairLock(initialState: Set<BotSubject>())
    var all: Set<BotSubject> {
        get { held.withLock { $0 } }
        set { held.withLock { $0 = newValue } }
    }
    func contains(_ subject: BotSubject) -> Bool { held.withLock { !$0.isEmpty && $0.contains(subject) } }
}

nonisolated extension Interaction {
    /// It is a blocked bot's: said, not answered here and nothing of it shown.
    var isWithheld: Bool { bot?.blocked == true }

    /// The card a blocked bot leaves: the same one in the same place, counted as before, without what it asks. Only Orca takes
    /// the answer, and nothing here says it was given.
    @inline(never) func withheld() -> Interaction {
        var card = withoutWords()
        (card.terminalOnly, card.answerIn) = (true, .orca)
        card.bot = (bot ?? SessionBot()).shut
        return card
    }

    /// The card while nobody has said yet whether the user hides its chat (#51949): the same one in the same place, counted, and a tap opens
    /// the chat. What it asks is not said, and nothing answers it unread.
    func unchecked() -> Interaction {
        var card = withoutWords()
        (card.terminalOnly, card.answerIn, card.questionSourceUnavailable) = (terminalOnly, answerIn, questionSourceUnavailable) // where it is answered
        card.requiresReview = true
        return card
    }

    private func withoutWords() -> Interaction {
        var card = Interaction(id: id, machineID: machineID, sessionID: sessionID, kind: kind)
        card.createdAt = createdAt
        card.createdAtOccurrence = createdAtOccurrence
        card.expiresAt = expiresAt
        card.noExpiry = noExpiry
        (card.agent, card.agentLabelHint) = (agent, agentLabelHint)
        (card.hubGroup, card.manager, card.mutedFlag) = (hubGroup, manager, mutedFlag)
        (card.mirrorOf, card.agentID, card.agentType) = (mirrorOf, agentID, agentType)
        card.delegating = delegating // who holds it: one the assistant has is not the user's yet, and counts as before
        (card.foldedUnderText, card.foldedUnderMachineIDText) = (foldedUnderText, foldedUnderMachineIDText)
        (card.foldedAsText, card.foldedSideText) = (foldedAsText, foldedSideText)
        // What became of an answer given before stays as it is known.
        (card.answerDelivery, card.answerQueuedAt) = (answerDelivery, answerQueuedAt)
        return card
    }
}

nonisolated extension Interaction {
    /// This card with what is known of an answer to it from `other`, the same card told at another time.
    func keepingDelivery(of other: Interaction) -> Interaction {
        var card = self
        (card.answerDelivery, card.answerQueuedAt) = (other.answerDelivery, other.answerQueuedAt)
        (card.answerWaitReason, card.canInterruptAnswer, card.canQueueAnswer) = (other.answerWaitReason, other.canInterruptAnswer, other.canQueueAnswer)
        return card
    }
}

nonisolated extension SessionBot {
    /// The same bot, blocked.
    var shut: SessionBot { SessionBot(id: id, name: name, home: home, blocked: true) }
}

nonisolated extension Session {
    var isWithheld: Bool { bot?.blocked == true }

    /// Takes out what a blocked bot's chat says or is called. Its place, state and marks stay: the hub decides when it goes.
    @inline(never) mutating func withhold() {
        bot = (bot ?? SessionBot()).shut
        title = bot?.name ?? ""
        (lastText, asks, awaitsReply) = (nil, nil, false)
        (activity, activityAt, activitySummary, activityOriginal, checklist) = (nil, nil, nil, nil, nil)
        (suggestion, suggestionRisky, todo, attentionReason, failureReason) = (nil, false, nil, nil, nil)
        (turnError, turnErrorKind, turnErrorCode, work) = (nil, nil, nil, nil)
        (startError, startErrorCode, startErrorArgs) = (nil, nil, nil)
        (queued, queuedUnconfirmed, queuedRelayed, undelivered) = (nil, nil, nil, nil)
        (loop, goal, subagents, workflows, background, listWorkflowProgress) = (nil, nil, nil, nil, nil, nil)
        capabilities = .history // no sending, answering or terminal
        capabilities?.read = false
    }
}

nonisolated extension PendingMessage {
    /// It waited to go to a chat whose bot is blocked now, and never goes by itself again, not after the block either: sending
    /// it is the user's call. One a request left for, with no answer known, may have arrived, and is not said to have failed.
    mutating func stopForBlockedBot(unknown: Bool? = nil) {
        guard state == .waiting || state == .sending else { return }
        state = .failed
        stalledSince = nil
        if unknown ?? (dispatched != false && refused != true) {
            mayHaveArrived = true
            failure = String(localized: "It may have reached the computer already. Check the chat before sending it again.")
        } else {
            failure = BotBlocked.words
        }
    }
}
