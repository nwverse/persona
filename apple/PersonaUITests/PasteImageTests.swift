import UIKit
import XCTest

/// Clipboard content (an image or text) is offered inline inside the focused empty composer's placeholder slot
/// (`ComposerPastePlaceholder`, backed by `PasteButton`), attaches/pastes with one tap and no Allow Paste alert,
/// and disappears immediately once typing begins.
final class PasteImageTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    /// Use the isolated composer fixture when supplied, otherwise keep the standalone demo launch.
    @MainActor private func launchComposer(hideShortcut: Bool = false) -> XCUIApplication {
        let app = XCUIApplication()
        if let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"], !hub.isEmpty {
            let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
            app.launchArguments = ["-pairURL", pair, "-demo.on", "NO"]
        } else {
            app.launchArguments = ["-demo.on", "YES"]
        }
        app.launchArguments += ["-newAssistant", "YES", "-dev.openChat", "", "-tab", "assistant"]
        if hideShortcut { app.launchArguments += ["-ui.hideInlinePaste", "YES"] }
        app.launchPinned()
        return app
    }

    @MainActor func testAClipboardPictureAttachesFromInlinePastePromptWithoutAlert() {
        // The simulator's clipboard is shared with the app under test across processes.
        UIPasteboard.general.image = UIGraphicsImageRenderer(size: CGSize(width: 40, height: 30)).image { ctx in
            UIColor.systemTeal.setFill()
            ctx.fill(CGRect(x: 0, y: 0, width: 40, height: 30))
        }
        let app = launchComposer()

        let field = app.descendants(matching: .any)["shell-composer-field"].firstMatch
        XCTAssertTrue(field.waitForExistence(timeout: 15), "no composer")
        let prompt = app.buttons.matching(NSPredicate(format: "identifier == %@ OR label IN %@", "composer-paste-image", ["粘贴", "Paste"])).firstMatch
        XCTAssertFalse(prompt.exists, "offered before the composer is focused")
        field.tap()
        XCTAssertTrue(prompt.waitForExistence(timeout: 5), "no inline image paste prompt in the focused composer")
        prompt.tap() // a PasteButton tap is the consent: no Allow Paste prompt
        let attached = app.descendants(matching: .any)
            .matching(NSPredicate(format: "label BEGINSWITH %@ OR label BEGINSWITH %@", "图片 1", "Image 1"))
            .firstMatch
        XCTAssertTrue(attached.waitForExistence(timeout: 5), "the picture is not in the composer")
        XCTAssertTrue(prompt.waitForNonExistence(timeout: 3), "the same copy is offered again")
        let shot = XCTAttachment(screenshot: app.screenshot())
        shot.name = "pasted-inline"; shot.lifetime = .keepAlways; add(shot)
    }

    @MainActor func testClipboardTextPastesFromInlinePastePromptWithoutAlert() {
        let sample = "release notes draft"
        UIPasteboard.general.string = sample
        let app = launchComposer()

        let field = app.descendants(matching: .any)["shell-composer-field"].firstMatch
        XCTAssertTrue(field.waitForExistence(timeout: 15), "no composer")
        let prompt = app.buttons.matching(NSPredicate(format: "identifier == %@ OR label IN %@", "composer-paste-text", ["粘贴", "Paste"])).firstMatch
        XCTAssertFalse(prompt.exists, "offered before the composer is focused")
        field.tap()
        XCTAssertTrue(prompt.waitForExistence(timeout: 5), "no inline text paste prompt in the focused composer")
        prompt.tap()
        let pasted = NSPredicate(format: "value CONTAINS %@", sample)
        let exp = XCTNSPredicateExpectation(predicate: pasted, object: field)
        XCTAssertEqual(XCTWaiter.wait(for: [exp], timeout: 5), .completed, "the text was not pasted into the composer")
        XCTAssertTrue(prompt.waitForNonExistence(timeout: 3), "inline paste prompt stayed visible after pasting text")
    }

    @MainActor func testHiddenShortcutStillAllowsEditMenuPaste() {
        let sample = "draft"
        UIPasteboard.general.string = sample
        let app = launchComposer(hideShortcut: true)

        let field = app.descendants(matching: .any)["shell-composer-field"].firstMatch
        XCTAssertTrue(field.waitForExistence(timeout: 15))
        field.tap()
        let paste = NSPredicate(format: "identifier == %@ OR label IN %@", "composer-paste-text", ["粘贴", "Paste"])
        XCTAssertFalse(app.buttons.matching(paste).firstMatch.waitForExistence(timeout: 2))
        XCTAssertTrue(app.buttons["shell-composer-expand"].firstMatch.exists)

        field.press(forDuration: 1)
        let item = app.menuItems.matching(paste).firstMatch
        let action = item.exists ? item : app.buttons.matching(paste).firstMatch
        XCTAssertTrue(action.waitForExistence(timeout: 3))
        action.tap()
        let pasted = XCTNSPredicateExpectation(predicate: NSPredicate(format: "value == %@", sample), object: field)
        XCTAssertEqual(XCTWaiter.wait(for: [pasted], timeout: 5), .completed)
        field.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: sample.count))
    }

    @MainActor func testInlinePastePromptHidesWhileTyping() {
        UIPasteboard.general.string = "release notes draft"
        let app = launchComposer()

        let field = app.descendants(matching: .any)["shell-composer-field"].firstMatch
        XCTAssertTrue(field.waitForExistence(timeout: 15), "no composer")
        let prompt = app.buttons.matching(NSPredicate(format: "identifier == %@ OR label IN %@", "composer-paste-text", ["粘贴", "Paste"])).firstMatch
        field.tap()
        XCTAssertTrue(prompt.waitForExistence(timeout: 5), "no inline text paste prompt in the focused composer")
        field.typeText("hello")
        XCTAssertTrue(prompt.waitForNonExistence(timeout: 3), "inline paste prompt stayed visible while typing")
    }
}
