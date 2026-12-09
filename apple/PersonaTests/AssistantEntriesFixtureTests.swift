import XCTest
@testable import Persona
import PersonaWire

/// Replays the shared fixture spec/fixtures/entries/cases.json (#3387) through `AssistantEntries.split`: the iPhone, iPad
/// and Mac action bar splits the same input into Needs You / In Progress / shelved / Parked / Persona reviewing /
/// Finished exactly as the web (`assistant-entries.test.ts`) does since #27118 (#25810 D1: `web_review` and `web_parked`
/// are the web's entries, which the app has too), and the hub's tray for In Progress (`expected.tray`, #25810) gives
/// back its rows and number (`ConversationTrays.running`), as `assistant-tray-fixture.test.ts` checks for the web.
@MainActor
final class AssistantEntriesFixtureTests: XCTestCase {
    private static let repo = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()

    private struct Fixture: Decodable {
        var version: Int
        var cases: [Case]
    }

    private struct Case: Decodable {
        var name: String
        var input: Input
        var expected: Expected
    }

    private struct Input: Decodable {
        var conversation: String
        var main: String?
        var now: String
        var todos: [TodoItem]
        var sessions: [Session]
        var interactions: [Interaction]
        var plans: [String: TaskPlan]
        var feed: [FeedItem]
    }

    private struct Expected: Decodable {
        var needs_you: [String]
        /// Calm To Verify (`user_check`) rows separated from urgent Needs You (#23511, parity with Web).
        var web_verify: [String]?
        /// Persona reviewing's and Parked's rows (#27118), out of the lists Android still puts them in.
        var web_review: [String]?
        var web_parked: [String]?
        /// The tray the hub sorts for the same input (#25810).
        var tray: ConversationTrayEntries?
        var running: [String]
        var shelved: [String]
        var activity: [String: Activity?]?
        /// The In Progress rows that say their supervisor is reviewing them; nil in a case with none.
        var supervisor_review: [String]?
        /// The Finished rows (#10922), newest finished first, and the ones nobody opened yet; nil in a case with none.
        var finished: [String]?
        var finished_new: [String]?
    }

    private struct TrayFixture: Decodable {
        var version: Int
        var cases: [TrayCase]
    }

    /// A case of spec/fixtures/entries/tray: the input and the tray the hub sorts for it, nothing else.
    private struct TrayCase: Decodable {
        var name: String
        var input: Input
        var expected: TrayExpected
    }

    private struct TrayExpected: Decodable {
        var tray: ConversationTrayEntries
    }

    private struct Activity: Decodable {
        var tasks: Int
        var subagents: Int
        var workflows: Int
        var phase: String?
        var progress: String?
    }

    /// The hub's own grouping cases (spec/fixtures/entries/tray/cases.json, #25810, which `assistant-tray-fixture.test.ts`
    /// replays for the web and server/internal/assistant/tray for the manager): the app's split lists each entry's rows as
    /// the hub sorts them, Parked in the hub's groups and every count as the hub's, and the hub's In Progress applied to it
    /// gives the tray's rows, roots and number, a step folded under its root (#27118).
    func testTheTrayCasesSortAndGroupAsTheHub() throws {
        let data = try Data(contentsOf: Self.repo.appending(path: "spec/fixtures/entries/tray/cases.json"))
        let fixture = try JSON.decoder.decode(TrayFixture.self, from: data)
        XCTAssertEqual(fixture.version, 1)
        XCTAssertGreaterThanOrEqual(fixture.cases.count, 9)
        for c in fixture.cases {
            let i = c.input, want = c.expected.tray
            let now = try XCTUnwrap(JSON.parseDate(i.now), c.name)
            let got = AssistantEntries.split(conversation: i.conversation, main: i.main, todos: i.todos, sessions: i.sessions,
                                             interactions: i.interactions, plans: i.plans, feed: i.feed, now: now)
            let parent = { (id: String) in i.todos.first { $0.id == id }?.partOf }
            let keys = { (rows: [ConversationTrayRow]?) in (rows ?? []).map(\.key.rawValue) }
            let running = want.running ?? ConversationTrayEntry(), parked = want.parked ?? ConversationTrayEntry()
            let review = want.review ?? ConversationTrayEntry(), verify = want.verify ?? ConversationTrayEntry()
            let finished = want.finished ?? ConversationTrayEntry()
            // each entry's rows, in the hub's order
            XCTAssertEqual(got.running.map(\.id), keys(running.rows), "\(c.name): In Progress")
            XCTAssertEqual(got.shelved.map(\.id), keys(running.shelved), "\(c.name): shelved")
            XCTAssertEqual(got.verify.map(\.id), keys(verify.rows), "\(c.name): To Verify")
            XCTAssertEqual(got.parked.map(\.id), keys(parked.rows), "\(c.name): Parked")
            XCTAssertEqual(got.review.map(\.id), keys(review.rows), "\(c.name): Persona reviewing")
            XCTAssertEqual(got.reviewUncounted, Set(keys(review.rows?.filter { $0.uncounted == true })), "\(c.name): uncounted reviews")
            XCTAssertEqual(got.finished.map(\.id), keys(finished.rows), "\(c.name): Finished")
            XCTAssertEqual(got.finished.filter(\.fresh).map(\.id), keys(finished.rows?.filter { $0.fresh == true }), "\(c.name): Finished, new")
            // Parked's groups (each row's root, the hub's `root`) and every number but In Progress's, which is the hub's
            let parkedRoots = ActionTrayContent.taskRoots(got.parked.compactMap { if case .task(let id, _, _) = $0 { id } else { nil } },
                                                          parent: parent)
            for row in parked.rows ?? [] where row.key.rawValue.hasPrefix("task:") {
                let id = String(row.key.rawValue.dropFirst("task:".count))
                XCTAssertEqual("task:" + (parkedRoots[id] ?? "?"), row.root?.rawValue ?? row.key.rawValue, "\(c.name): \(id)'s group in Parked")
            }
            var content = ActionTrayContent(got)
            content.groupParked(parent: parent)
            XCTAssertEqual(content.count(.parked), parked.n, "\(c.name): Parked's number")
            XCTAssertEqual(content.count(.review), review.n, "\(c.name): Persona reviewing's number")
            XCTAssertEqual(content.count(.verify), verify.n, "\(c.name): To Verify's number")
            XCTAssertEqual(content.count(.finished), finished.n, "\(c.name): Finished's number")
            XCTAssertNil(content.number(.running), "\(c.name): no number without the hub's tray")
            // the hub's In Progress on the app's entries: its rows, its roots, its number, and one row per group
            let tray = ConversationTray(epoch: ConversationTrayEpoch("e"), rev: 1, entries: want)
            let merged = try XCTUnwrap(ConversationTrays.running(got, tray: tray, parent: parent), c.name)
            XCTAssertEqual(merged.entries.running.map(\.id), keys(running.rows), "\(c.name): the tray's In Progress rows")
            XCTAssertEqual(merged.entries.shelved.map(\.id), keys(running.shelved), "\(c.name): the tray's shelved rows")
            for row in (running.rows ?? []) + (running.shelved ?? []) where row.key.rawValue.hasPrefix("task:") {
                let id = String(row.key.rawValue.dropFirst("task:".count))
                XCTAssertEqual("task:" + (merged.roots[id] ?? "?"), row.root?.rawValue ?? row.key.rawValue, "\(c.name): \(id)'s group")
            }
            XCTAssertEqual(merged.count, running.n, c.name)
            var withTray = ActionTrayContent(merged.entries)
            withTray.runningNumber = merged.count
            withTray.runningRoots = merged.roots
            withTray.foldRunning(parent: parent)
            XCTAssertEqual(withTray.number(.running), running.n, "\(c.name): In Progress's number")
            // one row per group; a step rooted at a shelved task stays its own row, as the app lists shelved tasks only as a count
            let rowKeys = Set(keys(running.rows))
            XCTAssertEqual(withTray.running.map(\.id), keys(running.rows?.filter { $0.root.map { !rowKeys.contains($0.rawValue) } ?? true }),
                           "\(c.name): one row per group")
        }
    }

    func testEveryCaseSplitsAsTheWebAndAndroid() throws {
        let data = try Data(contentsOf: Self.repo.appending(path: "spec/fixtures/entries/cases.json"))
        let fixture = try JSON.decoder.decode(Fixture.self, from: data)
        XCTAssertEqual(fixture.version, 1)
        XCTAssertGreaterThanOrEqual(fixture.cases.count, 13)
        for c in fixture.cases {
            let i = c.input
            let now = try XCTUnwrap(JSON.parseDate(i.now), c.name)
            let got = AssistantEntries.split(conversation: i.conversation, main: i.main, todos: i.todos, sessions: i.sessions,
                                             interactions: i.interactions, plans: i.plans, feed: i.feed, now: now)
            let expectedVerify = c.expected.web_verify ?? []
            let expectedReview = c.expected.web_review ?? []
            let expectedParked = c.expected.web_parked ?? []
            let shared = { (keys: [String]) in keys.filter { !expectedVerify.contains($0) && !expectedReview.contains($0) && !expectedParked.contains($0) } }
            let expectedNeeds = shared(c.expected.needs_you)
            let expectedRunning = shared(c.expected.running)
            XCTAssertEqual(got.needsYou.map(\.id), expectedNeeds, "\(c.name): needs you")
            XCTAssertEqual(got.verify.map(\.id), expectedVerify, "\(c.name): verify")
            XCTAssertEqual(got.running.map(\.id), expectedRunning, "\(c.name): running")
            XCTAssertEqual(got.shelved.map(\.id), shared(c.expected.shelved), "\(c.name): shelved")
            XCTAssertEqual(got.review.map(\.id), expectedReview, "\(c.name): Persona reviewing")
            XCTAssertEqual(got.parked.map(\.id), expectedParked, "\(c.name): Parked")
            XCTAssertEqual(got.finished.map(\.id), c.expected.finished ?? [], "\(c.name): finished")
            XCTAssertEqual(got.finished.filter(\.fresh).map(\.id), c.expected.finished_new ?? [], "\(c.name): finished, new")
            // each thing once, and each count is its rows
            let all = (got.needsYou + got.verify + got.running + got.shelved + got.parked + got.review).map(\.id) + got.finished.map(\.id)
            XCTAssertEqual(Set(all).count, all.count, "\(c.name): a thing in two places: \(all)")
            var content = ActionTrayContent(got)
            content.groupParked { id in i.todos.first { $0.id == id }?.partOf }
            XCTAssertEqual(content.count(.needsYou), expectedNeeds.count, c.name)
            XCTAssertEqual(content.count(.verify), expectedVerify.count, c.name)
            XCTAssertEqual(content.count(.running), expectedRunning.count, c.name)
            XCTAssertNil(content.number(.running), "\(c.name): no number without the hub's tray (#25810 D5)")
            if let review = c.expected.tray?.review { XCTAssertEqual(content.count(.review), review.n, "\(c.name): Persona reviewing's number") }
            if let parked = c.expected.tray?.parked { XCTAssertEqual(content.count(.parked), parked.n, "\(c.name): Parked's number") }
            // the hub's tray for In Progress: its rows (those the app knows), in its order, then the app's own rows it does
            // not list, and its number
            if let hub = c.expected.tray?.running {
                let tray = ConversationTray(epoch: ConversationTrayEpoch("e"), rev: 1, entries: ConversationTrayEntries(running: hub))
                let merged = try XCTUnwrap(ConversationTrays.running(got, tray: tray, parent: { id in i.todos.first { $0.id == id }?.partOf }), c.name)
                let mine = Set((got.running + got.shelved + got.parked + got.review).map(\.id))
                let owners = Set((got.needsYou + got.verify).map(\.id))
                let listed = (hub.rows ?? []).map(\.key.rawValue)
                let known = listed.filter { mine.contains($0) && !owners.contains($0) }
                XCTAssertEqual(merged.entries.running.prefix(known.count).map(\.id), known, "\(c.name): the tray's In Progress rows")
                XCTAssertEqual(merged.count, hub.n, c.name)
                var withTray = ActionTrayContent(merged.entries)
                withTray.runningNumber = merged.count
                withTray.runningRoots = merged.roots
                XCTAssertEqual(withTray.number(.running), hub.n, c.name)
            }
            // Finished counts its new rows only (#25668, the web's): the hub's seen_at, not every row listed
            XCTAssertEqual(content.count(.finished), (c.expected.finished_new ?? []).count, c.name)
            // the badge is the list: grouped by supervising conversation (the main chat folding background rounds), the
            // tray lists every Needs You row once and nothing else (#12974)
            let groups = ActionTrayContent.grouped(content.needsYou, conversation: i.conversation,
                                                   origin: { id in i.todos.first { $0.id == id }?.origin }, title: { _ in nil })
            if !groups.isEmpty {
                XCTAssertEqual(groups.flatMap(\.rows).map(\.id).sorted(), content.needsYou.map(\.id).sorted(), "\(c.name): grouped rows")
            }
            let reviewing = got.running.filter { row in
                guard case .task(let id, let status, _) = row, let todo = i.todos.first(where: { $0.id == id }) else { return false }
                return AssistantEntries.saysSupervisorReview(todo, status: status, now: now)
            }
            // what Android's In Progress says its supervisor is reviewing is under Persona reviewing here (#27118)
            XCTAssertEqual(reviewing.map(\.id), shared(c.expected.supervisor_review ?? []), "\(c.name): In Progress rows saying Supervisor reviewing")
            if let expected = c.expected.activity {
                for row in got.running where expected.keys.contains(row.id) {
                    let sessions: [Session]
                    switch row {
                    case .task(let id, _, _):
                        let bindings = i.todos.first { $0.id == id }?.activeAgents ?? []
                        sessions = bindings.compactMap { binding in
                            i.sessions.first { $0.machineID == binding.machineID && $0.sessionID == binding.sessionID }
                        }
                    case .agent(let agent):
                        sessions = i.sessions.filter { $0.key == agent.key }
                    default: sessions = []
                    }
                    let activity = AssistantTrayActivity(sessions: sessions)
                    guard let value = expected[row.id] ?? nil else {
                        XCTAssertFalse(activity.isActive, "\(c.name): \(row.id) is a real wait")
                        continue
                    }
                    XCTAssertEqual(activity.backgroundTasks, value.tasks, c.name)
                    XCTAssertEqual(activity.subagents, value.subagents, c.name)
                    XCTAssertEqual(activity.workflowCount, value.workflows, c.name)
                    if let phase = value.phase { XCTAssertTrue(activity.workflows.first?.phase?.hasPrefix(phase) == true, c.name) }
                    if let progress = value.progress { XCTAssertEqual(activity.workflows.first?.counts, progress, c.name) }
                }
            }
        }
    }
}
