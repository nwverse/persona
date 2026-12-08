import Foundation
import Testing
@testable import Persona

struct IPadOneRowToolbarTests {
    @Test func regularIPadSplitUsesTheSystemRow() {
        #expect(IPadOneRowToolbar.uses(isPad: true, isRegularWidth: true, root: .personaAgentsTabs, tabBarAtTop: true))
    }

    @Test func compactWidthKeepsTheCustomBars() {
        #expect(!IPadOneRowToolbar.uses(isPad: true, isRegularWidth: false, root: .personaAgentsTabs, tabBarAtTop: true))
    }

    @Test func mergedSidebarAndShellKeepTheirBars() {
        #expect(!IPadOneRowToolbar.uses(isPad: true, isRegularWidth: true, root: .mergedSidebar, tabBarAtTop: true))
        #expect(!IPadOneRowToolbar.uses(isPad: true, isRegularWidth: true, root: .shell, tabBarAtTop: true))
    }

    @Test func phonesAndOlderTabBarsKeepTheirBars() {
        #expect(!IPadOneRowToolbar.uses(isPad: false, isRegularWidth: true, root: .personaAgentsTabs, tabBarAtTop: true))
        #expect(!IPadOneRowToolbar.uses(isPad: true, isRegularWidth: true, root: .personaAgentsTabs, tabBarAtTop: false))
    }

    private static let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()

    /// The capability is scoped to the two pages of the root that really owns the system tab bar. The merged Sidebar
    /// and shell must not publish it, even when they run at regular iPad width.
    @Test func onlyPersonaAndAgentsReceiveTheCapability() throws {
        let root = try String(contentsOf: Self.apple.appending(path: "Persona/Views/RootView.swift"), encoding: .utf8)
        let tabs = Self.body(of: "private struct RootTabs", in: root)
        let sidebar = Self.body(of: "private struct SidebarRoot", in: root)
        let persona = Self.body(of: "private struct AssistantRootTab", in: root)
        let agents = Self.body(of: "private struct AgentsRootTab", in: root)
        #expect(tabs.contains("isRegularWidth: widthClass == .regular"))
        #expect(tabs.contains("AssistantRootTab(part: personaPart, oneRowToolbar: oneRowToolbar)"))
        #expect(tabs.contains("AgentsRootTab(part: agentsPart, oneRowToolbar: oneRowToolbar)"))
        #expect(!tabs.contains(".environment(\\.ipadOneRowToolbar, oneRowToolbar)"))
        #expect(persona.contains(".environment(\\.ipadOneRowToolbar, oneRowToolbar)"))
        #expect(agents.contains(".environment(\\.ipadOneRowToolbar, oneRowToolbar)"))
        let personaEquatable = try #require(persona.range(of: ".equatable()"))
        let personaCapability = try #require(persona.range(of: ".environment(\\.ipadOneRowToolbar, oneRowToolbar)"))
        #expect(personaEquatable.lowerBound < personaCapability.lowerBound)
        let agentsEquatable = try #require(agents.range(of: ".equatable()"))
        let agentsCapability = try #require(agents.range(of: ".environment(\\.ipadOneRowToolbar, oneRowToolbar)"))
        #expect(agentsEquatable.lowerBound < agentsCapability.lowerBound)
        #expect(!sidebar.contains("ipadOneRowToolbar"))
        for path in ["Persona/Views/Assistant/AssistantView.swift", "Persona/Views/Chat/ChatView.swift",
                     "Persona/Views/Chats/ChatsView.swift", "Persona/Views/Shell/UnifiedSidebar.swift"] {
            let caller = try String(contentsOf: Self.apple.appending(path: path), encoding: .utf8)
            #expect(caller.contains("@Environment(\\.ipadOneRowToolbar)"), "\(path) does not read the root capability")
            #expect(!caller.contains("isRegularWidth: split != nil"), "\(path) infers regular width from the drawer's SplitDetail")
        }
    }

    /// Settings is a sheet presented from the tab page, so it would otherwise inherit the tab's capability and carry it
    /// into Settings → Machines → an Agent chat.
    @Test func settingsSheetOverridesTheCapability() throws {
        let root = try String(contentsOf: Self.apple.appending(path: "Persona/Views/RootView.swift"), encoding: .utf8)
        let routes = Self.body(of: "private struct PadRoutes", in: root)
        let settings = Self.body(of: "private var settings: some View", in: routes)
        #expect(settings.contains("SettingsView()"))
        #expect(settings.contains(".environment(\\.ipadOneRowToolbar, false)"))
    }

    /// The replacement Agent header keeps both presenters from `devChrome`/`sideHeader`, and its More action is the
    /// identified `moreMenu` used by the UI test.
    @Test func theOneRowAgentPathKeepsItsPresentersAndMoreMenu() throws {
        let chat = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chat/ChatView.swift"), encoding: .utf8)
        let context = Self.body(of: "private var oneRowContext: some View", in: chat)
        let toolbar = Self.body(of: "private var oneRowToolbarItems", in: chat)
        let items = Self.body(of: "private var sideBarItems", in: chat)
        #expect(context.contains(".sheet(item: $reviewRequest, onDismiss: handleReviewDismiss)"))
        #expect(context.contains(".modifier(SideSessionsPresentation(parent: key, on: host == nil, ui: sideUI))"))
        #expect(toolbar.contains("sideBarItems"))
        #expect(items.contains("Button { back() }"))
        #expect(items.contains("moreMenu {"))
        let actionMenu = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/AgentActionMenu.swift"),
                                    encoding: .utf8)
        #expect(actionMenu.contains("handlers.navigate(s, .review)"))
        #expect(actionMenu.contains("handlers.navigate(s, .sideSessions)"))
    }

    /// The one-row bar follows the old duplicate rules: the open column keeps the only face, fold control and New Chat.
    @Test func theOneRowPersonaBarSuppressesDuplicates() throws {
        let source = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Assistant/AssistantTopBar.swift"),
                                encoding: .utf8)
        let bar = Self.body(of: "private var oneRowToolbar: some View", in: source)
        let menu = Self.body(of: "private var personaToolbarMenu: some View", in: source)
        let fullFace = Self.body(of: "private var menu: some View", in: source)
        #expect(bar.contains("if !(sidebarCounts && sidebarIsColumn && sidebarShown)"))
        #expect(bar.contains("if !newChatInSidebar"))
        #expect(bar.contains("if faceInColumn { personaToolbarMenu } else { face }"))
        #expect(!menu.contains("PersonaDot("))
        #expect(fullFace.contains("TopBarDot("))
    }

    /// The tab already names the page. A system navigation title in the same one-row bar duplicates it.
    @Test func oneRowHidesRedundantNavigationTitles() throws {
        let chat = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chat/ChatView.swift"), encoding: .utf8)
        #expect(chat.contains(".navigationTitle(oneRowChrome && !backgroundActivity ? \"\" : title)"))

        let assistant = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Assistant/AssistantView.swift"),
                                   encoding: .utf8)
        #expect(assistant.contains(".navigationTitle(oneRowToolbar ? \"\" : \"Persona\")"))

        let chats = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Chats/ChatsView.swift"), encoding: .utf8)
        let agents = Self.body(of: "private struct AgentsList", in: chats)
        #expect(agents.contains("@Environment(\\.ipadOneRowToolbar) private var ipadOneRowToolbar"))
        #expect(agents.contains(".navigationTitle(ipadOneRowToolbar ? \"\" : \"Agents\")"))
    }

    private static func body(of declaration: String, in source: String) -> String {
        guard let start = source.range(of: declaration)?.lowerBound,
              let brace = source[start...].firstIndex(of: "{") else { return "" }
        var depth = 0
        var index = brace
        while index < source.endIndex {
            if source[index] == "{" { depth += 1 }
            if source[index] == "}" {
                depth -= 1
                if depth == 0 { return String(source[start...index]) }
            }
            source.formIndex(after: &index)
        }
        return ""
    }
}
