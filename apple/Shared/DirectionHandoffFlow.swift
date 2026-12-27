#if os(iOS)
import Foundation
import Observation
import PersonaWire

/// A draft is presentation state. Only the result of the manager's POST
/// establishes that the direction moved.
@MainActor @Observable
final class DirectionHandoffFlow: Identifiable {
    nonisolated struct Draft: Equatable, Sendable {
        enum Destination: String, Sendable { case fresh, existing }
        var destination: Destination = .fresh
        var target: DirectionHandoffChoice?
        var carryContext = true
        var archiveSource = true
        var prompt = ""

        var firstMessage: String? {
            guard destination == .fresh else { return nil }
            let text = prompt.trimmingCharacters(in: .whitespacesAndNewlines)
            return text.isEmpty ? nil : text
        }

        var canConfirm: Bool {
            switch destination {
            case .fresh: prompt.utf8.count <= 1 << 20
            case .existing: target != nil
            }
        }

        func request() throws -> DirectionHandoffRequest {
            guard canConfirm else { throw DirectionHandoffFailure.invalid }
            var request = DirectionHandoffRequest(
                carry: carryContext ? DirectionHandoffCarry.summary : DirectionHandoffCarry.none,
                oldConversation: archiveSource ? .archive : .keep
            )
            switch destination {
            case .fresh:
                request.prompt = firstMessage
            case .existing:
                guard let key = target?.key, !key.sessionID.isEmpty else { throw DirectionHandoffFailure.invalid }
                request.targetConversationId = ConversationID(key.sessionID)
            }
            return request
        }
    }

    enum Phase: Equatable {
        case editing
        case confirming(Draft)
        case submitting
        case checking
        case uncertain
        case movedElsewhere
        case received
        case unavailable
    }

    enum DestinationList: Equatable {
        case idle, loading, failed
        case loaded([DirectionHandoffChoice])
    }

    let scope: DirectionHandoffScope
    let title: String
    var draft = Draft()
    var query = "" {
        didSet { filterDestinations() }
    }
    private(set) var phase: Phase = .editing
    private(set) var destinations: DestinationList = .idle {
        didSet { filterDestinations() }
    }
    private(set) var visibleDestinations: [DirectionHandoffChoice] = []
    private(set) var failure: DirectionHandoffFailure?
    private(set) var receipt: DirectionHandoffResponse?
    private(set) var confirmedTarget: SessionKey?
    @ObservationIgnored private var generation = 0

    init(scope: DirectionHandoffScope, title: String) {
        self.scope = scope
        self.title = title
    }

    var isBusy: Bool { phase == .submitting || phase == .checking }

    var canReview: Bool {
        guard phase == .editing, draft.canConfirm else { return false }
        if draft.destination == .fresh { return true }
        guard let target = draft.target, case let .loaded(candidates) = destinations else { return false }
        return candidates.contains(target) && target.key.group == scope.source.group &&
            target.key.sessionID != scope.source.sessionID
    }

    private func filterDestinations() {
        guard case let .loaded(items) = destinations else {
            visibleDestinations = []
            return
        }
        let filter = query.trimmingCharacters(in: .whitespacesAndNewlines)
        visibleDestinations = filter.isEmpty ? items : items.filter { $0.title.localizedStandardContains(filter) }
    }

    /// Preload only after the owner asks to choose an existing conversation.
    /// Ignore a late response after navigating back or refreshing the list.
    func loadDestinations(api: APIClient, current: () -> Bool) async {
        guard phase == .editing, draft.destination == .existing, current() else { return }
        generation &+= 1
        let turn = generation
        destinations = .loading
        failure = nil
        do {
            let list = try await api.directionHandoffList(for: scope)
            guard current(), turn == generation, phase == .editing else { return }
            guard list.sourceActive else {
                phase = .unavailable
                return
            }
            if let chosen = draft.target, !list.choices.contains(chosen) { draft.target = nil }
            destinations = .loaded(list.choices)
        } catch {
            guard current(), turn == generation, phase == .editing else { return }
            destinations = Task.isCancelled ? .idle : .failed
        }
    }

    func review() {
        guard canReview else { return }
        generation &+= 1
        failure = nil
        phase = .confirming(draft)
    }

    func edit() {
        guard case let .confirming(approved) = phase else { return }
        draft = approved
        phase = .editing
    }

    /// Freeze the reviewed draft before suspension. A second tap, a late
    /// response or a refresh failure cannot enter the write path again.
    func submit(api: APIClient, current: () -> Bool) async {
        guard case let .confirming(approved) = phase else { return }
        guard current(), scope.matches(api) else {
            failure = .changedAssistant
            phase = .unavailable
            return
        }
        phase = .submitting
        do {
            let body = try approved.request()
            guard !Task.isCancelled else {
                phase = .confirming(approved)
                return
            }
            let result = try await api.handoffDirection(scope, body: body)
            // Keep the receipt even when the source just left the sidebar.
            // A reconnection needs only a fresh read, never another write.
            receipt = result
            phase = .received
        } catch {
            let reason = DirectionHandoffFailure.write(error)
            failure = reason
            switch reason {
            case .unknown: phase = .uncertain
            case .changedAssistant, .unavailable, .forbidden: phase = .unavailable
            case .busy, .conflict, .invalid, .loading:
                draft = approved
                phase = .editing
            }
        }
    }

    /// Refreshing cannot manufacture a receipt. If a reply was lost, the old
    /// direction disappearing is evidence of a change, not of its destination.
    func check(api: APIClient, current: () -> Bool) async {
        guard phase == .received || phase == .uncertain else { return }
        guard current(), scope.matches(api) else { return }
        phase = .checking
        failure = nil
        confirmedTarget = nil
        defer { if phase == .checking { phase = receipt == nil ? .uncertain : .received } }
        do {
            let state = try await scope.client(api).assistant()
            try Task.checkCancellation()
            guard current(), scope.owns(state.manager) else {
                failure = .changedAssistant
                return
            }
            guard let leaders = state.leaders else {
                failure = .loading
                return
            }
            guard let receipt else {
                if !leaders.contains(scope.source.sessionID) { phase = .movedElsewhere }
                return
            }
            let destination = receipt.newConversationId.rawValue
            guard leaders.contains(destination), !leaders.contains(scope.source.sessionID),
                  destination != state.main, !state.isBackgroundSupervisor(destination) else {
                failure = .loading
                return
            }
            let machine = receipt.machineId.rawValue
            guard state.conversations.contains(where: { row in
                row.sessionID == destination && (row.machineID.isEmpty ? state.machineID : row.machineID) == machine &&
                    scope.owns(row.manager) && row.assistant && !row.unlisted && row.guest != true &&
                    row.deleted != true && row.archived != true
            }) else {
                failure = .loading
                return
            }
            confirmedTarget = SessionKey(group: scope.source.group, machineID: machine, sessionID: destination)
        } catch {
            failure = .loading
        }
    }
}
#endif
