import XCTest

/// The open plan's trust offer and the exact Start request against the loopback mock hub (#17853).
/// Run once with the default start_authorization fixture and once with MOCK_PLAN_START_REASON=owner_step.
final class PlanStartUITests: XCTestCase {
    @MainActor private var app: XCUIApplication!

    override func setUpWithError() throws { continueAfterFailure = false }

    private func hub() throws -> String {
        guard let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"],
              let url = URL(string: hub), url.scheme == "http", url.host == "127.0.0.1" else {
            throw XCTSkip("needs scripts/mock/mock_hub.py (PERSONA_MOCK_HUB)")
        }
        return hub
    }

    private func object(_ hub: String, _ path: String) throws -> [String: Any] {
        let data = try Data(contentsOf: URL(string: hub + path)!)
        return try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
    }

    private func wait(_ check: () throws -> Bool) -> Bool {
        let deadline = Date.now.addingTimeInterval(15)
        while Date.now < deadline {
            if (try? check()) == true { return true }
            usleep(200_000)
        }
        return false
    }

    @MainActor private func shot(_ name: String) {
        let screenshot = app.screenshot()
        let attachment = XCTAttachment(screenshot: screenshot)
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
        if let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] {
            let look = ProcessInfo.processInfo.environment["PERSONA_SHOTS_APPEARANCE"].map { "-" + $0 } ?? ""
            let size = ProcessInfo.processInfo.environment["PERSONA_SHOTS_TEXT_SIZE"].map { "-" + $0 } ?? ""
            try? screenshot.pngRepresentation.write(to: URL(fileURLWithPath: dir)
                .appendingPathComponent(name + look + size + ".png"))
        }
    }

    @MainActor func testTrustOfferAndStartRequestFollowTheHubProjection() throws {
        let hub = try hub()
        let body = try object(hub, "/api/v1/task-plans/plan_mock_3")
        let plan = try XCTUnwrap(body["plan"] as? [String: Any])
        let start = plan["start"] as? [String: Any]
        let offered: Bool
        if let start {
            let indexes = start["remember"] as? [Any] ?? []
            offered = start["reason"] as? String == "start_authorization" && !indexes.isEmpty
        } else {
            offered = true  // an older hub keeps the legacy offer
        }

        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-openChatsFresh", "YES", "-openAssistant",
                               "server/b2e4d6f8-0000-4000-8000-000000000001", "-app.tab", "assistant"]
        let look = ProcessInfo.processInfo.environment["PERSONA_SHOTS_APPEARANCE"] ?? "light"
        if look == "light" || look == "dark" { app.launchArguments += ["-ui.scheme", look] }
        if ProcessInfo.processInfo.environment["PERSONA_SHOTS_TEXT_SIZE"] == "largest" {
            app.launchArguments += ["-UIPreferredContentSizeCategoryName", "UICTContentSizeCategoryAccessibilityXXXL"]
        }
        app.launchPinned()
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        let allow = springboard.buttons.matching(NSPredicate(format: "label IN %@", ["Allow", "允许"])).firstMatch
        if allow.waitForExistence(timeout: 3) { allow.tap() }

        let title = app.descendants(matching: .any)["处理 PR #42 的 review 意见"]
        XCTAssertTrue(title.waitForExistence(timeout: 60), "the open plan never rendered")
        let trust = app.buttons["这些目录及子目录以后直接开"]
        let startButton = app.buttons.matching(NSPredicate(format: "label == %@", "开始")).firstMatch
        XCTAssertTrue(startButton.waitForExistence(timeout: 20), "withholding trust must not withhold Start")
        if offered {
            XCTAssertTrue(trust.waitForExistence(timeout: 10), "the server's uncovered task index was not offered")
        } else {
            XCTAssertFalse(trust.waitForExistence(timeout: 2), "a hard gate still offered an ineffective trust rule")
        }
        shot(offered ? "plan-start-offered" : "plan-start-withheld")

        if offered {
            for _ in 0..<6 where !trust.isHittable { app.swipeUp() }
            XCTAssertTrue(trust.isHittable)
            trust.tap()
        }
        XCTAssertTrue(startButton.isHittable)
        startButton.tap()
        XCTAssertTrue(wait {
            let log = try self.object(hub, "/mock/plan-starts")
            guard let requests = log["requests"] as? [[String: Any]], let last = requests.last else { return false }
            return last["remember"] as? Bool == offered
        }, "Start did not send remember=\(offered) for the current projection")
    }
}
