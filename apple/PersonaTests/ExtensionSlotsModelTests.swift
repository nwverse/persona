import Foundation
import SwiftUI
import Testing
import os
@testable import Persona
import PersonaWire
import PersonaExtensionWire

/// The plugins' UI slots (docs/extensions/extensions.md「UI slots」): what the hub lists and the app keeps (entries, cards, badges),
/// the new items (chart, stat_grid), refresh_after, and the plugin_ui event.
@MainActor struct ExtensionSlotsModelTests {
    private static let all = #"""
    {"ui":[{"extension":"example-gateway","extension_name":"Example 网关面板","id":"usage","title":"用量","placement":"nav_page","size":"full",
            "icon":"chart","badge":{"text":"3","tone":"danger"}},
           {"extension":"example-gateway","id":"alerts","title":"提醒","placement":"nav_page","icon":"sparkles"},
           {"extension":"other","id":"future","title":"以后的位置","placement":"toolbar_action"},
           {"extension":"example-gateway","id":"home","title":"概况","placement":"plugin_page"},
           {"extension":"example-gateway","id":"today","title":"今天的用量","placement":"overview_card","size":"compact","opens":"usage"},
           {"extension":"example-gateway","id":"plain","title":"不能点的卡片","placement":"overview_card","size":"compact"}]}
    """#

    private func slots(_ hub: FakeHub, features: Set<String> = ["plugin_ui_slots"]) -> ExtensionSlots {
        hub.on("GET", "/api/v1/extensions/-/ui") { req in
            #expect(req.query["placement"] == nil, "one list of every slot")
            return Data(Self.all.utf8)
        }
        return ExtensionSlots(deps: .init(api: { hub.client }), features: { features })
    }

    @Test func entriesCardsAndBadges() async throws {
        let hub = FakeHub()
        let s = slots(hub)
        await s.reload()
        #expect(s.pages.map(\.id) == ["usage", "alerts"], "a placement this app does not know is left out")
        #expect(s.pages[0].ownerName == "Example 网关面板" && s.pages[0].badge == ExtensionBadge(text: "3", tone: "danger"))
        #expect(s.cards.map(\.id) == ["today", "plain"])
        #expect(ExtensionSlots.icon("chart") == Theme.Icon.pluginChart && ExtensionSlots.icon("sparkles") == Theme.Icon.plugins)
        #expect(s.opened(by: s.cards[0])! == ("usage", "用量") && s.opened(by: s.cards[1]) == nil)
        #expect(s.total.count == 3 && !s.total.dot)

        // The plugin's badge changes (plugin_ui): a word only is a dot on Settings; cleared, nothing.
        s.received(plugin: "example-gateway", id: "usage", badge: ExtensionBadge(text: "新"), group: "", manager: nil)
        #expect(s.pages[0].badge?.text == "新" && s.total.count == 0 && s.total.dot)
        s.received(plugin: "example-gateway", id: "alerts", badge: ExtensionBadge(text: "2"), group: "", manager: nil)
        #expect(s.total.count == 2 && !s.total.dot, "numbers add up; words make no dot when there is a number")
        s.received(plugin: "example-gateway", id: "usage", badge: nil, group: "", manager: nil)
        s.received(plugin: "example-gateway", id: "alerts", badge: nil, group: "", manager: nil)
        s.received(plugin: "nobody", id: "usage", badge: ExtensionBadge(text: "9"), group: "", manager: nil)
        #expect(s.total.count == 0 && !s.total.dot)

        // A card's model draws compact, and is kept while the card is listed.
        let m = try #require(s.model(for: s.cards[0]))
        #expect(m.context.size == "compact" && s.model(for: s.cards[0]) === m)
    }

    @Test func slotsWithTheSameLocalIDHaveDistinctListIdentities() throws {
        let slots = try JSON.decoder.decode([ExtensionUIPlace].self, from: Data(
            #"[{"extension":"example-a","id":"status","title":"A","placement":"overview_card"},{"extension":"example-b","id":"status","title":"B","placement":"overview_card"}]"#.utf8
        ))
        #expect(slots.map(\.id) == ["status", "status"])
        #expect(slots.map(\.scopedID) == ["example-a/status", "example-b/status"])
    }

    @Test func duplicateLocalNavPageIDsShowSelectAndOpenIndependently() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/extensions/-/ui", json: #"""
        {"ui":[
          {"extension":"example-alpha","id":"home","title":"Alpha Home","placement":"nav_page","icon":"house"},
          {"extension":"example-beta","id":"home","title":"Beta Home","placement":"nav_page","icon":"sparkles"}
        ]}
        """#)
        hub.on("POST", "/api/v1/extensions/example-alpha/-/ui/home", json: #"{"view":{"title":"Alpha View","sections":[]}}"#)
        hub.on("POST", "/api/v1/extensions/example-beta/-/ui/home", json: #"{"view":{"title":"Beta View","sections":[]}}"#)
        var api = hub.client
        api.extensionsAPI = true
        let client = api
        let s = ExtensionSlots(deps: .init(api: { client }), features: { ["extensions", "extension_ui_slots"] })
        await s.reload()

        #expect(s.pages.count == 2)
        #expect(s.pages.map(\.id) == ["home", "home"])
        #expect(s.pages.map(\.scopedID) == ["example-alpha/home", "example-beta/home"])

        let routeA = try #require(s.route(for: s.pages[0]))
        let routeB = try #require(s.route(for: s.pages[1]))
        #expect(routeA.id.contribution == "example-alpha/home" && routeB.id.contribution == "example-beta/home")
        #expect(routeA != routeB)

        let rootA = try #require(SidebarPageRoot.of(.extensionPage(routeA)))
        let rootB = try #require(SidebarPageRoot.of(.extensionPage(routeB)))
        #expect(rootA != rootB)

        var roots = SidebarPageRoots()
        let openA = roots.select(rootA, path: NavigationPath())
        #expect(openA.move == .switchRoot && openA.root == rootA)
        #expect(AssistantSidebar.isExtensionSelected(routeA, shown: openA.root.place))
        #expect(!AssistantSidebar.isExtensionSelected(routeB, shown: openA.root.place))

        let openB = roots.select(rootB, path: NavigationPath())
        #expect(openB.move == .switchRoot && openB.root == rootB)
        #expect(!AssistantSidebar.isExtensionSelected(routeA, shown: openB.root.place))
        #expect(AssistantSidebar.isExtensionSelected(routeB, shown: openB.root.place))

        let viewA = ExtensionViewModel(plugin: routeA.owner, ui: routeA.ui, deps: .init(api: { client }))
        let viewB = ExtensionViewModel(plugin: routeB.owner, ui: routeB.ui, deps: .init(api: { client }))
        await viewA.load()
        await viewB.load()
        #expect(viewA.view?.title == "Alpha View" && viewB.view?.title == "Beta View")
        #expect(hub.sent("POST", "/api/v1/extensions/example-alpha/-/ui/home").count == 1)
        #expect(hub.sent("POST", "/api/v1/extensions/example-beta/-/ui/home").count == 1)

        s.received(plugin: "example-beta", id: "home", badge: ExtensionBadge(text: "2", tone: "danger"), group: "", manager: nil)
        #expect(s.pages[0].badge == nil && s.pages[1].badge?.text == "2")
    }

    @Test func anOlderHubIsNotAsked() async throws {
        let hub = FakeHub()
        let s = slots(hub, features: ["plugins", "plugin_manager"])
        await s.reload()
        #expect(s.pages.isEmpty && s.cards.isEmpty && hub.sent("GET", "/api/v1/extensions/-/ui").isEmpty)
    }

    @MainActor private final class PendingReply {
        private var reply: CheckedContinuation<Data, Never>?
        private var started: CheckedContinuation<Void, Never>?

        func response() async -> Data {
            await withCheckedContinuation { continuation in
                reply = continuation
                started?.resume()
                started = nil
            }
        }

        func waitForRequest() async {
            if reply != nil { return }
            await withCheckedContinuation { started = $0 }
        }

        func finish(_ json: String) {
            reply?.resume(returning: Data(json.utf8))
            reply = nil
        }
    }

    @Test func theCurrentExtensionRoutesAndBadgeEvents() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/extensions/-/ui", json: Self.all)
        var api = hub.client
        api.extensionsAPI = true
        let client = api
        let s = ExtensionSlots(deps: .init(api: { client }), features: { ["extensions", "extension_ui_slots"] })
        await s.reload()
        #expect(s.pages.map(\.owner) == ["example-gateway", "example-gateway"])
        #expect(s.cards.map(\.id) == ["today", "plain"])
        #expect(hub.sent("GET", "/api/v1/extensions/-/ui").count == 1)
        let data = Data(#"{"type":"extension_ui","extension":"example-gateway","id":"usage","badge":{"text":"4","tone":"positive"}}"#.utf8)
        guard case .pluginBadge(let owner, let id, let badge, _, _)? = ServerEvent.decode(data) else {
            Issue.record("The extension badge event was not decoded"); return
        }
        s.received(plugin: owner, id: id, badge: badge, group: "", manager: nil)
        #expect(s.total.count == 4 && s.pages[0].badge?.tone == "positive")
        #expect(hub.sent("GET", "/api/v1/extensions/-/ui").count == 1, "a badge push does not reload the catalog")
    }

    private static let currentPath = "/api/v1/extensions/-/ui"
    private static let hubSlots = #"""
    {"ui":[{"extension":"example","id":"home","title":"First page","placement":"nav_page"},
           {"extension":"example","id":"overview","title":"First card","placement":"overview_card"},
           {"extension":"example","id":"detail","title":"First item","placement":"inbox_item","connector":"lark"}]}
    """#

    private func pairedApp(_ first: FakeHub, _ second: FakeHub) throws -> AppModel {
        let name = "extension-slots-" + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: name))
        let folder = FileManager.default.temporaryDirectory.appending(path: name)
        let app = AppModel(stateFolder: folder, hubSelectionDefaults: defaults)
        app.linkHooksForTests = (transport: try #require(first.client.transport), socket: { SyncSocket() })
        app.registry = HubRegistry(hubs: [
            PairedHub(id: "first", config: first.client.config, group: ""),
            PairedHub(id: "second", config: second.client.config, group: "second"),
        ])
        app.buildLinks()
        for (group, hub) in [("", first), ("second", second)] {
            let link = try #require(app.link(group))
            link.transportForTests = try #require(hub.client.transport)
            link.received(HubHello(features: ["extensions", "extension_ui_slots"]))
        }
        app.rememberHubGroup("")
        return app
    }

    @Test(arguments: [true, false])
    func switchingHubsReadsTheCurrentCatalogAndPinsItsChildren(empty: Bool) async throws {
        let first = FakeHub()
        // Two groups are distinct even when the configured address is the same.
        let second = FakeHub()
        let firstList = Self.hubSlots
        let secondList = empty ? #"{"ui":[]}"# : firstList.replacingOccurrences(of: "First", with: "Second")
        first.on("GET", Self.currentPath, json: firstList)
        second.on("GET", Self.currentPath, json: secondList)
        let cardPath = "/api/v1/extensions/example/-/ui/overview"
        first.on("POST", cardPath, json: #"{"view":{"title":"First card view","sections":[]}}"#)
        second.on("POST", cardPath, json: #"{"view":{"title":"Second card view","sections":[]}}"#)
        let app = try pairedApp(first, second)
        let slots = ExtensionSlots(app: app)
        let inbox = InboxItemSlots(app: app)
        let firstSource = ExtensionSlots.source(app)
        await slots.reload(for: firstSource)
        await inbox.reload(for: firstSource)
        let firstCard = try #require(slots.cardPages.first)
        let firstPage = try #require(slots.pages.first)
        let firstRoute = try #require(slots.route(for: firstPage))
        #expect(firstPage.title == "First page" && firstCard.group == "")
        #expect(inbox.place(for: "lark")?.title == "First item")

        app.rememberHubGroup("second")
        let secondSource = ExtensionSlots.source(app)
        #expect(firstSource.scope?.hub == secondSource.scope?.hub && firstSource != secondSource)
        #expect(slots.pages.isEmpty && slots.cards.isEmpty && inbox.places == nil)
        await slots.reload(for: secondSource)
        await inbox.reload(for: secondSource)
        #expect(first.sent("GET", Self.currentPath).count == 2)
        #expect(second.sent("GET", Self.currentPath).compactMap { $0.query["placement"] } == ["inbox_item"])
        #expect(second.sent("GET", Self.currentPath).count == 2)

        await firstCard.load()
        #expect(firstCard.view?.title == "First card view", "the old model remains bound to its original Hub")
        if empty {
            #expect(slots.pages.isEmpty && slots.cards.isEmpty && slots.cardPages.isEmpty && inbox.places == [])
        } else {
            let secondPage = try #require(slots.pages.first)
            let secondRoute = try #require(slots.route(for: secondPage))
            let secondCard = try #require(slots.cardPages.first)
            #expect(secondPage.title == "Second page" && inbox.place(for: "lark")?.title == "Second item")
            #expect(firstRoute.id != secondRoute.id && secondRoute.scope.group == "second")
            #expect(secondCard !== firstCard && secondCard.group == "second")
            await secondCard.load()
            #expect(secondCard.view?.title == "Second card view")
            ExtensionUIRegistry.shared.invalidate(extension: secondCard.plugin, ui: secondCard.ui, group: "second")
            #expect(secondCard.stale && !firstCard.stale)
        }
    }

    @Test func anInboxDetailUsesItsItemsManager() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.currentPath) { req in
            #expect(req.query["placement"] == "inbox_item")
            return Data(Self.hubSlots.utf8)
        }
        let detailPath = "/api/v1/extensions/example/-/ui/detail"
        hub.on("POST", detailPath, json: #"{"view":{"title":"Item details","sections":[]}}"#)
        let app = try pairedApp(hub, FakeHub())
        app.managerRosters[""] = ManagerRoster(managers: [
            HubManager(id: "assistant", name: "Home", online: true, isDefault: true, builtin: true),
            HubManager(id: "work", name: "Work", online: true),
        ], defaultID: "assistant")
        let inbox = InboxItemSlots(app: app)
        await inbox.reload()
        let item = try JSON.decoder.decode(InboxItem.self, from: Data(#"""
        {"id":"lark:f1:1","source":"lark","kind":"group","account":"a","account_name":"a","title":"Item","preview":"","count":1,"manager":"work"}
        """#.utf8))
        let detail = InboxItemSlotModel(item: item, app: app, activeSlots: inbox)
        await detail.start()
        let page = try #require(detail.page)
        #expect(page.group == "" && page.selectedManager == "work")
        #expect(hub.sent("GET", Self.currentPath).map { $0.headers[APIClient.managerHeader] } == [nil, "work"])
        #expect(hub.sent("POST", detailPath).first?.headers[APIClient.managerHeader] == "work")

        app.rememberHubGroup("second")
        #expect(!detail.isCurrent)
    }

    @Test func aLateInboxCatalogCannotRestoreThePreviousHubsContributions() async {
        let pending = PendingReply()
        let first = FakeHub()
        first.onAsync("GET", Self.currentPath) { _ in await pending.response() }
        let second = FakeHub(url: "https://second.example")
        second.on("GET", Self.currentPath, json: #"{"ui":[]}"#)
        var current = first.client
        current.extensionsAPI = true
        let slots = InboxItemSlots(deps: .init(api: { current }), features: { ["extension_ui_slots"] })
        let reading = Task { await slots.reload() }
        await pending.waitForRequest()
        current = second.client
        current.extensionsAPI = true
        await slots.reload()
        pending.finish(Self.hubSlots)
        await reading.value
        #expect(slots.places == [] && slots.place(for: "lark") == nil)
        #expect(second.sent("GET", Self.currentPath).count == 1)
    }

    @Test func aLateReplyCannotRestoreThePreviousHubsSlots() async {
        let pending = PendingReply()
        var old = FakeHub().client
        old.transport = { _ in await pending.response() }
        let newer = FakeHub(url: "https://second.example")
        newer.on("GET", "/api/v1/extensions/-/ui", json: #"{"ui":[{"extension":"new-owner","id":"new-page","title":"New page","placement":"nav_page"}]}"#)
        var current = old
        let s = ExtensionSlots(deps: .init(api: { current }), features: { ["extension_ui_slots"] })
        let first = Task { await s.reload() }
        await pending.waitForRequest()
        current = newer.client
        await s.reload()
        pending.finish(Self.all)
        await first.value
        #expect(s.pages.map(\.owner) == ["new-owner"] && s.cards.isEmpty)
        #expect(s.total.count == 0 && !s.total.dot)
    }

    @Test func aLateReplyCannotRestoreSlotsAfterFeatureRemoval() async {
        let pending = PendingReply()
        var api = FakeHub().client
        api.transport = { _ in await pending.response() }
        let client = api
        var features: Set<String> = ["extension_ui_slots"]
        let s = ExtensionSlots(deps: .init(api: { client }), features: { features })
        let first = Task { await s.reload() }
        await pending.waitForRequest()
        features = []
        await s.reload()
        pending.finish(Self.all)
        await first.value
        #expect(s.pages.isEmpty && s.cards.isEmpty && s.cardPages.isEmpty)
        #expect(s.total.count == 0 && !s.total.dot)
    }

    @Test func aNewerReloadWinsOnTheSameHub() async {
        let pending = PendingReply()
        var slow = FakeHub().client
        slow.transport = { _ in await pending.response() }
        let fresh = FakeHub()
        fresh.on("GET", "/api/v1/extensions/-/ui", json: #"{"ui":[]}"#)
        var current = slow
        let s = ExtensionSlots(deps: .init(api: { current }), features: { ["extension_ui_slots"] })
        let first = Task { await s.reload() }
        await pending.waitForRequest()
        current = fresh.client
        await s.reload()
        pending.finish(Self.all)
        await first.value
        #expect(s.pages.isEmpty && s.cards.isEmpty)
    }

    private static let chartView = #"""
    {"view":{"refresh_after":300,"sections":[{"items":[
      {"type":"stat_grid","stats":[{"label":"今天","value":"1.2M","detail":"+12% 比昨天","tone":"caution"},{"label":"费用","value":"¥36.20"}]},
      {"type":"chart","kind":"bar","title":"近 7 天","unit":"tokens","stacked":true,"series":[
        {"name":"输入","points":[{"label":"11-01","value":1200000,"display":"1.2M"},{"label":"11-02","value":800000}]},
        {"name":"输出","tone":"positive","points":[{"label":"11-01","value":300000},{"label":"11-02","value":250000}]}]},
      {"type":"hologram","beam":{"color":"red"}},
      {"type":"field","name":"note","label":"备注","kind":"text","value":"plugin"}]}]}}
    """#

    @Test func chartsStatsAndItemsThisAppDoesNotKnow() async throws {
        let hub = FakeHub()
        var draws = 0
        hub.on("POST", "/api/v1/extensions/example-gateway/-/ui/today") { _ in draws += 1; return Data(Self.chartView.utf8) }
        let page = ExtensionViewModel(plugin: "example-gateway", ui: "today", context: ExtensionUIContext.here(machine: "macbook", size: "compact"),
                                   deps: .init(api: { hub.client }))
        await page.load()
        let v = try #require(page.view, "an item of a kind this app does not know does not lose the view")
        let items = v.sections[0].items
        #expect(items.map(\.type) == ["stat_grid", "chart", "hologram", "field"])
        #expect(items[0].statGrid?.stats.map(\.value) == ["1.2M", "¥36.20"] && items[0].statGrid?.stats[0].tone == "caution")
        let chart = try #require(items[1].chart)
        #expect(chart.kind == "bar" && chart.stacked == true && chart.unit == "tokens" && chart.series.count == 2)
        #expect(chart.series[0].points[0].display == "1.2M" && chart.series[0].points[1].display == nil)
        #expect(chart.series[1].tone == "positive" && chart.series[1].points.map(\.value) == [300000, 250000])
        #expect(ExtensionUIStyle.series(nil) == nil && ExtensionUIStyle.series("positive") == Theme.positive)
        #expect(ExtensionUIStyle.series("bogus") == ExtensionUIStyle.series("neutral"), "a tone this app does not know is neutral")

        // The context: the machine, the card's size, the app's time zone, platform and UI version.
        let body = try JSON.decoder.decode(JSONValue.self, from: hub.sent("POST", "/api/v1/extensions/example-gateway/-/ui/today")[0].body ?? Data())
        #expect(body["context"]?["machine"] == .string("macbook") && body["context"]?["size"] == .string("compact"))
        #expect(body["context"]?["ui_version"] == .number(18), "a card is drawn by the app's renderer (cardVersion)")

        // refresh_after: due that long after it was drawn; drawn again, what the user typed stays.
        #expect(v.refreshAfter == 300)
        let due = try #require(page.refreshDue)
        #expect(abs(due.timeIntervalSince(try #require(page.drawnAt)) - 300) < 0.01)
        page.values["note"] = "typed"
        await page.refresh()
        #expect(draws == 2 && page.values["note"] == "typed")
    }

    @Test func refreshAfterHasAFloor() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/extensions/p/-/ui/u", json: #"{"view":{"refresh_after":5,"sections":[]}}"#)
        let page = ExtensionViewModel(plugin: "p", ui: "u", deps: .init(api: { hub.client }))
        await page.load()
        #expect(abs(try #require(page.refreshDue).timeIntervalSince(try #require(page.drawnAt)) - 30) < 0.01, "never sooner than 30 s")
        hub.on("POST", "/api/v1/extensions/p/-/ui/u", json: #"{"view":{"sections":[]}}"#)
        await page.load()
        #expect(page.refreshDue == nil, "no refresh_after: never by itself")
    }

    @Test func theExtensionUIEvent() throws {
        let set = ServerEvent.decode(Data(#"{"type":"plugin_ui","plugin":"example-gateway","id":"usage","badge":{"text":"3","tone":"danger"}}"#.utf8))
        guard case .pluginBadge(let plugin, let id, let badge, let absent, _)? = set else { Issue.record("not decoded"); return }
        #expect(plugin == "example-gateway" && id == "usage" && badge == ExtensionBadge(text: "3", tone: "danger"))
        #expect(absent == nil, "an older hub says nothing of the preference, which is not the same as on")
        let cleared = ServerEvent.decode(Data(#"{"type":"plugin_ui","plugin":"example-gateway","id":"usage","badge":null,"badge_off":false}"#.utf8))
        guard case .pluginBadge(_, _, let none, let off, _)? = cleared else { Issue.record("not decoded"); return }
        #expect(none == nil && off == false)
    }

    @Test func compactNumbers() {
        #expect(DataChart.compact(1_200_000) == "1.2M" && DataChart.compact(17_000_000) == "17M")
        #expect(DataChart.compact(1204) == "1.2k" && DataChart.compact(36_200) == "36k" && DataChart.compact(214) == "214")
        #expect(DataChart.compact(0.62) == "0.62" && DataChart.compact(-3.5) == "-3.5" && DataChart.compact(2_500_000_000) == "2.5B")
    }

    private static let segmentedView = #"""
    {"view":{"state":"range=7d","sections":[{"items":[
      {"type":"segmented","name":"range","value":"7d","action":{"id":"range"},"choices":[{"value":"1d","title":"今天"},{"value":"7d","title":"7 天"}]},
      {"type":"field","name":"note","label":"备注","kind":"text","value":"x"}]}]}}
    """#

    @Test func segmentedSendsItsPickAtOnce() async throws {
        let hub = FakeHub()
        var bodies: [JSONValue] = []
        hub.on("POST", "/api/v1/extensions/p/-/ui/u") { req in
            let b = try JSON.decoder.decode(JSONValue.self, from: req.body ?? Data())
            bodies.append(b)
            guard let picked = b["values"]?["range"]?.string else { return Data(Self.segmentedView.utf8) }
            return Data(Self.segmentedView.replacingOccurrences(of: #""value":"7d""#, with: #""value":"\#(picked)""#).utf8)
        }
        let page = ExtensionViewModel(plugin: "p", ui: "u", deps: .init(api: { hub.client }))
        await page.load()
        let seg = try #require(page.view?.sections[0].items[0].segmented)
        #expect(page.values["range"] == "7d")
        #expect(await page.choose(seg.name, "7d", action: seg.action) == .init() && bodies.count == 1, "the one picked already: nothing sent")
        _ = await page.choose(seg.name, "1d", action: seg.action)
        #expect(bodies.last?["action"] == .string("range") && bodies.last?["values"] == .object(["range": .string("1d")]),
                "only its own value without submit")
        #expect(bodies.last?["state"] == .string("range=7d"))
        #expect(page.values["range"] == "1d" && page.view?.sections[0].items[0].segmented?.value == "1d", "the plugin's answer is the view")
    }

    @Test func aMachineTheHubDoesNotHaveDrawsNothing() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/extensions/p/-/ui/gpu") { _ in throw APIError(status: 404, message: "没有这台机器") }
        let section = ExtensionViewModel(plugin: "p", ui: "gpu", context: ExtensionUIContext.here(machine: "gone"), deps: .init(api: { hub.client }))
        await section.load()
        #expect(section.unsupported && section.error == nil)
        let page = ExtensionViewModel(plugin: "p", ui: "gpu", deps: .init(api: { hub.client }))
        await page.load()
        #expect(!page.unsupported && page.error != nil, "elsewhere a 404 is an error to show")
    }

    @Test func loadedOwnerIsHiddenWhenSourceChangesAndStaleReloadIsDiscarded() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/extensions/-/ui") { _ in Data(Self.all.utf8) }
        var defaultManagerID: String? = "mgr-a"
        let slots = ExtensionSlots(deps: .init(api: { hub.client }), source: {
            ExtensionSlots.Source(
                scope: ExtensionSlots.Scope(hub: hub.url.absoluteString, group: "home", manager: nil),
                defaultManagerID: defaultManagerID,
                slots: true
            )
        })
        await slots.reload()
        #expect(slots.loadedCatalog?.defaultManagerID == "mgr-a")
        #expect(slots.pages.isEmpty == false)

        // Default manager switches A -> C: the source identity changes (owner fact), but the page/inbox `scope`
        // (hub/group/manager) is unchanged. The old catalog and its owner are no longer current immediately.
        defaultManagerID = "mgr-c"
        #expect(slots.loadedCatalog == nil)
        #expect(slots.pages.isEmpty, "the previous default's catalog must not stay visible")

        await slots.reload()
        #expect(slots.loadedCatalog?.defaultManagerID == "mgr-c")
        #expect(slots.pages.isEmpty == false)
    }

    // MARK: Badges the owner leaves out of navigation (#53043)

    private struct BadgeCases: Decodable {
        struct Case: Decodable {
            struct Input: Decodable { var places: [JSONValue]; var events: [JSONValue]? }
            struct Total: Decodable { var count: Int; var dot: Bool }
            struct Expected: Decodable { var total: Total; var entries: [String: String] }
            var name: String
            var input: Input
            var expected: Expected
        }
        var cases: [Case]
    }

    /// A badge event as the socket brings it, handed on as `AppModel` does.
    private func hear(_ json: String, _ s: ExtensionSlots, group: String = "", manager: String? = nil) {
        guard case .pluginBadge(let owner, let id, let badge, let badgeOff, _)? = ServerEvent.decode(Data(json.utf8)) else {
            Issue.record("not decoded: \(json)"); return
        }
        s.received(plugin: owner, id: id, badge: badge, badgeOff: badgeOff, group: group, manager: manager)
    }

    /// Every case all clients share, from the list and the events as the hub sends them.
    @Test func navigationCountsWhatTheSharedCasesSay() async throws {
        let repo = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: repo.appending(path: "spec/fixtures/navigation/extension-badges.json"))
        let cases = try JSON.decoder.decode(BadgeCases.self, from: data).cases
        #expect(!cases.isEmpty)
        for c in cases {
            let hub = FakeHub()
            let list = try JSONEncoder().encode(["ui": c.input.places])
            hub.on("GET", Self.currentPath) { _ in list }
            let s = ExtensionSlots(deps: .init(api: { hub.client }), features: { ["extension_ui_slots"] })
            await s.reload()
            for event in c.input.events ?? [] { hear(String(decoding: try JSONEncoder().encode(event), as: UTF8.self), s) }
            #expect(s.total.count == c.expected.total.count && s.total.dot == c.expected.total.dot, "\(c.name)")
            let entries = Dictionary(uniqueKeysWithValues: s.pages.map { ($0.scopedID, s.navigationBadge($0)?.text ?? "") })
            #expect(entries == c.expected.entries, "\(c.name)")
            #expect(hub.sent("GET", Self.currentPath).count == 1, "\(c.name): an event does not read the list again")
        }
    }

    /// A calendar with two pages and a tracker, all with a badge: 12 + 2 + 1.
    private static func badgeList(calendarOff: Bool = false, agenda: String = "12") -> String {
        let off = calendarOff ? #","badge_off":true"# : ""
        return #"""
        {"ui":[{"extension":"calendar","id":"agenda","title":"Agenda","placement":"nav_page","badge":{"text":"\#(agenda)"}\#(off)},
               {"extension":"calendar","id":"invites","title":"Invites","placement":"nav_page","badge":{"text":"2"}\#(off)},
               {"extension":"tracker","id":"open","title":"Open","placement":"nav_page","badge":{"text":"1"}}]}
        """#
    }

    private static func calendar(_ navBadge: Bool?) -> String {
        let field = navBadge.map { #","nav_badge":\#($0)"# } ?? ""
        return #"{"id":"calendar","name":"Calendar","kind":"ui","status":"running"\#(field)}"#
    }

    private static let badgeSwitch = "/api/v1/extensions/calendar/-/nav-badge"

    /// Navigation and the calendar's page in Settings, on a hub that lists and details the calendar as on.
    private func calendarPage(_ hub: FakeHub, manager: String? = nil, api: (() -> APIClient?)? = nil,
                              toast: @escaping (Toast) -> Void = { _ in }) async -> (slots: ExtensionSlots, page: ExtensionModel) {
        let api = api ?? { hub.client }
        hub.on("GET", Self.currentPath, json: Self.badgeList())
        hub.on("GET", "/api/v1/extensions/calendar/-/", json: Self.calendar(true))
        let s = ExtensionSlots(deps: .init(api: api), features: { ["extension_ui_slots"] })
        let page = ExtensionModel(id: "calendar", manager: manager, deps: .init(api: api, slots: s, toast: toast))
        await s.reload()
        await page.load()
        return (s, page)
    }

    @Test func aListReadFromBeforeAnEventTakesTheEvent() async throws {
        let hub = FakeHub(), late = PendingReply()
        hub.on("GET", Self.currentPath, json: Self.badgeList())
        let s = ExtensionSlots(deps: .init(api: { hub.client }), features: { ["extension_ui_slots"] })
        await s.reload()
        hub.onAsync("GET", Self.currentPath) { _ in await late.response() }
        let reading = Task { await s.reload() }
        await late.waitForRequest()
        hear(#"{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"15"},"badge_off":true}"#, s)
        late.finish(Self.badgeList())
        await reading.value
        #expect(s.total.count == 1, "the read began before the calendar was turned off")
        #expect(s.pages[0].badge?.text == "15", "its entry in Settings keeps the newest badge")
        hear(#"{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"15"},"badge_off":false}"#, s)
        #expect(s.total.count == 18 && hub.sent("GET", Self.currentPath).count == 2)
    }

    @Test func anotherAssistantsOrHubsPreferenceIsNotThisOnes() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.currentPath, json: Self.badgeList())
        let s = ExtensionSlots(deps: .init(api: { hub.client }), features: { ["extension_ui_slots"] })
        await s.reload()
        let off = #"{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"15"},"badge_off":true}"#
        hear(off, s, manager: "assistant-b")
        hear(off, s, group: "second")
        #expect(s.total.count == 15 && s.pages[0].badge?.text == "12")
    }

    @Test func aBadgeEventThatSaysNothingNewRedrawsNothing() async throws {
        let hub = FakeHub()
        let (s, _) = await calendarPage(hub)
        let changes = OSAllocatedUnfairLock(initialState: 0)
        withObservationTracking { _ = (s.total, s.pages.map(s.navigationBadge)) } onChange: { changes.withLock { $0 += 1 } }
        for _ in 0..<3 { hear(#"{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"12"},"badge_off":false}"#, s) }
        #expect(changes.withLock { $0 } == 0)
        hear(#"{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"12"},"badge_off":true}"#, s)
        #expect(changes.withLock { $0 } == 1 && s.total.count == 1)
    }

    /// The tap shows at once. Events meanwhile, still with the old preference, change the badge and not the choice, and then the
    /// list, read once after the answer, has the word.
    @Test func turningABadgeOffShowsAtOnceAndThenWhatTheListSays() async throws {
        let hub = FakeHub(), put = PendingReply(), list = PendingReply()
        let (s, page) = await calendarPage(hub)
        #expect(s.total.count == 15 && page.navBadge == true, "on until the owner says otherwise")
        hub.onAsync("PUT", Self.badgeSwitch) { _ in await put.response() }
        hub.onAsync("GET", Self.currentPath) { _ in await list.response() }

        let saving = Task { await page.setNavBadge(false) }
        await put.waitForRequest()
        #expect(page.navBadge == false && page.changingNavBadge && s.total.count == 1)
        for text in ["13", "14"] {
            hear(#"{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"\#(text)"},"badge_off":false}"#, s)
            #expect(page.navBadge == false && s.total.count == 1 && s.pages[0].badge?.text == text)
        }
        await page.setNavBadge(true)
        #expect(hub.sent("PUT", Self.badgeSwitch).count == 1, "one save at a time")

        put.finish(Self.calendar(false))
        await list.waitForRequest()
        #expect(!page.changingNavBadge && page.navBadge == false && s.total.count == 1, "drawn until the list is in")
        list.finish(Self.badgeList(calendarOff: true, agenda: "14"))
        await saving.value
        #expect(page.navBadge == false && s.total.count == 1 && page.navBadgeError == nil)
        #expect(s.pages.map(\.badge?.text) == ["14", "2", "1"], "Settings' entries keep their badges")
        #expect(hub.sent("GET", Self.currentPath).count == 2)
    }

    /// The answer and the events come on different ways: another device's change right after this one may be here first.
    @Test func anotherDevicesNewerChoiceStandsOverALateAnswer() async throws {
        let hub = FakeHub(), put = PendingReply(), list = PendingReply()
        let (s, page) = await calendarPage(hub)
        hub.onAsync("PUT", Self.badgeSwitch) { _ in await put.response() }
        hub.onAsync("GET", Self.currentPath) { _ in await list.response() }
        let saving = Task { await page.setNavBadge(false) }
        await put.waitForRequest()
        hear(#"{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"12"},"badge_off":true}"#, s)
        hear(#"{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"12"},"badge_off":false}"#, s)
        put.finish(Self.calendar(false))
        await list.waitForRequest()
        list.finish(Self.badgeList())
        await saving.value
        #expect(page.navBadge == true && s.total.count == 15, "the answer, older than the event, is not taken for the state")
    }

    /// The hub took it but the list could not be read: the choice stays until the hub says something newer.
    @Test(arguments: [true, false])
    func aFailedListReadKeepsTheChoiceUntilTheHubSpeaks(byEvent: Bool) async throws {
        let hub = FakeHub()
        let (s, page) = await calendarPage(hub)
        hub.on("PUT", Self.badgeSwitch, json: Self.calendar(false))
        hub.on("GET", Self.currentPath) { _ in throw APIError(status: 502, message: "bad gateway") }
        await page.setNavBadge(false)
        #expect(hub.sent("GET", Self.currentPath).count == 2 && page.navBadgeError == nil)
        #expect(page.navBadge == false && !page.changingNavBadge && s.total.count == 1)
        hear(#"{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"13"}}"#, s)
        #expect(page.navBadge == false, "an event without the preference says nothing of it")
        if byEvent {
            hear(#"{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"12"},"badge_off":false}"#, s)
        } else {
            hub.on("GET", Self.currentPath, json: Self.badgeList())
            await s.reload()
        }
        #expect(page.navBadge == true && s.total.count == 15)
    }

    @Test func aFailedSaveShowsWhatTheHubSaidMeanwhile() async throws {
        let hub = FakeHub(), put = PendingReply()
        let (s, page) = await calendarPage(hub)
        hub.onAsync("PUT", Self.badgeSwitch) { _ in
            _ = await put.response()
            throw APIError(status: 500, message: "internal")
        }
        let first = Task { await page.setNavBadge(false) }
        await put.waitForRequest()
        #expect(s.total.count == 1)
        put.finish("")
        await first.value
        #expect(page.navBadge == true && s.total.count == 15 && !page.changingNavBadge)
        #expect(page.navBadgeError?.hasPrefix(String(localized: "Couldn't turn off the navigation badge")) == true)
        hear(#"{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"13"},"badge_off":false}"#, s)
        #expect(page.navBadgeError != nil, "still on")

        // Another device turns it off while the next try is on its way.
        let second = Task { await page.setNavBadge(false) }
        await put.waitForRequest()
        #expect(page.navBadgeError == nil)
        hear(#"{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"12"},"badge_off":true}"#, s)
        put.finish("")
        await second.value
        #expect(page.navBadge == false && s.total.count == 1, "not what it was before the tap")
        #expect(page.navBadgeError == nil, "off, as wanted")
        #expect(hub.sent("GET", Self.currentPath).count == 1, "nothing to read the list for")
    }

    /// A later tap has its own answer to wait for: the list read for an earlier one does not end it.
    @Test func anEarlierSaveDoesNotEndALaterChoice() async throws {
        let hub = FakeHub(), list = PendingReply(), put = PendingReply()
        let (s, page) = await calendarPage(hub)
        hub.on("PUT", Self.badgeSwitch, json: Self.calendar(false))
        hub.onAsync("GET", Self.currentPath) { _ in await list.response() }
        let off = Task { await page.setNavBadge(false) }
        await list.waitForRequest()
        hub.onAsync("PUT", Self.badgeSwitch) { _ in await put.response() }
        let on = Task { await page.setNavBadge(true) }
        await put.waitForRequest()
        list.finish(Self.badgeList(calendarOff: true))
        await off.value
        #expect(page.navBadge == true && page.changingNavBadge && s.total.count == 15)
        put.finish(Self.calendar(true))
        await list.waitForRequest()
        list.finish(Self.badgeList())
        await on.value
        #expect(page.navBadge == true && !page.changingNavBadge && s.total.count == 15)
    }

    /// When the later one fails, the earlier one, which the hub took, shows again, and not what was there before both.
    @Test func aLaterSaveThatFailsLeavesTheEarlierOne() async throws {
        let hub = FakeHub(), list = PendingReply()
        let (s, page) = await calendarPage(hub)
        hub.on("PUT", Self.badgeSwitch, json: Self.calendar(false))
        hub.onAsync("GET", Self.currentPath) { _ in await list.response() }
        let off = Task { await page.setNavBadge(false) }
        await list.waitForRequest()
        hub.on("PUT", Self.badgeSwitch) { _ in throw APIError(status: 500, message: "internal") }
        await page.setNavBadge(true)
        #expect(page.navBadge == false && s.total.count == 1 && page.navBadgeError != nil)
        list.finish(Self.badgeList(calendarOff: true))
        await off.value
        #expect(page.navBadge == false && s.total.count == 1)
    }

    /// The list could not be read after the first save, and the hub did not take the second one.
    @Test func twoFailuresInARowLeaveWhatTheHubTook() async throws {
        let hub = FakeHub()
        let (s, page) = await calendarPage(hub)
        hub.on("PUT", Self.badgeSwitch, json: Self.calendar(false))
        hub.on("GET", Self.currentPath) { _ in throw APIError(status: 502, message: "bad gateway") }
        await page.setNavBadge(false)
        hub.on("PUT", Self.badgeSwitch) { _ in throw APIError(status: 500, message: "internal") }
        await page.setNavBadge(true)
        #expect(page.navBadge == false && s.total.count == 1 && page.navBadgeError != nil)
        hear(#"{"type":"extension_ui","extension":"calendar","id":"agenda","badge":{"text":"12"},"badge_off":false}"#, s)
        #expect(page.navBadge == true && s.total.count == 15, "until the hub says something newer")
    }

    private static let couldNotTurnOff =
        String(localized: "Couldn't turn off the navigation badge") + "\n" + APIError(status: 500, message: "internal").localizedDescription

    /// The owner went to look at navigation, and has even opened the page again, when the hub refuses.
    @Test func aSaveThatFailsAfterThePageWasLeftIsToldOverTheApp() async throws {
        let hub = FakeHub(), put = PendingReply()
        var toasts: [Toast] = []
        let (s, page) = await calendarPage(hub, toast: { toasts.append($0) })
        hub.onAsync("PUT", Self.badgeSwitch) { _ in
            _ = await put.response()
            throw APIError(status: 500, message: "internal")
        }
        let saving = Task { await page.setNavBadge(false) }
        await put.waitForRequest()
        page.onScreen = false
        let again = ExtensionModel(id: "calendar", deps: .init(api: { hub.client }, slots: s, toast: { toasts.append($0) }))
        await again.load()
        #expect(again.navBadge == false && s.total.count == 1)
        put.finish("")
        await saving.value
        #expect(toasts.map(\.message) == [Self.couldNotTurnOff] && toasts.first?.style == .error)
        #expect(page.navBadgeError == nil && again.navBadgeError == nil && again.navBadge == true && s.total.count == 15)
    }

    @Test func aSaveThatSucceedsAfterThePageWasLeftSaysNothing() async throws {
        let hub = FakeHub()
        var toasts: [Toast] = []
        let (s, page) = await calendarPage(hub, toast: { toasts.append($0) })
        hub.on("PUT", Self.badgeSwitch) { _ in
            page.onScreen = false
            return Data(Self.calendar(false).utf8)
        }
        hub.on("GET", Self.currentPath, json: Self.badgeList(calendarOff: true))
        await page.setNavBadge(false)
        #expect(toasts.isEmpty && page.navBadgeError == nil && s.total.count == 1)
    }

    /// "moved": the same hub at another address by now, which may be why it failed.
    @Test(arguments: ["moved", "another hub", "signed out"], [true, false])
    func aFailedSaveIsToldOnceAndOnlyOnItsOwnHub(now: String, onScreen: Bool) async throws {
        let hub = FakeHub()
        var client: APIClient? = hub.client, toasts: [Toast] = []
        let (_, page) = await calendarPage(hub, api: { client }, toast: { toasts.append($0) })
        hub.on("PUT", Self.badgeSwitch) { _ in
            page.onScreen = onScreen
            let config = ServerConfig(url: URL(string: "https://elsewhere.invalid")!, token: now == "moved" ? hub.client.config.token : "another")
            client = now == "signed out" ? nil : APIClient(config: config)
            throw APIError(status: 500, message: "internal")
        }
        await page.setNavBadge(false)
        let told = now == "moved" ? [Self.couldNotTurnOff] : []
        #expect([page.navBadgeError].compactMap { $0 } == (onScreen ? told : []))
        #expect(toasts.map(\.message) == (onScreen ? [] : told))
    }

    /// The owner moves to another assistant while the calendar of the first is being saved.
    @Test func aLateAnswerStaysWithItsOwnAssistant() async throws {
        let hub = FakeHub(), put = PendingReply()
        hub.on("GET", Self.currentPath, json: Self.badgeList())
        hub.on("GET", "/api/v1/extensions/calendar/-/", json: Self.calendar(true))
        var defaultManagerID = "assistant-a"
        let s = ExtensionSlots(deps: .init(api: { hub.client }), source: {
            .init(scope: .init(hub: hub.url.absoluteString, group: "", manager: nil), defaultManagerID: defaultManagerID, slots: true)
        })
        let page = ExtensionModel(id: "calendar", deps: .init(api: { hub.client }, slots: s, defaultManagerID: { defaultManagerID }))
        await s.reload()
        await page.load()
        hub.onAsync("PUT", Self.badgeSwitch) { _ in await put.response() }
        let saving = Task { await page.setNavBadge(false) }
        await put.waitForRequest()
        #expect(s.total.count == 1)

        defaultManagerID = "assistant-b"
        await s.reload()
        #expect(s.total.count == 15, "the calendar of the one in front now is on")
        put.finish(Self.calendar(false))
        await saving.value
        #expect(s.total.count == 15 && hub.sent("GET", Self.currentPath).count == 2)
    }

    /// The page of an assistant navigation does not show: no list or event comes for it, so the answer is its word.
    @Test func anotherAssistantsPageTakesTheAnswer() async throws {
        let hub = FakeHub()
        let (s, page) = await calendarPage(hub, manager: "assistant-b")
        hub.on("PUT", Self.badgeSwitch, json: Self.calendar(false))
        await page.setNavBadge(false)
        #expect(page.navBadge == false && !page.changingNavBadge && page.navBadgeError == nil)
        #expect(s.total.count == 15, "the calendar of the assistant in front counts")
        #expect(hub.sent("PUT", Self.badgeSwitch).map { $0.headers[APIClient.managerHeader] } == ["assistant-b"])
        #expect(hub.sent("GET", Self.currentPath).count == 1)
    }
}
