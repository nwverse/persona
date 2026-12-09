import XCTest

/// The entries over the assistant's composer with the hub's tray (#27118; #25810 D1 and phase 3): In Progress's number
/// is the tray's (its groups: a step folds under its parent), Parked and Persona reviewing are entries of their own, and
/// a review two hours old is Persona reviewing, not Needs You. From a hub without trays In Progress shows no number and
/// still opens. Against scripts/mock/mock_hub.py with `MOCK_TASKS=1 MOCK_TASKS_NO_ASKS=1 MOCK_MAIN_OTHER=1` and
/// `MOCK_TRAY=1` (PERSONA_TRAY_HUB) or `MOCK_TRAY_TASKS=1` (PERSONA_TRAY_OLD_HUB, no tray), on the to-do conversation.
/// `testShots` asserts nothing, so it also takes the "before" pictures on a build from before #27118: the row, then In
/// Progress, Parked and Persona reviewing open where there are, in each look of PERSONA_LOOKS (`light,dark`) at each
/// size of PERSONA_SIZES (`L,XXXL`), kept as `tray-<hub>-<shot>-<look>-<size>.png` in PERSONA_SHOTS.
final class ConversationTrayUITests: XCTestCase {
    @MainActor private var app: XCUIApplication!
    private let env = ProcessInfo.processInfo.environment
    private static let conversation = "server/b2e4d6f8-0000-4000-8000-000000000001"
    private static let base = "MOCK_TASKS=1 MOCK_TASKS_NO_ASKS=1 MOCK_MAIN_OTHER=1"

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard UIDevice.current.userInterfaceIdiom == .phone else { throw XCTSkip("iPhone only") }
    }

    override func tearDown() {
        XCUIDevice.shared.appearance = .light
        super.tearDown()
    }

    @MainActor func testTheHubsNumberAndTheNewEntries() throws {
        let hub = try UITestHub.url("PERSONA_TRAY_HUB", flags: Self.base + " MOCK_TRAY=1")
        launch(hub)
        defer { app.terminate() }
        let running = app.buttons["action-bar.running"]
        XCTAssertTrue(running.waitForExistence(timeout: 20), "no In Progress entry:\n\(app.debugDescription)")
        let n = try trayCount(hub)
        XCTAssertTrue(running.label.contains("\(n)"), "In Progress shows the tray's \(n) groups: \(running.label)")
        let parked = app.buttons["action-bar.parked"], review = app.buttons["action-bar.review"]
        XCTAssertTrue(parked.waitForExistence(timeout: 10), "no Parked entry:\n\(app.debugDescription)")
        XCTAssertTrue(review.exists, "no Persona reviewing entry")
        parked.tap()
        XCTAssertTrue(app.staticTexts["换新的应用图标"].waitForExistence(timeout: 5), "the waiting task is not in Parked:\n\(app.debugDescription)")
        XCTAssertTrue(app.staticTexts.containing(NSPredicate(format: "label CONTAINS %@", "设计组")).firstMatch.exists, "no wait words")
        review.tap()
        XCTAssertTrue(app.staticTexts["整理崩溃日志"].waitForExistence(timeout: 5), "the reviewed task is not in Persona reviewing")
        app.buttons["action-bar.needs-you"].tap()
        XCTAssertTrue(app.otherElements["action-tray.needs-you"].waitForExistence(timeout: 5))
        XCTAssertFalse(app.staticTexts["整理崩溃日志"].exists, "a review two hours old moved to Needs You")
    }

    @MainActor func testAnOlderHubShowsNoNumber() throws {
        let hub = try UITestHub.url("PERSONA_TRAY_OLD_HUB", flags: Self.base + " MOCK_TRAY_TASKS=1")
        launch(hub)
        defer { app.terminate() }
        let running = app.buttons["action-bar.running"]
        XCTAssertTrue(running.waitForExistence(timeout: 20), "no In Progress entry:\n\(app.debugDescription)")
        sleep(2) // the feed answer is in
        XCTAssertNil(running.label.rangeOfCharacter(from: .decimalDigits), "a number without the hub's tray: \(running.label)")
        running.tap()
        XCTAssertTrue(app.otherElements["action-tray.running"].waitForExistence(timeout: 5), "In Progress no longer opens")
        XCTAssertTrue(app.buttons["action-bar.parked"].exists, "Parked is the app's own, with or without a tray")
    }

    @MainActor func testShots() throws {
        var hubs: [(String, String)] = []
        if let hub = env["PERSONA_TRAY_HUB"] { hubs.append(("hub", hub)) }
        if let hub = env["PERSONA_TRAY_OLD_HUB"] { hubs.append(("old", hub)) }
        guard !hubs.isEmpty else { throw XCTSkip("needs PERSONA_TRAY_HUB or PERSONA_TRAY_OLD_HUB: mock_hub.py with " + Self.base + " MOCK_TRAY=1") }
        for (name, hub) in hubs {
            for look in (env["PERSONA_LOOKS"] ?? "light,dark").split(separator: ",").map(String.init) {
                for size in (env["PERSONA_SIZES"] ?? "L,XXXL").split(separator: ",").map(String.init) {
                    launch(hub, look: look, size: size)
                    let tag = { (shot: String) in "\(name)-\(shot)-\(look)-\(size)" }
                    _ = app.buttons["action-bar.running"].waitForExistence(timeout: 20)
                    sleep(2)
                    shot(tag("bar"))
                    for (entry, shotName) in [("action-bar.running", "running"), ("action-bar.parked", "parked"), ("action-bar.review", "review")] {
                        let button = app.buttons[entry]
                        guard button.exists, button.isHittable else { continue }
                        button.tap()
                        sleep(2)
                        shot(tag(shotName))
                    }
                }
            }
        }
        app?.terminate()
    }

    /// The number the hub's tray gives In Progress in the to-do conversation (its feed answer's `tray.entries.running.n`).
    private func trayCount(_ hub: String) throws -> Int {
        let id = Self.conversation.split(separator: "/").last.map(String.init) ?? ""
        var request = URLRequest(url: URL(string: hub + "/api/v1/assistant/conversations/\(id)/feed")!)
        request.setValue("Bearer mock", forHTTPHeaderField: "Authorization")
        var body: Data?
        let done = expectation(description: "feed")
        URLSession.shared.dataTask(with: request) { data, _, _ in body = data; done.fulfill() }.resume()
        wait(for: [done], timeout: 10)
        let answer = try JSONSerialization.jsonObject(with: try XCTUnwrap(body)) as? [String: Any]
        let entries = (answer?["tray"] as? [String: Any])?["entries"] as? [String: Any]
        return try XCTUnwrap((entries?["running"] as? [String: Any])?["n"] as? Int, "the mock sent no tray")
    }

    /// The to-do conversation, from a reset hub.
    @MainActor private func launch(_ hub: String, look: String = "light", size: String = "L") {
        app?.terminate()
        _ = try? Data(contentsOf: URL(string: hub + "/mock/reset")!)
        XCUIDevice.shared.appearance = look == "dark" ? .dark : .light
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        // `-ui.scheme system`: the app follows the simulator's look and keeps its icon, so no icon notice comes over it.
        app.launchArguments = ["-pairURL", pair, "-openChatsFresh", "YES", "-ui.scheme", "system", "-app.tab", "assistant",
                               "-tab", "assistant", "-openAssistant", Self.conversation,
                               "-AppleLanguages", "(zh-Hans)", "-AppleLocale", "zh_CN"]
            + (size == "L" ? [] : ["-UIPreferredContentSizeCategoryName", "UICTContentSizeCategory" + size])
        app.launchPinned()
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        let deny = springboard.buttons.matching(NSPredicate(format: "label IN %@", ["Don’t Allow", "Don't Allow", "不允许"])).firstMatch
        if deny.waitForExistence(timeout: 3) { deny.tap() }
        let ok = springboard.alerts.buttons.matching(NSPredicate(format: "label IN %@", ["OK", "好"])).firstMatch
        if ok.waitForExistence(timeout: 2) { ok.tap() }
    }

    @MainActor private func shot(_ name: String) {
        let s = app.screenshot()
        let a = XCTAttachment(screenshot: s)
        a.name = name
        a.lifetime = .keepAlways
        add(a)
        if let dir = env["PERSONA_SHOTS"] {
            try? s.pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent("tray-\(name).png"))
        }
    }
}
