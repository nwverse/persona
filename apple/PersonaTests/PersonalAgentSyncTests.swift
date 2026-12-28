import Foundation
import Testing
@testable import Persona

@MainActor struct PersonalAgentSyncTests {
    private final class TestClock: @unchecked Sendable {
        var now: ContinuousClock.Instant = .now
        func advance(by duration: Duration) { now = now.advanced(by: duration) }
    }

    private func sessionJSON(_ id: String, title: String = "Bot", rank: Int64 = 1_800_000_000_000, unread: Int = 0) -> String {
        let key = id.split(separator: ":", maxSplits: 1).last.map(String.init) ?? id
        let src = id.split(separator: ":", maxSplits: 1).first.map(String.init) ?? "bridge"
        return #"{"id":"\#(id)","source":"\#(src)","sessionKey":"\#(key)","provider":"muse","title":"\#(title)","canSend":true,"unreadCount":\#(unread),"rankTimeMs":\#(rank)}"#
    }

    private func isolatedPrefsStore() -> (store: PersonalAgentPrefsStore, cleanup: () -> Void) {
        let name = "persona.test.agent.sync.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: name)!
        defaults.removePersistentDomain(forName: name)
        return (PersonalAgentPrefsStore(defaults: defaults), { defaults.removePersistentDomain(forName: name) })
    }

    // MARK: - PersonalAgentSync

    @Test func syncPreservesNamedSessionIDsAndEmptyListDistinction() async {
        let sync = PersonalAgentSync()
        var iterator = sync.changes().makeAsyncIterator()

        sync.received(["bridge:a"])
        let first = await iterator.next()
        #expect(first == PersonalAgentChange(sessionIDs: ["bridge:a"], everything: false))

        sync.received([])
        let second = await iterator.next()
        #expect(second == PersonalAgentChange.all)
        #expect(second?.everything == true)
        #expect(second?.sessionIDs.isEmpty == true)
    }

    @Test func syncCoalescesNamedBurstsAndNeverDowngradesEverything() async {
        let sync = PersonalAgentSync()
        var iterator = sync.changes().makeAsyncIterator()

        // Burst of named events folds session IDs together without flipping to full reload.
        sync.received(["bridge:a"])
        sync.received(["bridge:b", "bridge:a"])
        let mergedNamed = await iterator.next()
        #expect(mergedNamed == PersonalAgentChange(sessionIDs: ["bridge:a", "bridge:b"], everything: false))

        // Full reload followed by named event while consumer is busy preserves both `everything` and named IDs.
        sync.received([])
        sync.received(["bridge:a"])
        let fullThenNamed = await iterator.next()
        #expect(fullThenNamed == PersonalAgentChange(sessionIDs: ["bridge:a"], everything: true))

        // Named event followed by full reload while consumer is busy preserves both named IDs and `everything`.
        sync.received(["bridge:a"])
        sync.received([])
        let namedThenFull = await iterator.next()
        #expect(namedThenFull == PersonalAgentChange(sessionIDs: ["bridge:a"], everything: true))
    }

    @Test func syncSingleSessionListenerWakesOnlyForMatchingIDOrEmptyList() async {
        let sync = PersonalAgentSync()
        var aIter = sync.changes(of: "bridge:a").makeAsyncIterator()
        var bIter = sync.changes(of: "bridge:b").makeAsyncIterator()

        sync.received(["bridge:a"])
        #expect(await aIter.next() != nil)

        // Empty list wakes every single-session listener (including b, which missed bridge:a).
        sync.received([])
        #expect(await aIter.next() != nil)
        #expect(await bIter.next() != nil)
    }

    // MARK: - Bots page (PersonalAgentListModel)

    @Test func botsListNamedEventsSkipSourcesPrefsAndHiddenAndUseSinceRevision() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var rev = 1
        var title = "Alpha"
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
            }
            let row = self.sessionJSON("bridge:a", title: title, rank: 1_800_000_000_000 + Int64(rev))
            return Data(#"{"sessions":[\#(row)],"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)

        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
        #expect(list.page?.rows.map(\.title) == ["Alpha"])

        // Five consecutive named-session events within 1 minute: rows only via `since`, never /agents, /prefs, or /hidden.
        for i in 1...5 {
            clock.advance(by: .seconds(5))
            rev += 1
            title = "Alpha \(i)"
            await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
            try await wait { list.page?.rows.first?.title == "Alpha \(i)" }
        }

        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
        let rowRequests = hub.sent("GET", "/api/v1/agents/sessions").filter { $0.query["counts"] == nil }
        #expect(rowRequests.count == 6)
        #expect(rowRequests.first?.query["since"] == nil)
        #expect(rowRequests.dropFirst().map { $0.query["since"] } == ["r1", "r2", "r3", "r4", "r5"])
    }

    @Test func botsListNamedEventRefreshesSourcesAfterOneMinuteWithoutPrefsOrHidden() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var rev = 1
        var sourceError: String? = nil
        hub.on("GET", "/api/v1/agents") { _ in
            let err = sourceError.map { #","error":"\#($0)""# } ?? ""
            return Data(#"{"sources":[{"source":"bridge","enabled":true\#(err),"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
            }
            let row = self.sessionJSON("bridge:a", title: "Alpha \(rev)")
            return Data(#"{"sessions":[\#(row)],"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)

        // At 59s: still fresh, no GET /agents.
        clock.advance(by: .seconds(59))
        rev = 2
        await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.first?.title == "Alpha 2" }
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)

        // At 60s: sources become stale, re-read GET /agents with rows (still no prefs/hidden).
        clock.advance(by: .seconds(1))
        rev = 3
        sourceError = "Bridge restarting"
        await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.first?.title == "Alpha 3" }
        #expect(hub.sent("GET", "/api/v1/agents").count == 2)
        #expect(list.sources.first?.error == "Bridge restarting")
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)

        // Next event 10s later: window reset by the successful read, so GET /agents is skipped again.
        clock.advance(by: .seconds(10))
        rev = 4
        await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.first?.title == "Alpha 4" }
        #expect(hub.sent("GET", "/api/v1/agents").count == 2)
    }

    @Test func botsListFailedSourcesReadRetriesOnNextNamedEvent() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var failSources = true
        var rev = 1
        hub.on("GET", "/api/v1/agents") { _ in
            if failSources { throw APIError(status: 502, message: "gateway down") }
            return Data(#"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Alpha \(rev)"))],"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(list.sources.isEmpty)

        // Initial GET /agents failed, so freshness clock was not armed; a named event 2s later retries GET /agents.
        clock.advance(by: .seconds(2))
        failSources = false
        rev = 2
        await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.first?.title == "Alpha 2" }
        #expect(hub.sent("GET", "/api/v1/agents").count == 2)
        #expect(list.sources.count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
    }

    @Test func botsListEmptyEventAndPullToRefreshReadEverything() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var rev = 1
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Alpha \(rev)"))],"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)

        // Empty session_ids (or reconnect) within 60s still reads everything.
        clock.advance(by: .seconds(5))
        rev = 2
        await list.handle(.all, api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.first?.title == "Alpha 2" }
        #expect(hub.sent("GET", "/api/v1/agents").count == 2)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 2)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 2)

        // Pull to refresh within 60s also reads everything and reloads rows from scratch (since == nil).
        clock.advance(by: .seconds(5))
        rev = 3
        await list.refresh(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(hub.sent("GET", "/api/v1/agents").count == 3)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 3)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 3)
        let rowRequests = hub.sent("GET", "/api/v1/agents/sessions").filter { $0.query["counts"] == nil }
        #expect(rowRequests.last?.query["since"] == nil)
        #expect(list.page?.rows.first?.title == "Alpha 3")
    }

    @Test func botsListEmptyPageReloadsRowsOnNamedEventWithoutReReadingSourcesPrefsOrHidden() async {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var sessionsJSON = "[]"
        var rev = "r1"
        var total = 0
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":\#(total),"machine":{},"project":{},"group":{},"state":{},"revision":"\#(rev)"}"#.utf8)
            }
            return Data(#"{"sessions":\#(sessionsJSON),"remove":[],"has_more":false,"revision":"\#(rev)","total":\#(total)}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.rows.isEmpty == true)

        // A new session starts while the list is empty: reload rows only (no /agents, /prefs, /hidden).
        clock.advance(by: .seconds(5))
        sessionsJSON = "[\(sessionJSON("bridge:new", title: "New Bot"))]"
        rev = "r2"
        total = 1
        await list.handle(PersonalAgentChange.from(["bridge:new"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.rows.map(\.id) == ["bridge:new"])
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
    }

    @Test func botsListNamedEventAfterInitialRowsFailureRetriesRowsOnly() async {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var failRows = true
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if failRows { throw APIError(status: 502, message: "rows unavailable") }
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Recovered"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.loaded == false)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)

        // Metadata already loaded and sources are fresh: a named event retries rows only.
        clock.advance(by: .seconds(5))
        failRows = false
        await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.rows.map(\.title) == ["Recovered"])
        #expect(list.error == nil)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
    }

    @Test func botsListFullEventDuringInFlightInitialLoadTriggersFollowUpRefresh() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseFirstRead: CheckedContinuation<Void, Never>?
        var firstReadStarted = false
        var calls = 0
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.onAsync("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(max(calls, 1))"}"#.utf8)
            }
            calls += 1
            if calls == 1 {
                firstReadStarted = true
                await withCheckedContinuation { cont in releaseFirstRead = cont }
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Stale"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Fresh"))],"remove":[],"has_more":false,"revision":"r2","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { firstReadStarted }

        // Empty full event arrives while the first read is still blocked on the server's older snapshot.
        let fullEvent = Task { await list.handle(.all, api: hub.client, query: SessionListQuery(), prefs: prefs) }
        try await Task.sleep(for: .milliseconds(30))
        releaseFirstRead?.resume()
        await initial.value
        await fullEvent.value

        try await wait { list.page?.rows.first?.title == "Fresh" }
    }

    @Test func botsListSwitchHubDropsStaleHiddenAndSourcesResponses() async throws {
        let hubA = FakeHub(url: "https://hub-a.invalid")
        let hubB = FakeHub(url: "https://hub-b.invalid")
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHiddenA: CheckedContinuation<Void, Never>?
        var hiddenAStarted = false
        hubA.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridgeA","enabled":true,"accounts":[{"accountId":"a","provider":"muse"}]}]}"#)
        hubA.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hubA.on("GET", "/api/v1/agents/sessions", json: #"{"sessions":[],"remove":[],"has_more":false,"revision":"r1","total":0}"#)
        hubA.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenAStarted = true
            await withCheckedContinuation { cont in releaseHiddenA = cont }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridgeA:hidden", title: "Old Hub Hidden"))]}"#.utf8)
        }

        hubB.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridgeB","enabled":true,"accounts":[{"accountId":"b","provider":"muse"}]}]}"#)
        hubB.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hubB.on("GET", "/api/v1/agents/sessions", json: #"{"sessions":[],"remove":[],"has_more":false,"revision":"r1","total":0}"#)
        hubB.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)

        let list = PersonalAgentListModel(waitForHints: {})
        let loadA = Task { await list.load(hubA.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { hiddenAStarted }

        await list.load(hubB.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.sources.map(\.source) == ["bridgeB"])
        #expect(list.removed.isEmpty)

        // Late response from hub A must not clobber hub B's removed list.
        releaseHiddenA?.resume()
        await loadA.value
        #expect(list.sources.map(\.source) == ["bridgeB"])
        #expect(list.removed.isEmpty)
    }

    @Test func botsListHubSwitchDuringPullToRefreshDoesNotReconnectOldHub() async throws {
        let hubA = FakeHub(url: "https://hub-a.invalid")
        let hubB = FakeHub(url: "https://hub-b.invalid")
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseReloadA: CheckedContinuation<Void, Never>?
        var reloadAStarted = false
        hubA.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridgeA","enabled":true,"accounts":[{"accountId":"a","provider":"muse"}]}]}"#)
        hubA.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hubA.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hubA.onAsync("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            reloadAStarted = true
            await withCheckedContinuation { cont in releaseReloadA = cont }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridgeA:a", title: "Hub A"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }

        hubB.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridgeB","enabled":true,"accounts":[{"accountId":"b","provider":"muse"}]}]}"#)
        hubB.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hubB.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hubB.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridgeB:b", title: "Hub B"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let refreshA = Task { await list.refresh(hubA.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { reloadAStarted }

        await list.load(hubB.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.rows.map(\.title) == ["Hub B"])
        #expect(list.sources.map(\.source) == ["bridgeB"])

        releaseReloadA?.resume()
        await refreshA.value
        #expect(list.page?.rows.map(\.title) == ["Hub B"])
        #expect(list.sources.map(\.source) == ["bridgeB"])
        #expect(hubA.sent("GET", "/api/v1/agents").isEmpty)
    }

    private func wait(_ condition: () -> Bool) async throws {
        let deadline = ContinuousClock.now.advanced(by: .seconds(3))
        while !condition(), ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(10)) }
        #expect(condition())
    }
}
