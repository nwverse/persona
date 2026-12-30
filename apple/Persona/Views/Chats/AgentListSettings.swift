import SwiftUI

/// What the Agents list keeps (#28723): its grouping, its order and its filters, kept on this device (and the order on
/// the hub), read the same way by the list (`AgentsList`) and by what lists the Agents as the list does while it is not
/// on screen: Forward To (`AgentListSections`). The list adds what only it holds while it is open (`Live`): a quick
/// filter, a search, the rows a quick filter keeps.
@MainActor
enum AgentListSettings {
    nonisolated static let groupingKey = "dev.grouping"
    nonisolated static let sortKey = "dev.sort"
    nonisolated static let machineKey = "dev.machineFilter"
    nonisolated static let harnessKey = "dev.harnessFilter"
    nonisolated static let projectKey = "dev.projectFilter"
    nonisolated static let modelKey = "dev.modelFilter"
    nonisolated static let pinnedOnlyKey = "dev.pinnedOnly"
    nonisolated static let searchAsCodeKey = "dev.searchAsCode"
    nonisolated static let showEmptyWorkspacesKey = "dev.showEmptyWorkspaces"

    /// The phone directory can start with a valid saved filter, but picking or dropping a computer
    /// in the trial never edits the regular layout. An explicit All is distinct from no override.
    @MainActor @Observable final class Filters {
        private let savedMachine: StoredValue<String>
        private let savedHub: StoredValue<String>
        private var phoneMachine: String?
        private var phoneHub: String?
        private let retiredPick: StoredValue<String>

        init(store: UserDefaults) {
            savedMachine = StoredValue(wrappedValue: "", machineKey, store: store)
            savedHub = StoredValue(wrappedValue: "", HubFilter.key, store: store)
            retiredPick = StoredValue(wrappedValue: "", "phoneChats.retiredMachine", store: store)
        }

        func hub(_ model: AppModel, phone: Bool) -> String {
            let pick = phone && model.usesPhoneChats ? phoneHub ?? savedHub.wrappedValue : savedHub.wrappedValue
            return HubFilter.shown(pick, current: model.hub?.group)
        }

        func machine(_ model: AppModel, phone: Bool) -> String {
            guard phone, model.usesPhoneChats else { return savedMachine.wrappedValue }
            let path = phoneMachine ?? inheritedMachine
            // Only narrow to a choice the menu can offer. A partial snapshot can omit a whole
            // group. Suspend the filter without erasing the pick; being offline is not removal.
            guard !path.isEmpty, let choice = model.machineChoices.first(where: { $0.id == path }),
                  HubFilter.matches(hub(model, phone: true), choice.group),
                  model.assistantScope.has(choice.manager, group: choice.group) else { return "" }
            return path
        }

        func selection(_ model: AppModel, phone: Bool) -> Binding<String> {
            guard phone else { return savedMachine.projectedValue }
            return Binding(get: { self.machine(model, phone: true) }, set: { self.phoneMachine = $0 })
        }

        func chooseHub(_ pick: String, phone: Bool) {
            if phone { phoneHub = pick; phoneMachine = "" }
            else { savedHub.wrappedValue = pick; savedMachine.wrappedValue = "" }
        }

        private var inheritedMachine: String {
            savedMachine.wrappedValue == retiredPick.wrappedValue ? "" : savedMachine.wrappedValue
        }

        /// An explicit phone pick and the regular pick it shadows can belong to different hubs.
        /// Leave the regular preference untouched, but do not inherit it after that pairing goes.
        func forgetMachine(in group: String) {
            let saved = savedMachine.wrappedValue
            if !saved.isEmpty, MachineRef(path: saved).group == group { retiredPick.wrappedValue = saved }
            if let phoneMachine, !phoneMachine.isEmpty, MachineRef(path: phoneMachine).group == group {
                self.phoneMachine = ""
            }
        }

        func leavePhone() {
            phoneMachine = nil
            phoneHub = nil
        }
    }

    /// What the open list holds on top of what it keeps; none of it: the list as it is kept.
    struct Live: Equatable {
        /// The native Agent console (#17129): by machine, its terminal agents.
        var console = false
        /// Present for the trial directory, including Highlights and non-default groupings.
        var phoneGrouping: DevGrouping?
        var phoneSections = false
        var quick = AgentFilter.all
        var query = ""
        var scope = AgentSearchScope.all
        var kept = Set<SessionKey>()
        var includeHidden = false
        var revealAgentIntroducedUnread = false
        /// Whether the Bots page/section is shown on this Agents list surface (#42034).
        var botsShown = false
        /// Open Home Chats of bots that currently have a visible row in Bots (#42034).
        var listedBotChats = Set<SessionKey>()
    }

    private static func stored(_ key: String) -> String { StoredValue(wrappedValue: "", key).wrappedValue }
    private static func stored(_ key: String) -> Bool { StoredValue(wrappedValue: false, key).wrappedValue }

    /// The grouping in use (`DevGrouping.resolved`); the console's is by machine.
    static func grouping(console: Bool = false) -> DevGrouping {
        console ? .machine : DevGrouping.resolvedNow(StoredValue(wrappedValue: DevGrouping.standard, groupingKey).wrappedValue)
    }

    /// The order in use: the hub's where it keeps one (#21953), else this device's.
    static func sort(_ model: AppModel) -> AgentSort {
        let own = StoredValue(wrappedValue: AgentSort.state, sortKey).wrappedValue
        return model.isDemo ? own : model.hub?.agentsDisplay.sort ?? own
    }

    /// Keep only the inputs to a root read, not a view, its kept rows or a resolved machine.
    /// A manager change can reissue this read before the directory appears again.
    struct Request: Equatable {
        let phone: Bool
        let grouping: DevGrouping
        let quick: AgentFilter
        let text: String
        let includeHidden: Bool

        init(_ live: Live) {
            phone = live.phoneGrouping != nil
            grouping = live.phoneGrouping ?? AgentListSettings.grouping(console: live.console)
            quick = live.quick
            text = live.query
            includeHidden = live.includeHidden
        }

        func resolve(_ model: AppModel) -> Selection {
            let machine = model.agentListFilters.machine(model, phone: phone)
            let hub = model.agentListFilters.hub(model, phone: phone)
            let ref = machine.isEmpty ? nil : MachineRef(path: machine)
            let selectedHub = ref?.group ?? HubFilter.group(hub)
            let links = model.links.filter { selectedHub == nil || $0.group == selectedHub }
            let pins = links.contains { !$0.pins.pins.sessions.isEmpty || !$0.pins.pins.spaces.isEmpty }
            let mutes = links.contains { !$0.pins.mutes.sessions.isEmpty || !$0.pins.mutes.spaces.isEmpty }
            var query = SessionListQuery(includeHidden: includeHidden, state: quick.state?.rawValue ?? "",
                                         machine: ref?.id ?? "", text: text)
            query.legacy = AgentListLoadingPolicy.runtime(grouping: grouping, filter: quick, query: text, hasPins: pins, hasMutes: mutes)
            return Selection(machine: machine, hub: hub, selectedHub: selectedHub, query: query)
        }
    }

    struct Selection: Equatable {
        let machine: String
        let hub: String
        let selectedHub: String?
        let query: SessionListQuery
    }

    /// The rows seen during this visit that keep their place (#12514): none when seen rows leave with their chat.
    static func heldSeen(_ model: AppModel) -> [SessionKey: AgentListOrder.Held] {
        model.seenRows == .stay ? model.seenThisVisit : [:]
    }

    /// The projection's settings: small value inputs, not a fingerprint of the inventory.
    static func projection(_ model: AppModel, live: Live = .init()) -> AgentListProjection.Settings {
        var preferences: [String: AgentListProjection.Preferences] = [:]
        for link in model.links { preferences[link.group] = .init(pins: link.pins.pins, mutes: link.pins.mutes) }
        let request = Request(live)
        let selection = request.resolve(model)
        return .init(grouping: request.grouping.rawValue, sort: sort(model).rawValue, filter: live.quick,
                     runningTerminalOnly: live.console, phoneSections: live.phoneSections, query: live.query,
                     searchScope: live.scope,
                     searchAsCode: stored(searchAsCodeKey),
                     machine: selection.machine, harness: stored(harnessKey), project: stored(projectKey), model: stored(modelKey),
                     pinnedOnly: stored(pinnedOnlyKey), showEmptyWorkspaces: stored(showEmptyWorkspacesKey), hub: selection.hub,
                     multiHub: model.isMultiHub, kept: live.kept,
                     held: model.heldInList, heldJustFinished: model.heldJustFinished, heldSeen: heldSeen(model), preferences: preferences,
                     pagedGroups: Set(model.sessionLists.lists.filter { $0.value.paged }.keys),
                     listQuery: selection.query, sideFold: model.sideFoldGroups, spaceOrders: model.sessionLists.spaceOrders,
                     hideAgentIntroducedUnreadGroups: model.hideAgentIntroducedUnreadGroups,
                     revealAgentIntroducedUnread: live.revealAgentIntroducedUnread,
                     botsShown: live.botsShown, listedBotChats: live.listedBotChats)
    }
}
