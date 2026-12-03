import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Accept All in the main conversation's Needs You (#21863): which tasks one press sends, mirroring the web's
/// `web/src/lib/accept-verifications.test.ts`. The hub checks every item again; this is what the button offers.
struct AcceptAllVerificationsTests {
    private let at = "2026-12-03T13:00:00Z"

    private func todo(_ id: String = "uc", state: String = "user_check", ask: [String: Any]? = nil, done: Bool = false,
                      delivery: [String: Any]? = nil) -> TodoItem {
        var t: [String: Any] = ["id": id, "title": "Finished \(id)", "origin": "main", "created_at": at, "updated_at": at,
                                "supervision": ["supervisor": "main", "state": state,
                                                "reviews": [["at": at, "verdict": state == "needs_user" ? "needs_user" : "accepted"]]]]
        if let ask { t["ask"] = ask }
        if done { t["done_at"] = at }
        if let delivery { t["delivery"] = delivery }
        return try! JSON.decoder.decode(TodoItem.self, from: JSONSerialization.data(withJSONObject: t))
    }

    @Test func namesTheVerificationRoundARowShows() {
        #expect(AcceptAllVerifications.item(todo(ask: ["asked_at": at, "verdict": "Ready"]))
            == .init(todoID: "uc", askedAt: at))
        #expect(AcceptAllVerifications.item(todo(ask: ["outcome": "done", "asked_at": at, "verdict": "Ready"]))
            == .init(todoID: "uc", askedAt: at))
        #expect(AcceptAllVerifications.item(todo()) == .init(todoID: "uc", askedAt: nil))
    }

    @Test func neverSendsADecisionQuestionOtherConclusionApprovalOrClosedTask() {
        #expect(AcceptAllVerifications.item(todo(ask: ["outcome": "decide", "asked_at": at, "verdict": "Pick one", "recommend": "A"])) == nil)
        #expect(AcceptAllVerifications.item(todo(ask: ["outcome": "cannot", "asked_at": at, "verdict": "Blocked"])) == nil)
        #expect(AcceptAllVerifications.item(todo(state: "needs_user")) == nil)
        #expect(AcceptAllVerifications.item(todo(), liveAsks: 1) == nil)
        #expect(AcceptAllVerifications.item(todo(done: true)) == nil)
        #expect(AcceptAllVerifications.item(todo(delivery: ["state": "pr", "unblock": "user", "at": at])) == nil)
    }

    @Test func sendsAtMostTheHubsLimitInOrder() {
        let todos = (0..<(AcceptAllVerifications.maximum + 5)).map { todo("uc-\($0)") }
        let byID = Dictionary(uniqueKeysWithValues: todos.map { ($0.id, $0) })
        let items = AcceptAllVerifications.items(todos.map(\.id), todo: { byID[$0] }, liveAsks: { _ in 0 })
        #expect(items.count == AcceptAllVerifications.maximum)
        #expect(items.first?.todoID == "uc-0")
    }

    @Test func encodesNoRoundForAPlainPass() throws {
        let data = try JSON.encoder.encode([AcceptAllVerifications.Item(todoID: "a", askedAt: nil),
                                            AcceptAllVerifications.Item(todoID: "b", askedAt: at)])
        let back = try JSONSerialization.jsonObject(with: data) as? [[String: String]]
        #expect(back == [["todo_id": "a"], ["todo_id": "b", "asked_at": at]])
    }

    @Test func readsTheHubsAnswer() throws {
        let json = #"{"results":[{"todo_id":"a","result":"accepted"},{"todo_id":"b","result":"skipped","code":"active_work"}],"accepted":1,"handled":0,"skipped":1,"failed":0}"#
        let reply = try JSON.decoder.decode(AcceptAllVerifications.Reply.self, from: Data(json.utf8))
        #expect(reply.done == 1 && reply.left == 1)
        #expect(reply.results.last?.code == "active_work")
    }
}
