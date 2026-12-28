import Foundation
import Testing
@testable import Persona

@MainActor
struct TasksStorePendingPlansTests {
    private let feed = "/api/v1/assistant/conversations/main/feed"
    private let floor = "2026-01-01T00:00:00Z"
    private let direction = #"{"id":"direction","conversation":"side","space":"travel","tasks":[],"state":"open"}"#

    private func plan(_ id: String, state: TaskPlan.State = .open, manager: String = "work") -> TaskPlan {
        TaskPlan(id: id, conversation: "side", tasks: [], state: state, manager: manager)
    }

    private let roster = ManagerRoster(managers: [
        HubManager(id: "work", name: "Work", online: true, isDefault: true),
        HubManager(id: "personal", name: "Personal", online: true)
    ])

    private func load(_ store: TasksStore, _ hub: FakeHub, api: APIClient? = nil) async throws {
        let task = try #require(store.load("main", refreshTodos: false, api: api ?? hub.client.manager("work")))
        await task.value
    }

    @Test func lateEmptyMainSnapshotCannotPruneAPagedSideRead() async throws {
        let hub = FakeHub()
        let store = TasksStore(toast: { _ in })
        let api = hub.client.manager("work")
        hub.on("GET", "/api/v1/assistant/conversations/side/feed") { request in
            if request.query["cursor"] == "more" {
                return Data(#"{"items":[],"plans":{"direction":\#(direction)},"next_cursor":""}"#.utf8)
            }
            return Data(#"{"items":[],"plans":{"direction":{"id":"direction","conversation":"side","tasks":[],"state":"open"}},"next_cursor":"more"}"#.utf8)
        }
        hub.onAsync("GET", feed) { _ in
            let empty = Data(#"{"items":[],"pending_plan_ids":[]}"#.utf8)
            let side = try #require(store.load("side", refreshTodos: false, api: api))
            await side.value
            #expect(store.plans["direction"]?.space == "travel")
            return empty
        }
        try await load(store, hub)
        #expect(store.plans["direction"]?.space == "travel")
    }

    @Test func defaultSnapshotUpdatesAndPrunesUnstampedPlansAfterRosterArrives() async throws {
        let hub = FakeHub()
        let store = TasksStore(toast: { _ in })
        var api = hub.client
        api.group = UUID().uuidString
        hub.on("GET", feed, json: #"""
        {"items":[],"pending_plan_ids":["direction","old"],"plans":{"direction":\#(direction),
          "old":{"id":"old","conversation":"side","tasks":[],"state":"open"}}}
        """#)
        try await load(store, hub, api: api)
        let restored = try #require(store.plans["direction"])
        let old = try #require(store.plans["old"])
        #expect(restored.manager == nil && old.manager == nil)
        AppModel.shared.managerRosters[api.group] = roster
        defer { AppModel.shared.managerRosters[api.group] = nil }
        store.received(plan("other", manager: "personal"))
        hub.on("GET", feed, json: #"{"items":[],"pending_plan_ids":["direction","old"],"plans":{"direction":\#(direction)}}"#)
        try await load(store, hub, api: api.manager("work"))
        #expect(store.plans["direction"]?.manager == "work")
        hub.on("GET", feed, json: #"{"items":[],"pending_plan_ids":[]}"#)
        try await load(store, hub, api: api.manager("work"))
        #expect(Set(store.plans.keys) == ["other"])
    }

    @Test func newMainAfterDefaultSwitchSupersedesCachedManagerMain() async throws {
        let hub = FakeHub()
        let store = TasksStore(toast: { _ in })
        var api = hub.client
        api.group = UUID().uuidString
        let model = AppModel.shared
        let key = AppModel.managerKey(api.group, "work")
        var settings = APIClient.AssistantState(machineID: "box", launcher: "claude", cwd: "/work", conversations: [])
        settings.main = "old"
        model.assistantByManager[key] = settings
        model.managerRosters[api.group] = roster
        settings.main = "main"
        model.assistantByGroup[api.group] = settings
        defer {
            model.assistantByGroup[api.group] = nil
            model.managerRosters[api.group] = nil
            model.assistantByManager[key] = nil
        }
        store.received(plan("gone"))
        hub.on("GET", feed, json: #"{"items":[],"pending_plan_ids":["direction"],"plans":{"direction":\#(direction)}}"#)
        try await load(store, hub, api: api)
        #expect(store.plans["direction"]?.manager == "work")
        #expect(store.plans["gone"] == nil)
    }

    @Test func coldMainFeedRestoresDirectionInNeedsYouButNotHealth() async throws {
        let hub = FakeHub()
        let store = TasksStore(toast: { _ in })
        hub.on("GET", feed, json: #"""
        {"items":[],"next_cursor":"","pending_plan_ids":["direction","deferred"],"plans":{
          "direction":\#(direction),
          "deferred":{"id":"deferred","conversation":"side","state":"started","tasks":[
            {"title":"Review","prompt":"Review","machine":"box","cwd":"/work","permission_deferred":true}]},
          "health":{"id":"health","conversation":"care","space":"health","state":"open","tasks":[]},
          "closed":{"id":"closed","conversation":"side","state":"dismissed","tasks":[]}}}
        """#)
        try await load(store, hub)
        #expect(store.plans["direction"]?.conversation == "side")
        #expect(store.plans["direction"]?.manager == "work")
        #expect(store.plans["deferred"]?.hasDeferredTasks == true)
        #expect(store.plans["closed"] == nil && store.plans["health"] == nil)
        var health = plan("health")
        health.space = "health"
        store.received(health)
        let rows = AssistantEntries.split(conversation: "main", main: "main", todos: [], sessions: [],
                                          interactions: [], plans: store.plans, feed: [])
        #expect(rows.needsYou == [.plan(id: "deferred"), .plan(id: "direction")])
    }

    @Test func completeSnapshotPrunesOnlyOwnedPendingPlansAndRespectsLiveWrites() async throws {
        let hub = FakeHub()
        let store = TasksStore(toast: { _ in })
        for value in [plan("gone"), plan("kept"), plan("other", manager: "personal"),
                      plan("started", state: .started), plan("dismissed", state: .dismissed), plan("fresh")] {
            store.received(value)
        }
        hub.on("GET", feed) { _ in
            store.received(self.plan("direction", state: .started))
            store.received(self.plan("fresh"))
            return Data(#"{"items":[],"plans":{"direction":\#(direction)},"pending_plan_ids":["kept","direction"],"next_cursor":""}"#.utf8)
        }
        try await load(store, hub)
        #expect(store.plans["gone"] == nil)
        #expect(store.plans["kept"] == plan("kept"))
        #expect(store.plans["other"]?.manager == "personal")
        #expect(store.plans["started"]?.state == .started)
        #expect(store.plans["dismissed"]?.state == .dismissed)
        #expect(store.plans["fresh"] != nil)
        #expect(store.plans["direction"]?.state == .started)
    }

    @Test func aStartInFlightKeepsItsCardUntilTheReceipt() async {
        let hub = FakeHub()
        let store = TasksStore(toast: { _ in })
        let pending = plan("direction")
        store.received(pending)
        hub.on("GET", feed, json: #"{"items":[],"pending_plan_ids":[],"plans":{}}"#)
        hub.onAsync("POST", "/api/v1/task-plans/direction/start") { _ in
            try await self.load(store, hub)
            #expect(store.plans["direction"] == pending)
            throw URLError(.notConnectedToInternet)
        }
        await store.start(pending, api: hub.client.manager("work"))
        #expect(hub.sent("GET", feed).count == 1)
        #expect(store.plans["direction"] == pending)
    }

    @Test func legacyAndPartialWindowsCannotPruneButAnExplicitEmptySetCan() async throws {
        let hub = FakeHub()
        let store = TasksStore(toast: { _ in })
        store.received(plan("kept"))
        for body in [#"{"items":[],"next_cursor":""}"#,
                     #"{"items":[],"pending_plan_ids":[],"pending_cursor":"more"}"#,
                     #"{"items":[],"pending_plan_ids":[],"next_cursor":"more"}"#] {
            hub.on("GET", feed, json: body)
            try await load(store, hub)
            #expect(store.plans["kept"] != nil)
        }
        hub.on("GET", feed, json: #"{"items":[],"pending_plan_ids":[],"next_cursor":""}"#)
        try await load(store, hub)
        #expect(store.plans.isEmpty)
    }

    @Test func managerSettingsDistinguishSideFeedFromLegacyMainFeed() async throws {
        let hub = FakeHub()
        let store = TasksStore(toast: { _ in })
        var api = hub.client.manager("work")
        api.group = UUID().uuidString
        let key = AppModel.managerKey(api.group, "work")
        var settings = APIClient.AssistantState(machineID: "box", launcher: "claude", cwd: "/work", conversations: [])
        settings.main = "main"
        AppModel.shared.assistantByManager[key] = settings
        defer { AppModel.shared.assistantByManager[key] = nil }
        store.received(plan("kept"))
        hub.on("GET", "/api/v1/assistant/conversations/side/feed", json: #"""
        {"items":[],"pending_plan_ids":[],"plans":{"direction":\#(direction),
          "foreign":{"id":"foreign","conversation":"another","tasks":[],"state":"open"}}}
        """#)
        let task = try #require(store.load("side", refreshTodos: false, api: api))
        await task.value
        #expect(store.plans["direction"]?.manager == "work")
        #expect(store.plans["foreign"] == nil && store.plans["kept"] != nil)
        hub.on("GET", feed, json: #"""
        {"items":[],"plans":{"foreign":{"id":"foreign","conversation":"another","tasks":[],"state":"open"}}}
        """#)
        let legacy = try #require(store.load("main", refreshTodos: false, api: api))
        await legacy.value
        #expect(store.plans["foreign"]?.manager == "work" && store.plans["kept"] != nil)
    }

    @Test func earlierFeedHydratesWithoutPruningOrOverwritingLiveAndNewerPlans() async throws {
        let hub = FakeHub()
        let store = TasksStore(toast: { _ in })
        hub.on("GET", feed, json: #"{"items":[],"clear_floor_at":"\#(floor)","next_cursor":""}"#)
        try await load(store, hub)
        store.received(plan("kept"))
        var newer = plan("newer", state: .started)
        newer.updatedAt = Date(timeIntervalSince1970: 1_800_000_000)
        store.received(newer)
        hub.on("GET", feed) { request in
            #expect(request.query["before_clear"] == "1")
            store.received(self.plan("live", state: .dismissed))
            return Data(#"""
            {"items":[],"clear_floor_at":"\#(floor)","pending_plan_ids":["direction"],"plans":{
              "direction":\#(direction),"live":{"id":"live","conversation":"side","tasks":[],"state":"open"},
              "newer":{"id":"newer","conversation":"side","tasks":[],"state":"open","updated_at":"\#(floor)"}}}
            """#.utf8)
        }
        try await store.loadEarlierFeed("main", api: hub.client.manager("work"))
        #expect(store.plans["direction"]?.manager == "work")
        #expect(store.plans["live"]?.state == .dismissed)
        #expect(store.plans["newer"] == newer)
        #expect(store.plans["kept"] != nil)
    }
}
