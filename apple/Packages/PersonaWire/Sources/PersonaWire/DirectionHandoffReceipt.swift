import Foundation

extension DirectionHandoffResponse {
    public enum ReceiptError: Error, Sendable, Equatable {
        case incomplete
        case differentConversation
    }

    /// The generated reader tolerates missing fields for rolling upgrades.
    /// For a write receipt, a missing count or flag is an uncertain outcome.
    /// Inspect the required keys in the same decoder before using that reader.
    private struct Committed: Decodable {
        let receipt: DirectionHandoffResponse

        init(from decoder: Decoder) throws {
            let values = try decoder.container(keyedBy: DirectionHandoffResponse.CodingKeys.self)
            guard try values.decode(Bool.self, forKey: .ok),
                  try values.decode(Int.self, forKey: .transferredTodos) >= 0 else {
                throw ReceiptError.incomplete
            }
            _ = try values.decode(Bool.self, forKey: .archived)
            _ = try values.decode(Bool.self, forKey: .carried)
            receipt = try DirectionHandoffResponse(from: decoder)
        }
    }

    /// Only the manager can choose the destination computer. It cannot
    /// substitute a different chat for the one that the owner confirmed.
    public static func confirmed(
        from data: Data, source: ConversationID, target: ConversationID?
    ) throws -> DirectionHandoffResponse {
        let answer = try JSON.decoder.decode(Committed.self, from: data).receipt
        let ids = [answer.machineId.rawValue, answer.oldConversationId.rawValue, answer.newConversationId.rawValue]
        guard ids.allSatisfy({ !$0.isEmpty && $0.rangeOfCharacter(from: .whitespacesAndNewlines.union(.controlCharacters)) == nil }) else {
            throw ReceiptError.incomplete
        }
        guard answer.oldConversationId == source, answer.newConversationId != source,
              target == nil || target == answer.newConversationId else {
            throw ReceiptError.differentConversation
        }
        return answer
    }
}
