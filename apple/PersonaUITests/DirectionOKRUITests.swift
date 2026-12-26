import XCTest

/// A direction's OKR board loads where it is shown (#42208): on the direction's page and as the task board's card once
/// that direction is picked. Both had their loading on a view that is empty until a board is there, so it never ran and
/// nothing said so; the test asks the mock whether the app read the board, then looks for a metric.
/// Against scripts/mock/mock_hub.py with MOCK_LEADERS=1 MOCK_DIRECTION_SESSIONS=1 MOCK_CORE_TASKS=1 MOCK_MANAGERS=1
/// MOCK_DIRECTION_OKR=1 (PERSONA_OKR_HUB).
final class DirectionOKRUITests: XCTestCase {
    private static let lead = "lead0000-0000-4000-8000-000000000000"
    private var hub = ""
    private var app: XCUIApplication!

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard let hub = ProcessInfo.processInfo.environment["PERSONA_OKR_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_DIRECTION_OKR=1 (PERSONA_OKR_HUB)")
        }
        self.hub = hub
    }

    @MainActor func testTheBoardIsReadAndShownOnBothPages() throws {
        try get("/mock/reset")
        launch(["-openAssistant", "server/" + Self.lead, "-openAssistantSidebar", "YES",
                "-assistant.direction.open." + Self.lead, "YES"])
        let all = app.buttons["sidebar-direction-all"].firstMatch
        XCTAssertTrue(all.waitForExistence(timeout: 30), "no All › under the direction:\n\(app.debugDescription)")
        all.tap()
        XCTAssertTrue(element("direction-page").waitForExistence(timeout: 10), "All › did not open the direction's page")
        try expectBoard(in: "direction-okr-section")

        try get("/mock/reset")
        launch(["-openShellPage", "todos"])
        let board = app.buttons["Board"].firstMatch
        XCTAssertTrue(board.waitForExistence(timeout: 30), "no Board on Tasks:\n\(app.debugDescription)")
        board.tap()
        let direction = app.buttons["tasksKernel.workspace.board.filter." + Self.lead].firstMatch
        XCTAssertTrue(direction.waitForExistence(timeout: 10), "the direction is not on the board:\n\(app.debugDescription)")
        direction.tap()
        try expectBoard(in: "tasksKernel.workspace.board.okr")
    }

    /// The metric is on screen inside `container`, under its own identifier, and the hub was asked for it.
    @MainActor private func expectBoard(in container: String) throws {
        let shown = element("direction-okr-metric.crash-free").waitForExistence(timeout: 15)
        let answer = try JSONSerialization.jsonObject(with: get("/mock/direction_okr")) as? [String: Any]
        XCTAssertGreaterThan(answer?["reads"] as? Int ?? 0, 0, "the app never asked for the OKR board")
        XCTAssertTrue(shown, "no OKR metric on screen:\n\(app.debugDescription)")
        XCTAssertTrue(element(container).exists, "no \(container)")
        XCTAssertTrue(app.buttons["direction-okr-refresh"].firstMatch.exists, "the refresh button lost its identifier")
    }

    @MainActor private func element(_ identifier: String) -> XCUIElement {
        app.descendants(matching: .any).matching(identifier: identifier).firstMatch
    }

    @MainActor private func launch(_ extra: [String]) {
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-tab", "assistant", "-dev.openChat", "", "-assistant.manager", "{}",
                               "-AppleLanguages", "(en)", "-AppleLocale", "en_US"] + extra
        app.launchPinned()
    }

    private final class Answer: @unchecked Sendable { var data: Data? }

    @discardableResult private func get(_ path: String) throws -> Data {
        var request = URLRequest(url: try XCTUnwrap(URL(string: hub + path)))
        request.setValue("Bearer mock", forHTTPHeaderField: "Authorization")
        let done = expectation(description: path)
        let answer = Answer()
        URLSession.shared.dataTask(with: request) { data, response, _ in
            if (response as? HTTPURLResponse)?.statusCode == 200 { answer.data = data }
            done.fulfill()
        }.resume()
        wait(for: [done], timeout: 10)
        return try XCTUnwrap(answer.data, "the mock did not answer \(path)")
    }
}
