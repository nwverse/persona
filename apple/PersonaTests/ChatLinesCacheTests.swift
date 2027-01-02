import Foundation
import Observation
import os
import PersonaWire
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// Targeted tests for `ChatView.currentLines()` version-stamped pre-check caching, narrow per-conversation
/// `TasksStore` feed/plans revisions, `ChatStore` revision stamps, and `.apiError` row `lastLineID` reuse.
@MainActor
struct ChatLinesCacheTests {
    private func textItem(_ seq: Int, role: String = "assistant", text: String) -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: Date(timeIntervalSince1970: TimeInterval(1_700_000_000 + seq)),
             role: role, kind: .text, text: text,
             toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
    }

    private func noticeFeed(_ id: String, conversation: String, at second: TimeInterval) -> FeedItem {
        FeedItem(id: id, conversation: conversation, at: Date(timeIntervalSince1970: 1_700_000_000 + second),
                 kind: .notice, ref: nil, body: nil)
    }

    private func makeTasksStore() -> TasksStore {
        TasksStore(todoStore: TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {}),
                   viewStore: AssistantViewsStore(), toast: { _ in })
    }

    // MARK: - TasksStore narrow per-conversation revisions

    @Test func tasksStoreFeedRevisionTracksOnlyTargetConversation() {
        let store = makeTasksStore()
        let beforeA = store.feedRevision(for: "conv-a")
        let beforeB = store.feedRevision(for: "conv-b")

        let observedA = OSAllocatedUnfairLock(initialState: false)
        withObservationTracking {
            _ = store.feedRevision(for: "conv-a")
        } onChange: {
            observedA.withLock { $0 = true }
        }

        store.received(noticeFeed("f-b1", conversation: "conv-b", at: 10), group: "g1")
        #expect(store.feedRevision(for: "conv-b") != beforeB)
        #expect(store.feedRevision(for: "conv-a") == beforeA)
        #expect(!observedA.withLock { $0 }, "updating conv-b feed must not invalidate conv-a's feedRevision observer")

        store.received(noticeFeed("f-a1", conversation: "conv-a", at: 20), group: "g1")
        #expect(store.feedRevision(for: "conv-a") != beforeA)
        #expect(observedA.withLock { $0 }, "updating conv-a feed must invalidate conv-a's feedRevision observer")

        let afterA = store.feedRevision(for: "conv-a")
        store.forget()
        #expect(store.feedRevision(for: "conv-a") != afterA, "forget() must monotonically advance revisions")
        #expect(store.feedRevision(for: "conv-never-touched") != beforeA,
                "forget() must also advance epoch for untouched conversations")
    }

    @Test func tasksStorePlansRevisionAndOpenPlanIDsAreIndexedPerConversation() {
        let store = makeTasksStore()
        let beforeA = store.plansRevision(for: "conv-a")
        let beforeB = store.plansRevision(for: "conv-b")
        #expect(store.openPlanIDs(for: "conv-a").isEmpty)

        let observedA = OSAllocatedUnfairLock(initialState: false)
        withObservationTracking {
            _ = store.plansRevision(for: "conv-a")
        } onChange: {
            observedA.withLock { $0 = true }
        }

        // Open plan on unrelated conversation must not touch conv-a.
        store.received(TaskPlan(id: "plan-b1", conversation: "conv-b", tasks: [], state: .open))
        #expect(store.plansRevision(for: "conv-b") != beforeB)
        #expect(store.openPlanIDs(for: "conv-b") == ["plan-b1"])
        #expect(store.plansRevision(for: "conv-a") == beforeA)
        #expect(store.openPlanIDs(for: "conv-a").isEmpty)
        #expect(!observedA.withLock { $0 }, "updating conv-b plan must not invalidate conv-a's plansRevision observer")

        // Open plan on conv-a bumps conv-a and populates openPlanIDs.
        store.received(TaskPlan(id: "plan-a1", conversation: "conv-a", tasks: [], state: .open))
        let afterOpenA = store.plansRevision(for: "conv-a")
        #expect(afterOpenA != beforeA)
        #expect(store.openPlanIDs(for: "conv-a") == ["plan-a1"])
        #expect(observedA.withLock { $0 })

        // Closing the plan removes it from openPlanIDs and bumps conv-a again.
        store.received(TaskPlan(id: "plan-a1", conversation: "conv-a", tasks: [], state: .started))
        let afterCloseA = store.plansRevision(for: "conv-a")
        #expect(afterCloseA != afterOpenA)
        #expect(store.openPlanIDs(for: "conv-a").isEmpty)

        // forget() clears openPlanIDs and monotonically bumps revision.
        store.received(TaskPlan(id: "plan-a2", conversation: "conv-a", tasks: [], state: .open))
        let beforeForget = store.plansRevision(for: "conv-a")
        store.forget()
        #expect(store.openPlanIDs(for: "conv-a").isEmpty)
        #expect(store.plansRevision(for: "conv-a") != beforeForget)
    }

    // MARK: - ChatStore revision stamps & Transcript key

    @Test func chatStoreRevisionsAndFrozenTranscriptKeyBehavior() {
        let key = SessionKey(machineID: "box", sessionID: "rev-\(UUID().uuidString)")
        let store = ChatStore(key: key)
        let initialItemsRev = store.itemsRevision
        let initialFoldRev = store.backgroundFoldStatesVersion

        store.items = [textItem(1, role: "user", text: "Hi"), textItem(2, role: "assistant", text: "Hello")]
        #expect(store.itemsRevision != initialItemsRev)

        // Published-blocks mode keys only on `store.version` (not `itemsRevision`), preventing a premature cache miss
        // against stale `blocks` when `items.didSet` fires ahead of `scheduleRebuild()`.
        let publishedBefore = ChatScratch.Transcript(store, frozenCut: nil, usesPublishedBlocks: true)
        let nonPublishedBefore = ChatScratch.Transcript(store, frozenCut: nil, usesPublishedBlocks: false)
        let frozenBefore = ChatScratch.Transcript(store, frozenCut: 2, usesPublishedBlocks: false)

        let observedPublishedItemsRev = OSAllocatedUnfairLock(initialState: false)
        withObservationTracking {
            _ = ChatScratch.Transcript(store, frozenCut: nil, usesPublishedBlocks: true)
        } onChange: {
            observedPublishedItemsRev.withLock { $0 = true }
        }

        // Appending bumps `itemsRevision` without bumping `store.version` yet.
        store.items.append(textItem(3, role: "user", text: "Follow-up"))
        let publishedAfterAppend = ChatScratch.Transcript(store, frozenCut: nil, usesPublishedBlocks: true)
        let nonPublishedAfterAppend = ChatScratch.Transcript(store, frozenCut: nil, usesPublishedBlocks: false)
        let frozenAfter = ChatScratch.Transcript(store, frozenCut: 2, usesPublishedBlocks: false)
        #expect(publishedAfterAppend == publishedBefore,
                "published-blocks Transcript key must not invalidate on itemsRevision before store.version advances")
        #expect(!observedPublishedItemsRev.withLock { $0 },
                "published-blocks Transcript key must not observe store.itemsRevision")
        #expect(nonPublishedAfterAppend != nonPublishedBefore,
                "non-published-blocks Transcript key must still invalidate when itemsRevision changes")
        #expect(frozenAfter == frozenBefore,
                "frozen Transcript key must stay cached when appending past frozenCut")

        // Once `store.version` advances, the published-blocks Transcript key invalidates cleanly.
        store.version += 1
        let publishedAfterVersion = ChatScratch.Transcript(store, frozenCut: nil, usesPublishedBlocks: true)
        #expect(publishedAfterVersion != publishedBefore,
                "published-blocks Transcript key must invalidate when store.version advances")

        // Editing the prefix invalidates settled rows and bumps prefixRevision, invalidating frozen key too.
        store.invalidateSettled()
        let frozenInvalidated = ChatScratch.Transcript(store, frozenCut: 2, usesPublishedBlocks: false)
        #expect(frozenInvalidated != frozenBefore)
        // So does the next edit before anything is rebuilt: a frozen chat's lines are not taken for the ones after it.
        store.invalidateSettled()
        #expect(ChatScratch.Transcript(store, frozenCut: 2, usesPublishedBlocks: false) != frozenInvalidated)

        // Background fold state version bumps only on real transitions.
        store.setBackgroundFoldLoading("fold-1")
        let afterLoading = store.backgroundFoldStatesVersion
        #expect(afterLoading != initialFoldRev)
        store.setBackgroundFoldLoading("fold-1")
        #expect(store.backgroundFoldStatesVersion == afterLoading, "no-op loading assignment must not bump version")
        store.setBackgroundFoldFailed("fold-1", message: "offline")
        #expect(store.backgroundFoldStatesVersion != afterLoading)
    }

    // MARK: - End-to-end ChatView.currentLines() cache hit & invalidation

    @Test func currentLinesCachesHitsAndInvalidatesOnlyOnRelevantStateChanges() async throws {
        let group = "cache-test-\(UUID().uuidString)"
        let sessionID = "assistant-cache-\(UUID().uuidString)"
        let key = SessionKey(group: group, machineID: "box", sessionID: sessionID)
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory
            .appending(path: "chat-lines-cache-\(UUID().uuidString)"))
        let store = model.chat(key)
        store.merge([
            textItem(1, role: "user", text: "Check status"),
            textItem(2, role: "assistant", text: "API Error: 503 service unavailable"),
        ], backlog: true, hasMore: false, authoritative: true)
        for _ in 0..<40 where store.version == 0 {
            try await Task.sleep(for: .milliseconds(25))
        }
        #expect(store.version > 0)

        TasksStore.shared.forget()
        defer {
            TasksStore.shared.forget()
            ChatScratch.debugLinesCacheObserver = nil
        }

        var events: [(hit: Bool, count: Int)] = []
        ChatScratch.debugLinesCacheObserver = { observedKey, hit, count in
            if observedKey == key {
                events.append((hit: hit, count: count))
            }
        }

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.rootViewController = UIHostingController(
            rootView: NavigationStack { ChatView(key: key, style: .assistant) }.environment(model)
        )
        window.isHidden = false
        defer { window.isHidden = true }

        // Wait for initial render to settle and record the first projection miss.
        for _ in 0..<60 where events.isEmpty {
            try await Task.sleep(for: .milliseconds(25))
        }
        try await Task.sleep(for: .milliseconds(150))
        window.layoutIfNeeded()

        let initialMisses = events.filter { !$0.hit }.count
        #expect(initialMisses >= 1, "initial render must populate the currentLines cache")

        // Mutating an UNRELATED conversation's feed and plans must not trigger any cache miss on `key`.
        let missesBeforeUnrelated = events.filter { !$0.hit }.count
        TasksStore.shared.received(noticeFeed("other-feed", conversation: "other-conv", at: 30), group: group)
        TasksStore.shared.received(TaskPlan(id: "other-plan", conversation: "other-conv", tasks: [], state: .open))
        try await Task.sleep(for: .milliseconds(120))
        window.layoutIfNeeded()
        #expect(events.filter { !$0.hit }.count == missesBeforeUnrelated,
                "unrelated conversation feed/plan updates must not invalidate currentLines cache")

        // Mutating THIS conversation's feed must invalidate and rebuild.
        let missesBeforeFeed = events.filter { !$0.hit }.count
        TasksStore.shared.received(noticeFeed("own-feed", conversation: sessionID, at: 40), group: group)
        for _ in 0..<40 where events.filter({ !$0.hit }).count == missesBeforeFeed {
            try await Task.sleep(for: .milliseconds(25))
            window.layoutIfNeeded()
        }
        #expect(events.filter { !$0.hit }.count > missesBeforeFeed,
                "target conversation feed update must invalidate currentLines cache")

        // Mutating THIS conversation's plan must invalidate and rebuild.
        let missesBeforePlan = events.filter { !$0.hit }.count
        TasksStore.shared.received(TaskPlan(id: "own-plan", conversation: sessionID, tasks: [], state: .open))
        for _ in 0..<40 where events.filter({ !$0.hit }).count == missesBeforePlan {
            try await Task.sleep(for: .milliseconds(25))
            window.layoutIfNeeded()
        }
        #expect(events.filter { !$0.hit }.count > missesBeforePlan,
                "target conversation plan update must invalidate currentLines cache")

        // Mutating THIS conversation's transcript items must invalidate and rebuild.
        let missesBeforeItems = events.filter { !$0.hit }.count
        store.merge([textItem(3, role: "assistant", text: "Recovered after retry")],
                    backlog: false, hasMore: false, authoritative: true)
        for _ in 0..<40 where events.filter({ !$0.hit }).count == missesBeforeItems {
            try await Task.sleep(for: .milliseconds(25))
            window.layoutIfNeeded()
        }
        #expect(events.filter { !$0.hit }.count > missesBeforeItems,
                "target conversation transcript update must invalidate currentLines cache")

        // Across these renders and lifecycle queries, cached lookups should record hits rather than rebuilding every time.
        #expect(events.contains(where: { $0.hit }),
                "repeated currentLines() lookups with unchanged revisions must hit the pre-check cache")
    }

    @Test func publishedBlocksStreamingProjectsChatLinesOnce() async throws {
        let group = "stream-hotpath-\(UUID().uuidString)"
        let sessionID = "agent-stream-\(UUID().uuidString)"
        let key = SessionKey(group: group, machineID: "box", sessionID: sessionID)
        let dir = FileManager.default.temporaryDirectory
            .appending(path: "chat-stream-hotpath-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AppModel(stateFolder: dir)
        let store = model.chat(key)
        store.stopCaching()
        store.merge([
            textItem(1, role: "user", text: "Run tests"),
            textItem(2, role: "assistant", text: "Starting run"),
        ], backlog: true, hasMore: false, authoritative: true)
        for _ in 0..<40 where store.version == 0 {
            try await Task.sleep(for: .milliseconds(25))
        }
        #expect(store.version > 0)

        var events: [(hit: Bool, count: Int)] = []
        ChatScratch.debugLinesCacheObserver = { observedKey, hit, count in
            if observedKey == key {
                events.append((hit: hit, count: count))
            }
        }
        defer {
            ChatScratch.debugLinesCacheObserver = nil
        }

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.rootViewController = UIHostingController(
            rootView: NavigationStack { ChatView(key: key, style: .dev) }.environment(model)
        )
        window.isHidden = false
        defer { window.isHidden = true }

        // Wait for initial render to settle.
        for _ in 0..<60 where events.isEmpty {
            try await Task.sleep(for: .milliseconds(25))
        }
        try await Task.sleep(for: .milliseconds(150))
        window.layoutIfNeeded()

        let missesBeforeAppendOnly = events.filter { !$0.hit }.count

        // Mutating `store.items` alone (simulating the window between `items.didSet` and `scheduleRebuild()`
        // publishing `store.version`) must trigger ZERO premature `ChatLines` projections.
        store.items.append(textItem(3, role: "assistant", text: "Pre-rebuild delta"))
        try await Task.sleep(for: .milliseconds(100))
        window.layoutIfNeeded()
        #expect(events.filter { !$0.hit }.count == missesBeforeAppendOnly,
                "items.didSet alone must not cause a premature ChatLines cache miss in published-blocks mode")

        // Deliver 4 realistic streaming updates (`merge` -> async `scheduleRebuild()` -> `version += 1`):
        // each update must project `ChatLines` at most once (never double-projecting on itemsRevision + version).
        let missesBeforeStream = events.filter { !$0.hit }.count
        for step in 4...7 {
            let versionBefore = store.version
            store.merge([textItem(step, role: "assistant", text: "Stream step \(step)")],
                        backlog: false, hasMore: false, authoritative: true)
            for _ in 0..<40 where store.version == versionBefore {
                try await Task.sleep(for: .milliseconds(15))
            }
            #expect(store.version > versionBefore)
            try await Task.sleep(for: .milliseconds(60))
            window.layoutIfNeeded()
        }
        let streamMisses = events.filter { !$0.hit }.count - missesBeforeStream
        #expect(streamMisses <= 4,
                "4 streaming updates must trigger at most 4 ChatLines cache misses, not double-project (got \(streamMisses))")
    }

    // MARK: - Scrolling

    /// A chat page in a window, its projections counted, and its list dragged by hand.
    @MainActor private final class Page {
        let key: SessionKey
        let store: ChatStore
        let window: UIWindow
        private(set) var projections: [Int] = []
        private(set) var lines = 0
        private(set) var held = 0
        /// The inputs that made each projection: the fields of the lines' key that had changed.
        private(set) var reasons: [[String]] = []
        /// The model the newest reply's model line says was picked, in the last projection.
        private(set) var picked: String?
        private var scrolled: ((ScrollPhase, ScrollPhase) -> Void)?

        /// `asked`: the model the session was asked to run.
        init(_ name: String, style: ChatStyle, items: [Item], asked: String? = nil) async throws {
            key = SessionKey(group: "\(name)-\(UUID().uuidString)", machineID: "box", sessionID: "\(name)-\(UUID().uuidString)")
            let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "chat-\(name)-\(UUID().uuidString)"))
            if let asked {
                let json = #"{"machine_id":"box","session_id":"\#(key.sessionID)","agent":"claude","state":"idle","cwd":"/tmp","#
                    + #""updated_at":"2026-12-01T10:00:00Z","requested_model":"\#(asked)"}"#
                model.applySessions([key.machineRef: [try JSON.decoder.decode(Session.self, from: Data(json.utf8))]])
            }
            store = model.chat(key)
            store.stopCaching()
            store.merge(items, backlog: true, hasMore: false, authoritative: true)
            for _ in 0..<80 where store.version == 0 { try await Task.sleep(for: .milliseconds(25)) }
            let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
            window = UIWindow(windowScene: scene)
            window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
            ChatScratch.debugLinesCacheObserver = { [weak self] key, hit, count in
                guard let self, key == self.key else { return }
                self.lines = count
                if !hit { self.projections.append(count) }
            }
            ChatScratch.debugLinesHeldObserver = { [weak self] key in if key == self?.key { self?.held += 1 } }
            ChatScratch.debugLinesObserver = { [weak self] key, lines in
                if key == self?.key { self?.picked = lines.last { $0.replyModel != nil }?.replyModel?.picked }
            }
            ChatScratch.debugMissObserver = { [weak self] key, had, now in if key == self?.key { self?.reasons.append(Self.changed(had, now)) } }
            ChatScratch.debugScrollHandler = { [weak self] key, handler in if key == self?.key { self?.scrolled = handler } }
            window.rootViewController = UIHostingController(rootView: NavigationStack { ChatView(key: key, style: style) }.environment(model))
            window.isHidden = false
            try await rest()
            try await rest()
        }

        func close() {
            ChatScratch.debugLinesCacheObserver = nil
            ChatScratch.debugLinesHeldObserver = nil
            ChatScratch.debugLinesObserver = nil
            ChatScratch.debugMissObserver = nil
            ChatScratch.debugScrollHandler = nil
            window.isHidden = true
        }

        func rest() async throws {
            try await Task.sleep(for: .milliseconds(300))
            window.layoutIfNeeded()
        }

        /// Adds `item` as a live push does, and waits for its rows.
        func receive(_ item: Item) async throws {
            let version = store.version
            store.merge([item], backlog: false, hasMore: false, authoritative: true)
            for _ in 0..<80 where store.version == version { try await Task.sleep(for: .milliseconds(15)) }
            try await rest()
        }

        func finger(down: Bool) async throws {
            let scrolled = try #require(scrolled, "the page has a list")
            for (from, to) in down ? [(ScrollPhase.idle, ScrollPhase.tracking), (.tracking, .interacting)] : [(.interacting, .idle)] {
                scrolled(from, to)
            }
            try await rest()
        }

        private static func changed(_ had: ChatScratch.LinesKey?, _ now: ChatScratch.LinesKey) -> [String] {
            guard let had else { return ["first"] }
            return zip(Mirror(reflecting: had).children, Mirror(reflecting: now).children).compactMap { a, b in
                "\(a.value)" == "\(b.value)" ? nil : a.label
            }
        }
    }

    private var conversation: [Item] {
        (0..<12).flatMap { n in
            [textItem(2 * n + 1, role: "user", text: "Question \(n)"),
             textItem(2 * n + 2, text: "Answer \(n). " + String(repeating: "Some words to fill a few lines. ", count: 6))]
        }
    }

    /// A finger on the list freezes the chat (`ChatView.Frozen`). Each drag of a chat where nothing had arrived used to
    /// project the whole transcript as it went down and again as it came up (#53195).
    @Test(arguments: [ChatStyle.assistant, .dev])
    func draggingAChatWhereNothingArrivedProjectsNothing(style: ChatStyle) async throws {
        let page = try await Page("drag", style: style, items: conversation)
        defer { page.close() }
        let before = page.projections.count, lines = page.lines
        #expect(before >= 1 && lines > 0)
        for drag in 1...3 {
            try await page.finger(down: true)
            #expect(page.held == drag, "the drag froze the chat with its lines up to date")
            try await page.finger(down: false)
        }
        #expect(page.projections.count == before, "three drags projected for \(page.reasons.dropFirst(before))")
        #expect(page.lines == lines)
    }

    /// What arrives while the finger is down waits, and the frozen chat is not projected for it; let go at the newest end, the
    /// chat is projected once and shows it.
    @Test(arguments: [ChatStyle.assistant, .dev])
    func whatArrivesDuringADragIsProjectedOnceAfterIt(style: ChatStyle) async throws {
        let page = try await Page("arrive", style: style, items: conversation)
        defer { page.close() }
        let before = page.projections.count, lines = page.lines
        try await page.finger(down: true)
        #expect(page.held == 1)
        try await page.receive(textItem(101, role: "user", text: "One more"))
        try await page.receive(textItem(102, text: "And its answer"))
        #expect(page.projections.count == before && page.lines == lines, "the frozen chat was projected for \(page.reasons.dropFirst(before))")
        try await page.finger(down: false)
        #expect(page.projections.count == before + 1, "let go: projected for \(page.reasons.dropFirst(before))")
        #expect(page.lines > lines, "what arrived shows")
    }

    /// A call found to run in the background has a row of its own, also once the chat is frozen: its lines are not keyed by
    /// the transcript's version then.
    @Test func aFrozenAgentChatTakesInWhatRunsInTheBackground() async throws {
        let page = try await Page("background", style: .dev, items: conversation)
        defer { page.close() }
        try await page.finger(down: true)
        let before = page.projections.count
        page.store.tasks.asked.insert("call-1")
        try await page.rest()
        #expect(page.projections.count == before, "a call like any other changes no line")
        page.store.tasks.started.insert("call-1")
        try await page.rest()
        #expect(page.projections.count == before + 1, "projected for \(page.reasons.dropFirst(before))")
    }

    /// A frozen chat that is projected all the same (the turn ended, a card came) keeps the newest reply's model line: taken
    /// away, it moved what was being read by its height.
    @Test(arguments: [ChatStyle.assistant, .dev])
    func aFrozenChatKeepsItsModelLineWhenProjected(style: ChatStyle) async throws {
        var items = conversation
        items[items.count - 1].model = "claude-sonnet-5-5"
        let page = try await Page("models", style: style, items: items, asked: "claude-opus-5-5")
        defer { page.close() }
        #expect(page.picked == "claude-opus-5-5", "the reply's model line names the model that was asked for")
        try await page.finger(down: true)
        let before = page.projections.count
        page.store.tasks.started.insert("call-1") // any change that projects a frozen chat
        try await page.rest()
        #expect(page.projections.count == before + 1)
        #expect(page.picked == "claude-opus-5-5", "projected while frozen, the line is as it was")
    }

    /// A message that arrives unsettles the feed until its rows are built, and `U7.LiveTimeline.project` moves the timeline's
    /// version on: both are in the lines' key, and neither makes the lines on screen wrong (`LinesKey.stands`). The old rows
    /// used to be projected once more before the new ones (#53195).
    @Test func anAssistantConversationProjectsEachChangeOnce() async throws {
        TasksStore.shared.forget()
        defer { TasksStore.shared.forget() }
        let page = try await Page("once", style: .assistant, items: conversation)
        defer { page.close() }
        for n in 0..<4 {
            let before = page.projections.count
            let version = ChatTimelineU7Store.shared.timelineVersion(for: page.key.sessionID)
            try await page.receive(textItem(201 + n, role: n % 2 == 0 ? "user" : "assistant", text: "Update \(n)"))
            #expect(ChatTimelineU7Store.shared.timelineVersion(for: page.key.sessionID) > version, "the projection moved the timeline on")
            #expect(page.projections.count == before + 1, "update \(n) projected for \(page.reasons.dropFirst(before))")
        }
        let before = page.projections.count
        TasksStore.shared.received(noticeFeed("card", conversation: page.key.sessionID, at: 400), group: page.key.group)
        try await page.rest()
        #expect(page.projections.count == before + 1, "a card projected for \(page.reasons.dropFirst(before))")
    }

    @Test func chatFooterStackDoesNotRedrawOnUnrelatedStoreItemsAndShortCircuitsEarlyReturns() async throws {
        let key = SessionKey(group: "footer-obs-\(UUID().uuidString)", machineID: "box", sessionID: "s1")
        let dir = FileManager.default.temporaryDirectory
            .appending(path: "chat-footer-obs-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AppModel(stateFolder: dir)
        let store = model.chat(key)
        store.stopCaching()
        store.merge([
            textItem(1, role: "user", text: "Hello"),
            textItem(2, role: "assistant", text: "Working"),
        ], backlog: true, hasMore: false, authoritative: true)
        for _ in 0..<40 where store.version == 0 {
            try await Task.sleep(for: .milliseconds(20))
        }

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.isHidden = false
        defer { window.isHidden = true }

        // 1) Early-return paths (`backgroundActivity`, `viewingHistory`) must never evaluate `activeFooter` or read `store.items`.
        var activeEvaluations = 0
        window.rootViewController = UIHostingController(
            rootView: ChatFooterStack(
                backgroundActivity: true,
                viewedAgent: { nil },
                viewingHistory: { false },
                session: { nil },
                floatsComposer: false,
                leaveSubagent: {},
                returnToCurrentHistory: {},
                activeFooter: { _ in
                    activeEvaluations += 1
                    return EmptyView()
                }
            ).environment(model)
        )
        try await Task.sleep(for: .milliseconds(60))
        window.layoutIfNeeded()
        #expect(activeEvaluations == 0, "backgroundActivity early return must skip activeFooter evaluation")

        window.rootViewController = UIHostingController(
            rootView: ChatFooterStack(
                backgroundActivity: false,
                viewedAgent: { nil },
                viewingHistory: { true },
                session: { nil },
                floatsComposer: false,
                leaveSubagent: {},
                returnToCurrentHistory: {},
                activeFooter: { _ in
                    activeEvaluations += 1
                    return EmptyView()
                }
            ).environment(model)
        )
        try await Task.sleep(for: .milliseconds(60))
        window.layoutIfNeeded()
        #expect(activeEvaluations == 0, "viewingHistory early return must skip activeFooter evaluation")

        // 2) Active footer (with no pending cards) must NOT redraw when `store.items` / `blocks` / `version` stream.
        var mainFooterBodies = 0
        ChatFooterDebugHooks.onMainFooterBody = { observedKey in
            if observedKey == key { mainFooterBodies += 1 }
        }
        defer { ChatFooterDebugHooks.onMainFooterBody = nil }

        let footerRoom = FooterRoom()
        let cardSources = CardSources()
        let dock = QuestionDockState()
        let takeover = CodexTakeoverCoordinator()
        var findCardSourcesCalls = 0
        let makeFooter: ([PendingCards.Card]) -> AnyView = { cards in
            AnyView(
                ChatFooterStack(
                    backgroundActivity: false,
                    viewedAgent: { nil },
                    viewingHistory: { false },
                    session: { nil },
                    floatsComposer: false,
                    leaveSubagent: {},
                    returnToCurrentHistory: {},
                    activeFooter: { currentSession in
                        ChatActiveFooterStack(
                            session: currentSession,
                            isRegularWidth: false,
                            key: key,
                            style: .dev,
                            pane: .chat,
                            status: .working,
                            viewing: nil,
                            usesShellComposer: false,
                            layout: .off,
                            floatsComposer: false,
                            composerTyping: false,
                            duoLandscapeBottomClearance: nil,
                            footerRoom: footerRoom,
                            cardSources: cardSources,
                            dock: dock,
                            itemManager: nil,
                            computerActivity: nil,
                            cardsDocked: false,
                            pendingCards: cards,
                            dockCards: [],
                            nextNeedsYouSession: nil,
                            pendingStrip: [],
                            footerPlan: nil,
                            showsFooterModeBar: false,
                            canAutoResumeStopped: false,
                            store: store,
                            missingSessionReason: nil,
                            composer: {
                                Composer(key: key, status: .working)
                            },
                            mentionOpen: .constant(false),
                            offeredNext: .constant(nil),
                            planOpen: .constant(false),
                            takeoverCoordinator: takeover,
                            findCardSources: { findCardSourcesCalls += 1 },
                            openNext: { _ in },
                            openBotChat: { _ in },
                            requestMode: { _ in },
                            openTerminal: {},
                            resumeHere: nil,
                            adoptSession: { _ in },
                            dismissPendingRecap: {},
                            sourceReason: { _, _ in EmptyView() }
                        )
                    }
                ).environment(model)
            )
        }

        window.rootViewController = UIHostingController(rootView: makeFooter([]))
        try await Task.sleep(for: .milliseconds(100))
        window.layoutIfNeeded()
        let bodiesBeforeStream = mainFooterBodies
        #expect(bodiesBeforeStream >= 1, "active footer must render initially")

        for step in 3...6 {
            let v = store.version
            store.merge([textItem(step, role: "assistant", text: "Delta \(step)")],
                        backlog: false, hasMore: false, authoritative: true)
            for _ in 0..<40 where store.version == v {
                try await Task.sleep(for: .milliseconds(15))
            }
            try await Task.sleep(for: .milliseconds(50))
            window.layoutIfNeeded()
        }
        #expect(mainFooterBodies == bodiesBeforeStream,
                "streaming unrelated items/blocks updates must not invalidate ChatMainFooterView.body")
        #expect(findCardSourcesCalls == 0,
                "card source lookup must not run when no pending cards exist")

        // 3) With a pending card mounted, `ChatCardSourcesTaskView` leaf refreshes card sources on `store.items` updates
        //    without invalidating `ChatMainFooterView.body`.
        let sampleIx = try #require(Interaction.sampleQuestion(key))
        window.rootViewController = UIHostingController(
            rootView: makeFooter([PendingCards.Card(interaction: sampleIx, enabled: true)])
        )
        for _ in 0..<40 where findCardSourcesCalls == 0 {
            try await Task.sleep(for: .milliseconds(25))
            window.layoutIfNeeded()
        }
        #expect(findCardSourcesCalls >= 1, "pending card leaf observer must trigger initial findCardSources")

        let bodiesWithCard = mainFooterBodies
        let callsBeforeItem = findCardSourcesCalls
        store.items.append(textItem(7, role: "assistant", text: "Card source item"))
        for _ in 0..<40 where findCardSourcesCalls == callsBeforeItem {
            try await Task.sleep(for: .milliseconds(25))
            window.layoutIfNeeded()
        }
        #expect(findCardSourcesCalls > callsBeforeItem,
                "leaf ChatCardSourcesTaskView must re-run findCardSources when store.items changes")
        #expect(mainFooterBodies == bodiesWithCard,
                "store.items mutation must only wake leaf ChatCardSourcesTaskView, not ChatMainFooterView.body")
    }
}
