import XCTest
@testable import PersonaMacKit

final class CardAnswersTests: XCTestCase {
    private let plain: [String: Any] = ["id": "p1", "kind": "permission", "tool_name": "Bash", "summary": "npm test"]

    private func with(_ extra: [String: Any]) -> [String: Any] { plain.merging(extra) { _, new in new } }

    func testAPlainPermissionCardTakesOneTap() {
        XCTAssertTrue(CardAnswers.quickPermission(plain))
        XCTAssertTrue(CardAnswers.quickPermission(with(["fields": [Any](), "sender_options": [Any](), "delegating": false])))
    }

    func testCardsThatNeedInputOrAreHeldOpenTheirSession() {
        let refused: [(String, [String: Any])] = [
            ("fields", with(["fields": [["key": "password", "label": "Password"]]])),
            ("sender options", with(["sender_options": [["key": "me", "label": "Me"]]])),
            ("secret_run", with(["tool_name": "secret_run"])),
            ("secret_handoff", with(["tool_name": "secret_handoff"])),
            ("command_input", with(["tool_name": "command_input"])),
            ("supervisor held", with(["delegating": true])),
            ("question", ["id": "q1", "kind": "question", "questions": [["question": "Which?"]]]),
            ("plan", ["id": "pl1", "kind": "plan", "plan": "1. Do it"]),
        ]
        for (name, card) in refused {
            XCTAssertFalse(CardAnswers.quickPermission(card), name)
        }
    }
}
