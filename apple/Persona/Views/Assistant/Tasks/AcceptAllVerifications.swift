import Foundation
import PersonaWire

// Accept All in the main conversation's Needs You tray (#21863), the web's `web/src/lib/accept-verifications.ts`. The
// hub decides what one press may accept (`POST /api/v1/todos/accept-verifications` checks every item again); this only
// picks the rows the tray shows as plain verifications and names the round each one shows, so a round that changed
// since is not taken.

/// Which of the tray's tasks Accept All sends, and what it sends for each.
nonisolated enum AcceptAllVerifications {
    /// The fewest plain verifications that show Accept All: one alone keeps its own Pass.
    static let minimum = 2
    /// The most one press sends (the hub's limit).
    static let maximum = 50

    /// One task Accept All sends: the to-do and the verification round its row shows (nil for one no round was raised
    /// for, the row's plain Pass).
    struct Item: Encodable, Equatable, Sendable {
        var todoID: String
        var askedAt: String?

        enum CodingKeys: String, CodingKey {
            case todoID = "todo_id"
            case askedAt = "asked_at"
        }
    }

    /// The task's acceptance as Accept All would send it, or nil when it is no plain verification: a decision, a
    /// question from its Agent (`liveAsks`), a conclusion other than "done", a delivery waiting on the owner's approval,
    /// a round the owner said Don't handle for, or a closed task is answered one by one.
    static func item(_ todo: TodoItem, liveAsks: Int = 0) -> Item? {
        guard todo.doneAt == nil, liveAsks == 0, todo.reviewState == .userCheck, !todo.decisionDismissed,
              todo.delivery?.waitsForOwner != true else { return nil }
        // the web's `openAsk`: an ask with a verdict and a time
        let listed = AssistantEntries.openAsk(todo)
        if let listed {
            let outcome = listed.outcome ?? ""
            // a personal verification round (no outcome) or the acceptance round (`done`); anything else is not pressed
            guard outcome.isEmpty || outcome == "done" else { return nil }
            return Item(todoID: todo.id, askedAt: listed.askedAt)
        }
        return Item(todoID: todo.id, askedAt: nil)
    }

    /// What Accept All sends for the tray's task ids, in their order, at most `maximum`.
    static func items(_ ids: [String], todo: (String) -> TodoItem?, liveAsks: (TodoItem) -> Int) -> [Item] {
        var out: [Item] = []
        for id in ids {
            guard let t = todo(id), let item = item(t, liveAsks: liveAsks(t)) else { continue }
            out.append(item)
            if out.count == maximum { break }
        }
        return out
    }

    /// The hub's answer: each item's result in the order sent, and their counts.
    struct Reply: Decodable, Equatable, Sendable {
        struct Result: Decodable, Equatable, Sendable {
            var todoID: String
            var result: String
            var code: String?
            var error: String?

            enum CodingKeys: String, CodingKey {
                case result, code, error
                case todoID = "todo_id"
            }
        }

        var results: [Result] = []
        var accepted = 0
        var handled = 0
        var skipped = 0
        var failed = 0

        /// Taken by this press or already taken before it.
        var done: Int { accepted + handled }
        /// What stays in the tray for the owner to look at one by one.
        var left: Int { skipped + failed }
    }
}

nonisolated extension APIClient {
    /// Accept All in the main conversation (`POST /api/v1/todos/accept-verifications`, #21863): `conversation` is the
    /// main conversation's id (the hub refuses any other with 403). Each item is accepted on its own, through the same
    /// acceptance as its own Accept, so a retry takes nothing twice; the answer says what became of each.
    func acceptVerifications(conversation: String, items: [AcceptAllVerifications.Item]) async throws -> AcceptAllVerifications.Reply {
        struct Body: Encodable {
            var conversation: String
            var items: [AcceptAllVerifications.Item]
        }
        // one item after another on the hub, each as long as a single accept can take
        return try await post("/api/v1/todos/accept-verifications", body: Body(conversation: conversation, items: items),
                              timeout: Self.todoCloseConfirmWait * 2, as: AcceptAllVerifications.Reply.self)
    }
}
