import SwiftUI

/// Local to one phone shell. The ordinary grouping and Highlights preferences are left alone.
@MainActor @Observable final class PhoneAgentDirectory {
    var grouping: DevGrouping = .recent
    var highlights = false
    func reset() { grouping = .recent; highlights = false }
}

extension EnvironmentValues {
    @Entry var phoneAgentDirectory: PhoneAgentDirectory? = nil
}

/// The leading slot of AgentsTopBar. The same options and New Session controls follow it in both layouts.
struct PhoneAgentListTitle: View {
    let dismiss: (() -> Void)?

    var body: some View {
        if let dismiss {
            ShellCircleButton(symbol: Theme.Icon.close, label: String(localized: "Close Sidebar"),
                              id: "phone-agent-close", action: dismiss)
        }
        Text("Agents")
            .font(Theme.Font.heading).lineLimit(1)
            .frame(minHeight: Theme.Size.tapTarget)
            .accessibilityAddTraits(.isHeader)
    }
}

/// The same field and scope token as the normal directory, without its folding navigation bar.
struct PhoneAgentSearch: View {
    @Binding var query: String
    @Binding var searching: Bool
    @Binding var scope: AgentSearchScope
    let begin: () -> Void

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            AgentsSearchField(text: $query, active: searching, scope: scope, clearScope: { scope = .all }, begin: begin)
                .id(searching)
                .tapTargetHeight()
            if searching {
                Button("Cancel", action: dismiss)
                    .lineLimit(1).tapTargetHeight().buttonStyle(.plain)
            }
        }
        .padding(.horizontal, Theme.Space.page)
    }

    private func dismiss() {
        Keyboard.dismiss()
        query = ""
        searching = false
    }
}

#if os(iOS)
/// The selected Agent is a root, not a push. The edge therefore belongs to history only here;
/// Files, workspaces and nested routes keep their own back gestures and the original destinations.
struct PhoneAgentHome: View {
    let shell: ShellState
    @Environment(AppModel.self) private var model
    @Environment(\.builtTree) private var builtTree
    @Environment(\.shownTree) private var shownTree
    @State private var still = StackStillWatcher()
    @State private var space = SpaceOpener()
    @State private var push = SplitPush()

    private struct ChatVisit: Hashable {
        let key: SessionKey
        let readingOwner: String?
    }

    var body: some View {
        @Bindable var shell = shell
        let path = $shell.phoneAgentPath
        NavigationStack(path: path) {
            root
                .toolbarVisibility(.hidden, for: .navigationBar)
                .background { StackStillProbe(watcher: still) }
                .modifier(AgentsDestinations(path: path))
        }
        .environment(\.splitPush, push.set { value in path.wrappedValue.append(value) })
        .environment(\.openSpace, space.set { id in path.wrappedValue.append(SpaceRoute(id: id)) })
        .onChange(of: shell.isCoveringTab) { _, covered in if covered { model.phoneChats.agents.cancelRestore() } }
        .onChange(of: shell.phoneAgentPath.isEmpty, initial: true) { _, empty in shell.workAtRoot = empty }
        .onChange(of: model.agentsNavigationRevision, initial: true) { _, _ in
            // Initial delivery must wait for the new tree to attach its tab router.
            if let request = model.phoneAgentRequest { DispatchQueue.main.async { takeOpen(request) } }
        }
        .onChange(of: model.phoneChats.agents.selected) { _, key in
            if key == nil, shell.drawer.isOut, shell.page == 1, !shell.isCoveringTab { shell.drawer.close() }
        }
        .onChange(of: model.phoneChats.agents.pairingReset) { _, _ in
            shell.phoneAgentPath = NavigationPath()
            if shell.drawer.isOut { shell.drawer.close() }
        }
    }

    @ViewBuilder private var root: some View {
        if let key = model.phoneChats.agents.selected {
            let visit = ChatVisit(key: key, readingOwner: model.phoneReadingOwner(for: key))
            ChatView(key: key, readingOwner: visit.readingOwner, phoneAgentRoot: true)
                .id(visit)
                .modifier(PhoneAgentFront(drawer: shell.drawer))
        } else {
            PhoneAgentList(shell: shell, drawer: false)
        }
    }

    private func takeOpen(_ request: PhoneAgentVisit.Request) {
        guard model.openChat != nil || model.openPersonalAgent != nil else { return }
        still.whenStill {
            if let builtTree, let shown = shownTree?.tree, shown !== builtTree { return }
            guard model.tabRouter === shell, let target = model.phoneChats.agents.take(request, in: model) else { return }
            if shell.drawer.isOut { shell.drawer.close() }
            shell.phoneEditorOpen = false
            shell.phoneAgentPath = NavigationPath()
            if case .personal(let bot) = target {
                shell.phoneAgentPath.append(PersonalAgentsRoute())
                shell.phoneAgentPath.append(bot)
            }
        }
    }
}

/// A file or Git pane owns its back swipe. Only mark it while it is in front: retained pages
/// occupy the same window bounds as Chats and must never block the other page's edge.
struct AgentPaneSwipeOwner: View {
    @Environment(\.tabIsActive) private var active
    var body: some View {
        if active { SwipePageMark() }
    }
}

private struct PhoneAgentFront: ViewModifier {
    @Environment(\.tabIsActive) private var active
    let drawer: AssistantDrawer
    func body(content: Content) -> some View {
        content.environment(\.tabIsActive, active && !drawer.isOut && !drawer.closingHistory)
    }
}

/// The drawer host saves its content while closed and flushes it on the first drag frame.
/// Read visibility inside that content so the host never saves an already-evaluated empty branch.
struct PhoneAgentHistory: View {
    let shell: ShellState

    var body: some View {
        if shell.drawer.isOut || shell.drawer.closingHistory {
            PhoneAgentList(shell: shell, drawer: true)
        }
    }
}

/// Both first entry and history use the real AgentsList, including its feed, menus, confirmations,
/// child rows, machine filters, search plan and paging. Never run two copies of the feed.
struct PhoneAgentList: View {
    let shell: ShellState
    let drawer: Bool
    @Environment(AppModel.self) private var model
    @Environment(\.newAgentShown) private var newAgent
    @Environment(\.tabIsActive) private var active
    @Environment(\.scenePhase) private var phase
    @State private var header = AgentsHeader()
    @State private var menu = AgentsListMenu.Actions()
    @State private var bots = PersonalAgentEntryModel()
    @State private var query = ""
    @State private var searching = false
    @State private var spaceAt: [Int: String] = [:]
    @State private var subagents = SubagentsOverviewOpener()

    private var visible: Bool { drawer ? shell.drawer.isOut : active && shell.phoneAgentPath.isEmpty }

    private var creation: Binding<Bool> {
        Binding(get: { newAgent?.wrappedValue == true }, set: { show in
            if show { Keyboard.dismiss() }
            newAgent?.wrappedValue = show
        })
    }

    var body: some View {
        VStack(spacing: Theme.Space.s) {
            AgentsTopBar(shell: shell, menuActions: menu, dismiss: drawer ? close : nil) {
                creation.wrappedValue = true
            }
            .equatable()
            directory.stackSegment()
        }
        .environment(header)
        .environment(\.phoneAgentDirectory, shell.phoneDirectory)
        .environment(\.tabIsActive, visible)
        .environment(\.openSubagentsOverview, subagents.set { key in
            AgentMenuRouting.shared.open(.subagents, at: key)
            open(key)
        })
        .background(Theme.pageBackground.ignoresSafeArea())
        .accessibilityElement(children: .contain)
        .accessibilityAddTraits(drawer ? .isModal : [])
        .accessibilityAction(.escape) { close() }
        .onChange(of: shell.phoneDirectory.grouping) { _, _ in if visible { model.phoneChats.agents.cancelRestore() } }
        .onChange(of: shell.phoneDirectory.highlights) { _, _ in if visible { model.phoneChats.agents.cancelRestore() } }
        .onChange(of: visible) { _, shown in
            if !shown { searching = false; query = "" }
        }
        .task(id: (visible && phase == .active) ? model.api.map { PersonalAgentEntryModel.Connection($0) } : nil) {
            if visible && phase == .active { await bots.watch(model.api) }
        }
    }

    private var directory: some View {
        @Bindable var shell = shell
        return AgentsList(path: $shell.phoneAgentPath, spaceAt: $spaceAt, query: $query, searching: $searching,
                          searchedBeforePush: .constant(nil), showNew: creation, menuActions: menu,
                          ownsTop: true, showsPersonalEntry: bots.isAvailable(for: model.api),
                          personalCount: bots.count(for: model.api), listedBotChats: bots.botChats(for: model.api),
                          refreshPersonalEntry: { [bots, model] in if let api = model.api { await bots.refresh(api) } },
                          beginSearch: { claimList(); searching = true }, phoneOpen: open)
    }

    private func claimList() { model.leavePhoneAgentRequest() }

    private func close() {
        claimList()
        Keyboard.dismiss()
        if drawer { shell.drawer.close() }
        else if searching { searching = false; query = "" }
    }

    private func open(_ value: any Hashable) {
        guard visible, shell.page == 1, !shell.isCoveringTab, model.usesPhoneChats,
              let scope = model.phoneChats.scope, scope == model.phoneChatScope else { return }
        claimList()
        Keyboard.dismiss()
        if let key = value as? SessionKey {
            model.open(key)
        } else {
            if drawer { shell.drawer.close() }
            shell.phoneAgentPath.append(value)
        }
    }
}
#endif
