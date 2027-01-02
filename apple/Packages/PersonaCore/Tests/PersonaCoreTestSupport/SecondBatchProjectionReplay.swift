import Foundation
import PersonaCore

/// macOS/iOS test callers replay the second Wave 2 batch of shared projections through the real C binding:
/// entries, triage, card_actions, background_fold, side_fold, deep_links and rewind_edit. These routines never ship
/// in the app. Fixture input is never changed and expected objects are never generated from the projection under test.
extension ProjectionBindingReplay {
    public static func entries() throws -> (full: Int, tray: Int) {
        let manifest = try batchManifest("entries_manifest.json")
        guard manifest.object?.count == 2 else {
            throw ProjectionFixtureError.invalidFixture("entries manifest expects exactly two suites")
        }
        let suites: [(file: String, count: Int, trayOnly: Bool)] = [
            ("cases.json", 64, false), ("tray/cases.json", 13, true),
        ]
        var counts: [String: Int] = [:]
        var seen = Set<String>()
        for suite in suites {
            let label = "entries/\(suite.file)"
            let names = try requireManifestNames(manifest, suite.file, count: suite.count, label: label)
            let document = try ContinuityJSON.load(file: repositoryFixtures.appending(path: "entries/\(suite.file)"))
            guard document.number("version") == 1 else {
                throw ProjectionFixtureError.invalidFixture("\(label): version differs")
            }
            let cases = try ProjectionFixture.require(document["cases"]?.array, "\(label) cases")
            guard cases.count == suite.count else {
                throw ProjectionFixtureError.invalidFixture("\(label): expected \(suite.count) cases, got \(cases.count)")
            }
            var matched = 0
            for (index, item) in cases.enumerated() {
                let name = try ProjectionFixture.require(item.text("name"), "\(label) case name")
                guard !name.isEmpty, name == names[index], seen.insert(name).inserted else {
                    throw ProjectionFixtureError.invalidFixture("\(label): name, uniqueness or order differs at \(index)")
                }
                let caseLabel = "\(label)/\(name)"
                let input = try ProjectionFixture.require(item["input"], "\(caseLabel) input")
                let expected = try ProjectionFixture.require(item["expected"], "\(caseLabel) expected")
                let expectedObject = try ProjectionFixture.require(expected.object, "\(caseLabel) expected object")
                let actual = try ProjectionFixture.project(
                    input, caseLabel, using: PersonaCoreProjections.entries
                )
                let got: ContinuityJSON
                let want: ContinuityJSON
                if suite.trayOnly {
                    // Only the tray suite leaves the mobile lists unspecified.
                    guard expectedObject.count == 1, expectedObject["tray"] != nil else {
                        throw ProjectionFixtureError.invalidFixture("\(caseLabel): tray-only expectation has extra fields")
                    }
                    got = try jsonValue(actual, ["tray"], label: caseLabel)
                    want = try jsonValue(expected, ["tray"], label: caseLabel)
                } else {
                    got = actual
                    want = expected
                }
                try ProjectionFixture.assertEqual(got, want, caseLabel)
                let trayPath = suite.trayOnly ? ["running", "n"] : ["tray", "running", "n"]
                let wrong = try settingJSON(want, trayPath, to: .number("-1"), label: caseLabel)
                try ProjectionFixture.assertWrongExpectationIsRejected(got, wrong: wrong, label: caseLabel)
                matched += 1
            }
            guard matched == suite.count else {
                throw ProjectionFixtureError.invalidFixture("\(label): incomplete replay: \(matched)")
            }
            counts[suite.file] = matched
        }
        guard seen.count == 77 else {
            throw ProjectionFixtureError.invalidFixture("entries expects 77 unique case names, got \(seen.count)")
        }
        try ProjectionFixture.rejectMalformed(PersonaCoreProjections.entries, label: "entries")
        try expectBatchEmpty(PersonaCoreProjections.entries, "entries/missing_fields", "{}")
        try expectBatchEmpty(
            PersonaCoreProjections.entries, "entries/invalid_space_policy",
            #"{"conversation":"a","main":"a","now":"2026-11-10T10:00:00Z","todos":[],"sessions":[],"#
                + #""interactions":[],"plans":{},"feed":[],"excluded_cross_chat_spaces":"local"}"#
        )
        try expectBatchEmpty(
            PersonaCoreProjections.entries, "entries/invalid_time",
            #"{"conversation":"a","main":"a","now":"invalid","todos":[],"sessions":[],"#
                + #""interactions":[],"plans":{},"feed":[]}"#
        )
        return (counts["cases.json"] ?? 0, counts["tray/cases.json"] ?? 0)
    }

    public static func triage() throws -> (decisions: Int, groups: Int, related: Int) {
        let manifest = try batchManifest("triage_manifest.json")
        guard manifest.object?.count == 3 else {
            throw ProjectionFixtureError.invalidFixture("triage manifest expects exactly three suites")
        }
        let suites: [(file: String, operation: String, control: String, count: Int)] = [
            ("triage.json", "triage", "rule", 75),
            ("groups.json", "groups", "open", 14),
            ("related.json", "related", "keys", 3),
        ]
        var counts: [String: Int] = [:]
        var seen = Set<String>()
        var assertedLast = 0
        for suite in suites {
            let label = "triage/\(suite.file)"
            let names = try requireManifestNames(manifest, suite.file, count: suite.count, label: label)
            let document = try ContinuityJSON.load(file: repositoryFixtures.appending(path: "triage/\(suite.file)"))
            guard document.number("version") == 1 else {
                throw ProjectionFixtureError.invalidFixture("\(label): version differs")
            }
            let cases = try ProjectionFixture.require(document["cases"]?.array, "\(label) cases")
            guard cases.count == suite.count else {
                throw ProjectionFixtureError.invalidFixture("\(label): expected \(suite.count) cases, got \(cases.count)")
            }
            var matched = 0
            for (index, item) in cases.enumerated() {
                let name = try ProjectionFixture.require(item.text("name"), "\(label) case name")
                guard !name.trimmingCharacters(in: .whitespaces).isEmpty, name == names[index],
                      seen.insert(name).inserted else {
                    throw ProjectionFixtureError.invalidFixture("\(label): name, uniqueness or order differs at \(index)")
                }
                let caseLabel = "\(label)/\(name)"
                let input = try ProjectionFixture.require(item["input"], "\(caseLabel) input")
                let expected = try ProjectionFixture.require(item["expected"], "\(caseLabel) expected")
                let expectedObject = try ProjectionFixture.require(expected.object, "\(caseLabel) expected object")
                let request: ContinuityJSON = .object([
                    "operation": .string(suite.operation), "input": input,
                ])
                let actual = try ProjectionFixture.project(
                    request, caseLabel, using: PersonaCoreProjections.triage
                )
                let got: ContinuityJSON
                let want: ContinuityJSON
                switch suite.operation {
                case "triage":
                    let actualObject = try ProjectionFixture.require(actual.object, "\(caseLabel) object")
                    guard actualObject.count == 3, let last = actualObject["last"]?.string,
                          isUTCTimestamp(last), actualObject["section"]?.string != nil,
                          actualObject["rule"]?.string != nil else {
                        throw ProjectionFixtureError.invalidFixture(
                            "\(caseLabel): decision keys or last timestamp differ"
                        )
                    }
                    if expectedObject["last"] == nil {
                        // Only the activity case specifies an instant; no other field may differ or be missing.
                        guard expectedObject.count == 2 else {
                            throw ProjectionFixtureError.invalidFixture("\(caseLabel): expectation has extra fields")
                        }
                        var trimmed = actualObject
                        trimmed.removeValue(forKey: "last")
                        got = .object(trimmed)
                    } else {
                        got = actual
                        assertedLast += 1
                    }
                    want = expected
                case "groups":
                    var completed = expectedObject
                    if completed["cancelled"] == nil { completed["cancelled"] = .number("0") }
                    got = actual
                    want = .object(completed)
                default:
                    got = actual
                    want = expected
                }
                try ProjectionFixture.assertEqual(got, want, caseLabel)
                var wrongObject = try ProjectionFixture.require(want.object, "\(caseLabel) expected object")
                wrongObject[suite.control] = .number("-1")
                try ProjectionFixture.assertWrongExpectationIsRejected(
                    got, wrong: .object(wrongObject), label: caseLabel
                )
                if suite.operation == "related", let keys = want["keys"]?.array, keys.count > 1 {
                    var reordered = keys
                    reordered.swapAt(0, 1)
                    let wrong = try settingJSON(want, ["keys"], to: .array(reordered), label: caseLabel)
                    try ProjectionFixture.assertWrongExpectationIsRejected(got, wrong: wrong, label: caseLabel)
                }
                if suite.operation == "groups", let sections = want["sections"]?.object {
                    for section in sections.keys.sorted() {
                        guard var rows = sections[section]?.array,
                              let rowIndex = rows.firstIndex(where: { ($0.array?.count ?? 0) > 1 }) else {
                            continue
                        }
                        var row = try ProjectionFixture.require(rows[rowIndex].array, "\(caseLabel) grouped row")
                        row.swapAt(0, 1)
                        rows[rowIndex] = .array(row)
                        let wrong = try settingJSON(want, ["sections", section], to: .array(rows), label: caseLabel)
                        try ProjectionFixture.assertWrongExpectationIsRejected(got, wrong: wrong, label: caseLabel)
                        break
                    }
                }
                matched += 1
            }
            guard matched == suite.count else {
                throw ProjectionFixtureError.invalidFixture("\(label): incomplete replay: \(matched)")
            }
            counts[suite.file] = matched
        }
        guard seen.count == 92, assertedLast == 1 else {
            throw ProjectionFixtureError.invalidFixture(
                "triage expects 92 unique names and one asserted last timestamp, got \(seen.count)/\(assertedLast)"
            )
        }
        try ProjectionFixture.rejectMalformed(PersonaCoreProjections.triage, label: "triage")
        try expectBatchEmpty(
            PersonaCoreProjections.triage, "triage/missing_input", #"{"operation":"triage"}"#
        )
        try expectBatchEmpty(
            PersonaCoreProjections.triage, "triage/invalid_time",
            #"{"operation":"groups","input":{"now":"bad","sessions":[],"todos":[],"include_quiet":false}}"#
        )
        return (counts["triage.json"] ?? 0, counts["groups.json"] ?? 0, counts["related.json"] ?? 0)
    }

    public static func cardActions() throws -> (primary: Int, supplemental: Int) {
        let manifestNames = try requireNameArray(
            try batchManifest("card_actions_manifest.json"), count: 33, label: "card_actions manifest"
        )
        let extraNames = [
            "supervisor-is-current", "expired-owner-does-not-fall-through",
            "dismissal-is-the-same-instant", "review-required-without-secondary-actions",
        ]
        let suites: [(file: String, count: Int, names: [String])] = [
            ("cases.json", 33, manifestNames), ("leader-and-review.json", 4, extraNames),
        ]
        var counts: [String: Int] = [:]
        for suite in suites {
            let label = "card_actions/\(suite.file)"
            let document = try ContinuityJSON.load(
                file: repositoryFixtures.appending(path: "card-actions/\(suite.file)")
            )
            guard document.number("schema_version") == 1 else {
                throw ProjectionFixtureError.invalidFixture("\(label): schema version differs")
            }
            let cases = try ProjectionFixture.require(document["cases"]?.array, "\(label) cases")
            guard cases.count == suite.count else {
                throw ProjectionFixtureError.invalidFixture("\(label): expected \(suite.count) cases, got \(cases.count)")
            }
            _ = try requireOrderedNames(cases, suite.names, label: label)
            try requireSwappedManifestDiffers(cases, suite.names, label: label)
            var matched = 0
            for item in cases {
                let name = try ProjectionFixture.require(item.text("name"), "\(label) case name")
                let caseLabel = "\(label)/\(name)"
                let input = try ProjectionFixture.require(item["input"], "\(caseLabel) input")
                let expected = try ProjectionFixture.require(item["expected"], "\(caseLabel) expected")
                let expectedObject = try ProjectionFixture.require(expected.object, "\(caseLabel) expected object")
                let actual = try ProjectionFixture.project(
                    input, caseLabel, using: PersonaCoreProjections.cardActions
                )
                try ProjectionFixture.assertEqual(actual, expected, caseLabel)
                let wrong: ContinuityJSON
                if let actions = expectedObject["actions"]?.array, actions.count > 1 {
                    var reordered = actions
                    reordered.swapAt(0, 1)
                    wrong = try settingJSON(expected, ["actions"], to: .array(reordered), label: caseLabel)
                } else {
                    var wrongObject = expectedObject
                    wrongObject["card_class"] = .string("wrong")
                    wrong = .object(wrongObject)
                }
                try ProjectionFixture.assertWrongExpectationIsRejected(actual, wrong: wrong, label: caseLabel)
                matched += 1
            }
            guard matched == suite.count else {
                throw ProjectionFixtureError.invalidFixture("\(label): incomplete replay: \(matched)")
            }
            counts[suite.file] = matched
        }
        try ProjectionFixture.rejectMalformed(PersonaCoreProjections.cardActions, label: "card_actions")
        try expectBatchEmpty(
            PersonaCoreProjections.cardActions, "card_actions/missing_kind",
            #"{"shape":"interaction","interaction":{}}"#
        )
        try expectBatchEmpty(
            PersonaCoreProjections.cardActions, "card_actions/positional",
            #"{"shape":"decision","facts":[],"expired":false}"#
        )
        try expectBatchEmpty(
            PersonaCoreProjections.cardActions, "card_actions/injected_result",
            #"{"shape":"reply_draft","expected":{}}"#
        )
        return (counts["cases.json"] ?? 0, counts["leader-and-review.json"] ?? 0)
    }

    public static func backgroundFold() throws -> (cases: Int, additionalLocks: Int) {
        let manifest = try batchManifest("background_fold_manifest.json")
        let names = try requireManifestNames(manifest, "names", count: 20, label: "background_fold")
        let extra = try ProjectionFixture.require(
            manifest["additional_settled_locks"]?.object, "background_fold additional settled locks"
        )
        guard extra.count == 2 else {
            throw ProjectionFixtureError.invalidFixture("background_fold expects two additional settled locks")
        }
        var remaining = extra
        let document = try ContinuityJSON.load(
            file: repositoryFixtures.appending(path: "background-fold/cases.json")
        )
        guard document.number("version") == 1 else {
            throw ProjectionFixtureError.invalidFixture("background_fold: version differs")
        }
        let cases = try ProjectionFixture.require(document["cases"]?.array, "background_fold cases")
        guard cases.count == 20 else {
            throw ProjectionFixtureError.invalidFixture("background_fold expects 20 cases, got \(cases.count)")
        }
        var seen = Set<String>()
        var matched = 0
        var added = 0
        for (index, item) in cases.enumerated() {
            let name = try ProjectionFixture.require(item.text("name"), "background_fold case name")
            guard !name.isEmpty, name == names[index], seen.insert(name).inserted else {
                throw ProjectionFixtureError.invalidFixture(
                    "background_fold: name, uniqueness or order differs at \(index)"
                )
            }
            guard let folds = item.boolean("folds") else {
                throw ProjectionFixtureError.invalidFixture("background_fold/\(name): folds flag is missing")
            }
            let caseLabel = "background_fold/\(name)"
            var expectedObject: [String: ContinuityJSON] = ["folds": .bool(folds)]
            var lock = item["lock"]
            if let supplemental = remaining[name] {
                guard lock == nil, !folds else {
                    throw ProjectionFixtureError.invalidFixture(
                        "\(caseLabel): cannot override a fixture verdict with a settled lock"
                    )
                }
                lock = supplemental
                remaining.removeValue(forKey: name)
                added += 1
            }
            if let lock { expectedObject["lock"] = lock }
            if let marked = item["marked"] { expectedObject["marked"] = marked }
            let expected: ContinuityJSON = .object(expectedObject)
            let request: ContinuityJSON = .object([
                "items": try ProjectionFixture.require(item["items"], "\(caseLabel) items"),
            ])
            let actual = try ProjectionFixture.project(
                request, caseLabel, using: PersonaCoreProjections.backgroundFold
            )
            try ProjectionFixture.assertEqual(actual, expected, caseLabel)
            let wrong = try settingJSON(expected, ["folds"], to: .bool(!folds), label: caseLabel)
            try ProjectionFixture.assertWrongExpectationIsRejected(actual, wrong: wrong, label: caseLabel)
            matched += 1
        }
        guard matched == 20, added == 2, remaining.isEmpty else {
            throw ProjectionFixtureError.invalidFixture(
                "background_fold incomplete replay: \(matched) cases, \(added) additional locks"
            )
        }
        try ProjectionFixture.rejectMalformed(PersonaCoreProjections.backgroundFold, label: "background_fold")
        try expectBatchEmpty(
            PersonaCoreProjections.backgroundFold, "background_fold/missing_round", "{}"
        )
        try expectBatchEmpty(
            PersonaCoreProjections.backgroundFold, "background_fold/empty_round", #"{"items":[]}"#
        )
        try expectBatchEmpty(
            PersonaCoreProjections.backgroundFold, "background_fold/bad_row", #"{"items":[[]]}"#
        )
        return (matched, added)
    }

    public static func sideFold() throws -> Int {
        let names = try requireNameArray(
            try batchManifest("side_fold_manifest.json"), count: 15, label: "side_fold manifest"
        )
        let document = try ContinuityJSON.load(file: repositoryFixtures.appending(path: "side-fold/cases.json"))
        guard document.number("version") == 1 else {
            throw ProjectionFixtureError.invalidFixture("side_fold: version differs")
        }
        let cases = try ProjectionFixture.require(document["cases"]?.array, "side_fold cases")
        guard cases.count == 15 else {
            throw ProjectionFixtureError.invalidFixture("side_fold expects 15 cases, got \(cases.count)")
        }
        _ = try requireOrderedNames(cases, names, label: "side_fold")
        var matched = 0
        for item in cases {
            let name = try ProjectionFixture.require(item.text("name"), "side_fold case name")
            let caseLabel = "side_fold/\(name)"
            let input = try ProjectionFixture.require(item["input"], "\(caseLabel) input")
            let expected = try ProjectionFixture.require(item["expected"], "\(caseLabel) expected")
            let expectedObject = try ProjectionFixture.require(expected.object, "\(caseLabel) expected object")
            guard let rows = expectedObject["rows"]?.array, !rows.isEmpty else {
                throw ProjectionFixtureError.invalidFixture("\(caseLabel): expected rows are empty")
            }
            let actual = try ProjectionFixture.project(
                input, caseLabel, using: PersonaCoreProjections.sideFold
            )
            try ProjectionFixture.assertEqual(actual, expected, caseLabel)
            var wrongObject = expectedObject
            var wrongRows = rows
            var first = try ProjectionFixture.require(wrongRows[0].object, "\(caseLabel) first row")
            first["state"] = .string("wrong")
            wrongRows[0] = .object(first)
            wrongObject["rows"] = .array(wrongRows)
            try ProjectionFixture.assertWrongExpectationIsRejected(
                actual, wrong: .object(wrongObject), label: caseLabel
            )
            for field in ["fold", "rows", "cards"] {
                var missing = expectedObject
                guard missing.removeValue(forKey: field) != nil else {
                    throw ProjectionFixtureError.invalidFixture("\(caseLabel): expected lacks \(field)")
                }
                try ProjectionFixture.assertWrongExpectationIsRejected(
                    actual, wrong: .object(missing), label: caseLabel
                )
            }
            matched += 1
        }
        guard matched == 15 else {
            throw ProjectionFixtureError.invalidFixture("side_fold incomplete replay: \(matched)")
        }
        try ProjectionFixture.rejectMalformed(PersonaCoreProjections.sideFold, label: "side_fold")
        try expectBatchEmpty(PersonaCoreProjections.sideFold, "side_fold/missing_input", "{}")
        try expectBatchEmpty(PersonaCoreProjections.sideFold, "side_fold/positional_array", "[[],[],false]")
        return matched
    }

    public static func deepLinks() throws -> (build: Int, links: Int, parse: Int, ownerPaths: Int, desktopRoutes: Int) {
        let manifest = try batchManifest("deep_links_manifest.json")
        guard manifest.object?.count == 3 else {
            throw ProjectionFixtureError.invalidFixture("deep_links manifest expects exactly three suites")
        }
        let document = try ContinuityJSON.load(file: repositoryFixtures.appending(path: "deep-links/cases.json"))
        guard document.number("version") == 1 else {
            throw ProjectionFixtureError.invalidFixture("deep_links: version differs")
        }
        let profiles = try ProjectionFixture.require(document["hubs"]?.object, "deep_links hub profiles")
        let suites: [(operation: String, count: Int)] = [("build", 28), ("links", 4), ("parse", 78)]
        var counts: [String: Int] = [:]
        var total = 0
        var routes = 0
        for suite in suites {
            let label = "deep_links/\(suite.operation)"
            let names = try requireManifestNames(manifest, suite.operation, count: suite.count, label: label)
            let cases = try ProjectionFixture.require(document[suite.operation]?.array, "\(label) cases")
            guard cases.count == suite.count else {
                throw ProjectionFixtureError.invalidFixture("\(label): expected \(suite.count) cases, got \(cases.count)")
            }
            _ = try requireOrderedNames(cases, names, label: label)
            try requireSwappedManifestDiffers(cases, names, label: label)
            var matched = 0
            for item in cases {
                let name = try ProjectionFixture.require(item.text("name"), "\(label) case name")
                let caseLabel = "\(label)/\(name)"
                var request: [String: ContinuityJSON] = ["operation": .string(suite.operation)]
                var expected: [String: ContinuityJSON] = [:]
                switch suite.operation {
                case "build":
                    request["page"] = try ProjectionFixture.require(item["page"], "\(caseLabel) page")
                    expected["path"] = try ProjectionFixture.require(item["path"], "\(caseLabel) path")
                case "links":
                    request["page"] = try ProjectionFixture.require(item["page"], "\(caseLabel) page")
                    request["base"] = try ProjectionFixture.require(item["base"], "\(caseLabel) base")
                    expected["web"] = try ProjectionFixture.require(item["web"], "\(caseLabel) web")
                    expected["app"] = try ProjectionFixture.require(item["app"], "\(caseLabel) app")
                default:
                    let aliases = try ProjectionFixture.require(item["hubs"]?.array, "\(caseLabel) hubs")
                    var hubs: [ContinuityJSON] = []
                    for alias in aliases {
                        guard let key = alias.string, let profile = profiles[key] else {
                            throw ProjectionFixtureError.invalidFixture("\(caseLabel): unknown paired profile")
                        }
                        hubs.append(profile)
                    }
                    guard hubs.count == aliases.count else {
                        throw ProjectionFixtureError.invalidFixture("\(caseLabel): paired profiles differ")
                    }
                    request["url"] = try ProjectionFixture.require(item["url"], "\(caseLabel) url")
                    request["hubs"] = .array(hubs)
                    expected["page"] = try ProjectionFixture.require(item["page"], "\(caseLabel) page")
                }
                if let reason = item["reason"] { expected["reason"] = reason }
                let actual = try ProjectionFixture.project(
                    .object(request), caseLabel, using: PersonaCoreProjections.deepLinks
                )
                try ProjectionFixture.assertEqual(actual, .object(expected), caseLabel)
                let tamperField: String
                switch suite.operation {
                case "parse": tamperField = "page"
                case "links": tamperField = "web"
                default: tamperField = "path"
                }
                let wrong = try settingJSON(.object(expected), [tamperField], to: .string("wrong"), label: caseLabel)
                try ProjectionFixture.assertWrongExpectationIsRejected(actual, wrong: wrong, label: caseLabel)
                if item["route"] != nil || item["reason"] != nil {
                    request["desktop"] = .bool(true)
                    if let route = item["route"] {
                        expected["route"] = route
                        routes += 1
                    }
                    let desktopActual = try ProjectionFixture.project(
                        .object(request), "\(caseLabel) desktop", using: PersonaCoreProjections.deepLinks
                    )
                    try ProjectionFixture.assertEqual(desktopActual, .object(expected), "\(caseLabel) desktop")
                }
                matched += 1
            }
            guard matched == suite.count else {
                throw ProjectionFixtureError.invalidFixture("\(label): incomplete replay: \(matched)")
            }
            counts[suite.operation] = matched
            total += matched
        }
        guard total == 110, routes == 14 else {
            throw ProjectionFixtureError.invalidFixture(
                "deep_links expects 110 results and 14 pinned desktop routes, got \(total)/\(routes)"
            )
        }

        let ownerDocument = try ContinuityJSON.load(
            file: repositoryFixtures.appending(path: "deep-links/owner-paths.json")
        )
        guard ownerDocument.number("version") == 1 else {
            throw ProjectionFixtureError.invalidFixture("deep_links owner-paths: version differs")
        }
        let ownerRows = try ProjectionFixture.require(ownerDocument["parse"]?.array, "deep_links owner-paths parse")
        guard ownerRows.count == 12 else {
            throw ProjectionFixtureError.invalidFixture("deep_links owner-paths expects 12 cases, got \(ownerRows.count)")
        }
        var ownerMatched = 0
        for item in ownerRows {
            let name = try ProjectionFixture.require(item.text("name"), "deep_links owner-paths name")
            let caseLabel = "deep_links/owner-paths/\(name)"
            let request: ContinuityJSON = .object([
                "operation": .string("parse"),
                "url": try ProjectionFixture.require(item["url"], "\(caseLabel) url"),
                "hubs": .array([]),
            ])
            var expected: [String: ContinuityJSON] = [
                "page": try ProjectionFixture.require(item["page"], "\(caseLabel) page"),
            ]
            if let reason = item["reason"] { expected["reason"] = reason }
            let actual = try ProjectionFixture.project(
                request, caseLabel, using: PersonaCoreProjections.deepLinks
            )
            try ProjectionFixture.assertEqual(actual, .object(expected), caseLabel)
            let wrong = try settingJSON(.object(expected), ["page"], to: .string("wrong"), label: caseLabel)
            try ProjectionFixture.assertWrongExpectationIsRejected(actual, wrong: wrong, label: caseLabel)
            ownerMatched += 1
        }
        guard ownerMatched == 12 else {
            throw ProjectionFixtureError.invalidFixture("deep_links owner-paths incomplete replay: \(ownerMatched)")
        }

        try ProjectionFixture.rejectMalformed(PersonaCoreProjections.deepLinks, label: "deep_links")
        try expectBatchEmpty(PersonaCoreProjections.deepLinks, "deep_links/missing_fields", "{}")
        try expectBatchEmpty(
            PersonaCoreProjections.deepLinks, "deep_links/positional", #"["build",{"page":"persona"}]"#
        )
        try expectBatchEmpty(
            PersonaCoreProjections.deepLinks, "deep_links/missing_id",
            #"{"operation":"build","page":{"page":"todo"}}"#
        )
        try expectBatchEmpty(
            PersonaCoreProjections.deepLinks, "deep_links/injected_result",
            #"{"operation":"parse","hubs":[],"url":"x","page":null}"#
        )
        try expectBatchEmpty(
            PersonaCoreProjections.deepLinks, "deep_links/unknown_kind",
            #"{"operation":"build","page":{"page":"knowledge","kind":"future"}}"#
        )
        return (
            counts["build"] ?? 0, counts["links"] ?? 0, counts["parse"] ?? 0, ownerMatched, routes
        )
    }

    public static func rewindEdit() throws -> (eligibility: Int, rewindPoints: Int, branchView: Int) {
        let manifest = try batchManifest("rewind_edit_manifest.json")
        guard manifest.object?.count == 3 else {
            throw ProjectionFixtureError.invalidFixture("rewind_edit manifest expects exactly three suites")
        }
        let suites: [(operation: String, flag: String, count: Int)] = [
            ("eligibility", "can_edit_in_place", 36),
            ("rewind_points", "restores_text", 26),
            ("branch_view", "composer_read_only", 8),
        ]
        var counts: [String: Int] = [:]
        for suite in suites {
            let label = "rewind_edit/\(suite.operation)"
            let names = try requireManifestNames(manifest, suite.operation, count: suite.count, label: label)
            let document = try ContinuityJSON.load(
                file: repositoryFixtures.appending(path: "rewind-edit/\(suite.operation).json")
            )
            guard document.number("version") == 1 else {
                throw ProjectionFixtureError.invalidFixture("\(label): version differs")
            }
            let cases = try ProjectionFixture.require(document["cases"]?.array, "\(label) cases")
            guard cases.count == suite.count else {
                throw ProjectionFixtureError.invalidFixture("\(label): expected \(suite.count) cases, got \(cases.count)")
            }
            _ = try requireOrderedNames(cases, names, label: label)
            try requireSwappedManifestDiffers(cases, names, label: label)
            var matched = 0
            for item in cases {
                let name = try ProjectionFixture.require(item.text("name"), "\(label) case name")
                let caseLabel = "\(label)/\(name)"
                let request: ContinuityJSON = .object([
                    "operation": .string(suite.operation),
                    "input": try ProjectionFixture.require(item["input"], "\(caseLabel) input"),
                ])
                let expected = try ProjectionFixture.require(item["expected"], "\(caseLabel) expected")
                guard let flag = expected[suite.flag]?.bool else {
                    throw ProjectionFixtureError.invalidFixture("\(caseLabel): \(suite.flag) is not a boolean")
                }
                let actual = try ProjectionFixture.project(
                    request, caseLabel, using: PersonaCoreProjections.rewindEdit
                )
                try ProjectionFixture.assertEqual(actual, expected, caseLabel)
                let wrong = try settingJSON(expected, [suite.flag], to: .bool(!flag), label: caseLabel)
                try ProjectionFixture.assertWrongExpectationIsRejected(actual, wrong: wrong, label: caseLabel)
                matched += 1
            }
            guard matched == suite.count else {
                throw ProjectionFixtureError.invalidFixture("\(label): incomplete replay: \(matched)")
            }
            counts[suite.operation] = matched
        }
        try ProjectionFixture.rejectMalformed(PersonaCoreProjections.rewindEdit, label: "rewind_edit")
        try expectBatchEmpty(PersonaCoreProjections.rewindEdit, "rewind_edit/missing_fields", "{}")
        try expectBatchEmpty(PersonaCoreProjections.rewindEdit, "rewind_edit/positional", #"["a.rs"]"#)
        try expectBatchEmpty(
            PersonaCoreProjections.rewindEdit, "rewind_edit/unknown_operation",
            #"{"operation":"edit","input":{}}"#
        )
        try expectBatchEmpty(
            PersonaCoreProjections.rewindEdit, "rewind_edit/wrong_shape",
            #"{"operation":"eligibility","input":[]}"#
        )
        return (
            counts["eligibility"] ?? 0, counts["rewind_points"] ?? 0, counts["branch_view"] ?? 0
        )
    }
}

private func batchManifest(_ file: String) throws -> ContinuityJSON {
    let root = repositoryFixtures.deletingLastPathComponent().deletingLastPathComponent()
    return try ContinuityJSON.load(file: root.appending(path: "native/app-core/tests/\(file)"))
}

private func expectBatchEmpty(
    _ projection: (String) throws -> String, _ label: String, _ input: String
) throws {
    do {
        let output = try projection(input)
        throw ProjectionFixtureError.invalidFixture("\(label): malformed input returned \(output)")
    } catch PersonaCoreProjectionError.emptyResult {
        // The C ABI's specified failure result is mapped to an error, never treated as an empty JSON value.
    }
}

private func requireNameArray(_ value: ContinuityJSON, count: Int, label: String) throws -> [String] {
    let values = try ProjectionFixture.require(value.array, "\(label) names")
    guard values.count == count else {
        throw ProjectionFixtureError.invalidFixture("\(label) expects \(count) names, got \(values.count)")
    }
    var names: [String] = []
    for entry in values {
        guard let name = entry.string, !name.isEmpty else {
            throw ProjectionFixtureError.invalidFixture("\(label) has an empty or non-string name")
        }
        names.append(name)
    }
    guard Set(names).count == names.count else {
        throw ProjectionFixtureError.invalidFixture("\(label) repeats a case name")
    }
    return names
}

private func requireManifestNames(
    _ manifest: ContinuityJSON, _ key: String, count: Int, label: String
) throws -> [String] {
    let value = try ProjectionFixture.require(manifest[key], "\(label) manifest \(key)")
    return try requireNameArray(value, count: count, label: "\(label) manifest \(key)")
}

private func requireOrderedNames(
    _ cases: [ContinuityJSON], _ manifest: [String], label: String
) throws -> [String] {
    guard cases.count == manifest.count else {
        throw ProjectionFixtureError.invalidFixture("\(label) case count differs: \(cases.count)")
    }
    var names: [String] = []
    for (index, item) in cases.enumerated() {
        let name = try ProjectionFixture.require(item.text("name"), "\(label) case name")
        guard !name.isEmpty, name == manifest[index] else {
            throw ProjectionFixtureError.invalidFixture("\(label) case order differs at \(index): \(name)")
        }
        names.append(name)
    }
    return names
}

private func requireSwappedManifestDiffers(
    _ cases: [ContinuityJSON], _ names: [String], label: String
) throws {
    guard names.count >= 2 else {
        throw ProjectionFixtureError.invalidFixture("\(label) manifest has fewer than two names")
    }
    let caseNames = try cases.map { try ProjectionFixture.require($0.text("name"), "\(label) case name") }
    var swapped = names
    swapped.swapAt(0, 1)
    guard swapped != caseNames else {
        throw ProjectionFixtureError.invalidFixture("\(label) swapped manifest still matches the fixture order")
    }
}

private func jsonValue(_ root: ContinuityJSON, _ path: [String], label: String) throws -> ContinuityJSON {
    var current = root
    for key in path {
        guard let object = current.object, let next = object[key] else {
            throw ProjectionFixtureError.invalidFixture("\(label): missing \(key)")
        }
        current = next
    }
    return current
}

private func settingJSON(
    _ root: ContinuityJSON, _ path: [String], to replacement: ContinuityJSON, label: String
) throws -> ContinuityJSON {
    guard let key = path.first else { return replacement }
    guard var object = root.object, let child = object[key] else {
        throw ProjectionFixtureError.invalidFixture("\(label): missing \(key)")
    }
    object[key] = try settingJSON(child, Array(path.dropFirst()), to: replacement, label: label)
    return .object(object)
}

private func isASCIIDigits(_ text: Substring) -> Bool {
    !text.isEmpty && text.utf8.allSatisfy { (48...57).contains($0) }
}

private func isUTCTimestamp(_ text: String) -> Bool {
    guard text.hasSuffix("Z"), let separator = text.firstIndex(of: "T") else { return false }
    let afterSeparator = text.index(after: separator)
    let beforeZ = text.index(before: text.endIndex)
    guard afterSeparator < beforeZ else { return false }
    let date = text[..<separator]
    let time = text[afterSeparator..<beforeZ]
    let dateParts = date.split(separator: "-", omittingEmptySubsequences: false)
    guard dateParts.count == 3, dateParts[0].count == 4, dateParts[1].count == 2, dateParts[2].count == 2,
          dateParts.allSatisfy(isASCIIDigits) else { return false }
    let timeParts = time.split(separator: ":", omittingEmptySubsequences: false)
    guard timeParts.count == 3, timeParts[0].count == 2, timeParts[1].count == 2 else { return false }
    let seconds = timeParts[2].split(separator: ".", omittingEmptySubsequences: false)
    guard seconds.count == 1 || seconds.count == 2, seconds[0].count == 2,
          seconds.allSatisfy(isASCIIDigits) else { return false }
    if seconds.count == 2 {
        guard (1...9).contains(seconds[1].count) else { return false }
    }
    return isASCIIDigits(timeParts[0]) && isASCIIDigits(timeParts[1])
}
