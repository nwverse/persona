import SwiftUI
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// Every main page fits an iPhone's main-thread stack in a Debug build (#6735). A Debug build on a phone crashed on every
/// launch into Agents: unoptimized, a function reserves a stack slot on entry for every opaque intermediate of a modifier
/// chain, each holding everything before it, and the Agents page's first render reached 941 KB of the device's 1008 KB.
/// The simulator's main thread has 8 MB, so nothing showed it there; `StackPeak` measures the depth instead.
///
/// Each page renders once, with an empty model (no hub), in a phone-sized window inside a navigation stack. The slots that
/// overflowed are sized by the views' types, not their data, so an empty page measures them; rows and sheets a page
/// only builds with data are not covered. The pages share one process: the first builds the Swift runtime's metadata for
/// types the others use too, so a page measured later can read up to ~100 KB less than its cold first render on a
/// phone. The budget (512 KB, half the device's stack) leaves room for that. Which page that is does not depend on what
/// earlier runs left on the simulator: the host app and the models start as on a new install (`AppModel.savedPlace`,
/// #9333), as on a fresh simulator.
///
/// A page over the budget: cut its long modifier chains (`stackSegment()`, `AnyView` at stage boundaries) and measure
/// again (`docs/lessons/ios.md`, "A Debug build on an iPhone has a 1 MB main-thread stack"). The pages still over it have
/// a ceiling below, which may only go down.
@MainActor struct MainPagesStackTests {
    /// Pages over the budget on the day this test came in (simulator, Debug, Xcode 26.0): lower a ceiling when its page
    /// improves, delete it once the page is under the budget; never raise one.
    static let ceilings: [Page: Int] = [.assistant: 600 * 1024]

    enum Page: String, CaseIterable, CustomTestStringConvertible {
        case assistant, shell, agents, session, inbox, lark, settings, sidebar
        case todos, machines, terminals, profile, profileSettings, routines, knowledge, recordings

        var testDescription: String { rawValue }

        @MainActor @ViewBuilder var view: some View {
            switch self {
            // The Assistant page as the phone's shell draws it; `shell` is the whole of it, with the drawer and the bar.
            case .assistant: AssistantView().environment(\.shell, ShellState())
            case .shell: ShellView()
            case .agents: ChatsView()
            case .session: ChatView(key: SessionKey(machineID: "box", sessionID: "stack-test"))
            case .inbox: InboxPage(path: .constant(NavigationPath()), accountState: InboxAccountState(), embedded: true)
            case .lark: LarkConversationsView()
            case .settings: SettingsView().environment(\.settingsSheet, true)
            case .sidebar:
                AssistantSidebar(current: nil, open: { _ in }, openDirectionAgent: { _ in }, newConversation: {}, openProfile: {}, openRoutines: {},
                                 openKnowledge: {}, openSettings: {}, drawer: nil)
            case .todos: TodosView(openDetail: { _ in })
            case .machines: MachinesView()
            case .terminals: TerminalsView(only: nil)
            case .profile: AssistantProfileView()
            case .profileSettings: SettingsV2AssistantPage()
            case .routines: AssistantRoutinesView()
            case .knowledge: KnowledgeView()
            case .recordings: RecordingsPage()
            }
        }

        /// Pages that bring their own navigation are not wrapped in another stack.
        var ownsNavigation: Bool { self == .assistant || self == .shell || self == .agents }
    }

    @Test(arguments: Page.allCases) func thePageFitsAPhonesMainThreadStack(_ page: Page) throws {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "stack-\(page)-" + UUID().uuidString))
        // As on a new install (above): the Agents page with its list, not a chat opened over it (#8467); the assistant's
        // home, not a conversation; the shell on its first page (`ShellView` starts on the host model's tab).
        #expect(model.openChat == nil && model.assistantCurrent == nil && model.selectedTabNow == .assistant
                    && AppModel.shared.selectedTabNow == .assistant,
                "a saved tab, chat or conversation reached the pages (#9333)")
        let root = page.ownsNavigation ? AnyView(page.view) : AnyView(NavigationStack { page.view })
        let (bytes, window) = StackPeak.render(root.environment(model), in: scene)
        defer { window.isHidden = true }
        let limit = Self.ceilings[page] ?? StackPeak.pageBudget
        print("MainPagesStackTests: \(page) \(bytes / 1024) KB (limit \(limit / 1024) KB)")
        #expect(bytes < limit,
                "the \(page) page's first render reached \(bytes / 1024) KB of stack (limit \(limit / 1024) KB; an iPhone's main thread has about 1 MB)")
    }

    /// A chat with real transcript rows renders `stackRowView` → `lineView` → `rowView` → `userRow` inside
    /// `ForEach(stackRows)`, which an empty `Page.session` never evaluates. Measure both the main assistant chat and a dev
    /// session with populated user/assistant/tool items so Debug row-builder frames stay well inside an iPhone's 1 MB stack.
    @Test(arguments: [ChatStyle.assistant, ChatStyle.dev])
    func aChatWithTranscriptRowsFitsAPhonesMainThreadStack(_ style: ChatStyle) throws {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "stack-rows-\(style)-" + UUID().uuidString))
        let key = SessionKey(machineID: "box", sessionID: "stack-rows-\(style)")
        let base = Date(timeIntervalSince1970: 1_700_000_000)
        let store = model.chat(key)
        let items = [
            Item(id: "1#0", seq: 1, ts: base, role: "user", kind: .text, text: "Check the main chat crash",
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
            Item(id: "2#0", seq: 2, ts: base.addingTimeInterval(1), role: "assistant", kind: .toolUse, text: nil,
                 toolUseID: "tool-1", toolName: "Read", toolInput: "{\"file_path\":\"ChatView.swift\"}",
                 isError: nil, image: nil),
            Item(id: "3#0", seq: 3, ts: base.addingTimeInterval(2), role: "assistant", kind: .toolResult, text: "ok",
                 toolUseID: "tool-1", toolName: "Read", toolInput: nil, isError: false, image: nil),
            Item(id: "4#0", seq: 4, ts: base.addingTimeInterval(3), role: "assistant", kind: .text,
                 text: "Found the Debug stack overflow in `ChatView` row rendering.",
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
        ]
        let rebuilt = ChatStore.rebuildWithDerived(items, settled: nil)
        store.items = items
        store.rows = rebuilt.rows
        store.blocks = rebuilt.blocks
        store.applyDerived(rebuilt.derived)
        store.loadedOnce = true
        store.blocksWindow.loadedOnce = true
        store.version &+= 1
        #expect(!store.blocks.isEmpty, "populated chat fixture must produce transcript blocks so stackRowView renders")
        // Also arm a pending messageJump so `appeared()` exercises `takeMessageJump()` → `model.messageJump = nil`
        // (the exact path that flushed `ForEachChild.updateValue()` synchronously on the phone).
        model.messageJump = MessageJump(key: key, item: "1#0")

        let root = AnyView(NavigationStack { ChatView(key: key, style: style) })
        let (bytes, window) = StackPeak.render(root.environment(model), in: scene)
        defer { window.isHidden = true }
        let limit = StackPeak.pageBudget
        print("MainPagesStackTests: populated-\(style) \(bytes / 1024) KB (limit \(limit / 1024) KB)")
        #expect(bytes < limit,
                "a populated \(style) chat's first render reached \(bytes / 1024) KB of stack (limit \(limit / 1024) KB; an iPhone's main thread has about 1 MB)")
    }

    /// The measure itself: a page known to be shallow stays far under the budget, so a failure above is the page's.
    @Test func aPlainListIsFarUnderTheBudget() throws {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let (bytes, window) = StackPeak.render(NavigationStack { List { Text("row") } }, in: scene)
        defer { window.isHidden = true }
        #expect(bytes > 0 && bytes < 200 * 1024, "a one-row List reached \(bytes / 1024) KB")
    }
}
