import XCTest

/// A long code block's title bar (the fence's language and Copy) stays under the chat's header while the block scrolls
/// under it, Copy still copies there, and the bar leaves with the block's bottom edge (#25186). A short block's bar
/// stays where it is. Against scripts/mock/mock_hub.py with MOCK_CODE_BAR=1: an Agents chat whose answer has a short
/// bash block, a 140-line Python block and words after it.
///   PORT=18960 MOCK_CODE_BAR=1 python3 scripts/mock/mock_hub.py &
///   TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:18960 xcodebuild test … -only-testing:PersonaUITests/CodeBarPinUITests
/// Light and dark, one after the other. PERSONA_SHOTS: a directory that gets the screenshots (the long block scrolled to
/// its middle, its bottom edge up at the header, the short block at rest).
final class CodeBarPinUITests: XCTestCase {
    private let chat = "macbook/a1f3c2d4-0000-4000-8000-000000025186"
    private var app: XCUIApplication!

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] != nil else {
            throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_CODE_BAR=1 (PERSONA_MOCK_HUB)")
        }
    }

    @MainActor func testALongBlocksBarStaysUnderTheHeader() throws {
        for scheme in ["light", "dark"] {
            open(scheme)
            let window = app.windows.firstMatch.frame
            let code = text("option_33")
            XCTAssertTrue(code.waitForExistence(timeout: 10), "\(scheme): the long block's code is not there")

            // Its middle in the middle of the screen: its top is far above, under the header.
            drag(code, to: window.midY) { $0.midY }
            let bar = longBlockCopy()
            XCTAssertTrue(bar.isHittable, "\(scheme): the long block's Copy is not on screen in the middle of the block")
            XCTAssertLessThan(code.frame.minY, bar.frame.minY - 300, "\(scheme): the block's top is not far above its bar")
            XCTAssertLessThan(bar.frame.minY, window.height * 0.3, "\(scheme): the bar is not at the top of the chat")
            let line = bar.frame.minY
            save("middle-\(scheme)")
            // Right under the header: its title is just above the bar.
            let title = app.buttons["chat.compactTitle"]
            if title.exists {
                XCTAssertLessThan(bar.frame.minY - title.frame.maxY, 24, "\(scheme): the bar is not right under the header (\(title.frame), \(bar.frame))")
            }
            bar.tap()
            XCTAssertTrue(toast("已拷贝代码").waitForExistence(timeout: 3), "\(scheme): Copy on the pinned bar copied nothing")
            sleep(3) // the notice gone before the next shot

            // The block's bottom edge come up to where the bar was: the bar goes up with it.
            drag(code, to: line) { $0.maxY }
            save("end-\(scheme)")
            let gone = longBlockCopy().frame
            XCTAssertLessThan(gone.minY, line - 10,
                              "\(scheme): the bar did not leave with the block's bottom edge (code \(code.frame), bar \(gone), line \(line))")

            // The short block, at rest: its bar on its own top.
            let short = text("pip install -r requirements.txt")
            drag(short, to: window.midY) { $0.midY }
            save("short-\(scheme)")
            app.terminate()
        }
    }

    @MainActor private func open(_ scheme: String) {
        let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"]!
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app = XCUIApplication()
        app.launchArguments = ["-pairURL", pair, "-tab", "dev", "-openSession", chat, "-openChatsFresh", "YES", "-ui.scheme", scheme]
        app.launchPinned()
        let last = text("Run it once to see")
        XCTAssertTrue(last.waitForExistence(timeout: 20), "\(scheme): the answer did not show:\n\(app.debugDescription)")
        acceptIconAlert(timeout: 3)
    }

    @MainActor private func text(_ words: String) -> XCUIElement {
        app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", words)).firstMatch
    }

    @MainActor private func toast(_ words: String) -> XCUIElement {
        app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", words)).firstMatch
    }

    /// The long block's Copy: the one by the `python` label.
    @MainActor private func longBlockCopy() -> XCUIElement {
        let label = app.staticTexts["python"].frame
        let copies = app.buttons.matching(identifier: "code-block-copy").allElementsBoundByIndex
        return copies.min { abs($0.frame.midY - label.midY) < abs($1.frame.midY - label.midY) } ?? copies[0]
    }

    /// Drags the chat until `edge` of `element` is at `y`, a few steps at most, each held so the list does not glide on.
    @MainActor private func drag(_ element: XCUIElement, to y: CGFloat, edge: (CGRect) -> CGFloat) {
        let window = app.windows.firstMatch
        let height = window.frame.height
        for _ in 0..<8 {
            let off = edge(element.frame) - y
            if abs(off) < 6 { break }
            let step = max(-height * 0.4, min(height * 0.4, off))
            let from = window.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: step > 0 ? 0.7 : 0.3))
            let to = from.withOffset(CGVector(dx: 0, dy: -step))
            from.press(forDuration: 0.05, thenDragTo: to, withVelocity: XCUIGestureVelocity(400), thenHoldForDuration: 0.6)
        }
        sleep(1)
    }

    @MainActor private func save(_ name: String) {
        let shot = XCUIScreen.main.screenshot()
        let a = XCTAttachment(screenshot: shot)
        a.name = "code-bar-\(name)"
        a.lifetime = .keepAlways
        add(a)
        if let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] {
            try? shot.pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent("code-bar-\(name).png"))
        }
    }
}
