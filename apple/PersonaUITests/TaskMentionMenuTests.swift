import UIKit
import XCTest

/// Typing "@" in Persona's conversation when it has dozens of tasks (forty open, six finished): the @ list is one
/// compact list anchored to the composer (at most five and a half rows and 40% of the page above the keyboard, clear of
/// the header), the tasks that need you and run first, finished ones out until a typed word finds them, and a last row
/// counting the rest. It scrolls inside, and it closes every way: a swipe down at its top, deleting the @, sending, a tap
/// outside, hiding the keyboard, another conversation, Escape; ↓ and Return pick with a hardware keyboard.
///
/// Mock hub (any free port), TEST_RUNNER_PERSONA_MENTION_TASKS_HUB for xcodebuild:
///   MOCK_TASKS=1 MOCK_TASKS_DOCK=mentions scripts/mock/mock_hub.py
/// Hardware keys: TEST_RUNNER_PERSONA_HARDWARE_KEYS=1 (the simulator does not always deliver synthetic keys, as
/// ReturnSendsUITests). Screenshots: TEST_RUNNER_PERSONA_SHOTS=<dir>, TEST_RUNNER_PERSONA_SHOTS_APPEARANCE=light|dark.
final class TaskMentionMenuTests: XCTestCase {
    private var hub = ""
    private static let main = "server/b2e4d6f8-0000-4000-8000-000000000001"
    private static let other = "b2e4d6f8-0000-4000-8000-000000000002"
    /// Of the forty (`MOCK_TASKS_DOCK=mentions`): one that needs you (the photo sync's Agent), one that runs (the /orders
    /// one's), a finished one and another that needs you, picked by its number.
    private static let needsYou = "mention-menu.task:todo_task_mention_12"
    private static let working = "mention-menu.task:todo_task_mention_24"
    private static let finished = "mention-menu.task:todo_task_mention_07"
    private static let twelve = "mention-menu.task:todo_task_mention_12"

    private var env: [String: String] { ProcessInfo.processInfo.environment }

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard let hub = env["PERSONA_MENTION_TASKS_HUB"] else {
            throw XCTSkip("needs MOCK_TASKS=1 MOCK_TASKS_DOCK=mentions scripts/mock/mock_hub.py (PERSONA_MENTION_TASKS_HUB)")
        }
        self.hub = hub
    }

    @MainActor private func launch() -> XCUIApplication {
        _ = try? Data(contentsOf: URL(string: hub + "/mock/reset")!)
        let app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-openChatsFresh", "YES", "-ui.scheme", env["PERSONA_SHOTS_APPEARANCE"] ?? "system",
                               "-ui.questionCardHeight", "", "-showSameIcon", "YES", "-app.tab", "assistant", "-tab", "assistant", "-openAssistant", Self.main]
        app.launchPinned()
        return app
    }

    // MARK: - Compact, ranked, scrolling

    @MainActor func testManyTasksOpenACompactRankedListThatScrolls() {
        let app = launch()
        let field = openList(app)
        let menu = mentionMenu(app)
        let first = app.buttons[Self.needsYou]
        XCTAssertTrue(first.waitForExistence(timeout: 15), "the task that needs you is not listed:\n\(app.debugDescription)")
        XCTAssertTrue(app.staticTexts["mention-menu.tasks"].exists, "no tasks heading")
        let more = app.staticTexts["mention-menu.more"]
        XCTAssertTrue(more.exists, "no row counting the tasks left out")
        XCTAssertNotNil(more.label.range(of: #"\d+"#, options: .regularExpression), "the last row says no count: \(more.label)")
        settle()
        shot(app, "many-open")

        // Compact and anchored: no taller than five and a half rows or 40% of the window, right over the composer, and
        // clear of the header at the top.
        let window = app.windows.firstMatch.frame
        XCTAssertLessThanOrEqual(menu.frame.height, first.frame.height * 6.5, "taller than about six rows: \(menu.frame)")
        XCTAssertLessThanOrEqual(menu.frame.height, window.height * 0.45, "taller than 40% of the page: \(menu.frame)")
        XCTAssertGreaterThan(menu.frame.minY, window.minY + window.height * 0.15, "the list reaches the header: \(menu.frame)")
        XCTAssertLessThanOrEqual(menu.frame.maxY, field.frame.minY + 1, "the list is not over the composer: \(menu.frame) \(field.frame)")

        // Ranked: what needs you, then what runs; finished ones are left out.
        let working = app.buttons[Self.working]
        XCTAssertTrue(working.exists, "the running task is not listed")
        XCTAssertLessThan(first.frame.minY, working.frame.minY, "the task that needs you is not first")
        XCTAssertFalse(app.buttons[Self.finished].exists, "a finished task is listed with nothing typed")
        XCTAssertFalse(app.buttons["mention-menu.task:todo_task_align"].exists, "a task that never started is listed")

        // It scrolls inside: the first row goes up out of it, and comes back.
        XCTAssertTrue(first.isHittable)
        XCTAssertFalse(more.isHittable, "the whole list fits: nothing to scroll")
        menu.swipeUp()
        settle()
        XCTAssertFalse(first.isHittable, "the list did not scroll")
        XCTAssertTrue(menu.exists, "scrolling closed the list")
        menu.swipeDown(velocity: .slow)
        settle()
        menu.swipeDown(velocity: .slow)
        settle()
        if !first.isHittable, menu.exists { menu.swipeDown(velocity: .slow); settle() }

        // A typed word narrows the tasks and finds a finished one too; the count row goes.
        if !menu.exists { field.typeText(XCUIKeyboardKey.delete.rawValue); field.typeText("@") }
        field.typeText("07")
        XCTAssertTrue(app.buttons[Self.finished].waitForExistence(timeout: 5), "a finished task the word matches is not listed:\n\(app.debugDescription)")
        XCTAssertFalse(app.buttons[Self.working].exists, "a task the word does not match is listed")
        XCTAssertFalse(app.buttons[Self.needsYou].exists, "a task the word does not match is listed")
        XCTAssertFalse(more.exists, "every match fits, yet the count row stayed")
        settle()
        shot(app, "many-filtered")

        // A pick routes the next message to that task and takes the @word out.
        field.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: 2))
        field.typeText("12")
        let twelve = app.buttons[Self.twelve]
        XCTAssertTrue(twelve.waitForExistence(timeout: 5), "the word did not find task 12:\n\(app.debugDescription)")
        twelve.tap()
        XCTAssertTrue(app.descendants(matching: .any)["composer-route-top"].firstMatch.waitForExistence(timeout: 5),
                      "the pick did not route the message:\n\(app.debugDescription)")
        XCTAssertTrue(waitEmpty(field), "the @word stayed: \(String(describing: field.value))")
        XCTAssertTrue(menu.waitForNonExistence(timeout: 5), "the list stayed open after a pick")
        unroute(app)
    }

    // MARK: - Closing

    @MainActor func testTheListClosesEveryWay() {
        let app = launch()
        let field = openList(app)
        let menu = mentionMenu(app)

        // A swipe down at its top: the @word stays and so does the keyboard; typing on keeps the list away.
        menu.swipeDown()
        XCTAssertTrue(menu.waitForNonExistence(timeout: 5), "a swipe down did not close the list")
        XCTAssertEqual(field.value as? String, "@")
        field.typeText("a")
        sleep(1)
        XCTAssertFalse(menu.exists, "the list came back while the same @word was typed on")
        // Deleting the @ closes it; typed again, it opens again.
        field.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: 2))
        XCTAssertTrue(waitEmpty(field))
        field.typeText("@")
        XCTAssertTrue(menu.waitForExistence(timeout: 5), "a new @ did not open the list again")
        field.typeText(XCUIKeyboardKey.delete.rawValue)
        XCTAssertTrue(menu.waitForNonExistence(timeout: 5), "deleting the @ did not close the list")

        // Sending.
        field.typeText("@")
        XCTAssertTrue(menu.waitForExistence(timeout: 5))
        let send = app.buttons["shell-composer-send"]
        XCTAssertTrue(send.waitForExistence(timeout: 5))
        send.tap()
        XCTAssertTrue(menu.waitForNonExistence(timeout: 5), "sending did not close the list")
        XCTAssertTrue(waitEmpty(field), "the sent draft stayed")

        // A tap outside, on the conversation above the list and the row of entries over it (the keyboard goes with it).
        field.tap()
        field.typeText("@")
        XCTAssertTrue(menu.waitForExistence(timeout: 5))
        conversation(app, above: menu).tap()
        XCTAssertTrue(menu.waitForNonExistence(timeout: 5), "a tap outside did not close the list")

        // Hiding the keyboard: a drag down on the conversation (the iPad's keyboard has a key of its own). The caret goes
        // after the @ left in the draft, and the list opens again with the keyboard.
        field.coordinate(withNormalizedOffset: CGVector(dx: 0.97, dy: 0.5)).tap()
        XCTAssertTrue(menu.waitForExistence(timeout: 5), "the @ left in the draft did not open the list with the keyboard")
        let hide = app.keyboards.buttons["Hide keyboard"]
        if hide.exists {
            hide.tap()
        } else {
            let start = conversation(app, above: menu)
            start.press(forDuration: 0.05, thenDragTo: start.withOffset(CGVector(dx: 0, dy: 160)))
        }
        XCTAssertTrue(menu.waitForNonExistence(timeout: 5), "hiding the keyboard did not close the list")

        // Another conversation.
        field.coordinate(withNormalizedOffset: CGVector(dx: 0.97, dy: 0.5)).tap()
        XCTAssertTrue(menu.waitForExistence(timeout: 5))
        app.open(URL(string: "persona://open?machine=server&session=\(Self.other)")!)
        XCTAssertTrue(menu.waitForNonExistence(timeout: 10), "the list stayed over another conversation")
    }

    // MARK: - A hardware keyboard

    @MainActor func testHardwareArrowsAndReturnPickAndEscapeCloses() throws {
        guard env["PERSONA_HARDWARE_KEYS"] == "1" else { throw XCTSkip("needs TEST_RUNNER_PERSONA_HARDWARE_KEYS=1") }
        let app = launch()
        let field = openList(app)
        let menu = mentionMenu(app)
        XCTAssertTrue(app.buttons[Self.needsYou].waitForExistence(timeout: 15))

        // Escape closes; the @word stays.
        app.typeKey(XCUIKeyboardKey.escape.rawValue, modifierFlags: [])
        XCTAssertTrue(menu.waitForNonExistence(timeout: 5), "Escape did not close the list")
        XCTAssertEqual(field.value as? String, "@")

        // ↓ moves to the second row and Return picks it: its route, no line break, no message.
        field.typeText(XCUIKeyboardKey.delete.rawValue)
        field.typeText("@")
        XCTAssertTrue(menu.waitForExistence(timeout: 5))
        settle()
        let rows = app.buttons.matching(NSPredicate(format: "identifier BEGINSWITH 'mention-menu.task:'")).allElementsBoundByIndex
            .sorted { $0.frame.minY < $1.frame.minY }
        XCTAssertGreaterThan(rows.count, 2, "too few task rows:\n\(app.debugDescription)")
        let second = app.buttons[rows[1].identifier]
        app.typeKey(XCUIKeyboardKey.downArrow.rawValue, modifierFlags: [])
        settle()
        XCTAssertTrue(second.isSelected, "↓ did not move to the second row:\n\(app.debugDescription)")
        shot(app, "hardware-keys")
        app.typeKey(XCUIKeyboardKey.return.rawValue, modifierFlags: [])
        let route = app.descendants(matching: .any)["composer-route-top"].firstMatch
        XCTAssertTrue(route.waitForExistence(timeout: 5), "Return did not pick the row:\n\(app.debugDescription)")
        XCTAssertTrue(waitEmpty(field), "Return left the @word or a line break: \(String(describing: field.value))")
        XCTAssertTrue(menu.waitForNonExistence(timeout: 5))
        unroute(app)
    }

    // MARK: - Helpers

    /// The composer with the keyboard up, an empty draft and "@" typed: the list is open.
    @MainActor private func openList(_ app: XCUIApplication) -> XCUIElement {
        let field = app.descendants(matching: .any)["shell-composer-field"].firstMatch
        XCTAssertTrue(field.waitForExistence(timeout: 30), "no composer:\n\(app.debugDescription)")
        field.tap()
        clear(field) // drafts are kept across runs
        field.typeText("@")
        XCTAssertTrue(mentionMenu(app).waitForExistence(timeout: 10), "no @ list:\n\(app.debugDescription)")
        return field
    }

    /// A point on the conversation itself: above the row of entries over the composer (or the list, without one), below
    /// the header.
    @MainActor private func conversation(_ app: XCUIApplication, above menu: XCUIElement) -> XCUICoordinate {
        let entries = app.buttons["action-bar.to-decide"].firstMatch
        let top = entries.exists ? entries.frame.minY : menu.frame.minY
        return app.coordinate(withNormalizedOffset: .zero).withOffset(CGVector(dx: app.frame.midX, dy: top - 28))
    }

    @MainActor private func mentionMenu(_ app: XCUIApplication) -> XCUIElement {
        app.descendants(matching: .any)["mention-menu"].firstMatch
    }

    /// Sends the next message to Persona again (the route chip's ×), so later runs start without a route.
    @MainActor private func unroute(_ app: XCUIApplication) {
        let route = app.descendants(matching: .any)["composer-route-top"].firstMatch
        guard route.exists else { return }
        route.buttons.firstMatch.tap()
        XCTAssertTrue(route.waitForNonExistence(timeout: 5), "the route stayed")
    }

    @MainActor private func settle(_ seconds: TimeInterval = 0.8) { RunLoop.current.run(until: Date().addingTimeInterval(seconds)) }

    @MainActor private func waitEmpty(_ field: XCUIElement) -> Bool {
        let until = Date.now.addingTimeInterval(5)
        func empty() -> Bool { let v = field.value as? String ?? ""; return v.isEmpty || v == field.placeholderValue }
        while !empty(), Date.now < until { usleep(200_000) }
        return empty()
    }

    @MainActor private func clear(_ field: XCUIElement) {
        for _ in 1...3 {
            let value = field.value as? String ?? ""
            let typed = value == field.placeholderValue ? 0 : value.count
            guard typed > 0 else { return }
            field.coordinate(withNormalizedOffset: CGVector(dx: 0.97, dy: 0.5)).tap()
            field.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: typed + 2))
        }
    }

    @MainActor private func shot(_ app: XCUIApplication, _ name: String) {
        let s = app.screenshot()
        let a = XCTAttachment(screenshot: s)
        a.name = name
        a.lifetime = .keepAlways
        add(a)
        guard let dir = env["PERSONA_SHOTS"] else { return }
        let look = env["PERSONA_SHOTS_APPEARANCE"].map { "-" + $0 } ?? ""
        let device = UIDevice.current.userInterfaceIdiom == .pad ? "-ipad" : "-iphone"
        try? s.pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent("task-mention-\(name)\(device)\(look).png"))
    }
}
