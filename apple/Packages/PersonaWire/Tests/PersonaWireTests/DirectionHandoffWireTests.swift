import Foundation
import Testing
import PersonaWire

struct DirectionHandoffWireTests {
    @Test func explicitCarryNoneIsDifferentFromOmission() throws {
        let selected = DirectionHandoffRequest(
            targetConversationId: ConversationID("target"), carry: DirectionHandoffCarry.none, oldConversation: .keep
        )
        let body = try JSON.encoder.encode(selected)
        let fields = try #require(JSONSerialization.jsonObject(with: body) as? [String: String])
        #expect(fields == ["target_conversation_id": "target", "carry": "none", "old_conversation": "keep"])
        let fresh = DirectionHandoffRequest(carry: .summary, oldConversation: .archive, prompt: "Continue the draft")
        let draft = try JSON.encoder.encode(fresh)
        let values = try #require(JSONSerialization.jsonObject(with: draft) as? [String: String])
        #expect(values == ["carry": "summary", "old_conversation": "archive", "prompt": "Continue the draft"])
        #expect(try JSON.decoder.decode(DirectionHandoffRequest.self, from: draft) == fresh)
        #expect(DirectionHandoffCarry(rawValue: "future") == .unknown("future"))
        #expect(DirectionHandoffOldPolicy(rawValue: "future") == .unknown("future"))
    }

    private var receipt: [String: Any] {
        ["ok": true, "old_conversation_id": "source", "new_conversation_id": "target",
         "machine_id": "other-computer", "carried": false, "archived": true, "transferred_todos": 0]
    }

    private func read(_ object: [String: Any], target: ConversationID? = nil) throws -> DirectionHandoffResponse {
        try DirectionHandoffResponse.confirmed(
            from: JSONSerialization.data(withJSONObject: object), source: ConversationID("source"), target: target
        )
    }

    @Test func committedValuesStayAuthoritative() throws {
        var result = receipt
        result["future"] = true
        let decoded = try read(result, target: ConversationID("target"))
        #expect(decoded.archived)
        #expect(!decoded.carried)
        #expect(decoded.machineId == MachineID("other-computer"))
        #expect(decoded.transferredTodos == 0)
        result["transferred_todos"] = 9
        #expect(try read(result).transferredTodos == 9)
    }

    @Test func incompleteResponsesCannotLookSuccessful() throws {
        for field in receipt.keys {
            var answer = receipt
            answer.removeValue(forKey: field)
            #expect(throws: (any Error).self) { try read(answer) }
            answer[field] = NSNull()
            #expect(throws: (any Error).self) { try read(answer) }
        }
        for (field, value) in [
            ("ok", false as Any), ("archived", "yes"), ("carried", 1), ("transferred_todos", -1),
            ("transferred_todos", "0"), ("old_conversation_id", "other"), ("new_conversation_id", "source"),
            ("new_conversation_id", " "), ("machine_id", "computer\n")
        ] {
            var bad = receipt
            bad[field] = value
            #expect(throws: (any Error).self) { try read(bad) }
        }
        #expect(throws: DirectionHandoffResponse.ReceiptError.differentConversation) {
            try read(receipt, target: ConversationID("another"))
        }
    }
}
