#if os(iOS)
import Foundation
import PersonaWire

/// Pin reads, the one write and result navigation to the same assistant.
/// Neither the credential nor the selected chats are written to preferences.
nonisolated struct DirectionHandoffScope: Equatable, Sendable {
    let source: SessionKey
    let manager: String?
    let owner: String?
    let config: ServerConfig

    init(source: SessionKey, manager: String?, owner: String?, config: ServerConfig) {
        self.source = source
        self.manager = manager?.isEmpty == false ? manager : nil
        self.owner = owner?.isEmpty == false ? owner : self.manager
        self.config = config
    }

    func matches(_ api: APIClient) -> Bool {
        api.group == source.group && api.config == config && (api.managerID ?? api.shownManager) == manager
    }

    /// An unstamped row in a selected manager's response belongs to that
    /// response. A different explicit stamp must never be reinterpreted.
    func owns(_ stamp: String?) -> Bool {
        guard let stamp, !stamp.isEmpty else { return true }
        return stamp == owner
    }

    func client(_ api: APIClient) throws -> APIClient {
        guard matches(api) else { throw DirectionHandoffFailure.changedAssistant }
        return api.manager(owner)
    }
}

nonisolated struct DirectionHandoffChoice: Identifiable, Hashable, Sendable {
    let key: SessionKey
    let title: String
    var id: SessionKey { key }
}

/// Suggestions are scoped to the selected assistant's live conversation list.
/// The manager still validates both ends of a handoff at the point of writing.
nonisolated struct DirectionHandoffList: Sendable {
    let sourceActive: Bool
    let choices: [DirectionHandoffChoice]

    init(state: APIClient.AssistantState, scope: DirectionHandoffScope) throws {
        guard scope.owns(state.manager) else { throw DirectionHandoffFailure.changedAssistant }
        let leaders = Set(state.leaders ?? [])
        let current = scope.source.sessionID
        sourceActive = leaders.contains(current) && current != state.main && !state.isBackgroundSupervisor(current)
        var seen = Set<String>()
        var ambiguous = Set<String>()
        var suggestions = [DirectionHandoffChoice]()
        for session in state.conversations {
            let id = session.sessionID
            guard !id.isEmpty, id != current, id != state.main,
                  !state.isBackgroundSupervisor(id), !leaders.contains(id),
                  scope.owns(session.manager), session.assistant, !session.unlisted,
                  session.archived != true, session.deleted != true, session.guest != true,
                  session.isSubagent != true, session.agentIntroduced != true,
                  session.assistantSpace?.isEmpty != false,
                  !["aside", "subagent", "meeting", "weekly_review"].contains(session.origin ?? "") else { continue }
            // The write addresses a chat by ID only. Do not offer two
            // indistinguishable IDs on different computers.
            guard seen.insert(id).inserted else {
                ambiguous.insert(id)
                continue
            }
            let machine = session.machineID.isEmpty ? state.machineID : session.machineID
            guard !machine.isEmpty else { continue }
            let key = SessionKey(group: scope.source.group, machineID: machine, sessionID: id)
            let title = session.title.trimmingCharacters(in: .whitespacesAndNewlines)
            suggestions.append(DirectionHandoffChoice(key: key, title: title))
        }
        choices = suggestions.filter { !ambiguous.contains($0.key.sessionID) }
    }

}

nonisolated enum DirectionHandoffFailure: Error, Equatable, Sendable {
    case changedAssistant
    case unavailable
    case busy
    case conflict
    case forbidden
    case invalid
    case loading
    case unknown

    static func write(_ error: Error) -> Self {
        if let known = error as? Self { return known }
        guard let refusal = error as? APIError else { return .unknown }
        switch refusal.status {
        case 400, 422: return .invalid
        case 401, 403: return .forbidden
        case 404, 405: return .unavailable
        case 409: return refusal.code == "conversation_busy" ? .busy : .conflict
        default: return .unknown
        }
    }
}

extension APIClient {
    func directionHandoffList(for scope: DirectionHandoffScope) async throws -> DirectionHandoffList {
        let state = try await scope.client(self).assistant()
        try Task.checkCancellation()
        return try await Task.detached(priority: .userInitiated) {
            try DirectionHandoffList(state: state, scope: scope)
        }.value
    }

    /// The existing route has no idempotency key. A transport error, a
    /// redirect, a server failure or a malformed receipt must not resend it.
    func handoffDirection(_ scope: DirectionHandoffScope, body: DirectionHandoffRequest) async throws -> DirectionHandoffResponse {
        let source = scope.source.sessionID
        guard !source.isEmpty, source != ".", source != ".." else { throw DirectionHandoffFailure.invalid }
        let client = try scope.client(self)
        guard try JSON.encoder.encode(body).count <= 1 << 20 else { throw DirectionHandoffFailure.invalid }
        let path = "/api/v1/assistant/directions/\(Self.directionPathSegment(source))/handoff"
        let bytes = try await client.request("POST", path, body: body, timeout: 90,
                                             followRedirects: false, maxResponseBytes: 1 << 20)
        return try DirectionHandoffResponse.confirmed(
            from: bytes, source: ConversationID(source), target: body.targetConversationId
        )
    }
}
#endif
