import XCTest
@testable import Persona
import PersonaWire

/// Replays the shared fixture spec/fixtures/needs-you/cases.json as the app reads it: the Agents tab's Needs You is one
/// row per session that waits for the user (its cards under it), the section and the filter list those rows, and the
/// badge counts the rows `expected.badge_rows` names, which leave out the muted agents, quiet tasks' agents,
/// directory-hidden sessions and sessions whose only cards are held; the section's header and the filter count
/// `expected.header`. A case marked as iOS's known difference (`known_differences.ios`) is asserted at today's value;
/// a mark on any client must name a decision and change what that client is asserted at. iOS has no mark now: the
/// header and filter count the badge's rows (D6) and held questions count nowhere (D11). With the counts report switch
/// on (spec/fixtures/counts/README.md, "Lane reports"), each case's badge and header, with their rows, also go to the
/// iOS lane's report.
@MainActor
final class AgentsNeedsYouFixtureTests: XCTestCase {
    private static let repo = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
    /// The clients that replay the fixture, the only names a known difference may carry (the fixture's README).
    private static let lanes: Set<String> = ["android", "ios"]

    private struct Fixture: Decodable {
        var version: Int
        var cases: [Case]
    }

    private struct Case: Decodable {
        var name: String
        var input: Input
        var expected: Expected
        var knownDifferences: [String: Difference]?

        enum CodingKeys: String, CodingKey {
            case name, input, expected
            case knownDifferences = "known_differences"
        }
    }

    private struct Input: Decodable {
        var sessions: [Session]
        var interactions: [Interaction]
        var mutes: Pins
        var quiet: [String]
    }

    private struct Expected: Decodable, Equatable {
        var rows: [Row]
        var badgeRows: [Row]
        var badge: Int
        /// What the section's header and the Needs You filter show.
        var header: Int

        enum CodingKeys: String, CodingKey {
            case rows, badge, header
            case badgeRows = "badge_rows"
        }
    }

    /// One client's known difference: the decision that settles it, and today's values for the keys of `expected` it
    /// replaces.
    private struct Difference: Decodable {
        var decision: String
        var why: String
        var replace: Replace
    }

    private struct Replace: Decodable {
        var rows: [Row]?
        var badgeRows: [Row]?
        var badge: Int?
        var header: Int?

        enum CodingKeys: String, CodingKey {
            case rows, badge, header
            case badgeRows = "badge_rows"
        }
    }

    private struct Row: Codable, Equatable {
        var id: String
        var cards: [String]
    }

    /// One line of the iOS lane's report: what a surface shows for a case, and its rows.
    private struct ReportLine: Encodable {
        var lane = "ios"
        var fixture = "needs-you"
        var name: String
        var surface: String
        var value: Int
        var keys: [Row]

        enum CodingKeys: String, CodingKey {
            case lane, fixture, surface, value, keys
            case name = "case"
        }
    }

    /// Writes the iOS lane's report, `<directory>/ios.jsonl`, when the counts report switch is on: `PERSONA_COUNTS_REPORT`
    /// in the test's environment (`TEST_RUNNER_PERSONA_COUNTS_REPORT` for xcodebuild), a directory relative to the
    /// repository root or absolute.
    private static func report(_ lines: [ReportLine]) throws {
        guard let path = ProcessInfo.processInfo.environment["PERSONA_COUNTS_REPORT"], !path.isEmpty else { return }
        let directory = path.hasPrefix("/") ? URL(fileURLWithPath: path) : repo.appending(path: path)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        let text = try lines.map { String(decoding: try encoder.encode($0), as: UTF8.self) + "\n" }.joined()
        try Data(text.utf8).write(to: directory.appending(path: "ios.jsonl"), options: .atomic)
    }

    /// What iOS is asserted at for `c`: its `expected`, with iOS's known difference applied. Fails a mark that names no
    /// decision, names a client that does not replay the fixture, or changes nothing.
    private static func wanted(_ c: Case) -> Expected {
        var want = c.expected
        for (lane, mark) in c.knownDifferences ?? [:] {
            XCTAssertTrue(lanes.contains(lane), "\(c.name): known difference for \(lane), which does not replay the fixture")
            let number = mark.decision.dropFirst()
            XCTAssertTrue(mark.decision.hasPrefix("D") && !number.isEmpty && number.allSatisfy(\.isASCII) && number.allSatisfy(\.isNumber),
                          "\(c.name): \(lane)'s known difference names no decision")
            XCTAssertFalse(mark.why.isEmpty, "\(c.name): \(lane)'s known difference does not say why")
            var today = c.expected
            if let rows = mark.replace.rows { today.rows = rows }
            if let rows = mark.replace.badgeRows { today.badgeRows = rows }
            if let badge = mark.replace.badge { today.badge = badge }
            if let header = mark.replace.header { today.header = header }
            XCTAssertNotEqual(today, c.expected, "\(c.name): \(lane)'s known difference changes nothing")
            if lane == "ios" { want = today }
        }
        return want
    }

    func testEveryCaseCountsSessionsNotCards() throws {
        let data = try Data(contentsOf: Self.repo.appending(path: "spec/fixtures/needs-you/cases.json"))
        let fixture = try JSON.decoder.decode(Fixture.self, from: data)
        XCTAssertEqual(fixture.version, 1)
        XCTAssertGreaterThanOrEqual(fixture.cases.count, 16)
        var lines: [ReportLine] = []
        for c in fixture.cases {
            let i = c.input
            let want = Self.wanted(c)
            // As AppModel holds them: each session's own row for the cards and their places (`sessionIndex`), and the
            // lists' rows with side sessions folded under their parents (`allSessions`, from a hub that folds them).
            let byKey = Dictionary(i.sessions.map { ($0.key, $0) }, uniquingKeysWith: { a, _ in a })
            let listed = SideFold.fold(i.sessions, groups: [""]).listed
            let pending = i.interactions.sorted { ($0.createdAt ?? .distantPast) < ($1.createdAt ?? .distantPast) }
            let waiting = AgentsNeedsYou.waiting(listed)
            // The Needs You filter matches the same sessions in the list, whose rows leave the directory-hidden ones out
            // and fold sides and children under their parents (`AgentListProjection.preparedSessions`).
            let shown = ChildSessions.fold(SideFold.fold(i.sessions.filter { $0.hiddenByDirectory != true }, groups: [""]).listed)
            XCTAssertEqual(waiting.map(\.key), shown.filter { !$0.assistant && AgentFilter.needsYou.matches($0) }.map(\.key),
                           "\(c.name): the Needs You filter's sessions")
            let rows = AgentsNeedsYou.rows(cards: AgentsNeedsYou.cards(pending, session: { byKey[$0] }), waiting: waiting)
            let sectionRows = rows.map { Row(id: $0.id, cards: $0.cards.map(\.id)) }
            XCTAssertEqual(sectionRows, want.rows, c.name)
            func place(_ key: SessionKey) -> TabBadges.Place {
                TabBadges.place(key, session: byKey[key], quiet: i.quiet.contains(AppModel.pinKey(session: key)), mutes: i.mutes)
            }
            // The section's header and the Needs You filter count the rows the badge counts (`ChatsView.agentList`,
            // `lookup.needsYou`): muted agents, quiet tasks' agents and sessions whose only cards are held are left out
            // (D6, D11); those rows stay listed above.
            let header = AgentsNeedsYou.counted(rows, session: { byKey[$0] }, place: place).count
            XCTAssertEqual(header, want.header, "\(c.name): header")
            // As countBadges counts it: every pending card but a directory-hidden session's (`directoryVisibleInteractions`;
            // the Persona tab's cards are its own place), every waiting session.
            let visible = pending.filter { byKey[$0.sessionKey]?.hiddenByDirectory != true }
            let counted = AgentsNeedsYou.rows(cards: visible, waiting: waiting)
            // The rows `AgentsNeedsYou.badge` counts.
            let badgeRows = AgentsNeedsYou.counted(counted, session: { byKey[$0] }, place: place)
                .map { Row(id: $0.id, cards: $0.cards.map(\.id)) }
            let badge = AgentsNeedsYou.badge(counted, session: { byKey[$0] }, place: place)
            XCTAssertEqual(badgeRows, want.badgeRows, "\(c.name): badge rows")
            XCTAssertEqual(badge, want.badge, "\(c.name): badge")
            lines.append(ReportLine(name: c.name, surface: "agents_tab", value: badge, keys: badgeRows))
            lines.append(ReportLine(name: c.name, surface: "agents_section", value: header, keys: sectionRows))
        }
        try Self.report(lines)
    }

    // MARK: - Uncounted groups and By Status counts

    private static func fixtureCases() throws -> [Case] {
        let data = try Data(contentsOf: repo.appending(path: "spec/fixtures/needs-you/cases.json"))
        return try JSON.decoder.decode(Fixture.self, from: data).cases
    }

    private static func caseNamed(_ name: String) throws -> Case {
        try XCTUnwrap(try fixtureCases().first { $0.name == name }, "no needs-you case \(name)")
    }

    /// The rows `c` replays with `mutes` and `quiet` (default: its own input), and the two rules the section's groups
    /// read: where the tab badge puts a row (`place`), and whether the row is explicitly muted — the agent itself or
    /// its space, unless allowed back on (`TabBadges.place` with no quiet task's agent, which answers `.quiet` first).
    private static func replay(_ c: Case, mutes: Pins? = nil, quiet: [String]? = nil)
        -> (rows: [AgentsNeedsYou.Row], byKey: [SessionKey: Session], place: (SessionKey) -> TabBadges.Place,
            muted: (SessionKey) -> Bool) {
        let i = c.input
        let mutes = mutes ?? i.mutes
        let quietKeys = quiet ?? i.quiet
        let byKey = Dictionary(i.sessions.map { ($0.key, $0) }, uniquingKeysWith: { a, _ in a })
        let listed = SideFold.fold(i.sessions, groups: [""]).listed
        let pending = i.interactions.sorted { ($0.createdAt ?? .distantPast) < ($1.createdAt ?? .distantPast) }
        let rows = AgentsNeedsYou.rows(cards: AgentsNeedsYou.cards(pending, session: { byKey[$0] }), waiting: AgentsNeedsYou.waiting(listed))
        func place(_ key: SessionKey) -> TabBadges.Place {
            TabBadges.place(key, session: byKey[key], quiet: quietKeys.contains(AppModel.pinKey(session: key)), mutes: mutes)
        }
        func muted(_ key: SessionKey) -> Bool {
            TabBadges.place(key, session: byKey[key], quiet: false, mutes: mutes) == .muted
        }
        return (rows, byKey, place, muted)
    }

    private static func groups(_ c: Case, mutes: Pins? = nil, quiet: [String]? = nil) -> AgentsNeedsYou.Groups {
        let r = replay(c, mutes: mutes, quiet: quiet)
        return AgentsNeedsYou.groups(r.rows, session: { r.byKey[$0] }, place: r.place, muted: r.muted)
    }

    /// The uncounted groups: an explicitly muted row goes to Muted even when it is also a quiet task's agent or waits
    /// only on held cards, as the hub's `badgeWhy` orders the reasons; quiet and held rows that are not muted go to
    /// Assistant is looking, and the rows the badge counts are counted.
    func testNeedsYouGroupsPutMutedFirstThenQuietAndHeld() throws {
        // s1 muted itself, s2 in a muted space, s3 allowed back on in that space, s4 a quiet task's agent, s5 plain.
        let mutedAndQuiet = try Self.caseNamed("muted_and_quiet_agents_are_rows_but_not_on_the_badge")
        let g = Self.groups(mutedAndQuiet)
        XCTAssertEqual(g.counted.map(\.id), ["agent:studio/s3", "agent:macbook/s5"], "counted rows are the badge's")
        XCTAssertEqual(g.muted.map(\.id), ["agent:studio/s1", "agent:studio/s2"], "the muted agent and the muted space's")
        XCTAssertEqual(g.looking.map(\.id), ["agent:macbook/s4"], "a quiet task's agent that is not muted")
        XCTAssertEqual(g.counted.count, mutedAndQuiet.expected.badge)

        // A quiet task's agent that is also muted stays Muted: `TabBadges.place` answers `.quiet` for it, so the mute
        // is read on its own.
        let quiet = try Self.caseNamed("a_quiet_tasks_card_is_a_row_but_not_on_the_badge")
        var quietMutes = quiet.input.mutes
        quietMutes.sessions = ["macbook/q"]
        let quietRun = Self.replay(quiet, mutes: quietMutes)
        let quietKey = try XCTUnwrap(quietRun.rows.first { $0.id == "agent:macbook/q" }?.key)
        XCTAssertEqual(quietRun.place(quietKey), .quiet, "the badge's place answers quiet first")
        XCTAssertTrue(quietRun.muted(quietKey), "the mute is still explicit")
        let quietMuted = Self.groups(quiet, mutes: quietMutes)
        XCTAssertEqual(quietMuted.counted.map(\.id), ["agent:macbook/p"])
        XCTAssertEqual(quietMuted.muted.map(\.id), ["agent:macbook/q"], "muted and quiet goes to Muted")
        XCTAssertTrue(quietMuted.looking.isEmpty)
        let quietPlain = Self.groups(quiet)
        XCTAssertEqual(quietPlain.counted.map(\.id), ["agent:macbook/p"])
        XCTAssertTrue(quietPlain.muted.isEmpty)
        XCTAssertEqual(quietPlain.looking.map(\.id), ["agent:macbook/q"], "quiet alone goes to Assistant is looking")

        // A held card's session that is also muted stays Muted; without the mute it is Assistant is looking.
        let held = try Self.caseNamed("a_held_card_is_listed_but_counts_nowhere")
        var heldMutes = held.input.mutes
        heldMutes.sessions = ["studio/d"]
        let heldMuted = Self.groups(held, mutes: heldMutes)
        XCTAssertTrue(heldMuted.counted.isEmpty)
        XCTAssertEqual(heldMuted.muted.map(\.id), ["agent:studio/d"], "muted and held goes to Muted")
        XCTAssertTrue(heldMuted.looking.isEmpty)
        let heldPlain = Self.groups(held)
        XCTAssertTrue(heldPlain.counted.isEmpty && heldPlain.muted.isEmpty)
        XCTAssertEqual(heldPlain.looking.map(\.id), ["agent:studio/d"], "held alone goes to Assistant is looking")

        // A held card beside one handed to the user counts, and an ordinary row counts.
        let handed = try Self.caseNamed("a_handed_card_beside_a_held_one_counts")
        let handedGroups = Self.groups(handed)
        XCTAssertEqual(handedGroups.counted.map(\.id), ["agent:studio/m"])
        XCTAssertTrue(handedGroups.muted.isEmpty && handedGroups.looking.isEmpty)
        let plain = try Self.caseNamed("cards_of_one_session_are_one_row")
        let plainGroups = Self.groups(plain)
        XCTAssertEqual(plainGroups.counted.map(\.id), ["agent:studio/s1"])
        XCTAssertTrue(plainGroups.muted.isEmpty && plainGroups.looking.isEmpty)
    }

    /// By Status counts its Needs you rows as the badge does and does not draw the old all-row `needs` phase section
    /// beside the Needs you section: the case with five rows shows one count (2, not 5). In the Needs you scope
    /// (All and Needs you) the phase bucket keeps no ordinary waiting row, with or without a Needs you row; searching
    /// keeps every phase row.
    func testByStatusCountsMatchTheBadgeAndDropTheAllRowPhaseTotal() throws {
        for c in try Self.fixtureCases() {
            let want = Self.wanted(c)
            let r = Self.replay(c)
            let g = AgentsNeedsYou.groups(r.rows, session: { r.byKey[$0] }, place: r.place, muted: r.muted)
            let badge = AgentsNeedsYou.badge(r.rows, session: { r.byKey[$0] }, place: r.place)
            XCTAssertEqual(g.counted.count, want.header, "\(c.name): the Needs you section's header counts the counted rows")
            XCTAssertEqual(g.counted.count, want.badge, "\(c.name): By Status's Needs you count equals the badge")
            XCTAssertEqual(g.counted.count, badge, "\(c.name): the badge counts the same rows")
            XCTAssertEqual(want.header, want.badge, "\(c.name): header and badge agree")
            let waiting = AgentsNeedsYou.waiting(SideFold.fold(c.input.sessions, groups: [""]).listed)
            XCTAssertTrue(AgentsNeedsYou.stateNeedsPhaseRows(waiting, needsYou: r.rows, query: "", inNeedsYouScope: true).isEmpty,
                          "\(c.name): non-search needs phase keeps no ordinary waiting row, with or without a Needs you row")
            XCTAssertTrue(AgentsNeedsYou.stateNeedsPhaseRows(waiting, needsYou: [], query: "", inNeedsYouScope: true).isEmpty,
                          "\(c.name): an empty Needs you scope still keeps no ordinary waiting row")
            XCTAssertEqual(AgentsNeedsYou.stateNeedsPhaseRows(waiting, needsYou: r.rows, query: "needle", inNeedsYouScope: true).map(\.key),
                           waiting.map(\.key), "\(c.name): searching keeps the needs phase rows")
        }

        // The case the review named: five rows, two counted; By Status shows 2, never the old 5-row phase total.
        let c = try Self.caseNamed("muted_and_quiet_agents_are_rows_but_not_on_the_badge")
        let r = Self.replay(c)
        XCTAssertEqual(r.rows.count, 5)
        XCTAssertEqual(Self.groups(c).counted.count, 2)
        let waiting = AgentsNeedsYou.waiting(SideFold.fold(c.input.sessions, groups: [""]).listed)
        XCTAssertTrue(AgentsNeedsYou.stateNeedsPhaseRows(waiting, needsYou: r.rows, query: "", inNeedsYouScope: true).isEmpty,
                      "By Status does not draw the 5-row needs phase bucket beside the Needs you section")
        XCTAssertEqual(AgentsNeedsYou.stateNeedsPhaseRows(waiting, needsYou: r.rows, query: "weather", inNeedsYouScope: true).map(\.key),
                       waiting.map(\.key), "search still draws the needs phase bucket")

        // By Status applies that rule only in the Needs you scope and counts residual rows from the loaded list, so
        // the old all-row total is gone from the view, a paged hub's global Needs you total cannot leak in, and the
        // other quick filters (Feishu, Terminal, Working, Unread, Waiting in the background) keep their phase rows.
        let byState = try String(contentsOf: Self.repo.appending(path: "apple/Persona/Views/Chats/AgentsListByState.swift"), encoding: .utf8)
        XCTAssertTrue(byState.contains("let inNeedsYouScope = AgentsNeedsYou.inNeedsYouScope(quick)"))
        XCTAssertTrue(byState.contains("AgentsNeedsYou.stateNeedsPhaseRows(b.rows, needsYou: needsYou, query: query,"))
        XCTAssertTrue(byState.contains("inNeedsYouScope: inNeedsYouScope"))
        XCTAssertTrue(byState.contains("let loadedNeedsCount = isNeedsPhase && inNeedsYouScope && query.isEmpty"))
        XCTAssertTrue(byState.contains("loadedNeedsCount ? counted : stateSectionCount(b.key, loaded: counted)"))
        let listView = try String(contentsOf: Self.repo.appending(path: "apple/Persona/Views/Chats/AgentsListView.swift"), encoding: .utf8)
        XCTAssertTrue(listView.contains("let needsYou = AgentsNeedsYou.inNeedsYouScope(quick) ? waiting : []"))
    }

    /// By Status keeps only hidden `needs` phase rows that the Needs you section does not show: ordinary waiting rows
    /// it lists (counted, muted or looking) leave the phase bucket; a hidden session kept by Show hidden sessions stays,
    /// with or without a Needs you row; a folded child's card is represented by its parent's row; a fully
    /// supervisor-held session never reappears; searching and the other quick filters keep every phase row.
    func testStateNeedsPhaseRowsKeepOnlyRowsNotShownByTheNeedsYouSection() throws {
        // (a) All waiting rows the section lists, counted, muted or looking: nothing stays in a second Needs you bucket.
        let mutedAndQuiet = try Self.caseNamed("muted_and_quiet_agents_are_rows_but_not_on_the_badge")
        let mqRun = Self.replay(mutedAndQuiet)
        let mqWaiting = AgentsNeedsYou.waiting(SideFold.fold(mutedAndQuiet.input.sessions, groups: [""]).listed)
        XCTAssertEqual(mqWaiting.count, 5)
        let mqGroups = Self.groups(mutedAndQuiet)
        XCTAssertEqual(mqGroups.counted.count, 2, "2 counted, 2 muted, 1 looking")
        XCTAssertEqual(mqGroups.muted.count, 2)
        XCTAssertEqual(mqGroups.looking.count, 1)
        XCTAssertTrue(AgentsNeedsYou.stateNeedsPhaseRows(mqWaiting, needsYou: mqRun.rows, query: "", inNeedsYouScope: true).isEmpty,
                      "rows the section lists leave the needs phase bucket")
        XCTAssertTrue(AgentsNeedsYou.stateNeedsPhaseRows(mqWaiting, needsYou: [], query: "", inNeedsYouScope: true).isEmpty,
                      "ordinary waiting rows leave the bucket even with no Needs you row")

        // (b) Show hidden sessions keeps an unpinned hidden waiting session in the list, which never gets a Needs you
        // row: the visible waiting row leaves the bucket, the hidden session stays visible, with or without a row.
        let hidden = try Self.caseNamed("a_directory_hidden_card_counts_nowhere")
        let hiddenRun = Self.replay(hidden)
        XCTAssertEqual(hiddenRun.rows.map(\.id), ["agent:studio/v"], "the hidden session has no Needs you row")
        let hiddenSession = try XCTUnwrap(hidden.input.sessions.first { $0.sessionID == "h" })
        for rows in [hiddenRun.rows, []] {
            let residual = AgentsNeedsYou.stateNeedsPhaseRows(hidden.input.sessions, needsYou: rows, query: "", inNeedsYouScope: true)
            XCTAssertEqual(residual.map(\.key), [hiddenSession.key],
                           "only the hidden waiting session stays in the needs phase bucket (needsYou rows: \(rows.count))")
            XCTAssertEqual(residual.map(\.title), ["Scratch"])
        }

        // (c) A folded child's card sits under its parent's row: the child session does not come back in the bucket.
        let child = try Self.caseNamed("a_childs_card_counts_under_its_parent")
        let childRun = Self.replay(child)
        let worker = try XCTUnwrap(child.input.sessions.first { $0.sessionID == "worker" })
        XCTAssertEqual(childRun.rows.map(\.id), ["agent:studio/lead"])
        XCTAssertTrue(AgentsNeedsYou.stateNeedsPhaseRows([worker], needsYou: childRun.rows, query: "", inNeedsYouScope: true).isEmpty,
                      "a folded child's card is represented by its parent's row")
        XCTAssertTrue(AgentsNeedsYou.stateNeedsPhaseRows([worker], needsYou: [], query: "", inNeedsYouScope: true).isEmpty,
                      "a folded child never reappears in the bucket without a Needs you row")

        // (d) A fully supervisor-held session has no Needs you row because it is suppressed: alone or beside other
        // Needs you rows, it never reappears in the needs phase bucket or its count.
        let held = try Self.caseNamed("a_routed_terminal_question_is_held")
        let heldRun = Self.replay(held)
        XCTAssertTrue(heldRun.rows.isEmpty)
        XCTAssertTrue(AgentsNeedsYou.stateNeedsPhaseRows(held.input.sessions, needsYou: heldRun.rows, query: "", inNeedsYouScope: true).isEmpty,
                      "a fully supervisor-held session alone does not reappear in the needs phase bucket")
        XCTAssertTrue(AgentsNeedsYou.stateNeedsPhaseRows(held.input.sessions + mqWaiting, needsYou: mqRun.rows, query: "", inNeedsYouScope: true).isEmpty,
                      "a fully supervisor-held session beside other Needs you rows does not reappear either")

        // (e) Searching returns every phase row unchanged, with or without a Needs you row.
        XCTAssertEqual(AgentsNeedsYou.stateNeedsPhaseRows(mqWaiting, needsYou: mqRun.rows, query: "weather", inNeedsYouScope: true).map(\.key),
                       mqWaiting.map(\.key), "search keeps every phase row")
        XCTAssertEqual(AgentsNeedsYou.stateNeedsPhaseRows(mqWaiting, needsYou: [], query: "weather", inNeedsYouScope: true).map(\.key),
                       mqWaiting.map(\.key), "search keeps every phase row with no Needs you row")
        XCTAssertEqual(AgentsNeedsYou.stateNeedsPhaseRows(held.input.sessions, needsYou: heldRun.rows, query: "terminal", inNeedsYouScope: true).map(\.key),
                       held.input.sessions.map(\.key), "search keeps the supervisor-held phase row unchanged")

        // (f) The Needs you scope is All and Needs you only: the other quick filters (Feishu, Terminal, Working,
        // Unread, Waiting in the background) keep every phase row, so their reachable waiting rows never disappear.
        XCTAssertEqual(AgentFilter.allCases.filter { AgentsNeedsYou.inNeedsYouScope($0) }, [.all, .needsYou])
        for filter in [AgentFilter.unread, .working, .backgroundWaiting, .feishu, .terminal] {
            XCTAssertFalse(AgentsNeedsYou.inNeedsYouScope(filter), "\(filter) is outside the Needs you scope")
            XCTAssertEqual(AgentsNeedsYou.stateNeedsPhaseRows(mqWaiting, needsYou: [], query: "", inNeedsYouScope: AgentsNeedsYou.inNeedsYouScope(filter)).map(\.key),
                           mqWaiting.map(\.key), "\(filter): waiting rows stay in the needs phase bucket")
        }
        XCTAssertEqual(AgentsNeedsYou.stateNeedsPhaseRows(mqWaiting, needsYou: mqRun.rows, query: "", inNeedsYouScope: false).map(\.key),
                       mqWaiting.map(\.key), "outside the Needs you scope no duplicate suppression applies")
        XCTAssertEqual(AgentsNeedsYou.stateNeedsPhaseRows(held.input.sessions, needsYou: [], query: "", inNeedsYouScope: false).map(\.key),
                       held.input.sessions.map(\.key), "outside the Needs you scope the phase bucket keeps its rows as before")
    }
}
