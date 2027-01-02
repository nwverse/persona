import Foundation
import PersonaWire

// The front lane (#52083, docs/assistant/assistant.md "Front lane"): a message to a busy main conversation that Persona
// answered beside it, or handed to a direction's lead. Such a message is in no transcript. The conversation's feed has
// it, with what became of it, in one `notice` (the web's `lib/front-lane.ts`).

/// What a `notice` of the feed says of a message the front lane took: the owner's words, and the answer they got or the
/// lead that has them.
nonisolated struct FrontLaneReceipt: Hashable, Sendable {
    /// What a send declares (`X-Persona-Features`) when its app shows this receipt: the hub may then answer the message
    /// beside the conversation, and no transcript line comes for it.
    static let feature = "front_lane"
    /// Messages sent this close together are one thought: the manager gives them to one taker.
    static let groupWindow: TimeInterval = 2

    nonisolated struct Lead: Hashable, Sendable {
        /// waiting: the lead did not take it yet. returned: the main conversation got it instead. refused: the lead
        /// cannot take it, and the main conversation has the words.
        nonisolated enum State: String, Hashable, Sendable {
            case waiting, handed, answered, returned, refused
        }
        nonisolated enum Wait: String, Hashable, Sendable {
            case busy, offline
        }

        var id: String
        var title: String
        /// nil once the hand-over is forgotten, and for a state this build does not know.
        var state: State?
        /// Why it waits; only while `state` is waiting.
        var waits: Wait?
    }

    var clientMsgID: String
    /// Set when the message held two requests and something else has the first: `said` is then one of them, and the
    /// message itself goes on with the rest.
    var part: Int?
    var said: String
    /// Empty when the message went to a lead.
    var answer: String
    var lead: Lead?

    /// The owner can still send it to the main conversation instead.
    var canTakeBack: Bool { lead?.state == .waiting }

    init(clientMsgID: String, part: Int? = nil, said: String, answer: String = "", lead: Lead? = nil) {
        self.clientMsgID = clientMsgID
        self.part = part
        self.said = said
        self.answer = answer
        self.lead = lead
    }

    /// nil for any other item, and for a body without an answer or a lead.
    init?(_ item: FeedItem) {
        guard item.kind == .notice, case .object(let body)? = item.body, case .object(let it)? = body["front_lane"],
              case .string(let id)? = it["client_msg_id"], case .string(let said)? = it["said"] else { return nil }
        var answer = ""
        if case .string(let text)? = it["answer"] { answer = text }
        let lead = Self.lead(it["lead"])
        guard !answer.isEmpty || lead != nil else { return nil }
        var part: Int? = nil
        if case .number(let n)? = it["part"], let whole = Int(exactly: n), whole > 0 { part = whole }
        self.init(clientMsgID: id, part: part, said: said, answer: answer, lead: lead)
    }

    /// The messages these items show whole: the ids of receipts without a part. Such a message has no other copy, so a
    /// bubble still waiting for it goes. One with a part goes on as a message of its own with the rest of its words.
    static func wholeMessages(in items: [FeedItem]) -> [String] {
        items.compactMap { item in item.frontLane.flatMap { $0.part == nil ? $0.clientMsgID : nil } }
    }

    private static func lead(_ value: JSONValue?) -> Lead? {
        guard case .object(let it)? = value, case .string(let id)? = it["id"], !id.isEmpty,
              case .string(let title)? = it["title"] else { return nil }
        var state: Lead.State? = nil
        if case .string(let raw)? = it["state"] { state = Lead.State(rawValue: raw) }
        var waits: Lead.Wait? = nil
        if state == .waiting, case .string(let raw)? = it["waits"] { waits = Lead.Wait(rawValue: raw) }
        return Lead(id: id, title: title, state: state, waits: waits)
    }
}

nonisolated extension FeedItem {
    /// `notice`: the message the front lane took and what became of it; nil for every other item.
    var frontLane: FrontLaneReceipt? { FrontLaneReceipt(self) }
}

/// Which message a new one was sent right after (`front_lane_follows`). The manager sees only when a message arrives,
/// and the app sends one at a time, so the app says which ones were written together.
nonisolated struct FrontLaneGrouping: Sendable {
    private nonisolated struct Last: Sendable {
        var id: UUID
        var at: Date
        var owner: String
    }

    /// One entry per conversation; the key names the hub too.
    private var latest: [SessionKey: Last] = [:]
    private static let limit = 50

    /// Notes message `id` as the conversation's newest and returns the one it was sent right after: the previous
    /// message of the same conversation, on the same hub and for the same `owner` (the account and manager), when that
    /// one was written less than `FrontLaneReceipt.groupWindow` before.
    mutating func sentAfter(_ id: UUID, in key: SessionKey, owner: String, at now: Date = Date()) -> UUID? {
        let last = latest[key]
        if latest[key] == nil, latest.count >= Self.limit, let oldest = latest.min(by: { $0.value.at < $1.value.at })?.key {
            latest[oldest] = nil
        }
        latest[key] = Last(id: id, at: now, owner: owner)
        guard let last, last.id != id, last.owner == owner else { return nil }
        let gap = now.timeIntervalSince(last.at)
        return gap >= 0 && gap < FrontLaneReceipt.groupWindow ? last.id : nil
    }

    mutating func reset() { latest = [:] }
}

nonisolated extension APIClient.AssistantState {
    /// Whether this manager answers the owner's messages beside its busy main conversation: its own decision
    /// (`features`), else the stored choice. An older manager sends neither, which reads as off.
    var frontLaneOn: Bool {
        featureDecision(FrontLaneReceipt.feature)?.effective ?? (frontLane == true)
    }
}
