import Foundation
import PersonaWire
import SwiftUI
import Testing
@testable import Persona

@MainActor @Suite(.serialized) struct PhoneChatsTests {
    private func session(_ id: String, manager: String = "assistant", archived: Bool = false) throws -> Session {
        let source = #"{"machine_id":"box","session_id":"\#(id)","title":"\#(id)","manager":"\#(manager)","status":"idle","assistant":true,"archived":\#(archived)}"#
        return try JSON.decoder.decode(Session.self, from: Data(source.utf8))
    }

    private func withPhone(_ body: (AppModel, UserDefaults) throws -> Void) throws {
        let name = "test-phone-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        try body(makePhone(name: name, defaults: defaults), defaults)
    }

    private func makePhone(name: String, defaults: UserDefaults) throws -> AppModel {
        let folder = FileManager.default.temporaryDirectory.appending(path: name)
        let registry = HubRegistry(hubs: [PairedHub(id: "first", config: ServerConfig(url: URL(string: "https://example.com")!, token: "sample"))])
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults,
                             homeDefaults: defaults)
        var state = APIClient.AssistantState(machineID: "box", launcher: "sample", cwd: "/example", conversations: [])
        state.main = "main"
        let managerData = #"{"default":"assistant","managers":[{"id":"assistant","name":"One","online":true,"default":true},{"id":"second","name":"Two","online":true}]}"#
        model.managerRosters[""] = ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: Data(managerData.utf8)))
        model.assistantSettingsSaved(state)
        model.applySessions([MachineRef(group: "", id: "box"): [try session("main"), try session("ordinary"),
                                                                try session("another", manager: "second")]])
        let scope = try #require(model.phoneChatScope)
        model.phoneChats.setEnabled(true)
        model.phoneChats.resume(scope, in: model)
        return model
    }

    @Test func inheritedOrderAllowsFourAndPreservesUnavailableSlots() {
        let original = ["inbox", "absent", "kb", "routines", "future"]
        var list = PhoneBarOrder(original, available: ["inbox", "kb", "agents", "routines", "home"], messages: false)
        #expect(list.visible == ["inbox", "kb", "routines"])
        #expect({ list.place("agents", at: 1) }())
        #expect(list.all == ["inbox", "absent", "agents", "kb", "future", "routines"])
        #expect(!{ list.place("home", at: 1) }())
        #expect(!{ list.place("absent", at: 1) }())
        #expect({ list.place("routines", at: 0) }())
        #expect(list.visible == ["routines", "inbox", "agents", "kb"])
        #expect({ list.place("agents", at: nil) }())
        #expect(list.visible == ["routines", "inbox", "kb"])
        #expect(list.all.filter { !list.available.contains($0) } == ["absent", "future"])
        #expect(PhoneBarOrder([], available: list.available, messages: false).visible.isEmpty)
    }

    @Test func fixedEndsAndMessagesRespectTheSeparatePlacement() {
        var bar = PhoneBarOrder(["assistant", "more", "inbox", "inbox", "kb", "routines", "home"],
                                available: ["messages", "inbox", "agents", "kb", "routines", "home"], messages: true)
        #expect(bar.visible == ["messages", "inbox", "kb", "routines"])
        #expect(!{ bar.place("messages", at: nil) }())
        #expect(!{ bar.place("more", at: 0) }())
        #expect(!{ bar.place("assistant", at: nil) }())
        #expect({ bar.place("kb", at: nil) }())
        #expect(bar.visible == ["messages", "inbox", "routines", "home"])
        let withoutMessages = PhoneBarOrder(bar.all, available: bar.available.subtracting(["messages"]), messages: false)
        #expect(withoutMessages.visible == ["inbox", "routines", "home"])
    }

    @Test func gridAndStripHaveDistinctDropRegions() {
        for width: CGFloat in [320, 375, 402, 440] {
            let strip = CGRect(x: 0, y: 580, width: width, height: 54)
            func slot(_ x: CGFloat, y: CGFloat = 600, rtl: Bool = false) -> Int? {
                PhoneBarOrder.slot(at: .init(x: x, y: y), strip: strip, others: 3, rtl: rtl)
            }
            #expect(slot(0) == 0 && slot(width) == 3)
            #expect(slot(width, rtl: true) == 0 && slot(0, rtl: true) == 3)
            #expect(slot(width / 2, y: 340) == nil)
            #expect(slot(width / 2, y: strip.minY - 8) != nil)
        }
    }

    @Test func historyDoesNotPromoteAPinToAnotherKindOfChat() throws {
        let rows = try [session("main"), session("b"), session("a"), session("c"), session("closed", archived: true), session("background")]
        let list = AssistantSidebarGroups.history(rows, main: rows[0].key, pins: ["main", "a", "a", "closed"],
                                                  background: "background", order: ["c", "a", "b"], tasks: .none, includeTasks: false)
        #expect(list.pinned.map(\.sessionID) == ["a"])
        #expect(list.recent.map(\.sessionID) == ["c", "b"])
        #expect(AssistantSidebarSearch.filter(list.pinned + list.recent, "B").map(\.sessionID) == ["b"])
    }

    @Test func mainFirstThenSelectionAndDraftSurviveReturnAndAnIncompleteList() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let other = try session("ordinary").key
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(model.assistantMain?.sessionID == "main")
            model.openAssistantConversation(other)
            model.setDraft("Not sent", for: other)
            #expect(defaults.string(forKey: scope.choiceKey) == other.path)
            model.phoneChats.setEnabled(false)
            model.applySessions([other.machineRef: []], complete: false)
            model.phoneChats.setEnabled(true)
            model.phoneChats.resume(scope, in: model)
            #expect(model.assistantCurrent == other)
            #expect(model.drafts[other] == "Not sent")
            model.openAssistantConversation(try #require(model.assistantMain))
            model.phoneChats.fallBack(from: other, in: model)
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(defaults.object(forKey: scope.choiceKey) == nil)
        }
    }

    @Test func newChatAndTargetedOpensBeatStaleRestoration() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let other = try session("ordinary").key
            model.openAssistantConversation(other)
            model.phoneChats.setEnabled(false)
            model.phoneChats.setEnabled(true)
            model.phoneChats.resume(scope, in: model)
            model.openAssistantConversation(other)
            model.phoneChats.fallBack(from: other, in: model)
            #expect(model.assistantCurrent == other, "even reopening the same row cancels the older lookup")
            model.openAssistantConversation(try session("another").key, manager: "second")
            #expect(model.assistantCurrent?.sessionID == "another")
            #expect(defaults.string(forKey: scope.choiceKey) == other.path)
            model.noteNewAssistantChat()
            model.assistantCurrent = nil
            model.selectAssistantMain(after: model.assistantNewChat)
            #expect(model.assistantCurrent == nil)
            #expect(defaults.string(forKey: scope.choiceKey) == "")
        }
    }

    @Test func archivedRestoreFallsBackAndOtherAccountsCannotReadTheChoice() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let chat = try session("ordinary")
            model.openAssistantConversation(chat.key)
            model.phoneChats.saveBar(["agents"], for: scope)
            let second = PhoneChatResume.Scope(group: "", account: scope.account, assistant: "second")
            let replaced = PhoneChatResume.Scope(group: "", account: "replacement", assistant: scope.assistant)
            for new in [second, replaced] {
                #expect(defaults.object(forKey: new.choiceKey) == nil)
                model.phoneChats.resume(new, in: model)
                #expect(model.assistantCurrent != chat.key)
                #expect(model.phoneChats.bar == nil)
                model.phoneChats.saveBar(["kb"], for: scope)
                #expect(model.phoneChats.bar == nil)
            }
            model.phoneChats.resume(scope, in: model)
            #expect(model.assistantCurrent == chat.key && model.phoneChats.bar == ["agents"])
            model.applySessions([chat.key.machineRef: [try session("ordinary", archived: true)]])
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(defaults.object(forKey: scope.choiceKey) == nil)
        }
    }

    @Test func switchingOffRestoresTheSavedPlaceWithoutRewritingIt() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let original = try session("ordinary").key
            defaults.set("sidebar", forKey: "app.navigation")
            defaults.set(["kb", "other-device"], forKey: "shell.tabs.pins")
            defaults.set(AppTab.chats.rawValue, forKey: "app.tab")
            defaults.set(original.path, forKey: "assistant.current")
            model.phoneChats.saveBar(["agents"], for: scope)
            model.setPhoneChats(false)
            #expect(!model.usesPhoneChats)
            #expect(model.selectedTab == .chats)
            #expect(model.assistantCurrent == original)
            model.setPhoneChats(true)
            #expect(model.selectedTab == .assistant)
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(model.phoneChats.bar == ["agents"])
            #expect(defaults.string(forKey: "app.navigation") == "sidebar")
            #expect(defaults.stringArray(forKey: "shell.tabs.pins") == ["kb", "other-device"])
            #expect(defaults.string(forKey: "app.tab") == AppTab.chats.rawValue)
            #expect(defaults.string(forKey: "assistant.current") == original.path)
        }
    }

    @Test(arguments: [true, false])
    func phoneAgentPinsOnlyTheHeaderOnCompactScreens(floating: Bool) {
        let ordinary = CompactFloatingChromeInputs(preferenceEnabled: floating, isCompactWidth: true)
        var root = ordinary
        root.isPhoneAgentRoot = true
        #expect(ordinary.showsFloatingHeader == floating)
        #expect(!root.showsFloatingHeader)
        #expect(root.isEligible == ordinary.isEligible)

        var state = CompactFloatingChromeState()
        #expect(state.isCollapsed(for: root) == floating)
        let start = Date(timeIntervalSinceReferenceDate: 0)
        state.expandManually(now: start)
        let afterGrace = start.addingTimeInterval(CompactFloatingChromeState.expandGraceInterval + 1)
        for protection in [\CompactFloatingChromeInputs.hasDraft, \.hasAttachments, \.hasBlockingFooterContent] {
            var protected = root
            protected[keyPath: protection] = true
            let folded = state.recordDrag(delta: 80, userDragging: true, inputs: protected, now: afterGrace)
            #expect(!folded && !state.isCollapsed(for: protected))
        }
        let folded = state.recordDrag(delta: 80, userDragging: true, inputs: root, now: afterGrace)
        #expect(folded == floating && state.isCollapsed(for: root) == floating)
        root.isFocused = true
        #expect(!state.isCollapsed(for: root))
        root.isFocused = false
        root.isChatPane = false
        #expect(!root.showsFloatingHeader && !state.isCollapsed(for: root))
    }

    @Test func visitingAgentsInTheTrialDoesNotConsumeOrReplaceTheRegularRestoreMarker() throws {
        try withPhone { model, _ in
            let original = AppModel.rememberedChat
            defer { AppModel.rememberedChat = original }
            let prior = SessionKey(machineID: "box", sessionID: "prior")
            let other = SessionKey(machineID: "box", sessionID: "another-agent")
            AppModel.rememberedChat = prior.path
            model.selectHomeTab(.chats)
            #expect(model.agentVisit == nil && model.openChat == nil)
            #expect(AppModel.rememberedChat == prior.path)
            model.open(other)
            #expect(model.openChat == other)
            model.rememberAgentVisit(other)
            #expect(AppModel.rememberedChat == prior.path)
            model.setPhoneChats(false)
            #expect(model.agentVisit == prior.path)
        }
    }

    @Test func agentVisitIsExplicitAndIndependentOfTheAssistantAndRegularLayout() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let assistant = model.assistantCurrent
            let original = AppModel.rememberedChat
            var agent = try session("agent")
            agent.assistant = false
            agent.spaceID = "work"
            model.adopt(agent)
            let visit = model.phoneChats.agents
            model.selectHomeTab(.chats)
            #expect(visit.selected == nil)
            visit.open(agent.key, in: model)
            #expect(defaults.stringArray(forKey: scope.agentKey)?.first == agent.key.path)
            #expect(model.assistantCurrent == assistant && defaults.object(forKey: scope.choiceKey) == nil)
            model.setPhoneChats(false)
            #expect(visit.selected == nil && AppModel.rememberedChat == original)
            model.setPhoneChats(true)
            #expect(model.selectedTab == .assistant && visit.selected == nil)
            model.selectHomeTab(.chats)
            #expect(visit.selected == agent.key)
            let other = try session("ordinary").key
            model.openChat = other
            model.selectHomeTab(.chats)
            #expect(model.openChat == other)
            visit.open(other, in: model)
            #expect(visit.saved?.key == agent.key)
            model.openChat = nil
            model.selectHomeTab(.chats)
            agent.spaceID = "moved"
            model.applySessions([agent.machineRef: [agent]])
            #expect(visit.selected == nil && defaults.object(forKey: scope.agentKey) == nil)
        }
    }

    @Test func agentChoiceNeverCrossesOwnersOrReopensAnArchivedSession() throws {
        try withPhone { model, _ in
            let scope = try #require(model.phoneChatScope)
            let visit = model.phoneChats.agents
            var agent = try session("agent")
            agent.assistant = false
            model.adopt(agent)
            visit.open(agent.key, in: model)
            for next in [PhoneChatResume.Scope(group: "other", account: scope.account, assistant: scope.assistant),
                         .init(group: scope.group, account: "replacement", assistant: scope.assistant),
                         .init(group: scope.group, account: scope.account, assistant: "second")] {
                visit.bind(next)
                #expect(visit.selected == nil && visit.saved == nil)
            }
            model.selectHomeTab(.chats)
            #expect(visit.selected == agent.key)
            agent.archived = true
            model.applySessions([agent.machineRef: [agent]])
            #expect(visit.selected == nil && visit.saved == nil)
        }
    }

    @Test func aSlowListCannotPopASelectionButAConfirmedRemovalEndsRestoration() throws {
        try withPhone { model, _ in
            var agent = try session("created")
            agent.assistant = false
            model.adopt(agent)
            let visit = model.phoneChats.agents
            model.selectedTab = .chats
            visit.open(agent.key, in: model)
            model.landCompleteSessionList([], group: "") // a request already out when creation succeeded
            #expect(visit.selected == agent.key)
            model.applySessions([agent.machineRef: [agent]])
            model.selectHomeTab(.chats)
            model.landSessionSummaries([], group: "")
            #expect(visit.selected == agent.key)
            model.landCompleteSessionList([], group: "")
            #expect(visit.selected == nil && visit.saved == nil)
        }
    }

    private func computer(_ id: String, manager: String = "assistant", online: Bool = true) throws -> Machine {
        let data = #"{"id":"\#(id)","name":"\#(id)","kind":"ssh","online":\#(online),"manager":"\#(manager)"}"#
        return try JSON.decoder.decode(Machine.self, from: Data(data.utf8))
    }

    private func permission(on key: SessionKey, manager: String) throws -> Interaction {
        let data = #"{"id":"ask","machine_id":"\#(key.machineID)","session_id":"\#(key.sessionID)","kind":"permission","manager":"\#(manager)"}"#
        var card = try JSON.decoder.decode(Interaction.self, from: Data(data.utf8))
        card.group = key.group
        return card
    }

    @Test func phoneMachineFilterFollowsTheAssistantInPagesCountsAndWaitingCards() async throws {
        let name = "phone-agents-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        defaults.set("first-box", forKey: AgentListSettings.machineKey)
        let model = try makePhone(name: name, defaults: defaults)
        let hub = FakeHub()
        let link = try #require(model.link(""))
        link.transportForTests = try #require(hub.client.transport)
        link.received(HubHello(features: ["sessions_list", SessionListQuery.sessionsManagerFeature]))
        hub.on("GET", "/api/v1/sessions") { req in
            let second = req.query["manager"] == "second"
            let box = second ? "second-box" : "first-box"
            let owner = second ? "second" : "assistant"
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{},"revision":"r"}"#.utf8)
            }
            let row = #"{"machine_id":"\#(box)","session_id":"active","manager":"\#(owner)","state":"needs_you"}"#
            let match = req.query["machine_id"].map { $0 == box } ?? true
            return Data(#"{"sessions":[\#(match ? row : "")],"remove":[],"has_more":false,"revision":"r","total":\#(match ? 1 : 0)}"#.utf8)
        }
        model.replaceMachines("", [try computer("first-box"), try computer("second-box", manager: "second")])
        let live = AgentListSettings.Live(phoneGrouping: .recent, phoneSections: true)
        let request = AgentListSettings.Request(live)
        let picker = model.agentListFilters.selection(model, phone: true)
        #expect(picker.wrappedValue == "first-box" && request.resolve(model).selectedHub == "")
        await model.sessionLists.select(request, model: model)
        #expect(hub.sent("GET", "/api/v1/sessions").contains { $0.query["machine_id"] == "first-box" && $0.query["manager"] == "assistant" })

        // No mounted list or SwiftUI task to repair a bad rescope after the fact.
        model.assistantPicks[""] = "second"
        await model.sessionLists.rescope("", model: model)
        let reads = hub.sent("GET", "/api/v1/sessions").filter { $0.query["manager"] == "second" }
        #expect(reads.contains { $0.query["limit"] == "50" } && reads.contains { $0.query["counts"] == "1" })
        #expect(reads.allSatisfy { $0.query["machine_id"] == nil && $0.query["cursor"] == nil })
        #expect(model.sessionLists.hubFilter == nil && model.sessionLists.selected.machine.isEmpty)
        let key = SessionKey(machineID: "second-box", sessionID: "active")
        model.replaceInteractions("", [try permission(on: key, manager: "second")])
        #expect(picker.wrappedValue.isEmpty && request.resolve(model).selectedHub == nil)
        for mode in [DevGrouping.recent, .repo] {
            let settings = AgentListSettings.projection(model, live: .init(phoneGrouping: mode, phoneSections: mode == .recent))
            #expect(settings.machine.isEmpty && settings.listQuery.machine.isEmpty)
            let projection = AgentListProjection.build(.init(sessions: model.sessionLists.sessions, machines: model.scopedMachines(), settings: settings))
            let cards = AgentsNeedsYou.cards(model.scopedInteractions, session: model.cardSessionResolver(), machine: picker.wrappedValue)
            #expect(projection.base.map(\.key) == [key] && cards.map(\.sessionKey) == [key])
            #expect(AgentsNeedsYou.rows(cards: cards, waiting: AgentsNeedsYou.waiting(projection.base)).map(\.key) == [key])
        }
        picker.wrappedValue = "second-box"
        #expect(request.resolve(model).query.machine == "second-box")
        #expect(AgentListSettings.projection(model).machine == "first-box")
        #expect(defaults.string(forKey: AgentListSettings.machineKey) == "first-box")
    }

    @Test func phoneMachineFilterSurvivesLateAndOfflineListsWithoutEditingTheRegularPick() throws {
        try withPhone { model, defaults in
            let filters = model.agentListFilters
            let regular = filters.selection(model, phone: false)
            regular.wrappedValue = "box"
            let phone = filters.selection(model, phone: true)
            let live = AgentListSettings.Live(phoneGrouping: .recent, phoneSections: true)
            let request = AgentListSettings.Request(live)
            let offline = try computer("box", online: false)
            #expect(phone.wrappedValue.isEmpty && request.resolve(model).query.machine.isEmpty)
            model.replaceMachines("", [offline])
            #expect(phone.wrappedValue == "box" && request.resolve(model).query.machine == "box")
            model.replaceMachines("", [try computer("replacement")])
            #expect(phone.wrappedValue.isEmpty && request.resolve(model).selectedHub == nil)
            #expect(AgentListSettings.projection(model, live: live).machine.isEmpty)
            phone.wrappedValue = "replacement"
            model.replaceMachines("", [])
            #expect(phone.wrappedValue.isEmpty)
            model.replaceMachines("", [try computer("replacement", online: false), offline])
            #expect(phone.wrappedValue == "replacement")
            phone.wrappedValue = ""
            #expect(request.resolve(model).machine.isEmpty && regular.wrappedValue == "box")
            model.phoneChats.leave(in: model)
            #expect(AgentListSettings.projection(model).listQuery.machine == "box")
            #expect(defaults.string(forKey: AgentListSettings.machineKey) == "box")
        }
    }

    @Test func phoneMachineSelectionRespectsOtherHubsAndAReplacementPairing() async throws {
        let name = "phone-pairing-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        let model = try makePhone(name: name, defaults: defaults)
        model.registry.hubs.append(PairedHub(id: "elsewhere", config: ServerConfig(url: URL(string: "https://example.org")!, token: "sample"), group: "other"))
        model.buildLinks()
        model.replaceMachines("", [try computer("box")])
        model.replaceMachines("other", [try computer("box", manager: "second")])
        let filters = model.agentListFilters
        let phone = filters.selection(model, phone: true)
        let request = AgentListSettings.Request(.init(phoneGrouping: .recent))
        phone.wrappedValue = "other|box"
        #expect(request.resolve(model).selectedHub == "other" && request.resolve(model).query.machine == "box")
        filters.chooseHub(HubFilter.value(""), phone: true)
        #expect(phone.wrappedValue.isEmpty && request.resolve(model).selectedHub == "")
        #expect(defaults.string(forKey: HubFilter.key) == nil)
        phone.wrappedValue = "box"
        model.registry.hubs[0].id = "replacement"
        model.buildLinks()
        #expect(phone.wrappedValue.isEmpty && request.resolve(model).query.machine.isEmpty)
        model.replaceMachines("", [try computer("box")])
        #expect(phone.wrappedValue.isEmpty, "A reused group and machine ID are not a pairing")
        await model.phoneChats.replacement?.value
    }

    @Test(arguments: [false, true], [false, true])
    func phoneMachineOwnerTracksTheFilteredGroupEvenWhenItIsNotCurrent(inherited: Bool, remove: Bool) throws {
        try withPhone { model, _ in
            let other = PairedHub(id: "other-owner", config: ServerConfig(url: URL(string: "https://example.org")!, token: "sample"), group: "other")
            model.registry.hubs.append(other)
            model.buildLinks()
            let original = try #require(model.phoneChatScope)
            let filters = model.agentListFilters
            let regular = filters.selection(model, phone: false)
            regular.wrappedValue = inherited ? "other|box" : ""
            model.replaceMachines("other", [try computer("box")])
            let phone = filters.selection(model, phone: true)
            if !inherited { phone.wrappedValue = "other|box" }
            let live = AgentListSettings.Live(phoneGrouping: .recent, phoneSections: true)
            let request = AgentListSettings.Request(live)
            #expect(request.resolve(model).selectedHub == "other" && phone.wrappedValue == "other|box")
            model.registry = try #require(DeviceCredentialTrade.registry(model.registry, hub: other.id, old: "sample", token: "device", deviceID: "temporary"))
            model.buildLinks()
            #expect(phone.wrappedValue == "other|box", "A normal device credential upgrade keeps the pairing")
            var replacement = model.registry.hubs[1]
            if remove {
                model.registry.hubs.remove(at: 1)
                model.buildLinks()
                #expect(phone.wrappedValue.isEmpty)
                model.registry.hubs.append(replacement)
            } else {
                replacement.config.token = "new-sample"
                replacement.tradedPairing = nil
                model.registry.hubs[1] = replacement
            }
            model.buildLinks()
            model.replaceMachines("other", [try computer("box"), try computer("second")])
            #expect(model.phoneChatScope == original, "The foreground pairing never changed")
            #expect(phone.wrappedValue.isEmpty && request.resolve(model).selectedHub == nil)
            let second = SessionKey(group: "other", machineID: "second", sessionID: "needs-help")
            model.replaceInteractions("other", [try permission(on: second, manager: "assistant")])
            let settings = AgentListSettings.projection(model, live: live)
            let cards = AgentsNeedsYou.cards(model.scopedInteractions, session: model.cardSessionResolver(), machine: settings.machine, hub: settings.hub)
            #expect(settings.listQuery.machine.isEmpty && cards.map(\.sessionKey) == [second])
            model.phoneChats.leave(in: model)
            #expect(regular.wrappedValue == (inherited ? "other|box" : ""))
            model.phoneChats.setEnabled(true)
            model.phoneChats.resume(model.phoneChatScope, in: model)
            #expect(phone.wrappedValue.isEmpty && request.resolve(model).query.machine.isEmpty)
            phone.wrappedValue = "other|box"
            #expect(request.resolve(model).selectedHub == "other", "The new pairing still allows an explicit pick")
        }
    }

    @Test(arguments: [false, true])
    func phoneMachineInheritanceDoesNotCrossAReplacementWhileOptedOut(remove: Bool) throws {
        try withPhone { model, defaults in
            let other = PairedHub(id: "previous", config: ServerConfig(url: URL(string: "https://example.org")!, token: "sample"), group: "other")
            model.registry.hubs.append(other)
            model.buildLinks()
            model.replaceMachines("other", [try computer("box")])
            let regular = model.agentListFilters.selection(model, phone: false)
            regular.wrappedValue = "other|box"
            let phone = model.agentListFilters.selection(model, phone: true)
            #expect(phone.wrappedValue == "other|box")
            model.phoneChats.leave(in: model)
            #expect(!model.usesPhoneChats && PhoneChatResume(defaults: defaults, phone: true).hasRun)
            if remove {
                model.registry.hubs.remove(at: 1)
                model.buildLinks()
                model.registry.hubs.append(other)
            } else {
                model.registry.hubs[1].id = "replacement"
            }
            model.buildLinks()
            model.replaceMachines("other", [try computer("box"), try computer("second")])
            #expect(regular.wrappedValue == "other|box")
            model.phoneChats.setEnabled(true)
            model.phoneChats.resume(model.phoneChatScope, in: model)
            #expect(phone.wrappedValue.isEmpty && regular.wrappedValue == "other|box")
            #expect(AgentListSettings.Request(.init(phoneGrouping: .recent)).resolve(model).selectedHub == nil)
        }
    }

    @Test func duplicateKeyRequestsDeliverOnlyTheLatestMessageOnce() throws {
        try withPhone { model, _ in
            var agent = try session("target")
            agent.assistant = false
            model.adopt(agent)
            let visit = model.phoneChats.agents
            model.openLinked(agent.key, item: "earlier")
            let first = try #require(model.phoneAgentRequest)
            model.openLinked(agent.key, item: "later")
            let second = try #require(model.phoneAgentRequest)
            #expect(second.serial > first.serial)
            #expect(visit.take(first, in: model) == nil)
            #expect(model.openChat == agent.key && model.messageJump?.item == "later")
            #expect(visit.take(second, in: model) != nil)
            #expect(visit.selected == agent.key && model.openChat == nil && model.messageJump?.item == "later")
            #expect(visit.take(second, in: model) == nil)
            model.openLinked(agent.key, item: "abandoned")
            let third = try #require(model.phoneAgentRequest)
            model.selectedTab = .assistant
            #expect(visit.take(third, in: model) == nil)
            #expect(model.openChat == nil && model.messageJump == nil && model.selectedTab == .assistant)
            model.selectHomeTab(.chats)
            #expect(visit.selected == agent.key)
            model.openLinked(agent.key, item: "obsolete")
            let old = try #require(model.phoneAgentRequest)
            var next = agent
            next.sessionID = "other"
            model.adopt(next)
            model.openLinked(next.key, item: "latest")
            #expect(visit.take(old, in: model) == nil)
            let last = try #require(model.phoneAgentRequest)
            #expect(visit.take(last, in: model) != nil)
            #expect(visit.selected == next.key && model.messageJump?.item == "latest")
        }
    }

    @Test(arguments: [SessionPane.files, .git])
    func sameAgentTargetsWaitForChatAndOnlyTheNewestRequestLands(pane: SessionPane) throws {
        try withPhone { model, _ in
            var row = try session("same-agent")
            row.assistant = false
            row.state = .unread
            model.adopt(row)
            let visit = model.phoneChats.agents
            let key = row.key
            @MainActor func accept() throws {
                let request = try #require(model.phoneAgentRequest)
                #expect(visit.take(request, in: model) != nil)
            }
            model.open(key)
            try accept()
            #expect(visit.takeLanding(for: key, pane: pane, in: model) == nil, "A plain selection or row menu owns its pane")
            model.openLinked(key, item: "old")
            let old = try #require(model.phoneAgentRequest)
            model.open(key, latestAnswer: true)
            let firstNotice = try #require(model.phoneAgentRequest)
            model.open(key, latestAnswer: true)
            #expect(visit.take(old, in: model) == nil && visit.take(firstNotice, in: model) == nil)
            #expect(model.messageJump == nil && model.latestAnswerFor == key)
            #expect(visit.takeLanding(for: key, pane: pane, in: model) == nil, "The stack has not accepted the tap")
            try accept()
            #expect(visit.takeLanding(for: key, pane: pane, in: model) == .showChat)
            #expect(model.latestAnswerFor == key)
            #expect(visit.takeLanding(for: key, pane: .chat, in: model) == .latestAnswer)
            #expect(model.latestAnswerFor == nil, "Already unread still consumes Done")
            #expect(visit.takeLanding(for: key, pane: .chat, in: model) == nil)

            model.open(key, latestAnswer: true)
            try accept()
            model.openLinked(key, item: "new")
            let jump = try #require(model.messageJump)
            #expect(model.latestAnswerFor == nil)
            try accept()
            #expect(!visit.canTakeInline(.message(jump.id), for: key, root: true, visible: true, in: model))
            #expect(visit.takeLanding(for: key, pane: pane, in: model) == .showChat)
            #expect(model.messageJump == jump)
            #expect(visit.takeLanding(for: key, pane: .chat, in: model) == .message(jump))
            #expect(visit.takeLanding(for: key, pane: .chat, in: model) == nil && model.messageJump == nil)
        }
    }

    @Test(arguments: [false, true], [false, true])
    func leavingAnAgentBeforeAppearanceRetiresOnlyItsOwnTarget(done: Bool, accepted: Bool) throws {
        try withPhone { model, _ in
            var first = try session("first-agent")
            first.assistant = false
            var second = first
            second.sessionID = "second-agent"
            model.adopt(first)
            model.adopt(second)
            let visit = model.phoneChats.agents
            for leaveTab in [false, true] {
                if done { model.open(first.key, latestAnswer: true) }
                else { model.openLinked(first.key, item: "stale") }
                let original = try #require(model.phoneAgentRequest)
                if accepted { #expect(visit.take(original, in: model) != nil) }
                if leaveTab { model.selectedTab = .assistant }
                else { model.open(second.key) }
                #expect(model.messageJump == nil && model.latestAnswerFor == nil)
                model.open(first.key)
                let plain = try #require(model.phoneAgentRequest)
                #expect(visit.take(original, in: model) == nil)
                #expect(visit.take(plain, in: model) != nil)
                #expect(visit.takeLanding(for: first.key, pane: .files, in: model) == nil)
            }
        }
    }

    @Test(arguments: [false, true])
    func acceptedPhoneTargetCannotLandAfterLeavingOrReselectingTheSameAgent(done: Bool) throws {
        try withPhone { model, _ in
            var row = try session("waiting-for-lines")
            row.assistant = false
            model.adopt(row)
            let key = row.key
            let visit = model.phoneChats.agents
            for returnViaTab in [true, false] {
                if done { model.open(key, latestAnswer: true) }
                else { model.openLinked(key, item: "not-loaded") }
                let owner = try #require(model.phoneAgentRequest)
                #expect(visit.take(owner, in: model) != nil)
                #expect(visit.takeLanding(for: key, pane: .chat, in: model) != nil)
                #expect(visit.delivery == nil && owner.ownsEntry(key, in: model))
                visit.cancelRestore() // a temporary cover is not another navigation
                #expect(owner.ownsEntry(key, in: model))
                if returnViaTab {
                    model.selectedTab = .assistant
                    model.selectHomeTab(.chats)
                } else {
                    model.open(key)
                    let reselect = try #require(model.phoneAgentRequest)
                    #expect(visit.take(reselect, in: model) != nil)
                }
                #expect(visit.selected == key && !owner.ownsEntry(key, in: model), "A late page cannot bring the old target back")
            }
        }
    }

    @Test(arguments: [false, true])
    func onlyTheCurrentUnwrittenPhoneJumpCanResumeAfterLosingFocus(done: Bool) throws {
        try withPhone { model, _ in
            var row = try session("first-position")
            row.assistant = false
            model.adopt(row)
            let key = row.key, visit = model.phoneChats.agents
            if done { model.open(key, latestAnswer: true) }
            else { model.openLinked(key, item: "target") }
            let request = try #require(model.phoneAgentRequest)
            #expect(visit.take(request, in: model) != nil)
            #expect(visit.takeLanding(for: key, pane: .chat, in: model) != nil && visit.delivery == nil)

            // Interrupt the real landing before it gets its first main-actor turn, twice.
            let run = ChatJumpRun()
            defer { run.cancel() }
            var position = PhoneAgentVisit.FirstPosition(request: request)
            for _ in 0..<2 {
                run.land { Issue.record("An interrupted task wrote a position") }
                position.queued = run.generation
                for pane in [SessionPane.files, .git, .terminal] {
                    #expect(position.interrupted(generation: run.generation, pane: pane, for: key, in: model) == nil)
                }
                let retry = try #require(position.interrupted(generation: run.generation, pane: .chat, for: key, in: model))
                run.cancel()
                #expect(position.interrupted(generation: run.generation, pane: .chat, for: key, in: model) == nil,
                        "A drag or another scroll has taken the list")
                #expect(retry.request == request && retry.queued == nil)
                position = retry
            }
            #expect(position.interrupted(generation: run.generation, pane: .chat, for: key, in: model) == nil,
                    "A visibility change with no queued write is not another jump")
            position.queued = run.generation
            model.open(key)
            #expect(position.interrupted(generation: run.generation, pane: .chat, for: key, in: model) == nil,
                    "A plain re-selection supersedes the target even on the same Agent")
        }
    }

    @Test func aNewPhoneJumpCanReadAnotherPageBeforeTheOldReadFinishes() throws {
        var reads = ChatScratch.EntrySearch()
        let initial = reads.begin(generation: 1, targeted: true)
        let old = try #require(initial)
        #expect(reads.begin(generation: 1, targeted: true) == nil)
        #expect(reads.begin(generation: 2, targeted: false) == nil, "Ordinary saved-place paging stays serialized")
        let replacement = reads.begin(generation: 2, targeted: true)
        let next = try #require(replacement)
        reads.finish(old) // old read failed while the new one waited for the network
        #expect(reads.begin(generation: 2, targeted: true) == nil)
        reads.finish(next)
        let recursive = reads.begin(generation: 2, targeted: true)
        let more = try #require(recursive)
        reads.finish(next) // returning from a recursive page must not unlock its successor
        #expect(reads.begin(generation: 2, targeted: true) == nil)
        reads.finish(more)
        #expect(reads.begin(generation: 3, targeted: false) != nil)
    }

    @Test func hiddenAgentRootLeavesPushedCardsAndNewerStarsAlone() throws {
        try withPhone { model, _ in
            var row = try session("card-agent")
            row.assistant = false
            model.adopt(row)
            let key = row.key
            let visit = model.phoneChats.agents
            model.open(key)
            let plain = try #require(model.phoneAgentRequest)
            #expect(visit.take(plain, in: model) != nil)
            model.selectedTab = .assistant
            let card = MessageJump(key: key, item: "", card: try permission(on: key, manager: "assistant"))
            model.messageJump = card
            var pushed: SessionKey?
            model.openInPage(key, push: { pushed = $0 })
            #expect(pushed == key && model.phoneAgentRequest == nil)
            #expect(!visit.canTakeInline(.message(card.id), for: key, root: true, visible: true, in: model))
            #expect(visit.canTakeInline(.message(card.id), for: key, root: false, visible: true, in: model))
            #expect(model.messageJump == card)
            model.open(key)
            let cardRequest = try #require(model.phoneAgentRequest)
            #expect(visit.take(cardRequest, in: model) != nil)
            #expect(visit.takeLanding(for: key, pane: .chat, in: model) == .message(card))

            model.openLinked(key, item: "old")
            let source = StarredSource(machine: key.machineID, session: key.sessionID, item: "saved", conversation: .agent, fingerprint: nil)
            let star = MessageJump(key: key, item: source.item, starred: source)
            model.messageJump = star
            model.open(key)
            let latest = try #require(model.phoneAgentRequest)
            #expect(visit.take(latest, in: model) != nil)
            #expect(visit.takeLanding(for: key, pane: .chat, in: model) == .message(star))
            model.openLinked(key, item: "obsolete")
            model.messageJump = card
            model.leavePhoneAgentRequest()
            #expect(model.messageJump == card, "Cancelling an older link cannot erase another stack's target")
        }
    }

    @Test func phoneAgentVisitLeavesAssistantLatestJumpUntouchedAndPreservesExplicitTargets() throws {
        try withPhone { model, _ in
            var row = try session("same-key-agent")
            row.assistant = false
            model.adopt(row)
            let key = row.key
            let visit = model.phoneChats.agents

            // A nil-item MessageJump.latest belongs exclusively to a foreground assistant view.
            // PhoneAgentVisit must neither reserve it nor clear it on discard/leave/workspace return.
            let latest = MessageJump.latest(in: key)
            model.messageJump = latest
            model.open(key)
            let request = try #require(model.phoneAgentRequest)
            #expect(visit.delivery == nil)
            #expect(model.messageJump == latest)
            #expect(visit.take(request, in: model) != nil)
            #expect(visit.takeLanding(for: key, pane: .files, in: model) == nil)
            #expect(visit.takeLanding(for: key, pane: .chat, in: model) == nil)
            #expect(model.messageJump == latest)
            visit.discardDelivery(in: model)
            model.leavePhoneAgentRequest()
            #expect(model.messageJump == latest)

            // Returning to Main Chat via Run History produces MessageJump.latest; opening an Agent
            // afterwards must not steal or wipe it, while an explicit Agent link still reserves,
            // returns from workspace to chat, and consumes by UUID once.
            let main = try #require(model.assistantMain)
            model.openAssistantConversation(main, origin: .runHistory)
            model.pickAssistantConversation(main)
            let mainLatest = try #require(model.messageJump)
            #expect(mainLatest.key == main && mainLatest.item == nil)
            model.open(key)
            let agentOnly = try #require(model.phoneAgentRequest)
            #expect(visit.delivery == nil)
            #expect(visit.take(agentOnly, in: model) != nil)
            #expect(model.messageJump == mainLatest)

            model.openLinked(key, item: "target-msg")
            let explicit = try #require(model.messageJump)
            #expect(explicit.key == key && explicit.item == "target-msg")
            let explicitReq = try #require(model.phoneAgentRequest)
            #expect(visit.delivery?.destination == .message(explicit.id))
            #expect(!visit.canTakeInline(.message(explicit.id), for: key, root: true, visible: true, in: model))
            #expect(!visit.canTakeInline(.message(explicit.id), for: key, root: false, visible: true, in: model))
            #expect(visit.take(explicitReq, in: model) != nil)
            #expect(visit.takeLanding(for: key, pane: .files, in: model) == .showChat)
            #expect(model.messageJump == explicit)
            #expect(visit.takeLanding(for: key, pane: .chat, in: model) == .message(explicit))
            #expect(visit.takeLanding(for: key, pane: .chat, in: model) == nil && model.messageJump == nil)
        }
    }

    @Test(arguments: ["detail", "list", "search", "select", "link", "switchOff", "manager"])
    func coalescedLookupRestoresOnPublicationButCannotStealANewerChoice(event: String) async throws {
        let name = "test-phone-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        let model = try makePhone(name: name, defaults: defaults)
        var a = try session("agent-a"), b = try session("agent-b")
        a.assistant = false
        b.assistant = false
        let visit = model.phoneChats.agents
        model.selectedTab = .chats
        model.applySessions([a.machineRef: [a, b]])
        visit.open(a.key, in: model)
        visit.showList()
        model.applySessions([a.machineRef: [b]])

        // Hold a real detail read across a tab round trip. The second call joins the running
        // FetchHint and returns *before* the owner of the read publishes its result.
        let hub = FakeHub()
        let list = "/api/v1/sessions"
        var api = hub.client
        api.sessionLookup = true
        model.apiForTests = api
        let (arrivals, started) = AsyncStream<Void>.makeStream()
        let (release, finish) = AsyncStream<Void>.makeStream()
        let answer = Data(#"{"sessions":[{"machine_id":"box","session_id":"agent-a","manager":"assistant","title":"A","status":"idle"}],"total":1,"revision":"one"}"#.utf8)
        hub.onAsync("GET", list) { _ in
            started.yield(())
            for await _ in release { break }
            try Task.checkCancellation()
            return answer
        }
        let first = try #require(visit.enter(in: model))
        for await _ in arrivals { break }
        model.selectedTab = .assistant
        model.selectedTab = .chats
        let joined = try #require(visit.enter(in: model))
        await joined.value
        #expect(hub.sent("GET", list).count == 1)
        #expect(visit.pending != nil && visit.selected == nil)
        switch event {
        case "list": model.applySessions([a.machineRef: [a, b]])
        case "search": visit.cancelRestore()
        case "select": visit.open(b.key, in: model)
        case "link": model.open(b.key)
        case "switchOff": model.setPhoneChats(false)
        case "manager": visit.bind(.init(group: "", account: "other", assistant: "second"))
        default: break
        }
        finish.finish()
        await first.value
        started.finish()
        #expect(!first.isCancelled)
        #expect(visit.pending == nil)
        switch event {
        case "detail", "list": #expect(visit.selected == a.key)
        case "select": #expect(visit.selected == b.key && visit.saved?.key == b.key)
        case "link": #expect(model.openChat == b.key && visit.selected == nil)
        default: #expect(visit.selected == nil)
        }
    }

    @Test func replacementAtTheSameAddressRejectsLateLinksAndNewAgentReturns() async throws {
        let name = "test-agent-link-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        let model = try makePhone(name: name, defaults: defaults)
        let key = SessionKey(machineID: "box", sessionID: "abcd1234")
        let hub = FakeHub()
        var api = hub.client
        api.sessionLookup = true
        model.apiForTests = api
        let creation = PhoneAgentVisit.Request(in: model, group: key.group)
        hub.on("GET", "/api/v1/sessions") { _ in
            model.registry.hubs[0].id = "replacement"
            model.buildLinks()
            return Data(#"{"sessions":[{"machine_id":"box","session_id":"abcd1234","status":"idle","title":"Previous"}],"total":1}"#.utf8)
        }
        model.openLinkedAgent(key, item: "old-message")
        await model.archivedLinkLookup?.value
        #expect(!hub.sent("GET", "/api/v1/sessions").isEmpty)
        #expect(!creation.ownsResponse(in: model))
        #expect(model.openChat == nil && model.messageJump == nil && model.latest(key) == nil)
        let next = PhoneAgentVisit.Request(in: model, group: key.group)
        model.openChat = key
        #expect(next.ownsResponse(in: model) && !next.current(in: model))
        #expect(model.phoneChats.agents.saved == nil)
        await model.phoneChats.replacement?.value
    }

    @Test func replacingAPairingInTheSameGroupCannotInheritDraftsOrOverrideADirectOpen() async throws {
        let suite = "test-chat-owner-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite)
        let config = ServerConfig(url: URL(string: "https://example.com")!, token: "sample")
        let first = HubRegistry(hubs: [PairedHub(id: "first", config: config)])
        let second = HubRegistry(hubs: [PairedHub(id: "second", config: config)])
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(first) }, hubSelectionDefaults: defaults,
                             homeDefaults: defaults)
        let row = try session("ordinary")
        let main = try session("main")
        model.applySessions([main.machineRef: [main, row]])
        model.setPhoneChats(true)
        let original = try #require(model.phoneChatScope)
        model.setDraft("Original", for: main.key)
        model.setDraft("Keep", for: row.key)
        model.openAssistantConversation(row.key)
        model.registry = second
        model.buildLinks()
        let replacement = try #require(model.phoneChatScope)
        #expect(replacement != original)
        #expect(model.drafts[main.key] == nil && model.draftState(row.key).text.isEmpty)
        model.openAssistantConversation(row.key)
        model.phoneChats.resume(replacement, in: model)
        #expect(model.assistantCurrent == row.key && defaults.string(forKey: replacement.choiceKey) == row.key.path)
        model.setDraft("Second", for: main.key)
        await model.phoneChats.replacement?.value
        model.registry = first
        model.buildLinks()
        model.setDraft("New", for: row.key)
        model.setDraft("", for: row.key)
        await model.phoneChats.replacement?.value
        #expect(model.drafts[main.key] == "Original" && model.drafts[row.key] == nil)
        model.registry = second
        model.buildLinks()
        await model.phoneChats.replacement?.value
        #expect(model.drafts[main.key] == "Second")
    }

    @Test func anOpenBeforeTheFirstRefreshBindsTheNewOwner() throws {
        try withPhone { model, defaults in
            let prior = try #require(model.phoneChatScope)
            model.registry.hubs[0].id = "next"
            let next = try #require(model.phoneChatScope)
            let ordinary = try session("ordinary").key
            model.openAssistantConversation(ordinary)
            model.phoneChats.resume(next, in: model)
            #expect(model.assistantCurrent == ordinary)
            #expect(defaults.object(forKey: prior.choiceKey) == nil)
            #expect(defaults.string(forKey: next.choiceKey) == ordinary.path)
        }
    }

    @Test func anExplicitOpenWaitsForItsRowAndNeverStealsAnotherAssistantsPlace() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            let late = try session("late")
            let other = try session("other", manager: "second")
            model.openAssistantConversation(late.key)
            #expect(defaults.object(forKey: scope.choiceKey) == nil)
            model.applySessions([late.machineRef: [late]], complete: false)
            #expect(defaults.string(forKey: scope.choiceKey) == late.key.path)
            model.openAssistantConversation(other.key, manager: "second")
            model.applySessions([other.machineRef: [other, late]], complete: false)
            #expect(model.assistantCurrent == other.key)
            #expect(defaults.string(forKey: scope.choiceKey) == late.key.path)
        }
    }

    @Test func aHistoryOnlyAnswerEndsRestorationButNotAnExplicitOpen() throws {
        try withPhone { model, defaults in
            let scope = try #require(model.phoneChatScope)
            var row = try session("history")
            row.unlisted = true
            defaults.set(row.key.path, forKey: scope.choiceKey)
            model.phoneChats.setEnabled(false)
            model.setPhoneChats(true)
            #expect(model.assistantCurrent == row.key)
            model.holdHistory(row)
            #expect(model.assistantCurrent == model.assistantMain)
            #expect(defaults.object(forKey: scope.choiceKey) == nil)
            model.openAssistantConversation(row.key)
            model.holdHistory(row)
            #expect(model.assistantCurrent == row.key)
        }
    }

    @Test func lateStarterReadCannotReplaceTypingErasureOrASentDraft() {
        let draft = StarterDraft()
        var edits: [String] = []
        draft.didEdit = { edits.append($0) }
        draft.restore("Saved", for: 0)
        #expect(draft.text == "Saved" && edits.isEmpty)
        draft.text = "Typing"
        draft.restore("Earlier", for: 0)
        #expect(draft.text == "Typing")
        draft.text = ""
        draft.restore("Earlier", for: 0)
        #expect(draft.text.isEmpty && edits == ["Typing", ""])
        let sent = StarterDraft()
        sent.sent()
        sent.restore("Earlier", for: 0)
        #expect(sent.text.isEmpty)
    }

    private func agentSession(_ id: String, group: String = "", machine: String = "box",
                              manager: String = "assistant") throws -> Session {
        let source = #"{"machine_id":"\#(machine)","session_id":"\#(id)","title":"\#(id)","manager":"\#(manager)","status":"idle","assistant":false}"#
        var row = try JSON.decoder.decode(Session.self, from: Data(source.utf8))
        row.group = group
        return row
    }

    private func twoGroupPhone(folder: URL, defaults: UserDefaults, primaryGroup: String,
                               primaryToken: String = "sample-a", peerToken: String = "sample-b",
                               deferBootDraftsLoad: Bool = false) throws -> AppModel {
        let peerGroup = primaryGroup.isEmpty ? "team" : ""
        let primary = PairedHub(id: primaryGroup.isEmpty ? "hub-default" : "hub-team",
                                config: ServerConfig(url: URL(string: "https://a.invalid")!, token: primaryToken),
                                group: primaryGroup)
        let peer = PairedHub(id: peerGroup.isEmpty ? "hub-default" : "hub-team",
                             config: ServerConfig(url: URL(string: "https://b.invalid")!, token: peerToken),
                             group: peerGroup)
        defaults.set(primaryGroup, forKey: AppModel.hubGroupKey)
        let registry = HubRegistry(hubs: [primary, peer])
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) },
                             hubSelectionDefaults: defaults, homeDefaults: defaults,
                             deferBootDraftsLoad: deferBootDraftsLoad)
        model.saveRegistryForTests = { _ in }
        model.setPhoneChats(true)
        return model
    }

    private func switchActiveHubLocally(_ model: AppModel, to group: String) {
        model.rememberHubGroup(group)
        if model.usesPhoneChats { model.phoneChats.resume(model.phoneChatScope, in: model) }
    }

    private func replacePrimaryPairing(_ model: AppModel, group: String, token: String, trade: Bool = false) {
        var r = model.registry
        guard let i = r.hubs.firstIndex(where: { $0.group == group }) else { return }
        let prior = r.hubs[i].config.token
        r.hubs[i].config.token = token
        r.hubs[i].tradedPairing = trade ? DeviceCredentialTrade.fingerprint(prior) : nil
        model.registry = r
        model.buildLinks()
    }

    @Test(arguments: ["", "team"], ["current", "background", "disabled", "removeReadd", "exchange"])
    func ordinaryAgentInputsIsolateAcrossPairingPathsAndRecoverForOriginalAccount(group: String, mode: String) async throws {
        let suite = "phone-pair-isolate-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite)
        defer { try? FileManager.default.removeItem(at: folder) }
        defaults.set("assistant", forKey: "app.tab")
        defaults.set("legacy/agent", forKey: "dev.openChat")

        let peerGroup = group.isEmpty ? "team" : ""
        let model = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: group)
        let row = try agentSession("ordinary", group: group)
        let peer = try agentSession("ordinary", group: peerGroup)
        model.applySessions([row.machineRef: [row], peer.machineRef: [peer]])

        model.open(row.key)
        let openReq = try #require(model.phoneAgentRequest)
        #expect(model.phoneChats.agents.take(openReq, in: model) != nil)
        #expect(model.phoneChats.agents.selected == row.key)

        let quote = ContextRef(kind: "quote", title: "Sample", url: "", text: "excerpt", msg: "msg-1")
        let note = MessageComment(quoted: "line", note: "note-1")
        model.setDraft("account-a-draft", for: row.key)
        model.setComposerContexts([quote], for: row.key)
        model.setComposerComments([note], for: row.key)
        _ = model.composerAttachments(row.key)
        model.composerInbox[row.key] = [UIImage()]
        model.setDraft("peer-draft", for: peer.key)
        model.flushDraftCaches()
        await CacheWrites.drain()

        let oldCell = model.draftState(row.key)
        let oldScope = try #require(model.phoneChatScope)
        model.selectHomeTab(.assistant)

        if mode == "background" { switchActiveHubLocally(model, to: peerGroup) }
        if mode == "disabled" { model.setPhoneChats(false) }

        if mode == "removeReadd" {
            let removed = try #require(model.registry.primary(group))
            var r = model.registry
            r.hubs.removeAll { $0.group == group }
            model.registry = r
            model.buildLinks()
            await model.phoneChats.replacement?.value
            await CacheWrites.drain()
            var next = removed
            next.config.token = "sample-new"
            next.tradedPairing = nil
            r.hubs.insert(next, at: 0)
            model.registry = r
            model.buildLinks()
            switchActiveHubLocally(model, to: group)
        } else {
            replacePrimaryPairing(model, group: group, token: "sample-new", trade: mode == "exchange")
        }
        await model.phoneChats.replacement?.value

        if mode == "background" { switchActiveHubLocally(model, to: group) }
        if mode == "disabled" { model.setPhoneChats(true) }

        let different = mode != "exchange"
        #expect(model.hub?.group == group && model.phoneChats.scope == model.phoneChatScope)
        #expect((model.phoneChatScope != oldScope) == different)
        model.applySessions([row.machineRef: [row], peer.machineRef: [peer]])
        model.selectHomeTab(.chats)
        if different {
            #expect(model.phoneChats.agents.selected == nil)
            model.open(row.key)
            let req = try #require(model.phoneAgentRequest)
            #expect(model.phoneChats.agents.take(req, in: model) != nil)
            #expect(model.draftState(row.key) !== oldCell)
            #expect(model.draftState(row.key).isEmpty && model.drafts[row.key] == nil)
            #expect(model.composerContexts[row.key] == nil && model.composerComments[row.key] == nil)
            #expect(!model.draftMarks.contains(row.key) && model.composerInbox[row.key] == nil)
            #expect(model.draftState(peer.key).text == "peer-draft")
            model.flushDraftCaches()
            await CacheWrites.drain()

            let cold = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: group,
                                         primaryToken: "sample-new", deferBootDraftsLoad: true)
            cold.loadComposerDraftsAsync()
            await CacheWrites.drain()
            for _ in 0..<100 where !cold.bootDraftsLoaded { try await Task.sleep(for: .milliseconds(5)) }
            #expect(cold.draftState(row.key).isEmpty && cold.drafts[row.key] == nil)
            #expect(cold.composerContexts[row.key] == nil && cold.composerComments[row.key] == nil)
            #expect(cold.draftState(peer.key).text == "peer-draft")

            // In-place replacement recovers the original account's saved inputs; removing a whole group
            // clears its drafts without leaving a recoverable stash behind (docs/protocol/multi-hub.md).
            replacePrimaryPairing(model, group: group, token: "sample-a", trade: false)
            await model.phoneChats.replacement?.value
            if mode == "removeReadd" {
                #expect(model.draftState(row.key).isEmpty && model.drafts[row.key] == nil)
                #expect(model.composerContexts[row.key] == nil && model.composerComments[row.key] == nil)
            } else {
                #expect(model.draftState(row.key).text == "account-a-draft")
                #expect(model.composerContexts[row.key]?.first?.msg == "msg-1")
                #expect(model.composerComments[row.key]?.first?.note == "note-1")
                #expect(model.draftMarks.contains(row.key))
            }
        } else {
            #expect(model.phoneChats.agents.selected == row.key)
            #expect(model.draftState(row.key) === oldCell && model.draftState(row.key).text == "account-a-draft")
            #expect(model.composerContexts[row.key]?.first?.msg == "msg-1")
            #expect(model.composerComments[row.key]?.first?.note == "note-1")
        }
        #expect(defaults.string(forKey: "app.tab") == "assistant")
        #expect(defaults.string(forKey: "dev.openChat") == "legacy/agent")
    }

    @Test(arguments: ["", "team"], [false, true])
    func foreignGroupAgentSelectionAndReadingOwnerInvalidateOnRealPairingChange(group: String, trade: Bool) async throws {
        let suite = "phone-foreign-pair-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite)
        defer { try? FileManager.default.removeItem(at: folder) }

        let otherGroup = group.isEmpty ? "team" : ""
        let model = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: group)
        let own = try agentSession("ordinary", group: group)
        let foreign = try agentSession("ordinary", group: otherGroup)
        model.applySessions([own.machineRef: [own], foreign.machineRef: [foreign]])

        model.selectHomeTab(.chats)
        model.open(own.key)
        #expect(model.phoneChats.agents.take(try #require(model.phoneAgentRequest), in: model) != nil)
        model.setDraft("own-draft", for: own.key)
        let savedVisit = model.phoneChats.agents.saved

        model.open(foreign.key)
        let foreignReq = try #require(model.phoneAgentRequest)
        #expect(model.phoneChats.agents.take(foreignReq, in: model) != nil)
        #expect(model.phoneChats.agents.saved == savedVisit)

        let ownOwner = model.phoneReadingOwner(for: own.key)
        let foreignOwnerBefore = model.phoneReadingOwner(for: foreign.key)
        #expect(ownOwner == model.phoneChats.scope?.suffix)
        #expect(foreignOwnerBefore != ownOwner && foreignOwnerBefore != nil)

        model.setDraft("foreign-draft", for: foreign.key)
        _ = model.composerAttachments(foreign.key)
        model.composerInbox[foreign.key] = [UIImage()]
        model.flushDraftCaches()
        await CacheWrites.drain()

        let resetBefore = model.phoneChats.agents.pairingReset
        replacePrimaryPairing(model, group: otherGroup, token: "alternate", trade: trade)
        await model.phoneChats.replacement?.value

        #expect(model.phoneChats.agents.saved == savedVisit)
        #expect(model.draftState(own.key).text == "own-draft")
        let foreignOwnerAfter = model.phoneReadingOwner(for: foreign.key)
        if trade {
            #expect(model.phoneChats.agents.selected == foreign.key)
            #expect(model.phoneChats.agents.pairingReset == resetBefore)
            #expect(model.composerInbox[foreign.key] != nil)
            #expect(foreignOwnerAfter == foreignOwnerBefore)
            #expect(model.draftState(foreign.key).text == "foreign-draft")
        } else {
            #expect(model.phoneChats.agents.selected == nil)
            #expect(model.phoneChats.agents.pairingReset == resetBefore &+ 1)
            #expect(model.composerInbox[foreign.key] == nil)
            #expect(foreignOwnerAfter != foreignOwnerBefore)
            #expect(model.draftState(foreign.key).isEmpty && model.drafts[foreign.key] == nil)
        }
    }

    @Test(arguments: ["", "team"])
    func pairingReplacementBeforeDeferredBootLoadPreservesOriginalAccountInputs(group: String) async throws {
        let suite = "phone-early-boot-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite)
        defer { try? FileManager.default.removeItem(at: folder) }

        let row = try agentSession("ordinary", group: group)
        let quote = ContextRef(kind: "quote", title: "Sample", url: "", text: "excerpt", msg: "msg-boot")
        let note = MessageComment(quoted: "line", note: "note-boot")

        let seeder = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: group)
        seeder.setDraft("persisted-before-boot", for: row.key)
        seeder.setComposerContexts([quote], for: row.key)
        seeder.setComposerComments([note], for: row.key)
        seeder.flushDraftCaches()
        await CacheWrites.drain()

        let model = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: group, deferBootDraftsLoad: true)
        let gate = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = gate.wait(timeout: .now() + 4) }
        model.loadComposerDraftsAsync()
        #expect(!model.bootDraftsLoaded)

        replacePrimaryPairing(model, group: group, token: "sample-new")
        gate.signal()
        await model.phoneChats.replacement?.value
        await CacheWrites.drain()
        for _ in 0..<100 where !model.bootDraftsLoaded { try await Task.sleep(for: .milliseconds(5)) }

        #expect(model.draftState(row.key).isEmpty && model.composerContexts[row.key] == nil && model.composerComments[row.key] == nil)
        model.flushDraftCaches()
        await CacheWrites.drain()

        replacePrimaryPairing(model, group: group, token: "sample-a")
        await model.phoneChats.replacement?.value
        #expect(model.draftState(row.key).text == "persisted-before-boot")
        #expect(model.composerContexts[row.key]?.first?.msg == "msg-boot")
        #expect(model.composerComments[row.key]?.first?.note == "note-boot")
    }

    @Test(arguments: ["", "team"])
    func explicitNonTextClearsAndConcurrentGroupReplacementsStayIsolated(group: String) async throws {
        let suite = "phone-concurrent-pair-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite)
        defer { try? FileManager.default.removeItem(at: folder) }

        let otherGroup = group.isEmpty ? "team" : ""
        let model = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: group)
        let row = try agentSession("ordinary", group: group)
        let other = try agentSession("ordinary", group: otherGroup)
        let quote = ContextRef(kind: "quote", title: "Sample", url: "", text: "excerpt", msg: "msg-clear")
        let note = MessageComment(quoted: "line", note: "note-clear")

        model.setDraft("keep-text", for: row.key)
        model.setComposerContexts([quote], for: row.key)
        model.setComposerComments([note], for: row.key)
        model.setDraft("other-saved", for: other.key)
        model.flushDraftCaches()
        await CacheWrites.drain()

        replacePrimaryPairing(model, group: group, token: "sample-a-2")
        replacePrimaryPairing(model, group: otherGroup, token: "sample-b-2")
        await model.phoneChats.replacement?.value

        // Block CacheWrites while switching both groups back and explicitly clearing quotes/comments on `row`.
        let gate = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = gate.wait(timeout: .now() + 4) }
        replacePrimaryPairing(model, group: group, token: "sample-a")
        replacePrimaryPairing(model, group: otherGroup, token: "sample-b")
        model.setComposerContexts([], for: row.key)
        model.setComposerComments([], for: row.key)
        gate.signal()
        await model.phoneChats.replacement?.value
        await CacheWrites.drain()

        #expect(model.draftState(row.key).text == "keep-text")
        #expect(model.composerContexts[row.key] == nil && model.composerComments[row.key] == nil)
        #expect(model.draftState(other.key).text == "other-saved")

        // Conversely, typing or erasing a fresh text draft while replacement restore is pending claims
        // the session so stale quotes and comments do not attach to the new edit or persist to disk.
        model.setComposerContexts([quote], for: row.key)
        model.setComposerComments([note], for: row.key)
        model.flushDraftCaches()
        await CacheWrites.drain()
        replacePrimaryPairing(model, group: group, token: "sample-a-2")
        await model.phoneChats.replacement?.value

        let eraseGate = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = eraseGate.wait(timeout: .now() + 4) }
        replacePrimaryPairing(model, group: group, token: "sample-a")
        model.setDraft("fresh-text", for: row.key)
        model.setDraft("", for: row.key)
        eraseGate.signal()
        await model.phoneChats.replacement?.value
        model.flushDraftCaches()
        await CacheWrites.drain()

        #expect(model.drafts[row.key] == nil && model.draftState(row.key).isEmpty && !model.draftMarks.contains(row.key))
        #expect(model.composerContexts[row.key] == nil && model.composerComments[row.key] == nil)
        #expect(AppModel.savedContexts(in: folder)[row.key] == nil && AppModel.savedComments(in: folder)[row.key] == nil)

        // Direct restorePhoneInputs also skips prior quotes/comments when a new draft already exists for the key.
        model.setDraft("newer-draft", for: row.key)
        let incoming = PhoneChatResume.SavedInputs(
            drafts: [row.key: "stale"],
            contexts: [row.key: [quote]],
            comments: [row.key: [note]]
        )
        model.restorePhoneInputs(incoming, group: group, excluding: PhoneChatResume.EditedInputs())
        #expect(model.drafts[row.key] == "newer-draft")
        #expect(model.composerContexts[row.key] == nil && model.composerComments[row.key] == nil)
    }

    @Test(arguments: ["", "team"])
    func ordinaryColdBootTextEditKeepsUntouchedPersistedQuotesAndComments(group: String) async throws {
        let suite = "phone-cold-boot-refs-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite)
        defer { try? FileManager.default.removeItem(at: folder) }

        let row = try agentSession("ordinary", group: group)
        let quote = ContextRef(kind: "quote", title: "Boot", url: "", text: "body", msg: "msg-boot-ref")
        let note = MessageComment(quoted: "line", note: "note-boot-ref")
        let seeder = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: group)
        seeder.setDraft("disk-text", for: row.key)
        seeder.setComposerContexts([quote], for: row.key)
        seeder.setComposerComments([note], for: row.key)
        seeder.flushDraftCaches()
        await CacheWrites.drain()

        let cold = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: group, deferBootDraftsLoad: true)
        cold.setDraft("early-typed", for: row.key)
        cold.loadComposerDraftsAsync()
        await CacheWrites.drain()
        for _ in 0..<100 where !cold.bootDraftsLoaded { try await Task.sleep(for: .milliseconds(5)) }

        #expect(cold.draftState(row.key).text == "early-typed")
        #expect(cold.composerContexts[row.key]?.first?.msg == "msg-boot-ref")
        #expect(cold.composerComments[row.key]?.first?.note == "note-boot-ref")
    }

    @Test func legacyAccountOnlyPhoneInputsReadOnceForMatchingGroupOnly() async throws {
        let suite = "phone-legacy-inputs-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite)
        defer { try? FileManager.default.removeItem(at: folder) }

        let model = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: "",
                                      primaryToken: "sample-new", peerToken: "sample-peer")
        let priorHub = PairedHub(id: "hub-default", config: ServerConfig(url: URL(string: "https://a.invalid")!, token: "sample-legacy"), group: "")
        let ownKey = SessionKey(group: "", machineID: "box", sessionID: "ordinary")
        let foreignKey = SessionKey(group: "team", machineID: "box", sessionID: "ordinary")
        let legacyKey = "phone-inputs-" + DeviceCredentialTrade.fingerprint(priorHub.phoneAccountID)
        let saved = PhoneChatResume.SavedInputs(
            drafts: [ownKey: "legacy-own", foreignKey: "legacy-other-group"],
            contexts: [ownKey: [ContextRef(kind: "quote", title: "Legacy", url: "", text: "body", msg: "m-leg")]],
            comments: [ownKey: [MessageComment(quoted: "q", note: "n-leg")]]
        )
        StateCache.save(legacyKey, saved, in: folder)
        await CacheWrites.drain()

        replacePrimaryPairing(model, group: "", token: "sample-legacy")
        await model.phoneChats.replacement?.value
        await CacheWrites.drain()

        #expect(model.draftState(ownKey).text == "legacy-own")
        #expect(model.composerContexts[ownKey]?.first?.msg == "m-leg")
        #expect(model.composerComments[ownKey]?.first?.note == "n-leg")
        #expect(model.drafts[foreignKey] == nil, "Legacy snapshot must only restore entries belonging to the target group")

        // Clearing the restored draft and cycling away/back must not re-hydrate from the consumed legacy file.
        model.setDraft("", for: ownKey)
        model.setComposerContexts([], for: ownKey)
        model.setComposerComments([], for: ownKey)
        replacePrimaryPairing(model, group: "", token: "sample-new")
        await model.phoneChats.replacement?.value
        replacePrimaryPairing(model, group: "", token: "sample-legacy")
        await model.phoneChats.replacement?.value
        #expect(model.drafts[ownKey] == nil && model.composerContexts[ownKey] == nil && model.composerComments[ownKey] == nil)
    }

    @Test func staleComposerSendSnapshotAndUnsentRestoreDropAcrossPairingChangesIncludingRoundTrip() async throws {
        let suite = "phone-stale-composer-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite)
        defer { try? FileManager.default.removeItem(at: folder) }

        let model = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: "")
        let row = try agentSession("ordinary", group: "")
        let key = row.key
        model.setDraft("old-account-unsent", for: key)
        let oldOwner = model.phoneComposerOwnership(for: "")
        let oldSnapshot = model.captureComposerSendSnapshot(for: key, rawText: "old-account-unsent")

        // Legitimate credential trade preserves ownership, snapshot consumption, and failure recovery.
        replacePrimaryPairing(model, group: "", token: "traded-device-token", trade: true)
        #expect(model.isCurrentPhoneComposerOwner(oldOwner))
        #expect(model.consumeSentComposerSnapshot(oldSnapshot, for: key))
        #expect(model.draftState(key).isEmpty)
        #expect(model.restoreUnsentDraft("recovered", for: key, owner: oldOwner))
        #expect(model.draftState(key).text == "recovered")

        // Real pairing replacement invalidates both snapshot consumption and delayed unsent restore.
        let beforeSwapOwner = model.phoneComposerOwnership(for: "")
        model.setDraft("before-swap", for: key)
        let beforeSwapSnapshot = model.captureComposerSendSnapshot(for: key, rawText: "before-swap")
        replacePrimaryPairing(model, group: "", token: "account-b")
        await model.phoneChats.replacement?.value
        model.setDraft("account-b-typing", for: key)
        #expect(!model.isCurrentPhoneComposerOwner(beforeSwapOwner))
        #expect(!model.consumeSentComposerSnapshot(beforeSwapSnapshot, for: key))
        #expect(!model.restoreUnsentDraft("before-swap", for: key, owner: beforeSwapOwner))
        #expect(model.draftState(key).text == "account-b-typing")

        // Fast A -> B -> A round-trip on the same key must still reject pre-swap callbacks via epoch.
        replacePrimaryPairing(model, group: "", token: "sample-a")
        await model.phoneChats.replacement?.value
        #expect(!model.isCurrentPhoneComposerOwner(beforeSwapOwner))
        #expect(!model.consumeSentComposerSnapshot(beforeSwapSnapshot, for: key))
        #expect(!model.restoreUnsentDraft("stale-roundtrip", for: key, owner: beforeSwapOwner))
    }

    @Test(arguments: [true, false])
    func stoppedAgentAutoResumeDropsLateOutcomeAcrossPairingChange(succeeds: Bool) async throws {
        let suite = "phone-stopped-resume-pair-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite)
        defer { try? FileManager.default.removeItem(at: folder) }

        let hub = FakeHub(url: "https://a.invalid")
        var startCont: CheckedContinuation<Data, Error>?
        var startReached = false
        hub.onAsync("POST", "/api/v1/sessions") { _ in
            startReached = true
            return try await withCheckedThrowingContinuation { cont in startCont = cont }
        }
        hub.on("POST", "/api/v1/sessions/box/ordinary/messages", json: "{}")

        let model = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: "")
        let link = try #require(model.link(""))
        link.transportForTests = try #require(hub.client.transport)
        model.linksUpForTests = true
        let machineJSON = #"{"id":"box","name":"Box","kind":"ssh","online":true,"engine_hosts":["herdr"]}"#
        model.replaceMachines("", [try JSON.decoder.decode(Machine.self, from: Data(machineJSON.utf8))])
        let stoppedJSON = """
        {"machine_id":"box","session_id":"ordinary","title":"Agent","cwd":"/tmp/p","launcher":"claude",\
        "status":"offline","state":"offline","agent":"claude","agent_surface":"cli","assistant":false,\
        "capabilities":{"read":true,"terminal":true},"read_only_reason":"stopped"}
        """
        let stopped = try JSON.decoder.decode(Session.self, from: Data(stoppedJSON.utf8))
        model.applySessions([stopped.machineRef: [stopped]])
        #expect(model.canAutoResumeStoppedAgent(stopped))

        let key = stopped.key
        model.setDraft("old-stopped-msg", for: key)
        let oldOwner = model.phoneComposerOwnership(for: "")
        let snapshot = model.captureComposerSendSnapshot(for: key, rawText: "old-stopped-msg", draftClearedBeforeSend: true, owner: oldOwner)
        model.setDraft("", for: key)

        let sendTask = Task {
            let outcome = await model.sendWithAutoResumeIfNeeded(key, text: "old-stopped-msg", isOwnerComposer: true, phoneOwner: oldOwner)
            if case .sent = outcome {
                model.consumeSentComposerSnapshot(snapshot, for: key)
                return true
            }
            model.restoreUnsentDraft("old-stopped-msg", for: key, owner: oldOwner)
            return false
        }
        defer {
            if let pending = startCont {
                startCont = nil
                pending.resume(throwing: CancellationError())
            }
        }
        for _ in 0..<200 where !(startReached && startCont != nil) { try await Task.sleep(for: .milliseconds(10)) }
        try #require(startReached && startCont != nil, "Auto-resume POST /api/v1/sessions did not reach FakeHub")

        // Replace pairing while /api/v1/sessions resume is in flight; new account types its own draft.
        replacePrimaryPairing(model, group: "", token: "sample-new")
        await model.phoneChats.replacement?.value
        model.setDraft("new-account-draft", for: key)

        let pending = try #require(startCont)
        startCont = nil
        if succeeds {
            let liveJSON = """
            {"session":{"machine_id":"box","session_id":"ordinary","title":"Agent","cwd":"/tmp/p","launcher":"claude",\
            "status":"idle","state":"idle","agent":"claude","agent_surface":"cli","assistant":false,\
            "capabilities":{"read":true,"send":true,"terminal":true}}}
            """
            pending.resume(returning: Data(liveJSON.utf8))
        } else {
            pending.resume(throwing: APIError(status: 502, message: "resume failed"))
        }
        let accepted = await sendTask.value
        #expect(!accepted)
        #expect(hub.sent("POST", "/api/v1/sessions/box/ordinary/messages").isEmpty, "Replaced pairing must never receive old account's message")
        #expect(model.draftState(key).text == "new-account-draft", "Old account callback must neither consume nor restore into new account")
        #expect(model.stoppedAgentResumeErrors[key] == nil, "Old account failure must not stamp error onto new pairing")
    }

    @Test(arguments: ["", "team"], ["same", "trade", "peer", "changed", "roundtrip", "disabled"])
    func retiredAttachmentHolderBlocksLateMutationsAndUploadsOnRealPairingChange(group: String, mode: String) async throws {
        let suite = "phone-attach-invalid-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite)
        defer { try? FileManager.default.removeItem(at: folder) }

        let otherGroup = group.isEmpty ? "team" : ""
        let model = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: group)
        let row = try agentSession("ordinary", group: group)
        let key = row.key
        model.applySessions([row.machineRef: [row]])

        let originalHolder = model.composerAttachments(key)
        let spill = MessagePhotos.spill(into: originalHolder.files, machine: key.machineRef, model: model)
        let ownerBefore = model.phoneComposerOwnership(for: group)
        if mode == "disabled" { model.setPhoneChats(false) }

        switch mode {
        case "same": break
        case "trade": replacePrimaryPairing(model, group: group, token: "sample-traded", trade: true)
        case "peer": replacePrimaryPairing(model, group: otherGroup, token: "sample-peer-new")
        case "changed", "disabled": replacePrimaryPairing(model, group: group, token: "sample-new")
        case "roundtrip":
            replacePrimaryPairing(model, group: group, token: "sample-mid")
            replacePrimaryPairing(model, group: group, token: "sample-a")
        default: break
        }
        await model.phoneChats.replacement?.value

        let currentHolder = model.composerAttachments(key)
        let expectsSame = ["same", "trade", "peer"].contains(mode)
        #expect((originalHolder === currentHolder) == expectsSame)
        #expect(originalHolder.isInvalidated == !expectsSame)
        #expect(originalHolder.files.isInvalidated == !expectsSame)
        #expect(originalHolder.videos.isInvalidated == !expectsSame)
        #expect(model.isCurrentPhoneComposerOwner(ownerBefore) == expectsSame)

        // A retired holder must never accept a late spill, file start, or video start, nor leak into the new holder.
        let marker = UIImage()
        if !expectsSame {
            #expect(spill?(marker) == false)
            let ownedSubdir = folder.appending(path: "owned-\(UUID().uuidString)", isDirectory: true)
            let tmpFile = ownedSubdir.appending(path: "late.txt")
            try FileManager.default.createDirectory(at: ownedSubdir, withIntermediateDirectories: true)
            try Data("sample".utf8).write(to: tmpFile)
            originalHolder.files.start([tmpFile], machine: key.machineRef, model: model, owned: true)
            #expect(originalHolder.files.items.isEmpty && currentHolder.files.items.isEmpty)
            #expect(!FileManager.default.fileExists(atPath: ownedSubdir.path), "Retired holder discards owned late temp subdir")
            #expect(FileManager.default.fileExists(atPath: folder.path), "State folder itself stays intact")
            #expect(currentHolder.images.isEmpty)
        }
    }

    @Test(arguments: ["", "team"], ["current", "background", "disabled", "trade", "removeGroup"])
    func interruptedPairingHandoffIsolatesColdLaunchAndRecoversOriginalAccount(group: String, mode: String) async throws {
        let suite = "phone-interrupted-handoff-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let base = FileManager.default.temporaryDirectory.appending(path: suite, isDirectory: true)
        let liveDir = base.appending(path: "live", isDirectory: true)
        let frozenDir = base.appending(path: "frozen", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: base) }

        let peerGroup = group.isEmpty ? "team" : ""
        let row = try agentSession("ordinary", group: group)
        let peer = try agentSession("ordinary", group: peerGroup)
        let quote = ContextRef(kind: "quote", title: "Sample", url: "", text: "body", msg: "msg-int")
        let note = MessageComment(quoted: "line", note: "note-int")

        let model = try twoGroupPhone(folder: liveDir, defaults: defaults, primaryGroup: group)
        model.setDraft("account-a-draft", for: row.key)
        model.setComposerContexts([quote], for: row.key)
        model.setComposerComments([note], for: row.key)
        model.setDraft("peer-draft", for: peer.key)
        model.flushDraftCaches()
        await CacheWrites.drain()

        if mode == "background" { switchActiveHubLocally(model, to: peerGroup) }
        if mode == "disabled" { model.setPhoneChats(false) }

        // Block CacheWrites to simulate abrupt exit right after registry save, before async stash/rewrite runs.
        let gate = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = gate.wait(timeout: .now() + 4) }
        defer { gate.signal() }

        let nextToken: String
        if mode == "removeGroup" {
            var r = model.registry
            r.hubs.removeAll { $0.group == group }
            model.registry = r
            model.buildLinks()
            nextToken = "removed"
        } else {
            nextToken = mode == "trade" ? "sample-traded" : "sample-new"
            replacePrimaryPairing(model, group: group, token: nextToken, trade: mode == "trade")
        }

        // Freeze the on-disk directory BEFORE releasing CacheWrites.
        try FileManager.default.copyItem(at: liveDir, to: frozenDir)
        gate.signal()
        await model.phoneChats.replacement?.value
        await CacheWrites.drain()

        // Cold relaunch reading the frozen pre-drain directory with the persisted new pairing registry.
        let reopenDefaults = try #require(UserDefaults(suiteName: suite + "-reopen"))
        defer { reopenDefaults.removePersistentDomain(forName: suite + "-reopen") }
        reopenDefaults.set(mode != "disabled", forKey: PhoneChatResume.setting)
        reopenDefaults.set(mode == "removeGroup" ? peerGroup : group, forKey: AppModel.hubGroupKey)
        let reopenRegistry: HubRegistry
        if mode == "removeGroup" {
            reopenRegistry = HubRegistry(hubs: [
                PairedHub(id: peerGroup.isEmpty ? "hub-default" : "hub-team",
                          config: ServerConfig(url: URL(string: "https://b.invalid")!, token: "sample-b"),
                          group: peerGroup)
            ])
        } else {
            var primary = PairedHub(id: group.isEmpty ? "hub-default" : "hub-team",
                                    config: ServerConfig(url: URL(string: "https://a.invalid")!, token: nextToken),
                                    group: group)
            if mode == "trade" { primary.tradedPairing = DeviceCredentialTrade.fingerprint("sample-a") }
            let other = PairedHub(id: peerGroup.isEmpty ? "hub-default" : "hub-team",
                                  config: ServerConfig(url: URL(string: "https://b.invalid")!, token: "sample-b"),
                                  group: peerGroup)
            reopenRegistry = HubRegistry(hubs: [primary, other])
        }

        let cold = AppModel(stateFolder: frozenDir, readHubRegistry: { .registry(reopenRegistry) },
                            hubSelectionDefaults: reopenDefaults, homeDefaults: reopenDefaults,
                            deferBootDraftsLoad: true)
        cold.saveRegistryForTests = { _ in }
        cold.loadComposerDraftsAsync()
        await CacheWrites.drain()
        for _ in 0..<200 where !cold.bootDraftsLoaded { try await Task.sleep(for: .milliseconds(5)) }

        #expect(cold.draftState(peer.key).text == "peer-draft", "Unrelated group must survive interrupted handoff")
        if mode == "trade" {
            #expect(cold.draftState(row.key).text == "account-a-draft")
            #expect(cold.composerContexts[row.key]?.first?.msg == "msg-int")
            #expect(cold.composerComments[row.key]?.first?.note == "note-int")
        } else {
            #expect(cold.draftState(row.key).isEmpty && cold.drafts[row.key] == nil)
            #expect(cold.composerContexts[row.key] == nil && cold.composerComments[row.key] == nil)
            #expect(!cold.draftMarks.contains(row.key))

            if mode != "removeGroup" {
                // Switching back to original account recovers its quarantined inputs safely.
                replacePrimaryPairing(cold, group: group, token: "sample-a")
                await cold.phoneChats.replacement?.value
                #expect(cold.draftState(row.key).text == "account-a-draft")
                #expect(cold.composerContexts[row.key]?.first?.msg == "msg-int")
                #expect(cold.composerComments[row.key]?.first?.note == "note-int")
            }
        }
    }

    @Test(arguments: ["", "team"])
    func unlockDefersGenericDraftLoadUntilRegistryReadableAndPreservesPostUnlockEdits(group: String) async throws {
        let suite = "phone-unlock-defer-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite, isDirectory: true)
        defer { try? FileManager.default.removeItem(at: folder) }

        let peerGroup = group.isEmpty ? "team" : ""
        let row = try agentSession("ordinary", group: group)
        let peer = try agentSession("ordinary", group: peerGroup)
        let quote = ContextRef(kind: "quote", title: "Sample", url: "", text: "body", msg: "msg-ul")
        let note = MessageComment(quoted: "line", note: "note-ul")

        let seeder = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: group)
        seeder.setDraft("prior-draft", for: row.key)
        seeder.setComposerContexts([quote], for: row.key)
        seeder.setComposerComments([note], for: row.key)
        seeder.setDraft("peer-draft", for: peer.key)
        seeder.flushDraftCaches()
        await CacheWrites.drain()

        let locked = AppModel(stateFolder: folder,
                              readHubRegistry: { .unreadable },
                              hubSelectionDefaults: defaults, homeDefaults: defaults,
                              deferBootDraftsLoad: true)
        locked.saveRegistryForTests = { _ in }
        #expect(locked.registryUnreadable && !locked.bootDraftsLoaded)

        // Requesting boot load while locked defers until unlock (zero stale data applied).
        locked.loadComposerDraftsAsync()
        await CacheWrites.drain()
        #expect(!locked.bootDraftsLoaded && locked.drafts[row.key] == nil)

        // Unlock with a replaced primary and immediately type a fresh draft before async load finishes.
        let gate = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = gate.wait(timeout: .now() + 4) }
        defer { gate.signal() }
        let unlocked = HubRegistry(hubs: [
            PairedHub(id: group.isEmpty ? "hub-default" : "hub-team",
                      config: ServerConfig(url: URL(string: "https://a.invalid")!, token: "unlocked-new"),
                      group: group),
            PairedHub(id: peerGroup.isEmpty ? "hub-default" : "hub-team",
                      config: ServerConfig(url: URL(string: "https://b.invalid")!, token: "sample-b"),
                      group: peerGroup)
        ])
        // Use the narrow local-only unlock handoff shared with `retryRegistry()` so the test touches no
        // sockets, WatchConnectivity, PushRegistrar, or navigation side effects.
        locked.adoptUnlockedRegistry(unlocked)
        locked.buildLinks()
        #expect(!locked.registryUnreadable && locked.drafts[row.key] == nil)
        locked.setDraft("typed-after-unlock", for: row.key)
        gate.signal()
        await CacheWrites.drain()
        for _ in 0..<200 where !locked.bootDraftsLoaded { try await Task.sleep(for: .milliseconds(5)) }

        #expect(locked.draftState(row.key).text == "typed-after-unlock")
        #expect(locked.composerContexts[row.key] == nil && locked.composerComments[row.key] == nil)
        #expect(locked.draftState(peer.key).text == "peer-draft")
    }

    @Test func simultaneousMultiGroupReplacementAndFailedOutgoingStashKeepDurableIsolation() async throws {
        let suite = "phone-joint-and-fail-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite, isDirectory: true)
        defer { try? FileManager.default.removeItem(at: folder) }

        let model = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: "")
        let keyA = SessionKey(group: "", machineID: "box", sessionID: "ordinary")
        let keyB = SessionKey(group: "team", machineID: "box", sessionID: "ordinary")
        model.setDraft("old-a", for: keyA)
        model.setDraft("old-b", for: keyB)
        model.flushDraftCaches()
        await CacheWrites.drain()

        // Obstruct group "" outgoing stash path with a non-empty directory so saveNow returns false.
        let accountA = try #require(model.phoneAccount(in: ""))
        let stashNameA = "phone-inputs-" + DeviceCredentialTrade.fingerprint("0..\(accountA)")
        let obstructDir = folder.appending(path: stashNameA + ".json", isDirectory: true)
        try FileManager.default.createDirectory(at: obstructDir, withIntermediateDirectories: true)
        try Data([1]).write(to: obstructDir.appending(path: "block"))

        // Simultaneously replace both groups in one registry assignment.
        var next = model.registry
        next.hubs[0].config.token = "new-a"
        next.hubs[0].tradedPairing = nil
        next.hubs[1].config.token = "new-b"
        next.hubs[1].tradedPairing = nil
        model.registry = next
        model.buildLinks()
        await model.phoneChats.replacement?.value
        await CacheWrites.drain()

        #expect(model.drafts[keyA] == nil && model.drafts[keyB] == nil)
        let onDisk = AppModel.savedDraftRecords(in: folder)
        #expect(onDisk.contains { $0.key == keyA && $0.text == "old-a" && $0.owner == accountA },
                "Sole durable copy for failed stash stays tagged under old account")
        #expect(!onDisk.contains { $0.key == keyB && $0.text == "old-b" && $0.owner == model.phoneAccount(in: "team") },
                "Simultaneous second group's old draft must never be retagged under its new account")

        // An ordinary debounced save/flush for the new account must still preserve the retained foreign copy on disk.
        model.setDraft("new-a-draft", for: keyA)
        model.flushDraftCaches()
        await CacheWrites.drain()
        let afterFlush = AppModel.savedDraftRecords(in: folder)
        #expect(afterFlush.contains { $0.key == keyA && $0.text == "old-a" && $0.owner == accountA })
        #expect(afterFlush.contains { $0.key == keyA && $0.text == "new-a-draft" && $0.owner == model.phoneAccount(in: "") })
    }

    @Test func pairingHandoffPrecheckRejectsStaleConcurrentRegistryUpdate() async throws {
        let suite = "phone-pair-concurrent-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite, isDirectory: true)
        defer { try? FileManager.default.removeItem(at: folder) }

        let model = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: "")
        let original = model.registry
        var candidateA = original
        candidateA.hubs[0].config.token = "candidate-a"
        candidateA.hubs[0].tradedPairing = nil

        let gate = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = gate.wait(timeout: .now() + 4) }
        defer { gate.signal() }

        var enteredCont: CheckedContinuation<Void, Never>?
        var didEnterWait = false
        model.onPairingHandoffWaitForTests = {
            didEnterWait = true
            enteredCont?.resume()
            enteredCont = nil
        }
        defer { model.onPairingHandoffWaitForTests = nil }

        let attemptA = UUID()
        model.activePairingAttemptID = attemptA
        let checkTask = Task { try await model.preparePhonePairingHandoff(from: original, to: candidateA, attempt: attemptA) }
        // Suspend on MainActor until handoff deterministically enters its off-main wait.
        if !didEnterWait {
            await withCheckedContinuation { c in enteredCont = c }
        }
        #expect(didEnterWait)

        // Concurrent pairing updates registry before the precheck returns.
        replacePrimaryPairing(model, group: "", token: "winner-b")
        let winning = model.registry
        gate.signal()
        var threwCancellation = false
        do {
            try await checkTask.value
        } catch {
            threwCancellation = error.isCancellation
        }
        #expect(threwCancellation, "Stale pairing precheck must throw cancellation rather than silently returning success")
        #expect(model.registry == winning)
    }

    @Test(arguments: ["", "team"])
    func multiMemberPrimaryRemovalBeforeColdBootLoadProtectsLegacyUntaggedInputs(group: String) async throws {
        let suite = "phone-multi-member-remove-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let base = FileManager.default.temporaryDirectory.appending(path: suite, isDirectory: true)
        let liveDir = base.appending(path: "live", isDirectory: true)
        let frozenDir = base.appending(path: "frozen", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: base) }

        let peerGroup = group.isEmpty ? "team" : ""
        let row = try agentSession("ordinary", group: group)
        let peer = try agentSession("ordinary", group: peerGroup)
        let quote = ContextRef(kind: "quote", title: "Legacy", url: "", text: "body", msg: "msg-mm")
        let note = MessageComment(quoted: "line", note: "note-mm")

        // Seed legacy untagged generic composer files (`owner == nil`) for both groups.
        StateCache.save("drafts", [SavedDraft(key: row.key, text: "legacy-a"), SavedDraft(key: peer.key, text: "peer-keep")], in: liveDir)
        StateCache.save("composer-contexts", [SavedContexts(key: row.key, refs: [quote])], in: liveDir)
        StateCache.save("composer-comments", [SavedComments(key: row.key, comments: [note])], in: liveDir)
        await CacheWrites.drain()

        defaults.set(true, forKey: PhoneChatResume.setting)
        defaults.set(group, forKey: AppModel.hubGroupKey)

        let primaryHub = PairedHub(id: "hub-primary", config: ServerConfig(url: URL(string: "https://a1.invalid")!, token: "tok-a1"), group: group)
        let secondaryHub = PairedHub(id: "hub-secondary", config: ServerConfig(url: URL(string: "https://a2.invalid")!, token: "tok-a2"), group: group)
        let peerHub = PairedHub(id: "hub-peer", config: ServerConfig(url: URL(string: "https://b.invalid")!, token: "tok-b"), group: peerGroup)
        let initialRegistry = HubRegistry(hubs: [primaryHub, secondaryHub, peerHub])

        // Hold CacheWrites closed so cold boot draft load is still queued when primaryHub is removed.
        let gate = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = gate.wait(timeout: .now() + 4) }
        defer { gate.signal() }

        let model = AppModel(stateFolder: liveDir, readHubRegistry: { .registry(initialRegistry) },
                             hubSelectionDefaults: defaults, homeDefaults: defaults,
                             deferBootDraftsLoad: true)
        var savedRegistry: HubRegistry?
        model.saveRegistryForTests = { savedRegistry = $0 }
        model.loadComposerDraftsAsync()

        // Remove the group's primary member (the successor secondaryHub takes over the group) and save registry.
        var afterRemoval = model.registry
        afterRemoval.hubs.removeAll { $0.id == primaryHub.id }
        model.registry = afterRemoval
        model.saveRegistry(afterRemoval)
        model.buildLinks()

        // Freeze on-disk files BEFORE CacheWrites drains (simulating abrupt exit right after saveRegistry).
        try FileManager.default.copyItem(at: liveDir, to: frozenDir)
        let persistedRegistry = try #require(savedRegistry)
        gate.signal()
        await model.phoneChats.replacement?.value
        await CacheWrites.drain()

        // Cold relaunch on the successor registry must NOT misattribute legacy untagged inputs to secondaryHub.
        let reopenDefaults = try #require(UserDefaults(suiteName: suite + "-reopen"))
        defer { reopenDefaults.removePersistentDomain(forName: suite + "-reopen") }
        reopenDefaults.set(true, forKey: PhoneChatResume.setting)
        reopenDefaults.set(group, forKey: AppModel.hubGroupKey)

        let cold = AppModel(stateFolder: frozenDir, readHubRegistry: { .registry(persistedRegistry) },
                            hubSelectionDefaults: reopenDefaults, homeDefaults: reopenDefaults,
                            deferBootDraftsLoad: true)
        cold.saveRegistryForTests = { _ in }
        cold.loadComposerDraftsAsync()
        await CacheWrites.drain()
        for _ in 0..<200 where !cold.bootDraftsLoaded { try await Task.sleep(for: .milliseconds(5)) }

        #expect(cold.drafts[row.key] == nil && cold.draftState(row.key).isEmpty)
        #expect(cold.composerContexts[row.key] == nil && cold.composerComments[row.key] == nil)
        #expect(cold.draftState(peer.key).text == "peer-keep")

        // Switching back to original primaryHub recovers its legacy draft/quote/comment intact.
        var back = cold.registry
        back.hubs.insert(primaryHub, at: 0)
        cold.registry = back
        cold.buildLinks()
        await cold.phoneChats.replacement?.value
        await CacheWrites.drain()

        #expect(cold.draftState(row.key).text == "legacy-a")
        #expect(cold.composerContexts[row.key]?.first?.msg == "msg-mm")
        #expect(cold.composerComments[row.key]?.first?.note == "note-mm")
    }

    @Test(arguments: ["", "team"])
    func atomicVersionedSnapshotsPreventCrossRevisionSplicingAndResurrectionAcrossInterruptedCuts(group: String) async throws {
        let suite = "phone-versioned-cuts-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let base = FileManager.default.temporaryDirectory.appending(path: suite, isDirectory: true)
        defer { try? FileManager.default.removeItem(at: base) }

        let peerGroup = group.isEmpty ? "team" : ""
        let row = try agentSession("ordinary", group: group)
        let peer = try agentSession("ordinary", group: peerGroup)
        let oldQuote = ContextRef(kind: "quote", title: "Old", url: "", text: "old-q", msg: "msg-old")
        let oldNote = MessageComment(quoted: "old-l", note: "note-old")
        let newQuote = ContextRef(kind: "quote", title: "New", url: "", text: "new-q", msg: "msg-new")
        let newNote = MessageComment(quoted: "new-l", note: "note-new")

        let hubA = PairedHub(id: group.isEmpty ? "hub-default" : "hub-team",
                             config: ServerConfig(url: URL(string: "https://a.invalid")!, token: "sample-a"), group: group)
        let hubB = PairedHub(id: group.isEmpty ? "hub-default" : "hub-team",
                             config: ServerConfig(url: URL(string: "https://a.invalid")!, token: "sample-b-new"), group: group)
        let hubPeer = PairedHub(id: peerGroup.isEmpty ? "hub-default" : "hub-team",
                                config: ServerConfig(url: URL(string: "https://b.invalid")!, token: "sample-peer"), group: peerGroup)
        let accA = hubA.phoneAccountID
        let accB = hubB.phoneAccountID
        let accPeer = hubPeer.phoneAccountID
        let stashA = PhoneChatResume.inputsName(group: group, account: accA)

        // Scenario 1 (Departure cut): A saved rev 1 to generic files, then edited/cleared and departed to B.
        // A's new complete snapshot (rev 2, explicit empty) is on disk, while generic files still hold rev 1.
        let depDir = base.appending(path: "dep-cut", isDirectory: true)
        StateCache.save("drafts", [SavedDraft(key: row.key, text: "old-a", owner: accA, revision: 1),
                                   SavedDraft(key: peer.key, text: "peer-ok", owner: accPeer, revision: 1)], in: depDir)
        StateCache.save("composer-contexts", [SavedContexts(key: row.key, refs: [oldQuote], owner: accA, revision: 1)], in: depDir)
        StateCache.save("composer-comments", [SavedComments(key: row.key, comments: [oldNote], owner: accA, revision: 1)], in: depDir)
        StateCache.save(stashA, PhoneChatResume.SavedInputs(drafts: [:], contexts: [:], comments: [:], revision: 2), in: depDir)
        await CacheWrites.drain()

        // Reopen on B: quarantining A's stale rev 1 generic records must NOT overwrite A's newer rev 2 empty stash.
        let bReconciled = PhoneChatResume.reconcileDiskInputs(
            drafts: AppModel.savedDraftRecords(in: depDir),
            contexts: AppModel.savedContextRecords(in: depDir),
            comments: AppModel.savedCommentRecords(in: depDir),
            currentAccounts: [group: accB, peerGroup: accPeer],
            in: depDir
        )
        #expect(bReconciled.drafts[row.key] == nil && bReconciled.drafts[peer.key] == "peer-ok")
        // Reopen back on A: explicit clear stays empty (never resurrects old-a / oldQuote / oldNote).
        let backA = PhoneChatResume.reconcileDiskInputs(
            drafts: AppModel.savedDraftRecords(in: depDir),
            contexts: AppModel.savedContextRecords(in: depDir),
            comments: AppModel.savedCommentRecords(in: depDir),
            currentAccounts: [group: accA, peerGroup: accPeer],
            in: depDir
        )
        #expect(backA.drafts[row.key] == nil && backA.contexts[row.key] == nil && backA.comments[row.key] == nil)
        #expect(backA.drafts[peer.key] == "peer-ok")

        // Scenario 2 (Return partial-write cut): A had old (rev 1) and edited all three fields to new (rev 2).
        // Staging snapshot (rev 2) is written, only drafts.json moved to rev 2 while contexts/comments still hold rev 1.
        // Recovery MUST yield one coherent version (all three from rev 2 — never new text + old quote/note).
        let midDir = base.appending(path: "mid-cut", isDirectory: true)
        StateCache.save(stashA, PhoneChatResume.SavedInputs(
            drafts: [row.key: "new-text"],
            contexts: [row.key: [newQuote]],
            comments: [row.key: [newNote]],
            revision: 2
        ), in: midDir)
        StateCache.save("drafts", [SavedDraft(key: row.key, text: "new-text", owner: accA, revision: 2),
                                   SavedDraft(key: peer.key, text: "peer-ok", owner: accPeer, revision: 1)], in: midDir)
        StateCache.save("composer-contexts", [SavedContexts(key: row.key, refs: [oldQuote], owner: accA, revision: 1)], in: midDir)
        StateCache.save("composer-comments", [SavedComments(key: row.key, comments: [oldNote], owner: accA, revision: 1)], in: midDir)
        await CacheWrites.drain()

        let midRecovered = PhoneChatResume.reconcileDiskInputs(
            drafts: AppModel.savedDraftRecords(in: midDir),
            contexts: AppModel.savedContextRecords(in: midDir),
            comments: AppModel.savedCommentRecords(in: midDir),
            currentAccounts: [group: accA, peerGroup: accPeer],
            in: midDir
        )
        #expect(midRecovered.drafts[row.key] == "new-text")
        #expect(midRecovered.contexts[row.key]?.first?.msg == "msg-new")
        #expect(midRecovered.comments[row.key]?.first?.note == "note-new")
        #expect(midRecovered.drafts[peer.key] == "peer-ok")
    }

    @Test func pairingHandoffRejectsSignOutStartedDuringWaitAndPreservesOtherTunnels() async throws {
        let suite = "phone-pair-signout-wait-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite, isDirectory: true)
        defer { try? FileManager.default.removeItem(at: folder) }

        let model = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: "")
        let original = model.registry
        var candidate = original
        candidate.hubs[0].config.token = "candidate-signout"
        candidate.hubs[0].tradedPairing = nil

        let gate = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = gate.wait(timeout: .now() + 4) }
        defer { gate.signal() }

        var enteredCont: CheckedContinuation<Void, Never>?
        var didEnterWait = false
        model.onPairingHandoffWaitForTests = {
            didEnterWait = true
            enteredCont?.resume()
            enteredCont = nil
        }
        defer { model.onPairingHandoffWaitForTests = nil }

        let attempt = UUID()
        model.activePairingAttemptID = attempt
        let task = Task { try await model.preparePhonePairingHandoff(from: original, to: candidate, attempt: attempt) }
        if !didEnterWait {
            await withCheckedContinuation { c in enteredCont = c }
        }
        #expect(didEnterWait)

        // Sign-out starts only AFTER handoff entered its suspension point.
        model.hubSignOut = .group("")
        defer { model.hubSignOut = nil }
        gate.signal()

        var caughtSignOut = false
        do {
            try await task.value
        } catch let api as APIError {
            caughtSignOut = api.status == 0 && !api.message.isEmpty
        }
        #expect(caughtSignOut, "Sign-out starting during handoff wait must reject pairing before commit")
        #expect(model.registry == original)
    }

    @Test(arguments: ["", "team"], [false, true])
    func flushDuringPendingEmptyAccountRestorePersistsFirstDraftWithoutLosingPriorOrPeer(group: String, hadExistingTarget: Bool) async throws {
        let suite = "phone-pending-flush-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite, isDirectory: true)
        defer { try? FileManager.default.removeItem(at: folder) }

        let peerGroup = group.isEmpty ? "team" : ""
        let row = try agentSession("ordinary", group: group)
        let peer = try agentSession("ordinary", group: peerGroup)
        let quoteA = ContextRef(kind: "quote", title: "A", url: "", text: "body-a", msg: "msg-a")
        let noteA = MessageComment(quoted: "line-a", note: "note-a")
        let quoteB = ContextRef(kind: "quote", title: "B", url: "", text: "body-b", msg: "msg-b")
        let noteB = MessageComment(quoted: "line-b", note: "note-b")

        let model = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: group)
        model.setDraft("account-a-draft", for: row.key)
        model.setComposerContexts([quoteA], for: row.key)
        model.setComposerComments([noteA], for: row.key)
        model.setDraft("peer-untouched", for: peer.key)
        model.flushDraftCaches()
        await CacheWrites.drain()

        if hadExistingTarget {
            // Control: B already had a prior stash before A -> B.
            replacePrimaryPairing(model, group: group, token: "sample-b-fresh")
            await model.phoneChats.replacement?.value
            await CacheWrites.drain()
            model.setDraft("older-b-draft", for: row.key)
            model.flushDraftCaches()
            await CacheWrites.drain()
            replacePrimaryPairing(model, group: group, token: "sample-a")
            await model.phoneChats.replacement?.value
            await CacheWrites.drain()
        }

        // Hold CacheWrites via a bounded gate while switching A -> B so B's restore lookup is genuinely pending.
        let gate = DispatchSemaphore(value: 0)
        var savedRegistry: HubRegistry?
        model.saveRegistryForTests = { saved in
            savedRegistry = saved
            CacheWrites.enqueue { _ = gate.wait(timeout: .now() + 4) }
        }
        defer { gate.signal() }

        var next = model.registry
        if let idx = next.hubs.firstIndex(where: { $0.group == group }) {
            next.hubs[idx].config.token = "sample-b-fresh"
            next.hubs[idx].tradedPairing = nil
        }
        try await model.preparePhonePairingHandoff(from: model.registry, to: next)
        model.registry = next
        model.saveRegistry(next)
        model.buildLinks()

        #expect(model.phoneChats.hasPendingReplacement(in: group))
        // Edit B's first draft/quote/comment and simulate backgrounding BEFORE B's restore finishes.
        model.setDraft("b-first-draft", for: row.key)
        model.setComposerContexts([quoteB], for: row.key)
        model.setComposerComments([noteB], for: row.key)
        model.flushDraftCaches()

        // Now allow B's restore lookup and persistence to finish cleanly (zero faults, no early exit).
        gate.signal()
        await model.phoneChats.replacement?.value
        await CacheWrites.drain()

        // Cold relaunch on the saved registry and same folder must retain B's first draft/quote/comment and peer.
        let reopenDefaults = try #require(UserDefaults(suiteName: suite + "-reopen"))
        defer { reopenDefaults.removePersistentDomain(forName: suite + "-reopen") }
        reopenDefaults.set(true, forKey: PhoneChatResume.setting)
        reopenDefaults.set(group, forKey: AppModel.hubGroupKey)

        let persisted = try #require(savedRegistry)
        let cold = AppModel(stateFolder: folder, readHubRegistry: { .registry(persisted) },
                            hubSelectionDefaults: reopenDefaults, homeDefaults: reopenDefaults,
                            deferBootDraftsLoad: true)
        cold.saveRegistryForTests = { _ in }
        cold.loadComposerDraftsAsync()
        await CacheWrites.drain()
        for _ in 0..<200 where !cold.bootDraftsLoaded { try await Task.sleep(for: .milliseconds(5)) }

        #expect(cold.draftState(row.key).text == "b-first-draft")
        #expect(cold.composerContexts[row.key]?.first?.msg == "msg-b")
        #expect(cold.composerComments[row.key]?.first?.note == "note-b")
        #expect(cold.draftState(peer.key).text == "peer-untouched")

        // Switching back to A still recovers A's original inputs intact.
        replacePrimaryPairing(cold, group: group, token: "sample-a")
        await cold.phoneChats.replacement?.value
        await CacheWrites.drain()
        #expect(cold.draftState(row.key).text == "account-a-draft")
        #expect(cold.composerContexts[row.key]?.first?.msg == "msg-a")
        #expect(cold.composerComments[row.key]?.first?.note == "note-a")
        #expect(cold.draftState(peer.key).text == "peer-untouched")
    }

    @Test func asyncColdSnapshotArrivalCompletesPendingAgentResumeAndPreservesExplicitOpen() async throws {
        let suite = "phone-async-snap-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite, isDirectory: true)
        defer { try? FileManager.default.removeItem(at: folder) }

        let first = try agentSession("first-agent", group: "")
        let second = try agentSession("second-agent", group: "")

        // Seed first-agent as the saved last Agent, then cold-start before disk snapshot lands.
        let seeder = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: "")
        seeder.applySessions([first.machineRef: [first, second]])
        seeder.open(first.key)
        let seedReq = try #require(seeder.phoneAgentRequest)
        #expect(seeder.phoneChats.agents.take(seedReq, in: seeder) != nil)
        #expect(seeder.phoneChats.agents.selected == first.key)

        // Case 1: Enter Agents BEFORE async snapshot arrives -> pending -> snapshot arrives -> resumes first-agent.
        let cold = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: "")
        cold.selectHomeTab(.chats)
        #expect(cold.phoneChats.agents.selected == nil && cold.phoneChats.agents.pending != nil)
        var restored = SnapshotStore.Restored()
        restored.sessions = [first, second]
        restored.restoredAny = true
        cold.applyRestoredSnapshot(restored)
        #expect(cold.phoneChats.agents.selected == first.key)
        #expect(cold.phoneChats.agents.pending == nil)

        // Case 2: Explicitly open second-agent BEFORE async snapshot arrives -> snapshot lands -> persists second-agent.
        let coldExplicit = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: "")
        coldExplicit.open(second.key)
        let req2 = try #require(coldExplicit.phoneAgentRequest)
        #expect(coldExplicit.phoneChats.agents.take(req2, in: coldExplicit) != nil)
        #expect(coldExplicit.phoneChats.agents.selected == second.key)
        coldExplicit.applyRestoredSnapshot(restored)
        #expect(coldExplicit.phoneChats.agents.selected == second.key)

        // Re-entering Agents on a fresh launch resumes second-agent (not stale first-agent).
        let verify = try twoGroupPhone(folder: folder, defaults: defaults, primaryGroup: "")
        verify.applySessions([first.machineRef: [first, second]])
        verify.selectHomeTab(.chats)
        #expect(verify.phoneChats.agents.selected == second.key)
    }

    @Test func untouchedDeviceDoesNotInterceptPairingDrafts() async throws {
        let suite = "phone-untouched-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = FileManager.default.temporaryDirectory.appending(path: suite)
        defer { try? FileManager.default.removeItem(at: folder) }

        let registry = HubRegistry(hubs: [PairedHub(id: "first", config: ServerConfig(url: URL(string: "https://a.invalid")!, token: "sample-a"))])
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) },
                             hubSelectionDefaults: defaults, homeDefaults: defaults)
        model.saveRegistryForTests = { _ in }
        #expect(!model.phoneChats.hasRun && !model.usesPhoneChats)
        let row = try agentSession("ordinary")
        model.setDraft("regular-draft", for: row.key)
        let owner = model.phoneComposerOwnership(for: "")
        replacePrimaryPairing(model, group: "", token: "sample-new")
        #expect(model.phoneChats.replacement == nil)
        #expect(model.drafts[row.key] == "regular-draft")
        #expect(model.isCurrentPhoneComposerOwner(owner))
        #expect(defaults.object(forKey: PhoneChatResume.setting) == nil)
    }

    @Test func barEditsAreLocalAndTransactionalIncludingAnEmptySearch() throws {
        try withPhone { model, defaults in
            let bar = PhoneBarEditor()
            let scope = try #require(model.phoneChatScope)
            model.phoneChats.saveBar([], for: scope)
            bar.follow(model)
            defer { bar.stop() }
            let agent = try #require(bar.main.first { $0.id == "agents" })
            let legacy = defaults.stringArray(forKey: "shell.tabs.pins")
            bar.query = "no such destination"
            #expect(bar.main.isEmpty)
            bar.edit()
            #expect(bar.query.isEmpty && !bar.main.isEmpty)
            bar.choose(agent)
            #expect(bar.tabs.map(\.id) == ["assistant", "agents", "more"])
            bar.cancel()
            #expect(bar.tabs.map(\.id) == ["assistant", "more"])
            bar.edit()
            bar.choose(agent)
            bar.confirm(in: model)
            #expect(model.phoneChats.bar == ["agents"])
            #expect(defaults.stringArray(forKey: "shell.tabs.pins") == legacy)
            bar.edit()
            bar.place(agent, at: nil)
            bar.stop()
            #expect(!bar.editing && bar.tabs.map(\.id) == ["assistant", "agents", "more"])
        }
    }

    @Test func agentsListKeepsNominalPhoneFilterAndSectionBoundaries() throws {
        let apple = URL(filePath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let listView = try String(contentsOf: apple.appending(path: "Persona/Views/Chats/AgentsListView.swift"), encoding: .utf8)
        for decl in [
            "private struct AgentsListTopSectionsView: View",
            "private struct AgentsPhoneFiltersView: View",
            "private struct AgentsPhoneSectionsView: View",
            "private struct AgentsPinnedSectionView: View",
            "private struct AgentsByRecentListView: View",
        ] {
            #expect(listView.contains(decl), "AgentsListView.swift must keep nominal View boundary `\(decl)`")
        }
        let marker = "func agentList("
        let styledMarker = "func styledAgentList"
        let start = try #require(listView.range(of: marker)?.lowerBound)
        let end = try #require(listView.range(of: styledMarker)?.lowerBound)
        let agentListBody = String(listView[start..<end])
        #expect(agentListBody.contains("AgentsListTopSectionsView("))
        #expect(agentListBody.contains("AgentsPhoneSectionsView("))
        #expect(agentListBody.contains("AgentsPinnedSectionView("))
        #expect(agentListBody.contains("AgentsByRecentListView("))
        #expect(!agentListBody.contains("phoneGroups("), "agentList(...) must delegate phone sections through AgentsPhoneSectionsView")
        #expect(!agentListBody.contains("phoneFilters("), "agentList(...) must keep phone filters inside AgentsListTopSectionsView")
        #expect(!agentListBody.contains("AnyView("), "agentList(...) must not introduce inner AnyView wrappers")

        let topStart = try #require(listView.range(of: "private struct AgentsListTopSectionsView: View")?.lowerBound)
        let topEnd = try #require(listView.range(of: "private struct AgentsListUnreadSectionsView: View")?.lowerBound)
        let topBody = String(listView[topStart..<topEnd])
        #expect(topBody.contains("AgentsPhoneFiltersView("))
        #expect(!topBody.contains("AnyView("))
    }
}
