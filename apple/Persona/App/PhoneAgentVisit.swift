#if os(iOS)
import Foundation
import Observation
import PersonaWire

/// The Agents root of the iPhone trial. A list visit is not a write to the regular layout's
/// dev.openChat, and an Agent opened on a task's stack is not a choice on this root.
@MainActor @Observable final class PhoneAgentVisit {
    typealias Scope = PhoneChatResume.Scope

    /// A callback can outlive the tree, an owner switch, or a later open of exactly the same key.
    /// A launch request may precede the first binding, but never transfers between two owners.
    nonisolated struct Request: Equatable, Sendable {
        let serial: Int
        let owner: Scope?
        let group: String
        let account: String?

        @MainActor init(in model: AppModel, group: String) {
            serial = model.agentsNavigationRevision
            owner = model.phoneChatScope
            self.group = group
            account = model.phoneAccount(in: group)
        }

        @MainActor func ownsResponse(in model: AppModel) -> Bool {
            model.usesPhoneChats && (owner == nil || model.phoneChatScope == owner)
                && (account == nil || model.phoneAccount(in: group) == account)
        }

        @MainActor func current(in model: AppModel) -> Bool {
            serial == model.agentsNavigationRevision && ownsResponse(in: model)
        }

        /// Reading older pages can outlive both the stack open and the transcript's first appearance.
        /// A temporary cover does not change the selection or revision. A plain re-selection does.
        @MainActor func ownsEntry(_ key: SessionKey, in model: AppModel) -> Bool {
            current(in: model) && model.selectedTabNow == .chats && model.phoneChats.agents.selected == key
        }
    }

    /// A queued landing hasn't written a position yet. Only a visibility interruption can
    /// release it for another attempt. A different scroll generation means someone took over.
    struct FirstPosition {
        let request: Request
        var queued: UInt?

        func interrupted(generation: UInt, pane: SessionPane, for key: SessionKey, in model: AppModel) -> Self? {
            guard queued == generation, pane == .chat, request.ownsEntry(key, in: model) else { return nil }
            return Self(request: request)
        }
    }

    enum Target {
        case agent(SessionKey)
        case personal(PersonalAgentSession)
    }

    /// The navigation stack and the transcript accept a targeted open at different times. Keep
    /// ownership until both have accepted it. A new jump (even to the same item) has its own ID.
    enum Destination: Equatable {
        case message(UUID)
        case latestAnswer
    }

    struct Delivery: Equatable {
        let request: Request
        let key: SessionKey
        let destination: Destination
        var accepted = false
    }

    private(set) var delivery: Delivery?

    func reserve(_ request: Request, for key: SessionKey, in model: AppModel) {
        discardDelivery(in: model)
        guard model.usesPhoneAgentRoot else { return }
        if model.latestAnswerFor == key {
            delivery = Delivery(request: request, key: key, destination: .latestAnswer)
        } else if let jump = model.messageJump, jump.key == key, jump.item != nil {
            delivery = Delivery(request: request, key: key, destination: .message(jump.id))
        }
    }

    /// A pushed chat can have the same key as the retained Agents root. The root must not take a
    /// card from that stack, nor can a pushed chat take a link reserved for root navigation.
    func canTakeInline(_ destination: Destination, for key: SessionKey, root: Bool, visible: Bool, in model: AppModel) -> Bool {
        if model.usesPhoneAgentRoot, delivery?.key == key, delivery?.destination == destination { return false }
        guard root else { return true }
        return visible && model.usesPhoneAgentRoot && selected == key && model.selectedTabNow == .chats && model.tabRouter?.isCoveringTab != true
    }

    func discardDelivery(in model: AppModel) {
        guard let delivery else { return }
        self.delivery = nil
        switch delivery.destination {
        case .message(let id):
            if model.messageJump?.id == id, model.messageJump?.item != nil { model.messageJump = nil }
        case .latestAnswer:
            if model.latestAnswerFor == delivery.key { model.latestAnswerFor = nil }
        }
    }

    enum Landing: Equatable {
        case showChat, latestAnswer, message(MessageJump)
    }

    /// A workspace can replace the entire transcript. Let the pane change cancel its old scroll
    /// work first, then take the target once from the chat. No new request means no pane change.
    func takeLanding(for key: SessionKey, pane: SessionPane, in model: AppModel) -> Landing? {
        guard let delivery, delivery.accepted, delivery.key == key, selected == key,
              model.selectedTabNow == .chats, model.tabRouter?.isCoveringTab != true,
              delivery.request.current(in: model) else { return nil }
        let landing: Landing
        switch delivery.destination {
        case .message(let id):
            guard let jump = model.messageJump, jump.id == id, jump.item != nil else { return nil }
            landing = .message(jump)
        case .latestAnswer:
            guard model.latestAnswerFor == key else { return nil }
            landing = .latestAnswer
        }
        guard pane == .chat else { return .showChat }
        discardDelivery(in: model)
        return landing
    }

    /// Consume once, only from the front stack. A stale completion must not clear a newer event.
    func take(_ request: Request, in model: AppModel) -> Target? {
        guard request.serial == model.agentsNavigationRevision, model.phoneAgentRequest == request,
              model.openChat != nil || model.openPersonalAgent != nil else { return nil }
        guard request.ownsResponse(in: model), model.selectedTabNow == .chats,
              model.tabRouter?.isCoveringTab != true else {
            model.leavePhoneAgentRequest()
            return nil
        }
        if let key = model.openChat {
            open(key, in: model)
            model.openChat = nil
            if delivery?.request == request { delivery?.accepted = true }
            return .agent(key)
        }
        if let bot = model.openPersonalAgent {
            showList()
            model.openPersonalAgent = nil
            return .personal(bot)
        }
        return nil
    }

    nonisolated struct Place: Equatable, Sendable {
        let key: SessionKey
        let space: String
        let workspace: String

        init(_ session: Session) {
            key = session.key
            space = session.spaceID ?? ""
            workspace = session.workspaceID ?? ""
        }

        init?(saved: [String]?, group: String) {
            guard let saved, saved.count == 3, let key = SessionKey(path: saved[0]),
                  key.group == group, !key.isPane else { return nil }
            self.key = key
            space = saved[1]
            workspace = saved[2]
        }

        var saved: [String] { [key.path, space, workspace] }
    }

    private let defaults: UserDefaults
    @ObservationIgnored private(set) var scope: Scope?
    @ObservationIgnored private(set) var saved: Place?
    @ObservationIgnored private var restoring = false
    // The detail fetch may be shared. Invalidate only this intent, never the reader owned by AppModel.
    @ObservationIgnored private(set) var pending: Int?
    /// Unobserved mirror of `selected` for `AppModel.protectedSessionKeys()` so cell eviction never subscribes
    /// row views to `phoneChats.agents.selected` (P5).
    @ObservationIgnored private(set) var selectedNow: SessionKey?
    private(set) var selected: SessionKey? {
        didSet { selectedNow = selected }
    }
    private(set) var pairingReset = 0

    init(defaults: UserDefaults) { self.defaults = defaults }

    func bind(_ owner: Scope?) {
        guard owner != scope else { return }
        showList()
        scope = owner
        saved = owner.flatMap { Place(saved: defaults.stringArray(forKey: $0.agentKey), group: $0.group) }
    }

    func cancelRestore() {
        pending = nil
    }

    func showList() {
        cancelRestore()
        selected = nil
        restoring = false
    }

    private func accepts(_ row: Session, in model: AppModel) -> Bool {
        guard let scope, row.group == scope.group, !row.assistant, !row.inSpace, !row.unlisted,
              !row.key.isPane, row.deleted != true, row.archived != true, row.hiddenInAgents != true,
              row.hiddenByDirectory != true, !model.isDeletedConversation(row.key),
              model.assistantScope.has(row.manager, group: row.group) else { return false }
        return model.sideParent(of: row.key) == nil && model.localChildHome(row.key) == nil
    }

    /// Only a visit to Agents may resume. Never read a missing row's messages or mark it seen
    /// just because it was in a preference. A detail lookup can find it outside the current page.
    /// The caller can await the coalescing fetch, not its outcome. Only publication completes a visit.
    @discardableResult func enter(in model: AppModel) -> Task<Void, Never>? {
        guard model.usesPhoneChats, let owner = model.phoneChatScope, model.openChat == nil,
              model.openPersonalAgent == nil else { return nil }
        bind(owner)
        cancelRestore()
        guard let place = saved else { showList(); return nil }
        if model.latest(place.key) != nil {
            restore(place, in: model)
            return nil
        }
        showList()
        guard !model.isDeletedConversation(place.key) else { forget(place.key); return nil }
        pending = model.agentsNavigationRevision
        // A second request may join an in-flight read and return before the row. Reconciliation
        // runs on publication, not on return from this call. No polling or cancellation of shared IO.
        return Task { [weak self, weak model] in
            guard let self, let model, self.pending != nil, self.saved == place, self.scope == owner else { return }
            await model.refreshSessionDetail(place.key)
        }
    }

    private func restore(_ place: Place, in model: AppModel) {
        guard let row = model.latest(place.key) else { return } // A transport failure is not deletion.
        guard accepts(row, in: model), Place(row) == place else {
            forget(place.key)
            return
        }
        restoring = true
        selected = place.key
    }

    /// Explicit opens never wait for a list refresh. Do not adopt another assistant's deep link
    /// as this assistant's last Agent, or persist a key until a row establishes ownership.
    func open(_ key: SessionKey, in model: AppModel) {
        guard model.usesPhoneChats else { return }
        bind(model.phoneChatScope)
        cancelRestore()
        restoring = false
        selected = key
        reconcile(in: model)
    }

    func reconcile(in model: AppModel) {
        if let pending, let saved {
            guard pending == model.agentsNavigationRevision, model.selectedTabNow == .chats,
                  model.tabRouter?.isCoveringTab != true, model.openChat == nil, model.openPersonalAgent == nil,
                  model.usesPhoneChats, model.phoneChatScope == scope else { cancelRestore(); return }
            guard model.latest(saved.key) != nil else { return }
            cancelRestore()
            restore(saved, in: model)
            return
        }
        guard let key = selected, let scope, let row = model.latest(key),
              scope == model.phoneChatScope,
              model.phoneChats.scope == nil || scope == model.phoneChats.scope else { return }
        let place = Place(row)
        guard accepts(row, in: model), !restoring || place == saved else {
            if restoring { forget(key) }
            return
        }
        guard saved != place else { return }
        saved = place
        defaults.set(place.saved, forKey: scope.agentKey)
    }

    func invalidateRestoration(of key: SessionKey) {
        guard key == saved?.key else { return }
        if restoring || pending != nil { forget(key) }
    }

    /// Only a complete landing for this owner can evict a previously listed selection. A first
    /// visit with no row is still waiting for exact detail, not an empty or filtered window.
    func landedCompleteList(group: String, manager: String?, in model: AppModel) {
        guard restoring, let key = selected, key == saved?.key, key.group == group, model.latest(key) == nil,
              manager?.isEmpty != false || manager == scope?.assistant else { return }
        forget(key)
    }

    func pairingChanged(in group: String, model: AppModel) {
        if let delivery, delivery.key.group == group || delivery.request.group == group || delivery.request.owner?.group == group {
            discardDelivery(in: model)
        }
        if scope?.group == group { cancelRestore() }
        if selected?.group == group { showList() }
        if model.usesPhoneChats { pairingReset &+= 1 }
    }

    func forget(_ key: SessionKey) {
        if key == saved?.key, let scope {
            cancelRestore()
            saved = nil
            defaults.removeObject(forKey: scope.agentKey)
        }
        if selected == key { showList() }
    }
}

extension PhoneChatResume.Scope {
    var agentKey: String { "phoneChats.agent." + suffix }
}
#endif
