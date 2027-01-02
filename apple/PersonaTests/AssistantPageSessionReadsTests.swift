import Foundation
import Observation
import PersonaAppCore
import PersonaWire
import Testing
@testable import Persona

/// What the hub's session list costs while the Persona page is in front and no Agents list is in sight: how often it is
/// read for a busy fleet's `sessions_list` hints, and what an answer that changed little, or nothing, lands.
@MainActor
struct AssistantPageSessionReadsTests {
    private typealias Page = SessionListPage<Session>
    private let folder = FileManager.default.temporaryDirectory.appending(path: "assistant-page-reads-" + UUID().uuidString)
    private let mac = MachineRef(group: "", id: "mac")
    private let nas = MachineRef(group: "", id: "nas")

    private static func session(_ id: String, machine: String = "mac", state: String = "working", extra: String = "") -> Session {
        let json = #"""
            {"machine_id":"\#(machine)","session_id":"\#(id)","title":"Agent \#(id)","cwd":"/tmp","status":"\#(state == "working" ? "working" : "idle")",
             "state":"\#(state)","updated_at":"2027-01-15T08:00:00Z"\#(extra)}
            """#
        do { return try JSON.decoder.decode(Session.self, from: Data(json.utf8)) }
        catch { fatalError("bad fixture: \(error)") }
    }

    private static func stepped(_ row: Session, _ n: Int) -> Session {
        var row = row
        row.rev = (row.rev ?? 0) + 1
        row.updatedAt = Date(timeIntervalSince1970: 1_800_100_000 + Double(n))
        row.lastText = "step \(n)"
        return row
    }

    private func app() async -> AppModel {
        let model = AppModel(stateFolder: folder)
        model.forgetRestoredForTests()
        await model.heldRetryRestoration?.done?.value
        model.sessionLists.bind(model)
        return model
    }

    /// A clock the test moves; a window's `sleep` ends once the clock passes its deadline.
    @MainActor private final class ReplayClock {
        private(set) var now = ContinuousClock.now
        private var sleepers: [(deadline: ContinuousClock.Instant, waiter: CheckedContinuation<Void, any Error>)] = []

        func window(_ length: @escaping @MainActor () -> Duration) -> HintWindow {
            HintWindow(length: length, now: { [unowned self] in now }, sleep: { [unowned self] wait in
                let deadline = now.advanced(by: wait)
                try await withCheckedThrowingContinuation { sleepers.append((deadline, $0)) }
            })
        }

        func advance(by step: Duration) async {
            let end = now.advanced(by: step)
            while let next = sleepers.indices.min(by: { sleepers[$0].deadline < sleepers[$1].deadline }),
                  sleepers[next].deadline <= end {
                let sleeper = sleepers.remove(at: next)
                now = sleeper.deadline
                sleeper.waiter.resume()
                await AssistantPageSessionReadsTests.drain()
            }
            now = end
        }

        func cancel() { let all = sleepers; sleepers = []; for s in all { s.waiter.resume(throwing: CancellationError()) } }
    }

    private static func drain() async { for _ in 0..<200 { await Task.yield() } }

    /// A hub whose every answer is its one working Agent at the step it is on.
    @MainActor private final class Hub {
        var step = 0
        private(set) var reads = 0
        var revision: String { "h\(step)" }
        func list(_ windowed: HintWindow) -> SessionListModel<Session> {
            SessionListModel<Session>(id: { $0.id }, removalID: { _ in nil }, fetch: { [unowned self] _, _, _ in
                reads += 1
                return Page(sessions: [AssistantPageSessionReadsTests.stepped(AssistantPageSessionReadsTests.session("a0"), step)],
                            remove: [], hasMore: false, nextCursor: nil, revision: revision, total: 1)
            }, counts: { _ in
                SessionListCounts(total: 1, machine: [:], project: [:], group: [:], state: [:], revision: "counts")
            }, waitForHints: {}, hintWindow: windowed)
        }

        /// The next step's hint, naming `ids` on "mac"; nil: a hint that cannot say what changed.
        func hint(_ ids: [String]?) -> ServerEvent {
            let since = revision
            step += 1
            return .sessionsList(revision: revision, changes: ids.map { SessionListChanges(since: since, changed: $0.map { ("mac", $0) }) })
        }
    }

    /// The Persona page in front of a fleet: "a0" and "a1" work, "idle" waits for nothing, "chat" is a Persona conversation.
    private func fleet(_ clock: ReplayClock, _ hub: Hub) async -> (AppModel, SessionListModel<Session>) {
        let model = await app()
        model.applySessions([mac: [Self.session("a0"), Self.session("a1"), Self.session("idle", state: "idle"),
                                   Self.session("child", extra: #","folded_under":"chat""#),
                                   Self.session("chat", state: "idle", extra: #","assistant":true"#)]])
        model.sessionLists.makeHintWindow = { clock.window($0) }
        let list = hub.list(model.sessionLists.hintWindow())
        model.sessionLists.setForTests(list, group: "")
        await list.load()
        // The first hint after a quiet spell reads at once and starts the window.
        model.handle(hub.hint(["a0"]), group: "")
        await Self.drain()
        #expect(hub.reads == 2)
        return (model, list)
    }

    // MARK: How often the list is read

    /// The regression: a hint a second from a busy fleet had the list read and land every 2 s behind the Persona page.
    @Test func aMinuteOfStepsReadsOnceEveryFiveSeconds() async throws {
        let clock = ReplayClock(), hub = Hub()
        let (model, list) = await fleet(clock, hub)
        defer { model.sessionLists.forget(); clock.cancel() }
        let before = hub.reads
        for i in 0..<60 {
            await clock.advance(by: .seconds(1))
            model.handle(hub.hint(i.isMultiple(of: 3) ? ["a0", "a1"] : ["a1"]), group: "")
            await Self.drain()
        }
        await clock.advance(by: RuntimeSessionLists.stepsOutOfSight)
        let reads = hub.reads - before
        #expect(reads >= 11 && reads <= 13, "at most one read in 5 s: \(reads)")
        #expect(list.revision == hub.revision && list.rows.first?.lastText == "step \(hub.step)", "the last step is read")
    }

    /// Whatever is not plainly a step of an Agent at work keeps the 2 s window.
    @Test(arguments: ["conversation", "idle", "unknown", "unmarked", "mixed", "open", "under-open", "asking", "gap", "nothing"])
    func anythingElseKeepsTheWindow(_ kind: String) async throws {
        let clock = ReplayClock(), hub = Hub()
        let (model, _) = await fleet(clock, hub)
        defer { model.sessionLists.forget(); clock.cancel() }
        let named: [String]? = switch kind {
        case "conversation": ["chat"]
        case "idle": ["idle"] // an Agent that starts working
        case "unknown": ["new"]
        case "unmarked": nil
        case "mixed": ["a0", "chat"]
        case "open", "asking", "gap": ["a0"]
        case "nothing": []
        default: ["child"] // its parent's chat is open
        }
        if kind == "open" { model.visibleSession = SessionKey(group: "", machineID: "mac", sessionID: "a0") }
        if kind == "under-open" { model.visibleSession = SessionKey(group: "", machineID: "mac", sessionID: "chat") }
        if kind == "asking" { model.receiveLiveInteraction(try Self.card()) } // not through the socket, which hurries too
        if kind == "gap" { _ = hub.hint(["chat"]) } // a hint that never came
        model.handle(hub.hint(named), group: "")
        await Self.drain()
        await clock.advance(by: HintWindow.length - .milliseconds(1))
        #expect(hub.reads == 2)
        await clock.advance(by: .milliseconds(1))
        #expect(hub.reads == 3, "read at the 2 s window's end")
    }

    private static func card() throws -> Interaction {
        try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix","machine_id":"mac","session_id":"a0","kind":"permission","status":"pending","title":"Run"}"#.utf8))
    }

    private static func computer(online: Bool) throws -> Machine {
        try JSON.decoder.decode(Machine.self, from: Data(#"{"id":"mac","name":"Mac","kind":"local","online":\#(online)}"#.utf8))
    }

    /// Steps are waiting for their 5 s; what may mean that an Agent needs the user, or went offline, does not wait with
    /// them, nor what opens a chat.
    @Test(arguments: ["hint", "asks", "answered", "offline", "opened", "in-sight"])
    func whatMayBeWaitedForEndsTheStepsWait(_ kind: String) async throws {
        let clock = ReplayClock(), hub = Hub()
        let (model, list) = await fleet(clock, hub)
        defer { model.sessionLists.forget(); clock.cancel() }
        if kind == "offline" { model.replaceMachines("", [try Self.computer(online: true)]) }
        model.handle(hub.hint(["a0"]), group: "")
        await Self.drain()
        await clock.advance(by: .seconds(1))
        #expect(hub.reads == 2)
        switch kind {
        case "hint": model.handle(hub.hint(["chat"]), group: "")
        case "asks": model.handle(.interaction(try Self.card()), group: "")
        case "answered": model.handle(.interactionResolved("ix", assistant: nil), group: "")
        case "offline": model.handle(.machines([try Self.computer(online: false)]), group: "")
        case "opened": model.subscribe(SessionKey(group: "", machineID: "mac", sessionID: "a0"), by: UUID())
        default: model.sessionLists.listInSight(UUID(), true)
        }
        await Self.drain()
        if kind == "in-sight" { #expect(hub.reads == 3, "a list in sight reads what waits at once") }
        await clock.advance(by: .seconds(1))
        #expect(hub.reads == 3, "read by the 2 s window's end")
        #expect(list.revision == hub.revision)
        await clock.advance(by: .seconds(10))
        #expect(hub.reads == 3, "and not a second time when the steps' wait would have ended")
    }

    /// The hub tells a question, and its answer, before the hint that names the session: that hint does not wait either.
    /// The one after it does.
    @Test func whatCameBeforeItsHintStillHurriesIt() async throws {
        let clock = ReplayClock(), hub = Hub()
        let (model, _) = await fleet(clock, hub)
        defer { model.sessionLists.forget(); clock.cancel() }
        model.handle(.interactionResolved("ix", assistant: nil), group: "")
        model.handle(hub.hint(["a0"]), group: "")
        await Self.drain()
        await clock.advance(by: HintWindow.length)
        #expect(hub.reads == 3)
        model.handle(hub.hint(["a0"]), group: "")
        await Self.drain()
        await clock.advance(by: RuntimeSessionLists.stepsOutOfSight - .milliseconds(1))
        #expect(hub.reads == 3, "hurried once, not for good")
        await clock.advance(by: .milliseconds(1))
        #expect(hub.reads == 4)
    }

    // MARK: An answer that changed nothing

    private func window(_ delta: @escaping () -> Page, rows: [Session], counts: SessionListCounts? = nil) -> SessionListModel<Session> {
        SessionListModel(id: { $0.id }, removalID: { SessionListIdentity.runtime($0, group: "")?.path }, fetch: { _, _, since in
            since == nil ? Page(sessions: rows, remove: [], hasMore: false, nextCursor: nil, revision: "r0", total: rows.count, counts: counts)
                : delta()
        }, counts: { _ in counts ?? SessionListCounts(total: 0, machine: [:], project: [:], group: [:], state: [:], revision: "") })
    }

    private func observed(_ list: SessionListModel<Session>) -> [String: () -> Void] {
        ["rows": { _ = list.rows }, "counts": { _ = list.counts }, "countsGeneration": { _ = list.countsGeneration },
         "total": { _ = list.total }, "error": { _ = list.error }, "loading": { _ = list.loading }, "loaded": { _ = list.loaded },
         "hasMore": { _ = list.hasMore }, "paged": { _ = list.paged }, "spaceOrder": { _ = list.spaceOrder }, "query": { _ = list.query }]
    }

    private func told(_ reads: [String: () -> Void], by body: () async -> Void) async -> [String] {
        let told = Told()
        for (name, read) in reads { withObservationTracking(read) { told.add(name) } }
        await body()
        return told.names
    }

    private static func counts(unread: Int, revision: String) -> SessionListCounts {
        SessionListCounts(total: 9, machine: ["mac": 9], project: [:], group: [:], state: ["unread": unread], revision: revision)
    }

    /// The regression: an empty delta (`rows=0`) still told whoever draws the counts, as their revision had moved.
    @Test(arguments: [false, true]) func anEmptyDeltaTellsNobody(legacy: Bool) async throws {
        let rows = (0..<20).map { Self.session("s\($0)") }
        let list = window({ Page(sessions: [], remove: [], hasMore: false, nextCursor: nil, revision: "r1", total: 20,
                                 counts: legacy ? nil : Self.counts(unread: 2, revision: "r1")) },
                          rows: rows, counts: legacy ? nil : Self.counts(unread: 2, revision: "r0"))
        await list.select(SessionListQuery(legacy: legacy))
        #expect(list.complete == legacy && list.revision == "r0")
        let generation = list.countsGeneration
        list.changed = { _ in Issue.record("an empty delta lands nothing") }
        list.changedRows = { _ in Issue.record("an empty delta lands nothing") }
        list.changedCopy = { _ in Issue.record("an empty delta lands nothing") }

        #expect(await told(observed(list)) { await list.synchronize() } == [])
        #expect(list.revision == "r1")
        if !legacy {
            #expect(list.counts == Self.counts(unread: 2, revision: "r1"), "the counts are the answer's, its revision too")
            #expect(list.countsGeneration == generation + 1, "and a new snapshot for whoever adjusts them")
        }
    }

    /// A row sent again as it is held is no change either.
    @Test(arguments: [false, true]) func aDeltaOfTheSameRowsTellsNobody(legacy: Bool) async throws {
        let rows = (0..<20).map { Self.session("s\($0)") }
        let list = window({ Page(sessions: [rows[3], rows[7]], remove: [], hasMore: false, nextCursor: nil, revision: "r1", total: 20) }, rows: rows)
        await list.select(SessionListQuery(legacy: legacy))
        list.changedRows = { _ in Issue.record("nothing changed") }
        list.changedCopy = { _ in Issue.record("nothing changed") }
        #expect(await told(observed(list)) { await list.synchronize() } == [])
        #expect(list.revision == "r1")
    }

    @Test func countsThatMovedAreTold() async throws {
        let rows = (0..<3).map { Self.session("s\($0)") }
        let list = window({ Page(sessions: [], remove: [], hasMore: false, nextCursor: nil, revision: "r1", total: 3,
                                 counts: Self.counts(unread: 3, revision: "r1")) }, rows: rows, counts: Self.counts(unread: 2, revision: "r0"))
        await list.load()
        #expect(await told(observed(list)) { await list.synchronize() } == ["counts"])
        #expect(list.counts?.state["unread"] == 3)
    }

    // MARK: A complete copy's delta

    @Test func aCompleteCopyHandsOnOnlyWhatItsDeltaTouched() async throws {
        let rows = (0..<6).map { Self.session("s\($0)") }
        let list = window({ Page(sessions: [Self.stepped(rows[1], 1), rows[2], Self.session("new")], remove: [#"["mac","s4"]"#],
                                 hasMore: false, nextCursor: nil, revision: "r1", total: 6) }, rows: rows)
        await list.select(SessionListQuery(legacy: true))
        var touched: [[String]] = []
        list.changed = { _ in Issue.record("a complete copy's delta hands on every row") }
        list.changedCopy = { touched.append($0.map(\.sessionID)) }
        await list.synchronize()
        #expect(touched == [["s1", "new", "s4"]], "changed, new, and gone")
        #expect(list.rows.map(\.sessionID) == ["s0", "s1", "s2", "s3", "s5", "new"] && list.total == 6)
    }

    /// The hub's own list, wired as the app wires it, over its HTTP answers: one row's step on "mac" changes that row, and
    /// "nas" keeps what the app holds for it until a delta touches it.
    @Test func theHubsCompleteListLandsOneComputersDelta() async throws {
        let hub = FakeHub()
        let model = await app()
        let link = HubLink(group: "", config: hub.client.config, pins: PinsStore(deps: .init(api: { nil }, report: { _ in }, suffix: "")))
        link.transportForTests = hub.client.transport
        link.received(HubHello(features: ["sessions_list"]))
        func row(_ id: String, _ machine: String, _ text: String) -> String {
            #"{"machine_id":"\#(machine)","session_id":"\#(id)","title":"\#(id)","status":"working","state":"working","last_text":"\#(text)"}"#
        }
        hub.on("GET", "/api/v1/sessions") { request in
            let rows = request.query["since"] == nil ? [row("a0", "mac", "old"), row("a1", "mac", "old"), row("b0", "nas", "old")]
                : [row("a1", "mac", "new")]
            let revision = request.query["since"] == nil ? "r0" : "r1"
            return Data(#"{"sessions":[\#(rows.joined(separator: ","))],"remove":[],"has_more":false,"revision":"\#(revision)","total":3}"#.utf8)
        }
        let list = model.sessionLists.list(link, model: model)
        defer { list.cancel() }
        await list.select(SessionListQuery(legacy: true))
        #expect(list.complete && model.sessionsByMachine[mac]?.count == 2 && model.sessionsByMachine[nas]?.count == 1)
        model.patchSession(SessionKey(group: "", machineID: "nas", sessionID: "b0")) { $0.lastText = "mine" }

        await list.synchronize()
        #expect(list.revision == "r1" && hub.sent("GET", "/api/v1/sessions").count == 2)
        #expect(model.sessionsByMachine[mac]?.map(\.lastText) == ["old", "new"])
        #expect(model.sessionsByMachine[nas]?.map(\.lastText) == ["mine"], "no row of it was looked at")
    }

    /// Landing the computers a delta touched ends where landing the whole collection does, and leaves the others alone.
    @Test func landingTheTouchedComputersEndsWhereLandingEveryOneWould() async throws {
        let macs = (0..<8).map { Self.session("a\($0)") } + [Self.session("chat", extra: #","assistant":true"#)]
        let others = (0..<8).map { Self.session("b\($0)", machine: "nas") }
        var next = macs + others
        next[2] = Self.stepped(next[2], 1)
        next[8] = Self.stepped(next[8], 2)
        next.remove(at: 5)
        next.append(Self.session("new"))

        let whole = await app(), touched = await app()
        for model in [whole, touched] { model.landCompleteSessionList(macs + others, group: "") }
        whole.landCompleteSessionList(next, group: "")
        let untouched = touched.sessionsByMachine[nas]
        touched.landCompleteSessionList(next, group: "", computers: [mac])
        #expect(touched.sessionsByMachine == whole.sessionsByMachine && touched.sessionsByMachine[nas] == untouched)
        #expect(touched.sessionIndex == whole.sessionIndex && touched.badges == whole.badges)
        #expect(touched.goingAgents == whole.goingAgents && touched.assistantLists == whole.assistantLists)

        // The last row of a computer went: the computer is empty, not forgotten.
        touched.landCompleteSessionList(next.filter { $0.machineID == "mac" }, group: "", computers: [nas])
        #expect(touched.sessionsByMachine[nas] == [] && touched.sessionsByMachine[mac] == whole.sessionsByMachine[mac])
    }

    /// Another assistant's chat is open on a computer the delta did not touch (#8748): neither it nor its computer's
    /// other rows go, and the next landing of that computer still keeps it.
    @Test func anOpenChatOnAnUntouchedComputerKeepsItsRow() async throws {
        let model = await app()
        let open = Self.session("open", machine: "nas", extra: #","manager":"other""#)
        let mate = Self.session("mate", machine: "nas", extra: #","manager":"main""#)
        let mine = Self.session("mine", extra: #","manager":"main""#)
        model.applySessions([mac: [mine], nas: [open, mate]])
        model.visibleSession = open.key
        model.landCompleteSessionList([mine, mate], group: "", manager: "main")
        #expect(Set(model.sessionsByMachine[nas]?.map(\.sessionID) ?? []) == ["open", "mate"])
        let kept = model.retainedSessionKeys
        #expect(kept == [open.key])
        model.landCompleteSessionList([Self.stepped(mine, 1), mate], group: "", manager: "main", computers: [mac])
        #expect(Set(model.sessionsByMachine[nas]?.map(\.sessionID) ?? []) == ["open", "mate"])
        #expect(model.latest(mine.key)?.lastText == "step 1" && model.retainedSessionKeys == kept)
    }

    // MARK: What each landing and hint looks through

    /// The children of an open chat come from the few rows that stand under another, kept between landings.
    @Test func foldedChildrenFollowEveryLanding() async throws {
        let model = await app()
        let parent = Self.session("parent")
        func child(_ id: String, _ state: String = "working") -> Session { Self.session(id, state: state, extra: #","folded_under":"parent""#) }
        let orphan = Self.session("orphan", extra: #","is_subagent":true,"parent_session_id":"parent""#)
        func expected() -> [Session] { ChildSessions.children(of: parent.key, in: model.sessionsNow) }
        let plain = (0..<5).map { Self.session("p\($0)") }
        for rows in [[parent] + plain, [parent, child("c1")] + plain, [parent, child("c1"), child("c2"), orphan] + plain,
                     [parent, Self.stepped(child("c1"), 1), child("c2", "idle"), orphan] + plain, [parent, child("c2", "idle")] + plain] {
            model.applySessions([mac: rows])
            #expect(model.everyFoldedChild(parent.key) == expected())
            #expect(Set(model.everyFoldedChild(parent.key).map(\.sessionID)) == Set(rows.filter(ChildSessions.folds).map(\.sessionID)))
        }
        #expect(model.everyFoldedChild(plain[0].key).isEmpty)
    }
}

private nonisolated final class Told: @unchecked Sendable {
    private let lock = NSLock()
    private var all: [String] = []
    func add(_ name: String) { lock.withLock { all.append(name) } }
    var names: [String] { lock.withLock { all.sorted() } }
}
