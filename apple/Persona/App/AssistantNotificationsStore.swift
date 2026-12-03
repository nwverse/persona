#if os(iOS)
import Foundation
import Observation
import PersonaWire

/// In-app assistant notifications backed by `GET /api/v1/assistant/notifications`, live `assistant_notifications`
/// WebSocket invalidations, and `POST /api/v1/assistant/notifications/{id}/ack`.
///
/// Pre-computes filtered lists and counts on every change (P4) and retains existing entries during reloads so the
/// unread badge never flickers between 0 and N.
@MainActor @Observable final class AssistantNotificationsStore {
    static let shared = AssistantNotificationsStore(deps: .live)

    enum LoadState: Equatable { case idle, loading, ready, unsupported, failed }

    private(set) var group: String?
    private(set) var state = LoadState.idle
    private(set) var entries: [AssistantNotificationEntry] = []
    private(set) var unhandledEntries: [AssistantNotificationEntry] = []
    private(set) var handledEntries: [AssistantNotificationEntry] = []
    private(set) var unhandledCount = 0
    private(set) var handledCount = 0
    private(set) var busyIDs: Set<String> = []
    private(set) var isRefreshing = false
    private(set) var errorMessage: String?

    @ObservationIgnored private let deps: AssistantDeps
    @ObservationIgnored private var records: [AssistantNotification] = []
    @ObservationIgnored private var manager: String?
    @ObservationIgnored private var defaultManager: String?
    @ObservationIgnored private var defaultMachineID: String?
    @ObservationIgnored private var authority: APIClient?
    @ObservationIgnored private(set) var scope = 0
    @ObservationIgnored private var readID = 0
    @ObservationIgnored private var inFlight = false
    @ObservationIgnored private var pendingReload = false

    init(deps: AssistantDeps) {
        self.deps = deps
    }

    @discardableResult
    func configure(group: String?, manager: String? = nil, defaultManager: String? = nil,
                   defaultMachineID: String? = nil, reset: Bool = false) -> Bool {
        let clientManager = Self.clientManager(manager: manager, defaultManager: defaultManager)
        let next = currentClient(manager: clientManager)
        let resolvedDefault = !reset
            && group == self.group
            && self.manager == nil
            && manager != nil
            && manager == defaultManager
        let sameAuthority = next?.sameSettingsScope(as: authority) ?? (authority == nil)
        let changed = reset || group != self.group || (!resolvedDefault && manager != self.manager) || !sameAuthority
        let machineChanged = defaultMachineID != self.defaultMachineID
        self.defaultMachineID = defaultMachineID
        if changed {
            scope += 1
            readID += 1
            inFlight = false
            pendingReload = false
            records = []
            busyIDs = []
            errorMessage = nil
            isRefreshing = false
            applyRecords([])
            state = .idle
        } else if machineChanged, !records.isEmpty {
            applyRecords(records)
        }
        self.group = group
        self.manager = manager
        self.defaultManager = defaultManager
        authority = next
        return changed
    }

    /// Refreshes when `assistant_notifications` arrives for the shown manager (or the default manager when omitted).
    func invalidate(manager: String?) {
        guard concerns(eventManager: manager) else { return }
        Task { await invalidateAndWait(manager: manager) }
    }

    func invalidateAndWait(manager: String?) async {
        guard concerns(eventManager: manager) else { return }
        if inFlight {
            pendingReload = true
            return
        }
        await load()
    }

    func refresh() {
        Task { await load() }
    }

    func load(limit: Int = 150) async {
        guard let api = scopedClient else { return }
        readID += 1
        let ticket = readID
        let owner = scope
        inFlight = true
        isRefreshing = true
        if entries.isEmpty && state == .idle { state = .loading }
        defer {
            if owner == scope, ticket == readID {
                inFlight = false
                isRefreshing = false
                if pendingReload {
                    pendingReload = false
                    Task { await self.load(limit: limit) }
                }
            }
        }
        do {
            let response = try await api.assistantNotifications(limit: limit)
            guard current(owner, api), ticket == readID else { return }
            records = response.notifications
            applyRecords(records)
            errorMessage = nil
            state = .ready
        } catch is CancellationError {
            return
        } catch {
            guard current(owner, api), ticket == readID else { return }
            if isUnsupportedHub(error) {
                records = []
                applyRecords([])
                errorMessage = nil
                state = .unsupported
            } else {
                errorMessage = error.localizedDescription
                if state != .ready { state = .failed }
            }
        }
    }

    func setAck(id: String, handled: Bool) async {
        guard let api = scopedClient, !busyIDs.contains(id) else { return }
        guard let index = records.firstIndex(where: { $0.id == id }) else { return }
        let owner = scope
        let previous = records[index]
        let nextState = handled ? "handled" : "unhandled"
        busyIDs.insert(id)
        var optimistic = previous
        optimistic.ack = AssistantNotificationAck(state: nextState, at: handled ? Date.now.formatted(.iso8601) : nil)
        records[index] = optimistic
        applyRecords(records)
        defer {
            if owner == scope { busyIDs.remove(id) }
        }
        do {
            let response = try await api.ackAssistantNotification(id, state: nextState)
            guard current(owner, api) else { return }
            if let updated = response.notification, let currentIndex = records.firstIndex(where: { $0.id == id }) {
                records[currentIndex] = updated
                applyRecords(records)
            }
        } catch {
            guard current(owner, api) else { return }
            if let currentIndex = records.firstIndex(where: { $0.id == id }) {
                records[currentIndex] = previous
                applyRecords(records)
            }
            deps.toast(Toast(String(localized: "Couldn't update notification. [Notifications]"), style: .error))
        }
    }

    func entries(for filter: AssistantNotificationsFilter) -> [AssistantNotificationEntry] {
        switch filter {
        case .unhandled: unhandledEntries
        case .handled: handledEntries
        case .all: entries
        }
    }

    private func concerns(eventManager: String?) -> Bool {
        let shown = manager ?? defaultManager
        let target = eventManager ?? defaultManager
        return shown == target
    }

    private static func clientManager(manager: String?, defaultManager: String?) -> String? {
        guard let manager, !manager.isEmpty else { return nil }
        return manager == defaultManager ? nil : manager
    }

    private var scopedClient: APIClient? {
        let target = Self.clientManager(manager: manager, defaultManager: defaultManager)
        guard let current = currentClient(manager: target), current.sameSettingsScope(as: authority) else { return nil }
        return current
    }

    private func currentClient(manager: String?) -> APIClient? {
        guard let api = deps.api() else { return nil }
        return manager.map { api.manager($0) } ?? api
    }

    private func current(_ owner: Int, _ client: APIClient) -> Bool {
        let target = Self.clientManager(manager: manager, defaultManager: defaultManager)
        return owner == scope && client.sameSettingsScope(as: currentClient(manager: target))
    }

    private func isUnsupportedHub(_ error: Error) -> Bool {
        guard let apiError = error as? APIError else { return false }
        return apiError.status == 404 || apiError.status == 405
    }

    private func applyRecords(_ list: [AssistantNotification]) {
        let built = AssistantNotificationsLogic.entries(from: list, defaultMachineID: defaultMachineID)
        let unhandled = built.filter { !$0.isHandled }
        let handled = built.filter(\.isHandled)
        if entries != built { entries = built }
        if unhandledEntries != unhandled { unhandledEntries = unhandled }
        if handledEntries != handled { handledEntries = handled }
        if unhandledCount != unhandled.count { unhandledCount = unhandled.count }
        if handledCount != handled.count { handledCount = handled.count }
    }
}

extension AppModel {
    func refreshAssistantNotifications(reset: Bool = false, force: Bool = true) {
        let store = AssistantNotificationsStore.shared
        guard let hub, !hub.isDemo else {
            store.configure(group: nil, reset: true)
            return
        }
        let roster = rosterAsked ? managerRoster : nil
        let ownerManager = roster?.owner(assistantManagerID) ?? assistantManagerID
        let machineID = assistantMachineID(nil)
        let changed = store.configure(
            group: hub.group,
            manager: ownerManager,
            defaultManager: roster?.defaultID,
            defaultMachineID: machineID.isEmpty ? nil : machineID,
            reset: reset
        )
        if changed || force { store.refresh() }
    }
}
#endif
