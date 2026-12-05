import Foundation
import PersonaWire

nonisolated struct ChatQuestionReadRoute: Equatable {
    let key: SessionKey
    let hub: UUID?
    let isActive: Bool
}

nonisolated struct ChatQuestionReadTarget: Hashable, Sendable {
    let id: QuestionReadID
    let answeredAt: Date?

    init?(inputID: String, answeredAt: Date?) {
        let entry = inputID.prefix { $0 != "#" }
        guard let id = QuestionReadID(String(entry)) else { return nil }
        self.id = id
        self.answeredAt = answeredAt
    }
}

#if os(iOS)
extension ChatLine {
    var questionReadPart: ChatQuestionReadLayout.Part? {
        guard let questionRead else { return nil }
        switch content {
        case .row(.assistant):
            return .init(target: questionRead, firstID: id, lastID: id)
        case .answerPart(let item, _, _, let count):
            return .init(target: questionRead, firstID: item.id, lastID: Self.answerPartID(item.id, index: count - 1))
        default:
            return nil
        }
    }
}
#endif

/// One reporter for a paired Hub group. A page's opening has its own token even when the session is reopened.
@MainActor final class ChatQuestionReads {
    typealias Conversation = QuestionReadsReporter.Conversation
    let id = UUID()
    private var api: (@MainActor @Sendable () -> APIClient?)?
    private var current: Conversation?
    private var active = false
    private var reported: Set<QuestionReadID> = []
    private var tail: Task<Void, Never>?

    private(set) lazy var reporter = QuestionReadsReporter(client: QuestionReadsClient { [weak self] request in
        guard let client = await self?.client() else { throw CancellationError() }
        do {
            return try await client.request(request.method.rawValue, request.percentEncodedPath, body: request.body)
        } catch let error as APIError {
            throw QuestionReadsClient.HTTPFailure(status: error.status)
        }
    })

    init(api: @escaping @MainActor @Sendable () -> APIClient?) {
        self.api = api
    }

    private var isPaired: Bool { api != nil }

    private func client() -> APIClient? {
        guard var client = api?() else { return nil }
        if let route = client.requestRoute {
            client.requestRoute = { [weak self] in
                // A route lookup started on the old pairing may finish after the hub has been replaced.
                let config = try await route()
                guard await self?.isPaired == true else { throw CancellationError() }
                return config
            }
        }
        return client
    }

    func open(_ key: SessionKey, isActive: Bool) -> Conversation {
        let conversation = Conversation(session: AgentRef(machine: MachineID(key.machineID), session: SessionID(key.sessionID)))
        if let current { close(current) }
        current = conversation
        active = isActive
        reported.removeAll(keepingCapacity: true)
        enqueue { await $0.open(conversation, isActive: isActive) }
        return conversation
    }

    func setActive(_ active: Bool, for conversation: Conversation) {
        guard current == conversation, active != self.active else { return }
        self.active = active
        enqueue { await $0.setActive(active, for: conversation) }
    }

    func close(_ conversation: Conversation) {
        guard current == conversation else { return }
        current = nil
        active = false
        enqueue { await $0.close(conversation) }
    }

    func retire() {
        api = nil
        if let current { close(current) }
    }

    func needsObservation(_ target: ChatQuestionReadTarget, in conversation: Conversation) -> Bool {
        current == conversation && active && !reported.contains(target.id)
    }

    func jump(_ target: ChatQuestionReadTarget, in conversation: Conversation) {
        guard needsObservation(target, in: conversation),
              QuestionReadVisibility.countsAsRead(.jump, isActive: active) else { return }
        mark([target], in: conversation)
    }

    func mark(_ targets: [ChatQuestionReadTarget], in conversation: Conversation) {
        guard current == conversation, active else { return }
        let new = targets.filter { reported.insert($0.id).inserted }
        guard !new.isEmpty else { return }
        enqueue { reporter in
            let snapshot = await reporter.snapshot(for: conversation.session)
            let ids = new.compactMap { target -> QuestionReadID? in
                if let answeredAt = target.answeredAt, let since = snapshot?.since, answeredAt < since { return nil }
                return target.id
            }
            await reporter.markRead(ids, in: conversation)
        }
    }

    // Capture both the actor and opening in event order, even when SwiftUI calls back several times in one turn.
    private func enqueue(_ work: @escaping @Sendable (QuestionReadsReporter) async -> Void) {
        let previous = tail, reporter = reporter
        tail = Task {
            await previous?.value
            await work(reporter)
        }
    }

    func drain() async { await tail?.value }
}

/// Non-observable state of the transcript's page. Tab visibility and scene activity have separate lifetimes.
@MainActor final class ChatQuestionReadDisplay {
    typealias Opening = (ChatQuestionReads, ChatQuestionReads.Conversation)

    private var shown = false
    private var hub: ChatQuestionReads?
    private var key: SessionKey?
    private var conversation: ChatQuestionReads.Conversation?

    func update(shown: Bool? = nil, key: SessionKey, hub: ChatQuestionReads?, isActive: Bool) {
        if let shown { self.shown = shown }
        let hub = self.shown ? hub : nil
        if self.hub !== hub || self.key != key {
            if let conversation { self.hub?.close(conversation) }
            self.hub = hub
            self.key = key
            conversation = hub?.open(key, isActive: isActive)
        } else if let conversation {
            hub?.setActive(isActive, for: conversation)
        }
    }

    func opening(for key: SessionKey) -> Opening? {
        guard self.key == key, let hub, let conversation else { return nil }
        return (hub, conversation)
    }
}

/// Reuses the list's content-space row placements. Only drawn targets are considered in a scroll observation.
@MainActor final class ChatQuestionReadLayout {
    nonisolated struct Part: Hashable, Sendable {
        let target: ChatQuestionReadTarget
        let firstID: String
        let lastID: String
    }

    nonisolated struct Placement: Equatable, Sendable {
        let top: CGFloat
        let bottom: CGFloat
        let part: Part?

        init(_ frame: CGRect, part: Part?) {
            top = frame.minY
            bottom = part == nil ? frame.minY : frame.maxY
            self.part = part
        }
    }

    private var placements: [String: Placement] = [:]
    private var scheduled: ChatQuestionReads.Conversation?

    func place(_ placement: Placement, at id: String) {
        placements[id] = placement.part == nil ? nil : placement
    }

    func observe(
        _ drawn: [String], hub: ChatQuestionReads, in conversation: ChatQuestionReads.Conversation,
        latest: @escaping @MainActor () -> (drawn: [String], viewport: CGRect)?
    ) {
        guard scheduled != conversation, drawn.contains(where: { id in
            guard let part = placements[id]?.part else { return false }
            return hub.needsObservation(part.target, in: conversation)
        }) else { return }
        scheduled = conversation
        Task { [weak self] in
            guard let self, scheduled == conversation else { return }
            scheduled = nil
            guard let (drawn, viewport) = latest() else { return }
            hub.mark(qualified(drawn, viewport: viewport) { hub.needsObservation($0, in: conversation) }, in: conversation)
        }
    }

    func qualified(
        _ drawn: [String], viewport: CGRect, including: (ChatQuestionReadTarget) -> Bool = { _ in true }
    ) -> [ChatQuestionReadTarget] {
        guard viewport.height > 0 else { return [] }
        var spans: [Part: (top: CGFloat, bottom: CGFloat)] = [:]
        for id in drawn {
            guard let placement = placements[id], let part = placement.part, including(part.target) else { continue }
            let prior = spans[part]
            spans[part] = (min(prior?.top ?? placement.top, placement.top),
                           max(prior?.bottom ?? placement.bottom, placement.bottom))
        }
        let visible = QuestionReadVisibility.Bounds(top: viewport.minY, bottom: viewport.maxY)
        return spans.compactMap { part, drawnSpan in
            // The stack is inverted: the last part is at the low end of the content coordinate space.
            let first = placements[part.firstID].flatMap { $0.part == part ? $0 : nil }
            let last = placements[part.lastID].flatMap { $0.part == part ? $0 : nil }
            if first == nil || last == nil {
                // A lazy endpoint need not exist yet. The measured span can only prove a read once it covers
                // half the viewport, the strictest threshold that the full answer could have.
                let shown = min(drawnSpan.bottom, viewport.maxY) - max(drawnSpan.top, viewport.minY)
                guard shown >= viewport.height * 0.5 else { return nil }
            }
            let answer = QuestionReadVisibility.Bounds(top: min(last?.top ?? drawnSpan.top, drawnSpan.top),
                                                       bottom: max(first?.bottom ?? drawnSpan.bottom, drawnSpan.bottom))
            return QuestionReadVisibility.countsAsRead(.visible(answer: answer, viewport: visible), isActive: true) ? part.target : nil
        }
    }
}
