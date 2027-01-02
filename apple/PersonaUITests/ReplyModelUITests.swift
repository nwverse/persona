import XCTest

/// Model display names, answering-model reply labels, mismatch warnings, `model_switch` markers, and picked-model
/// composer pills (#26534, #31884), driven by `scripts/mock/mock_hub.py` with `MOCK_MODEL_NAMES=1 MOCK_MODEL_PICK=1`:
///   PORT=<port> MOCK_MODEL_NAMES=1 MOCK_MODEL_PICK=1 python3 scripts/mock/mock_hub.py &
///   TEST_RUNNER_PERSONA_MODEL_NAMES_HUB=http://127.0.0.1:<port> TEST_RUNNER_PERSONA_SHOTS=<dir> \
///     xcodebuild test ... -only-testing:PersonaUITests/ReplyModelUITests
final class ReplyModelUITests: XCTestCase {
    private var env: [String: String] { ProcessInfo.processInfo.environment }
    private let picked = "server/b2e4d6f8-0000-4000-8000-000000000002"
    private let switched = "server/b2e4d6f8-0000-4000-8000-000000000003"
    private let agent = "macbook/c7d1e2f3-0000-4000-8000-00000000a26b"

    @MainActor private func hub() throws -> String {
        guard let hub = env["PERSONA_MODEL_NAMES_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_MODEL_NAMES=1 MOCK_MODEL_PICK=1 (PERSONA_MODEL_NAMES_HUB)")
        }
        return hub
    }

    @MainActor private func launch(_ hub: String, args: [String]) -> XCUIApplication {
        let app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair] + args
        app.launchPinned()
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        for label in ["允许", "Allow"] where springboard.buttons[label].waitForExistence(timeout: 2) {
            springboard.buttons[label].tap()
        }
        acceptIconAlert(timeout: 2)
        return app
    }

    @MainActor private func appearanceArgs(_ appearance: String) -> [String] {
        switch appearance {
        case "xxxl":
            ["-ui.scheme", "light", "-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryXXXL"]
        default:
            ["-ui.scheme", appearance]
        }
    }

    @MainActor private func shot(_ app: XCUIApplication, _ name: String) throws {
        guard let dir = env["PERSONA_SHOTS"] else { return }
        acceptIconAlert(timeout: 1)
        try XCUIScreen.main.screenshot().pngRepresentation.write(
            to: URL(fileURLWithPath: dir).appending(path: "reply-model-\(name).png"))
    }

    @MainActor private func element(_ app: XCUIApplication, _ id: String) -> XCUIElement {
        app.descendants(matching: .any).matching(identifier: id).firstMatch
    }

    @MainActor private func labeled(_ app: XCUIApplication, contains text: String) -> XCUIElement {
        app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", text)).firstMatch
    }

    @MainActor func testMismatchWarningAndDetailSheet() throws {
        let hub = try hub()
        continueAfterFailure = false
        for appearance in ["light", "dark", "xxxl"] {
            let app = launch(hub, args: ["-tab", "assistant", "-openAssistant", picked] + appearanceArgs(appearance))
            let off = element(app, "chat.replyModel.off")
            XCTAssertTrue(off.waitForExistence(timeout: 30), "mismatch banner did not appear (\(appearance)):\n\(app.debugDescription)")
            XCTAssertTrue(off.label.contains("Seed Serving Dev Test"), "expected friendly answering name: \(off.label)")
            XCTAssertTrue(off.label.contains("Seed Ultrafast"), "expected friendly picked name: \(off.label)")
            try shot(app, "mismatch-\(appearance)")

            off.tap()
            let answeredID = element(app, "chat.replyModel.detail.answeredID")
            XCTAssertTrue(answeredID.waitForExistence(timeout: 10), "detail sheet did not open (\(appearance)):\n\(app.debugDescription)")
            XCTAssertEqual(answeredID.label, "model_api/seed-serving-dev-test-20261128")
            let pickedID = element(app, "chat.replyModel.detail.pickedID")
            XCTAssertTrue(pickedID.exists, "detail sheet must show picked model ID")
            XCTAssertEqual(pickedID.label, "seed-ultrafast[1m]")
            XCTAssertTrue(element(app, "chat.replyModel.detail.offNote").exists, "detail sheet must explain the mismatch")

            let copyButton = element(app, "chat.replyModel.detail.copyAnswered")
            XCTAssertTrue(copyButton.exists, "detail sheet must expose one-tap Copy")
            copyButton.tap()
            try shot(app, "detail-\(appearance)")
        }
    }

    @MainActor func testSwitchMarkerAndQuietLabel() throws {
        let hub = try hub()
        continueAfterFailure = false
        for appearance in ["light", "dark", "xxxl"] {
            let app = launch(hub, args: ["-tab", "assistant", "-openAssistant", switched] + appearanceArgs(appearance))
            let switchedLabel = element(app, "chat.replyModel.switched")
            XCTAssertTrue(switchedLabel.waitForExistence(timeout: 30), "switched reply label did not appear (\(appearance)):\n\(app.debugDescription)")
            XCTAssertTrue(switchedLabel.label.contains("Seed Lite"), "switched label must name Seed Lite: \(switchedLabel.label)")

            let quietLabel = element(app, "chat.replyModel.quiet")
            XCTAssertTrue(quietLabel.waitForExistence(timeout: 10), "quiet answering label missing on first reply (\(appearance))")
            XCTAssertTrue(quietLabel.label.contains("Seed Serving Dev Test"), "quiet label must name friendly answering model: \(quietLabel.label)")

            XCTAssertFalse(labeled(app, contains: "/model seed-lite").exists, "model_switch notice must not render as a user /model bubble")
            XCTAssertEqual(app.descendants(matching: .any).matching(identifier: "chat.modelChange").count, 0,
                           "a switched reply carries its own Switched to marker instead of a duplicate divider")
            try shot(app, "switched-\(appearance)")
        }
    }

    @MainActor func testAgentComposerShowsPickedModelNotGatewayEcho() throws {
        let hub = try hub()
        continueAfterFailure = false
        let app = launch(hub, args: ["-dev.openChat", "", "-openSession", agent] + appearanceArgs("light"))
        let off = element(app, "chat.replyModel.off")
        XCTAssertTrue(off.waitForExistence(timeout: 30), "agent mismatch label did not appear:\n\(app.debugDescription)")
        XCTAssertTrue(labeled(app, contains: "Seed Ultrafast").exists, "composer must name the picked model (Seed Ultrafast)")
        try shot(app, "agent-light")
    }

    @MainActor func testHideMismatchToggleAndQuietedReplyLabel() throws {
        let hub = try hub()
        continueAfterFailure = false
        let deviceTag = env["PERSONA_SHOTS_PREFIX"] ?? "ios"
        let localeArgs: [String] = if let lang = env["PERSONA_UI_LANG"], !lang.isEmpty {
            ["-AppleLanguages", "(\(lang))"]
        } else {
            []
        }

        for appearance in ["light", "dark", "xxxl"] {
            // 1. Settings › Appearance: verify switch exists, capture off + on states.
            let settingsApp = launch(
                hub,
                args: ["-tab", "settings", "-ui.hideReplyModelMismatch", "NO"] + localeArgs + appearanceArgs(appearance)
            )
            let appearanceRow = settingsApp.settingsEntry("settings-appearance")
            XCTAssertTrue(appearanceRow.waitForExistence(timeout: 20), "Appearance row missing (\(appearance))")
            appearanceRow.tap()
            _ = element(settingsApp, "settings-color").waitForExistence(timeout: 10)
            let toggle = element(settingsApp, "settings-hide-reply-model-mismatch")
            for _ in 0..<8 where !(toggle.exists && toggle.isHittable) { settingsApp.swipeUp() }
            XCTAssertTrue(toggle.waitForExistence(timeout: 10), "Hide Model Mismatch Warnings switch missing (\(appearance))")
            try shot(settingsApp, "\(deviceTag)-settings-off-\(appearance)")

            // Tap switch on.
            let sw = toggle.switches.firstMatch.exists ? toggle.switches.firstMatch : toggle
            sw.tap()
            usleep(300_000)
            try shot(settingsApp, "\(deviceTag)-settings-on-\(appearance)")

            // 2. Chat with hideMismatch = NO (before: yellow mismatch banner).
            let beforeApp = launch(
                hub,
                args: ["-tab", "assistant", "-openAssistant", picked, "-ui.hideReplyModelMismatch", "NO"] + localeArgs + appearanceArgs(appearance)
            )
            let off = element(beforeApp, "chat.replyModel.off")
            XCTAssertTrue(off.waitForExistence(timeout: 30), "mismatch banner missing when toggle is off (\(appearance))")
            try shot(beforeApp, "\(deviceTag)-chat-before-\(appearance)")

            // 3. Chat with hideMismatch = YES (after: quiet label + detail sheet preserves answered & picked IDs).
            let afterApp = launch(
                hub,
                args: ["-tab", "assistant", "-openAssistant", picked, "-ui.hideReplyModelMismatch", "YES"] + localeArgs + appearanceArgs(appearance)
            )
            let quiet = element(afterApp, "chat.replyModel.quiet")
            XCTAssertTrue(quiet.waitForExistence(timeout: 30), "quiet model label missing when toggle is on (\(appearance))")
            XCTAssertFalse(element(afterApp, "chat.replyModel.off").exists, "mismatch banner must stay hidden when toggle is on")
            try shot(afterApp, "\(deviceTag)-chat-after-\(appearance)")

            quiet.tap()
            let answeredID = element(afterApp, "chat.replyModel.detail.answeredID")
            XCTAssertTrue(answeredID.waitForExistence(timeout: 10), "detail sheet did not open from quiet label (\(appearance))")
            XCTAssertEqual(answeredID.label, "model_api/seed-serving-dev-test-20261128")
            XCTAssertEqual(element(afterApp, "chat.replyModel.detail.pickedID").label, "seed-ultrafast[1m]")
            XCTAssertFalse(element(afterApp, "chat.replyModel.detail.offNote").exists, "caution note stays hidden when toggle is on")
            try shot(afterApp, "\(deviceTag)-detail-after-\(appearance)")
        }
    }
}
