import Foundation
import PersonaWire
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// What the labels under replies are written from: summed off the main actor, once for a transcript that has not changed,
/// reading tool outputs only when a report names no call (#53195).
@MainActor
struct ReplyUsageDigestTests {
    private func text(_ seq: Int, _ role: String, _ text: String, usage: [TokenUsage] = []) -> Item {
        var it = Item(id: "\(seq)#0", seq: seq, ts: nil, role: role, kind: .text, text: text)
        if !usage.isEmpty { it.usage = usage }
        return it
    }

    private func tokens(_ output: Int64, id: String? = nil) -> [TokenUsage] { [TokenUsage(id: id, model: "claude-opus-5-5", output: output)] }

    private func makeStore(_ items: [Item]) -> ChatStore {
        let store = ChatStore(key: SessionKey(machineID: "box", sessionID: "usage-\(UUID().uuidString)"))
        store.items = items
        return store
    }

    /// Every task's call, as `chatUsage` found them before: from the item, its task, or what a tool result says it launched.
    private func calls(_ items: [Item]) throws -> [String: String] {
        let launch = try Regex(#"(?:running in background with ID:?|agentId:|Monitor started \(task:?|moved to the background \(ID:?)\s*([A-Za-z0-9_-]+)"#)
        var byTask: [String: String] = [:]
        for it in items {
            guard let call = it.toolUseID ?? it.task?.toolUseID, !call.isEmpty else { continue }
            let said = it.kind == .toolResult ? (it.text ?? "").firstMatch(of: launch)?.output[1].substring.map(String.init) : nil
            if let task = it.task?.taskID ?? said { byTask[task] = call }
        }
        var calls: [String: String] = [:]
        for it in items {
            guard let task = it.task else { continue }
            if let call = it.toolUseID ?? task.toolUseID ?? task.taskID.flatMap({ byTask[$0] }), !call.isEmpty { calls[it.id] = call }
        }
        return calls
    }

    /// A transcript whose reports were given their call by hand sums to the same as one where it has to be looked up.
    @Test func aReportFindsItsLaunchAsBefore() throws {
        var seen = (looked: 0, moved: 0)
        for seed in 0..<80 {
            var rng = SeededNumbers(UInt64(seed + 1))
            var items: [Item] = [], launched: [(call: String, task: String)] = []
            for seq in 1...40 {
                switch Int.random(in: 0..<7, using: &rng) {
                case 0: items.append(text(seq, "user", "Question \(seq)"))
                case 1: items.append(text(seq, "assistant", "Answer \(seq)", usage: tokens(Int64(seq))))
                case 2, 3:
                    let call = "call-\(seq)", task = "task\(seq)"
                    items.append(Item(id: "\(seq)#0", seq: seq, ts: nil, role: "assistant", kind: .toolUse, toolUseID: call,
                                      toolName: Bool.random(using: &rng) ? "Agent" : "Bash"))
                    let said = ["running in background with ID: \(task)", "done. agentId: \(task) (use it to go on)", "plain output"]
                    items.append(Item(id: "\(seq)#1", seq: seq, ts: nil, role: "user", kind: .toolResult,
                                      text: said.randomElement(using: &rng), toolUseID: call))
                    launched.append((call, task))
                default:
                    guard let launch = launched.randomElement(using: &rng) else { continue }
                    var notice = Item(id: "\(seq)#0", seq: seq, ts: nil, role: "system", kind: .notice, text: "Agent done")
                    let direct = [nil, launch.call, ""][Int.random(in: 0..<3, using: &rng)]
                    notice.task = TaskNote(kind: Bool.random(using: &rng) ? "agent" : "shell", status: "completed", title: "",
                                           taskID: Bool.random(using: &rng) ? launch.task : nil, toolUseID: direct)
                    notice.usage = tokens(Int64(seq * 10), id: "agent:\(launch.task)")
                    items.append(notice)
                }
            }
            let calls = try calls(items)
            let resolved = items.map { it -> Item in
                guard it.kind == .notice, it.toolUseID == nil, it.task?.toolUseID == nil, let call = calls[it.id] else { return it }
                seen.looked += 1
                var it = it
                it.task?.toolUseID = call
                return it
            }
            #expect(chatUsage(items) == chatUsage(resolved), "seed \(seed)")
            if chatUsage(items) != chatUsage(items.filter { $0.kind != .toolResult }) { seen.moved += 1 }
        }
        #expect(seen.looked > 0 && seen.moved > 0, "some reports were found only by what a tool result said")
    }

    @Test func aTranscriptIsSummedOnceUntilItChanges() async {
        let digests = ReplyUsageDigests()
        let store = makeStore([text(1, "user", "Hi"), text(2, "assistant", "Hello", usage: tokens(5))])
        let first = await digests.digest(of: store)
        #expect(first.digest.replies.compactMap(\.answerID) == ["2#0"] && first.digest.catalogIDs == ["claude-opus-5-5"])
        let again = await digests.digest(of: store)
        #expect(again === first && digests.sumsForTests == 1, "a page made again takes the sum it has")

        store.items.append(text(3, "assistant", "And more", usage: tokens(7)))
        let changed = await digests.digest(of: store)
        #expect(digests.sumsForTests == 2)
        #expect(changed.digest.replies.compactMap(\.answerID) == ["3#0"] && changed.digest.replies.first?.summary?.models.first?.output == 12)

        // Another store with as many changes behind it is another transcript.
        let other = makeStore([text(1, "user", "Hi"), text(2, "assistant", "Hello")])
        other.items.append(text(3, "assistant", "Else"))
        #expect(await digests.digest(of: other).digest.catalogIDs.isEmpty)
        #expect(digests.sumsForTests == 3)
    }

    @Test func labelsWaitForTheirPriceAndLeaveOutTheReplyBeingWritten() async {
        let items = [text(1, "user", "One"), text(2, "assistant", "First", usage: tokens(1000)),
                     text(3, "user", "Two"), text(4, "assistant", "Second", usage: tokens(2000))]
        var input = ReplyUsageInput(digest: ReplyUsageDigest(items), hide: "4#0")
        let asked = input
        let unpriced = await Task.detached { ReplyUsageText.render(asked) }.value
        #expect(unpriced.views.isEmpty && unpriced.waiting == ["2#0"])

        input.prices.prices["claude-opus-5-5"] = ModelPrice(input: 1, output: 1000, cacheRead: nil, cacheWrite: nil)
        let priced = ReplyUsageText.render(input)
        #expect(Set(priced.views.keys) == ["2#0"] && priced.waiting.isEmpty)
        #expect(priced.views["2#0"]?.detail.value == "$1.00")

        input.prices.asking = ["claude-opus-5-5"] // asked for again
        #expect(ReplyUsageText.render(input).waiting == ["2#0"])
        input.prices = KnownPrices(failed: ["claude-opus-5-5"])
        input.hide = nil
        #expect(Set(ReplyUsageText.render(input).views.keys) == ["2#0", "4#0"], "without a price the tokens show")
    }

    @MainActor @Observable final class Turn {
        var hide: String?
        var items: [Item]
        /// The replies Translate goes under, as the rows see them.
        @ObservationIgnored var answers: Set<String> = []
        init(hide: String?, items: [Item]) { self.hide = hide; self.items = items }
    }

    private struct Chat: View {
        let turn: Turn
        let store: ChatStore
        var body: some View {
            Reader(turn: turn).modifier(ReplyUsageLoader(store: store, items: turn.items, lines: [], persona: false, hideAnswerID: turn.hide,
                                                         canAsk: true, group: "usage-tests", catalog: { _ in [:] }))
        }
        struct Reader: View {
            let turn: Turn
            @Environment(\.replyAnswers) private var answers
            var body: some View {
                let _ = turn.answers = answers
                Text(verbatim: "\(answers.count)")
            }
        }
    }

    /// The transcript is summed while the chat goes on: a turn that ends or begins meanwhile decides which replies are
    /// finished, not the state from before the sum.
    @Test(arguments: [true, false])
    func aTurnThatChangesDuringTheSumDecidesWhichRepliesAreFinished(ends: Bool) async throws {
        let first = [text(1, "user", "One"), text(2, "assistant", "First")]
        let all = first + [text(3, "user", "Two"), text(4, "assistant", "Second")]
        let store = makeStore(all), turn = Turn(hide: ends ? "4#0" : nil, items: all)
        var open = false
        ReplyUsageDigests.shared.gateForTests = { while !open { try? await Task.sleep(for: .milliseconds(5)) } }
        defer { ReplyUsageDigests.shared.gateForTests = nil }
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(rootView: Chat(turn: turn, store: store))
        window.isHidden = false
        defer { window.isHidden = true }
        try await Task.sleep(for: .milliseconds(200))
        turn.hide = ends ? nil : "4#0"
        try await Task.sleep(for: .milliseconds(100))
        open = true
        let expected: Set<String> = ends ? ["2#0", "4#0"] : ["2#0"]
        for _ in 0..<100 where turn.answers != expected { try await Task.sleep(for: .milliseconds(20)) }
        try await Task.sleep(for: .milliseconds(100))
        #expect(turn.answers == expected)
    }

    @Test func aReplyWrittenAgainLosesItsLabelAtOnce() {
        let input = ReplyUsageInput(digest: ReplyUsageDigest([text(1, "user", "One"), text(2, "assistant", "First", usage: tokens(1000))]),
                                    prices: KnownPrices(failed: ["claude-opus-5-5"]))
        var map = ReplyUsageMap(ReplyUsageText.render(input).views)
        let before = map
        map.remove("9#0")
        #expect(map == before, "nothing to take off: no footer is drawn again")
        map.remove("2#0")
        #expect(map != before && map.isEmpty && map == ReplyUsageMap())
    }
}

/// The same numbers for the same seed.
private struct SeededNumbers: RandomNumberGenerator {
    private var state: UInt64
    init(_ seed: UInt64) { state = seed &* 0x9E37_79B9_7F4A_7C15 }
    mutating func next() -> UInt64 {
        state &+= 0x9E37_79B9_7F4A_7C15
        var z = state
        z = (z ^ (z >> 30)) &* 0xBF58_476D_1CE4_E5B9
        z = (z ^ (z >> 27)) &* 0x94D0_49BB_1331_11EB
        return z ^ (z >> 31)
    }
}
