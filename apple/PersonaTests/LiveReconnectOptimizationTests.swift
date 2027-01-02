import Foundation
import Network
import os
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// Verifies the reconnect and stability improvements:
/// 1. Each WebSocket attempt gets its own ephemeral `URLSession` (invalidated on close/replace) and starts `receive`
///    only after `didOpenWithProtocol`, while still reporting pre-open handshake failures once.
/// 2. `probe(replaceAfter:)` replaces a silently stalled socket promptly instead of waiting for `deadAfter`, while
///    keeping responsive sockets alive.
/// 3. `HubRoute.PreferenceStore` persists the last-connected route per `(group, transport)` across cold starts while
///    still honoring manual order and ignoring offline/removed endpoints.
/// 4. `BackgroundSuspendController` keeps sockets alive across brief app switches and guarantees `suspendLinks()` on
///    grace expiry, OS task expiration, or denied background task.
@MainActor
@Suite(.serialized, .timeLimit(.minutes(2)))
struct LiveReconnectOptimizationTests {
    private let first = HubRoute.Candidate(config: ServerConfig(url: URL(string: "https://primary.invalid")!, token: "t"), center: true)
    private let second = HubRoute.Candidate(config: ServerConfig(url: URL(string: "https://backup.invalid")!, token: "t"), address: 1)

    @Test func eachSocketAttemptCreatesADistinctEphemeralSession() throws {
        let live = LiveConnection()
        var sessions: [URLSession] = []
        live.onSocketSessionCreatedForTests = { sessions.append($0) }
        defer { live.disconnect() }

        let config = ServerConfig(url: URL(string: "http://127.0.0.1:9")!, token: "t")
        live.connect(config)
        #expect(sessions.count == 1)
        #expect(sessions[0].configuration.urlCache == nil)
        #expect(sessions[0].configuration.httpCookieStorage != URLSessionConfiguration.default.httpCookieStorage)

        live.reconnectNow()
        #expect(sessions.count == 2)
        #expect(sessions[0] !== sessions[1])
    }

    @Test func handshakeFailureBeforeOpenStillReportsOnceAndSchedulesReconnect() async throws {
        let live = LiveConnection()
        var attempts: [(ServerConfig, HubOutcome)] = []
        live.onAttempt = { cfg, outcome, _ in attempts.append((cfg, outcome)) }
        defer { live.disconnect() }

        // Port 9 (discard) refuses connection immediately on loopback: `didOpenWithProtocol` never fires, so
        // `didCompleteWithError` must surface the failure exactly once.
        let config = ServerConfig(url: URL(string: "http://127.0.0.1:9")!, token: "t")
        live.connect(config)
        try await waitUntil {
            if case .failed = live.state { return true }
            return false
        }
        #expect(attempts.count == 1)
        #expect(live.nextTry != nil)
    }

    @Test func fastProbeReplacesSilentSocketAndKeepsResponsiveSocket() async throws {
        let server = try LoopbackWebSocketServer()
        defer { server.stop() }

        let live = LiveConnection()
        defer { live.disconnect() }
        let config = ServerConfig(url: URL(string: "http://127.0.0.1:\(server.port)")!, token: "t")
        live.connect(config)
        try await waitUntil { live.state == .connected }

        let initialGen = live.generation
        var retirements: [Int] = []
        // Responsive server replies with pong: fast probe keeps the connection intact.
        server.answerPings = true
        live.probe(replaceAfter: .milliseconds(250)) {
            retirements.append(live.generation)
            return true
        }
        try await Task.sleep(for: .milliseconds(350))
        #expect(retirements.isEmpty)
        #expect(live.generation == initialGen)
        #expect(live.state == .connected)

        // Blackholed server drops pings without closing TCP: fast probe replaces the socket promptly.
        server.answerPings = false
        live.probe(replaceAfter: .milliseconds(200)) {
            retirements.append(live.generation)
            return true
        }
        try await waitUntil { live.generation > initialGen && live.state == .connected }
        #expect(retirements == [initialGen])
        #expect(live.generation == initialGen + 1)
    }

    @Test func onlyTheCurrentPathCanReplaceASilentSocket() async throws {
        let server = try LoopbackWebSocketServer()
        defer { server.stop() }
        server.answerPings = false
        let live = LiveConnection()
        defer { live.disconnect() }
        live.connect(ServerConfig(url: URL(string: "http://127.0.0.1:\(server.port)")!, token: "t"))
        try await waitUntil { live.state == .connected }

        // Earlier foreground and path timers fire before the latest path deadline.
        for count in 1...3 {
            let start = live.generation
            var retired: [Int] = []
            live.probe(replaceAfter: .milliseconds(50))
            for path in 1...count {
                live.probe(replaceAfter: .milliseconds(100 * path)) {
                    retired.append(path)
                    return true
                }
            }
            try await waitUntil { live.generation > start && live.state == .connected }
            #expect(retired == [count])
            #expect(live.generation == start + 1)
        }
        let current = live.generation
        live.probe(replaceAfter: .milliseconds(100)) { false }
        try await Task.sleep(for: .milliseconds(200))
        #expect(live.generation == current)
        live.probe(replaceAfter: .milliseconds(100)) {
            Issue.record("retired a suspended transport")
            return true
        }
        live.suspended = true
        try await Task.sleep(for: .milliseconds(200))
        #expect(live.generation == current)
    }

    @Test func persistedPreferredRouteLeadsColdStartOrderPerTransport() async throws {
        let folder = FileManager.default.temporaryDirectory
            .appending(path: "LiveReconnectOptimizationTests-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: folder) }

        let store = HubRoute.PreferenceStore(cacheName: "test-preferred", folder: folder)
        await store.waitUntilLoaded()
        var warm = HubRoute.Preferences(group: "g1", store: store)
        warm.socketResult(second, outcome: .answers, on: .cellular)
        await CacheWrites.drain()

        // Simulate cold start with a brand-new PreferenceStore reading from the same StateCache folder off-main.
        let coldStore = HubRoute.PreferenceStore(cacheName: "test-preferred", folder: folder)
        let cold = HubRoute.Preferences(group: "g1", store: coldStore)
        await cold.warmPersistedHints()
        #expect(cold.order([first, second], on: .cellular) == [second, first])
        #expect(cold.order([first, second], on: .wifi) == [first, second])

        // Manual ordering still takes priority over persisted hints.
        var manualFirst = first
        manualFirst.manualOrder = true
        #expect(cold.order([manualFirst, second], on: .cellular) == [manualFirst, second])

        // Failure clears the persisted preference even before any runtime RTT sample exists for that transport.
        var afterFailure = cold
        afterFailure.socketResult(second, outcome: .unreachable, on: .cellular)
        #expect(afterFailure.order([first, second], on: .cellular) == [first, second])
        await CacheWrites.drain()

        let reloadedStore = HubRoute.PreferenceStore(cacheName: "test-preferred", folder: folder)
        let reloaded = HubRoute.Preferences(group: "g1", store: reloadedStore)
        await reloaded.warmPersistedHints()
        #expect(reloaded.order([first, second], on: .cellular) == [first, second])
    }

    @Test func backgroundSuspendGraceKeepsLinksAliveOnQuickReturnAndSuspendsOnExpiry() async throws {
        var events: [String] = []
        var suspends = 0
        var ended: [UIBackgroundTaskIdentifier] = []
        var expireHandler: (@MainActor () -> Void)?
        var nextID = 10

        let controller = BackgroundSuspendController(
            grace: .milliseconds(250),
            beginTask: { onExpire in
                expireHandler = onExpire
                nextID += 1
                return UIBackgroundTaskIdentifier(rawValue: nextID)
            },
            endTask: {
                ended.append($0)
                events.append("end:\($0.rawValue)")
            }
        )

        // Quick return within grace: never suspends, becameActive() reports false.
        controller.enteredBackground {
            suspends += 1
            events.append("suspend:\(suspends)")
        }
        try await Task.sleep(for: .milliseconds(50))
        #expect(!controller.becameActive())
        #expect(suspends == 0)
        #expect(ended.count == 1)

        // Staying past grace: suspends once before ending the background task, and becameActive() reports true.
        events.removeAll()
        controller.enteredBackground {
            suspends += 1
            events.append("suspend:\(suspends)")
        }
        try await waitUntil { suspends == 1 }
        #expect(events == ["suspend:1", "end:12"])
        #expect(controller.becameActive())
        #expect(ended.count == 2)

        // OS expiration fires before grace timer: suspends synchronously before ending the background task.
        events.removeAll()
        controller.enteredBackground {
            suspends += 1
            events.append("suspend:\(suspends)")
        }
        expireHandler?()
        #expect(suspends == 2)
        #expect(events == ["suspend:2", "end:13"])
        #expect(controller.becameActive())
        #expect(ended.count == 3)

        // Refused background task (.invalid): suspends synchronously.
        let immediate = BackgroundSuspendController(
            grace: .seconds(10),
            beginTask: { _ in .invalid },
            endTask: { _ in }
        )
        immediate.enteredBackground { suspends += 1 }
        #expect(suspends == 3)
        #expect(immediate.becameActive())
    }

    @Test func backgroundWakeLeaseSuspensionTriggersFullResumeAndClearsBookkeeping() async throws {
        let stateFolder = FileManager.default.temporaryDirectory
            .appending(path: "LiveReconnectOptimizationTests-wake-\(UUID().uuidString)", directoryHint: .isDirectory)
        let suiteName = "LiveReconnectOptimizationTests.wake.\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suiteName))
        defer {
            try? FileManager.default.removeItem(at: stateFolder)
            defaults.removePersistentDomain(forName: suiteName)
        }

        let hub = PairedHub(
            id: "wake-hub",
            config: ServerConfig(url: URL(string: "https://wake-hub.invalid")!, token: "t"),
            group: "",
            hubID: "wake-hub"
        )
        let model = AppModel(
            stateFolder: stateFolder,
            readHubRegistry: { .registry(HubRegistry()) },
            hubSelectionDefaults: defaults
        )
        model.saveRegistryForTests = { _ in }
        model.linkHooksForTests = (transport: { _ in Data() }, socket: { SyncSocket() })
        model.registry = HubRegistry(hubs: [hub])
        model.hubGroup = ""
        model.buildLinks()
        let link = try #require(model.hub)

        let controller = BackgroundSuspendController(
            grace: .seconds(10),
            beginTask: { _ in UIBackgroundTaskIdentifier(rawValue: 99) },
            endTask: { _ in }
        )
        // Enter background (grace timer pending, controller has not suspended yet).
        controller.enteredBackground { [model] in model.suspendLinks() }
        #expect(!controller.didSuspendLinks)

        // A background wake lease finishes while still in background and suspends links directly.
        let wakeLease = model.beginBackgroundWake(group: "")
        model.endBackgroundWake(wakeLease, isBackground: { true })
        #expect(model.areLinksSuspended)
        #expect(model.linksSuspendedAt != nil)
        #expect(link.live.suspended)

        // Returning to foreground before grace expiry still detects link suspension via `areLinksSuspended`
        // (and even a direct `resumeLinksQuick()` delegates to `resumeLinks()` and requests a refresh).
        let todoBefore = TodoStore.shared.frontReturns
        let extBefore = ExtensionDeclarations.revision
        let wasSuspended = controller.becameActive() || model.areLinksSuspended
        #expect(wasSuspended)
        #expect(!model.resumeLinksQuick())
        #expect(model.linksSuspendedAt == nil)
        #expect(!model.areLinksSuspended)
        #expect(!link.live.suspended)
        #expect(TodoStore.shared.frontReturns == todoBefore + 1)
        #expect(ExtensionDeclarations.revision == extBefore + 1)

        // A quick return when links were NOT suspended also invalidates foreground caches (`TodoStore` & extensions).
        let todoQuickBefore = TodoStore.shared.frontReturns
        let extQuickBefore = ExtensionDeclarations.revision
        _ = model.resumeLinksQuick()
        #expect(TodoStore.shared.frontReturns == todoQuickBefore + 1)
        #expect(ExtensionDeclarations.revision == extQuickBefore + 1)
    }

    @Test func graceExpiryDefersSuspensionWhileBackgroundWakeLeaseIsActive() async throws {
        let stateFolder = FileManager.default.temporaryDirectory
            .appending(path: "LiveReconnectOptimizationTests-defer-\(UUID().uuidString)", directoryHint: .isDirectory)
        let suiteName = "LiveReconnectOptimizationTests.defer.\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suiteName))
        defer {
            try? FileManager.default.removeItem(at: stateFolder)
            defaults.removePersistentDomain(forName: suiteName)
        }

        let hub = PairedHub(
            id: "defer-hub",
            config: ServerConfig(url: URL(string: "https://defer-hub.invalid")!, token: "t"),
            group: "",
            hubID: "defer-hub"
        )
        let model = AppModel(
            stateFolder: stateFolder,
            readHubRegistry: { .registry(HubRegistry()) },
            hubSelectionDefaults: defaults
        )
        model.saveRegistryForTests = { _ in }
        model.linkHooksForTests = (transport: { _ in Data() }, socket: { SyncSocket() })
        model.registry = HubRegistry(hubs: [hub])
        model.hubGroup = ""
        model.buildLinks()
        let link = try #require(model.hub)

        let sleepGate = ManualSleepGate()
        var endedIDs: [Int] = []
        let controller = BackgroundSuspendController(
            grace: .seconds(10),
            beginTask: { _ in UIBackgroundTaskIdentifier(rawValue: 77) },
            endTask: { endedIDs.append($0.rawValue) },
            sleep: { _ in try await sleepGate.wait() }
        )

        // Enter background, then acquire an active wake lease before the 10s grace expires.
        controller.enteredBackground(
            shouldSuspend: { [model] in !model.hasActiveBackgroundWake },
            suspend: { [model] in model.suspendLinksForGraceExpiry() }
        )
        for _ in 0..<4 { await Task.yield() }
        let wakeLease = model.beginBackgroundWake(group: "")
        #expect(model.hasActiveBackgroundWake)

        // Grace timer expires while wake lease is still running: must NOT disconnect or set `suspended`,
        // while still ending the grace background task grant.
        #expect(sleepGate.fireOne())
        for _ in 0..<4 { await Task.yield() }
        #expect(endedIDs == [77])
        #expect(!controller.didSuspendLinks)
        #expect(!model.areLinksSuspended)
        #expect(!link.live.suspended)

        // Final `endBackgroundWake` performs the deferred suspension cleanly.
        model.endBackgroundWake(wakeLease, isBackground: { true })
        #expect(model.areLinksSuspended)
        #expect(link.live.suspended)
    }

    @Test func phoneToolCallDuringBackgroundGraceStaysAwakeThenSuspendsOnCompletionOrExpiry() async throws {
        let stateFolder = FileManager.default.temporaryDirectory
            .appending(path: "LiveReconnectOptimizationTests-tool-\(UUID().uuidString)", directoryHint: .isDirectory)
        let suiteName = "LiveReconnectOptimizationTests.tool.\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suiteName))
        defer {
            try? FileManager.default.removeItem(at: stateFolder)
            defaults.removePersistentDomain(forName: suiteName)
        }

        let hub = PairedHub(
            id: "tool-hub",
            config: ServerConfig(url: URL(string: "https://tool-hub.invalid")!, token: "t"),
            group: "",
            hubID: "tool-hub"
        )
        let model = AppModel(
            stateFolder: stateFolder,
            readHubRegistry: { .registry(HubRegistry()) },
            hubSelectionDefaults: defaults
        )
        model.saveRegistryForTests = { _ in }
        model.linkHooksForTests = (transport: { _ in Data() }, socket: { SyncSocket() })
        model.registry = HubRegistry(hubs: [hub])
        model.hubGroup = ""
        model.buildLinks()
        let link = try #require(model.hub)

        var inBackground = true
        var nextToolTaskID = 500
        var toolExpireHandlers: [Int: @MainActor () -> Void] = [:]
        var toolEvents: [String] = []
        var denyNextToolTask = false
        model.isApplicationInBackground = { inBackground }
        model.beginPhoneToolBackgroundTask = { onExpire in
            if denyNextToolTask {
                denyNextToolTask = false
                return .invalid
            }
            nextToolTaskID += 1
            let raw = nextToolTaskID
            toolExpireHandlers[raw] = onExpire
            return UIBackgroundTaskIdentifier(rawValue: raw)
        }
        model.endPhoneToolBackgroundTask = { id in
            toolEvents.append("endTool:\(id.rawValue)")
        }

        let sleepGate = ManualSleepGate()
        var endedGraceIDs: [Int] = []
        let controller = BackgroundSuspendController(
            grace: .seconds(10),
            beginTask: { _ in UIBackgroundTaskIdentifier(rawValue: 88) },
            endTask: { endedGraceIDs.append($0.rawValue) },
            sleep: { _ in try await sleepGate.wait() }
        )

        // 1. Enter background, then a phone tool arrives during the 10s grace window.
        model.backgroundGraceExpired = false
        controller.enteredBackground(
            shouldSuspend: { [model] in !model.hasActiveBackgroundWork },
            onGraceEnded: { [model] in model.backgroundGraceExpired = true },
            suspend: { [model] in model.suspendLinksForGraceExpiry() }
        )
        for _ in 0..<4 { await Task.yield() }
        let workID = model.beginPhoneToolWork()
        #expect(model.hasActiveBackgroundWork)

        // Grace expires while phone tool is running: socket stays open, grace grant ends, backgroundGraceExpired = true.
        #expect(sleepGate.fireOne())
        for _ in 0..<4 { await Task.yield() }
        #expect(endedGraceIDs == [88])
        #expect(model.backgroundGraceExpired)
        #expect(!model.areLinksSuspended)
        #expect(!link.live.suspended)

        // Phone tool finishes in background: links suspend cleanly and background assertion ends.
        model.endPhoneToolWork(workID)
        #expect(model.areLinksSuspended)
        #expect(link.live.suspended)
        #expect(toolEvents == ["endTool:501"])

        // 2. Return to foreground, re-enter background, and verify early OS expiry of a stalled phone tool
        //    synchronously suspends links before ending the tool's background task.
        inBackground = false
        _ = controller.becameActive()
        model.resumeLinks()
        #expect(!model.backgroundGraceExpired)
        inBackground = true
        toolEvents.removeAll()
        controller.enteredBackground(
            shouldSuspend: { [model] in !model.hasActiveBackgroundWork },
            onGraceEnded: { [model] in model.backgroundGraceExpired = true },
            suspend: { [model] in model.suspendLinksForGraceExpiry() }
        )
        for _ in 0..<4 { await Task.yield() }
        _ = model.beginPhoneToolWork()
        #expect(sleepGate.fireOne())
        for _ in 0..<4 { await Task.yield() }
        #expect(!model.areLinksSuspended)
        toolExpireHandlers[502]?()
        #expect(model.areLinksSuspended)
        #expect(link.live.suspended)
        #expect(toolEvents == ["endTool:502"])

        // 3. Denied (.invalid) phone-tool assertion does NOT block grace expiry from disconnecting.
        inBackground = false
        _ = controller.becameActive()
        model.resumeLinks()
        inBackground = true
        denyNextToolTask = true
        controller.enteredBackground(
            shouldSuspend: { [model] in !model.hasActiveBackgroundWork },
            onGraceEnded: { [model] in model.backgroundGraceExpired = true },
            suspend: { [model] in model.suspendLinksForGraceExpiry() }
        )
        for _ in 0..<4 { await Task.yield() }
        _ = model.beginPhoneToolWork()
        #expect(!model.hasActiveBackgroundWork)
        #expect(sleepGate.fireOne())
        for _ in 0..<4 { await Task.yield() }
        #expect(model.areLinksSuspended)
        #expect(link.live.suspended)
    }

    @Test func refreshForegroundSettingsReconcilesTranslationAndAgentsDisplayWithoutFullRefresh() async throws {
        let stateFolder = FileManager.default.temporaryDirectory
            .appending(path: "LiveReconnectOptimizationTests-fg-\(UUID().uuidString)", directoryHint: .isDirectory)
        let suiteName = "LiveReconnectOptimizationTests.fg.\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suiteName))
        let group = "fg-reconcile-\(UUID().uuidString)"
        defer {
            TranslationSwitch.shared.note(group, off: false)
            try? FileManager.default.removeItem(at: stateFolder)
            defaults.removePersistentDomain(forName: suiteName)
        }

        let requestedPaths = OSAllocatedUnfairLock(initialState: [String]())
        let hub = PairedHub(
            id: "fg-hub",
            config: ServerConfig(url: URL(string: "https://fg-hub.invalid")!, token: "t"),
            group: group,
            hubID: "fg-hub"
        )
        let model = AppModel(
            stateFolder: stateFolder,
            readHubRegistry: { .registry(HubRegistry()) },
            hubSelectionDefaults: defaults
        )
        model.saveRegistryForTests = { _ in }
        model.linkHooksForTests = (
            transport: { req in
                requestedPaths.withLock { $0.append(req.path) }
                switch req.path {
                case "/api/v1/model-config/purposes/translate":
                    return Data(#"{"purpose":{"id":"translate","name":"Translate","group":"core","kind":"api","override":{},"effective":{},"revision":1,"disabled":false},"providers":[]}"#.utf8)
                case "/api/v1/agents/display-settings":
                    return Data(#"{"show_botmux":true,"configured":true,"use_herdr_tab_name":true,"hide_agent_introduced_unread":true,"sort":"updated"}"#.utf8)
                default:
                    return Data()
                }
            },
            socket: { SyncSocket() }
        )
        model.registry = HubRegistry(hubs: [hub])
        model.hubGroup = group
        model.buildLinks()
        let link = try #require(model.hub)

        // Previously disabled translation & default display settings; changed on another device during a brief switch.
        TranslationSwitch.shared.note(group, off: true)
        #expect(TranslationSwitch.shared.isOff(group))
        #expect(link.agentsDisplay.useHerdrTabName == nil)

        model.refreshForegroundSettings()
        try await waitUntil {
            !TranslationSwitch.shared.isOff(group)
                && link.agentsDisplay.useHerdrTabName == true
                && link.agentsDisplay.hideAgentIntroducedUnread == true
                && link.agentsDisplay.sortWord == "updated"
        }

        // Snapshot endpoints must not run when only foreground settings reconcile.
        let paths = requestedPaths.withLock { $0 }
        #expect(!paths.contains("/api/v1/machines"))
        #expect(!paths.contains("/api/v1/sessions"))
        #expect(!paths.contains("/api/v1/interactions"))
    }

    // MARK: - Bounded seeded model-based verification with anti-vacuity gates (REVIEW.md:59-64)

    /// Deterministic bounded seeded model-based verification of the background-grace, wake-lease, and quick/full
    /// foreground resume FSM across 64 seeds driving real `BackgroundSuspendController`, `AppModel`, `TodoStore`,
    /// and `ExtensionDeclarations`, checked against an independent oracle with explicit reachability probes.
    @Test func seededModelBasedBackgroundGraceAndResumeProtocolPreservesInvariants() async throws {
        var probes = BackgroundGraceProbes()
        for seed in UInt64(1)...UInt64(64) {
            let violations = try await runSeededBackgroundGrace(seed: seed, mutant: .none, probes: &probes)
            #expect(violations.isEmpty, "seed=\(seed): \(violations.joined(separator: "; "))")
        }
        // Anti-vacuity reachability probes: every modeled state & transition must fire across the seeded runs.
        #expect(probes.graceEntered > 0, "must enter pending background grace")
        #expect(probes.quickReturnBeforeSuspend > 0, "must exercise quick foreground return before grace expiry")
        #expect(probes.graceElapsed > 0, "must exercise grace timer elapsing into suspendLinks()")
        #expect(probes.osEarlyExpire > 0, "must exercise synchronous OS task expiration before timer")
        #expect(probes.reentrantExpire > 0, "must exercise re-entrant expiration inside beginBackgroundTask")
        #expect(probes.taskDenied > 0, "must exercise denied background task (.invalid)")
        #expect(probes.wakeLeaseSuspendedDuringGrace > 0, "must exercise wake-lease suspension during pending grace")
        #expect(probes.graceDeferredByActiveWakeLease > 0, "must exercise grace/expiry deferral while wake lease is active")
        #expect(probes.phoneToolKeptAwakePastGrace > 0, "must exercise in-flight phone tool kept awake past grace expiry")
        #expect(probes.phoneToolSuspendedAfterDeferredGrace > 0, "must exercise phone tool completion suspending after deferred grace")
        #expect(probes.phoneToolExpiredAfterDeferredGrace > 0, "must exercise synchronous phone-tool OS expiry after deferred grace")
        #expect(probes.fullResumeAfterSuspend > 0, "must exercise full resume after suspension")
    }

    /// Deterministic bounded seeded model-based verification of `LiveSocketCallbacks` across 64 seeds exercising
    /// arbitrary interleavings of `bind`, `didOpen`, `didClose`, handshake `didCompleteWithError`, `receive` failure,
    /// and socket replacement.
    @Test func seededModelBasedSocketCallbackProtocolDeliversOneShotOpenAndFailure() throws {
        var probes = SocketCallbackProbes()
        for seed in UInt64(1)...UInt64(64) {
            let violations = runSeededSocketCallbacks(seed: seed, mutant: .none, probes: &probes)
            #expect(violations.isEmpty, "seed=\(seed): \(violations.joined(separator: "; "))")
        }
        // Anti-vacuity reachability probes.
        #expect(probes.openedThenFailed > 0, "must reach connected -> failed transition")
        #expect(probes.failedBeforeOpen > 0, "must reach pre-open handshake failure transition")
        #expect(probes.openedBeforeBind > 0, "must reach early didOpen before bind transition")
        #expect(probes.duplicateFailureSuppressed > 0, "must reach duplicate failure suppression")
        #expect(probes.duplicateOpenSuppressed > 0, "must reach duplicate open suppression")
        #expect(probes.closeCodePreservedFromDidClose > 0, "must preserve didClose code/reason when task lacks one")
        #expect(probes.replacedIgnoredStale > 0, "must verify socket replacement isolates stale callbacks")
    }

    /// Anti-vacuity mutant self-test: verifies that our independent oracles reject concrete broken protocol variants
    /// (leaked task grant, endTask-before-suspend, ignored wake-lease suspension, skipped foreground cache invalidation,
    /// and duplicate/post-failure socket callbacks).
    @Test func reconnectProtocolOracleKillsMutants() async throws {
        for mutant in BackgroundGraceMutant.allCases where mutant != .none {
            var probes = BackgroundGraceProbes()
            var detected = false
            for seed in UInt64(1)...UInt64(16) {
                let violations = try await runSeededBackgroundGrace(seed: seed, mutant: mutant, probes: &probes)
                if !violations.isEmpty {
                    detected = true
                    break
                }
            }
            #expect(detected, "background-grace mutant \(mutant) survived the seeded model test")
        }

        for mutant in SocketCallbackMutant.allCases where mutant != .none {
            var probes = SocketCallbackProbes()
            var detected = false
            for seed in UInt64(1)...UInt64(16) {
                let violations = runSeededSocketCallbacks(seed: seed, mutant: mutant, probes: &probes)
                if !violations.isEmpty {
                    detected = true
                    break
                }
            }
            #expect(detected, "socket-callback mutant \(mutant) survived the seeded model test")
        }
    }

    private struct SplitMix64 {
        var state: UInt64
        mutating func next() -> UInt64 {
            state &+= 0x9E37_79B9_7F4A_7C15
            var z = state
            z = (z ^ (z >> 30)) &* 0xBF58_476D_1CE4_E5B9
            z = (z ^ (z >> 27)) &* 0x94D0_49BB_1331_11EB
            return z ^ (z >> 31)
        }
        mutating func pick(_ upperBound: Int) -> Int { Int(next() % UInt64(upperBound)) }
        mutating func bool() -> Bool { (next() & 1) == 1 }
    }

    private enum BackgroundGraceMutant: CaseIterable {
        case none
        case leakBackgroundTaskOnQuickReturn
        case endTaskBeforeSuspendOnExpiry
        case ignoreWakeLeaseSuspensionOnReturn
        case skipForegroundCacheInvalidationOnQuickReturn
        case suspendDespiteActiveWakeLease
        case suspendDespiteInFlightPhoneTool
    }

    private struct BackgroundGraceProbes {
        var graceEntered = 0
        var quickReturnBeforeSuspend = 0
        var graceElapsed = 0
        var osEarlyExpire = 0
        var reentrantExpire = 0
        var taskDenied = 0
        var wakeLeaseSuspendedDuringGrace = 0
        var graceDeferredByActiveWakeLease = 0
        var phoneToolKeptAwakePastGrace = 0
        var phoneToolSuspendedAfterDeferredGrace = 0
        var phoneToolExpiredAfterDeferredGrace = 0
        var fullResumeAfterSuspend = 0
    }

    private enum SocketCallbackMutant: CaseIterable {
        case none
        case allowDuplicateFailure
        case allowOpenAfterFailure
        case dropDidCloseCode
    }

    private struct SocketCallbackProbes {
        var openedThenFailed = 0
        var failedBeforeOpen = 0
        var openedBeforeBind = 0
        var duplicateFailureSuppressed = 0
        var duplicateOpenSuppressed = 0
        var closeCodePreservedFromDidClose = 0
        var replacedIgnoredStale = 0
    }

    private func runSeededBackgroundGrace(
        seed: UInt64,
        mutant: BackgroundGraceMutant,
        probes: inout BackgroundGraceProbes
    ) async throws -> [String] {
        var rng = SplitMix64(state: seed &* 0x2545_F491_4F6C_DD1D &+ 1)
        var violations: [String] = []

        let stateFolder = FileManager.default.temporaryDirectory
            .appending(path: "LiveReconnectFSM-\(seed)-\(UUID().uuidString)", directoryHint: .isDirectory)
        let suiteName = "LiveReconnectFSM.\(seed).\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suiteName))
        defer {
            try? FileManager.default.removeItem(at: stateFolder)
            defaults.removePersistentDomain(forName: suiteName)
        }

        let hub = PairedHub(
            id: "fsm-hub",
            config: ServerConfig(url: URL(string: "https://fsm-hub.invalid")!, token: "t"),
            group: "",
            hubID: "fsm-hub"
        )
        let model = AppModel(
            stateFolder: stateFolder,
            readHubRegistry: { .registry(HubRegistry()) },
            hubSelectionDefaults: defaults
        )
        model.saveRegistryForTests = { _ in }
        model.linkHooksForTests = (transport: { _ in Data() }, socket: { SyncSocket() })
        model.registry = HubRegistry(hubs: [hub])
        model.hubGroup = ""
        model.buildLinks()
        let link = try #require(model.hub)

        // Deterministic manual sleep gate & OS background task simulator (grace + phone-tool assertions).
        var nextTaskID = 100
        var activeGrants: Set<Int> = []
        var activeToolGrants: Set<Int> = []
        var endedGrants: Set<Int> = []
        var pendingExpire: (@MainActor () -> Void)?
        var toolExpireHandlers: [Int: @MainActor () -> Void] = [:]
        let sleepGate = ManualSleepGate()
        var denyNextTask = false
        var denyNextToolTask = false
        var reentrantExpireNextTask = false
        var eventLog: [String] = []
        var inBackground = false

        model.isApplicationInBackground = { inBackground }
        model.beginPhoneToolBackgroundTask = { onExpire in
            if denyNextToolTask {
                denyNextToolTask = false
                return .invalid
            }
            nextTaskID += 1
            let raw = nextTaskID
            activeToolGrants.insert(raw)
            toolExpireHandlers[raw] = onExpire
            return UIBackgroundTaskIdentifier(rawValue: raw)
        }
        model.endPhoneToolBackgroundTask = { id in
            let raw = id.rawValue
            if id == .invalid {
                violations.append("ended .invalid phone-tool task")
            } else if endedGrants.contains(raw) {
                violations.append("double-ended phone-tool task \(raw)")
            } else if !activeToolGrants.contains(raw) {
                violations.append("ended unknown phone-tool task \(raw)")
            }
            activeToolGrants.remove(raw)
            toolExpireHandlers.removeValue(forKey: raw)
            endedGrants.insert(raw)
            eventLog.append("endTool:\(raw)")
        }

        let controller = BackgroundSuspendController(
            grace: .seconds(10),
            beginTask: { onExpire in
                if denyNextTask {
                    denyNextTask = false
                    return .invalid
                }
                nextTaskID += 1
                let raw = nextTaskID
                let id = UIBackgroundTaskIdentifier(rawValue: raw)
                activeGrants.insert(raw)
                pendingExpire = onExpire
                if reentrantExpireNextTask {
                    reentrantExpireNextTask = false
                    onExpire()
                }
                return id
            },
            endTask: { id in
                let raw = id.rawValue
                if id == .invalid {
                    violations.append("ended .invalid background task")
                } else if endedGrants.contains(raw) {
                    violations.append("double-ended background task \(raw)")
                } else if !activeGrants.contains(raw) {
                    violations.append("ended unknown background task \(raw)")
                }
                activeGrants.remove(raw)
                endedGrants.insert(raw)
                eventLog.append("end:\(raw)")
            },
            sleep: { _ in
                try await sleepGate.wait()
            }
        )

        func pump(_ n: Int = 4) async {
            for _ in 0..<n { await Task.yield() }
        }

        // Independent reference oracle state.
        var oracleWakeLeases: [UUID] = []
        var oraclePhoneTools: [(id: UUID, taskRaw: Int)] = []
        var oracleLinksSuspended = false

        for step in 0..<48 {
            if !inBackground {
                // Transition to background under one of three OS grant modes: normal, denied, or re-entrant expire.
                let mode = rng.pick(6)
                denyNextTask = (mode == 0)
                reentrantExpireNextTask = (mode == 1)
                eventLog.removeAll()
                inBackground = true
                model.backgroundGraceExpired = false
                let hadWorkAtEntry = !oracleWakeLeases.isEmpty || !oraclePhoneTools.isEmpty
                controller.enteredBackground(
                    shouldSuspend: { [model] in
                        switch mutant {
                        case .suspendDespiteActiveWakeLease:
                            return true
                        case .suspendDespiteInFlightPhoneTool:
                            return !model.hasActiveBackgroundWake
                        default:
                            return !model.hasActiveBackgroundWork
                        }
                    },
                    onGraceEnded: { [model] in model.backgroundGraceExpired = true },
                    suspend: { [model] in
                        eventLog.append("suspend")
                        switch mutant {
                        case .suspendDespiteActiveWakeLease, .suspendDespiteInFlightPhoneTool:
                            model.suspendLinks()
                        default:
                            model.suspendLinksForGraceExpiry()
                        }
                        oracleLinksSuspended = true
                    }
                )
                await pump()

                if mode == 0 {
                    probes.taskDenied += 1
                    if !hadWorkAtEntry && (!oracleLinksSuspended || !model.areLinksSuspended) {
                        violations.append("step \(step): denied task did not suspend links synchronously")
                    }
                    if !activeGrants.isEmpty {
                        violations.append("step \(step): denied task leaked active grant")
                    }
                } else if mode == 1 {
                    probes.reentrantExpire += 1
                    if !hadWorkAtEntry && (!oracleLinksSuspended || !model.areLinksSuspended) {
                        violations.append("step \(step): re-entrant expire did not suspend links synchronously")
                    }
                    if !activeGrants.isEmpty {
                        violations.append("step \(step): re-entrant expire leaked background task grant")
                    }
                } else {
                    probes.graceEntered += 1
                    if activeGrants.count != 1 {
                        violations.append("step \(step): expected 1 active background task during grace, got \(activeGrants.count)")
                    }
                }
                continue
            }

            // While in background: choose among wake-lease, phone-tool, grace expiry, early OS expiry, or foreground return.
            let action = rng.pick(9)
            switch action {
            case 0:
                // Acquire a background wake lease (silent push / workout wake).
                let lease = model.beginBackgroundWake(group: "")
                oracleWakeLeases.append(lease)
            case 1:
                // End a wake lease while still in background.
                if !oracleWakeLeases.isEmpty {
                    let lease = oracleWakeLeases.removeFirst()
                    let hadPendingGrace = !controller.didSuspendLinks && !activeGrants.isEmpty
                    model.endBackgroundWake(lease, isBackground: { true })
                    if oracleWakeLeases.isEmpty && oraclePhoneTools.isEmpty {
                        oracleLinksSuspended = true
                        if hadPendingGrace { probes.wakeLeaseSuspendedDuringGrace += 1 }
                    }
                }
            case 2:
                // Start an in-flight phone tool call (occasionally with a denied .invalid assertion).
                let deny = rng.pick(5) == 0
                denyNextToolTask = deny
                let prevID = nextTaskID
                let workID = model.beginPhoneToolWork()
                if !deny {
                    oraclePhoneTools.append((workID, prevID + 1))
                }
            case 3:
                // Complete an in-flight phone tool call in background.
                if !oraclePhoneTools.isEmpty {
                    let item = oraclePhoneTools.removeFirst()
                    let graceAlreadyEnded = model.backgroundGraceExpired
                    let lastWork = oracleWakeLeases.isEmpty && oraclePhoneTools.isEmpty
                    model.endPhoneToolWork(item.id)
                    if graceAlreadyEnded && lastWork {
                        oracleLinksSuspended = true
                        probes.phoneToolSuspendedAfterDeferredGrace += 1
                        if !model.areLinksSuspended {
                            violations.append("step \(step): completing last phone tool after deferred grace did not suspend links")
                        }
                    }
                }
            case 4:
                // OS expires an in-flight phone-tool background task synchronously.
                if !oraclePhoneTools.isEmpty {
                    let item = oraclePhoneTools.removeFirst()
                    let graceAlreadyEnded = model.backgroundGraceExpired
                    let lastWork = oracleWakeLeases.isEmpty && oraclePhoneTools.isEmpty
                    toolExpireHandlers[item.taskRaw]?()
                    if graceAlreadyEnded && lastWork {
                        oracleLinksSuspended = true
                        probes.phoneToolExpiredAfterDeferredGrace += 1
                        if !model.areLinksSuspended {
                            violations.append("step \(step): expiring last phone tool after deferred grace did not suspend links")
                        }
                    }
                }
            case 5:
                // Grace timer elapses.
                let hadActiveWake = !oracleWakeLeases.isEmpty
                let hadActiveTool = !oraclePhoneTools.isEmpty
                eventLog.removeAll()
                if sleepGate.fireOne() {
                    await pump()
                    probes.graceElapsed += 1
                    if hadActiveWake || hadActiveTool {
                        if hadActiveWake { probes.graceDeferredByActiveWakeLease += 1 }
                        if hadActiveTool { probes.phoneToolKeptAwakePastGrace += 1 }
                        if link.live.suspended {
                            violations.append("step \(step): grace expiry cut off active background wake or phone tool")
                        }
                    } else if !model.areLinksSuspended || !oracleLinksSuspended {
                        violations.append("step \(step): grace elapsed without suspending links")
                    }
                    if !activeGrants.isEmpty {
                        violations.append("step \(step): grace elapsed with leaked background grant")
                    }
                    if let sIdx = eventLog.firstIndex(of: "suspend"),
                       let eIdx = eventLog.firstIndex(where: { $0.hasPrefix("end:") }),
                       eIdx < sIdx {
                        violations.append("step \(step): ended background task before suspend completed on grace expiry")
                    }
                }
            case 6:
                // OS expires the background grace task synchronously before timer.
                if let expire = pendingExpire, !activeGrants.isEmpty {
                    let hadActiveWake = !oracleWakeLeases.isEmpty
                    let hadActiveTool = !oraclePhoneTools.isEmpty
                    pendingExpire = nil
                    eventLog.removeAll()
                    if mutant == .endTaskBeforeSuspendOnExpiry {
                        if let raw = activeGrants.first {
                            activeGrants.remove(raw)
                            endedGrants.insert(raw)
                            eventLog.append("end:\(raw)")
                        }
                        eventLog.append("suspend")
                    } else {
                        expire()
                    }
                    await pump()
                    probes.osEarlyExpire += 1
                    if hadActiveWake || hadActiveTool {
                        if hadActiveWake { probes.graceDeferredByActiveWakeLease += 1 }
                        if hadActiveTool { probes.phoneToolKeptAwakePastGrace += 1 }
                        if link.live.suspended {
                            violations.append("step \(step): OS expiry cut off active background wake or phone tool")
                        }
                    } else if !model.areLinksSuspended && mutant != .endTaskBeforeSuspendOnExpiry {
                        violations.append("step \(step): OS expiry did not suspend links synchronously")
                    }
                    if !activeGrants.isEmpty {
                        violations.append("step \(step): OS expiry left active background task grant")
                    }
                    if let sIdx = eventLog.firstIndex(of: "suspend"),
                       let eIdx = eventLog.firstIndex(where: { $0.hasPrefix("end:") }),
                       eIdx < sIdx {
                        violations.append("step \(step): ended background task before suspend completed on OS expiry")
                    }
                }
            default:
                // Return to foreground active.
                let todoBefore = TodoStore.shared.frontReturns
                let extBefore = ExtensionDeclarations.revision
                let ctrlSuspended: Bool
                if mutant == .leakBackgroundTaskOnQuickReturn, !activeGrants.isEmpty {
                    ctrlSuspended = controller.didSuspendLinks
                } else {
                    ctrlSuspended = controller.becameActive()
                }
                pendingExpire = nil
                await pump()

                let wasSuspended: Bool
                if mutant == .ignoreWakeLeaseSuspensionOnReturn {
                    wasSuspended = ctrlSuspended
                } else {
                    wasSuspended = ctrlSuspended || model.areLinksSuspended
                }

                if wasSuspended != oracleLinksSuspended {
                    violations.append("step \(step): foreground wasSuspended=\(wasSuspended) diverged from oracle=\(oracleLinksSuspended)")
                }

                if wasSuspended {
                    probes.fullResumeAfterSuspend += 1
                    model.resumeLinks()
                } else {
                    probes.quickReturnBeforeSuspend += 1
                    if mutant == .skipForegroundCacheInvalidationOnQuickReturn {
                        // Simulate old resumeLinksQuick that skipped TodoStore & ExtensionDeclarations invalidation.
                        link.live.suspended = false
                    } else {
                        _ = model.resumeLinksQuick()
                    }
                }

                inBackground = false
                oracleWakeLeases.removeAll()
                oracleLinksSuspended = false

                // Post-foreground invariants.
                if !activeGrants.isEmpty {
                    violations.append("step \(step): background task grant leaked after returning active")
                }
                if model.areLinksSuspended || model.linksSuspendedAt != nil || link.live.suspended {
                    violations.append("step \(step): links still marked suspended after returning active")
                }
                if TodoStore.shared.frontReturns != todoBefore + 1 {
                    violations.append("step \(step): TodoStore.cameToFront() skipped on foreground return")
                }
                if ExtensionDeclarations.revision != extBefore + 1 {
                    violations.append("step \(step): ExtensionDeclarations.changed() skipped on foreground return")
                }
            }
        }

        // Clean up any pending state at end of seed.
        inBackground = false
        for item in oraclePhoneTools {
            model.endPhoneToolWork(item.id)
        }
        _ = controller.becameActive()
        sleepGate.cancelAll()
        await pump()
        if !activeGrants.isEmpty {
            violations.append("final: leaked active background task grants \(activeGrants)")
        }
        if !activeToolGrants.isEmpty {
            violations.append("final: leaked active phone-tool background task grants \(activeToolGrants)")
        }
        return violations
    }

    private func runSeededSocketCallbacks(
        seed: UInt64,
        mutant: SocketCallbackMutant,
        probes: inout SocketCallbackProbes
    ) -> [String] {
        var rng = SplitMix64(state: seed &* 0x9E37_79B9_7F4A_7C15 &+ 3)
        var violations: [String] = []

        var currentGen = 0
        var activeCallbacks = LiveSocketCallbacks()
        var staleCallbacks: [LiveSocketCallbacks] = []

        // Per-generation oracle & observation state.
        let obs = OSAllocatedUnfairLock(initialState: (
            openCount: [Int: Int](),
            failureCount: [Int: Int](),
            openAfterFailure: false,
            lastCloseCode: [Int: URLSessionWebSocketTask.CloseCode](),
            lastCloseReason: [Int: String]()
        ))

        struct OracleGen {
            var bound = false
            var opened = false
            var failed = false
            var didCloseCode: URLSessionWebSocketTask.CloseCode = .invalid
            var didCloseReason: String?
            var expectedOpenCount = 0
            var expectedFailureCount = 0
            var expectedCode: URLSessionWebSocketTask.CloseCode = .invalid
            var expectedReason: String?
        }

        var oracles: [Int: OracleGen] = [0: OracleGen()]

        func bindCurrent() {
            let gen = currentGen
            let wasOpenedBeforeBind = oracles[gen]?.opened == true && oracles[gen]?.failed == false
            if wasOpenedBeforeBind { probes.openedBeforeBind += 1 }
            oracles[gen]?.bound = true
            if wasOpenedBeforeBind { oracles[gen]?.expectedOpenCount += 1 }

            activeCallbacks.bind(
                onOpen: {
                    obs.withLock { s in
                        if (s.failureCount[gen] ?? 0) > 0 { s.openAfterFailure = true }
                        s.openCount[gen, default: 0] += 1
                    }
                },
                onFailure: { _, _, code, reason in
                    obs.withLock { s in
                        s.failureCount[gen, default: 0] += 1
                        s.lastCloseCode[gen] = code
                        s.lastCloseReason[gen] = reason
                    }
                }
            )
        }

        for step in 0..<24 {
            let op = rng.pick(7)
            switch op {
            case 0:
                // Bind callbacks if not bound yet.
                if oracles[currentGen]?.bound == false {
                    bindCurrent()
                }
            case 1:
                // didOpen arrives (possibly before bind, duplicate, or after failure).
                let gen = currentGen
                let o = oracles[gen]!
                if o.opened || o.failed {
                    probes.duplicateOpenSuppressed += 1
                } else {
                    oracles[gen]?.opened = true
                    if o.bound { oracles[gen]?.expectedOpenCount += 1 }
                }
                if mutant == .allowOpenAfterFailure, o.failed {
                    obs.withLock { s in
                        s.openAfterFailure = true
                        s.openCount[gen, default: 0] += 1
                    }
                } else {
                    activeCallbacks.didOpen()
                }
            case 2:
                // didClose arrives with a close code and reason.
                let code: URLSessionWebSocketTask.CloseCode = rng.bool() ? .goingAway : .normalClosure
                let reason = rng.bool() ? "hub_restarting" : "bye"
                if mutant != .dropDidCloseCode {
                    activeCallbacks.didClose(code: code, reason: Data(reason.utf8))
                }
                oracles[currentGen]?.didCloseCode = code
                oracles[currentGen]?.didCloseReason = reason
            case 3, 4:
                // Failure arrives from delegate (`didCompleteWithError`) or `receive` completion.
                let gen = currentGen
                let o = oracles[gen]!
                let taskCode: URLSessionWebSocketTask.CloseCode = rng.bool() ? .invalid : .abnormalClosure
                let taskReason: String? = rng.bool() ? nil : "task_close"
                if o.bound {
                    if o.failed {
                        probes.duplicateFailureSuppressed += 1
                    } else {
                        if o.opened { probes.openedThenFailed += 1 } else { probes.failedBeforeOpen += 1 }
                        if taskCode == .invalid, o.didCloseCode != .invalid {
                            probes.closeCodePreservedFromDidClose += 1
                        }
                        oracles[gen]?.failed = true
                        oracles[gen]?.expectedFailureCount += 1
                        oracles[gen]?.expectedCode = taskCode != .invalid ? taskCode : o.didCloseCode
                        oracles[gen]?.expectedReason = taskReason ?? o.didCloseReason
                    }
                }
                if mutant == .allowDuplicateFailure, o.bound, o.failed {
                    obs.withLock { $0.failureCount[gen, default: 0] += 1 }
                } else {
                    activeCallbacks.reportFailure(
                        URLError(.networkConnectionLost),
                        response: nil,
                        closeCode: taskCode,
                        closeReason: taskReason
                    )
                }
            case 5:
                // Replace socket with a new generation; old generation callbacks remain isolated.
                staleCallbacks.append(activeCallbacks)
                currentGen += 1
                activeCallbacks = LiveSocketCallbacks()
                oracles[currentGen] = OracleGen()
                if rng.bool() { bindCurrent() }
            default:
                // Fire late callbacks on a replaced (stale) socket and confirm current generation is untouched.
                if let stale = staleCallbacks.last {
                    let activeGen = currentGen
                    let curBefore = obs.withLock { ($0.openCount[activeGen] ?? 0, $0.failureCount[activeGen] ?? 0) }
                    stale.didOpen()
                    stale.reportFailure(URLError(.cancelled), response: nil, closeCode: .goingAway, closeReason: "stale")
                    let curAfter = obs.withLock { ($0.openCount[activeGen] ?? 0, $0.failureCount[activeGen] ?? 0) }
                    if curBefore != curAfter {
                        violations.append("step \(step): stale replaced socket callback mutated current generation \(activeGen)")
                    }
                    probes.replacedIgnoredStale += 1
                }
            }

            // Verify invariants on the active generation after every step.
            let gen = currentGen
            let o = oracles[gen]!
            let snap = obs.withLock { s in
                (
                    opens: s.openCount[gen] ?? 0,
                    failures: s.failureCount[gen] ?? 0,
                    openAfterFailure: s.openAfterFailure,
                    code: s.lastCloseCode[gen] ?? .invalid,
                    reason: s.lastCloseReason[gen]
                )
            }
            if snap.openAfterFailure {
                violations.append("step \(step): onOpen fired after onFailure on generation \(gen)")
            }
            if snap.opens != o.expectedOpenCount || snap.opens > 1 {
                violations.append("step \(step): gen \(gen) openCount=\(snap.opens) expected=\(o.expectedOpenCount)")
            }
            if snap.failures != o.expectedFailureCount || snap.failures > 1 {
                violations.append("step \(step): gen \(gen) failureCount=\(snap.failures) expected=\(o.expectedFailureCount)")
            }
            if o.failed {
                if snap.code != o.expectedCode {
                    violations.append("step \(step): gen \(gen) closeCode=\(snap.code.rawValue) expected=\(o.expectedCode.rawValue)")
                }
                if snap.reason != o.expectedReason {
                    violations.append("step \(step): gen \(gen) closeReason=\(String(describing: snap.reason)) expected=\(String(describing: o.expectedReason))")
                }
            }
        }
        return violations
    }

    private func waitUntil(_ condition: @escaping @MainActor () -> Bool) async throws {
        let deadline = ContinuousClock.now.advanced(by: .seconds(5))
        while !condition(), ContinuousClock.now < deadline {
            try await Task.sleep(for: .milliseconds(20))
        }
        #expect(condition())
    }
}

/// Deterministic cancellation-safe manual sleep gate for seeded model-based verification of `BackgroundSuspendController`.
private nonisolated final class ManualSleepGate: @unchecked Sendable {
    private struct Entry {
        let id: UUID
        let continuation: CheckedContinuation<Void, any Error>
    }

    private struct State {
        var entries: [Entry] = []
        var cancelledIDs: Set<UUID> = []
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    func wait() async throws {
        let id = UUID()
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (cont: CheckedContinuation<Void, any Error>) in
                let shouldCancel = state.withLock { s -> Bool in
                    if s.cancelledIDs.remove(id) != nil {
                        return true
                    }
                    s.entries.append(Entry(id: id, continuation: cont))
                    return false
                }
                if shouldCancel {
                    cont.resume(throwing: CancellationError())
                }
            }
        } onCancel: {
            let entry = state.withLock { s -> Entry? in
                if let idx = s.entries.firstIndex(where: { $0.id == id }) {
                    return s.entries.remove(at: idx)
                }
                s.cancelledIDs.insert(id)
                return nil
            }
            entry?.continuation.resume(throwing: CancellationError())
        }
    }

    @discardableResult
    func fireOne() -> Bool {
        let entry = state.withLock { s -> Entry? in
            guard !s.entries.isEmpty else { return nil }
            return s.entries.removeFirst()
        }
        guard let entry else { return false }
        entry.continuation.resume()
        return true
    }

    func cancelAll() {
        let entries = state.withLock { s -> [Entry] in
            let list = s.entries
            s.entries.removeAll()
            return list
        }
        for entry in entries {
            entry.continuation.resume(throwing: CancellationError())
        }
    }
}

/// Minimal loopback WebSocket server (`NWListener`) that replies with a valid `hello` frame and optionally drops pings
/// to exercise half-open socket replacement deterministically without external processes.
private nonisolated final class LoopbackWebSocketServer: @unchecked Sendable {
    private let listener: NWListener
    private let queue = DispatchQueue(label: "test.loopback.ws")
    private let state = OSAllocatedUnfairLock(initialState: (answerPings: true, connections: [NWConnection]()))
    private(set) var port: UInt16 = 0

    var answerPings: Bool {
        get { state.withLock { $0.answerPings } }
        set { state.withLock { $0.answerPings = newValue } }
    }

    init() throws {
        let wsOptions = NWProtocolWebSocket.Options()
        wsOptions.autoReplyPing = false
        let params = NWParameters.tcp
        params.defaultProtocolStack.applicationProtocols.insert(wsOptions, at: 0)
        listener = try NWListener(using: params, on: .any)

        let ready = DispatchSemaphore(value: 0)
        listener.stateUpdateHandler = { newState in
            if case .ready = newState { ready.signal() }
        }
        listener.newConnectionHandler = { [weak self] conn in
            self?.accept(conn)
        }
        listener.start(queue: queue)
        guard ready.wait(timeout: .now() + 5) == .success, let bound = listener.port?.rawValue else {
            listener.cancel()
            throw URLError(.cannotOpenFile)
        }
        self.port = bound
    }

    func stop() {
        listener.cancel()
        let conns = state.withLock { s -> [NWConnection] in
            let list = s.connections
            s.connections.removeAll()
            return list
        }
        for c in conns { c.cancel() }
    }

    private func accept(_ conn: NWConnection) {
        state.withLock { $0.connections.append(conn) }
        conn.stateUpdateHandler = { [weak self] newState in
            if case .ready = newState {
                self?.sendHello(on: conn)
                self?.readLoop(on: conn)
            }
        }
        conn.start(queue: queue)
    }

    private func sendHello(on conn: NWConnection) {
        let payload = Data(#"{"type":"hello","hub_id":"test-hub","hub_name":"Test","features":[],"event_stream":"s1","event_seq":1,"resumed":false}"#.utf8)
        let meta = NWProtocolWebSocket.Metadata(opcode: .text)
        let context = NWConnection.ContentContext(identifier: "hello", metadata: [meta])
        conn.send(content: payload, contentContext: context, isComplete: true, completion: .idempotent)
    }

    private func readLoop(on conn: NWConnection) {
        conn.receiveMessage { [weak self] data, context, _, error in
            guard let self, error == nil else { return }
            if let wsMeta = context?.protocolMetadata(definition: NWProtocolWebSocket.definition) as? NWProtocolWebSocket.Metadata,
               wsMeta.opcode == .ping {
                if self.answerPings {
                    let pongMeta = NWProtocolWebSocket.Metadata(opcode: .pong)
                    let pongContext = NWConnection.ContentContext(identifier: "pong", metadata: [pongMeta])
                    conn.send(content: data ?? Data(), contentContext: pongContext, isComplete: true, completion: .idempotent)
                }
            }
            self.readLoop(on: conn)
        }
    }
}
