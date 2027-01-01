import XCTest

/// A bot's chats on the phone (#50237): each waiting question opens the chat that asks it, the bot's row its Home Chat; a
/// Home Chat that moved on says so and keeps the draft; and a new chat starts once through a lost answer. Against
/// scripts/mock/mock_hub.py with MOCK_ORCA_BOTS=1 MOCK_BOT_CHATS=1 (TEST_RUNNER_PERSONA_BOT_HUB), in the Tab Bar layouts
/// and the Sidebar's; screenshots in PERSONA_SHOTS, with PERSONA_SHOTS_SUFFIX appended to each name.
final class BotChatsUITests: XCTestCase {
    private var app: XCUIApplication!
    private var hub = ""
    private let home = "macbook/b0755000-0000-4000-8000-000000000001", branch = "macbook/b0755000-0000-4000-9000-000000000001"

    override func setUpWithError() throws { continueAfterFailure = false }

    override func tearDown() {
        if let app, (testRun?.totalFailureCount ?? 0) > 0 {
            let a = XCTAttachment(screenshot: app.screenshot())
            a.lifetime = .keepAlways
            add(a)
        }
        super.tearDown()
    }

    private func shot(_ name: String) {
        let env = ProcessInfo.processInfo.environment
        guard let dir = env["PERSONA_SHOTS"] else { return }
        try? XCUIScreen.main.screenshot().pngRepresentation
            .write(to: URL(fileURLWithPath: dir).appendingPathComponent("bot-chats-\(name)\(env["PERSONA_SHOTS_SUFFIX"] ?? "").png"))
    }

    @discardableResult private func mock(_ query: String) throws -> [String: Any] {
        let data = try Data(contentsOf: URL(string: hub + "/mock/bot-chats?" + query)!)
        return try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
    }

    @MainActor private func openBots(_ arguments: [String] = [], navigation: String = "separate") throws {
        guard let address = ProcessInfo.processInfo.environment["PERSONA_BOT_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_ORCA_BOTS=1 MOCK_BOT_CHATS=1 (PERSONA_BOT_HUB)")
        }
        hub = address
        _ = try Data(contentsOf: URL(string: hub + "/mock/reset")!)
        app = XCUIApplication()
        app.launchEnvironment["PERSONA_UI_TEST_SESSION"] = "1"
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-tab", "dev", "-dev.openChat", "", "-dev.grouping", "state", "-app.navigation", navigation] + arguments
        app.launchPinned()
        if navigation == "sidebar" {
            let drawer = app.buttons["sidebar-drawer-button"].firstMatch
            if drawer.waitForExistence(timeout: 30) { drawer.tap() }
        }
        let entry = app.buttons["agents.personal"].firstMatch
        XCTAssertTrue(entry.waitForExistence(timeout: 30), app.debugDescription)
        XCTAssertTrue((entry.value as? String ?? "").contains("1"), "the entry says one bot waits: \(entry.value ?? "")")
        shot("entry-" + navigation)
        entry.tap()
        XCTAssertTrue(text("Launch on Tuesday or Thursday?").waitForExistence(timeout: 15), app.debugDescription)
    }

    @MainActor private func text(_ words: String) -> XCUIElement {
        app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", words)).firstMatch
    }

    @MainActor private func shows(_ session: String, _ why: String) {
        let title = app.descendants(matching: .any).matching(NSPredicate(format: "identifier == 'chat.title' AND value == %@", session)).firstMatch
        XCTAssertTrue(title.waitForExistence(timeout: 15), why + "\n" + app.debugDescription)
    }

    @MainActor private func back() {
        let button = app.buttons.matching(NSPredicate(format: "label IN %@", ["Back", "返回"])).firstMatch
        XCTAssertTrue(button.waitForExistence(timeout: 10), app.debugDescription)
        button.tap()
    }

    /// Both questions of one bot are reachable, each in its own chat, and the row between them still goes Home.
    @MainActor private func questionsOpenTheirChats(navigation: String) throws {
        try openBots(navigation: navigation)
        shot("list-" + navigation)
        text("Launch on Tuesday or Thursday?").tap()
        shows(branch, "the branch's question opens the branch")
        XCTAssertTrue(text("Tuesday").waitForExistence(timeout: 10), "its card is there to answer")
        XCTAssertTrue(text("Release bot").exists && text("Launch week plan").exists, "the header names the bot and the chat")
        shot("branch-" + navigation)
        back()
        XCTAssertTrue(text("Publish the 2.4 notes today?").waitForExistence(timeout: 10))
        text("Publish the 2.4 notes today?").tap()
        shows(home, "the other question is Home's")
        back()
        text("Release bot").tap()
        shows(home, "the bot's row opens Home")
    }

    @MainActor func testQuestionsOpenTheirChats() throws { try questionsOpenTheirChats(navigation: "separate") }
    @MainActor func testQuestionsOpenTheirChatsInTheTabBarLayout() throws { try questionsOpenTheirChats(navigation: "tabs") }
    @MainActor func testQuestionsOpenTheirChatsInTheSidebarLayout() throws { try questionsOpenTheirChats(navigation: "sidebar") }

    @MainActor func testAHomeChatThatMovedOnKeepsTheDraft() throws {
        try openBots()
        text("Publish the 2.4 notes today?").tap()
        shows(home, "Home")
        let field = app.descendants(matching: .any)["shell-composer-field"].firstMatch
        XCTAssertTrue(field.waitForExistence(timeout: 10), app.debugDescription)
        field.tap()
        field.typeText("Half a thought")
        let moved = try XCTUnwrap(mock("move_home=1")["home"] as? String)
        let go = app.buttons["bot-home-moved.open"].firstMatch
        XCTAssertTrue(go.waitForExistence(timeout: 5), "said within five seconds\n" + app.debugDescription)
        shows(home, "the page did not go anywhere by itself")
        XCTAssertTrue((field.value as? String ?? "").contains("Half a thought"), "the draft stays")
        shot("home-moved")
        go.tap()
        shows("macbook/" + moved, "one tap goes to the new Home Chat")
        XCTAssertFalse((field.value as? String ?? "").contains("Half a thought"), "and does not take the draft along")
        back()
        text("Launch on Tuesday or Thursday?").tap()
        shows(branch, "the list still opens what it names")
    }

    @MainActor func testANewChatStartsOnceThroughALostAnswer() throws {
        try openBots(["-showBotChats", "YES"])
        text("Publish the 2.4 notes today?").tap()
        let new = app.descendants(matching: .any)["bot-chats.new"].firstMatch
        XCTAssertTrue(new.waitForExistence(timeout: 15), app.debugDescription)
        shot("sheet")
        try mock("lose=1")
        new.tap()
        XCTAssertTrue(app.descendants(matching: .any)["bot-chats.failure"].firstMatch.waitForExistence(timeout: 10), app.debugDescription)
        XCTAssertEqual((try mock("")["made"] as? [String])?.count, 1, "the chat was started; only the answer was lost")
        shot("sheet-lost")
        new.tap()
        let made = try XCTUnwrap(try mock("")["made"] as? [String])
        XCTAssertEqual(made.count, 1)
        shows("macbook/" + made[0], "the retry opens that very chat")
        let starts = try XCTUnwrap(try mock("")["starts"] as? [String])
        XCTAssertEqual(starts.count, 2)
        XCTAssertEqual(Set(starts).count, 1, "one request, asked twice")
        // In place: Back is the list's, and the bot's row goes Home, not to the chat the page was left on.
        back()
        text("Publish the 2.4 notes today?").tap()
        shows(home, "Home again")
    }
}
