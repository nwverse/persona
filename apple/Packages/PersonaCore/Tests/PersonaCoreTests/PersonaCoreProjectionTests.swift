import XCTest
import PersonaCore
import PersonaCoreTestSupport

final class PersonaCoreProjectionTests: XCTestCase {
    func testEveryAgentsListFixtureThroughTheRealCBinding() throws {
        let count = try ProjectionBindingReplay.sort()
        XCTAssertEqual(count, 67)
        print("PersonaCore Swift/C sort: \(count) agents_list cases, complete expected equality")
    }

    func testEveryAnswerFixtureThroughTheRealCBinding() throws {
        let counts = try ProjectionBindingReplay.answers()
        XCTAssertEqual(counts.questions, 15)
        XCTAssertEqual(counts.recommendations, 9)
        print("PersonaCore Swift/C answer: \(counts.questions) question + \(counts.recommendations) recommendation cases")
    }

    func testEveryStreamChunkFixtureThroughTheRealCBinding() throws {
        let count = try ProjectionBindingReplay.streamChunks()
        XCTAssertEqual(count, 21)
        print("PersonaCore Swift/C stream_chunks: \(count) complete {done, tail} objects")
    }

    func testEveryStaticTurnFixtureThroughTheRealCBindingAndIOSOverlay() throws {
        let result = try ProjectionBindingReplay.turns()
        XCTAssertEqual(result.cases, 57)
        XCTAssertEqual(result.turnObjects, 73)
        print("PersonaCore Swift/C turns: \(result.cases) static cases, \(result.turnObjects) complete turn objects")
    }

    func testEveryTaskIndexFixtureThroughTheRealCBinding() throws {
        let count = try ProjectionBindingReplay.taskIndex()
        XCTAssertEqual(count, 5)
        print("PersonaCore Swift/C task_index: \(count) complete objects plus the background receipt")
    }

    func testEveryViewedImageProjectionThroughTheRealCBinding() throws {
        let result = try ProjectionBindingReplay.viewedImages()
        XCTAssertEqual(result.completeObjects, 28)
        XCTAssertEqual(result.noLineBoundaries, 8)
        print("PersonaCore Swift/C viewed_images: \(result.completeObjects) complete objects, \(result.noLineBoundaries) no-line boundaries")
    }

    func testEveryNeedsYouFixtureThroughTheRealCBinding() throws {
        let count = try ProjectionBindingReplay.needsYou()
        XCTAssertEqual(count, 18)
        print("PersonaCore Swift/C needs_you: \(count) complete objects plus the offset snapshot")
    }

    func testEverySidebarChatFixtureThroughTheRealCBinding() throws {
        let count = try ProjectionBindingReplay.sidebarChats()
        XCTAssertEqual(count, 39)
        print("PersonaCore Swift/C sidebar_chats: \(count) complete ordered sections")
    }

    func testEverySessionSearchFixtureThroughTheRealCBinding() throws {
        let result = try ProjectionBindingReplay.sessionSearch()
        XCTAssertEqual(result.queries, 32)
        XCTAssertEqual(result.webCompatibility, 2)
        print("PersonaCore Swift/C session_search: \(result.queries) shared queries, \(result.webCompatibility) Web compatibility cases")
    }

    func testEveryChatSearchFixtureThroughTheRealCBinding() throws {
        let count = try ProjectionBindingReplay.chatSearch()
        XCTAssertEqual(count, 20)
        print("PersonaCore Swift/C chat_search: \(count) ordered field objects plus tool-input and injected boundaries")
    }

    func testEveryInboxFixtureThroughTheRealCBinding() throws {
        let count = try ProjectionBindingReplay.inbox()
        XCTAssertEqual(count, 65)
        print("PersonaCore Swift/C inbox: \(count) complete results across 10 fixture files")
    }

    func testEveryEntriesFixtureThroughTheRealCBinding() throws {
        let counts = try ProjectionBindingReplay.entries()
        XCTAssertEqual(counts.full, 64)
        XCTAssertEqual(counts.tray, 13)
        print("PersonaCore Swift/C entries: \(counts.full) complete snapshots and \(counts.tray) tray-only cases")
    }

    func testEveryTriageFixtureThroughTheRealCBinding() throws {
        let counts = try ProjectionBindingReplay.triage()
        XCTAssertEqual(counts.decisions, 75)
        XCTAssertEqual(counts.groups, 14)
        XCTAssertEqual(counts.related, 3)
        print(
            "PersonaCore Swift/C triage: \(counts.decisions) decisions, \(counts.groups) groups and \(counts.related) related key sets"
        )
    }

    func testEveryCardActionFixtureThroughTheRealCBinding() throws {
        let counts = try ProjectionBindingReplay.cardActions()
        XCTAssertEqual(counts.primary, 33)
        XCTAssertEqual(counts.supplemental, 4)
        print(
            "PersonaCore Swift/C card_actions: \(counts.primary) ordered cards and \(counts.supplemental) leader/review cases"
        )
    }

    func testEveryBackgroundFoldFixtureThroughTheRealCBinding() throws {
        let counts = try ProjectionBindingReplay.backgroundFold()
        XCTAssertEqual(counts.cases, 20)
        XCTAssertEqual(counts.additionalLocks, 2)
        print(
            "PersonaCore Swift/C background_fold: \(counts.cases) folds and \(counts.additionalLocks) additional settled locks"
        )
    }

    func testEverySideFoldFixtureThroughTheRealCBinding() throws {
        let count = try ProjectionBindingReplay.sideFold()
        XCTAssertEqual(count, 15)
        print("PersonaCore Swift/C side_fold: \(count) complete fold/row/card objects")
    }

    func testEveryDeepLinksFixtureThroughTheRealCBinding() throws {
        let counts = try ProjectionBindingReplay.deepLinks()
        XCTAssertEqual(counts.build, 28)
        XCTAssertEqual(counts.links, 4)
        XCTAssertEqual(counts.parse, 78)
        XCTAssertEqual(counts.ownerPaths, 12)
        XCTAssertEqual(counts.desktopRoutes, 14)
        print(
            "PersonaCore Swift/C deep_links: \(counts.build) build, \(counts.links) links, \(counts.parse) parse, \(counts.ownerPaths) owner paths, \(counts.desktopRoutes) desktop routes"
        )
    }

    func testEveryRewindEditFixtureThroughTheRealCBinding() throws {
        let counts = try ProjectionBindingReplay.rewindEdit()
        XCTAssertEqual(counts.eligibility, 36)
        XCTAssertEqual(counts.rewindPoints, 26)
        XCTAssertEqual(counts.branchView, 8)
        print(
            "PersonaCore Swift/C rewind_edit: \(counts.eligibility) eligibility, \(counts.rewindPoints) rewind points and \(counts.branchView) branch views"
        )
    }

    func testJSONComparisonKeepsLargeIntegersAndScalarFailuresExact() throws {
        let larger = try ProjectionFixture.decode("9007199254740993", "large integer")
        let smaller = try ProjectionFixture.decode("9007199254740992", "adjacent integer")
        try ProjectionFixture.assertWrongExpectationIsRejected(
            larger, wrong: smaller, label: "JSON integers above 2^53 remain distinct"
        )
        try ProjectionFixture.assertWrongExpectationIsRejected(
            .number("1"), wrong: .number("0"), label: "scalar mismatches are catchable Swift errors"
        )
        let original = try ProjectionFixture.decode("9007199254740993", "encoded integer")
        XCTAssertEqual(try original.encoded(), "9007199254740993")
        let negative = try ProjectionFixture.decode("-9007199254740992", "adjacent negative integer")
        XCTAssertNotEqual(negative, try ProjectionFixture.decode("-9007199254740991", "another negative integer"))
        try ProjectionFixture.assertWrongExpectationIsRejected(
            .bool(true), wrong: .number("1"), label: "JSON booleans are not numbers"
        )
        try ProjectionFixture.assertWrongExpectationIsRejected(
            .bool(false), wrong: .number("0"), label: "JSON false is not zero"
        )
        // Programmatic invalid numeric text must throw rather than reach Foundation's non-finite exception.
        XCTAssertThrowsError(try ContinuityJSON.number("nan").encoded())
        XCTAssertThrowsError(try ContinuityJSON.array([.number("nan")]).encoded())
        XCTAssertThrowsError(try ProjectionFixture.decode("1e1000", "out-of-range exponent"))
    }

    func testMalformedInputMapsToTheCErrorResult() throws {
        // Every malformed-input path must reach the adapter's explicit C failure mapping, not a JSON decoder's nil.
        for projection in [
            PersonaCoreProjections.sort,
            PersonaCoreProjections.answer,
            PersonaCoreProjections.displayAnswer,
            PersonaCoreProjections.streamChunks,
            PersonaCoreProjections.turns,
            PersonaCoreProjections.taskIndex,
            PersonaCoreProjections.viewedImages,
            PersonaCoreProjections.needsYou,
            PersonaCoreProjections.sidebarChats,
            PersonaCoreProjections.sessionSearch,
            PersonaCoreProjections.chatSearch,
            PersonaCoreProjections.inbox,
            PersonaCoreProjections.entries,
            PersonaCoreProjections.triage,
            PersonaCoreProjections.cardActions,
            PersonaCoreProjections.backgroundFold,
            PersonaCoreProjections.sideFold,
            PersonaCoreProjections.deepLinks,
            PersonaCoreProjections.rewindEdit,
        ] {
            XCTAssertThrowsError(try projection("")) { error in
                XCTAssertEqual(error as? PersonaCoreProjectionError, .emptyResult)
            }
        }
    }
}
