import Foundation
import PersonaModuleAPI
import Testing
import UIKit
@testable import Persona
import PersonaWire

struct AssistantTopBarTests {
    @Test func conversationWorkRemainsInRecentBeyondBothLimits() throws {
        func chat(_ id: String, order: Int, state: String = "idle") throws -> Session {
            var row = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: [
                "session_id": id, "machine_id": "hub", "status": state == "working" ? "working" : "idle", "state": state,
                "title": id, "assistant": true, "origin": "user"
            ]))
            row.updatedAt = Date(timeIntervalSince1970: 1_800_000_000 - Double(order))
            return row
        }
        let main = try chat("main", order: 0)
        let active = try chat("old-chat", order: 20)
        let pinned = try chat("pinned", order: 21)
        let waiting = try chat("waiting", order: 2, state: "needs_you")
        let rows = try (3...12).map { try chat("ordinary-\($0)", order: $0) } + [main, active, pinned, waiting]
        let classic = AssistantSidebarGroups.sections(rows, leaders: [pinned.sessionID], main: main.key, background: nil, limit: 1)
        let expanded = AssistantSidebarGroups.sections(rows, leaders: [pinned.sessionID], main: main.key, background: nil,
                                                       limit: 1, runningConversationHomes: [active.sessionID, pinned.sessionID, waiting.sessionID])
        #expect(expanded.recent.map(\.key) == classic.recent.map(\.key) + [active.key])
        #expect(expanded.waiting.map(\.key) == [waiting.key])
        #expect(classic.recent.count == AssistantSidebarGroups.defaultRecentLimit)
    }

    @Test func singleAgentShortcutOnlyMatchesOneLeafAgent() {
        let agent = DirectionTree.AgentNode(machineID: "machine", sessionID: "agent")
        let child = DirectionTree.AgentNode(machineID: "machine", sessionID: "child")
        let parent = DirectionTree.AgentNode(machineID: "machine", sessionID: "parent", children: [child])
        let lone = DirectionTree.TaskNode(id: "a", agents: [agent])
        let nested = DirectionTree.TaskNode(id: "b", agents: [parent])
        #expect(SidebarConversationTaskPresentation.singleAgent(lone) == agent)
        #expect(SidebarConversationTaskPresentation.singleAgent(nested) == nil)
        #expect(SidebarConversationTaskPresentation.singleAgent(.init(id: "c", agents: [agent, child])) == nil)
        #expect(SidebarConversationTaskPresentation.singleAgent(.init(id: "d", agents: [.init(machineID: "", sessionID: "agent")])) == nil)
    }

    @MainActor @Test func workingSubtitleRequiresAnOnlineWorkingConversation() {
        #expect(AssistantTopBar.showsWorkingSubtitle(state: .working, connection: .online))
        #expect(!AssistantTopBar.showsWorkingSubtitle(state: nil, connection: .online))
        for state in AgentState.allCases where state != .working {
            #expect(!AssistantTopBar.showsWorkingSubtitle(state: state, connection: .online))
        }
        for phase in [ConnectionStatus.Phase.waitingForNetwork, .connecting, .updating, .rejected, .appTooOld, .hubTooOld] {
            #expect(!AssistantTopBar.showsWorkingSubtitle(state: .working, connection: phase))
        }
    }

    @MainActor @Test func personaStateIsOfflineWhenConnectionIsIncompatible() throws {
        let working = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"s-work","status":"working","state":"working","assistant":true,"background_working":true}"#.utf8))
        let model = AppModel(readHubRegistry: { .registry(HubRegistry()) })
        let live = LiveConnection()
        model.connection.lives = { [live] }
        model.applySessions([MachineRef(group: "", id: "box"): [working]])

        #expect(model.connection.shown == .online)
        #expect(model.personaState(nil, machineID: "box") == .idle)
        #expect(model.personaState(working.key, machineID: "box") == .working)

        live.reportHTTPIncompatibility(.appTooOld, message: "Update app")
        model.connection.update()
        #expect(model.connection.shown == .appTooOld)
        #expect(model.personaState(nil, machineID: "box") == .offline)
        #expect(model.personaState(working.key, machineID: "box") == .offline)

        live.reportHTTPIncompatibility(.hubTooOld, message: "Update hub")
        model.connection.update()
        #expect(model.connection.shown == .hubTooOld)
        #expect(model.personaState(nil, machineID: "box") == .offline)
        #expect(model.personaState(working.key, machineID: "box") == .offline)

        live.disconnect()
        model.connection.update()
        #expect(model.connection.shown == .online)
        #expect(model.personaState(nil, machineID: "box") == .idle)
        #expect(model.personaState(working.key, machineID: "box") == .working)
    }

    @Test func sessionActionsKeepStableIdentifiersAndFollowAvailability() {
        let full = AssistantSessionAction.available(hasCompactionEndpoint: true, takesContextCommands: true, canInterrupt: true)
        #expect(full == [.switchModel, .compact, .viewContext, .interrupt, .info, .copyID])
        #expect(full.map(\.accessibilityID) == [
            "assistant-session-switch-model", "assistant-session-compact", "assistant-session-view-context",
            "assistant-session-interrupt", "assistant-session-info", "assistant-session-copy-id",
        ])
        let legacy = AssistantSessionAction.available(hasCompactionEndpoint: false, takesContextCommands: true, canInterrupt: false)
        #expect(legacy == [.switchModel, .compact, .viewContext, .info, .copyID])
        let compactOnly = AssistantSessionAction.available(hasCompactionEndpoint: true, takesContextCommands: false, canInterrupt: false)
        #expect(compactOnly == [.switchModel, .compact, .info, .copyID])
        let unsupported = AssistantSessionAction.available(hasCompactionEndpoint: false, takesContextCommands: false, canInterrupt: false)
        #expect(unsupported == [.switchModel, .info, .copyID])
    }

    /// The chat chip's launcher submenus (#1644): the IDs typed before come marked, and "Other Model…" is offered for
    /// Claude Code and Codex launchers only.
    @MainActor @Test func theChipKnowsTypedModels() throws {
        let options = try JSON.decoder.decode([AgentModelOption].self, from: Data(#"""
            [{"id":"default","name":"Default","default":true},{"id":"opus","name":"Opus 5.5"},
             {"id":"vendor/model-x","name":"vendor/model-x","custom":true}]
            """#.utf8))
        #expect(options.map { $0.custom == true } == [false, false, true])
        #expect(AssistantTopBar.takesTypedModel(Launcher(name: "claude")))
        #expect(AssistantTopBar.takesTypedModel(Launcher(name: "cx", agent: "codex")))
        #expect(AssistantTopBar.takesTypedModel(Launcher(name: "pi", agent: "pi")))
        #expect(AssistantTopBar.takesTypedModel(Launcher(name: "cursor", agent: "cursor")))
        #expect(AssistantTopBar.takesTypedModel(Launcher(name: "agy", agent: "agy")))
        #expect(!AssistantTopBar.takesTypedModel(Launcher(name: "traex", baseURL: "(traex)")))
        #expect(!AssistantTopBar.takesTypedModel(Launcher(name: "rt", agent: "dsh")))
    }

    /// "Other Model…" in the chip only where the hub keeps a typed pick for the next message (`typed_models`): an older
    /// hub dropped it without a word.
    @MainActor @Test func theChipOffersOtherModelOnlyWhereTheHubKeepsIt() {
        let claude = Launcher(name: "claude")
        #expect(AssistantTopBar.offersTypedModel(claude, features: [ModelID.feature, "ultracode"]))
        #expect(!AssistantTopBar.offersTypedModel(claude, features: ["ultracode"]))
        #expect(!AssistantTopBar.offersTypedModel(claude, features: []))
        #expect(!AssistantTopBar.offersTypedModel(Launcher(name: "rt", agent: "dsh"), features: [ModelID.feature]))
        #expect(ModelID.feature == "typed_models")
    }

    @Test func directLauncherMenuBlocksCrossEngineAndRuntimeSwitchTargets() throws {
        let agy = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"s1","launcher":"agy","agent":"agy","source_kind":"runtime","source_instance_id":"agy"}"#.utf8))
        let claude = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"s2","launcher":"claude","agent":"claude"}"#.utf8))
        let claudeLauncher = Launcher(name: "claude", agent: "claude", source: "builtin")
        let claudeAlias = Launcher(name: "claude-alt", agent: "claude", source: "zshrc")
        let codexLauncher = Launcher(name: "codex", agent: "codex", source: "path")
        let agyLauncher = Launcher(name: "agy", agent: "antigravity", assistant: true, source: "agy")
        let hostedClaude = Launcher(name: "hosted-claude", agent: "claude", assistant: true, source: "runtime-one")

        #expect(!AssistantTopBar.canPickDirectly(claudeLauncher, for: agy))
        #expect(!AssistantTopBar.canPickDirectly(codexLauncher, for: agy))
        #expect(AssistantTopBar.canPickDirectly(agyLauncher, for: agy))
        #expect(!AssistantTopBar.canPickDirectly(Launcher(name: "agy-acct-a", agent: "agy", assistant: true, source: "path"), for: agy))
        #expect(AssistantTopBar.canPickDirectly(claudeAlias, for: claude))
        #expect(!AssistantTopBar.canPickDirectly(codexLauncher, for: claude))
        #expect(!AssistantTopBar.canPickDirectly(agyLauncher, for: claude))
        #expect(!AssistantTopBar.canPickDirectly(hostedClaude, for: claude))
        #expect(AssistantTopBar.canPickDirectly(codexLauncher, for: nil))
    }

    @Test func foldedAliasesSelectTheCanonicalRowInsteadOfOtherModel() throws {
        let options = try JSON.decoder.decode([AgentModelOption].self, from: Data(#"""
            [{"id":"default","name":"Default","default":true},
             {"id":"claude-opus-5-5","name":"Opus 5.5","aliases":["opus","sonnet"]},
             {"id":"kiro/claude-opus-5-5","name":"Opus 5.5 (kiro)"}]
            """#.utf8))
        #expect(options[1].aliases == ["opus", "sonnet"])
        #expect(assistantModelOption("sonnet", in: options)?.id == "claude-opus-5-5")
        #expect(assistantModelOption("kiro/claude-opus-5-5", in: options)?.id == "kiro/claude-opus-5-5")
        #expect(assistantModelOption("unknown", in: options) == nil)
        #expect(assistantModelOption(nil, in: options) == nil)
        #expect(options[2].aliases == nil, "an older hub needs no alias field")

        let collision = try JSON.decoder.decode([AgentModelOption].self, from: Data(#"""
            [{"id":"claude-opus-5-5","aliases":["sonnet"]},{"id":"sonnet"}]
            """#.utf8))
        #expect(assistantModelOption("sonnet", in: collision)?.id == "sonnet", "an exact ID beats another row's alias")
    }

    @Test func copyInfoHasWhatAnotherAgentNeeds() {
        let t = AssistantCopyText.info(title: "早报", isMain: false, sessionID: "abc-123", machine: "Server", machineID: "server",
                                       cwd: "/home/me/.persona/assistant", launcher: "claude", model: "Opus")
        #expect(t == """
        Persona 助手的对话 「早报」
        会话 ID：abc-123
        所在机器：Server（server）
        工作目录：/home/me/.persona/assistant
        启动器：claude · 模型：Opus
        在那台机器上接着聊：cd /home/me/.persona/assistant && claude --resume abc-123
        """)
        // The new-conversation page: no session lines.
        let home = AssistantCopyText.info(title: nil, isMain: false, sessionID: nil, machine: nil, machineID: "server",
                                          cwd: "~/.persona/assistant", launcher: "claude", model: nil)
        #expect(home == "Persona 助手（Persona 服务器上的 Claude）\n所在机器：server\n工作目录：~/.persona/assistant\n启动器：claude")
    }

    @Test func dragSettles() {
        #expect(AssistantDrawer.settlesOpen(progress: 0.6, velocity: 0, width: 300))
        #expect(!AssistantDrawer.settlesOpen(progress: 0.4, velocity: 0, width: 300))
        #expect(AssistantDrawer.settlesOpen(progress: 0.2, velocity: 900, width: 300)) // flicked open
        #expect(!AssistantDrawer.settlesOpen(progress: 0.9, velocity: -900, width: 300)) // flicked shut
        #expect(AssistantDrawer.settlesOpen(progress: 0.4, velocity: 400, width: 300)) // still moving towards open
        #expect(AssistantDrawer.settlesOpen(progress: 0.22, velocity: 495, width: 360)) // a short quick flick (the simulator's)
        #expect(!AssistantDrawer.settlesOpen(progress: 0.25, velocity: 212, width: 360)) // half way, let go slowly: back
    }

    /// The sidebar waits underneath the page: only a small vertical lift, never a horizontal slide, zoom or fade.
    @Test @MainActor func sidebarStaysInPlaceWhileThePageSlidesOff() {
        let drawer = AssistantDrawer()
        let sidebar = UIView(frame: CGRect(x: 0, y: 0, width: 300, height: 800))
        drawer.sidebarView = sidebar
        for width in [CGFloat(250), 300, 380] {
            drawer.width = width
            for progress in [CGFloat(0.01), 0.25, 0.5, 0.75, 1] {
                drawer.progress = progress
                #expect(sidebar.transform.tx == 0)
                #expect(sidebar.transform.ty == (1 - progress) * Theme.Motion.drawerLift)
                #expect(sidebar.transform.a == 1 && sidebar.transform.d == 1)
                #expect(sidebar.transform.b == 0 && sidebar.transform.c == 0)
                #expect(sidebar.alpha == 1)
                #expect(!sidebar.isHidden && !sidebar.accessibilityElementsHidden)
            }
        }
        #expect(sidebar.transform == .identity)
    }

    /// Under iPhone Duo's side bars the page stays and the sidebar slides in over it from the leading edge, under the
    /// finger, without the lift (#3755); closed it is hidden as anywhere else. Back under horizontal bars it lifts again.
    @Test @MainActor func sidebarSlidesOverAPageThatStaysUnderSideBars() {
        let drawer = AssistantDrawer()
        let sidebar = UIView(frame: CGRect(x: 0, y: 0, width: 300, height: 800))
        drawer.sidebarView = sidebar
        drawer.width = 300
        drawer.inPlace = true
        for progress in [CGFloat(0.01), 0.25, 0.5, 0.75, 1] {
            drawer.progress = progress
            #expect(sidebar.transform.tx == -(1 - progress) * 300)
            #expect(sidebar.transform.ty == 0)
            #expect(sidebar.transform.a == 1 && sidebar.transform.d == 1)
            #expect(sidebar.alpha == 1 && !sidebar.isHidden && !sidebar.accessibilityElementsHidden)
        }
        drawer.progress = 0.5
        drawer.width = 250
        #expect(sidebar.transform.tx == -125)
        drawer.progress = 0
        #expect(sidebar.isHidden && sidebar.accessibilityElementsHidden)
        drawer.inPlace = false
        drawer.progress = 0.5
        #expect(sidebar.transform.tx == 0)
        #expect(sidebar.transform.ty == Theme.Motion.drawerLift / 2)
    }

    /// Dragging back retraces the same lift and completely removes the closed sidebar from VoiceOver.
    @Test @MainActor func closingSidebarRetracesItsLiftAndHidesIt() {
        let drawer = AssistantDrawer()
        let sidebar = UIView()
        drawer.sidebarView = sidebar
        drawer.progress = 1
        drawer.dragBegan()
        drawer.drag(-drawer.width / 2)
        #expect(drawer.progress == 0.5)
        #expect(sidebar.transform.tx == 0)
        #expect(sidebar.transform.ty == Theme.Motion.drawerLift / 2)
        #expect(sidebar.alpha == 1 && !sidebar.isHidden)
        drawer.drag(-drawer.width)
        #expect(drawer.progress == 0 && !drawer.isOut)
        #expect(sidebar.isHidden && sidebar.accessibilityElementsHidden)
        drawer.dragBegan()
        drawer.drag(drawer.width / 2)
        #expect(sidebar.transform.ty == Theme.Motion.drawerLift / 2)
        #expect(!sidebar.isHidden && !sidebar.accessibilityElementsHidden)
    }

    /// The drawer takes a touch within 45° of horizontal — a thumb's slant — and while closed only to the right.
    @Test func dragDirection() {
        #expect(AssistantDrawer.takes(dx: 11, dy: 6, isOpen: false)) // 30°: the drag that did nothing before
        #expect(AssistantDrawer.takes(dx: 10, dy: -8, isOpen: false)) // 40° upwards
        #expect(!AssistantDrawer.takes(dx: 6, dy: 10, isOpen: false)) // steeper: the list scrolls
        #expect(!AssistantDrawer.takes(dx: -12, dy: 2, isOpen: false)) // to the left while closed
        #expect(AssistantDrawer.takes(dx: -12, dy: 2, isOpen: true)) // closing
    }

    @Test func searchMatchesTitleOrLastMessage() throws {
        func s(_ id: String, _ title: String, _ last: String?) throws -> Session {
            var o: [String: Any] = ["session_id": id, "status": "idle", "title": title, "assistant": true]
            if let last { o["last_text"] = last }
            return try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: o))
        }
        let all = [try s("1", "早报 · 周三", "两个会议"), try s("2", "Weekly Report", nil), try s("3", "吃饭", "已经加到日历")]
        #expect(AssistantSidebarSearch.filter(all, "日历").map(\.sessionID) == ["3"])
        #expect(AssistantSidebarSearch.filter(all, "ｗｅｅｋｌｙ").map(\.sessionID) == ["2"]) // width and case
        #expect(AssistantSidebarSearch.filter(all, "Growth", names: ["3": "Growth"]).map(\.sessionID) == ["3"]) // a direction by its name
        #expect(AssistantSidebarSearch.filter(all, "  ").count == 3)
    }

    /// The sidebar's days: Today / Yesterday / Previous 7 Days / Earlier counted from midnight, newest first, no time goes to Earlier.
    @Test func conversationsGroupByDay() throws {
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = TimeZone(identifier: "Asia/Shanghai")!
        let now = cal.date(from: DateComponents(year: 2026, month: 10, day: 30, hour: 9))!
        func s(_ id: String, hoursAgo: Double?) throws -> Session {
            let o: [String: Any] = ["session_id": id, "status": "idle", "title": id, "assistant": true]
            var x = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: o))
            x.updatedAt = hoursAgo.map { now.addingTimeInterval(-$0 * 3600) }
            return x
        }
        // 8 h ago is today (01:00); 10 h ago is yesterday (23:00); 3 days ago; 30 days ago; never.
        let groups = AssistantSidebarGroups.group([try s("old", hoursAgo: 720), try s("today", hoursAgo: 8), try s("none", hoursAgo: nil),
                                                   try s("yesterday", hoursAgo: 10), try s("week", hoursAgo: 72),
                                                   try s("today2", hoursAgo: 1)], now: now, calendar: cal)
        #expect(groups.map(\.title) == ["今天", "昨天", "最近 7 天", "更早"])
        #expect(groups.map { $0.sessions.map(\.sessionID) } == [["today2", "today"], ["yesterday"], ["week"], ["old", "none"]])
    }

    /// The sidebar's Directions: the leader conversations in the hub's order, never the main one, none the list lacks.
    @Test func directionsFollowTheHubsOrder() throws {
        func s(_ id: String) throws -> Session {
            let o: [String: Any] = ["session_id": id, "machine_id": "hub", "status": "idle", "title": "1110 | explore | \(id)", "assistant": true]
            return try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: o))
        }
        let all = [try s("main"), try s("mine"), try s("lead-b"), try s("lead-a")]
        let main = all[0].key
        let picked = AssistantSidebarGroups.directions(all, leaders: ["lead-a", "gone", "main", "lead-b"], main: main)
        #expect(picked.map(\.id) == ["lead-a", "lead-b"])
        #expect(AssistantSidebarGroups.directions(all, leaders: [], main: main).isEmpty)
    }

    /// The sidebar's Recent (#4873, #5195): the newest five chats whoever opened them (an Inbox item's, a channel's),
    /// never the main one, a direction (listed above it), the background supervisor or a scheduled task's chat (#6228:
    /// those have their own Scheduled Tasks entry); nothing when no chat is left.
    @Test func recentIsTheNewestFiveOfTheRest() throws {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        func s(_ id: String, hoursAgo: Double?, origin: String? = nil) throws -> Session {
            var o: [String: Any] = ["session_id": id, "machine_id": "hub", "status": "idle", "title": id, "assistant": true]
            if let origin { o["origin"] = origin }
            var x = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: o))
            x.updatedAt = hoursAgo.map { now.addingTimeInterval(-$0 * 3600) }
            return x
        }
        let all = [try s("main", hoursAgo: 0), try s("lead", hoursAgo: 0.5), try s("bg", hoursAgo: 0.1, origin: "task"),
                   try s("inbox", hoursAgo: 0.2, origin: "inbox"), try s("task", hoursAgo: 0.3, origin: "task"),
                   try s("a", hoursAgo: 1), try s("lark", hoursAgo: 2, origin: "lark_agent"), try s("wx", hoursAgo: 3, origin: "channel"),
                   try s("e2", hoursAgo: 5), try s("e1", hoursAgo: 5), try s("never", hoursAgo: nil)]
        let main = all[0].key
        let recent = AssistantSidebarGroups.recent(all, leaders: ["lead"], main: main, background: "bg")
        #expect(recent.map(\.sessionID) == ["inbox", "a", "lark", "wx", "e1"])
        let more = AssistantSidebarGroups.recent(all.filter { !["inbox", "task", "a"].contains($0.sessionID) }, leaders: ["lead"],
                                                 main: main, background: "bg")
        #expect(more.map(\.sessionID) == ["lark", "wx", "e1", "e2", "never"]) // equal times: by session id; no time: last
        // An ended direction comes back among the rest; a task-origin chat stays out even when the hub gives no background id.
        #expect(AssistantSidebarGroups.recent(all, leaders: [], main: main, background: "bg").map(\.sessionID) == ["inbox", "lead", "a", "lark", "wx"])
        #expect(AssistantSidebarGroups.recent(all, leaders: ["lead"], main: main, background: nil).map(\.sessionID).first == "inbox")
        #expect(AssistantSidebarGroups.recent(Array(all.prefix(3)), leaders: ["lead"], main: main, background: "bg").isEmpty)
        // Show Scheduled Task Chats (#8324): the background supervisor and the task's chat come back by time, still five,
        // and the main chat and the direction still stay out.
        #expect(AssistantSidebarGroups.recent(all, leaders: ["lead"], main: main, background: "bg", withTasks: true).map(\.sessionID)
                == ["bg", "inbox", "task", "a", "lark"])
    }

    /// Recent is the first five of one list (#28723): the rest of it, in its order, is what Forward To lists past Recent
    /// (Other Persona Chats), so the two never disagree on an order.
    @Test func recentIsTheFirstOfTheListForwardToContinues() throws {
        func s(_ id: String, hoursAgo: Double) throws -> Session {
            var x = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject:
                ["session_id": id, "machine_id": "hub", "status": "idle", "title": id, "assistant": true]))
            x.updatedAt = Date(timeIntervalSince1970: 1_800_000_000 - hoursAgo * 3600)
            return x
        }
        let all = try (0..<8).map { try s("c\($0)", hoursAgo: Double($0)) } + [try s("main", hoursAgo: 0)]
        let main = all.last?.key
        let list = AssistantSidebarGroups.ordered(all, leaders: ["c1"], main: main, background: nil, order: ["c6"])
        #expect(list.map(\.sessionID) == ["c6", "c0", "c2", "c3", "c4", "c5", "c7"], "the user's order first, then the newest; no main, no direction")
        #expect(AssistantSidebarGroups.recent(all, leaders: ["c1"], main: main, background: nil, order: ["c6"]).map(\.key)
                == list.prefix(AssistantSidebarGroups.defaultRecentLimit).map(\.key))
    }

    /// Recent's places follow the hub's `core/navigation.sidebar-conversations` placement limit (#28869), as the web
    /// reads it: none set keeps five, Compact Focus' 3 lists three, 0 lists every ordinary chat. Waiting, running and
    /// unread chats still take none of those places, and the attention limit stays the fixed five (#28606).
    @Test func recentFollowsThePlacementLimitAndTheAttentionLimitStays() throws {
        #expect(AssistantSidebarGroups.defaultRecentLimit == 5)
        #expect(AssistantSidebarGroups.recentLimit(placement: nil) == AssistantSidebarGroups.defaultRecentLimit)
        #expect(AssistantSidebarGroups.recentLimit(placement: 3) == 3)
        #expect(AssistantSidebarGroups.recentLimit(placement: 12) == 12)
        #expect(AssistantSidebarGroups.recentLimit(placement: 0) == Int.max, "0 means no limit, as on the web")
        #expect(AssistantSidebarGroups.recentLimit(placement: -1) == AssistantSidebarGroups.defaultRecentLimit)
        #expect(AssistantSidebarGroups.attentionLimit == 5)

        let now = Date(timeIntervalSince1970: 1_800_000_000)
        func s(_ id: String, _ minutesAgo: Double, _ state: String = "idle") throws -> Session {
            var x = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: [
                "session_id": id, "machine_id": "hub", "status": state == "working" ? "working" : "idle", "state": state,
                "title": id, "assistant": true, "origin": "user"
            ]))
            x.updatedAt = now.addingTimeInterval(-minutesAgo * 60)
            return x
        }
        let main = try s("main", 0)
        // six waiting, running or unread chats (one more than the attention limit) between eight plain ones
        let all = [main, try s("r1", 1, "working"), try s("p1", 2), try s("w1", 3, "needs_you"), try s("u1", 4, "unread"),
                   try s("p2", 5), try s("r2", 6, "working"), try s("p3", 7), try s("w2", 8, "needs_you"), try s("p4", 9),
                   try s("u2", 10, "unread"), try s("p5", 11), try s("p6", 12), try s("p7", 13), try s("p8", 14)]
        let ids = { (rows: [Session]) in rows.map(\.sessionID) }
        func plan(_ placement: Int?) -> AssistantSidebarGroups.Sections {
            AssistantSidebarGroups.sections(all, leaders: [], main: main.key, background: nil,
                                            recentLimit: AssistantSidebarGroups.recentLimit(placement: placement))
        }

        let unset = plan(nil)
        #expect(ids(unset.recent) == ["r1", "p1", "u1", "p2", "r2", "p3", "p4", "p5"])
        #expect(unset == AssistantSidebarGroups.sections(all, leaders: [], main: main.key, background: nil),
                "no placement limit draws what the sidebar drew before")
        #expect(ids(plan(3).recent) == ["r1", "p1", "u1", "p2", "r2", "p3"], "Compact Focus: three plain chats")
        #expect(ids(plan(0).recent) == ["r1", "p1", "u1", "p2", "r2", "p3", "p4", "p5", "p6", "p7", "p8"])
        #expect(ids(AssistantSidebarGroups.recent(all, leaders: [], main: main.key, background: nil, recentLimit: 3))
                == ids(plan(3).recent))

        // whatever Recent's places, the attention limit folds the same sixth chat at the end of Recent
        for placement in [nil, 3, 0] as [Int?] {
            let p = plan(placement)
            #expect(ids(p.waiting) == ["w1", "w2"], "placement \(String(describing: placement))")
            #expect(p.folded == [.unread: 1] && p.foldAt == .recent, "placement \(String(describing: placement))")
            #expect(!ids(p.recent).contains("u2"), "placement \(String(describing: placement))")
        }
    }

    /// Waiting for You and Recent (#28606, as on the web): the waiting chats above Recent; the running and unread ones
    /// in Recent, in its order; none of them takes one of Recent's five places. Together they show at most the limit,
    /// the waiting ones first, then in Recent's order; the rest fold into one row, under Waiting for You when the limit
    /// reaches into it, else at the end of Recent; a tap shows them where they belong.
    @Test func waitingRunningAndUnreadTakeNoneOfRecentsPlacesUpToTheLimit() throws {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        func s(_ id: String, _ minutesAgo: Double, _ state: String = "idle", awaits: Bool = false) throws -> Session {
            var o: [String: Any] = ["session_id": id, "machine_id": "hub", "status": state == "working" ? "working" : "idle",
                                    "state": state, "title": id, "assistant": true, "origin": "user"]
            if awaits { o["awaits_reply"] = true }
            var x = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: o))
            x.updatedAt = now.addingTimeInterval(-minutesAgo * 60)
            return x
        }
        let main = try s("main", 0)
        // newest first: running r…, waiting w1 / a1, unread u…, and plain chats p1 … p7 between them
        let all = [main, try s("r1", 1, "working"), try s("p1", 2), try s("w1", 3, "needs_you"), try s("u1", 4, "unread"),
                   try s("p2", 5), try s("r2", 6, "working"), try s("a1", 7, awaits: true), try s("p3", 8), try s("p4", 9),
                   try s("u2", 10, "unread"), try s("p5", 11), try s("p6", 12), try s("r3", 13, "working"), try s("p7", 14)]
        let ids = { (rows: [Session]) in rows.map(\.sessionID) }
        func plan(limit: Int, open: Bool = false) -> AssistantSidebarGroups.Sections {
            AssistantSidebarGroups.sections(all, leaders: [], main: main.key, background: nil, limit: limit, open: open)
        }

        let roomy = plan(limit: 99)
        #expect(ids(roomy.waiting) == ["w1", "a1"])
        #expect(ids(roomy.recent) == ["r1", "p1", "u1", "p2", "r2", "p3", "p4", "u2", "p5", "r3"])
        #expect(roomy.folded.isEmpty && roomy.foldAt == nil)
        #expect(ids(AssistantSidebarGroups.recent(all, leaders: [], main: main.key, background: nil))
                == ids(AssistantSidebarGroups.sections(all, leaders: [], main: main.key, background: nil).recent))

        // 7 of them, a limit of 4: both waiting, then r1 and u1 in Recent's order; r2, u2 and r3 fold, at Recent's end,
        // and take none of its five places either
        let tight = plan(limit: 4)
        #expect(ids(tight.waiting) == ["w1", "a1"])
        #expect(ids(tight.recent) == ["r1", "p1", "u1", "p2", "p3", "p4", "p5"])
        #expect(tight.folded == [.running: 2, .unread: 1])
        #expect(tight.foldAt == .recent)
        // open, every one shows where it belongs; the row still knows what it folds and stays where it was
        let open = plan(limit: 4, open: true)
        #expect(ids(open.waiting) == ["w1", "a1"] && ids(open.recent) == ids(roomy.recent))
        #expect(open.folded == tight.folded && open.foldAt == .recent)

        // more waiting than the limit: the row ends Waiting for You, and every running and unread one waits behind it
        let waiting = plan(limit: 1)
        #expect(ids(waiting.waiting) == ["w1"])
        #expect(ids(waiting.recent) == ["p1", "p2", "p3", "p4", "p5"])
        #expect(waiting.foldAt == .waiting)
        #expect(waiting.folded == [.waiting: 1, .running: 3, .unread: 2])
        #expect(AssistantSidebarGroups.attentionLimit == 5)

        // at every limit, what folds is what is past it, each chat counted once under one kind
        let attention = ids(roomy.waiting).count + roomy.recent.filter { AssistantSidebarGroups.attention(of: $0) != nil }.count
        for limit in 0...8 {
            let p = plan(limit: limit)
            let folded = p.folded.values.reduce(0, +)
            #expect(folded == max(0, attention - limit), "limit \(limit)")
            #expect(p.waiting.count + p.recent.filter { AssistantSidebarGroups.attention(of: $0) != nil }.count + folded == attention, "limit \(limit)")
            #expect((p.foldAt == nil) == (folded == 0), "limit \(limit)")
        }
    }

    /// The fold row's total is the sum of the kinds it names (#28606), for one kind and for several, in every mix: the
    /// first number in its words is the total, and the ones after it are each kind's count, in its order.
    @Test func attentionFoldRowTotalIsTheSumOfItsKinds() {
        let numbers = { (text: String) in text.split(whereSeparator: { !$0.isNumber }).compactMap { Int($0) } }
        for w in 0...3 { for r in 0...3 { for u in 0...3 where w + r + u > 0 {
            var folded: [AssistantSidebarGroups.Attention: Int] = [:]
            if w > 0 { folded[.waiting] = w }
            if r > 0 { folded[.running] = r }
            if u > 0 { folded[.unread] = u }
            let shown = numbers(AssistantSidebarGroups.Attention.foldedText(folded))
            let parts = [w, r, u].filter { $0 > 0 }
            #expect(shown.first == w + r + u, "\(folded)")
            #expect(parts.count == 1 ? shown.count == 1 : Array(shown.dropFirst()) == parts, "\(folded)")
        } } }
    }

    /// The fold row names how many it holds and of which kinds (#28606).
    @Test func attentionFoldRowNamesWhatItHolds() {
        let one = AssistantSidebarGroups.Attention.foldedText([.running: 3])
        #expect(one == String(localized: "\(3) more running [Assistant Sidebar f54ff7]"))
        let mixed = AssistantSidebarGroups.Attention.foldedText([.unread: 2, .waiting: 1])
        let parts = [String(localized: "\(1) waiting for you [Assistant Sidebar f33b5b]"),
                     String(localized: "\(2) unread [Assistant Sidebar dc1b1a]")].joined(separator: String(localized: ", [List Separator]"))
        #expect(mixed == String(localized: "\(3) more: \(parts) [Assistant Sidebar 4b11bf]"))
        #expect(mixed.contains("3") && mixed.contains("1") && mixed.contains("2"))
    }

    /// A scheduled task's chat the hub does not mark with an origin yet is still known from the tasks and runs
    /// (#2838, #6228): it leaves Recent the same way an `origin == "task"` chat does.
    @Test func recentLeavesOutTaskChatsKnownFromTheTasks() throws {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        func s(_ id: String, hoursAgo: Double, origin: String? = nil) throws -> Session {
            var o: [String: Any] = ["session_id": id, "machine_id": "hub", "status": "idle", "title": id, "assistant": true]
            if let origin { o["origin"] = origin }
            var x = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: o))
            x.updatedAt = now.addingTimeInterval(-hoursAgo * 3600)
            return x
        }
        let all = [try s("main", hoursAgo: 0), try s("taskrun", hoursAgo: 0.1), try s("mine", hoursAgo: 1, origin: "user")]
        let main = all[0].key
        var task = APIClient.ScheduledTask(id: "t1", title: "日报", prompt: "p", repeats: .daily)
        task.runSessionID = "taskrun"
        let known = AssistantTaskChats(tasks: [task], runs: [])
        #expect(AssistantSidebarGroups.recent(all, leaders: [], main: main, background: nil, tasks: known).map(\.sessionID) == ["mine"])
        // with Show Scheduled Task Chats on (#8324) it is back, by time
        #expect(AssistantSidebarGroups.recent(all, leaders: [], main: main, background: nil, tasks: known, withTasks: true).map(\.sessionID)
                == ["taskrun", "mine"])
        // without the tasks knowledge, an unmarked chat lists as any other (older hubs behave as before)
        #expect(AssistantSidebarGroups.recent(all, leaders: [], main: main, background: nil).map(\.sessionID) == ["taskrun", "mine"])
    }

    /// Show Scheduled Task Chats (#8324) is the hub's: off until it says on, nil (no switch) from a hub without it, and a
    /// write sends only that field.
    @Test func recentTaskChatsSettingDecodesAndWritesAlone() throws {
        func decode(_ json: String) throws -> APIClient.AssistantState {
            try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(json.utf8))
        }
        let old = try decode(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[]}"#)
        #expect(old.recentTaskChats == nil)
        let on = try decode(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[],"recent_task_chats":true}"#)
        #expect(on.recentTaskChats == true)
        let body = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(recentTaskChats: true))) as? [String: Any]
        #expect(body?.count == 1 && body?["recent_task_chats"] as? Bool == true)
        let other = try JSONSerialization.jsonObject(with: JSONEncoder().encode(APIClient.AssistantConfigBody(timezone: "UTC"))) as? [String: Any]
        #expect(other?["recent_task_chats"] == nil)
    }

    /// A direction's name comes from GET /api/v1/assistant/leaders: current ones with a name only.
    @Test func directionNamesSkipEndedAndBlank() {
        let names = APIClient.directionNames([
            .init(id: "a", name: "Product", ended: nil),
            .init(id: "b", name: "  ", ended: nil),
            .init(id: "c", name: "Old", ended: true),
            .init(id: "", name: "Nobody", ended: nil),
        ])
        #expect(names == ["a": "Product"])
    }

    /// A drag to the right on something that scrolls sideways and is not at its left edge scrolls it, not the sidebar.
    @Test @MainActor func sidewaysScrollersGoFirst() {
        let root = UIView(frame: CGRect(x: 0, y: 0, width: 400, height: 800))
        let code = UIScrollView(frame: CGRect(x: 0, y: 100, width: 400, height: 100))
        code.contentSize = CGSize(width: 1200, height: 100)
        let line = UIView(frame: CGRect(x: 0, y: 0, width: 1200, height: 100))
        code.addSubview(line)
        root.addSubview(code)
        let list = UIScrollView(frame: CGRect(x: 0, y: 300, width: 400, height: 400)) // scrolls only up and down
        list.contentSize = CGSize(width: 400, height: 4000)
        root.addSubview(list)
        let here = CGPoint(x: 200, y: 150)
        #expect(!DrawerPan.Coordinator.sidewaysScroller(at: here, in: root, towardsRight: false)) // at its left edge: the sidebar may open
        code.contentOffset.x = 300
        #expect(DrawerPan.Coordinator.sidewaysScroller(at: here, in: root, towardsRight: false))
        #expect(!DrawerPan.Coordinator.sidewaysScroller(at: CGPoint(x: 200, y: 500), in: root, towardsRight: false))
        // A drag to the left (the shell's page to Agents) scrolls it on while it has more to the right, and pages at its end.
        #expect(DrawerPan.Coordinator.sidewaysScroller(at: here, in: root, towardsRight: true))
        code.contentOffset.x = 800
        #expect(!DrawerPan.Coordinator.sidewaysScroller(at: here, in: root, towardsRight: true))
        #expect(!DrawerPan.Coordinator.sidewaysScroller(at: CGPoint(x: 200, y: 500), in: root, towardsRight: true))
    }

    /// The open sidebar's own strip (the Agents filters) scrolls while it has room the way the finger pulls it (#50349).
    /// At an end, where it fits, and on the page card beside the sidebar the drag stays the drawer's.
    @Test @MainActor func theOpenDrawerLetsItsFiltersScrollFirst() {
        let root = UIView(frame: CGRect(x: 0, y: 0, width: 400, height: 800))
        let sidebar = UIView(frame: CGRect(x: 0, y: 0, width: 320, height: 800))
        let filters = UIScrollView(frame: CGRect(x: 20, y: 100, width: 240, height: 44))
        filters.contentSize = CGSize(width: 400, height: 44)
        filters.addSubview(UIView(frame: CGRect(x: 0, y: 0, width: 400, height: 44)))
        let row = UICollectionViewCell(frame: CGRect(x: 0, y: 200, width: 320, height: 60))
        row.contentView.addSubview(SwipeRowMark.Marker())
        let wide = UIScrollView(frame: CGRect(x: 320, y: 0, width: 400, height: 800)) // the page's, with no layer over it
        wide.contentSize = CGSize(width: 1200, height: 800)
        for v in [filters, row] { sidebar.addSubview(v) }
        for v in [sidebar, wide] { root.addSubview(v) }
        let drawer = AssistantDrawer()
        drawer.sidebarView = sidebar
        drawer.progress = 1
        let pan = DrawerPan.Coordinator(drawer: drawer)
        func refusal(_ x: CGFloat, _ y: CGFloat, dx: CGFloat, dy: CGFloat = 4) -> String? {
            pan.openRefusal(from: CGPoint(x: x, y: y), dx: dx, dy: dy, in: root)
        }

        // At its start: on to the left, nothing to the right.
        #expect(refusal(100, 120, dx: -20) == "sideways scroller")
        #expect(refusal(100, 120, dx: 20) == nil)
        filters.contentOffset.x = 80
        #expect(refusal(100, 120, dx: -20) == "sideways scroller")
        #expect(refusal(100, 120, dx: 20) == "sideways scroller")
        filters.contentOffset.x = 160 // its end: a drag to the left closes the sidebar
        #expect(refusal(100, 120, dx: -20) == nil)
        #expect(refusal(100, 120, dx: 20) == "sideways scroller")
        filters.contentOffset.x = 0
        filters.contentSize.width = 240 // every filter fits
        #expect(refusal(100, 120, dx: -20) == nil)

        #expect(DrawerPan.Coordinator.sidewaysScroller(at: CGPoint(x: 360, y: 120), in: root, towardsRight: true))
        #expect(refusal(360, 120, dx: -20) == nil, "the page's own scroller kept the drag that closes the sidebar")
        #expect(refusal(100, 230, dx: -20) == "a row's swipe")
        #expect(refusal(100, 230, dx: 20) == "a row's swipe")
        #expect(refusal(100, 500, dx: -20) == nil)
        #expect(refusal(100, 120, dx: -20, dy: 30) == "direction")
    }

    /// Test double whose class name matches UIKit's native `UISwipeActionPullView` family without private API calls.
    private final class StubSwipeActionPullView: UIView {}

    /// Test double that records whether `isEditing` was toggled to reset a `UICollectionView`'s swipe occurrence.
    private final class SwipeResetTrackingCollectionView: UICollectionView {
        var editingTransitions: [Bool] = []

        override var isEditing: Bool {
            didSet { editingTransitions.append(isEditing) }
        }
    }

    /// Every open drawer mode lets swipeable rows both reveal (`dx < 0`) and dismiss (`dx > 0`) their native
    /// Archive action, yields touches on revealed swipe-action pull views and lists with an open swipe action,
    /// never blocks non-pan dismissal/tap recognizers, and still closes on leftward drags outside swipe rows.
    @Test @MainActor func openDrawerYieldsRowSwipeDismissAndPullViewAcrossModes() {
        let root = UIView(frame: CGRect(x: 0, y: 0, width: 400, height: 800))
        let sidebar = UIView(frame: CGRect(x: 0, y: 0, width: 320, height: 800))
        let list = UICollectionView(frame: CGRect(x: 0, y: 60, width: 320, height: 700),
                                    collectionViewLayout: UICollectionViewFlowLayout())
        let swipeRow = UICollectionViewCell(frame: CGRect(x: 0, y: 40, width: 240, height: 56))
        swipeRow.contentView.addSubview(SwipeRowMark.Marker())
        let plainRow = UICollectionViewCell(frame: CGRect(x: 0, y: 120, width: 320, height: 56))
        let pullView = StubSwipeActionPullView(frame: CGRect(x: 240, y: 40, width: 80, height: 56))
        let archiveButton = UIButton(frame: pullView.bounds)
        pullView.addSubview(archiveButton)
        let pageCard = UIView(frame: CGRect(x: 320, y: 0, width: 80, height: 800))

        list.addSubview(swipeRow)
        list.addSubview(plainRow)
        sidebar.addSubview(list)
        root.addSubview(sidebar)
        root.addSubview(pageCard)

        let swipeRowPoint = CGPoint(x: 100, y: 128) // inside swipeRow
        let pullButtonPoint = CGPoint(x: 280, y: 128) // inside pullView / archiveButton
        let plainRowPoint = CGPoint(x: 100, y: 208) // inside plainRow
        let emptyListPoint = CGPoint(x: 100, y: 420) // inside list, outside cells
        let pageCardPoint = CGPoint(x: 360, y: 208) // outside sidebar/list

        let modes: [(name: String, configure: (AssistantDrawer) -> Void)] = [
            ("ordinary", { _ in }),
            ("inPlace", { $0.inPlace = true }),
            ("history", { $0.history = true }),
            ("codexTrailing", { $0.codexOverlay = true; $0.codexOverlayOnLeading = false }),
            ("codexLeading", { $0.codexOverlay = true; $0.codexOverlayOnLeading = true }),
        ]

        for mode in modes {
            pullView.removeFromSuperview()

            let drawer = AssistantDrawer()
            mode.configure(drawer)
            drawer.sidebarView = sidebar
            drawer.progress = 1
            let pan = DrawerPan.Coordinator(drawer: drawer)

            // Resting state (no open swipe action): marked row owns both reveal (dx < 0) and dismiss (dx > 0);
            // unmarked rows and empty list areas still allow leftward drag to close the drawer.
            #expect(!DrawerPan.Coordinator.hasOpenSwipeAction(at: emptyListPoint, in: root), "\(mode.name)")
            #expect(pan.openRefusal(from: swipeRowPoint, dx: -20, dy: 2, in: root) == "a row's swipe", "\(mode.name)")
            #expect(pan.openRefusal(from: swipeRowPoint, dx: 20, dy: 2, in: root) == "a row's swipe", "\(mode.name)")
            #expect(pan.openRefusal(from: plainRowPoint, dx: -20, dy: 2, in: root) == nil, "\(mode.name)")
            #expect(pan.openRefusal(from: emptyListPoint, dx: -20, dy: 2, in: root) == nil, "\(mode.name)")
            #expect(pan.openRefusal(from: pageCardPoint, dx: -20, dy: 2, in: root) == nil, "\(mode.name)")

            // Revealed Archive button (`UISwipeActionPullView` sibling of cell): both dragging on the button
            // and dragging inside the list yield to the swipe controller, while dragging the page card still closes.
            list.addSubview(pullView)
            #expect(DrawerPan.Coordinator.onSwipeRow(at: pullButtonPoint, in: root), "\(mode.name)")
            #expect(DrawerPan.Coordinator.hasOpenSwipeAction(at: plainRowPoint, in: root), "\(mode.name)")
            #expect(pan.openRefusal(from: pullButtonPoint, dx: 20, dy: 2, in: root) == "a row's swipe", "\(mode.name)")
            #expect(pan.openRefusal(from: pullButtonPoint, dx: -20, dy: 2, in: root) == "a row's swipe", "\(mode.name)")
            #expect(pan.openRefusal(from: plainRowPoint, dx: 20, dy: 2, in: root) == "a row's swipe", "\(mode.name)")
            #expect(pan.openRefusal(from: emptyListPoint, dx: -20, dy: 2, in: root) == "a row's swipe", "\(mode.name)")
            #expect(pan.openRefusal(from: pageCardPoint, dx: -20, dy: 2, in: root) == nil, "\(mode.name)")

            // Hidden pull view must not keep blocking drawer close.
            pullView.isHidden = true
            #expect(!DrawerPan.Coordinator.hasOpenSwipeAction(at: emptyListPoint, in: root), "\(mode.name)")
            #expect(pan.openRefusal(from: emptyListPoint, dx: -20, dy: 2, in: root) == nil, "\(mode.name)")
            pullView.isHidden = false

            // Non-pan recognizers (native tap-to-dismiss and Archive button taps) never wait for DrawerPan.
            let drawerGesture = DrawerPan.Recognizer()
            let swipePan = UIPanGestureRecognizer()
            let tapDismiss = UITapGestureRecognizer()
            list.addGestureRecognizer(swipePan)
            list.addGestureRecognizer(tapDismiss)
            #expect(pan.gestureRecognizer(drawerGesture, shouldBeRequiredToFailBy: swipePan), "\(mode.name)")
            #expect(!pan.gestureRecognizer(drawerGesture, shouldBeRequiredToFailBy: tapDismiss), "\(mode.name)")
            list.removeGestureRecognizer(swipePan)
            list.removeGestureRecognizer(tapDismiss)
        }
    }

    /// Closing a drawer automatically clears any open swipe action inside its hidden `sidebarView` so reopening
    /// never shows a stuck Archive button, and leaves idle lists untouched.
    @Test @MainActor func closingDrawerDismissesOpenSwipeActionsInSidebarLists() {
        let sidebar = UIView(frame: CGRect(x: 0, y: 0, width: 320, height: 700))
        let collection = SwipeResetTrackingCollectionView(
            frame: CGRect(x: 0, y: 0, width: 320, height: 350),
            collectionViewLayout: UICollectionViewFlowLayout()
        )
        let table = UITableView(frame: CGRect(x: 0, y: 350, width: 320, height: 350))
        sidebar.addSubview(collection)
        sidebar.addSubview(table)

        let drawer = AssistantDrawer()
        drawer.codexOverlay = true
        drawer.reduceMotion = true
        drawer.sidebarView = sidebar

        // Closing when no swipe action is open does not touch collection editing state.
        drawer.open()
        drawer.close()
        #expect(collection.editingTransitions.isEmpty)
        #expect(!table.isEditing)

        // Closing with an open swipe action resets both UICollectionView and UITableView cleanly.
        drawer.open()
        let pullView = StubSwipeActionPullView(frame: CGRect(x: 240, y: 20, width: 80, height: 56))
        collection.addSubview(pullView)
        table.setEditing(true, animated: false)
        #expect(DrawerPan.Coordinator.hasOpenSwipeAction(in: collection))
        #expect(DrawerPan.Coordinator.hasOpenSwipeAction(in: table))

        drawer.close()
        #expect(!drawer.isOut)
        #expect(collection.editingTransitions == [true, false])
        #expect(!collection.isEditing)
        #expect(!table.isEditing)
    }

    /// On an iPad the chat's scroll views run on under the sidebar, inset by it on their left: a table wider than what
    /// shows of it scrolls, though not wider than its bounds (#5737).
    @Test @MainActor func aSidewaysScrollerInsetUnderTheSidebar() {
        let root = UIView(frame: CGRect(x: 0, y: 0, width: 820, height: 800))
        let table = UIScrollView(frame: CGRect(x: 32, y: 100, width: 788, height: 100))
        table.contentInset.left = 372
        table.contentSize = CGSize(width: 751, height: 100)
        table.contentOffset.x = -372
        table.addSubview(UIView(frame: CGRect(x: 0, y: 0, width: 751, height: 100)))
        root.addSubview(table)
        let here = CGPoint(x: 615, y: 150)
        #expect(DrawerPan.Coordinator.sidewaysScroller(at: here, in: root, towardsRight: true))
        table.contentOffset.x = 751 - 788 // at its right end
        #expect(!DrawerPan.Coordinator.sidewaysScroller(at: here, in: root, towardsRight: true))
        table.contentSize.width = 300 // fits in what shows: nothing to scroll
        table.contentOffset.x = -372
        #expect(!DrawerPan.Coordinator.sidewaysScroller(at: here, in: root, towardsRight: true))
    }

    /// The shell's strip: on Assistant a drag to the left pages (to the right is the drawer's), on Agents a drag to the right.
    @Test @MainActor func stripDirection() {
        let pager = ShellPager()
        #expect(DrawerPan.Coordinator.pages(pager: pager, dx: -20))
        #expect(!DrawerPan.Coordinator.pages(pager: pager, dx: 20))
        pager.slide(to: 1, animated: false)
        #expect(DrawerPan.Coordinator.pages(pager: pager, dx: 20))
        #expect(!DrawerPan.Coordinator.pages(pager: pager, dx: -20))
    }

    /// The pager lets go like the drawer: a flick goes its way, otherwise past half way.
    @Test @MainActor func pagerSettles() {
        let pager = ShellPager()
        pager.width = 400
        var landed: [Int] = []
        pager.settled = { landed.append($0) }
        pager.dragBegan()
        pager.drag(-120) // 30% towards Agents, slowly: back
        pager.letGo(velocity: -50)
        #expect(landed.isEmpty)
        pager.dragBegan()
        pager.drag(-120) // the same, flicked: over
        pager.letGo(velocity: -800)
        #expect(landed == [1])
        pager.slide(to: 1, animated: false)
        pager.dragBegan()
        pager.drag(240) // 60% back towards Assistant
        pager.letGo(velocity: 0)
        #expect(landed == [1, 0])
    }

    @Test func inSessionSubagentsDoNotHideSingleAgentShortcut() {
        #expect(SidebarConversationTaskPresentation.isInSessionSubagent("parent@sub-1"))
        #expect(!SidebarConversationTaskPresentation.isInSessionSubagent("plain-session"))
        #expect(!SidebarConversationTaskPresentation.isInSessionSubagent("@leading"))
        #expect(!SidebarConversationTaskPresentation.isInSessionSubagent("trailing@"))

        let sub = DirectionTree.AgentNode(machineID: "mac", sessionID: "parent@sub-1", state: "working")
        let parentWithSub = DirectionTree.AgentNode(machineID: "mac", sessionID: "parent", state: "idle", children: [sub])
        let task = DirectionTree.TaskNode(id: "t-sub", title: "With Subagent", state: .review, agents: [parentWithSub])

        let single = SidebarConversationTaskPresentation.singleAgent(task)
        #expect(single?.sessionID == "parent")
        #expect(single?.children.isEmpty == true)
        #expect(!SidebarConversationTaskPresentation.hasMultipleEffectiveAgents(task))
        #expect(SidebarConversationTaskPresentation.effectiveAgentLines(task).map(\.node.sessionID) == ["parent"])
        #expect(SidebarConversationTaskPresentation.primaryAgent(task)?.sessionID == "parent")
    }

    @Test func primaryAgentPicksMostActiveOrLatestAcrossMultiAgentTodo() throws {
        func makeSession(_ id: String, state: String, updated: TimeInterval) throws -> Session {
            var s = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: [
                "machine_id": "mac", "session_id": id, "status": state == "working" ? "working" : "idle", "state": state
            ]))
            s.updatedAt = Date(timeIntervalSince1970: updated)
            return s
        }
        let oldAgent = DirectionTree.AgentNode(machineID: "mac", sessionID: "agy-old", state: "idle", children: [
            DirectionTree.AgentNode(machineID: "mac", sessionID: "agy-old@research", state: "working")
        ])
        let newAgent = DirectionTree.AgentNode(machineID: "mac", sessionID: "agy-new", state: "idle")
        let task = DirectionTree.TaskNode(id: "t-handoff", title: "Handoff Task", state: .review, agents: [oldAgent, newAgent])

        // Multi-agent task still exposes hasMultipleEffectiveAgents == true AND a direct primaryAgent (no unfolding needed).
        #expect(SidebarConversationTaskPresentation.singleAgent(task) == nil)
        #expect(SidebarConversationTaskPresentation.hasMultipleEffectiveAgents(task))
        #expect(SidebarConversationTaskPresentation.effectiveAgentLines(task).map(\.node.sessionID) == ["agy-old", "agy-new"])

        // Tie on idle state: newer updatedAt wins.
        let sessionsByUpdated: [String: Session] = [
            "agy-old": try makeSession("agy-old", state: "idle", updated: 100),
            "agy-new": try makeSession("agy-new", state: "idle", updated: 200)
        ]
        #expect(SidebarConversationTaskPresentation.primaryAgent(task) { sessionsByUpdated[$0.sessionID] }?.sessionID == "agy-new")

        // State priority: working beats idle even if older.
        let sessionsWorking: [String: Session] = [
            "agy-old": try makeSession("agy-old", state: "working", updated: 100),
            "agy-new": try makeSession("agy-new", state: "idle", updated: 200)
        ]
        #expect(SidebarConversationTaskPresentation.primaryAgent(task) { sessionsWorking[$0.sessionID] }?.sessionID == "agy-old")

        // State priority: needsYou beats working.
        let sessionsNeedsYou: [String: Session] = [
            "agy-old": try makeSession("agy-old", state: "working", updated: 300),
            "agy-new": try makeSession("agy-new", state: "needs_you", updated: 100)
        ]
        #expect(SidebarConversationTaskPresentation.primaryAgent(task) { sessionsNeedsYou[$0.sessionID] }?.sessionID == "agy-new")

        // Without live sessions, later wire entry breaks equal-state tie.
        #expect(SidebarConversationTaskPresentation.primaryAgent(task)?.sessionID == "agy-new")
    }

    @Test func unifiedCapsuleTopBarGatesAndSubtitleFormatting() throws {
        // Both expanded regular screens and compact outer single-screen displays use the unified capsule top bar.
        #expect(AssistantTopBar.usesMoshiBar(sidebarIsColumn: true))
        #expect(AssistantTopBar.usesMoshiBar(sidebarIsColumn: false))

        // Pure percentage helper never prepends "left" / 「还剩」, while ContextUsage.label keeps its existing full wording.
        let usage = try #require(ContextUsage(tokens: 22_000, window: 200_000))
        #expect(usage.percentLabel == "89%")
        #expect(!usage.percentLabel.contains("还剩"))
        #expect(!usage.percentLabel.contains("left"))

        // Persona capsule subtitle omits model name (already shown in composer) and keeps pure percentage.
        let workingLine = AssistantTopBar.regularSubtitle(
            state: .working,
            machineName: "Mac mini",
            contextPercent: usage.percentLabel
        )
        #expect(workingLine.contains("Mac mini"))
        #expect(workingLine.contains("89%"))
        #expect(!workingLine.contains("还剩"))
        #expect(!workingLine.contains("left"))
        #expect(workingLine.components(separatedBy: " · ").count == 3)

        let idleLine = AssistantTopBar.regularSubtitle(
            state: .idle,
            machineName: "Mac mini",
            contextPercent: usage.percentLabel
        )
        #expect(idleLine == "Mac mini · 89%")

        let emptyLine = AssistantTopBar.regularSubtitle(state: .idle, machineName: "  ", contextPercent: "")
        #expect(emptyLine.isEmpty)

        // Agent capsule subtitle keeps working state, location/branch, pure percentage, and optional model fallback.
        let agentWorking = ConversationTopBarSubtitle.agent(
            stateWords: "工作中 3 分钟",
            quietState: false,
            locationParts: ["Mac mini", "persona", "feat/duo-web-ui-parity"],
            contextPercent: "89%",
            modelName: nil
        )
        #expect(agentWorking == "工作中 3 分钟 · Mac mini · persona · feat/duo-web-ui-parity · 89%")

        let agentIdle = ConversationTopBarSubtitle.agent(
            stateWords: "已读",
            quietState: true,
            locationParts: ["Mac mini", "persona"],
            contextPercent: "74%",
            modelName: nil
        )
        #expect(agentIdle == "Mac mini · persona · 74%")

        let agentViewOnly = ConversationTopBarSubtitle.agent(
            stateWords: "未运行",
            quietState: true,
            locationParts: ["Mac mini", "persona"],
            contextPercent: "62%",
            modelName: "Opus"
        )
        #expect(agentViewOnly == "Mac mini · persona · Opus · 62%")

        let agentQuietFallback = ConversationTopBarSubtitle.agent(
            stateWords: "已读",
            quietState: true,
            locationParts: [],
            contextPercent: nil,
            modelName: nil
        )
        #expect(agentQuietFallback == "已读")
    }

    @Test func streamlinedStatusBarHidesWhenEmptyAndDropsDuplicatedControls() throws {
        // Idle chat with no backing to-do hides completely.
        #expect(!ChatAgentStatusBar.shouldShow(
            hasBackingTodo: false, isWorking: false, hasSteerToggle: false
        ))
        // Working chat without steer support still hides completely (no duplicate "Working…" status text).
        #expect(!ChatAgentStatusBar.shouldShow(
            hasBackingTodo: false, isWorking: true, hasSteerToggle: false
        ))
        // Idle chat with steer capability stays hidden until actively working.
        #expect(!ChatAgentStatusBar.shouldShow(
            hasBackingTodo: false, isWorking: false, hasSteerToggle: true
        ))
        // Working chat with steer capability shows the Steer/Queue toggle.
        #expect(ChatAgentStatusBar.shouldShow(
            hasBackingTodo: false, isWorking: true, hasSteerToggle: true
        ))
        // Backing to-do link shows on its own.
        #expect(ChatAgentStatusBar.shouldShow(
            hasBackingTodo: true, isWorking: false, hasSteerToggle: false
        ))

        // Guard against regressing removed/duplicated controls back into ChatAgentStatusBar.
        let appleRoot = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let splitSource = try String(contentsOf: appleRoot.appending(path: "Persona/Views/Chat/ChatWorkspaceSplit.swift"), encoding: .utf8)
        #expect(!splitSource.contains("status-bar-search"))
        #expect(!splitSource.contains("status-bar-context"))
        #expect(!splitSource.contains("status-bar-pane-"))
        #expect(!splitSource.contains("status-bar-permission-mode"))
        #expect(splitSource.contains("status-bar-steer-toggle"))
        #expect(splitSource.contains("chat-backing-todo-chip"))

        // Guard unified capsule usage, compact height, and opaque full-height header fog across Persona and Agent headers.
        let topBarSource = try String(contentsOf: appleRoot.appending(path: "Persona/Views/Assistant/AssistantTopBar.swift"), encoding: .utf8)
        #expect(topBarSource.contains("ConversationCapsuleTopBar("))
        #expect(!topBarSource.contains("assistant-top-share"))
        #expect(topBarSource.contains("BarFog(solid: nil, fade: Theme.Space.l, opaqueSolid: true)"))
        #expect(AssistantTopBar.height == 58)

        // Persona capsule keeps the center purely two lines (no chevron or outer Menu) and places the
        // conversation menu in the trailing circular `•••` button aligned with the Agent capsule top bar.
        let centerStart = try #require(topBarSource.range(of: "private func moshiCenter()"))
        let trailingStart = try #require(topBarSource.range(of: "private func moshiTrailing(compact: Bool)"))
        let classicStart = try #require(topBarSource.range(of: "private var compactClassicBar:"))
        let centerBody = String(topBarSource[centerStart.lowerBound..<trailingStart.lowerBound])
        let trailingBody = String(topBarSource[trailingStart.lowerBound..<classicStart.lowerBound])
        #expect(!centerBody.contains("AssistantTopBarMenuView"))
        #expect(!centerBody.contains("Theme.Icon.expand"))
        #expect(centerBody.contains("accessibilityIdentifier(\"persona-avatar\")"))
        #expect(trailingBody.contains("AssistantTopBarMenuView(bar: self, link: link)"))
        #expect(trailingBody.contains("ConversationTopBarCircleLabel(symbol: Theme.Icon.more)"))
        #expect(trailingBody.contains("accessibilityIdentifier(\"assistant-top-more\")"))
        #expect(trailingBody.contains(".connectionDetails($showLink)"))

        // Sidebar grid tiles reuse the opaque high-contrast `TabBarCount` badge instead of translucent accentTint.
        let sidebarSource = try String(contentsOf: appleRoot.appending(path: "Persona/Views/Assistant/AssistantSidebarSupportingViews.swift"), encoding: .utf8)
        let tileStart = try #require(sidebarSource.range(of: "private func duoGridTile("))
        let tileEnd = try #require(sidebarSource.range(of: "private func duoGridMoreMenu("))
        let tileBody = String(sidebarSource[tileStart.lowerBound..<tileEnd.lowerBound])
        #expect(tileBody.contains("TabBarCount(count: badge, ring: UnifiedSidebar.columnColor)"))
        #expect(tileBody.contains(".tabBarBadgeSpot()"))
        #expect(tileBody.contains(".allowsHitTesting(false)"))
        #expect(!tileBody.contains("Theme.accentTint"))

        let capsuleSource = try String(contentsOf: appleRoot.appending(path: "Persona/Views/Chat/ConversationCapsuleTopBar.swift"), encoding: .utf8)
        #expect(capsuleSource.contains("Theme.Size.avatarXL"))

        let chatSource = try String(contentsOf: appleRoot.appending(path: "Persona/Views/Chat/ChatView.swift"), encoding: .utf8)
            + "\n"
            + (try String(contentsOf: appleRoot.appending(path: "Persona/Views/Chat/ChatHeaderBar.swift"), encoding: .utf8))
            + "\n"
            + (try String(contentsOf: appleRoot.appending(path: "Persona/Views/Chat/ChatChromeModifiers.swift"), encoding: .utf8))
        #expect(chatSource.contains("ConversationCapsuleTopBar("))
        #expect(chatSource.contains("sideHeaderCapsule()"))
        #expect(chatSource.contains("devCapsuleSubtitle("))
        #expect(chatSource.contains("opaqueSolid: !composerTyping"))
        #expect(chatSource.contains("DuoColumnTopFog(surfaceColor: Theme.pageBackground, solid: nil, fade: Theme.Space.xl, opaqueSolid: true)"))
        #expect(!chatSource.contains(".safeAreaPadding(.top, pinsSideTop"))
    }

    @Test func duoTopFogCoversFullHeaderHeightAndEffectiveHeaderRoomPreventsOverlap() {
        // Dynamic solid height (`explicitSolid == nil`) covers full safe area + entire header (capsule + SiblingTabs).
        let multiRow = DuoColumnTopFog.metrics(safeTop: 18, viewHeight: 112, explicitSolid: nil, fade: Theme.Space.xl)
        #expect(multiRow.solidHeight == 130)
        #expect(multiRow.totalHeight == 130 + Theme.Space.xl)
        #expect(multiRow.solidStop == 130 / (130 + Theme.Space.xl))

        // Explicit solid height (e.g., compact typing fog) overrides view height cleanly.
        let typing = DuoColumnTopFog.metrics(safeTop: 0, viewHeight: 40, explicitSolid: Theme.Space.xs, fade: Theme.Space.l)
        #expect(typing.solidHeight == Theme.Space.xs)
        #expect(typing.totalHeight == Theme.Space.xs + Theme.Space.l)

        // Agent sideHeader clearance reserves full measured height (capsule + SiblingTabs + GoalBar) and has a safe
        // pre-measurement floor so frame 0 never starts messages at y = 0 behind the capsule.
        let preMeasureSide = ChatView.effectiveHeaderRoom(
            style: .dev, backgroundActivity: false, sideBars: true, composerTyping: false,
            sideHeaderHeight: 0, sideTopInset: Theme.Space.l, chromeHeight: 0, assistantRoom: 70, topExtra: 0
        )
        #expect(preMeasureSide == Theme.Space.l + AssistantTopBar.height)

        let measuredWithSiblings = ChatView.effectiveHeaderRoom(
            style: .dev, backgroundActivity: false, sideBars: true, composerTyping: false,
            sideHeaderHeight: 128, sideTopInset: Theme.Space.l, chromeHeight: 0, assistantRoom: 70, topExtra: 0
        )
        #expect(measuredWithSiblings == 128)

        let devChromeMeasured = ChatView.effectiveHeaderRoom(
            style: .dev, backgroundActivity: false, sideBars: false, composerTyping: false,
            sideHeaderHeight: 0, sideTopInset: 0, chromeHeight: 116, assistantRoom: 70, topExtra: 0
        )
        #expect(devChromeMeasured == 116)

        let devChromePreMeasure = ChatView.effectiveHeaderRoom(
            style: .dev, backgroundActivity: false, sideBars: false, composerTyping: false,
            sideHeaderHeight: 0, sideTopInset: 0, chromeHeight: 0, assistantRoom: 70, topExtra: 0
        )
        #expect(devChromePreMeasure == AssistantTopBar.height)

        let assistantRoom = ChatView.effectiveHeaderRoom(
            style: .assistant, backgroundActivity: false, sideBars: false, composerTyping: false,
            sideHeaderHeight: 0, sideTopInset: 0, chromeHeight: 0, assistantRoom: AssistantTopBar.height, topExtra: 32
        )
        #expect(assistantRoom == AssistantTopBar.height + 32)
    }

    @Test func compactFloatingTopBarPreservesPinnedNewChatInMoreWhenPhoneChatsIsOff() {
        func placements(newChat: UIPlacementVisibility?) -> AppleShellPlacements {
            guard let newChat else { return AppleShellPlacements(scope: .iPhone) }
            let region = ConversationHeaderPlacement.region
            let baseline = UIPlacementBucket(
                scope: .init("global"),
                regionId: region.id,
                entries: [UIPlacementEntry(id: ConversationHeaderPlacement.newChat.id, binding: .init(hosts: ["ios"]), visibility: .pinned)]
            )
            let override = UIPlacementBucket(
                scope: .init(AppleUIPlacementScope.iPhone.rawValue),
                regionId: region.id,
                entries: [UIPlacementEntry(id: ConversationHeaderPlacement.newChat.id, visibility: newChat)]
            )
            return AppleShellPlacements(
                scope: .iPhone,
                header: UIPlacementProjection(
                    layout: .init(baseline: [baseline], overrides: [override]),
                    recommendation: .init(baseline: [baseline]),
                    scope: .iPhone,
                    region: region
                )
            )
        }

        // Phone Chats off + compact floating active: pinned (or default-pinned) New Chat moves into More.
        #expect(AssistantTopBar.resolvedHeaderVisibility(
            .newChat,
            placements: placements(newChat: .pinned),
            usesPhoneChatHeader: false,
            usesCompactFloatingTopBar: true
        ) == .more)
        #expect(AssistantTopBar.resolvedHeaderVisibility(
            .newChat,
            placements: placements(newChat: nil),
            usesPhoneChatHeader: false,
            usesCompactFloatingTopBar: true
        ) == .more)
        #expect(AssistantTopBar.resolvedHeaderVisibility(
            .newChat,
            placements: placements(newChat: .more),
            usesPhoneChatHeader: false,
            usesCompactFloatingTopBar: true
        ) == .more)
        // Explicit `.hidden` stays hidden and is never resurrected.
        #expect(AssistantTopBar.resolvedHeaderVisibility(
            .newChat,
            placements: placements(newChat: .hidden),
            usesPhoneChatHeader: false,
            usesCompactFloatingTopBar: true
        ) == .hidden)

        // When the sidebar owns New Chat, compact floating does not re-map it into More.
        #expect(AssistantTopBar.resolvedHeaderVisibility(
            .newChat,
            placements: placements(newChat: .pinned),
            usesPhoneChatHeader: false,
            usesCompactFloatingTopBar: true,
            newChatInSidebar: true
        ) == .pinned)

        // Standard (non-floating, non-Phone-Chats) header keeps `.pinned` directly on the bar.
        #expect(AssistantTopBar.resolvedHeaderVisibility(
            .newChat,
            placements: placements(newChat: .pinned),
            usesPhoneChatHeader: false,
            usesCompactFloatingTopBar: false
        ) == .pinned)

        // Phone Chats header continues mapping `.pinned` to `.more` and preserving `.hidden`.
        #expect(AssistantTopBar.resolvedHeaderVisibility(
            .newChat,
            placements: placements(newChat: .pinned),
            usesPhoneChatHeader: true,
            usesCompactFloatingTopBar: false
        ) == .more)
        #expect(AssistantTopBar.resolvedHeaderVisibility(
            .newChat,
            placements: placements(newChat: .hidden),
            usesPhoneChatHeader: true,
            usesCompactFloatingTopBar: false
        ) == .hidden)
    }

    @Test func mainLauncherKeepsRunningSessionOnCrossEngineDefault() throws {
        let claudeMain = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"main","launcher":"claude","agent":"claude","assistant":true}"#.utf8))
        let codexMain = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"box","session_id":"main","launcher":"codex","agent":"codex","assistant":true}"#.utf8))
        let catalog = APIClient.LaunchersResponse(
            launchers: [
                Launcher(name: "claude", agent: "claude", source: "builtin"),
                Launcher(name: "claude-alt", agent: "claude", source: "persona"),
                Launcher(name: "codex-gw", agent: "codex", source: "persona"),
            ],
            default: LauncherDefault(provider: "launcher.codex-gw", model: nil, effort: nil, runtime: nil),
            unavailable: nil
        )

        // With loaded catalog: cross-engine Main chat default does not replace the running Claude session.
        #expect(AssistantCopyText.mainLauncher(
            session: claudeMain, pickedLauncher: nil, configuredLauncher: "codex-gw", response: catalog
        ) == "claude")
        // Without loaded catalog: direct cross-engine config launcher still keeps the running session.
        #expect(AssistantCopyText.mainLauncher(
            session: claudeMain, pickedLauncher: nil, configuredLauncher: "codex", response: nil
        ) == "claude")
        #expect(AssistantCopyText.mainLauncher(
            session: codexMain, pickedLauncher: nil, configuredLauncher: "claude", response: nil
        ) == "codex")
        // Same-kind default applies as expected, and an explicit pick still wins.
        let sameKind = APIClient.LaunchersResponse(
            launchers: catalog.launchers,
            default: LauncherDefault(provider: "launcher.claude-alt", model: nil, effort: nil, runtime: nil),
            unavailable: nil
        )
        #expect(AssistantCopyText.mainLauncher(
            session: claudeMain, pickedLauncher: nil, configuredLauncher: "claude-alt", response: sameKind
        ) == "claude-alt")
        #expect(AssistantCopyText.mainLauncher(
            session: claudeMain, pickedLauncher: "claude-alt", configuredLauncher: "codex-gw", response: catalog
        ) == "claude-alt")
        // Before a main session exists (welcome page), the configured default is shown.
        #expect(AssistantCopyText.mainLauncher(
            session: nil, pickedLauncher: nil, configuredLauncher: "launcher.codex-gw", response: nil
        ) == "codex-gw")
    }

    /// A route picked in the model sheet (`AssistantModelSheet.chooseRoute`) is stored with an empty launcher.
    @Test func mainLauncherNamesAPickedExecutionRoute() throws {
        func main(pick: String) throws -> Session {
            try JSON.decoder.decode(Session.self, from: Data(
                #"{"machine_id":"box","session_id":"main","launcher":"claude","agent":"claude","assistant":true,"model_pick":\#(pick)}"#.utf8))
        }
        let catalog = APIClient.LaunchersResponse(
            launchers: [
                Launcher(name: "claude", agent: "claude", source: "builtin"),
                Launcher(name: "claude-alt", agent: "claude", source: "persona"),
            ],
            default: LauncherDefault(provider: "launcher.claude-alt", model: nil, effort: nil, runtime: nil),
            unavailable: nil
        )
        let route = try main(pick: #"{"launcher":"","model":"opus","runtime":"claude","channel":"gw"}"#)
        #expect(route.modelPick?.hasSelection == true)

        // The route is named both before and after the catalog loads; the configured default never stands in for it.
        for response in [catalog, nil] {
            let launcher = AssistantCopyText.mainLauncher(
                session: route, pickedLauncher: nil, configuredLauncher: "claude-alt", response: response
            )
            #expect(launcher == AssistantModelChoice.executionProviderID(channel: "gw", runtime: "claude"))
            let info = AssistantCopyText.info(title: nil, isMain: true, sessionID: "main", machine: nil, machineID: "box",
                                              cwd: "~/x", launcher: launcher, model: nil)
            #expect(info.contains("execution:gw:claude"))
        }

        // A pick with one route dimension still names something, and a launcher pick keeps its own name.
        let channelOnly = try main(pick: #"{"launcher":"","channel":"gw"}"#)
        let runtimeOnly = try main(pick: #"{"launcher":"","runtime":"codex"}"#)
        let named = try main(pick: #"{"launcher":"claude-alt","runtime":"claude","channel":"gw"}"#)
        for (session, expected) in [(channelOnly, "gw"), (runtimeOnly, "codex"), (named, "claude-alt")] {
            #expect(AssistantCopyText.mainLauncher(
                session: session, pickedLauncher: nil, configuredLauncher: "claude", response: catalog
            ) == expected)
        }
    }

    /// A main chat switched to another computer keeps its key, while its catalog is cached under the computer running it.
    @MainActor @Test func mainCatalogComesFromTheComputerRunningTheChat() throws {
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "main-catalog-" + UUID().uuidString))
        let main = try JSON.decoder.decode(Session.self, from: Data(
            #"{"machine_id":"origin","execution_machine_id":"target","session_id":"main","launcher":"claude","agent":"claude","assistant":true}"#.utf8))
        model.applySessions([main.machineRef: [main]])
        #expect(AssistantCopyText.mainCatalog(main.key, in: model) == nil)

        let catalog = APIClient.LaunchersResponse(
            launchers: [Launcher(name: "claude-alt", agent: "claude", source: "persona")], default: nil, unavailable: nil
        )
        model.assistantLauncherCache[.init(machine: main.executionMachineRef, manager: nil, main: true)] = catalog
        #expect(AssistantCopyText.mainCatalog(main.key, in: model)?.launchers.map(\.name) == ["claude-alt"])
    }
}
