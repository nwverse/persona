import Foundation
import XCTest

final class ApprovalJourneyTests: XCTestCase {
    override func setUp() {
        super.setUp()
        continueAfterFailure = false
    }

    @MainActor func testLightApprovals() async throws {
        try await approvals(appearance: "light", allowAgent: true)
    }

    @MainActor func testDarkApprovals() async throws {
        try await approvals(appearance: "dark", allowAgent: false)
    }

    @MainActor private func approvals(appearance: String, allowAgent: Bool) async throws {
        let hub = try VisionMockHub()
        let bash = Decision(id: "ix_assistant_bash", allow: true)
        let send = Decision(id: "ix_assistant_send", allow: false)
        let photos = Decision(id: "ix_photos_check", allow: allowAgent)
        let seeded = try await hub.freshPending()
        for decision in [bash, send, photos] {
            XCTAssertTrue(seeded.contains(decision.id), "Missing seeded permission \(decision.id)")
        }

        let app = try hub.launch(appearance: appearance, arguments: [
            "-tab", "assistant",
            "-openAssistant", "server/b2e4d6f8-0000-4000-8000-000000000001",
            "-ui.style", "glass",
        ])
        defer { app.terminate() }

        let dock = app.otherElements["question-dock"]
        let position = dock.staticTexts["question-dock.position"]
        XCTAssertTrue(position.waitForExistence(timeout: 30), "Expected both Assistant cards in the pager")
        let bashCard = card(bash, in: dock)
        if !bashCard.exists {
            // The first interaction delivered can already be selected when the second arrives.
            XCTAssertTrue(card(send, in: dock).waitForExistence(timeout: 5))
            let next = dock.buttons["question-dock.next"]
            let arrow = next.isEnabled ? next : dock.buttons["question-dock.previous"]
            arrow.tap()
        }
        let allow = action(bash, in: bashCard)
        try await capture("assistant-before", appearance)
        allow.tap()
        try await hub.verify([bash], seeded: seeded)
        XCTAssertTrue(bashCard.waitForNonExistence(timeout: 10))

        let sendTool = dock.staticTexts["mail_send"].firstMatch
        XCTAssertTrue(sendTool.waitForExistence(timeout: 15), "Expected the remaining mail permission")
        let deny = action(send, in: dock)
        try await capture("assistant-send", appearance)
        deny.tap()
        try await hub.verify([bash, send], seeded: seeded)
        XCTAssertTrue(dock.waitForNonExistence(timeout: 10))
        // With the Assistant's requests answered, Go opens the oldest waiting session,
        // the photo Agent (its plan predates both the network tests and its own Bash request).
        let go = app.buttons["vision-needs-you-open"]
        XCTAssertTrue(go.wait(for: \.isHittable, toEqual: true, timeout: 15))
        try await capture("assistant-after", appearance)
        go.tap()

        let stack = app.scrollViews["pending-cards"]
        let photoCard = card(photos, in: stack)
        XCTAssertTrue(photoCard.waitForExistence(timeout: 20), "Go should open the photo Agent's card stack")
        let answer = action(photos, in: photoCard)
        try await capture("agent-before", appearance)
        answer.tap()
        try await hub.verify([bash, send, photos], seeded: seeded)
        XCTAssertTrue(photoCard.waitForNonExistence(timeout: 10))
        XCTAssertTrue(stack.exists, "The Agent's question and plan should still be on screen")
        try await capture("agent-after", appearance)
        // Check the whole log again after the UI settled and the last framebuffer was saved.
        try await hub.verify([bash, send, photos], seeded: seeded)
    }

    @MainActor private func card(_ decision: Decision, in surface: XCUIElement) -> XCUIElement {
        surface.descendants(matching: .any)["chat.card." + decision.id].firstMatch
    }

    @MainActor private func action(_ decision: Decision, in card: XCUIElement) -> XCUIElement {
        let button = card.buttons[decision.allow ? "Allow" : "Deny"]
        XCTAssertTrue(button.wait(for: \.isHittable, toEqual: true, timeout: 15), "No action on \(decision.id)")
        XCTAssertTrue(button.isEnabled, "Disabled action on \(decision.id)")
        return button
    }

}

private struct Decision: Equatable {
    let id: String
    let allow: Bool
}

private extension VisionMockHub {

    func freshPending() async throws -> Set<String> {
        // As in pairing, a fresh loopback fixture can time out on its first read.
        let deadline = ContinuousClock.now.advanced(by: .seconds(40))
        while true {
            do {
                let seeded = try await pending()
                let initial = try await receipts()
                XCTAssertEqual(initial, [], "Start a fresh mock for each appearance")
                return seeded
            } catch let error as URLError where error.code == .timedOut && ContinuousClock.now < deadline {
                try await Task.sleep(for: .milliseconds(250))
            }
        }
    }

    func pending() async throws -> Set<String> {
        struct Interaction: Decodable { let id: String }
        struct Inventory: Decodable { let interactions: [Interaction] }
        let inventory: Inventory = try await get("api/v1/interactions")
        return Set(inventory.interactions.map(\.id))
    }

    func receipts() async throws -> [Decision] {
        struct Resolution: Decodable { let allow: Bool }
        struct Receipt: Decodable { let id: String; let resolution: Resolution }
        struct Log: Decodable { let resolved: [Receipt] }
        let log: Log = try await get("mock/resolved")
        return log.resolved.map { Decision(id: $0.id, allow: $0.resolution.allow) }
    }

    func verify(_ expected: [Decision], seeded: Set<String>) async throws {
        let remaining = seeded.subtracting(expected.map(\.id))
        let deadline = ContinuousClock.now.advanced(by: .seconds(15))
        var received: [Decision]
        var pendingIDs: Set<String>
        repeat {
            received = try await receipts()
            pendingIDs = try await pending()
            if received.count >= expected.count && pendingIDs == remaining { break }
            try await Task.sleep(for: .milliseconds(200))
        } while ContinuousClock.now < deadline
        XCTAssertEqual(received, expected, "Expected one receipt per tap, with its card ID and allow value")
        XCTAssertEqual(pendingIDs, remaining, "Only answered cards should leave the Hub's inventory")
    }

    private func get<T: Decodable>(_ path: String) async throws -> T {
        var request = URLRequest(url: base.appendingPathComponent(path), cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: 5)
        request.setValue("Bearer \(code)", forHTTPHeaderField: "Authorization")
        let (data, response) = try await URLSession.shared.data(for: request)
        XCTAssertEqual((response as? HTTPURLResponse)?.statusCode, 200, path)
        return try JSONDecoder().decode(T.self, from: data)
    }
}
