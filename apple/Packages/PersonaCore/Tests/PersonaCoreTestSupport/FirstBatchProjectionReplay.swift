import Foundation
import PersonaCore

/// macOS/iOS test callers replay the first Wave 2 batch of shared projections through the real C binding:
/// needs_you, sidebar_chats, session_search, chat_search and inbox. These routines never ship in the app.
/// Fixture input is never changed and expected objects are never generated from the projection under test.
extension ProjectionBindingReplay {
    public static func needsYou() throws -> Int {
        let document = try ContinuityJSON.load(file: repositoryFixtures.appending(path: "needs-you/cases.json"))
        guard document.number("version") == 1 else {
            throw ProjectionFixtureError.invalidFixture("needs_you fixture version differs")
        }
        let cases = try ProjectionFixture.require(document["cases"]?.array, "needs_you cases")
        guard cases.count == needsYouCaseNames.count else {
            throw ProjectionFixtureError.invalidFixture("needs_you case count differs: \(cases.count)")
        }
        var matched = 0
        for (index, item) in cases.enumerated() {
            let name = try ProjectionFixture.require(item.text("name"), "needs_you case name")
            guard name == needsYouCaseNames[index] else {
                throw ProjectionFixtureError.invalidFixture("needs_you case order differs at \(index): \(name)")
            }
            let input = try ProjectionFixture.require(item["input"], "needs_you input")
            let expected = try ProjectionFixture.require(item["expected"], "needs_you expected")
            var expectedObject = try ProjectionFixture.require(expected.object, "needs_you expected object")
            // The optional bot_homes field is pinned by counts/view_samples.json, not by the Agents reader.
            guard expectedObject["bot_homes"] == nil else {
                throw ProjectionFixtureError.invalidFixture("\(name): fixture already carries bot_homes")
            }
            if name == "waiting_bot_home_chat_counts_beside_ordinary_agents" {
                expectedObject["bot_homes"] = .number("1")
            }
            let complete = ContinuityJSON.object(expectedObject)
            let actual = try ProjectionFixture.project(input, name, using: PersonaCoreProjections.needsYou)
            try ProjectionFixture.assertEqual(actual, complete, "needs_you/\(name)")
            var wrong = expectedObject
            wrong["header"] = .number("-1")
            try ProjectionFixture.assertWrongExpectationIsRejected(
                actual, wrong: .object(wrong), label: "needs_you/\(name)"
            )
            if name == "rows_go_oldest_first" {
                let offsets = try needsYouOffsetSnapshot(input)
                let shifted = try ProjectionFixture.project(
                    offsets, "\(name) offset snapshot", using: PersonaCoreProjections.needsYou
                )
                try ProjectionFixture.assertEqual(shifted, complete, "needs_you/\(name) offset snapshot")
            }
            matched += 1
        }
        guard matched == needsYouCaseNames.count else {
            throw ProjectionFixtureError.invalidFixture("needs_you incomplete replay: \(matched)")
        }
        try ProjectionFixture.rejectMalformed(PersonaCoreProjections.needsYou, label: "needs_you")
        try expectEmpty(
            PersonaCoreProjections.needsYou, "needs_you/invalid_offset",
            #"{"sessions":[{"machine_id":"m","session_id":"s","updated_at":"2024-03-01T00:00:00+24:00"}],"#
                + #""interactions":[],"mutes":{"sessions":[],"spaces":[],"allowed":[]},"quiet":[]}"#
        )
        try expectEmpty(PersonaCoreProjections.needsYou, "needs_you/missing_fields", "{}")
        try expectEmpty(
            PersonaCoreProjections.needsYou, "needs_you/blank_session",
            #"{"sessions":[{"machine_id":"m","session_id":""}],"interactions":[],"#
                + #""mutes":{"sessions":[],"spaces":[],"allowed":[]},"quiet":[]}"#
        )
        return matched
    }

    public static func sidebarChats() throws -> Int {
        let document = try ContinuityJSON.load(file: repositoryFixtures.appending(path: "sidebar-chats/cases.json"))
        guard document.number("schema_version") == 1, document.text("operation") == "sidebar_chats" else {
            throw ProjectionFixtureError.invalidFixture("sidebar_chats schema or operation differs")
        }
        let cases = try ProjectionFixture.require(document["cases"]?.array, "sidebar_chats cases")
        let manifest = try ProjectionFixture.require(
            nativeCoreManifest("sidebar_chats_manifest.json").array, "sidebar_chats manifest"
        )
        guard cases.count == 39, manifest.count == 39 else {
            throw ProjectionFixtureError.invalidFixture("sidebar_chats expects exactly 39 cases and names")
        }
        var seen = Set<String>()
        var matched = 0
        for (index, item) in cases.enumerated() {
            let name = try ProjectionFixture.require(item.text("name"), "sidebar_chats name")
            guard !name.isEmpty, manifest[index] == .string(name), seen.insert(name).inserted else {
                throw ProjectionFixtureError.invalidFixture("sidebar_chats manifest order differs at \(index): \(name)")
            }
            let input = try ProjectionFixture.require(item["input"], "sidebar_chats input")
            let expected = try ProjectionFixture.require(item["expected"], "sidebar_chats expected")
            let expectedObject = try ProjectionFixture.require(expected.object, "sidebar_chats expected object")
            guard expectedObject.count == 5, Set(expectedObject.keys) == sidebarSectionKeys else {
                throw ProjectionFixtureError.invalidFixture("\(name): sidebar sections differ")
            }
            let actual = try ProjectionFixture.project(input, name, using: PersonaCoreProjections.sidebarChats)
            try ProjectionFixture.assertEqual(actual, expected, "sidebar_chats/\(name)")
            var wrong = expectedObject
            var groups = try ProjectionFixture.require(wrong["groups"]?.array, "sidebar_chats groups")
            if var first = groups.first?.object, var chats = first["chats"]?.array {
                guard !chats.contains(.string("extra")) else {
                    throw ProjectionFixtureError.invalidFixture("\(name): fixture already carries the extra row")
                }
                chats.append(.string("extra"))
                first["chats"] = .array(chats)
                groups[0] = .object(first)
                wrong["groups"] = .array(groups)
            } else {
                var recent = try ProjectionFixture.require(wrong["recent"]?.array, "sidebar_chats recent")
                guard !recent.contains(.string("extra")) else {
                    throw ProjectionFixtureError.invalidFixture("\(name): fixture already carries the extra row")
                }
                recent.append(.string("extra"))
                wrong["recent"] = .array(recent)
            }
            try ProjectionFixture.assertWrongExpectationIsRejected(
                actual, wrong: .object(wrong), label: "sidebar_chats/\(name)"
            )
            matched += 1
        }
        guard matched == 39 else {
            throw ProjectionFixtureError.invalidFixture("sidebar_chats incomplete replay: \(matched)")
        }
        try ProjectionFixture.rejectMalformed(PersonaCoreProjections.sidebarChats, label: "sidebar_chats")
        try expectEmpty(PersonaCoreProjections.sidebarChats, "sidebar_chats/missing_fields", "{}")
        try expectEmpty(
            PersonaCoreProjections.sidebarChats, "sidebar_chats/negative_limit",
            #"{"assistant":{"machine_id":"hub"},"conversations":[],"recent_limit":-1}"#
        )
        try expectEmpty(
            PersonaCoreProjections.sidebarChats, "sidebar_chats/blank_id",
            #"{"assistant":{"machine_id":"hub"},"conversations":[{"machine_id":"hub","session_id":"","state":"idle"}]}"#
        )
        return matched
    }

    public static func sessionSearch() throws -> (queries: Int, webCompatibility: Int) {
        let document = try ContinuityJSON.load(file: repositoryFixtures.appending(path: "session-search/cases.json"))
        let cases = try ProjectionFixture.require(document["cases"]?.array, "session_search cases")
        let manifest = try ProjectionFixture.require(
            nativeCoreManifest("session_search_manifest.json").array, "session_search manifest"
        )
        guard cases.count == 32, manifest.count == 32 else {
            throw ProjectionFixtureError.invalidFixture("session_search expects exactly 32 queries and names")
        }
        var shared: [String: ContinuityJSON] = [:]
        for field in ["now", "machines", "pins", "interactions", "sessions"] {
            shared[field] = try ProjectionFixture.require(document[field], "session_search snapshot \(field)")
        }
        var seen = Set<String>()
        var matched = 0
        for (index, item) in cases.enumerated() {
            let name = try ProjectionFixture.require(item.text("name"), "session_search name")
            guard !name.isEmpty, manifest[index] == .string(name), seen.insert(name).inserted else {
                throw ProjectionFixtureError.invalidFixture("session_search manifest order differs at \(index): \(name)")
            }
            let query = try ProjectionFixture.require(item.text("query"), "session_search query")
            let input = try ProjectionFixture.require(item["input"], "session_search input")
            guard let inputQuery = input.text("query"), inputQuery == query, input.object?.count == 1 else {
                throw ProjectionFixtureError.invalidFixture("\(name): missing or inconsistent query")
            }
            let expected = try ProjectionFixture.require(item["expected"], "session_search expected")
            guard expected.array != nil else {
                throw ProjectionFixtureError.invalidFixture("\(name): session_search expected is not an array")
            }
            var request = shared
            request["query"] = .string(query)
            let actual = try ProjectionFixture.project(
                .object(request), name, using: PersonaCoreProjections.sessionSearch
            )
            try ProjectionFixture.assertEqual(actual, expected, "session_search/\(name)")
            var wrong = try ProjectionFixture.require(expected.array, "session_search expected array")
            if !wrong.isEmpty {
                var first = try ProjectionFixture.require(wrong[0].object, "session_search first hit")
                guard first["score"] != .number("-1") else {
                    throw ProjectionFixtureError.invalidFixture("\(name): fixture already has score -1")
                }
                first["score"] = .number("-1")
                wrong[0] = .object(first)
            } else {
                wrong.append(.object([:]))
            }
            try ProjectionFixture.assertWrongExpectationIsRejected(
                actual, wrong: .array(wrong), label: "session_search/\(name)"
            )
            matched += 1
        }
        guard matched == 32 else {
            throw ProjectionFixtureError.invalidFixture("session_search incomplete replay: \(matched)")
        }

        let compatibility = try ContinuityJSON.load(
            file: repositoryFixtures.appending(path: "session-search/web-compat.json")
        )
        guard compatibility.number("version") == 1 else {
            throw ProjectionFixtureError.invalidFixture("session_search web-compat version differs")
        }
        let compatibilityCases = try ProjectionFixture.require(
            compatibility["cases"]?.array, "session_search web-compat cases"
        )
        guard compatibilityCases.count == sessionSearchWebCompatibilityNames.count else {
            throw ProjectionFixtureError.invalidFixture("session_search web-compat case count differs")
        }
        var compatibilityMatched = 0
        for (index, item) in compatibilityCases.enumerated() {
            let name = try ProjectionFixture.require(item.text("name"), "session_search web-compat name")
            guard name == sessionSearchWebCompatibilityNames[index] else {
                throw ProjectionFixtureError.invalidFixture("session_search web-compat order differs at \(index): \(name)")
            }
            let input = try ProjectionFixture.require(item["input"], "session_search web-compat input")
            let expected = try ProjectionFixture.require(item["expected"], "session_search web-compat expected")
            let actual = try ProjectionFixture.project(
                input, "web-compat/\(name)", using: PersonaCoreProjections.sessionSearch
            )
            try ProjectionFixture.assertEqual(actual, expected, "session_search/web-compat/\(name)")
            var wrong = try ProjectionFixture.require(expected.array, "session_search web-compat expected array")
            guard !wrong.isEmpty else {
                throw ProjectionFixtureError.invalidFixture("\(name): web-compat expected is empty")
            }
            var first = try ProjectionFixture.require(wrong[0].object, "session_search web-compat first hit")
            guard first["score"] != .number("-1") else {
                throw ProjectionFixtureError.invalidFixture("\(name): fixture already has score -1")
            }
            first["score"] = .number("-1")
            wrong[0] = .object(first)
            try ProjectionFixture.assertWrongExpectationIsRejected(
                actual, wrong: .array(wrong), label: "session_search/web-compat/\(name)"
            )
            compatibilityMatched += 1
        }
        guard compatibilityMatched == sessionSearchWebCompatibilityNames.count else {
            throw ProjectionFixtureError.invalidFixture("session_search web-compat incomplete replay")
        }
        try ProjectionFixture.rejectMalformed(PersonaCoreProjections.sessionSearch, label: "session_search")
        try expectEmpty(PersonaCoreProjections.sessionSearch, "session_search/missing_fields", "{}")
        try expectEmpty(
            PersonaCoreProjections.sessionSearch, "session_search/positional_array",
            #"["q","2026-01-01T00:00:00Z",[],{"sessions":[]},[],[]]"#
        )
        try expectEmpty(
            PersonaCoreProjections.sessionSearch, "session_search/invalid_time",
            #"{"now":"bad","query":"q","machines":[],"pins":{"sessions":[]},"interactions":[],"sessions":[]}"#
        )
        return (matched, compatibilityMatched)
    }

    public static func chatSearch() throws -> Int {
        let document = try ContinuityJSON.load(file: repositoryFixtures.appending(path: "chat-search/cases.json"))
        guard document.number("version") == 1 else {
            throw ProjectionFixtureError.invalidFixture("chat_search fixture version differs")
        }
        let cases = try ProjectionFixture.require(document["cases"]?.array, "chat_search cases")
        let manifest = try ProjectionFixture.require(
            nativeCoreManifest("chat_search_manifest.json").array, "chat_search manifest"
        )
        guard cases.count == 20, manifest.count == 20 else {
            throw ProjectionFixtureError.invalidFixture("chat_search expects exactly 20 items and names")
        }
        var seen = Set<String>()
        var matched = 0
        for (index, item) in cases.enumerated() {
            let name = try ProjectionFixture.require(item.text("name"), "chat_search name")
            guard !name.isEmpty, manifest[index] == .string(name), seen.insert(name).inserted else {
                throw ProjectionFixtureError.invalidFixture("chat_search manifest order differs at \(index): \(name)")
            }
            let hubItem = try ProjectionFixture.require(item["item"], "chat_search item")
            let fields = try ProjectionFixture.require(item["fields"], "chat_search fields")
            let indexValue = try ProjectionFixture.require(item["index"], "chat_search index")
            guard let fieldList = fields.array, !fieldList.isEmpty else {
                throw ProjectionFixtureError.invalidFixture("\(name): chat_search fields are empty")
            }
            guard indexValue != .string("wrong index") else {
                throw ProjectionFixtureError.invalidFixture("\(name): fixture already has the wrong index")
            }
            let expected: ContinuityJSON = .object(["fields": fields, "index": indexValue])
            let actual = try ProjectionFixture.project(hubItem, name, using: PersonaCoreProjections.chatSearch)
            try ProjectionFixture.assertEqual(actual, expected, "chat_search/\(name)")
            try ProjectionFixture.assertWrongExpectationIsRejected(
                actual, wrong: .object(["fields": fields, "index": .string("wrong index")]),
                label: "chat_search/\(name)"
            )
            try ProjectionFixture.assertWrongExpectationIsRejected(
                actual, wrong: .object(["fields": .array([]), "index": indexValue]),
                label: "chat_search/\(name)"
            )
            matched += 1
        }
        guard matched == 20 else {
            throw ProjectionFixtureError.invalidFixture("chat_search incomplete replay: \(matched)")
        }
        // Wire-order and injected-prompt boundaries from c_abi_smoke.c, kept as independent expected values.
        let ordered = #"{"id":"m","seq":1,"kind":"tool_use","role":"assistant","tool_input":{"z":"first","a":[false,"last"]}}"#
        let orderedExpected = try ProjectionFixture.decode(
            #"{"fields":[["tool_input","first\nlast"]],"index":null}"#, "chat_search/tool_input expected"
        )
        let orderedActual = try ProjectionFixture.decode(
            PersonaCoreProjections.chatSearch(inputJSON: ordered), "chat_search/tool_input"
        )
        try ProjectionFixture.assertEqual(orderedActual, orderedExpected, "chat_search/tool_input")
        try ProjectionFixture.assertWrongExpectationIsRejected(
            orderedActual,
            wrong: .object(["fields": .array([.array([.string("tool_input"), .string("last\nfirst")])]), "index": .null]),
            label: "chat_search/tool_input"
        )
        let injected = #"{"id":"m","seq":2,"kind":"text","role":"user","text":"<persona-answer-again />\nask again"}"#
        let injectedExpected = try ProjectionFixture.decode(
            #"{"fields":[],"index":null}"#, "chat_search/injected expected"
        )
        let injectedActual = try ProjectionFixture.decode(
            PersonaCoreProjections.chatSearch(inputJSON: injected), "chat_search/injected"
        )
        try ProjectionFixture.assertEqual(injectedActual, injectedExpected, "chat_search/injected")
        try ProjectionFixture.assertWrongExpectationIsRejected(
            injectedActual, wrong: .object(["fields": .array([]), "index": .string("ask again")]),
            label: "chat_search/injected"
        )
        try ProjectionFixture.rejectMalformed(PersonaCoreProjections.chatSearch, label: "chat_search")
        try expectEmpty(PersonaCoreProjections.chatSearch, "chat_search/missing_fields", "{}")
        try expectEmpty(
            PersonaCoreProjections.chatSearch, "chat_search/invalid_injected",
            #"{"id":"m","seq":1,"kind":"text","role":"user","injected":["system","line",null]}"#
        )
        return matched
    }

    public static func inbox() throws -> Int {
        let manifest = try nativeCoreManifest("inbox_manifest.json")
        let sectionTitles = try ProjectionFixture.require(manifest["section_titles"], "inbox section_titles")
        let titles = try ProjectionFixture.require(sectionTitles.object, "inbox section_titles object")
        guard titles.count == 5, Set(titles.keys) == inboxSectionKeys else {
            throw ProjectionFixtureError.invalidFixture("inbox section headings differ")
        }
        let files = try ProjectionFixture.require(manifest["files"]?.object, "inbox manifest files")
        guard files.count == inboxSuites.count else {
            throw ProjectionFixtureError.invalidFixture("inbox manifest suite set differs")
        }
        var total = 0
        for suite in inboxSuites {
            let entry = try ProjectionFixture.require(files[suite.file], "inbox manifest suite \(suite.file)")
            let operation = try ProjectionFixture.require(entry.text("operation"), "inbox operation")
            let names = try ProjectionFixture.require(entry["cases"]?.array, "inbox manifest names")
            let document = try ContinuityJSON.load(
                file: repositoryFixtures.appending(path: "inbox/\(suite.file)")
            )
            let cases = try ProjectionFixture.require(document["cases"]?.array, "inbox cases")
            guard document.number("schema_version") == 1, document.text("operation") == operation,
                  names.count == suite.count, cases.count == suite.count else {
                throw ProjectionFixtureError.invalidFixture("inbox/\(suite.file): schema, operation or count differs")
            }
            var seen = Set<String>()
            var matched = 0
            for (index, item) in cases.enumerated() {
                let name = try ProjectionFixture.require(item.text("name"), "inbox case name")
                guard !name.isEmpty, names[index] == .string(name), seen.insert(name).inserted else {
                    throw ProjectionFixtureError.invalidFixture(
                        "inbox/\(suite.file): name or order differs at \(index)"
                    )
                }
                let caseInput = try ProjectionFixture.require(item["input"], "inbox case input")
                var request: [String: ContinuityJSON] = ["operation": .string(operation), "input": caseInput]
                if operation == "inbox_list" { request["section_titles"] = sectionTitles }
                let expected = try ProjectionFixture.require(item["expected"], "inbox expected")
                let expectedObject = try ProjectionFixture.require(expected.object, "inbox expected object")
                guard let firstKey = expectedObject.keys.sorted().first else {
                    throw ProjectionFixtureError.invalidFixture("inbox/\(suite.file)/\(name): expected object is empty")
                }
                guard expectedObject[firstKey] != .number("-1") else {
                    throw ProjectionFixtureError.invalidFixture("inbox/\(suite.file)/\(name): fixture already has -1")
                }
                let label = "inbox/\(suite.file)/\(name)"
                let actual = try ProjectionFixture.project(
                    .object(request), label, using: PersonaCoreProjections.inbox
                )
                try ProjectionFixture.assertEqual(actual, expected, label)
                var wrong = expectedObject
                wrong[firstKey] = .number("-1")
                try ProjectionFixture.assertWrongExpectationIsRejected(
                    actual, wrong: .object(wrong), label: label
                )
                matched += 1
            }
            guard matched == suite.count else {
                throw ProjectionFixtureError.invalidFixture("inbox/\(suite.file): incomplete replay")
            }
            total += matched
        }
        guard total == 65 else {
            throw ProjectionFixtureError.invalidFixture("inbox expected 65 complete results, got \(total)")
        }
        try ProjectionFixture.rejectMalformed(PersonaCoreProjections.inbox, label: "inbox")
        try expectEmpty(PersonaCoreProjections.inbox, "inbox/missing_fields", "{}")
        try expectEmpty(
            PersonaCoreProjections.inbox, "inbox/positional_array",
            #"["hub_inbox_order",{"items":[]}]"#
        )
        try expectEmpty(
            PersonaCoreProjections.inbox, "inbox/invalid_time",
            #"{"operation":"hub_inbox_order","input":{"items":[{"id":"i","account":"a","kind":"dm","#
                + #""title":"","preview":"","updated_at":"bad"}]}}"#
        )
        return total
    }

    private static func needsYouOffsetSnapshot(_ input: ContinuityJSON) throws -> ContinuityJSON {
        var root = try ProjectionFixture.require(input.object, "needs_you offset input")
        var sessions = try ProjectionFixture.require(root["sessions"]?.array, "needs_you offset sessions")
        var interactions = try ProjectionFixture.require(root["interactions"]?.array, "needs_you offset cards")
        guard sessions.count > 1, interactions.count > 1 else {
            throw ProjectionFixtureError.invalidFixture("rows_go_oldest_first needs two sessions and two cards")
        }
        var dialog = try ProjectionFixture.require(sessions[1].object, "rows_go_oldest_first dialog")
        guard dialog["state_since"] != .string("2024-03-01T08:00:00.123456+08:00"),
              dialog["updated_at"] != .string("2024-02-29T18:30:01-05:30") else {
            throw ProjectionFixtureError.invalidFixture("rows_go_oldest_first already carries offset times")
        }
        dialog["state_since"] = .string("2024-03-01T08:00:00.123456+08:00")
        dialog["updated_at"] = .string("2024-02-29T18:30:01-05:30")
        sessions[1] = .object(dialog)
        var first = try ProjectionFixture.require(interactions[0].object, "rows_go_oldest_first first card")
        guard first["created_at"] != .string("2024-02-29T18:30:00.123456001-05:30") else {
            throw ProjectionFixtureError.invalidFixture("rows_go_oldest_first already carries the first offset")
        }
        first["created_at"] = .string("2024-02-29T18:30:00.123456001-05:30")
        interactions[0] = .object(first)
        var second = try ProjectionFixture.require(interactions[1].object, "rows_go_oldest_first second card")
        guard second["created_at"] != .string("2024-03-01T00:00:00.123Z") else {
            throw ProjectionFixtureError.invalidFixture("rows_go_oldest_first already carries the second offset")
        }
        second["created_at"] = .string("2024-03-01T00:00:00.123Z")
        interactions[1] = .object(second)
        root["sessions"] = .array(sessions)
        root["interactions"] = .array(interactions)
        return .object(root)
    }

    private static func expectEmpty(
        _ projection: (String) throws -> String, _ label: String, _ input: String
    ) throws {
        do {
            let output = try projection(input)
            throw ProjectionFixtureError.invalidFixture("\(label): malformed input returned \(output)")
        } catch PersonaCoreProjectionError.emptyResult {
            // The C ABI's specified failure result is mapped to an error, never treated as an empty JSON value.
        }
    }

    private static let needsYouCaseNames: [String] = [
        "cards_of_one_session_are_one_row",
        "a_session_waiting_in_its_terminal_is_a_row",
        "rows_go_oldest_first",
        "a_card_with_no_session_is_its_own_row",
        "a_card_makes_its_session_wait_whatever_its_state",
        "persona_conversations_are_not_agents",
        "muted_and_quiet_agents_are_rows_but_not_on_the_badge",
        "other_states_do_not_need_the_user",
        "a_childs_card_counts_under_its_parent",
        "a_side_counts_under_its_parent",
        "a_quiet_tasks_card_is_a_row_but_not_on_the_badge",
        "a_directory_hidden_card_counts_nowhere",
        "a_held_card_is_listed_but_counts_nowhere",
        "a_handed_card_beside_a_held_one_counts",
        "a_routed_terminal_question_is_held",
        "a_supervisor_held_card_beside_an_open_one_leaves_the_row",
        "an_elicitation_makes_its_session_wait",
        "waiting_bot_home_chat_counts_beside_ordinary_agents",
    ]

    private static let sidebarSectionKeys: Set<String> = [
        "directions", "pinned", "groups", "waiting", "recent",
    ]

    private static let sessionSearchWebCompatibilityNames: [String] = [
        "legacy_offline_errors", "herdr_display_titles",
    ]

    private static let inboxSectionKeys: Set<String> = ["action", "working", "fyi", "noise", "done"]

    private static let inboxSuites: [(file: String, count: Int)] = [
        ("item_state.json", 2), ("hub_order.json", 3), ("sections.json", 6), ("filters.json", 9),
        ("agents.json", 6), ("ties.json", 2), ("status.json", 3), ("bar.json", 23),
        ("bar_landing.json", 7), ("bar_search.json", 4),
    ]
}

private func nativeCoreManifest(_ file: String) throws -> ContinuityJSON {
    let root = repositoryFixtures.deletingLastPathComponent().deletingLastPathComponent()
    return try ContinuityJSON.load(file: root.appending(path: "native/app-core/tests/\(file)"))
}
