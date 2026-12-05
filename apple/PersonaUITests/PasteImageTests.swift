import UIKit
import XCTest

/// Clipboard content (an image or text) is offered inline inside the focused empty composer's placeholder slot
/// (`ComposerPastePlaceholder`) and disappears immediately once typing begins.
final class PasteImageTests: XCTestCase {
    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor func testAClipboardPictureOffersInlinePromptAndHidesWhileTyping() {
        // The simulator's clipboard is shared with the app under test.
        UIPasteboard.general.image = UIGraphicsImageRenderer(size: CGSize(width: 40, height: 30)).image { ctx in
            UIColor.systemTeal.setFill()
            ctx.fill(CGRect(x: 0, y: 0, width: 40, height: 30))
        }
        let app = XCUIApplication()
        app.launchArguments = ["-demo.on", "YES", "-newAssistant", "YES", "-dev.openChat", "", "-tab", "assistant"]
        app.launchPinned()

        let field = app.descendants(matching: .any)["shell-composer-field"].firstMatch
        XCTAssertTrue(field.waitForExistence(timeout: 15), "no composer")
        let prompt = app.buttons["composer-paste-image"].firstMatch
        XCTAssertFalse(prompt.exists, "offered before the composer is focused")
        field.tap()
        XCTAssertTrue(prompt.waitForExistence(timeout: 5), "no inline image paste prompt in the focused composer")
        field.typeText("hello")
        XCTAssertTrue(prompt.waitForNonExistence(timeout: 3), "inline paste prompt stayed visible while typing")
        let shot = XCTAttachment(screenshot: app.screenshot())
        shot.name = "inline-paste-hidden"; shot.lifetime = .keepAlways; add(shot)
    }
}
