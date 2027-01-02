import Foundation
import PersonaWire
import Testing
@testable import Persona

/// A first message whose start failed (#1368) or was cut short before its start settled (#42382): it is saved on disk
/// before the first request leaves, cleared on success, turned into a failed message at the next launch if left behind,
/// and Resend asks the hub about its op id when it may have started.
@MainActor
@Suite(.serialized, .timeLimit(.minutes(1)))
struct FailedStartTests {
    private static let conversations = "/api/v1/assistant/conversations"
    private static let started = Data(#"{"session":{"session_id":"s1","status":"working","state":"working","started_by_persona":true,"assistant":true,"pending_interactions":0}}"#.utf8)

    private func tempFolder() -> URL {
        FileManager.default.temporaryDirectory.appending(path: "failed-start-\(UUID().uuidString)")
    }

    private func message(mayHaveStarted: Bool) -> FailedStart.Message {
        FailedStart.Message(text: "Plan a weekend trip.", images: [], space: nil, op: UUID(), mayHaveStarted: mayHaveStarted,
                            reason: nil, at: Date(timeIntervalSince1970: 1_700_000_000))
    }

    @Test func eachPageHoldsItsOwnFailedFirstMessage() {
        let home = message(mayHaveStarted: false)
        var work = home, health = home, healthFromWork = home
        work.manager = "m-1"
        health.space = "health"
        healthFromWork.space = "health"
        healthFromWork.manager = "m-1"
        #expect(!work.samePage(home), "another manager's Persona page")
        #expect(work.samePage(work) && health.samePage(healthFromWork), "Health is one page, whichever manager was shown")
        #expect(!health.samePage(home))
    }

    /// A space's page (Health's, a domain space's, #19500) draws and waits on its own failed first message alone: Persona's
    /// page's and another space's never hold its composer, and one sent while another manager was shown is still its own.
    @Test func aSpacePageTakesOnlyItsOwnFailedFirstMessage() {
        let persona = message(mayHaveStarted: false)
        var work = message(mayHaveStarted: false), health = message(mayHaveStarted: false), trip = message(mayHaveStarted: false)
        work.manager = "m-1"
        health.space = Session.healthSpace
        health.manager = "m-1"
        trip.space = "trip"
        #expect(FailedStart.own([persona, work], space: Session.healthSpace) == nil, "Persona's pages' failures are theirs")
        #expect(FailedStart.own([trip], space: Session.healthSpace) == nil, "another space's failure is that space's")
        #expect(FailedStart.own([health, persona, trip, work], space: Session.healthSpace) == health)
        #expect(FailedStart.own([health, persona, trip, work], space: "trip") == trip)
    }

    /// Why it failed is said once where it shows (#19633): Persona's page leaves a refusal to its readiness card
    /// (onboarding 5.2), whichever page sent it; a space's own page, which has no card, says it under the message (#19500).
    @Test func aRefusalIsSaidOnceWhereItShows() {
        let words = "That launcher isn't on the computer"
        let persona = FailedStart.why(words, refused: true, onCard: true, space: nil)
        #expect(persona.reason == nil && persona.refusal == nil, "Persona's page: its card says it")
        let health = FailedStart.why(words, refused: true, onCard: true, space: Session.healthSpace)
        #expect(health.reason == nil, "not again over Persona's composer, where a space's start goes back to")
        #expect(health.refusal == words, "Health's page says it")
        #expect(FailedStart.why(words, refused: true, onCard: false, space: nil).reason == words, "another manager's page has no card up")
        let cut = FailedStart.why("Cut off", refused: false, onCard: true, space: Session.healthSpace)
        #expect(cut.reason == "Cut off" && cut.refusal == nil, "anything else is the line on either page")

        var m = message(mayHaveStarted: false)
        m.space = Session.healthSpace
        m.refusal = words
        #expect(m.spaceReason == words)
        m.refusal = nil
        m.reason = "Cut off"
        #expect(m.spaceReason == "Cut off")
    }

    /// A message saved without a refusal, as every one before #19633, reads as it was (kept across launches).
    @Test func aMessageSavedWithoutARefusalReads() throws {
        let m = message(mayHaveStarted: true)
        let data = try JSONEncoder().encode(m)
        #expect(!String(decoding: data, as: UTF8.self).contains("refusal"))
        #expect(!String(decoding: data, as: UTF8.self).contains("choice"))
        #expect(try JSONDecoder().decode(FailedStart.Message.self, from: data) == m)
    }

    @Test func aFailedStartKeepsItsOwnSelectionWhenSaved() throws {
        var failed = message(mayHaveStarted: true)
        failed.choice = .init(launcher: "claude", model: "opus", effort: "high", permissionMode: nil, main: true)
        let data = try JSONEncoder().encode(failed)
        #expect(try JSONDecoder().decode(FailedStart.Message.self, from: data) == failed)
    }

    @Test func whatLeavesItPossiblyStarted() {
        #expect(FailedStart.mayHaveStarted(APIError(status: 502, message: "", fields: ["code": "assistant_in_doubt", "delivered": "unknown"])))
        #expect(FailedStart.mayHaveStarted(APIError(status: 202, message: "", fields: ["code": OpReceipt.unknownCode])))
        #expect(FailedStart.mayHaveStarted(URLError(.networkConnectionLost)))
        #expect(FailedStart.mayHaveStarted(URLError(.timedOut)))
        #expect(!FailedStart.mayHaveStarted(APIError(status: 409, message: "", fields: ["code": "launcher_missing"])))
        #expect(!FailedStart.mayHaveStarted(APIError(status: 503, message: "", fields: ["code": "assistant_offline"])))
        #expect(!FailedStart.mayHaveStarted(APIError(status: 400, message: "bad request")))
    }

    @Test func resendAsksTheHubOnlyWhenItMayHaveStarted() async {
        let hub = FakeHub()
        let m = message(mayHaveStarted: false)
        hub.on("GET", "/api/v1/ops/\(m.op.uuidString.lowercased())", json: #"{"state":"done"}"#)
        #expect(await FailedStart.resendOp(m, api: hub.client, receipts: true) != m.op)
        #expect(hub.requests.isEmpty)
        #expect(await FailedStart.resendOp(message(mayHaveStarted: true), api: hub.client, receipts: false) != m.op)
        #expect(hub.requests.isEmpty)
    }

    @Test func resendKeepsTheOpOnlyWhenTheHubSaysItStartedOrIsStarting() async {
        for (state, keeps) in [("done", true), ("pending", true), ("failed", false), ("unknown", false)] {
            let hub = FakeHub()
            let m = message(mayHaveStarted: true)
            hub.on("GET", "/api/v1/ops/\(m.op.uuidString.lowercased())", json: #"{"state":"\#(state)"}"#)
            let kept = await FailedStart.resendOp(m, api: hub.client, receipts: true) == m.op
            #expect(kept == keeps, "\(state)")
        }
        let hub = FakeHub() // no such op (404): a new one
        let m = message(mayHaveStarted: true)
        #expect(await FailedStart.resendOp(m, api: hub.client, receipts: true) != m.op)
    }

    // MARK: In-flight persistence (#42382)

    /// The four kill timings from #42382: during `OpRetry.limit` (3 s, 26 s), after entering the background (4 s then
    /// ended at 7 s), and after `OpRetry.limit` has already failed (82 s).
    nonisolated enum AppEnd: CaseIterable, Sendable {
        case after3s, after26s, backgroundedAt4sEndedAt7s, failedAt82s
    }

    /// The message is already on disk under the exact same op id before the start's first request reaches the hub,
    /// without showing as a failed message on the live page while the request is running.
    @Test func theMessageIsOnDiskUnderTheSameOpBeforeTheFirstRequestLeaves() async throws {
        let folder = tempFolder()
        let snapshot = folder.appendingPathExtension("at-request")
        defer {
            try? FileManager.default.removeItem(at: folder)
            try? FileManager.default.removeItem(at: snapshot)
        }

        let store = FailedStart(folder: folder)
        let starts = AssistantStarts()
        let hub = FakeHub()
        let op = UUID()
        let choice = FailedStart.Choice(launcher: "claude", model: "opus", effort: "high", permissionMode: nil, main: true)
        let draft = FailedStart.Message(text: "Plan a weekend trip.", images: [], space: nil, op: op,
                                        mayHaveStarted: true, reason: nil, at: Date(timeIntervalSince1970: 1_700_000_000),
                                        manager: nil, choice: choice)

        var headerAtFirstRequest: String?
        var liveMessagesAtFirstRequest: Int?
        hub.on("POST", Self.conversations) { req in
            headerAtFirstRequest = req.headers[OpRetry.header]
            liveMessagesAtFirstRequest = store.messages.count
            try FileManager.default.copyItem(at: folder, to: snapshot)
            return Self.started
        }

        store.begin(draft)
        let session = try await starts.typed(api: hub.client, receipts: true, text: draft.text, images: [],
                                             choice: choice, space: nil, op: op,
                                             beforeSend: { await CacheWrites.drain() })
        #expect(session.sessionID == "s1")
        #expect(headerAtFirstRequest == op.uuidString.lowercased())
        #expect(liveMessagesAtFirstRequest == 0, "the live page keeps showing the sending bubble, not a failed one")

        let relaunched = FailedStart(folder: snapshot)
        let recovered = try #require(relaunched.messages.first)
        #expect(relaunched.messages.count == 1)
        #expect(recovered.op == op)
        #expect(recovered.text == draft.text)
        #expect(recovered.mayHaveStarted)
        #expect(recovered.starting == nil)
        #expect(recovered.choice == choice)
        await CacheWrites.drain()
    }

    /// Ending the app while a new conversation's first message is still retrying (or after it failed) keeps it on disk
    /// and turns any leftover in-flight start into a failed message at the next launch (#42382).
    @Test(arguments: AppEnd.allCases) func endingTheAppWhileStartingKeepsTheMessage(_ end: AppEnd) async throws {
        let folder = tempFolder()
        defer { try? FileManager.default.removeItem(at: folder) }

        let store = FailedStart(folder: folder)
        let hub = FakeHub()
        hub.on("POST", Self.conversations) { _ in throw URLError(.notConnectedToInternet) }

        let op = UUID()
        let start = Date(timeIntervalSince1970: 1_700_000_000)
        let choice = FailedStart.Choice(launcher: "claude", model: nil, effort: nil, permissionMode: nil, main: true)
        let draft = FailedStart.Message(text: "Plan a weekend trip.", images: [], space: nil, op: op,
                                        mayHaveStarted: true, reason: nil, at: start, manager: nil, choice: choice)

        store.begin(draft)
        await CacheWrites.drain()

        var clock = start
        var killed = false
        var backgrounded = false
        let api = hub.client

        do {
            _ = try await AssistantStart.run(receipts: true, op: op, keepTrying: { !killed }, now: { clock },
                                             restartWait: { _ in }, gapWait: { seconds, _ in
                clock.addTimeInterval(seconds)
                let elapsed = clock.timeIntervalSince(start)
                switch end {
                case .after3s:
                    if elapsed >= 3 { killed = true }
                case .after26s:
                    if elapsed >= 26 { killed = true }
                case .backgroundedAt4sEndedAt7s:
                    if !backgrounded, elapsed >= 4 {
                        backgrounded = true
                        await CacheWrites.drain()
                    }
                    if elapsed >= 7 { killed = true }
                case .failedAt82s:
                    break
                }
            }) { opID in
                try await api.startConversation(prompt: draft.text, images: [], launcher: choice.launcher, model: choice.model,
                                                permissionMode: choice.permissionMode, effort: choice.effort,
                                                main: choice.main, space: nil, opID: opID)
            }
            Issue.record("offline start should not succeed")
        } catch {
            if end == .failedAt82s {
                #expect(clock.timeIntervalSince(start) >= OpRetry.limit)
                let why = FailedStart.why(error.shown, refused: CodedFailure(error) != nil, onCard: true, space: nil)
                store.fail(FailedStart.Message(text: draft.text, images: [], space: nil, op: op,
                                               mayHaveStarted: FailedStart.mayHaveStarted(error),
                                               reason: why.reason, refusal: why.refusal, at: start, manager: nil, choice: choice))
                await CacheWrites.drain()
            } else {
                #expect(killed, "app ended before OpRetry.limit expired")
                if end == .backgroundedAt4sEndedAt7s { #expect(backgrounded) }
                #expect(store.messages.isEmpty, "in-flight start was not marked failed before termination")
            }
        }

        // Next launch: leftover in-flight start is promoted to a failed message on disk; an already-failed start stays.
        let relaunched = FailedStart(folder: folder)
        let recovered = try #require(relaunched.messages.first)
        #expect(relaunched.messages.count == 1)
        #expect(recovered.op == op)
        #expect(recovered.text == draft.text)
        #expect(recovered.mayHaveStarted)
        #expect(recovered.starting == nil)
        #expect(recovered.choice == choice)
        #expect(recovered.reason == nil)

        // A second launch after promotion still has the same failed message.
        await CacheWrites.drain()
        let relaunchedAgain = FailedStart(folder: folder)
        #expect(relaunchedAgain.messages == relaunched.messages)
    }

    /// A start that succeeds clears the persisted entry immediately, leaving nothing behind even if the app ends right
    /// after; a stale completion drops its own in-flight entry without disturbing another page's failure.
    @Test func aStartThatSucceedsLeavesNothingBehind() async throws {
        let folder = tempFolder()
        let snapshot = folder.appendingPathExtension("after-success")
        defer {
            try? FileManager.default.removeItem(at: folder)
            try? FileManager.default.removeItem(at: snapshot)
        }

        let store = FailedStart(folder: folder)
        let starts = AssistantStarts()
        let hub = FakeHub()
        hub.on("POST", Self.conversations) { _ in Self.started }

        let op = UUID()
        let choice = FailedStart.Choice(launcher: nil, model: nil, effort: nil, permissionMode: nil, main: false)
        let draft = FailedStart.Message(text: "Plan a weekend trip.", images: [], space: nil, op: op,
                                        mayHaveStarted: true, reason: nil, at: Date(timeIntervalSince1970: 1_700_000_000),
                                        manager: nil, choice: choice)

        store.begin(draft)
        let session = try await starts.typed(api: hub.client, receipts: true, text: draft.text, images: [],
                                             choice: choice, space: nil, op: op,
                                             beforeSend: { await CacheWrites.drain() })
        #expect(session.sessionID == "s1")
        store.settle(op: op) { $0.space == nil && $0.manager == nil }
        CacheWrites.enqueue { try? FileManager.default.copyItem(at: folder, to: snapshot) }
        await CacheWrites.drain()

        #expect(FailedStart(folder: snapshot).messages.isEmpty, "a succeeded start leaves nothing on disk")

        // Stale completion: another page's failure stays while the settled in-flight op is dropped.
        var health = message(mayHaveStarted: false)
        health.space = Session.healthSpace
        store.fail(health)
        let staleOp = UUID()
        store.begin(FailedStart.Message(text: "Stale", images: [], space: nil, op: staleOp,
                                        mayHaveStarted: true, reason: nil, at: Date(timeIntervalSince1970: 1_700_000_000)))
        store.settle(op: staleOp)
        await CacheWrites.drain()
        #expect(FailedStart(folder: folder).messages == [health])
    }

    /// When the first request did reach the hub before the app ended, Resend asks about the recovered op id, reuses it
    /// to open the same single conversation, and clears disk state once it succeeds.
    @Test func resendAfterRelaunchOpensOneConversationWhenFirstRequestReachedHub() async throws {
        let folder = tempFolder()
        defer { try? FileManager.default.removeItem(at: folder) }

        let firstLaunch = FailedStart(folder: folder)
        let op = UUID()
        let choice = FailedStart.Choice(launcher: "claude", model: nil, effort: nil, permissionMode: nil, main: true)
        firstLaunch.begin(FailedStart.Message(text: "Plan a weekend trip.", images: [], space: nil, op: op,
                                              mayHaveStarted: true, reason: nil, at: Date(timeIntervalSince1970: 1_700_000_000),
                                              manager: nil, choice: choice))
        await CacheWrites.drain()

        // App restarts and sees the recovered failed message.
        let relaunched = FailedStart(folder: folder)
        let recovered = try #require(relaunched.messages.first)
        #expect(recovered.op == op && recovered.mayHaveStarted)

        // The first request had already reached the hub (`done`): Resend reuses `op` so the hub replays the one session.
        let hub = FakeHub()
        hub.on("GET", "/api/v1/ops/\(op.uuidString.lowercased())", json: #"{"state":"done"}"#)
        hub.on("POST", Self.conversations) { _ in Self.started }

        let resendOp = await FailedStart.resendOp(recovered, api: hub.client, receipts: true)
        #expect(resendOp == op)

        let starts = AssistantStarts()
        relaunched.begin(FailedStart.Message(text: recovered.text, images: recovered.images, space: recovered.space,
                                             op: resendOp, mayHaveStarted: true, reason: nil, at: recovered.at,
                                             manager: recovered.manager, choice: recovered.choice))
        let session = try await starts.typed(api: hub.client, receipts: true, text: recovered.text, images: recovered.images,
                                             choice: try #require(recovered.choice), space: recovered.space, op: resendOp,
                                             beforeSend: { await CacheWrites.drain() })
        #expect(session.sessionID == "s1")
        #expect(hub.sent("POST", Self.conversations).map { $0.headers[OpRetry.header] } == [op.uuidString.lowercased()])

        relaunched.settle(op: resendOp) { $0.space == recovered.space && $0.manager == recovered.manager }
        await CacheWrites.drain()
        #expect(relaunched.messages.isEmpty)
        #expect(FailedStart(folder: folder).messages.isEmpty)
    }

    /// Ending the app during a Resend replaces the page's earlier failed message with the newer op without duplicating
    /// it, while leaving other pages' failed messages intact.
    @Test func endingDuringResendReplacesSamePageWithoutAffectingOtherPages() async throws {
        let folder = tempFolder()
        defer { try? FileManager.default.removeItem(at: folder) }

        let store = FailedStart(folder: folder)
        let oldOp = UUID()
        let newOp = UUID()
        let at = Date(timeIntervalSince1970: 1_700_000_000)

        var health = message(mayHaveStarted: false)
        health.space = Session.healthSpace
        store.fail(health)
        store.fail(FailedStart.Message(text: "Plan a weekend trip.", images: [], space: nil, op: oldOp,
                                       mayHaveStarted: false, reason: "Previous failure", at: at))
        store.begin(FailedStart.Message(text: "Plan a weekend trip.", images: [], space: nil, op: newOp,
                                        mayHaveStarted: true, reason: nil, at: at))
        await CacheWrites.drain()

        let relaunched = FailedStart(folder: folder)
        #expect(relaunched.messages.count == 2)
        #expect(FailedStart.own(relaunched.messages, space: Session.healthSpace) == health)
        let persona = try #require(relaunched.messages.first { $0.space == nil })
        #expect(persona.op == newOp)
        #expect(persona.mayHaveStarted)
        #expect(persona.reason == nil)
        #expect(persona.starting == nil)
    }
}
