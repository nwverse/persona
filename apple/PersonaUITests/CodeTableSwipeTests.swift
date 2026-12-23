import XCTest

/// A table with a column of inline code in Persona's conversation (#39801): on a phone it was cut at the reply's right
/// edge with no fade and nothing to scroll. Drawn as it is measured, it either fits whole or scrolls, the fade saying so;
/// a real drag takes it to its last column without quoting the reply, and a drag back from near the left edge scrolls it
/// back without opening the drawer.
///   PORT=18801 MOCK_REPLY_TABLE=code python3 scripts/mock/mock_hub.py &
///   TEST_RUNNER_PERSONA_CODE_TABLE_HUB=http://127.0.0.1:18801 xcodebuild test … -only-testing:PersonaUITests/CodeTableSwipeTests
final class CodeTableSwipeTests: XCTestCase {
    private var app: XCUIApplication!
    private var env: [String: String] { ProcessInfo.processInfo.environment }

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard env["PERSONA_CODE_TABLE_HUB"] != nil else {
            throw XCTSkip("needs MOCK_REPLY_TABLE=code scripts/mock/mock_hub.py (PERSONA_CODE_TABLE_HUB)")
        }
    }

    @MainActor private func launch() {
        let hub = env["PERSONA_CODE_TABLE_HUB"]!
        _ = try? Data(contentsOf: URL(string: hub + "/mock/reset")!)
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-openChatsFresh", "YES", "-tab", "assistant", "-app.tab", "assistant",
                               "-openAssistant", "server/b2e4d6f8-0000-4000-8000-000000000001", "-openAssistantSidebar", "NO",
                               "-ui.scheme", env["PERSONA_SHOTS_APPEARANCE"] ?? "dark", "-showSameIcon", "YES"]
        app.launchPinned()
        acceptIconAlert()
    }

    @MainActor private func shot(_ name: String) {
        let image = app.screenshot()
        let a = XCTAttachment(screenshot: image)
        a.name = "code table \(name)"
        a.lifetime = .keepAlways
        add(a)
        guard let dir = env["PERSONA_SHOTS"] else { return }
        let look = env["PERSONA_SHOTS_APPEARANCE"] ?? "dark"
        try? image.pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent("code-table-\(name)-\(look).png"))
    }

    /// A header cell of the table lowest on screen (the reply ends with the table in a list).
    @MainActor private func lowest(_ label: String) -> XCUIElement {
        let all = app.staticTexts.matching(NSPredicate(format: "label == %@", label)).allElementsBoundByIndex
        return all.filter { $0.exists && $0.frame.height > 0 }.max { $0.frame.minY < $1.frame.minY } ?? app.staticTexts[label]
    }

    /// The last column's header.
    @MainActor private var lastHeader: XCUIElement { lowest("可能的原因") }

    @MainActor private var quotes: XCUIElement { app.descendants(matching: .any).matching(identifier: "composer.quotes").firstMatch }
    @MainActor private var drawer: XCUIElement { app.descendants(matching: .any)["assistant-sidebar"] }

    /// A drag across the row of `header` from `x` (points from the window's left) by `dx`.
    @MainActor private func drag(from x: CGFloat, by dx: CGFloat) {
        let y = lastHeader.frame.midY + 60 // in the table's first row, under its header
        let from = app.coordinate(withNormalizedOffset: .zero).withOffset(CGVector(dx: x, dy: y))
        from.press(forDuration: 0.05, thenDragTo: from.withOffset(CGVector(dx: dx, dy: 0)), withVelocity: .default, thenHoldForDuration: 0.3)
        sleep(1)
    }

    @MainActor func testTheTableFitsOrScrollsToItsLastColumn() {
        launch()
        let end = app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH %@", "要我先改重试间隔")).firstMatch
        XCTAssertTrue(end.waitForExistence(timeout: 30), "the reply did not open:\n\(app.debugDescription)")
        let header = lastHeader
        XCTAssertTrue(header.waitForExistence(timeout: 5), "no table:\n\(app.debugDescription)")
        sleep(1)
        let window = app.windows.firstMatch.frame
        shot("before")
        guard header.frame.maxX > window.maxX - 12 else { return } // it fits whole: nothing to scroll
        let left = lowest("问题").frame.minX // where the table starts, before it moves
        // Cut at the right: it scrolls, and its fade says there is more.
        let more = app.otherElements["table-more"]
        XCTAssertTrue(more.exists, "the table runs past the right edge with no fade (it does not scroll):\n\(app.debugDescription)")
        for _ in 0..<8 where lastHeader.frame.maxX > window.maxX - 12 {
            drag(from: window.width * 0.75, by: -260)
            XCTAssertFalse(quotes.exists, "a drag on the table, with more of it to the right, quoted the reply")
        }
        XCTAssertLessThanOrEqual(lastHeader.frame.maxX, window.maxX - 12, "the drags never brought its last column on screen")
        shot("scrolled")
        // Back from just inside the table's left edge: the table scrolls back; the drawer stays shut.
        let scrolledTo = lastHeader.frame.minX
        drag(from: left + 10, by: 220)
        XCTAssertGreaterThan(lastHeader.frame.minX, scrolledTo + 40, "the drag back did not scroll the table")
        XCTAssertFalse(drawer.exists && drawer.frame.maxX > 40, "the drag back on the table opened the drawer")
        XCTAssertTrue(end.exists, "the conversation is gone after the drags")
    }
}
