import Foundation
import Testing
@testable import Persona

/// Lists that rarely change are read again only when stale (#41159): the extensions' declarations, the extension list,
/// the top bar's launcher models, and the direction tree after a burst of pushes.
@MainActor @Suite(.serialized)
struct FewerRepeatReadsTests {
    @MainActor private final class ManualTime {
        var now = ContinuousClock.now
        var sleepers: [(at: ContinuousClock.Instant, wake: CheckedContinuation<Void, Never>)] = []

        func sleep(until at: ContinuousClock.Instant) async {
            await withCheckedContinuation { sleepers.append((at, $0)) }
        }

        func advance(_ by: Duration) {
            now += by
            let due = sleepers.filter { $0.at <= now }
            sleepers.removeAll { $0.at <= now }
            for sleeper in due { sleeper.wake.resume() }
        }
    }

    @MainActor private final class Log {
        var ran: [Int] = []
        var entered = 0
    }

    @Test func aBurstReadsAtOnceAndOnceMoreAtTheEndOfTheSecond() async throws {
        let time = ManualTime(), log = Log()
        let reads = ReadCoalescer(window: .seconds(1), now: { time.now }, sleep: { await time.sleep(until: $0) })
        await reads.run { log.ran.append(1) }
        #expect(log.ran == [1], "the first read goes at once")

        var callers: [Task<Void, Never>] = []
        for n in 2...5 {
            time.now += .milliseconds(100)
            callers.append(Task {
                log.entered += 1
                await reads.run { log.ran.append(n) }
            })
        }
        try await waitForRefreshTest { log.entered == 4 && time.sleepers.count == 1 }
        #expect(log.ran == [1], "the others wait for the end of the second")
        time.advance(.seconds(1))
        for caller in callers { await caller.value }
        #expect(log.ran.count == 2 && (2...5).contains(log.ran[1]), "one more read, and every caller back after it")

        time.now += .seconds(2)
        await reads.run { log.ran.append(6) }
        #expect(log.ran.last == 6 && log.ran.count == 3, "a read a second later goes at once again")
    }

    private func textsHub() -> (FakeHub, APIClient) {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/extensions/-/prompts", json: #"{"prompts":[]}"#)
        hub.on("GET", "/api/v1/extensions/-/triage-templates", json: #"{"templates":[]}"#)
        var api = hub.client
        api.extensionsAPI = true
        return (hub, api)
    }

    @Test func everyInputFieldSharesOneCopyUntilAnExtensionChanges() async {
        let (hub, api) = textsHub()
        var revision = 0
        let shared = SharedExtensionTexts(revision: { revision })
        let first = ExtensionTextContributions(shared: shared), second = ExtensionTextContributions(shared: shared)
        await first.load(api: api)
        await second.load(api: api)
        await first.load(api: api)
        #expect(hub.sent("GET", "/api/v1/extensions/-/prompts").count == 1)
        #expect(hub.sent("GET", "/api/v1/extensions/-/triage-templates").count == 1)

        revision += 1
        await second.load(api: api)
        #expect(hub.sent("GET", "/api/v1/extensions/-/prompts").count == 2, "an extension changed")

        let aged = ExtensionTextContributions(shared: SharedExtensionTexts(maxAge: .zero, revision: { revision }))
        await aged.load(api: api)
        await aged.load(api: api)
        #expect(hub.sent("GET", "/api/v1/extensions/-/prompts").count == 4, "an aged copy is read again")
    }

    @Test func aFailedHalfKeepsNoCopy() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/extensions/-/prompts", json: #"{"prompts":[]}"#)
        hub.on("GET", "/api/v1/extensions/-/triage-templates") { _ in throw APIError(status: 502, message: "Temporarily unavailable") }
        var api = hub.client
        api.extensionsAPI = true
        let field = ExtensionTextContributions(shared: SharedExtensionTexts(revision: { 0 }))
        await field.load(api: api)
        await field.load(api: api)
        #expect(hub.sent("GET", "/api/v1/extensions/-/prompts").count == 2)
    }

    @Test func theExtensionListIsSharedForTwoMinutesOrUntilAnExtensionChanges() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/extensions", json: #"{"extensions":[{"id":"voice","name":"Voice","kind":"voice","status":"running"}]}"#)
        var api = hub.client
        api.extensionsAPI = true
        var revision = 0
        let cache = ExtensionListCache(revision: { revision })
        #expect(try await cache.plugins(api).map(\.id) == ["voice"])
        _ = try await cache.plugins(api)
        #expect(hub.sent("GET", "/api/v1/extensions").count == 1)
        revision += 1
        _ = try await cache.plugins(api)
        #expect(hub.sent("GET", "/api/v1/extensions").count == 2)

        let aged = ExtensionListCache(maxAge: .zero, revision: { revision })
        _ = try await aged.plugins(api)
        _ = try await aged.plugins(api)
        #expect(hub.sent("GET", "/api/v1/extensions").count == 4)
    }

    @Test func pushGradingsSwitchIsReadOncePerConnectionUnlessAnEventLeavesItOut() async {
        var on = true
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/notifications", json: #"{"notifications":[]}"#)
        hub.on("GET", "/api/v1/push/ln-mode") { _ in Data(#"{"enabled":\#(on)}"#.utf8) }
        hub.on("GET", "/api/v1/push/intercepts", json: #"{"intercepts":[]}"#)
        let store = AssistantNotificationsStore(deps: .init(api: { hub.client }, report: { _ in }, toast: { _ in }, open: { _ in }),
                                                knownTodoIDs: { [] })
        func reads() -> Int { hub.sent("GET", "/api/v1/push/ln-mode").count }
        store.configure(group: "g1")
        await store.load()
        await store.load()
        await store.invalidateAndWait(manager: nil)
        #expect(reads() == 1, "known after the first read")
        #expect(hub.sent("GET", "/api/v1/assistant/notifications").count == 3)

        on = false
        await store.handlePushGradingChangedAndWait(enabled: false)
        #expect(reads() == 1 && !store.lowDistractionEnabled, "the event named it")
        await store.handlePushGradingChangedAndWait(enabled: nil)
        #expect(reads() == 2, "an event without it")

        store.connected()
        await store.load()
        #expect(reads() == 3, "a new connection")
        await store.reloadAll()
        #expect(reads() == 4, "a pull to refresh")
        store.configure(group: "g2")
        await store.load()
        #expect(reads() == 5, "another hub")
    }

    @MainActor private final class Held {
        var started = false
        private var waiting: CheckedContinuation<Void, Never>?
        func wait() async {
            started = true
            await withCheckedContinuation { waiting = $0 }
        }
        func release() {
            waiting?.resume()
            waiting = nil
        }
    }

    /// A switch read under way when an event (or Settings) changes the switch answers what it was before: the event's
    /// value stays, and the read after it does not ask again.
    @Test func aSwitchReadUnderWayDoesNotUndoTheEventThatCameMeanwhile() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/notifications", json: #"{"notifications":[]}"#)
        hub.on("GET", "/api/v1/push/intercepts", json: #"{"intercepts":[]}"#)
        let held = Held()
        hub.onAsync("GET", "/api/v1/push/ln-mode") { _ in
            await held.wait()
            return Data(#"{"enabled":true}"#.utf8)
        }
        let store = AssistantNotificationsStore(deps: .init(api: { hub.client }, report: { _ in }, toast: { _ in }, open: { _ in }),
                                                knownTodoIDs: { [] })
        store.configure(group: "g1")
        let first = Task { await store.load() }
        try await waitForRefreshTest { held.started }
        await store.handlePushGradingChangedAndWait(enabled: false)
        #expect(!store.lowDistractionEnabled)
        held.release()
        await first.value
        try await waitForRefreshTest { hub.sent("GET", "/api/v1/assistant/notifications").count == 2 }
        for _ in 0..<200 { await Task.yield() }
        #expect(!store.lowDistractionEnabled, "the older answer did not undo the event")
        #expect(hub.sent("GET", "/api/v1/push/ln-mode").count == 1)
    }

    /// A list with an extension still starting (the hub just restarted) is not kept: the next asker reads again.
    @Test func aListWithAnExtensionStartingIsNotKept() async throws {
        let hub = FakeHub()
        var status = "starting"
        hub.on("GET", "/api/v1/extensions") { _ in
            Data(#"{"extensions":[{"id":"voice","name":"Voice","kind":"voice","status":"\#(status)"}]}"#.utf8)
        }
        var api = hub.client
        api.extensionsAPI = true
        let cache = ExtensionListCache(revision: { 0 })
        #expect(try await cache.plugins(api).first?.status == "starting")
        status = "running"
        #expect(try await cache.plugins(api).first?.status == "running")
        _ = try await cache.plugins(api)
        #expect(hub.sent("GET", "/api/v1/extensions").count == 2, "the running list is kept")
    }

    /// Voice told to ask again (a setting changed) does not get the shared list's old copy.
    @Test func voiceToldToAskAgainReadsTheListAgain() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/extensions", json: #"{"extensions":[{"id":"voice","name":"Voice","kind":"voice","status":"running"}]}"#)
        hub.on("GET", "/api/v1/extensions/voice/info", json: #"{"protocol":2,"features":["target"]}"#)
        var api = hub.client
        api.extensionsAPI = true
        let cache = ExtensionListCache(revision: { 0 })
        let support = VoiceSupport(list: { try await cache.plugins($0) }, forgetList: { cache.forget(group: $0) })
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        await support.refresh(group: "", api: api, now: now, platform: .phone)
        await support.refresh(group: "", api: api, now: now.addingTimeInterval(61), platform: .phone)
        #expect(hub.sent("GET", "/api/v1/extensions").count == 1, "voice's own minute is up, the shared copy is not")
        support.forget(group: "")
        await support.refresh(group: "", api: api, now: now.addingTimeInterval(62), platform: .phone)
        #expect(hub.sent("GET", "/api/v1/extensions").count == 2)
    }

    @Test func theTopBarReadsALaunchersModelsOnceInTwoMinutesAndAfterSettingsChange() async throws {
        let box = MachineRef(id: "box")
        let path = "/api/v1/machines/box/launchers/team/models"
        let hub = FakeHub()
        hub.on("GET", path, json: #"{"models":[]}"#)
        let app = AppModel()
        app.apiForTests = hub.client
        var now = Date(timeIntervalSince1970: 1_000_000)
        app.assistantLauncherClock = { now }

        _ = try await app.assistantLauncherModelOptions(box, launcher: "team")
        _ = try await app.assistantLauncherModelOptions(box, launcher: "team")
        #expect(hub.sent("GET", path).count == 1)
        #expect(hub.sent("GET", path).first?.query["purpose"] == "assistant")

        now += AppModel.assistantLauncherModelsFresh
        _ = try await app.assistantLauncherModelOptions(box, launcher: "team")
        #expect(hub.sent("GET", path).count == 2, "aged")

        app.launcherDefaultsChanged()
        _ = try await app.assistantLauncherModelOptions(box, launcher: "team")
        #expect(hub.sent("GET", path).count == 3, "Model Settings changed")

        app.forgetAssistantLauncherModels()
        _ = try await app.assistantLauncherModelOptions(box, launcher: "team")
        #expect(hub.sent("GET", path).count == 4, "a typed model was forgotten")
    }
}
