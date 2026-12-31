import Foundation
import PersonaWire
import Testing
@testable import Persona

/// Siri and the watch show, read out, settle and buzz for the waiting cards that the app itself shows, and for no other (#51949). Every name
/// and id here is made up.
@MainActor struct CardVisibilityTests {
    private func session(_ id: String, hidden: Bool = false, approves: Bool = true) throws -> Session {
        let json: [String: Any] = ["machine_id": "m1", "session_id": id, "title": id, "cwd": "/w", "status": "idle", "state": "needs_you",
                                   "hidden_by_directory": hidden, "capabilities": ["read": true, "send": approves, "approve": approves]]
        return try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: json))
    }

    private func card(_ chat: String, at second: Int, kind: String = "permission", under parent: String? = nil, muted: Bool = false, blocked: Bool = false) throws -> Interaction {
        var json: [String: Any] = ["id": chat.isEmpty ? "ix-none" : "ix-" + chat, "machine_id": "m1", "session_id": chat, "kind": kind, "summary": "asks in \(chat)",
                                   "created_at": "2026-12-30T10:00:0\(second)Z", "muted": muted]
        if let parent { json["folded_under"] = parent }
        if blocked { json["bot"] = ["id": "b-1", "name": "Helper", "blocked": true] }
        return try JSON.decoder.decode(Interaction.self, from: JSONSerialization.data(withJSONObject: json))
    }

    // MARK: Siri

    private struct Case {
        let name: String
        let cards: [Interaction]
        /// How many Siri says are waiting, the one it reads out, and whether it may settle that one.
        let counted: Int, first: String?, settles: Bool
    }

    @Test func siriReadsAndSettlesOnlyWhatTheAppShows() throws {
        let rows = [try session("open"), try session("hidden", hidden: true), try session("over", approves: false), try session("later")]
        let open = try card("open", at: 5), hidden = try card("hidden", at: 1)
        let cases = [
            Case(name: "a hidden one is older", cards: [open, hidden], counted: 1, first: "ix-open", settles: true),
            Case(name: "nothing but hidden ones", cards: [hidden, try card("child", at: 2, under: "hidden")], counted: 0, first: nil, settles: false),
            Case(name: "one that the app knows to be hidden, and no list has", cards: [open, try card("away", at: 1)], counted: 1, first: "ix-open", settles: true),
            Case(name: "one that no list has", cards: [open, try card("unlisted", at: 1)], counted: 2, first: "ix-unlisted", settles: false),
            Case(name: "one that takes no approval any more", cards: [open, try card("over", at: 1)], counted: 2, first: "ix-over", settles: false),
            Case(name: "one folded under a chat that shows", cards: [open, try card("child", at: 1, under: "later")], counted: 2, first: "ix-child", settles: true),
            Case(name: "one of no chat", cards: [open, try card("", at: 1)], counted: 2, first: "ix-none", settles: true),
            Case(name: "a muted one", cards: [open, try card("later", at: 1, muted: true)], counted: 1, first: "ix-open", settles: true),
            Case(name: "a blocked bot's", cards: [open, try card("bot", at: 1, blocked: true)], counted: 2, first: "ix-open", settles: true),
            Case(name: "nothing but a blocked bot's", cards: [try card("bot", at: 1, blocked: true), hidden], counted: 1, first: nil, settles: false),
            Case(name: "a question", cards: [open, try card("later", at: 1, kind: "question")], counted: 2, first: "ix-later", settles: false),
        ]
        for c in cases {
            let cards = IntentPicker.shown(c.cards, rows: rows, hidden: { $0.sessionID == "away" })
            let waiting = IntentPicker.waiting(cards, sessions: rows, mutes: [:]), target = ApproveFirstIntent.target(cards, sessions: rows, mutes: [:])
            #expect(waiting.cards.count == c.counted && waiting.first?.id == c.first && target?.id == c.first, "\(c.name)")
            let settles = target.map { t in ApproveFirstIntent.resolution(for: t) != nil && t.canAnswer(session: rows.first { $0.key == t.sessionKey }) }
            #expect(settles ?? false == c.settles, "\(c.name)")
            let says = PersonaStatusIntent.text(sessions: rows, interactions: cards, mutes: [:])
            for card in c.cards where card.id != c.first { #expect(!says.contains("asks in \(card.sessionID)"), "\(c.name)") }
            if let first = waiting.first, first.kind == .permission { #expect(says.contains("asks in \(first.sessionID)"), "\(c.name)") }
            #expect(says.contains(BotBlocked.words) == (c.first == nil && c.counted > 0), "\(c.name)")
        }
        // The folder shows again: the hub's row goes before what the app knew.
        let shown = [try session("open"), try session("hidden")]
        #expect(ApproveFirstIntent.target(IntentPicker.shown([open, hidden], rows: shown, hidden: { _ in true }), sessions: shown, mutes: [:])?.id == "ix-hidden")
    }

    /// The first card's chat, and the one it is folded under, have no row. The hub is asked by id before Siri says or settles anything.
    @Test func siriAsksBeforeItReadsOrSettlesACardNobodyPlaces() async throws {
        let rows = [try session("open"), try session("later")], open = try card("open", at: 8)
        let shown = APIClient.CardSession.row(try session("x")), hidden = APIClient.CardSession.row(try session("x", hidden: true))
        func far(_ chat: String = "far", at second: Int = 1, under parent: String? = nil) throws -> Interaction { try card(chat, at: second, under: parent) }
        struct Ask { let name: String, cards: [Interaction], answers: [String: APIClient.CardSession], asked: [String], counted: Int, first: String, says: Bool, settles: Bool }
        let cases = [
            Ask(name: "hidden", cards: [try far()], answers: ["far": hidden], asked: ["far"], counted: 1, first: "ix-open", says: true, settles: false),
            Ask(name: "shown", cards: [try far()], answers: ["far": shown], asked: ["far"], counted: 2, first: "ix-far", says: true, settles: false),
            Ask(name: "no row", cards: [try far()], answers: ["far": .none], asked: ["far"], counted: 2, first: "ix-far", says: false, settles: false),
            Ask(name: "no answer", cards: [try far()], answers: [:], asked: ["far"], counted: 2, first: "ix-far", says: false, settles: false),
            Ask(name: "folded, hidden itself", cards: [try far(under: "p")], answers: ["far": hidden], asked: ["far"], counted: 1, first: "ix-open", says: true, settles: false),
            Ask(name: "folded, shown itself", cards: [try far(under: "p")], answers: ["far": shown], asked: ["far"], counted: 2, first: "ix-far", says: true, settles: true),
            Ask(name: "folded under a hidden one", cards: [try far(under: "p"), try far("two", at: 2, under: "p")], answers: ["far": .none, "p": hidden],
                asked: ["far", "p"], counted: 1, first: "ix-open", says: true, settles: false),
            Ask(name: "folded under a shown one", cards: [try far(under: "p")], answers: ["far": .none, "p": shown], asked: ["far", "p"], counted: 2, first: "ix-far", says: true, settles: true),
            Ask(name: "folded, no row of either", cards: [try far(under: "p")], answers: ["far": .none, "p": .none], asked: ["far", "p"], counted: 2, first: "ix-far", says: false, settles: false),
            Ask(name: "folded, no answer for the other", cards: [try far(under: "p")], answers: ["far": .none], asked: ["far", "p"], counted: 2, first: "ix-far", says: false, settles: false),
            Ask(name: "folded under one that is listed", cards: [try far(under: "later")], answers: [:], asked: [], counted: 2, first: "ix-far", says: true, settles: true),
            Ask(name: "not the first", cards: [try far(at: 9)], answers: [:], asked: [], counted: 2, first: "ix-open", says: true, settles: true),
            Ask(name: "more hidden ones than are asked for", cards: try (1 ... 4).map { try far("h\($0)", at: $0) }, answers: ["h1": hidden, "h2": hidden, "h3": hidden, "h4": hidden],
                asked: ["h1", "h2", "h3"], counted: 2, first: "ix-h4", says: false, settles: false),
        ]
        for c in cases {
            var asked: [String] = []
            let cards = await IntentPicker.checkingFirst([open] + c.cards, rows: rows, sessions: rows, mutes: [:], hidden: { _ in false }) {
                asked.append($0.sessionID)
                return c.answers[$0.sessionID] ?? .failed
            }
            let waiting = IntentPicker.waiting(cards, sessions: rows, mutes: [:]), target = try #require(ApproveFirstIntent.target(cards, sessions: rows, mutes: [:]))
            #expect(asked == c.asked && waiting.cards.count == c.counted && target.id == c.first, "\(c.name)")
            #expect((ApproveFirstIntent.resolution(for: target) != nil && target.canAnswer(session: rows.first { $0.key == target.sessionKey })) == c.settles, "\(c.name)")
            let says = PersonaStatusIntent.text(sessions: rows, interactions: cards, mutes: [:])
            #expect(says.contains("asks in \(target.sessionID)") == c.says && says.components(separatedBy: "asks in").count == (c.says ? 2 : 1), "\(c.name)")
        }
        // The one before was known to be hidden from the start: the next has been read out, and may be settled.
        let next = await IntentPicker.checkingFirst([open, try far()], rows: rows, sessions: rows, mutes: [:], hidden: { $0.sessionID == "far" }) { _ in .failed }
        #expect(next == [open] && ApproveFirstIntent.resolution(for: open) != nil)
    }

    @MainActor private final class Hub {
        enum Answer: Equatable { case row, hidden, none, list, elsewhere, late, down }
        var answer = Answer.none, asked = 0
        var whileAsked: () -> Void = {}

        func client(_ group: String = "") -> APIClient {
            var client = APIClient(config: ServerConfig(url: URL(string: "https://fake.invalid")!, token: "t"), group: group)
            client.transport = { @MainActor in try self.reply($0) }
            return client
        }

        private func reply(_ request: LocalRequest) throws -> Data {
            asked += 1
            whileAsked()
            let id = request.query["session_id"] ?? "", far = ["machine_id": "m1", "session_id": id, "title": "SECRET", "cwd": "/w", "status": "idle"] as [String: Any]
            let rows: [[String: Any]]
            switch answer {
            case .row: rows = [far]
            case .hidden: rows = [far.merging(["hidden_by_directory": true]) { $1 }]
            case .none: rows = []
            case .list: rows = [far.merging(["session_id": "open"]) { $1 }] // an older one, which does not know the question
            case .elsewhere: rows = [far.merging(["machine_id": "m2"]) { $1 }]
            case .late: throw URLError(.timedOut)
            case .down: throw APIError(status: 502, message: "x")
            }
            return try JSONSerialization.data(withJSONObject: ["sessions": rows, "remove": [], "has_more": false, "revision": "r1", "total": rows.count] as [String: Any])
        }
    }

    /// The hub that told of the first card cannot say whose it is. Siri says that it waits and nothing of what is in it, settles neither that one
    /// nor the next, and asks again the next time.
    @Test(arguments: ["permission", "plan", "question", "screen", "elicitation"], [false, true])
    func siriOnlySaysThatACardOfAnUnknownChatWaits(kind: String, folded: Bool) async throws {
        var json: [String: Any] = ["id": "ix-far", "machine_id": "m1", "session_id": "far", "kind": kind, "created_at": "2026-12-30T10:00:01Z", "summary": "SECRET",
                                   "tool_name": "SECRET", "session_title": "SECRET", "plan": "SECRET", "reason": "SECRET", "cwd": "/SECRET", "agent_label": "SECRET",
                                   "questions": [["question": "SECRET?", "header": "SECRET", "multi_select": false, "options": [["label": "SECRET"]]] as [String: Any]]]
        if folded { json["folded_under"] = "parent" }
        let far = try JSON.decoder.decode(Interaction.self, from: JSONSerialization.data(withJSONObject: json)), open = try card("open", at: 8), rows = [try session("open")]
        let hub = Hub(), other = Hub(), folder = FileManager.default.temporaryDirectory.appending(path: "siri-\(UUID().uuidString)")
        let known = HiddenChats(folder: folder)
        func told(by hubs: [APIClient]) async -> [Interaction] {
            await IntentPicker.checkingFirst([open, far], rows: rows, sessions: rows, mutes: [:], hidden: known.contains) {
                await IntentSupport.chat($0, of: hubs, noting: known, waiting: [])
            }
        }
        let bare = Interaction(id: "x", machineID: "m1", sessionID: "x", kind: far.kind)
        func isNeutral(_ cards: [Interaction]) -> Bool {
            let target = ApproveFirstIntent.target(cards, sessions: rows, mutes: [:])
            return cards.count == 2 && target?.id == "ix-far" && target.flatMap(ApproveFirstIntent.resolution) == nil && cards.contains(open)
                && PersonaStatusIntent.text(sessions: rows, interactions: cards, mutes: [:]) == IntentText.status(working: 0, waiting: 2, first: IntentText.waitingPrompt(bare))
        }
        for answer in [Hub.Answer.none, .list, .elsewhere, .late, .down] {
            hub.answer = answer
            #expect(isNeutral(await told(by: [hub.client()])), "\(answer)")
        }
        hub.answer = .row // it is there again
        let there = await told(by: [hub.client()])
        #expect(there == [open, far])
        #expect(PersonaStatusIntent.text(sessions: rows, interactions: there, mutes: [:]).contains("SECRET") == ["permission", "plan", "question"].contains(kind))
        hub.answer = .none
        #expect(isNeutral(await told(by: [hub.client()]))) // what it said before is not kept

        other.answer = .row // the card's own hub is not paired any more, and another one has the same ids
        #expect(isNeutral(await told(by: [other.client("work")])) && other.asked == 0)
        for answer in [Hub.Answer.row, .hidden] { // another account while the first one's answer is on its way
            let account = Box("a")
            known.account = { _ in account.value }
            hub.answer = answer
            hub.whileAsked = { account.value = "b" }
            #expect(isNeutral(await told(by: [hub.client()])) && known.now.isEmpty)
        }
        hub.whileAsked = {}
        #expect(await told(by: [hub.client()]).map(\.id) == ["ix-open"] && known.now.count == 1) // hidden, as this account is told
    }

    private final class Box { var value: String; init(_ value: String) { self.value = value } }

    // MARK: The watch

    private func key(_ id: String, group: String = "") -> SessionKey { SessionKey(group: group, machineID: "m1", sessionID: id) }

    /// The watch reads the hub itself: its rows say what is hidden, and where they lack a chat what the phone or an earlier read said stands.
    @Test func theWatchKeepsWhatWasSaidOfAChatWithoutARow() throws {
        let hidden = try card("hidden", at: 1), open = try card("open", at: 2), bot = try card("bot", at: 3), cards = [hidden, open, bot]
        var chats = WatchChats().reading([try session("hidden", hidden: true), try session("open")], cards: cards, isNewer: true)
        #expect(chats.hidden == [key("hidden")] && chats.shown(cards).map(\.id) == ["ix-open", "ix-bot"])
        chats = chats.reading([try session("open")], cards: cards, isNewer: true)
        #expect(chats.shown(cards).map(\.id) == ["ix-open", "ix-bot"])

        // An older hub marks no card of a blocked bot. The phone knows that its chat was refused.
        chats = chats.hearing(WatchChats(shut: [key("bot")]), cards: [open, bot.withheld()])
        #expect(chats.hidden == [key("hidden")]) // which the phone did not pass on
        for _ in 0 ..< 2 {
            chats = chats.reading([try session("open")], cards: cards, isNewer: true)
            let shown = chats.shown(cards)
            #expect(shown.map(\.id) == ["ix-open", "ix-bot"] && shown.map(\.isWithheld) == [false, true] && shown.last?.summary == nil)
        }
        // Rows that were asked for before the phone said it take nothing back; those asked for since do.
        let rows = [try session("open"), try session("bot"), try session("hidden")]
        #expect(chats.reading(rows, cards: cards, isNewer: false) == chats)
        #expect(chats.reading(rows, cards: cards, isNewer: true) == WatchChats())
        #expect(chats.hearing(WatchChats(), cards: cards) == WatchChats()) // the phone passes all of them on, whole
        #expect(chats.leaving([""]) == WatchChats() && chats.leaving(["work"]) == chats)
        #expect(chats.reading(rows, cards: [open], isNewer: false) == WatchChats()) // nothing is kept of a card that is over
    }

    @Test func theSameChatOfAnotherGroupIsAnother() throws {
        var other = try card("hidden", at: 1)
        other.group = "work"
        let chats = WatchChats(hidden: [key("hidden")], shut: [key("bot")])
        #expect(chats.shown([other, try card("hidden", at: 1)]).map(\.uid) == ["work|ix-hidden"])
    }

    /// A card that is new to the wrist buzzes, but not one that is Orca's, or was there all along and only shows again.
    @Test func onlyNewsBuzzesOnTheWrist() throws {
        let open = try card("open", at: 1), bot = try card("bot", at: 2, blocked: true), cards = [open, bot]
        #expect(WatchGroupRefresh.buzzes(for: ["ix-open", "ix-bot"], in: cards, revealed: []))
        #expect(!WatchGroupRefresh.buzzes(for: ["ix-bot"], in: cards, revealed: []))
        #expect(!WatchGroupRefresh.buzzes(for: ["ix-open"], in: cards, revealed: [key("open")]))
        #expect(!WatchGroupRefresh.buzzes(for: [], in: cards, revealed: []))
    }
}
