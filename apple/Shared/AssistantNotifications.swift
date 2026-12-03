import Foundation
import PersonaWire

/// Persisted acknowledgment state on one record from `GET /api/v1/assistant/notifications`.
nonisolated struct AssistantNotificationAck: Codable, Equatable, Sendable {
    var state: String
    var at: String?

    var isHandled: Bool { state == "handled" }

    init(state: String = "unhandled", at: String? = nil) {
        self.state = state
        self.at = at
    }
}

/// One record returned by `GET /api/v1/assistant/notifications` (`notify_user` alert or `routine_push`).
nonisolated struct AssistantNotification: Codable, Equatable, Sendable, Identifiable {
    var id: String
    var kind: String
    var source: String?
    var title: String
    var body: String?
    var at: String
    var machineID: String?
    var sessionID: String?
    var conversationTitle: String?
    var todoID: String?
    var taskID: String?
    var taskTitle: String?
    var runID: String?
    var runStatus: String?
    var space: String?
    var held: Bool?
    var heldReason: String?
    var ack: AssistantNotificationAck?

    var isHeld: Bool { held == true }
    var isHandled: Bool { ack?.isHandled == true }

    enum CodingKeys: String, CodingKey {
        case id, kind, source, title, body, at, space, held, ack
        case machineID = "machine_id"
        case sessionID = "session_id"
        case conversationTitle = "conversation_title"
        case todoID = "todo_id"
        case taskID = "task_id"
        case taskTitle = "task_title"
        case runID = "run_id"
        case runStatus = "run_status"
        case heldReason = "held_reason"
    }

    init(id: String, kind: String = "notify_user", source: String? = nil, title: String = "", body: String? = nil,
         at: String = "", machineID: String? = nil, sessionID: String? = nil, conversationTitle: String? = nil,
         todoID: String? = nil, taskID: String? = nil, taskTitle: String? = nil, runID: String? = nil,
         runStatus: String? = nil, space: String? = nil, held: Bool? = nil, heldReason: String? = nil,
         ack: AssistantNotificationAck? = nil) {
        self.id = id
        self.kind = kind
        self.source = source
        self.title = title
        self.body = body
        self.at = at
        self.machineID = machineID
        self.sessionID = sessionID
        self.conversationTitle = conversationTitle
        self.todoID = todoID
        self.taskID = taskID
        self.taskTitle = taskTitle
        self.runID = runID
        self.runStatus = runStatus
        self.space = space
        self.held = held
        self.heldReason = heldReason
        self.ack = ack
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        kind = (try? c.decodeIfPresent(String.self, forKey: .kind)) ?? "notify_user"
        source = try? c.decodeIfPresent(String.self, forKey: .source)
        title = (try? c.decodeIfPresent(String.self, forKey: .title)) ?? ""
        body = try? c.decodeIfPresent(String.self, forKey: .body)
        at = (try? c.decodeIfPresent(String.self, forKey: .at)) ?? ""
        machineID = try? c.decodeIfPresent(String.self, forKey: .machineID)
        sessionID = try? c.decodeIfPresent(String.self, forKey: .sessionID)
        conversationTitle = try? c.decodeIfPresent(String.self, forKey: .conversationTitle)
        todoID = try? c.decodeIfPresent(String.self, forKey: .todoID)
        taskID = try? c.decodeIfPresent(String.self, forKey: .taskID)
        taskTitle = try? c.decodeIfPresent(String.self, forKey: .taskTitle)
        runID = try? c.decodeIfPresent(String.self, forKey: .runID)
        runStatus = try? c.decodeIfPresent(String.self, forKey: .runStatus)
        space = try? c.decodeIfPresent(String.self, forKey: .space)
        held = try? c.decodeIfPresent(Bool.self, forKey: .held)
        heldReason = try? c.decodeIfPresent(String.self, forKey: .heldReason)
        ack = try? c.decodeIfPresent(AssistantNotificationAck.self, forKey: .ack)
    }
}

/// Answer of `GET /api/v1/assistant/notifications`. Malformed records are skipped without hiding valid siblings.
nonisolated struct AssistantNotificationsResponse: Decodable, Sendable {
    var notifications: [AssistantNotification]

    enum CodingKeys: String, CodingKey { case notifications }

    init(notifications: [AssistantNotification] = []) {
        self.notifications = notifications
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        notifications = ((try? c.decodeIfPresent([Lossy<AssistantNotification>].self, forKey: .notifications)) ?? nil)?
            .compactMap(\.value) ?? []
    }
}

nonisolated struct AssistantNotificationAckRequest: Encodable, Sendable {
    var state: String
}

nonisolated struct AssistantNotificationAckResponse: Decodable, Sendable {
    var notification: AssistantNotification?
}

/// Plain-language reason a held notification stayed silent. Maps wire `held_reason` values without exposing internal terms.
nonisolated enum AssistantNotificationHeldReason: Equatable, Hashable, Sendable, CaseIterable {
    case notOwnerAction
    case quoteUnverified
    case quoteUsed
    case briefing
    case silent
    case dedup12h
    case fragmentBatch
    case immersive
    case quiet
    case deepDeferred
    case generic

    /// Resolves a server `held` / `held_reason` pair. Non-held notifications return `nil`.
    static func resolve(held: Bool, reason: String?) -> AssistantNotificationHeldReason? {
        guard held else { return nil }
        switch reason?.trimmingCharacters(in: .whitespacesAndNewlines) {
        case "decision_gate_not_owner_action": return .notOwnerAction
        case "decision_gate_quote_unverified": return .quoteUnverified
        case "decision_gate_quote_used": return .quoteUsed
        case "ln_p1_held": return .briefing
        case "ln_p2_silent": return .silent
        case "ln_dedup_12h": return .dedup12h
        case "attn_fragment_batch": return .fragmentBatch
        case "attn_immersive_held": return .immersive
        case "attn_quiet_held": return .quiet
        case "attn_deep_deferred": return .deepDeferred
        default: return .generic
        }
    }

    var localizedResource: LocalizedStringResource {
        switch self {
        case .notOwnerAction:
            "No action needed from you, so it didn't ring [Notifications]"
        case .quoteUnverified:
            "Couldn't verify your one-time reminder request, so it didn't ring [Notifications]"
        case .quoteUsed:
            "Your one-time reminder was already used, so it didn't ring [Notifications]"
        case .briefing:
            "Held for your briefing, so it didn't ring [Notifications]"
        case .silent:
            "Kept silent [Notifications]"
        case .dedup12h:
            "A similar alert already rang in the last 12 hours [Notifications]"
        case .fragmentBatch:
            "Batched for later during short breaks [Notifications]"
        case .immersive:
            "Held while you're focused on something else [Notifications]"
        case .quiet:
            "Held for later during quiet mode [Notifications]"
        case .deepDeferred:
            "Deferred until you have time to focus [Notifications]"
        case .generic:
            "Didn't ring [Notifications]"
        }
    }
}

nonisolated enum AssistantNotificationDestination: Equatable, Sendable {
    case conversation(machineID: String, sessionID: String)
    case todo(String)
}

nonisolated enum AssistantNotificationsFilter: String, CaseIterable, Identifiable, Sendable {
    case unhandled, handled, all

    var id: String { rawValue }
}

/// Pre-derived row data so SwiftUI views render without sorting, filtering, or date parsing in `body`.
nonisolated struct AssistantNotificationEntry: Identifiable, Equatable, Sendable {
    var id: String
    var record: AssistantNotification
    var date: Date?
    var title: String
    var summary: String?
    var sourceLabel: String?
    var isHandled: Bool
    var isRoutine: Bool
    var heldReason: AssistantNotificationHeldReason?
    var destination: AssistantNotificationDestination?
}

nonisolated enum AssistantNotificationsLogic {
    private static func trimmed(_ value: String?) -> String? {
        guard let value else { return nil }
        let clean = value.trimmingCharacters(in: .whitespacesAndNewlines)
        return clean.isEmpty ? nil : clean
    }

    static func destination(for record: AssistantNotification, defaultMachineID: String? = nil) -> AssistantNotificationDestination? {
        if let sessionID = trimmed(record.sessionID),
           let machineID = trimmed(record.machineID) ?? trimmed(defaultMachineID) {
            return .conversation(machineID: machineID, sessionID: sessionID)
        }
        if let todoID = trimmed(record.todoID) {
            return .todo(todoID)
        }
        return nil
    }

    static func entries(from records: [AssistantNotification], defaultMachineID: String? = nil) -> [AssistantNotificationEntry] {
        var seen: Set<String> = []
        var out: [AssistantNotificationEntry] = []
        out.reserveCapacity(records.count)
        for rec in records {
            let id = rec.id.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !id.isEmpty, seen.insert(id).inserted else { continue }
            let title = trimmed(rec.title) ?? trimmed(rec.taskTitle) ?? trimmed(rec.conversationTitle) ?? ""
            let summary = trimmed(rec.body)
            let sourceLabel = trimmed(rec.conversationTitle) ?? trimmed(rec.taskTitle)
            out.append(AssistantNotificationEntry(
                id: id,
                record: rec,
                date: JSON.parseDate(rec.at),
                title: title,
                summary: summary,
                sourceLabel: sourceLabel,
                isHandled: rec.isHandled,
                isRoutine: rec.kind == "routine_push",
                heldReason: AssistantNotificationHeldReason.resolve(held: rec.isHeld, reason: rec.heldReason),
                destination: destination(for: rec, defaultMachineID: defaultMachineID)
            ))
        }
        out.sort { a, b in
            let ta = a.date ?? .distantPast
            let tb = b.date ?? .distantPast
            if ta != tb { return ta > tb }
            return a.id > b.id
        }
        return out
    }

    static func filter(_ entries: [AssistantNotificationEntry], by filter: AssistantNotificationsFilter) -> [AssistantNotificationEntry] {
        switch filter {
        case .unhandled: entries.filter { !$0.isHandled }
        case .handled: entries.filter(\.isHandled)
        case .all: entries
        }
    }
}

extension APIClient {
    private static let notificationIDAllowed = CharacterSet.alphanumerics.union(CharacterSet(charactersIn: "-._~"))

    func assistantNotifications(limit: Int = 150) async throws -> AssistantNotificationsResponse {
        try await getDecodedOffMain("/api/v1/assistant/notifications", query: ["limit": "\(limit)"])
    }

    func ackAssistantNotification(_ id: String, state: String = "handled") async throws -> AssistantNotificationAckResponse {
        let escaped = id.addingPercentEncoding(withAllowedCharacters: Self.notificationIDAllowed) ?? id
        let data = try await request("POST", "/api/v1/assistant/notifications/\(escaped)/ack",
                                     body: AssistantNotificationAckRequest(state: state))
        return try JSON.decoder.decode(AssistantNotificationAckResponse.self, from: data)
    }
}
