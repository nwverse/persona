import XCTest

/// Translate under a reply (#20662) against scripts/mock/mock_hub.py, whose translation comes block by block as a model
/// writes it: the button turns into Stop at once, the translation shows under each block, the menu beside it switches to
/// Translation Only without asking again, Show Original brings the reply back, and Stop cancels on the hub.
///   PORT=18950 MOCK_REPLY_TRANSLATE=1 python3 scripts/mock/mock_hub.py &
///   TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:18950 xcodebuild test … -only-testing:PersonaUITests/ReplyTranslationUITests
final class ReplyTranslationUITests: XCTestCase {
    private var app: XCUIApplication!
    private var hub: String { ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] ?? "" }

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] != nil else {
            throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_REPLY_TRANSLATE=1 (PERSONA_MOCK_HUB)")
        }
    }

    /// The Agents chat whose last reply is the English one, as it loads.
    @MainActor private func open() {
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-tab", "dev", "-openSession", "macbook/a1f3c2d4-0000-4000-8000-000000020662",
                               "-openChatsFresh", "YES"]
        app.launchPinned()
        XCTAssertTrue(words("Set up the release checklist").waitForExistence(timeout: 20), "the reply did not show:\n\(app.debugDescription)")
    }

    private func words(_ prefix: String) -> XCUIElement {
        app.staticTexts.matching(NSPredicate(format: "label BEGINSWITH %@", prefix)).firstMatch
    }

    private var translate: XCUIElement { app.buttons.matching(identifier: "chat.translate").firstMatch }

    private func menuItem(_ label: String) -> XCUIElement {
        app.descendants(matching: .any).matching(NSPredicate(format: "(elementType == %d OR elementType == %d) AND label == %@",
            XCUIElement.ElementType.menuItem.rawValue, XCUIElement.ElementType.button.rawValue, label)).firstMatch
    }

    /// What the mock was asked: starts, polls and cancels.
    private func asked() async throws -> [String: Int] {
        var r = URLRequest(url: try XCTUnwrap(URL(string: hub + "/mock/reply_translate")))
        r.setValue("Bearer mock", forHTTPHeaderField: "Authorization")
        let data = try await URLSession.shared.data(for: r).0
        return try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Int])
    }

    @MainActor func testTheTranslationComesUnderEachBlockThenInItsPlace() async throws {
        open()
        XCTAssertTrue(translate.waitForExistence(timeout: 10), "no Translate under the reply:\n\(app.debugDescription)")
        XCTAssertEqual(translate.label, "翻译")
        let before = try await asked()["starts"] ?? 0
        translate.tap()
        // Under each block, the original still there; the table's cells too.
        XCTAssertTrue(words("设置发布检查清单").waitForExistence(timeout: 10), "no translation under the heading:\n\(app.debugDescription)")
        XCTAssertTrue(words("发布小组").waitForExistence(timeout: 10), "no translation in the table:\n\(app.debugDescription)")
        XCTAssertTrue(words("Set up the release checklist").exists)
        XCTAssertTrue(translate.waitForLabel("显示原文", timeout: 10), "the button did not turn into Show Original once done")
        XCTAssertFalse(app.descendants(matching: .any)["chat.translation.waiting"].exists, "a placeholder stayed after it finished")
        // Translation Only, from the menu beside it: the original's words go, no new request.
        let mode = app.buttons.matching(identifier: "chat.translation.mode").firstMatch
        XCTAssertTrue(mode.waitForExistence(timeout: 5), "no menu beside Translate:\n\(app.debugDescription)")
        mode.tap()
        let only = menuItem("只看译文")
        XCTAssertTrue(only.waitForExistence(timeout: 5), "no Translation Only in the menu:\n\(app.debugDescription)")
        only.tap()
        XCTAssertTrue(words("Set up the release checklist").waitForNonExistence(timeout: 5), "the original stayed in Translation Only")
        XCTAssertTrue(words("设置发布检查清单").exists)
        let after = try await asked()["starts"] ?? 0
        XCTAssertEqual(after, before + 1, "switching asked the hub again")
        // Show Original: the reply as it was.
        translate.tap()
        XCTAssertTrue(words("Set up the release checklist").waitForExistence(timeout: 5))
        XCTAssertFalse(words("设置发布检查清单").exists)
    }

    @MainActor func testStopCancelsTheTranslationOnTheHub() async throws {
        open()
        XCTAssertTrue(translate.waitForExistence(timeout: 10), "no Translate under the reply:\n\(app.debugDescription)")
        let before = try await asked()["cancels"] ?? 0
        translate.tap()
        // Stop at once: the model's first words take a while, the button does not wait for them.
        XCTAssertTrue(translate.waitForLabel("停止翻译", timeout: 2), "the button did not turn into Stop at once: \(translate.label)")
        translate.tap()
        XCTAssertTrue(translate.waitForLabel("翻译", timeout: 5), "Stop did not bring Translate back: \(translate.label)")
        var cancels = try await asked()["cancels"] ?? 0
        for _ in 0..<20 where cancels == before {
            try await Task.sleep(for: .milliseconds(250))
            cancels = try await asked()["cancels"] ?? 0
        }
        XCTAssertEqual(cancels, before + 1, "Stop did not cancel the translation on the hub")
        XCTAssertTrue(words("Set up the release checklist").exists, "the original went away")
    }
}

private extension XCUIElement {
    /// Waits for the element's label to read `label`.
    func waitForLabel(_ label: String, timeout: TimeInterval) -> Bool {
        let wait = XCTNSPredicateExpectation(predicate: NSPredicate(format: "label == %@", label), object: self)
        return XCTWaiter().wait(for: [wait], timeout: timeout) == .completed
    }
}
