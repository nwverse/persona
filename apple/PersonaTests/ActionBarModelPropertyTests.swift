import Foundation
import Observation
import Testing
@testable import Persona
import PersonaWire

/// The action bar's refresh protocol (`ActionBarModel`: idle, queued and working, one more for a change meanwhile, the
/// stamp that keeps a late result from replacing a newer draw), checked on seeded random interleavings (REVIEW.md,
/// "New-FSM anti-rot"; #41247 review). The actions: data pushes (changed or the same), draws, the bar hidden and shown,
/// an in-place switch to the same conversation on another computer or to another conversation, the minute's tick, and
/// background results released late and out of order. After each run, with every result released:
/// - the model on screen holds what its data works out to now;
/// - any model shown again draws what its data works out to now;
/// - no model ever worked out two results at once;
/// - a model never drawn worked nothing out.
@MainActor @Suite(.serialized)
struct ActionBarModelPropertyTests {
    private let start = Date(timeIntervalSince1970: 1_800_000_000)

    struct SplitMix: RandomNumberGenerator {
        var state: UInt64
        mutating func next() -> UInt64 {
            state &+= 0x9E37_79B9_7F4A_7C15
            var z = state
            z = (z ^ (z >> 30)) &* 0xBF58_476D_1CE4_E5B9
            z = (z ^ (z >> 27)) &* 0x94D0_49BB_1331_11EB
            return z ^ (z >> 31)
        }
    }

    @MainActor @Observable final class Source {
        var todos: [TodoItem] = []
    }

    @MainActor final class Clock {
        var now: Date
        init(_ now: Date) { self.now = now }
    }

    /// Background work held until released, in any order, and how many of each model's ran at once.
    @MainActor final class Works {
        private var held: [CheckedContinuation<Void, Never>] = []
        private var open = false
        private var running: [Int: Int] = [:]
        private(set) var most: [Int: Int] = [:]
        var waiting: Int { held.count }

        func hold() async {
            if open { return }
            await withCheckedContinuation { held.append($0) }
        }

        func release(_ index: Int) {
            guard held.indices.contains(index) else { return }
            held.remove(at: index).resume()
        }

        func releaseAll() {
            open = true
            let all = held
            held = []
            for one in all { one.resume() }
        }

        func enter(_ model: Int) {
            running[model, default: 0] += 1
            most[model] = max(most[model] ?? 0, running[model] ?? 0)
        }

        func leave(_ model: Int) { running[model, default: 0] -= 1 }
    }

    private func todo(_ id: String, minutesAgo: Double, running: Bool, done: Bool) -> TodoItem {
        func iso(_ m: Double) -> String { (start - m * 60).formatted(.iso8601) }
        var t: [String: Any] = ["id": id, "title": "task \(id)", "origin": "main", "created_at": iso(minutesAgo),
                                "updated_at": iso(minutesAgo)]
        if running { t["agents"] = [["machine_id": "mac", "session_id": "s-" + id, "linked_at": iso(minutesAgo)]] }
        if done { t["done_at"] = iso(1) }
        return try! JSON.decoder.decode(TodoItem.self, from: JSONSerialization.data(withJSONObject: t))
    }

    private func inputs(_ conversation: String, _ source: Source, _ clock: Clock) -> ActionBarInputs {
        ActionBarInputs(conversation: conversation, main: "main", group: "", isMain: false,
                        todos: Dictionary(uniqueKeysWithValues: source.todos.map { ($0.id, $0) }), sessions: [:], interactions: [],
                        plans: [:], feed: [], now: clock.now, restored: [:], going: [], views: [:], superseded: nil,
                        waitingMessages: [], hiddenDecisions: [], asks: [], groupsNeedsYou: false, titles: [:], summary: nil)
    }

    /// Two conversations, each on two computers: four scopes, four models.
    private static let scopes = [(conversation: "c0", machine: "m0"), ("c0", "m1"), ("c1", "m0"), ("c1", "m1")]

    @Test(arguments: 0..<120)
    func everyInterleavingEndsOnTheLatestData(seed: Int) async throws {
        var random = SplitMix(state: UInt64(seed) &* 0x2545_F491_4F6C_DD1D &+ 1)
        let clock = Clock(start)
        let works = Works()
        var sources: [Source] = []
        var models: [ActionBarModel] = []
        for (index, scope) in Self.scopes.enumerated() {
            let source = Source()
            source.todos = (0..<4).map { todo("\(scope.conversation)-\(scope.machine)-\($0)", minutesAgo: Double($0 * 7),
                                               running: $0 % 2 == 0, done: false) }
            sources.append(source)
            let conversation = scope.conversation
            models.append(ActionBarModel(gather: { [self] in inputs(conversation, source, clock) }, work: { inputs in
                await works.enter(index)
                await works.hold()
                let result = AssistantActionBar.work(inputs)
                await works.leave(index)
                return result
            }))
        }
        var drawn = Set<Int>()
        var onScreen = Int(random.next() % 4)
        var shown = false
        var seen = models.map(\.revision)
        // The view: a changed revision draws again while the bar shows.
        func drawIfAsked() {
            guard shown, models[onScreen].revision != seen[onScreen] else { return }
            _ = models[onScreen].current()
            seen[onScreen] = models[onScreen].revision
        }
        // The view moving to another scope: the new one drawn, then `onChange(of: barScope)`.
        func move(to next: Int) {
            guard shown, next != onScreen else { return }
            _ = models[next].current()
            drawn.insert(next)
            seen[next] = models[next].revision
            models[onScreen].disappeared()
            models[next].appeared()
            onScreen = next
        }

        for _ in 0..<60 {
            switch random.next() % 10 {
            case 0:
                if shown {
                    _ = models[onScreen].current()
                    seen[onScreen] = models[onScreen].revision
                }
            case 1:
                let source = sources[Int(random.next() % 4)], at = Int(random.next() % 4)
                let old = source.todos[at]
                source.todos[at] = todo(old.id, minutesAgo: Double(at * 7), running: at % 2 == 0, done: old.doneAt == nil)
            case 2:
                let source = sources[Int(random.next() % 4)], at = Int(random.next() % 4)
                source.todos[at] = source.todos[at] // the same data, pushed
            case 3:
                if shown {
                    models[onScreen].disappeared()
                    shown = false
                }
            case 4:
                if !shown {
                    onScreen = Int(random.next() % 4)
                    _ = models[onScreen].current()
                    drawn.insert(onScreen)
                    seen[onScreen] = models[onScreen].revision
                    models[onScreen].appeared()
                    shown = true
                }
            case 5:
                move(to: onScreen ^ 1) // the same conversation on the other computer, in place
            case 6:
                move(to: onScreen ^ 2) // the other conversation
            case 7:
                clock.now += 60
                if shown { models[onScreen].tick() }
            case 8:
                if works.waiting > 0 { works.release(Int(random.next() % UInt64(works.waiting))) }
            default:
                for _ in 0..<Int(random.next() % 4) { await Task.yield() }
            }
            drawIfAsked()
        }

        works.releaseAll()
        try await settle(models) { drawIfAsked() }
        let context = "seed \(seed)"
        if shown {
            #expect(models[onScreen].content == AssistantActionBar.work(inputs(Self.scopes[onScreen].conversation, sources[onScreen], clock)),
                    "the bar on screen holds the latest data (\(context))")
        }
        for index in models.indices {
            #expect((works.most[index] ?? 0) <= 1, "one result at a time (\(context), model \(index))")
            if !drawn.contains(index) { #expect(models[index].worked == 0, "never drawn, nothing worked out (\(context))") }
        }
        // Each model shown again draws its latest data.
        if shown { models[onScreen].disappeared() }
        for index in models.indices {
            let model = models[index]
            _ = model.current()
            model.appeared()
            try await settle(models) {}
            #expect(model.current() == AssistantActionBar.work(inputs(Self.scopes[index].conversation, sources[index], clock)),
                    "shown again, the latest data (\(context), model \(index))")
            model.disappeared()
        }
    }

    private func settle(_ models: [ActionBarModel], each: () -> Void) async throws {
        for _ in 0..<400 {
            for _ in 0..<20 { await Task.yield() }
            each()
            if models.allSatisfy(\.idle) { return }
            try await Task.sleep(for: .milliseconds(2))
        }
        Issue.record("the models did not settle")
    }
}
