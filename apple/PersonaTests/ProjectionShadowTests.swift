import Foundation
import Testing
@testable import Persona
import PersonaCore
import PersonaCoreTestSupport
import PersonaWire

#if DEBUG && os(iOS)

/// The DEBUG shadow comparators for Needs You, sidebar chats and To-dos triage: shared-fixture zero-difference
/// replays, injected divergence classification and sanitized mismatch records.
@MainActor struct ProjectionShadowTests {
    // MARK: - Shared helpers

    private static let repo = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()

    private static var utc: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(secondsFromGMT: 0)!
        return calendar
    }

    private func date(_ text: String) throws -> Date {
        try #require(JSON.parseDate(text))
    }

    private actor Recorder<Value: Sendable> {
        var values: [Value] = []
        func report(_ value: Value) { values.append(value) }
        func waitForSummary(_ rule: @escaping @Sendable (Value) -> String) async throws -> [Value] {
            let end = ContinuousClock.now + .seconds(10)
            while ContinuousClock.now < end {
                if values.contains(where: { rule($0).hasPrefix("summary-") }) { return values }
                try await Task.sleep(for: .milliseconds(5))
            }
            return values
        }
    }

    nonisolated private static func mutatedJSON(_ json: String, _ mutate: (inout [String: Any]) -> Void) throws -> String {
        var object = try #require(JSONSerialization.jsonObject(with: Data(json.utf8)) as? [String: Any])
        mutate(&object)
        return String(decoding: try JSONSerialization.data(withJSONObject: object), as: UTF8.self)
    }

    // MARK: - Needs You

    private func needsYouSnapshot(_ input: ContinuityJSON) throws -> NeedsYouShadowSnapshot {
        let sessions = try JSON.decoder.decode([Session].self, from: Data((input["sessions"] ?? .array([])).encoded().utf8))
        let interactions = try JSON.decoder.decode([Interaction].self, from: Data((input["interactions"] ?? .array([])).encoded().utf8))
        let mutes = try JSON.decoder.decode(Pins.self, from: Data((input["mutes"] ?? .object([:])).encoded().utf8))
        let quiet = input["quiet"]?.array?.compactMap(\.string) ?? []
        return NeedsYouShadowSnapshot(sessions: sessions, interactions: interactions, mutes: mutes,
                                      quiet: Set(quiet), multiHub: false)
    }

    @Test func needsYouShadowReplaysAllSharedFixturesWithZeroDifferences() throws {
        let fixtures = try ProjectionFixture.cases(in: "needs-you")
        #expect(fixtures.count >= 18)
        for fixture in fixtures {
            let snapshot = try needsYouSnapshot(fixture.input)
            let raw = try ProjectionFixture.project(fixture.input, fixture.name, using: PersonaCoreProjections.needsYou)
            let coreRaw = try JSONDecoder().decode(NeedsYouCoreProjection.self, from: Data(raw.encoded().utf8))
            let native = NeedsYouComparable(native: snapshot)
            #expect(NeedsYouComparable.differences(native: native, core: NeedsYouComparable(core: coreRaw)) == [],
                    "\(fixture.name): raw fixture comparison")
            let outcome = NeedsYouShadowComparator.compare(snapshot)
            #expect(outcome.compared, "\(fixture.name)")
            #expect(outcome.rules == [], "\(fixture.name): \(outcome.rules)")
        }
    }

    @Test func needsYouShadowClassifiesInjectedDivergences() throws {
        let fixtures = try ProjectionFixture.cases(in: "needs-you")
        let cardsFixture = try #require(fixtures.first { $0.name == "a_quiet_tasks_card_is_a_row_but_not_on_the_badge" })
        let cardsSnapshot = try needsYouSnapshot(cardsFixture.input)
        let cardsJSON = try NeedsYouShadowInput.encode(cardsSnapshot)

        let rowMembership = try Self.mutatedJSON(PersonaCoreProjections.needsYou(inputJSON: cardsJSON)) { object in
            var rows = object["rows"] as? [[String: Any]] ?? []
            rows.removeLast()
            object["rows"] = rows
        }
        let membershipRules = NeedsYouShadowComparator.compare(cardsSnapshot, project: { _ in rowMembership }).rules
        #expect(membershipRules.contains("row-membership"), "\(membershipRules)")

        let rowCards = try Self.mutatedJSON(PersonaCoreProjections.needsYou(inputJSON: cardsJSON)) { object in
            var rows = object["rows"] as? [[String: Any]] ?? []
            rows[0]["cards"] = ["wrong-card"]
            object["rows"] = rows
        }
        let cardRules = NeedsYouShadowComparator.compare(cardsSnapshot, project: { _ in rowCards }).rules
        #expect(cardRules.contains("row-cards"), "\(cardRules)")

        let badgeMembership = try Self.mutatedJSON(PersonaCoreProjections.needsYou(inputJSON: cardsJSON)) { object in
            var rows = object["badge_rows"] as? [[String: Any]] ?? []
            rows.removeAll()
            object["badge_rows"] = rows
        }
        let badgeRules = NeedsYouShadowComparator.compare(cardsSnapshot, project: { _ in badgeMembership }).rules
        #expect(badgeRules.contains("badge-membership"), "\(badgeRules)")

        let badgeCount = try Self.mutatedJSON(PersonaCoreProjections.needsYou(inputJSON: cardsJSON)) { object in
            object["badge"] = 99
            object["header"] = 99
        }
        let countRules = NeedsYouShadowComparator.compare(cardsSnapshot, project: { _ in badgeCount }).rules
        #expect(countRules.contains("badge-count"), "\(countRules)")

        let botFixture = try #require(fixtures.first { $0.name == "waiting_bot_home_chat_counts_beside_ordinary_agents" })
        let botSnapshot = try needsYouSnapshot(botFixture.input)
        let botJSON = try NeedsYouShadowInput.encode(botSnapshot)
        let botHomes = try Self.mutatedJSON(PersonaCoreProjections.needsYou(inputJSON: botJSON)) { object in
            object["bot_homes"] = 99
        }
        let botRules = NeedsYouShadowComparator.compare(botSnapshot, project: { _ in botHomes }).rules
        #expect(botRules.contains("bot-homes"), "\(botRules)")
    }

    @Test func needsYouShadowNamesKnownSchemaGaps() throws {
        let fixture = try #require(try ProjectionFixture.cases(in: "needs-you").first)
        var snapshot = try needsYouSnapshot(fixture.input)
        snapshot.multiHub = true
        #expect(NeedsYouShadowComparator.compare(snapshot).rules == ["multi-hub-gap"])
        snapshot.multiHub = false
        var sessions = snapshot.sessions
        if let index = sessions.indices.first {
            sessions[index].view = AgentView(phase: .idle, reason: nil, counted: false, rank: 1)
            snapshot.sessions = sessions
            #expect(NeedsYouShadowComparator.compare(snapshot).rules == ["agent-view-gap"])
        }
    }

    @Test func needsYouShadowMismatchContainsNoSensitiveContent() throws {
        let session = try JSON.decoder.decode(Session.self, from: Data(#"""
        {"machine_id":"secret-machine","session_id":"secret-user-name","title":"TOP-SECRET-TITLE",
         "cwd":"/Users/alice/private/project","space_name":"Secret Space","state":"needs_you","status":"idle",
         "updated_at":"2026-11-10T08:00:00Z","state_since":"2026-11-10T08:00:00Z"}
        """#.utf8))
        let interaction = try JSON.decoder.decode(Interaction.self, from: Data(#"""
        {"id":"secret-card-id","machine_id":"secret-machine","session_id":"secret-user-name","kind":"question",
         "created_at":"2026-11-10T08:00:00Z","summary":"SECRET-CARD-BODY secret@example.com",
         "questions":[{"question":"Which secret?","options":[{"label":"secret-option"}]}]}
        """#.utf8))
        let snapshot = NeedsYouShadowSnapshot(sessions: [session], interactions: [interaction], mutes: Pins(),
                                              quiet: ["secret-machine/secret-user-name"], multiHub: false)
        let mismatch = NeedsYouShadowMismatch(rule: "row-membership", snapshot: snapshot)
        let description = String(describing: mismatch)
        for secret in ["TOP-SECRET-TITLE", "alice", "secret@example.com", "/Users/", "secret-user-name",
                       "SECRET-CARD-BODY", "secret-card-id", "Secret Space", "secret-option"] {
            #expect(!description.contains(secret), "leaked \(secret) in \(description)")
        }
        #expect(mismatch.domain == "needs_you")
        #expect(mismatch.rule == "row-membership")
        #expect(mismatch.sessions == 1 && mismatch.interactions == 1)
    }

    @Test func needsYouShadowRunsOffMainAndReportsSanitizedErrors() async throws {
        let fixture = try #require(try ProjectionFixture.cases(in: "needs-you").first)
        let snapshot = try needsYouSnapshot(fixture.input)
        let recorder = Recorder<NeedsYouShadowMismatch>()
        let shadow = NeedsYouShadow(report: { value in Task { await recorder.report(value) } }, project: { _ in
            #expect(!Thread.isMainThread)
            throw PersonaCoreProjectionError.emptyResult
        })
        let start = Date()
        shadow.submit(snapshot)
        #expect(Date().timeIntervalSince(start) < 0.1)
        let reports = try await recorder.waitForSummary(\.rule)
        #expect(reports.map(\.rule).contains("core-call-error"), "\(reports.map(\.rule))")
        #expect(reports.contains { $0.rule.hasPrefix("summary-compared-") }, "\(reports.map(\.rule))")
        let description = String(describing: reports)
        for secret in ["示例会话", "machine-a/", "/home/", "TOP-SECRET-TITLE"] {
            #expect(!description.contains(secret))
        }
        // The same snapshot is not compared again.
        let calls = CallCounter()
        let second = NeedsYouShadow(report: { _ in }, project: { _ in
            calls.increment()
            throw PersonaCoreProjectionError.emptyResult
        })
        for _ in 0..<4 { second.submit(snapshot) }
        let end = ContinuousClock.now + .seconds(10)
        while !second.isIdle && ContinuousClock.now < end { try await Task.sleep(for: .milliseconds(5)) }
        #expect(second.isIdle)
        #expect(calls.value == 1)
    }

    @Test func projectionShadowQueueCoalescesDifferentPayloadsToLatest() async throws {
        let fixture = try #require(try ProjectionFixture.cases(in: "needs-you")
            .first { $0.name == "a_session_waiting_in_its_terminal_is_a_row" })
        let base = try needsYouSnapshot(fixture.input)
        func snapshot(_ id: String) -> NeedsYouShadowSnapshot {
            var value = base
            if !value.sessions.isEmpty { value.sessions[0].sessionID = id }
            return value
        }
        let a = snapshot("payload-a")
        let b = snapshot("payload-b")
        let c = snapshot("payload-c")
        let gate = ShadowGate()
        let calls = CallLog()
        let recorder = Recorder<NeedsYouShadowMismatch>()
        let shadow = NeedsYouShadow(report: { value in Task { await recorder.report(value) } }, project: { json in
            let object = try #require(JSONSerialization.jsonObject(with: Data(json.utf8)) as? [String: Any])
            let sessions = object["sessions"] as? [[String: Any]] ?? []
            let id = sessions.first?["session_id"] as? String ?? ""
            if calls.append(id) { gate.waitSync() }
            return try PersonaCoreProjections.needsYou(inputJSON: json)
        })
        shadow.submit(a, token: NeedsYouShadowToken(snapshot: a, revision: 1))
        await gate.waitStarted()
        shadow.submit(b, token: NeedsYouShadowToken(snapshot: b, revision: 2))
        shadow.submit(c, token: NeedsYouShadowToken(snapshot: c, revision: 3))
        gate.open()
        let reports = try await recorder.waitForSummary(\.rule)
        #expect(calls.values == ["payload-a", "payload-c"])
        #expect(reports.map(\.rule) == ["summary-compared-2-mismatches-0"], "\(reports.map(\.rule))")
    }

    // MARK: - Sidebar chats

    private struct SidebarFixtureInput: Decodable {
        var assistant: APIClient.AssistantState
        var conversations: [Session]
        var running: [String]?
        var needs_you: [String]?
        var filed: [String: [String]]?
        var recent_limit: Int?
    }

    private func sidebarSnapshot(_ input: SidebarFixtureInput) -> SidebarChatsShadowSnapshot {
        let a = input.assistant
        var facts = AssistantSidebarGroups.Facts(
            main: a.mainKey(), background: a.backgroundSupervisor, leaders: a.leaders ?? [],
            pinnedIDs: a.pinnedConversations.map(\.conversationId), orthogonal: a.conversationPinsOrthogonal,
            withTasks: a.recentTaskChats == true, order: a.conversationOrder ?? [], groups: a.sidebarGroups,
            recentLimit: AssistantSidebarGroups.recentLimit(placement: input.recent_limit), running: Set(input.running ?? []),
            filedChats: (input.filed ?? [:]).mapValues { Set($0.map { FiledChat(machineID: a.machineID, sessionID: $0) }) },
            assistantMachine: a.machineID)
        if a.conversationPinsOrthogonal { facts.needsYou = Set(input.needs_you ?? []) }
        let all = AssistantLists(input.conversations, group: "").open
        return SidebarChatsShadowSnapshot(conversations: all, facts: facts)
    }

    @Test func sidebarChatsShadowReplaysAllSharedFixturesWithZeroDifferences() throws {
        let fixtures = try ProjectionFixture.cases(in: "sidebar-chats")
        #expect(fixtures.count >= 35)
        for fixture in fixtures {
            let input = try JSON.decoder.decode(SidebarFixtureInput.self, from: Data(fixture.input.encoded().utf8))
            let snapshot = sidebarSnapshot(input)
            let raw = try ProjectionFixture.project(fixture.input, fixture.name, using: PersonaCoreProjections.sidebarChats)
            let coreRaw = try JSONDecoder().decode(SidebarChatsCoreProjection.self, from: Data(raw.encoded().utf8))
            let native = SidebarChatsComparable(native: snapshot)
            #expect(SidebarChatsComparable.differences(native: native, core: SidebarChatsComparable(core: coreRaw)) == [],
                    "\(fixture.name): raw fixture comparison")
            let outcome = SidebarChatsShadowComparator.compare(snapshot)
            #expect(outcome.compared, "\(fixture.name)")
            #expect(outcome.rules == [], "\(fixture.name): \(outcome.rules)")
        }
    }

    @Test func sidebarChatsShadowClassifiesInjectedDivergences() throws {
        let fixtures = try ProjectionFixture.cases(in: "sidebar-chats")
        let fixture = try #require(fixtures.first { $0.name == "attention_three_kinds" })
        let input = try JSON.decoder.decode(SidebarFixtureInput.self, from: Data(fixture.input.encoded().utf8))
        let snapshot = sidebarSnapshot(input)
        let json = try SidebarChatsShadowInput.encode(snapshot)
        let baseline = try PersonaCoreProjections.sidebarChats(inputJSON: json)

        let directions = try Self.mutatedJSON(baseline) { object in
            var values = object["directions"] as? [String] ?? []
            values.append("wrong-direction")
            object["directions"] = values
        }
        #expect(SidebarChatsShadowComparator.compare(snapshot, project: { _ in directions }).rules == ["directions"])

        let pinned = try Self.mutatedJSON(baseline) { object in
            object["pinned"] = ["wrong-pin"]
        }
        #expect(SidebarChatsShadowComparator.compare(snapshot, project: { _ in pinned }).rules == ["pinned"])

        let groups = try Self.mutatedJSON(baseline) { object in
            object["groups"] = [["tag": "wrong", "color": "gray", "chats": ["wrong-chat"]]]
        }
        #expect(SidebarChatsShadowComparator.compare(snapshot, project: { _ in groups }).rules == ["groups"])

        let waiting = try Self.mutatedJSON(baseline) { object in
            var values = object["waiting"] as? [String] ?? []
            values.append("wrong-waiting")
            object["waiting"] = values
        }
        #expect(SidebarChatsShadowComparator.compare(snapshot, project: { _ in waiting }).rules == ["waiting"])

        let recent = try Self.mutatedJSON(baseline) { object in
            object["recent"] = ["wrong-recent"]
        }
        #expect(SidebarChatsShadowComparator.compare(snapshot, project: { _ in recent }).rules == ["recent"])
    }

    @Test func sidebarChatsShadowNamesKnownSchemaGaps() throws {
        let fixture = try #require(try ProjectionFixture.cases(in: "sidebar-chats").first)
        let input = try JSON.decoder.decode(SidebarFixtureInput.self, from: Data(fixture.input.encoded().utf8))
        var snapshot = sidebarSnapshot(input)
        snapshot.outside = ["external": DirectionTree.Direction(id: "external", name: "Outside", external: true)]
        #expect(SidebarChatsShadowComparator.compare(snapshot).rules == ["outside-directions-gap"])

        var withoutOutside = sidebarSnapshot(input)
        withoutOutside.assistantMachine = ""
        #expect(SidebarChatsShadowComparator.compare(withoutOutside).rules == ["missing-assistant-machine-gap"])

        var duplicate = sidebarSnapshot(input)
        duplicate.conversations = duplicate.conversations + duplicate.conversations
        #expect(SidebarChatsShadowComparator.compare(duplicate).rules == ["duplicate-session-gap"])

        // A moved-to-Agents chat that waits on the owner stays on the iPhone while the core leaves it out.
        let moved = try JSON.decoder.decode(Session.self, from: Data(#"""
        {"machine_id":"hub","session_id":"moved","title":"Moved","cwd":"/p","state":"needs_you","status":"idle",
         "listed_in_agents":true,"updated_at":"2026-11-10T08:00:00Z"}
        """#.utf8))
        var listedInAgents = sidebarSnapshot(input)
        listedInAgents.conversations = [moved]
        #expect(SidebarChatsShadowComparator.compare(listedInAgents).rules == ["listed-in-agents-gap"])
    }

    @Test func sidebarChatsShadowMismatchContainsNoSensitiveContent() throws {
        let session = try JSON.decoder.decode(Session.self, from: Data(#"""
        {"machine_id":"secret-machine","session_id":"secret-chat-id","title":"TOP-SECRET-TITLE",
         "cwd":"/Users/alice/private","state":"idle","status":"idle","updated_at":"2026-11-10T08:00:00Z"}
        """#.utf8))
        var facts = AssistantSidebarGroups.Facts()
        facts.assistantMachine = "secret-machine"
        facts.pinnedIDs = ["secret-chat-id"]
        facts.leaders = ["secret-leader"]
        facts.groups = [ConversationGroup(tag: "secret-tag", color: "blue")]
        facts.order = ["secret-chat-id"]
        facts.running = ["secret-chat-id"]
        let snapshot = SidebarChatsShadowSnapshot(conversations: [session], facts: facts)
        let mismatch = SidebarChatsShadowMismatch(rule: "waiting", snapshot: snapshot)
        let description = String(describing: mismatch)
        for secret in ["TOP-SECRET-TITLE", "alice", "/Users/", "secret-chat-id", "secret-machine",
                       "secret-tag", "secret-leader"] {
            #expect(!description.contains(secret), "leaked \(secret) in \(description)")
        }
        #expect(mismatch.domain == "sidebar_chats")
        #expect(mismatch.rule == "waiting")
        #expect(mismatch.conversations == 1)
    }

    @Test func sidebarChatsShadowRunsOffMainAndReportsSanitizedErrors() async throws {
        let fixture = try #require(try ProjectionFixture.cases(in: "sidebar-chats").first)
        let input = try JSON.decoder.decode(SidebarFixtureInput.self, from: Data(fixture.input.encoded().utf8))
        let snapshot = sidebarSnapshot(input)
        let recorder = Recorder<SidebarChatsShadowMismatch>()
        let shadow = SidebarChatsShadow(report: { value in Task { await recorder.report(value) } }, project: { _ in
            #expect(!Thread.isMainThread)
            throw PersonaCoreProjectionError.emptyResult
        })
        let start = Date()
        shadow.submit(snapshot)
        #expect(Date().timeIntervalSince(start) < 0.1)
        let reports = try await recorder.waitForSummary(\.rule)
        #expect(reports.map(\.rule).contains("core-call-error"), "\(reports.map(\.rule))")
        #expect(reports.contains { $0.rule.hasPrefix("summary-compared-") }, "\(reports.map(\.rule))")
        let description = String(describing: reports)
        for secret in ["TOP-SECRET-TITLE", "/Users/", "secret-chat-id"] {
            #expect(!description.contains(secret))
        }
    }

    // MARK: - Triage

    private struct TriageFixtureInput: Decodable {
        var now: String?
        var sessions: [Session]?
        var todo: TodoItem?
        var todos: [TodoItem]?
        var restored_at: String?
        var include_quiet: Bool?
    }

    private func triageSnapshot(_ input: TriageFixtureInput, now: Date, includeQuiet: Bool? = nil) throws -> TriageShadowSnapshot {
        let todos = input.todos ?? (input.todo.map { [$0] } ?? [])
        var restored: [String: Date] = [:]
        if let todo = input.todo, let value = input.restored_at, let at = JSON.parseDate(value) {
            restored[todo.id] = at
        }
        return TriageShadowSnapshot(now: now, sessions: input.sessions ?? [], todos: todos, restored: restored,
                                    views: [:], calendar: Self.utc, includeQuiet: includeQuiet ?? input.include_quiet ?? true)
    }

    private func knownTriageGapRule(_ name: String) -> String? {
        if name.hasPrefix("concern_") { return "known-concern-gap" }
        if name == "parked_unread_pr_open" { return "known-parked-gap" }
        if name == "status_fallback_needs_you" { return "pending-card-state-gap" }
        return nil
    }

    @Test func triageShadowReplaysAllSharedFixturesAndClassifiesKnownGaps() throws {
        // Decision table (triage.json).
        let document = try ContinuityJSON.load(file: Self.repo.appending(path: "spec/fixtures/triage/triage.json"))
        let decisions = try #require(document["cases"]?.array)
        #expect(decisions.count >= 75)
        for item in decisions {
            let name = try #require(item.text("name"))
            let inputJSON = try #require(item["input"])
            let input = try JSON.decoder.decode(TriageFixtureInput.self, from: Data(inputJSON.encoded().utf8))
            let now = try date(try #require(input.now))
            let snapshot = try triageSnapshot(input, now: now)
            let outcome = TriageShadowComparator.compare(snapshot)
            let divergences = outcome.rules.filter { !TriageShadowComparator.scopeRules.contains($0) }
            if let expected = knownTriageGapRule(name) {
                if expected == "pending-card-state-gap" {
                    #expect(outcome.rules.contains(expected), "\(name): \(outcome.rules)")
                } else if !divergences.isEmpty {
                    #expect(divergences.contains(expected), "\(name): \(divergences)")
                }
            } else {
                #expect(divergences == [], "\(name): \(divergences)")
            }
        }
    }

    @Test func triageShadowReplaysGroupsAndRelatedFixtures() throws {
        let groupsDocument = try ContinuityJSON.load(file: Self.repo.appending(path: "spec/fixtures/triage/groups.json"))
        let groupCases = try #require(groupsDocument["cases"]?.array)
        #expect(groupCases.count >= 14)
        for item in groupCases {
            let name = try #require(item.text("name"))
            let inputJSON = try #require(item["input"])
            let input = try JSON.decoder.decode(TriageFixtureInput.self, from: Data(inputJSON.encoded().utf8))
            let now = try date(try #require(input.now))
            let snapshot = try triageSnapshot(input, now: now)
            let outcome = TriageShadowComparator.compare(snapshot)
            let divergences = outcome.rules.filter { !TriageShadowComparator.scopeRules.contains($0) }
            if name.hasPrefix("concern_") {
                if !divergences.isEmpty { #expect(divergences.contains("known-concern-gap"), "\(name): \(divergences)") }
            } else {
                #expect(divergences == [], "\(name): \(divergences)")
            }
        }
        let relatedDocument = try ContinuityJSON.load(file: Self.repo.appending(path: "spec/fixtures/triage/related.json"))
        let relatedCases = try #require(relatedDocument["cases"]?.array)
        #expect(relatedCases.count >= 3)
        for item in relatedCases {
            let name = try #require(item.text("name"))
            let inputJSON = try #require(item["input"])
            let input = try JSON.decoder.decode(TriageFixtureInput.self, from: Data(inputJSON.encoded().utf8))
            let snapshot = try triageSnapshot(input, now: Date(timeIntervalSince1970: 1_800_000_000))
            let outcome = TriageShadowComparator.compare(snapshot)
            let divergences = outcome.rules.filter { !TriageShadowComparator.scopeRules.contains($0) }
            #expect(divergences == [], "\(name): \(divergences)")
        }
    }

    private static func triageProjectInjecting(operation: String, _ mutate: @escaping @Sendable (inout [String: Any]) -> Void) -> @Sendable (String) throws -> String {
        { request in
            let output = try PersonaCoreProjections.triage(inputJSON: request)
            let object = try #require(JSONSerialization.jsonObject(with: Data(request.utf8)) as? [String: Any])
            guard object["operation"] as? String == operation else { return output }
            return try Self.mutatedJSON(output) { value in mutate(&value) }
        }
    }

    @Test func triageShadowClassifiesInjectedDivergences() throws {
        let decisionsDocument = try ContinuityJSON.load(file: Self.repo.appending(path: "spec/fixtures/triage/triage.json"))
        let cases = try #require(decisionsDocument["cases"]?.array)
        let simple = try #require(cases.first { $0.text("name") == "agent_asks_wins" })
        let input = try JSON.decoder.decode(TriageFixtureInput.self, from: Data(try #require(simple["input"]).encoded().utf8))
        let now = try date(try #require(input.now))
        let snapshot = try triageSnapshot(input, now: now)

        let section = TriageShadowComparator.compare(snapshot, project: Self.triageProjectInjecting(operation: "triage") { object in
            object["section"] = "done"
        })
        #expect(section.rules.contains("triage-section"), "\(section.rules)")

        let rule = TriageShadowComparator.compare(snapshot, project: Self.triageProjectInjecting(operation: "triage") { object in
            object["rule"] = "rest"
        })
        #expect(rule.rules.contains("triage-rule"), "\(rule.rules)")

        let last = TriageShadowComparator.compare(snapshot, project: Self.triageProjectInjecting(operation: "triage") { object in
            object["last"] = "1999-01-01T00:00:00.000Z"
        })
        #expect(last.rules.contains("triage-last"), "\(last.rules)")

        let related = TriageShadowComparator.compare(snapshot, project: Self.triageProjectInjecting(operation: "related") { object in
            object["keys"] = ["wrong-key"]
        })
        #expect(related.rules.contains("related-keys"), "\(related.rules)")

        let groupsDocument = try ContinuityJSON.load(file: Self.repo.appending(path: "spec/fixtures/triage/groups.json"))
        let groupCases = try #require(groupsDocument["cases"]?.array)
        let groupCase = try #require(groupCases.first { $0.text("name") == "merges_related" })
        let groupInput = try JSON.decoder.decode(TriageFixtureInput.self, from: Data(try #require(groupCase["input"]).encoded().utf8))
        let groupSnapshot = try triageSnapshot(groupInput, now: try date(try #require(groupInput.now)))

        let groupSections = TriageShadowComparator.compare(groupSnapshot, project: Self.triageProjectInjecting(operation: "groups") { object in
            object["sections"] = ["other": [["wrong-row"]]]
        })
        #expect(groupSections.rules.contains("group-sections"), "\(groupSections.rules)")

        let groupCounts = TriageShadowComparator.compare(groupSnapshot, project: Self.triageProjectInjecting(operation: "groups") { object in
            object["open"] = 999
        })
        #expect(groupCounts.rules.contains("group-counts"), "\(groupCounts.rules)")
    }

    private static func triageProjectMoving(_ member: String, to target: String,
                                             concern: Set<String>) -> @Sendable (String) throws -> String {
        { request in
            let object = try #require(JSONSerialization.jsonObject(with: Data(request.utf8)) as? [String: Any])
            let operation = object["operation"] as? String
            let output = try PersonaCoreProjections.triage(inputJSON: request)
            if operation == "triage" {
                let input = object["input"] as? [String: Any]
                guard let todo = input?["todo"] as? [String: Any],
                      todo["id"] as? String == member else { return output }
                // The injected core moves the member in its single and grouped decisions alike.
                return try Self.mutatedJSON(output) { value in
                    value["section"] = target
                    value["rule"] = target == "done" || target == "just_done" ? "closed" : "rest"
                }
            }
            guard operation == "groups" else { return output }
            return try Self.mutatedJSON(output) { value in
                var sections = value["sections"] as? [String: [[String]]] ?? [:]
                for (key, rows) in sections {
                    var next: [[String]] = []
                    for var row in rows {
                        row.removeAll { $0 == member }
                        if !row.isEmpty { next.append(row) }
                    }
                    if next.isEmpty { sections.removeValue(forKey: key) } else { sections[key] = next }
                }
                sections[target, default: []].append([member])
                value["sections"] = sections
                var open = 0, shelved = 0, finished = 0, cancelled = 0
                for (section, rows) in sections {
                    for row in rows {
                        for id in row {
                            switch section {
                            case "cancelled": cancelled += 1
                            case "shelved": shelved += 1
                            case "done": finished += 1
                            case "just_done": if concern.contains(id) { finished += 1 } else { open += 1 }
                            default: open += 1
                            }
                        }
                    }
                }
                value["open"] = open
                value["shelved"] = shelved
                value["finished"] = finished
                value["cancelled"] = cancelled
            }
        }
    }

    @Test func triageShadowReportsOrdinaryGroupDiffsBesideKnownGapTodos() throws {
        let todos = try JSON.decoder.decode([TodoItem].self, from: Data(#"""
        [
          {"id":"concern-todo","title":"Concern","kind":"concern","created_at":"2026-11-10T08:00:00Z","updated_at":"2026-11-10T08:00:00Z"},
          {"id":"parked-todo","title":"Parked","created_at":"2026-11-10T08:00:00Z","updated_at":"2026-11-10T08:00:00Z","supervision":{"supervisor":"sup","state":"parked"}},
          {"id":"plain-todo","title":"Plain","created_at":"2026-11-10T08:00:00Z","updated_at":"2026-11-10T08:00:00Z"}
        ]
        """#.utf8))
        let snapshot = TriageShadowSnapshot(now: try date("2026-11-10T12:00:00Z"), sessions: [], todos: todos,
                                            restored: [:], views: [:], calendar: Self.utc, includeQuiet: true)

        let ordinary = TriageShadowComparator.compare(
            snapshot, project: Self.triageProjectMoving("plain-todo", to: "done", concern: ["concern-todo"]))
        #expect(ordinary.rules.contains("group-sections"), "\(ordinary.rules)")
        #expect(ordinary.rules.contains("group-counts"), "\(ordinary.rules)")

        let countsOnly = TriageShadowComparator.compare(
            snapshot, project: Self.triageProjectInjecting(operation: "groups") { object in
                object["open"] = (object["open"] as? Int ?? 0) + 1
            })
        #expect(countsOnly.rules.contains("group-counts"), "\(countsOnly.rules)")

        let concernOnly = TriageShadowComparator.compare(
            snapshot, project: Self.triageProjectMoving("concern-todo", to: "done", concern: ["concern-todo"]))
        #expect(concernOnly.rules.contains("known-concern-gap"), "\(concernOnly.rules)")
        #expect(!concernOnly.rules.contains("group-sections"), "\(concernOnly.rules)")
        #expect(!concernOnly.rules.contains("group-counts"), "\(concernOnly.rules)")
    }

    private func crossSectionMergedRowSnapshot() throws -> TriageShadowSnapshot {
        let input = try JSON.decoder.decode(TriageFixtureInput.self, from: Data(#"""
        {
          "now": "2026-11-10T12:00:00Z",
          "sessions": [
            {"machine_id":"m","session_id":"old","state":"idle","status":"idle","updated_at":"2026-11-06T08:00:00Z"}
          ],
          "todos": [
            {"id":"concern-closed","title":"Answer the reported concern","kind":"concern",
             "created_at":"2026-11-09T00:00:00Z","updated_at":"2026-11-10T11:00:00Z",
             "done_at":"2026-11-10T11:00:00Z","done_by":"reported","agents":[],"origin":"main","plan_id":"plan-shared"},
            {"id":"task-closed","title":"Finish the reported task",
             "created_at":"2026-11-09T00:00:00Z","updated_at":"2026-11-10T10:00:00Z",
             "done_at":"2026-11-10T10:00:00Z","agents":[],"origin":"main","plan_id":"plan-shared"},
            {"id":"parked-stale","title":"Wait on the parked supervisor",
             "created_at":"2026-11-01T00:00:00Z","updated_at":"2026-11-06T08:00:00Z",
             "agents":[{"machine_id":"m","session_id":"old","linked_at":"2026-11-01T00:00:00Z"}],
             "origin":"conv","supervision":{"supervisor":"sup","state":"parked"}}
          ],
          "include_quiet": true
        }
        """#.utf8))
        return try triageSnapshot(input, now: try date(try #require(input.now)))
    }

    @Test func triageShadowCrossSectionMergedRowDoesNotMisreportGroupCounts() throws {
        let snapshot = try crossSectionMergedRowSnapshot()
        // The closed ordinary to-do shares the concern-led just_done row while the stale parked to-do is
        // shelved natively and PR in the core, a known parked gap that also shifts the counts.
        let outcome = TriageShadowComparator.compare(snapshot)
        #expect(outcome.compared)
        #expect(outcome.rules == ["known-parked-gap"], "\(outcome.rules)")
    }

    @Test func triageShadowReportsCoreCountInconsistencyAndOrdinaryDrift() throws {
        let snapshot = try crossSectionMergedRowSnapshot()

        // The core reports an open count that its own per-to-do placements do not add up to.
        let inconsistent = TriageShadowComparator.compare(
            snapshot, project: Self.triageProjectInjecting(operation: "groups") { object in
                object["open"] = (object["open"] as? Int ?? 0) + 1
            })
        #expect(inconsistent.rules.contains("group-counts"), "\(inconsistent.rules)")
        #expect(inconsistent.rules.contains("known-parked-gap"), "\(inconsistent.rules)")
        #expect(!inconsistent.rules.contains("group-sections"), "\(inconsistent.rules)")

        // The core files the ordinary closed to-do as open in both its single and grouped decisions and
        // reports counts that match those decisions: a real ordinary count drift.
        let drift = TriageShadowComparator.compare(snapshot, project: { request in
            let object = try #require(JSONSerialization.jsonObject(with: Data(request.utf8)) as? [String: Any])
            let operation = object["operation"] as? String
            let output = try PersonaCoreProjections.triage(inputJSON: request)
            if operation == "triage" {
                let input = object["input"] as? [String: Any]
                guard let todo = input?["todo"] as? [String: Any],
                      todo["id"] as? String == "task-closed" else { return output }
                return try Self.mutatedJSON(output) { value in
                    value["section"] = "other"
                    value["rule"] = "rest"
                }
            }
            if operation == "groups" {
                return try Self.mutatedJSON(output) { value in
                    var sections = value["sections"] as? [String: [[String]]] ?? [:]
                    for (key, rows) in sections {
                        var next: [[String]] = []
                        for var row in rows {
                            row.removeAll { $0 == "task-closed" }
                            if !row.isEmpty { next.append(row) }
                        }
                        if next.isEmpty { sections.removeValue(forKey: key) } else { sections[key] = next }
                    }
                    sections["other", default: []].append(["task-closed"])
                    value["sections"] = sections
                    value["open"] = (value["open"] as? Int ?? 0) + 1
                    value["finished"] = (value["finished"] as? Int ?? 0) - 1
                }
            }
            return output
        })
        #expect(drift.rules.contains("group-counts"), "\(drift.rules)")
        #expect(drift.rules.contains("known-parked-gap"), "\(drift.rules)")
    }

    private func supersededFailedStartSnapshot() throws -> TriageShadowSnapshot {
        let input = try JSON.decoder.decode(TriageFixtureInput.self, from: Data(#"""
        {
          "now": "2026-11-10T12:00:00Z",
          "sessions": [
            {"machine_id":"m","session_id":"old","state":"idle","status":"idle","updated_at":"2026-11-06T08:00:00Z"}
          ],
          "todos": [
            {"id":"failed-start","title":"Deploy the self-hosted panel",
             "created_at":"2026-11-09T00:00:00Z","updated_at":"2026-11-10T11:00:00Z",
             "done_at":"2026-11-10T11:00:00Z","agents":[],"origin":"conv","plan_id":"plan-shared",
             "start_error":"no launcher"},
            {"id":"finished-work","title":"Panel: verify it on the hub",
             "created_at":"2026-11-09T00:00:00Z","updated_at":"2026-11-10T10:00:00Z",
             "done_at":"2026-11-10T10:00:00Z","agents":[],"origin":"conv","plan_id":"plan-shared",
             "done_by":"review"},
            {"id":"parked-stale","title":"Wait on the parked supervisor",
             "created_at":"2026-11-01T00:00:00Z","updated_at":"2026-11-06T08:00:00Z",
             "agents":[{"machine_id":"m","session_id":"old","linked_at":"2026-11-01T00:00:00Z"}],
             "origin":"conv","supervision":{"supervisor":"sup","state":"parked"}}
          ],
          "include_quiet": true
        }
        """#.utf8))
        return try triageSnapshot(input, now: try date(try #require(input.now)))
    }

    @Test func triageShadowSupersededFailedStartCountsWithKnownGapWithoutGroupCounts() throws {
        let snapshot = try supersededFailedStartSnapshot()
        // The core's single-to-do decision leaves the covered failed start waiting, while its grouped rows place
        // it in done and count it finished. Beside the stale parked to-do only the parked gap remains.
        let outcome = TriageShadowComparator.compare(snapshot)
        #expect(outcome.compared)
        #expect(outcome.rules == ["known-parked-gap"], "\(outcome.rules)")

        // If the core does not supersede the failed start, the ordinary finished count really drifts.
        let unsuperseded = TriageShadowComparator.compare(
            snapshot, project: Self.triageProjectInjecting(operation: "groups") { object in
                var sections = object["sections"] as? [String: [[String]]] ?? [:]
                for (key, rows) in sections {
                    var next: [[String]] = []
                    for var row in rows {
                        row.removeAll { $0 == "failed-start" }
                        if !row.isEmpty { next.append(row) }
                    }
                    if next.isEmpty { sections.removeValue(forKey: key) } else { sections[key] = next }
                }
                sections["waiting", default: []].append(["failed-start"])
                object["sections"] = sections
                object["open"] = (object["open"] as? Int ?? 0) + 1
                object["finished"] = (object["finished"] as? Int ?? 0) - 1
            })
        #expect(unsuperseded.rules.contains("group-counts"), "\(unsuperseded.rules)")
        #expect(unsuperseded.rules.contains("known-parked-gap"), "\(unsuperseded.rules)")
    }

    @Test func triageShadowNamesKnownSchemaGaps() throws {
        let decisionsDocument = try ContinuityJSON.load(file: Self.repo.appending(path: "spec/fixtures/triage/triage.json"))
        let cases = try #require(decisionsDocument["cases"]?.array)
        let simple = try #require(cases.first { $0.text("name") == "agent_asks_wins" })
        let input = try JSON.decoder.decode(TriageFixtureInput.self, from: Data(try #require(simple["input"]).encoded().utf8))
        let now = try date(try #require(input.now))
        let base = try triageSnapshot(input, now: now)

        var withViews = base
        if let todo = base.todos.first {
            withViews.views = [todo.id: TodoSummary(phase: .todo, section: .todo)]
        }
        #expect(TriageShadowComparator.compare(withViews).rules.contains("views-gap"))

        var withRestored = base
        if let todo = base.todos.first { withRestored.restored[todo.id] = now }
        #expect(TriageShadowComparator.compare(withRestored).rules.contains("restored-gap"))

        var withPartOf = base
        if let index = withPartOf.todos.indices.first { withPartOf.todos[index].partOf = "parent" }
        #expect(TriageShadowComparator.compare(withPartOf).rules.contains("part-of-rollup-gap"))

        var withWaiting = base
        if let index = withWaiting.todos.indices.first {
            withWaiting.todos[index].corePhase = "waiting"
            withWaiting.todos[index].wait = TodoWait(kind: .externalEvent)
        }
        #expect(TriageShadowComparator.compare(withWaiting).rules.contains("wait-state-schema-gap"))

        var withDueDate = base
        if let index = withDueDate.todos.indices.first { withDueDate.todos[index].dueDate = "2026-11-12" }
        var nonUTC = withDueDate
        nonUTC.calendar = Calendar(identifier: .gregorian)
        nonUTC.calendar.timeZone = TimeZone(secondsFromGMT: 8 * 3600)!
        #expect(TriageShadowComparator.compare(nonUTC).rules.contains("due-date-timezone-gap"))

        var missingTimestamp = base
        if let index = missingTimestamp.todos.indices.first { missingTimestamp.todos[index].updatedAt = nil }
        #expect(TriageShadowComparator.compare(missingTimestamp).rules == ["missing-timestamp-gap"])
    }

    @Test func triageShadowMismatchContainsNoSensitiveContent() throws {
        let todo = try JSON.decoder.decode(TodoItem.self, from: Data(#"""
        {"id":"secret-todo-id","title":"TOP-SECRET-TODO","notes":"SECRET-NOTES alice@example.com",
         "created_at":"2026-11-10T08:00:00Z","updated_at":"2026-11-10T08:00:00Z",
         "agents":[{"machine_id":"secret-machine","session_id":"secret-session"}]}
        """#.utf8))
        let session = try JSON.decoder.decode(Session.self, from: Data(#"""
        {"machine_id":"secret-machine","session_id":"secret-session","title":"TOP-SECRET-TITLE",
         "cwd":"/Users/alice/private","state":"working","status":"working","updated_at":"2026-11-10T08:00:00Z"}
        """#.utf8))
        let snapshot = TriageShadowSnapshot(now: Date(timeIntervalSince1970: 1_800_000_000), sessions: [session],
                                            todos: [todo], restored: ["secret-todo-id": Date(timeIntervalSince1970: 1)],
                                            views: [:], calendar: Self.utc, includeQuiet: true)
        let mismatch = TriageShadowMismatch(rule: "triage-section", snapshot: snapshot)
        let description = String(describing: mismatch)
        for secret in ["TOP-SECRET-TODO", "TOP-SECRET-TITLE", "SECRET-NOTES", "alice", "/Users/",
                       "secret-todo-id", "secret-session", "secret-machine"] {
            #expect(!description.contains(secret), "leaked \(secret) in \(description)")
        }
        #expect(mismatch.domain == "triage")
        #expect(mismatch.rule == "triage-section")
        #expect(mismatch.todos == 1 && mismatch.sessions == 1)
    }

    @Test func triageShadowRunsOffMainAndReportsSanitizedErrors() async throws {
        let decisionsDocument = try ContinuityJSON.load(file: Self.repo.appending(path: "spec/fixtures/triage/triage.json"))
        let decisionCases = try #require(decisionsDocument["cases"]?.array)
        let simple = try #require(decisionCases.first { $0.text("name") == "agent_asks_wins" })
        let input = try JSON.decoder.decode(TriageFixtureInput.self, from: Data(try #require(simple["input"]).encoded().utf8))
        let snapshot = try triageSnapshot(input, now: try date(try #require(input.now)))
        let recorder = Recorder<TriageShadowMismatch>()
        let shadow = TriageShadow(report: { value in Task { await recorder.report(value) } }, project: { _ in
            #expect(!Thread.isMainThread)
            throw PersonaCoreProjectionError.emptyResult
        })
        let start = Date()
        shadow.submit(snapshot)
        #expect(Date().timeIntervalSince(start) < 0.1)
        let reports = try await recorder.waitForSummary(\.rule)
        #expect(reports.map(\.rule).contains("core-call-error"), "\(reports.map(\.rule))")
        #expect(reports.contains { $0.rule.hasPrefix("summary-compared-") }, "\(reports.map(\.rule))")
        let description = String(describing: reports)
        for secret in ["TOP-SECRET-TODO", "alice", "/Users/", "secret-session"] {
            #expect(!description.contains(secret))
        }
    }
}

private final class CallCounter: @unchecked Sendable {
    private let lock = NSLock()
    private var count = 0
    var value: Int {
        lock.lock()
        defer { lock.unlock() }
        return count
    }
    func increment() {
        lock.lock()
        count += 1
        lock.unlock()
    }
}

private final class CallLog: @unchecked Sendable {
    private let lock = NSLock()
    private var recorded: [String] = []
    var values: [String] {
        lock.lock()
        defer { lock.unlock() }
        return recorded
    }
    /// Appends `value` and returns true when it is the first call.
    func append(_ value: String) -> Bool {
        lock.lock()
        defer { lock.unlock() }
        recorded.append(value)
        return recorded.count == 1
    }
}

private final class ShadowGate: @unchecked Sendable {
    private let lock = NSLock()
    private var opened = false
    private var waiters: [DispatchSemaphore] = []
    private let started = DispatchSemaphore(value: 0)

    nonisolated func waitSync() {
        started.signal()
        let semaphore = DispatchSemaphore(value: 0)
        lock.lock()
        if opened {
            lock.unlock()
            return
        }
        waiters.append(semaphore)
        lock.unlock()
        _ = semaphore.wait(timeout: .now() + 10)
    }

    nonisolated func waitStarted() async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            DispatchQueue.global().async {
                _ = self.started.wait(timeout: .now() + 10)
                continuation.resume()
            }
        }
    }

    nonisolated func open() {
        lock.lock()
        opened = true
        let waiters = self.waiters
        self.waiters = []
        lock.unlock()
        for waiter in waiters { waiter.signal() }
    }
}

#endif
