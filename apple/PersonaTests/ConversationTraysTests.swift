import Foundation
import Testing
import PersonaWire
@testable import Persona

/// The hub's tray for a conversation (#25810, read since #27118): which one is kept, and In Progress drawn from it as the
/// web's `withTrayRunning` does (`conversation-tray.test.ts`).
struct ConversationTraysTests {
    private func tray(_ epoch: String, _ rev: Int, running: ConversationTrayEntry? = nil) -> ConversationTray {
        ConversationTray(epoch: ConversationTrayEpoch(epoch), rev: rev, entries: ConversationTrayEntries(running: running))
    }

    private func row(_ key: String, root: String? = nil) -> ConversationTrayRow {
        ConversationTrayRow(key: ConversationTrayRowKey(key), root: root.map { ConversationTrayRowKey($0) })
    }

    private func task(_ id: String, _ status: AssistantEntries.Status = .working) -> AssistantEntries.Row {
        .task(id: id, status: status, agents: 1)
    }

    @Test func theHighestRevOfAnEpochAndANewEpochAreKept() {
        #expect(ConversationTrays.newer(tray("a", 3), than: nil))
        #expect(ConversationTrays.newer(tray("a", 4), than: tray("a", 3)))
        #expect(ConversationTrays.newer(tray("a", 3), than: tray("a", 3)), "the same rev replaces, as the web's")
        #expect(!ConversationTrays.newer(tray("a", 2), than: tray("a", 3)))
        #expect(ConversationTrays.newer(tray("b", 1), than: tray("a", 9)), "the manager restarted")
    }

    @Test func noTrayOrNoInProgressLeavesTheAppsOwn() {
        var own = AssistantEntries.Result()
        own.running = [task("t1")]
        #expect(ConversationTrays.running(own, tray: nil) == nil)
        #expect(ConversationTrays.running(own, tray: tray("a", 1)) == nil, "a tray that does not sort In Progress")
    }

    /// The tray's rows in its order and under its roots, taken wherever the app filed them; Needs You and To Verify keep
    /// theirs; a row the app does not know yet is left out; the app's own unlisted row stays at the foot; the number is
    /// the tray's.
    @Test func inProgressIsTheTrays() throws {
        var own = AssistantEntries.Result()
        own.needsYou = [task("t-asks", .needsYou)]
        own.running = [task("t-just-answered"), task("t-child")]
        own.parked = [task("t-trip", .followUp)]
        own.review = [task("t-review", .followUp)]
        own.shelved = [task("t-old", .followUp)]
        let hub = ConversationTrayEntry(n: 2, rows: [row("task:t-trip"), row("task:t-child", root: "task:t-trip"), row("task:t-asks"),
                                                     row("task:t-unknown"), row("task:t-review")],
                                        shelved: [row("task:t-old")])
        let got = try #require(ConversationTrays.running(own, tray: tray("a", 1, running: hub)))
        #expect(got.entries.running.map(\.id) == ["task:t-trip", "task:t-child", "task:t-review", "task:t-just-answered"])
        #expect(got.entries.shelved.map(\.id) == ["task:t-old"])
        #expect(got.entries.parked.isEmpty && got.entries.review.isEmpty, "taken into In Progress")
        #expect(got.entries.needsYou.map(\.id) == ["task:t-asks"], "a card the owner just got stays in Needs You")
        #expect(got.roots["t-child"] == "t-trip" && got.roots["t-trip"] == "t-trip" && got.roots["t-just-answered"] == "t-just-answered")
        #expect(got.count == 2)
        var content = ActionTrayContent(got.entries)
        content.runningNumber = got.count
        content.runningRoots = got.roots
        content.foldRunning { _ in nil }
        #expect(content.running.map(\.id) == ["task:t-trip", "task:t-review", "task:t-just-answered"], "folded under the tray's roots")
        #expect(content.number(.running) == 2 && content.count(.running) == 2)
    }

    /// From a hub without trays In Progress shows no number, and is quiet only while nothing of it is at work (the owner's
    /// B on the web, #26144).
    @Test func anOlderHubShowsNoNumber() {
        var own = AssistantEntries.Result()
        own.running = [task("t-waiting", .notStarted)]
        var content = ActionTrayContent(own)
        #expect(content.number(.running) == nil)
        #expect(content.quiet(.running), "nothing at work")
        own.running.append(task("t-working"))
        content = ActionTrayContent(own)
        #expect(content.number(.running) == nil)
        #expect(!content.quiet(.running), "a row at work keeps the Working mark")
        #expect(content.number(.needsYou) == 0, "Needs You keeps the app's own number (D5)")
    }

    @MainActor @Test func theStoreKeepsTheNewerTrayAndDropsADeletedConversationsTray() {
        let store = TasksStore.shared
        let conversation = "conversation-tray-test"
        store.dropTray(conversation: conversation)
        store.keepTray(tray("a", 2), conversation: conversation)
        store.keepTray(tray("a", 1), conversation: conversation)
        #expect(store.trays[conversation]?.rev == 2)
        store.keepTray(tray("b", 1), conversation: conversation)
        #expect(store.trays[conversation]?.epoch == ConversationTrayEpoch("b"))
        store.dropTray(conversation: conversation)
        #expect(store.trays[conversation] == nil)
    }
}
