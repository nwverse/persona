import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Replays the shared Inbox offers cases (#19151, `spec/fixtures/inbox-offers`): what an item, its suggestion and
/// its hand-off page offer as the item's manager decides, with this client's own rule when an older hub omits the
/// fields. The cases are read from the repository's fixtures, never copied.
@MainActor
struct InboxOffersFixtureTests {
    private static let root = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()

    private static func fixture(_ name: String) throws -> Data {
        try Data(contentsOf: root.appending(path: "spec/fixtures/inbox-offers/" + name))
    }

    private struct FixtureFailure: Error, CustomStringConvertible {
        var description: String
        init(_ description: String) { self.description = description }
    }

    // MARK: - Items

    private struct ItemsFixture: Decodable {
        var version: Int
        var cases: [Case]

        struct Case: Decodable {
            var name: String
            var input: Input
            var expected: Expected
        }

        struct Input: Decodable {
            var channel: String
            var done: Bool
            var suggestion: String
            var handback: Bool
            var quarantined: Bool
            var policy_route: String
        }

        struct Expected: Decodable {
            var offers: Offers

            struct Offers: Decodable {
                var can_reply: Bool
                var can_draft: Bool
            }
        }
    }

    private static let itemNames = [
        "open_chat", "open_mail", "connector_that_takes_replies", "connector_that_takes_no_reply",
        "no_way_back", "done_keeps_reply_not_draft", "suggested_reply_waits",
        "reply_handed_back_is_no_suggested_reply", "other_suggestion_leaves_draft", "quarantined_from_ai",
        "policy_owner_draft", "policy_owner_only", "policy_bot", "policy_no_reply",
    ]

    private static func itemJSON(_ input: ItemsFixture.Input, offers: ItemsFixture.Expected.Offers?) throws -> Data {
        var object: [String: Any] = [
            "id": "lark:offers:1", "source": "lark", "kind": "dm", "account": "feishu", "account_name": "Feishu",
            "title": "Offer case", "preview": "Preview", "count": 1,
        ]
        switch input.channel {
        case "chat":
            object["source"] = "lark"
            object["kind"] = "dm"
            object["lark"] = ["feed_id": "feed_1", "is_group": false]
        case "mail":
            object["source"] = "mail"
            object["kind"] = "mail"
            object["mail"] = ["account_id": "acc_1", "uids": [1]]
        case "connector":
            object["source"] = "github"
            object["kind"] = "mention"
            object["connector"] = ["thread": "example-org/example-repo#1", "can_reply": true]
        case "connector_closed":
            object["source"] = "github"
            object["kind"] = "mention"
            object["connector"] = ["thread": "example-org/example-repo#2", "can_reply": false]
        case "none":
            object["source"] = "assistant"
            object["kind"] = "assistant_post"
        default:
            throw FixtureFailure("unknown channel \(input.channel)")
        }
        if input.done { object["done_at"] = "2026-01-02T03:04:05Z" }
        if !input.suggestion.isEmpty {
            object["suggestion"] = [
                "version": 1, "kind": input.suggestion, "text": "Suggested words", "handback": input.handback,
            ]
        }
        if let offers {
            object["can_reply"] = offers.can_reply
            object["can_draft"] = offers.can_draft
        }
        return try JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])
    }

    @Test func itemsFixtureManifest() throws {
        let fixture = try JSON.decoder.decode(ItemsFixture.self, from: Self.fixture("items.json"))
        #expect(fixture.version == 1)
        #expect(fixture.cases.count == 14)
        #expect(fixture.cases.map(\.name) == Self.itemNames)
    }

    @Test func itemOffersReplay() throws {
        let fixture = try JSON.decoder.decode(ItemsFixture.self, from: Self.fixture("items.json"))
        for c in fixture.cases {
            // The manager's answer, decoded on the wire.
            let hub = try JSON.decoder.decode(InboxItem.self, from: Self.itemJSON(c.input, offers: c.expected.offers))
            #expect(hub.canReply == c.expected.offers.can_reply, "\(c.name): can_reply decoded")
            #expect(hub.canDraft == c.expected.offers.can_draft, "\(c.name): can_draft decoded")
            #expect(hub.offersReply == c.expected.offers.can_reply, "\(c.name): offersReply follows the manager")
            #expect(hub.offersDraft == c.expected.offers.can_draft, "\(c.name): offersDraft follows the manager")

            // An older hub omits both fields: this client's own rule stands in. It cannot see the visibility
            // quarantine or the reply policy, and an item with no connector reads as answerable to it.
            let old = try JSON.decoder.decode(InboxItem.self, from: Self.itemJSON(c.input, offers: nil))
            #expect(old.canReply == nil && old.canDraft == nil, "\(c.name): omitted fields decode as nil")
            let ownReply = c.input.channel != "connector_closed"
            let ownDraft = ownReply && !c.input.done
                && !(c.input.suggestion == "reply" && !c.input.handback)
            #expect(old.offersReply == ownReply, "\(c.name): own reply rule")
            #expect(old.offersDraft == ownDraft, "\(c.name): own draft rule")
        }
    }

    @Test func itemOffersHonorTheManagerOverTheOwnRule() throws {
        func item(_ extra: [String: Any]) throws -> InboxItem {
            var object: [String: Any] = [
                "id": "github:offers:1", "source": "github", "kind": "mention", "account": "gh",
                "account_name": "GitHub", "title": "PR", "preview": "Preview", "count": 1,
                "connector": ["thread": "example-org/example-repo#1", "can_reply": false],
            ]
            for (key, value) in extra { object[key] = value }
            return try JSON.decoder.decode(InboxItem.self,
                                           from: JSONSerialization.data(withJSONObject: object, options: [.sortedKeys]))
        }
        let own = try item([:])
        #expect(!own.offersReply && !own.offersDraft, "a connector that takes no reply keeps this client's old rule")
        #expect(try item(["can_draft": true]).offersDraft, "the manager's can_draft wins")
        let mixed = try item(["can_reply": true, "can_draft": false])
        #expect(mixed.offersReply && !mixed.offersDraft, "can_reply and can_draft are read separately")
        let chat = try JSON.decoder.decode(InboxItem.self, from: Data(#"""
        {"id":"lark:offers:2","source":"lark","kind":"dm","account":"feishu","account_name":"Feishu","title":"T",
         "preview":"P","count":1,"can_reply":false,"can_draft":false}
        """#.utf8))
        #expect(!chat.offersReply && !chat.offersDraft, "a chat with no way back is refused by the manager")
    }

    // MARK: - Suggestions

    private struct SuggestionsFixture: Decodable {
        var version: Int
        var cases: [Case]

        struct Case: Decodable {
            var name: String
            var input: Input
            var expected: Expected
        }

        struct Input: Decodable {
            var kind: String
            var handback: Bool
        }

        struct Expected: Decodable {
            var offers: Offers

            struct Offers: Decodable {
                var actions: [String]
            }
        }
    }

    private static let suggestionNames = [
        "reply", "agent", "handoff", "conclusion_is_only_read", "todo_edits_on_its_card",
        "unknown_kind_is_not_edited_blind", "handback_reply", "handback_conclusion",
    ]

    private static let suggestionActionNames = ["confirm", "edit", "reject", "instruct", "later"]

    private static func suggestionJSON(_ input: SuggestionsFixture.Input, actions: [String]?) throws -> Data {
        var object: [String: Any] = [
            "version": 1, "kind": input.kind, "text": "Suggested words", "handback": input.handback,
        ]
        if let actions { object["actions"] = actions }
        return try JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])
    }

    @Test func suggestionsFixtureManifest() throws {
        let fixture = try JSON.decoder.decode(SuggestionsFixture.self, from: Self.fixture("suggestions.json"))
        #expect(fixture.version == 1)
        #expect(fixture.cases.count == 8)
        #expect(fixture.cases.map(\.name) == Self.suggestionNames)
    }

    @Test func suggestionOffersReplay() throws {
        let fixture = try JSON.decoder.decode(SuggestionsFixture.self, from: Self.fixture("suggestions.json"))
        for c in fixture.cases {
            let expected = c.expected.offers.actions
            // The manager's buttons, decoded in its order.
            let hub = try JSON.decoder.decode(InboxItem.Suggestion.self,
                                              from: Self.suggestionJSON(c.input, actions: expected))
            #expect(hub.actions == expected, "\(c.name): actions decoded in order")
            #expect(hub.offeredActions == expected, "\(c.name): manager actions used")
            #expect(hub.canEdit == expected.contains("edit"), "\(c.name): manager decides edit")
            for action in Self.suggestionActionNames {
                #expect(hub.offersAction(action) == expected.contains(action), "\(c.name): manager decides \(action)")
            }
            let cardActions = InboxEventText.actions(hub)
            #expect(cardActions.contains(.edit) == expected.contains("edit"),
                    "\(c.name): the card's Edit follows the manager")
            #expect(cardActions.count == expected.filter { ["confirm", "edit", "reject"].contains($0) }.count,
                    "\(c.name): the card draws only the buttons it has")

            // An older hub omits actions: this client's own rule stands in.
            let old = try JSON.decoder.decode(InboxItem.Suggestion.self,
                                              from: Self.suggestionJSON(c.input, actions: nil))
            #expect(old.actions == nil, "\(c.name): omitted actions decode as nil")
            #expect(old.offeredActions == expected, "\(c.name): own actions")
            #expect(old.canEdit == expected.contains("edit"), "\(c.name): own edit rule")
            for action in Self.suggestionActionNames {
                #expect(old.offersAction(action) == expected.contains(action), "\(c.name): own \(action) rule")
            }
            let oldCardActions = InboxEventText.actions(old)
            #expect(oldCardActions.contains(.edit) == expected.contains("edit"),
                    "\(c.name): the card's Edit follows the own rule")
            #expect(oldCardActions.count == expected.filter { ["confirm", "edit", "reject"].contains($0) }.count,
                    "\(c.name): the card draws only the buttons it has")
        }
    }

    @Test func suggestionDeclaredActionsOverrideTheOwnRule() throws {
        func suggestion(_ object: [String: Any]) throws -> InboxItem.Suggestion {
            try JSON.decoder.decode(InboxItem.Suggestion.self,
                                    from: JSONSerialization.data(withJSONObject: object, options: [.sortedKeys]))
        }
        // The manager's list wins over this client's rule for its kind, in both directions.
        let reply = try suggestion(["version": 1, "kind": "reply", "text": "Words", "actions": ["confirm", "reject"]])
        #expect(!reply.canEdit && reply.offeredActions == ["confirm", "reject"])
        #expect(InboxEventText.actions(reply) == [.confirm(InboxEventText.confirmTitle(reply)), .reject])
        let conclusion = try suggestion(["version": 1, "kind": "conclusion", "text": "Words",
                                         "actions": ["confirm", "edit", "reject"]])
        #expect(conclusion.canEdit, "a manager that sends edit for a conclusion is followed")
        let plan = try suggestion(["version": 1, "kind": "plan", "text": "Words",
                                   "actions": ["confirm", "edit", "reject"]])
        #expect(plan.canEdit, "a manager that sends edit for an unknown kind is followed")
        let empty = try suggestion(["version": 1, "kind": "reply", "text": "Words", "actions": [] as [String]])
        #expect(empty.offeredActions.isEmpty && !empty.canEdit && InboxEventText.actions(empty).isEmpty)
        // Without declared actions, a conclusion, a to-do and an unknown kind are not edited blind; a handback is.
        for kind in ["conclusion", "todo", "plan"] {
            #expect(!(try suggestion(["version": 1, "kind": kind, "text": "Words"])).canEdit, "\(kind): own rule")
            #expect((try suggestion(["version": 1, "kind": kind, "text": "Words", "handback": true])).canEdit,
                    "\(kind): a handback is edited")
        }
    }

    // MARK: - Hand-off

    #if os(iOS)
    private struct HandoffFixture: Decodable {
        var version: Int
        var cases: [Case]

        struct Case: Decodable {
            var name: String
            var input: Input
            var expected: Expected
        }

        struct Input: Decodable {
            var lang: String
            var all_conversations: Bool?
            var computers: [Computer]

            struct Computer: Decodable {
                var name: String
                var online: Bool
                var sessions: [Session]
            }

            struct Session: Decodable {
                var machine_id: String?
                var session_id: String?
                var title: String?
                var assistant: Bool?
                var archived: Bool?
                var state: String?
                var updated_at: String?
            }
        }

        struct Expected: Decodable {
            var handoff: Handoff
        }

        struct Handoff: Codable {
            var presets: [Preset]
            var targets: [Target]
            var more: Int
            var conversations: [Conversation]?
            var more_conversations: Int?
        }

        struct Preset: Codable, Equatable {
            var id: String
            var title: String
            var ask: String
        }

        struct Target: Codable {
            var machine_id: String
            var session_id: String
            var title: String
            var machine: String
            var active_at: String
        }

        struct Conversation: Codable {
            var machine_id: String
            var session_id: String
            var title: String
            var active_at: String
        }
    }

    private static let handoffNames = [
        "presets_en", "presets_zh_hans", "presets_ja", "newest_three_agents_that_take_it",
        "same_instant_keeps_machine_then_session_order", "all_eligible_conversations_on_request",
    ]

    /// Decodes the item's page with the hand-off offers it sends (`GET /api/v1/inbox/{id}`).
    private static func page(_ handoff: [String: Any]) throws -> InboxHandOffPage {
        let root: [String: Any] = [
            "id": "lark:offers:1", "source": "lark", "kind": "dm", "account": "feishu", "account_name": "Feishu",
            "title": "Offer case", "preview": "Preview", "count": 1, "handoff": handoff,
        ]
        let data = try JSONSerialization.data(withJSONObject: root, options: [.sortedKeys])
        return try JSON.decoder.decode(InboxHandOffPage.self, from: data)
    }

    private static func object<T: Encodable>(_ value: T) throws -> [String: Any] {
        let data = try JSONEncoder().encode(value)
        guard let object = try JSONSerialization.jsonObject(with: data) as? [String: Any] else {
            throw FixtureFailure("encoded hand-off offers are not an object")
        }
        return object
    }

    @Test func handoffFixtureManifest() throws {
        let fixture = try JSON.decoder.decode(HandoffFixture.self, from: Self.fixture("handoff.json"))
        #expect(fixture.version == 1)
        #expect(fixture.cases.count == 6)
        #expect(fixture.cases.map(\.name) == Self.handoffNames)
        #expect(fixture.cases.filter { $0.input.computers.isEmpty }.map(\.name)
                == ["presets_en", "presets_zh_hans", "presets_ja"])
        #expect(fixture.cases.filter { $0.name.hasPrefix("presets_") }.map(\.input.lang) == ["en", "zh-Hans", "ja"])
        #expect(fixture.cases.first { $0.name == "all_eligible_conversations_on_request" }?.input.all_conversations == true)
    }

    @Test func handoffOffersReplay() throws {
        let fixture = try JSON.decoder.decode(HandoffFixture.self, from: Self.fixture("handoff.json"))
        for c in fixture.cases {
            let expected = c.expected.handoff
            let page = try Self.page(Self.object(expected))
            let asks = page.offers.asks
            #expect(page.offers.presets?.count == expected.presets.count, "\(c.name): presets decoded")
            #expect(asks == expected.presets.map { InboxHandOffAsk(id: $0.id, title: $0.title, ask: $0.ask) },
                    "\(c.name): manager presets used in order")
            #expect(asks.map(\.id) == ["summarize", "background", "handle"], "\(c.name): preset order")
            #expect(asks.allSatisfy { !$0.ask.isEmpty && !$0.title.isEmpty }, "\(c.name): usable asks")
            #expect(page.offers.targets.map { "\($0.machine_id)/\($0.session_id)" }
                    == expected.targets.map { "\($0.machine_id)/\($0.session_id)" }, "\(c.name): targets in order")
            #expect(page.offers.more == expected.more, "\(c.name): more")
            for target in expected.targets {
                #expect(page.offers.permits(SessionKey(machineID: target.machine_id, sessionID: target.session_id)),
                        "\(c.name): target \(target.session_id) is permitted")
            }
            let untargeted = SessionKey(machineID: "machine_untargeted", sessionID: "session_untargeted")
            #expect(page.offers.permits(untargeted) == (expected.more > 0),
                    "\(c.name): overflow is permitted exactly when more counts it")
            if let conversations = expected.conversations {
                #expect(page.offers.conversations?.count == conversations.count, "\(c.name): conversations decoded")
                #expect(page.chats(group: "group", pins: []).map { "\($0.id.machineID)/\($0.id.sessionID)" }
                        == conversations.map { "\($0.machine_id)/\($0.session_id)" },
                        "\(c.name): conversations offered in order")
                #expect(page.offers.remainingConversations == (expected.more_conversations ?? 0),
                        "\(c.name): more_conversations")
            } else {
                #expect(page.offers.conversations == nil, "\(c.name): absent conversations decode as nil")
                #expect(page.offers.offeredConversations.isEmpty, "\(c.name): absent conversations offer none")
                #expect(page.offers.remainingConversations == 0, "\(c.name): absent count reads as zero")
                #expect(page.chats(group: "group", pins: []).isEmpty, "\(c.name): no existing conversations offered")
            }
        }
    }

    @Test func handoffOmittedFieldsFallBack() throws {
        let fixture = try JSON.decoder.decode(HandoffFixture.self, from: Self.fixture("handoff.json"))
        for c in fixture.cases {
            let expected = c.expected.handoff
            var handoff = try Self.object(expected)
            handoff.removeValue(forKey: "presets")
            handoff.removeValue(forKey: "conversations")
            handoff.removeValue(forKey: "more_conversations")
            let old = try Self.page(handoff)
            #expect(old.offers.presets == nil, "\(c.name): omitted presets decode as nil")
            #expect(old.offers.asks == InboxHandOffOffers.ownAsks, "\(c.name): this client's own asks stand in")
            #expect(old.offers.asks.map(\.id) == ["summarize", "background", "handle"], "\(c.name): own ask order")
            #expect(old.offers.asks == InboxAsk.allCases.map { InboxHandOffAsk(id: $0.id, title: $0.title, ask: $0.ask) },
                    "\(c.name): own asks come from InboxAsk.allCases")
            #expect(old.offers.targets.map { "\($0.machine_id)/\($0.session_id)" }
                    == expected.targets.map { "\($0.machine_id)/\($0.session_id)" }, "\(c.name): targets still honored")
            #expect(old.offers.more == expected.more, "\(c.name): more still honored")
            #expect(old.offers.offeredConversations.isEmpty, "\(c.name): omitted conversations offer none")
            #expect(old.offers.remainingConversations == 0, "\(c.name): omitted count reads as zero")
            #expect(old.chats(group: "group", pins: []).isEmpty, "\(c.name): no conversations from an older manager")
        }
    }

    @Test func handoffPresetBoundaryGuards() throws {
        let emptyList: [Any] = []
        let emptyTargets: [[String: Any]] = []
        func asks(_ presets: Any) throws -> [InboxHandOffAsk] {
            try Self.page(["presets": presets, "targets": emptyTargets, "more": 0]).offers.asks
        }
        // Empty presets fall back to this client's own asks.
        #expect(try asks(emptyList) == InboxHandOffOffers.ownAsks)
        // Every preset skipped when its ask is blank, so the client's own asks stand in.
        #expect(try asks([
            ["id": "summarize", "title": "T", "ask": "   "],
            ["id": "background", "title": "B", "ask": ""],
        ] as [[String: String]]) == InboxHandOffOffers.ownAsks)
        #expect(try asks([["id": "summarize", "title": "T"]] as [[String: String]]) == InboxHandOffOffers.ownAsks,
                "a preset without an ask is skipped")
        // A blank ask is skipped; a blank title falls back to the ask; a padded title is trimmed.
        #expect(try asks([
            ["id": "blank", "title": "T", "ask": "  "],
            ["id": "summarize", "title": "  ", "ask": "Do it"],
            ["id": "handle", "title": "  Handle It  ", "ask": "Handle it now"],
        ] as [[String: String]]) == [
            InboxHandOffAsk(id: "summarize", title: "Do it", ask: "Do it"),
            InboxHandOffAsk(id: "handle", title: "Handle It", ask: "Handle it now"),
        ])
        // A title of another shape falls back to the ask; an element that is not an object is skipped.
        #expect(try asks([
            7,
            ["id": "background", "title": 99, "ask": "Look into it"],
        ] as [Any]) == [InboxHandOffAsk(id: "background", title: "Look into it", ask: "Look into it")])
        // A missing, null or non-array presets block is ignored like an older hub's silence.
        #expect(try Self.page(["targets": emptyTargets, "more": 0]).offers.asks == InboxHandOffOffers.ownAsks)
        #expect(try Self.page(["presets": NSNull(), "targets": emptyTargets, "more": 0]).offers.asks
                == InboxHandOffOffers.ownAsks)
        #expect(try Self.page(["presets": "summarize", "targets": emptyTargets, "more": 0]).offers.asks
                == InboxHandOffOffers.ownAsks)
        // Absent conversations offer none; listed conversations keep their remaining count.
        let older = try Self.page(["presets": emptyList, "targets": emptyTargets, "more": 0])
        #expect(older.offers.offeredConversations.isEmpty && older.offers.remainingConversations == 0)
        let listed = try Self.page([
            "presets": emptyList, "targets": emptyTargets, "more": 0,
            "conversations": [["machine_id": "m", "session_id": "s", "title": "Chat",
                               "active_at": "2026-01-02T03:04:05Z"]],
            "more_conversations": 2,
        ])
        #expect(listed.offers.remainingConversations == 2)
        #expect(listed.chats(group: "group", pins: []).map(\.title) == ["Chat"])
    }
    #endif
}
