import Foundation
import PersonaWire
import Testing
@testable import Persona

/// A waiting card whose chat works in a folder the user hides is in no list, no count and no alert (#51949), whatever the hub fails to say of
/// the chat, and every other card stays where it is. Every name and id here is made up.
@MainActor @Suite(.serialized) struct HiddenCardTests {
    /// A hub whose lists leave hidden chats out, as it does, and what it answers when asked for one chat by its id.
    private final class Hub {
        enum Exact { case row, none, fail }
        var chats: [String: [String: Any]] = [:]
        var exact = Exact.row
        /// The answer of `GET …/info`.
        var info: (status: Int, body: String) = (502, "{}")
        private(set) var asked: [String] = [], infos = 0
        /// Holds an exact read, which has the chat as it was when it was asked for.
        var hold: (() async -> Void)?
        /// Chats of which the hub has no row, whatever it has of the others: their computer is away.
        var away: Set<String> = []

        func put(_ id: String, hidden: Bool = false, listed: Bool = true, state: String = "needs_you") {
            chats[id] = ["machine_id": "m1", "session_id": id, "title": "Private plan", "cwd": "/w", "status": "idle", "state": state,
                         "hidden_by_directory": hidden, "listed": listed && !hidden]
        }

        func answer(_ request: LocalRequest) async throws -> Data {
            if request.path.hasSuffix("/info") {
                infos += 1
                guard info.status != 200 else { return Data(info.body.utf8) }
                let fields = (try? JSONSerialization.jsonObject(with: Data(info.body.utf8)) as? [String: Any])?.compactMapValues { $0 as? String } ?? [:]
                throw APIError(status: info.status, message: "x", fields: fields, details: try? JSON.decoder.decode(JSONValue.self, from: Data(info.body.utf8)))
            }
            guard request.path == "/api/v1/sessions" else { throw APIError(status: 404, message: "x") }
            var rows = chats.values.filter { $0["listed"] as? Bool == true }
            if let id = request.query["session_id"] {
                asked.append(id)
                let (mode, chat) = (exact, chats[id])
                await hold?()
                if mode == .fail { throw APIError(status: 502, message: "x") }
                rows = mode == .row && !away.contains(id) && request.query["machine_id"] == "m1" ? [chat].compactMap(\.self) : []
            }
            return try JSONSerialization.data(withJSONObject: ["sessions": rows.map { $0.filter { $0.key != "listed" } }, "remove": [], "has_more": false,
                                                               "revision": "r1", "total": rows.count] as [String: Any])
        }
    }

    private let folder = FileManager.default.temporaryDirectory.appending(path: "hidden-cards-\(UUID().uuidString)")

    init() throws { try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true) }

    /// The app connected to `hub` with its list read, one buzz counted each.
    private func app(_ hub: Hub, buzzes: Buzzes = Buzzes()) async throws -> AppModel {
        let model = AppModel(stateFolder: folder)
        model.forgetRestoredForTests()
        var client = APIClient(config: ServerConfig(url: URL(string: "https://fake.invalid")!, token: "t"))
        client.sessionLookup = true
        client.transport = { @MainActor in try await hub.answer($0) }
        model.apiForTests = client
        model.interactionStore.attention = { buzzes.count += 1 }
        try await land(hub, in: model)
        return model
    }

    private final class Buzzes { var count = 0 }

    /// The hub's list as it is now, as the Agents list lands it.
    private func land(_ hub: Hub, in model: AppModel) async throws {
        let client = try #require(model.apiForTests)
        let list = SessionListModel<Session>(id: { $0.id }, removalID: { $0 }, fetch: { _, _, _ in try await client.sessionListPage(SessionListQuery()) },
                                             counts: { _ in throw APIError(status: 404, message: "x") }, waitForHints: {})
        await list.load()
        model.sessionLists.setForTests(list, group: "")
        model.landSessionSummaries(list.rows, group: "")
        await settle()
    }

    private func settle() async { for _ in 0 ..< 40 { try? await Task.sleep(for: .milliseconds(1)) } }

    private func key(_ id: String, on machine: String = "m1") -> SessionKey { SessionKey(machineID: machine, sessionID: id) }

    private func card(_ chat: String, id: String? = nil, on machine: String = "m1", under parent: String? = nil, blocked: Bool = false) throws -> Interaction {
        var json: [String: Any] = ["id": id ?? "ix-\(chat)" + (machine == "m1" ? "" : "-" + machine), "machine_id": machine, "session_id": chat, "kind": "permission",
                                   "tool_name": "Bash", "summary": "asks in \(chat)", "created_at": "2026-12-30T10:00:00Z"]
        if let parent { json["folded_under"] = parent }
        if blocked { json["bot"] = ["id": "b-1", "name": "Helper", "blocked": true] }
        return try JSON.decoder.decode(Interaction.self, from: JSONSerialization.data(withJSONObject: json))
    }

    /// The hub names `chat` as changed, or nothing, and enough time goes by for the app to ask again.
    private func hint(_ chat: String?, in model: AppModel) async {
        pass(in: model)
        model.cardSessionsListChanged("", chat.map { SessionListChanges(since: "x", changed: [(machineID: "m1", sessionID: $0)]) })
        pass(in: model)
        model.lookUpCardSessions()
        await settle()
    }

    private func pass(in model: AppModel) {
        for key in model.interactionStore.cardLookups.keys { model.interactionStore.cardLookups[key]?.nextAt = .distantPast }
    }

    private func shown(_ model: AppModel) -> [String] { model.scopedInteractions.map(\.id).sorted() }

    // MARK: What the hub fails to say

    /// Without a row, with an error or with a list that lacks it: the chat is hidden as before. The card of a chat that nobody said anything
    /// of is where it always was, whatever comes for it.
    @Test(arguments: [false, true]) func aChatTheHubSaysNothingOfStaysHidden(fails: Bool) async throws {
        let hub = Hub()
        hub.put("open", state: "idle"); hub.put("hidden", hidden: true)
        let model = try await app(hub), cards = [try card("hidden"), try card("unlisted")]
        model.replaceInteractions("", cards, askedAt: .now)
        await settle()
        #expect(shown(model) == ["ix-unlisted"] && model.pendingInteractions.count == 2)
        hub.exact = fails ? .fail : .none
        for _ in 0 ..< 4 {
            await hint("hidden", in: model)
            await hint(nil, in: model)
            try await land(hub, in: model)
            model.replaceInteractions("", cards, askedAt: .now) // each new connection reads them
        }
        #expect(hub.asked.filter { $0 == "hidden" }.count > 2)
        #expect(shown(model) == ["ix-unlisted"])
        #expect(!model.watchSummary().interactions.contains { $0.id == "ix-hidden" })
        #expect(model.watchSummary().chats?.hidden == [key("hidden")])
        #expect(model.presentation(of: key("hidden"), urgent: false) != model.presentation(of: key("unlisted"), urgent: false))

        hub.put("hidden", listed: false) // the user shows the folder again
        hub.exact = .row
        await hint("hidden", in: model)
        #expect(shown(model) == ["ix-hidden", "ix-unlisted"] && model.watchSummary().chats?.hidden == [])
    }

    /// The list has it again before anybody asks for it.
    @Test func aListThatHasTheChatShowsItsCard() async throws {
        let hub = Hub()
        hub.put("hidden", hidden: true)
        let model = try await app(hub)
        model.replaceInteractions("", [try card("hidden")], askedAt: .now)
        await settle()
        #expect(shown(model).isEmpty)
        hub.put("hidden")
        try await land(hub, in: model)
        #expect(shown(model) == ["ix-hidden"] && !model.hiddenChats.contains(key("hidden")))
    }

    /// An answer that left before a change lands after the hint of it.
    @Test(arguments: [true, false]) func anAnswerFromBeforeAChangeTakesNothingsPlace(hiddenNow: Bool) async throws {
        let hub = Hub()
        hub.put("chat", hidden: hiddenNow, listed: false)
        let model = try await app(hub)
        model.replaceInteractions("", [try card("chat")], askedAt: .now)
        await settle()
        #expect(shown(model).isEmpty == hiddenNow)
        var go: CheckedContinuation<Void, Never>?
        hub.put("chat", hidden: !hiddenNow, listed: false)
        hub.hold = { await withCheckedContinuation { go = $0 } }
        await hint("chat", in: model)
        hub.hold = nil
        hub.put("chat", hidden: hiddenNow, listed: false)
        model.cardSessionsListChanged("", SessionListChanges(since: "x", changed: [(machineID: "m1", sessionID: "chat")]))
        go?.resume()
        await settle()
        #expect(shown(model).isEmpty == hiddenNow)
        #expect(model.interactionStore.cardLookups[key("chat")]?.answered == false) // it is asked again
        pass(in: model)
        model.lookUpCardSessions()
        await settle()
        #expect(shown(model).isEmpty == hiddenNow && model.interactionStore.cardLookups[key("chat")]?.answered == true)
    }

    // MARK: Before the first answer

    /// Until the hub has said something of a chat that no list has, its card stands in its place, counts and opens the chat, and does not say
    /// what it asks. After that it is hidden or as ever: a hub without a row, or without an answer, keeps nothing back.
    @Test(arguments: ["shown", "hidden", "no row", "fails"]) func aCardSaysNothingBeforeTheFirstAnswer(answer: String) async throws {
        let hub = Hub()
        hub.put("open", state: "idle"); hub.put("far", hidden: answer == "hidden", listed: false)
        hub.exact = answer == "fails" ? .fail : answer == "no row" ? .none : .row
        let model = try await app(hub), far = try card("far"), open = try card("open")
        var go: CheckedContinuation<Void, Never>?
        hub.hold = { await withCheckedContinuation { go = $0 } }
        model.replaceInteractions("", [far, open], askedAt: .now)
        #expect(shown(model) == ["ix-far", "ix-open"]) // from the first frame on
        await settle()
        let neutral = try #require(model.scopedInteractions.first { $0.id == "ix-far" })
        #expect(neutral.summary == nil && neutral.toolName == nil && neutral.sessionTitle == nil && neutral.requiresInput)
        #expect(neutral.sessionKey == key("far") && neutral.kind == far.kind && neutral.createdAt == far.createdAt)
        #expect(!model.tellsCard(far) && model.tellsCard(open))
        #expect(model.scopedInteractions.first { $0.id == "ix-open" } == open)
        #expect(model.pendingInteractions.contains(far)) // the chat itself has it whole

        hub.hold = nil
        go?.resume()
        await settle()
        #expect(model.scopedInteractions.first { $0.id == "ix-far" } == (answer == "hidden" ? nil : far))
        #expect(model.tellsCard(far) == (answer != "hidden"))
        await hint("far", in: model) // and it is not kept back again
        #expect(model.scopedInteractions.contains(far) == (answer != "hidden"))
    }

    /// Words that were on the screen are not taken away for as long as a read takes: a card of the last run, one whose chat leaves the list.
    @Test func whatWasShownKeepsItsWords() async throws {
        let hub = Hub()
        hub.put("open"); hub.put("last", listed: false)
        let model = try await app(hub), open = try card("open"), last = try card("last"), new = try card("last", id: "ix-new")
        let folded = try card("open", id: "ix-under", under: "unlisted")
        model.interactionStore.cardsRestored = [last.uid]
        model.replaceInteractions("", [open, last, new, folded], askedAt: .now)
        #expect(model.scopedInteractions.contains(last) && !model.scopedInteractions.contains(new))
        #expect(shown(model) == ["ix-last", "ix-new", "ix-open", "ix-under"])
        await settle()
        #expect(model.scopedInteractions.contains(new))
        hub.hold = { try? await Task.sleep(for: .seconds(1)) }
        hub.put("open", listed: false); hub.put("other", state: "idle")
        try await land(hub, in: model)
        #expect(model.scopedInteractions.contains(open) && model.tellsCard(open) && model.scopedInteractions.contains(folded))
    }

    /// The hub has no row of the chat that asks, and the one it is folded under is in no list: that one is asked for as well.
    @Test(arguments: ["shown", "hidden", "no row"]) func aFoldedCardWaitsForTheChatItIsUnder(parent: String) async throws {
        let hub = Hub(), buzzes = Buzzes()
        hub.put("open", state: "idle"); hub.put("parent", hidden: parent == "hidden", listed: false)
        hub.away = parent == "no row" ? ["child", "parent"] : ["child"]
        let model = try await app(hub, buzzes: buzzes), child = try card("child", under: "parent")
        var go: [String: CheckedContinuation<Void, Never>] = [:]
        hub.hold = { let id = hub.asked.last ?? ""; await withCheckedContinuation { go[id] = $0 } }
        model.receiveLiveInteraction(child)
        await settle()
        #expect(hub.asked.sorted() == ["child", "parent"])
        go["child"]?.resume()
        await settle()
        #expect(shown(model) == ["ix-child"] && model.scopedInteractions.first?.summary == nil && buzzes.count == 0)
        #expect(model.watchSummary().interactions.isEmpty)
        hub.hold = nil
        go["parent"]?.resume()
        await settle()
        let isShown = parent != "hidden"
        #expect(model.scopedInteractions == (isShown ? [child] : []) && buzzes.count == (isShown ? 1 : 0))
        #expect(model.watchSummary().interactions.map(\.id) == (isShown ? ["ix-child"] : []))
    }

    // MARK: Whose word it is

    /// The same computer and chat for another account, paired while an answer for the first is on its way.
    @Test func anotherAccountsAnswerSaysNothing() async throws {
        let hub = Hub(), account = Box("a")
        hub.put("chat", listed: false)
        let model = try await app(hub)
        model.hiddenChats.account = { _ in account.value }
        var go: CheckedContinuation<Void, Never>?
        hub.hold = { await withCheckedContinuation { go = $0 } }
        model.replaceInteractions("", [try card("chat")], askedAt: .now)
        await settle()
        #expect(hub.asked == ["chat"])

        model.replaceInteractions("", [], askedAt: .now)
        account.value = "b"
        hub.hold = nil
        hub.put("chat", hidden: true)
        model.replaceInteractions("", [try card("chat")], askedAt: .now)
        await settle()
        #expect(hub.asked == ["chat", "chat"] && shown(model).isEmpty) // asked for itself, at once
        go?.resume()
        await settle()
        #expect(shown(model).isEmpty)
        account.value = "a" // and what `b` was told is not the first one's
        model.hiddenChats.publish()
        #expect(!model.hiddenChats.contains(key("chat")))
    }

    private final class Box { var value: String; init(_ value: String) { self.value = value } }

    @Test func theSameIdOnAnotherComputerIsAnotherChat() async throws {
        let hub = Hub()
        hub.put("chat", hidden: true)
        let model = try await app(hub)
        model.replaceInteractions("", [try card("chat"), try card("chat", on: "m2")], askedAt: .now)
        await settle()
        #expect(shown(model) == ["ix-chat-m2"])
        #expect(model.hiddenChats.now == [key("chat")])
    }

    // MARK: From the first frame, and folded

    @Test func aRestartShowsNoHiddenCard() async throws {
        let hub = Hub()
        hub.put("hidden", hidden: true)
        let model = try await app(hub), cards = [try card("hidden"), try card("unlisted")]
        model.replaceInteractions("", cards, askedAt: .now)
        await settle()
        await CacheWrites.drain()
        let kept = try Data(contentsOf: #require(LocalStateStore.fileURL("hidden-chats", in: folder)))
        #expect(!String(decoding: kept, as: UTF8.self).contains("Private plan")) // ids only

        let again = AppModel(stateFolder: folder)
        again.forgetRestoredForTests()
        again.hiddenChats.restore()
        again.replaceInteractions("", cards) // from the last run: no list and no hub yet
        #expect(shown(again) == ["ix-unlisted"])
    }

    /// Under a hidden chat, where nobody said anything of the one that asks. A chat's own row goes first.
    @Test func aFoldedCardGoesByTheChatItIsUnder() async throws {
        let hub = Hub()
        hub.put("parent", hidden: true); hub.put("child", listed: false)
        let model = try await app(hub)
        model.replaceInteractions("", [try card("parent"), try card("child", under: "parent"), try card("stray", under: "parent"), try card("lone", under: "other")], askedAt: .now)
        await settle()
        #expect(shown(model) == ["ix-child", "ix-lone"])
    }

    /// What is kept has a bound, and the chats that cards wait in stay.
    @Test func notMoreIsKeptThanNeeded() {
        let chats = HiddenChats(folder: folder), waiting = Set((0 ..< 5).map { key("waiting-\($0)") })
        for key in waiting { chats.note(key, hidden: true, waiting: waiting) }
        for i in 0 ..< HiddenChats.limit { chats.note(key("old-\(i)"), hidden: true, waiting: waiting) }
        #expect(chats.now.count <= HiddenChats.limit && chats.now.isSuperset(of: waiting))
        #expect(chats.contains(key("old-\(HiddenChats.limit - 1)")))
    }

    // MARK: Chats that wait without a card

    /// A chat below the list's first page waits in its terminal. Only the hub's own word on it takes it out of the count, and it is asked for
    /// that once each time.
    @Test(arguments: [
        (502, #"{"code":"node_unreachable"}"#, true), (404, #"{"code":"not_found"}"#, true), (404, #"{"error":"not found"}"#, true),
        (404, #"{"code":"not_found","reason":"no_transcript"}"#, true), (404, #"{"code":"not_found","reason":"unknown_session","confirmed_missing":false}"#, true),
        (404, #"{"code":"not_found","confirmed_missing":true,"retryable":true}"#, true), (405, "{}", true), (403, #"{"code":"other_manager"}"#, true),
        (200, #"{"session_id":"far","machine_id":"m1","status":"working","archived":false}"#, true),
        (404, #"{"code":"not_found","reason":"unknown_session","session_id":"another"}"#, true),
        (404, #"{"code":"not_found","reason":"unknown_session"}"#, false), (404, #"{"code":"not_found","confirmed_missing":true}"#, false),
        (404, #"{"code":"session_hidden"}"#, false), (410, #"{"code":"conversation_deleted"}"#, false),
        (200, #"{"session_id":"far","machine_id":"m1","status":"offline","archived":true}"#, false),
    ]) func aWaitingChatCountsUntilTheHubSaysItIsOver(status: Int, body: String, counts: Bool) async throws {
        let hub = Hub()
        hub.put("open", state: "idle"); hub.put("far", listed: false)
        let model = try await app(hub)
        let far = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: try #require(hub.chats["far"]).filter { $0.key != "listed" }))
        model.landSessionSummaries([far], group: "")
        await settle()
        func waiting() -> [String] { model.waitingRows([far], reading: model.cardSessionResolver()).map(\.sessionID) }
        #expect(waiting() == ["far"] && hub.infos == 0)
        (hub.exact, hub.info) = (.none, (status, body))
        let asked = hub.asked.count
        await hint("far", in: model)
        #expect(waiting() == (counts ? ["far"] : []), "\(status) \(body)")
        #expect(hub.asked.count == asked + 1 && hub.infos == 1)
        hub.exact = .row
        await hint("far", in: model)
        #expect(waiting() == ["far"] && hub.infos == 1) // there after all
    }

    // MARK: What calls for attention

    @Test func onlyACardTheUserSeesCallsForAttention() async throws {
        let hub = Hub(), buzzes = Buzzes()
        hub.put("open", state: "idle"); hub.put("hidden", hidden: true)
        let model = try await app(hub, buzzes: buzzes)
        var go: [CheckedContinuation<Void, Never>] = []
        hub.hold = { await withCheckedContinuation { go.append($0) } }
        for chat in ["hidden", "unlisted"] { model.receiveLiveInteraction(try card(chat)) }
        await settle()
        #expect(buzzes.count == 0 && model.watchSummary().interactions.isEmpty) // nobody knows yet
        #expect(model.watchSummary().chats?.hidden == [])
        hub.hold = nil
        go.forEach { $0.resume() }
        await settle()
        #expect(buzzes.count == 1 && model.watchSummary().interactions.map(\.id) == ["ix-unlisted"])

        model.receiveLiveInteraction(try card("open")) // its chat is listed
        #expect(buzzes.count == 2)
        model.receiveInteractionResolved("ix-hidden", assistant: nil, group: "")
        model.receiveLiveInteraction(try card("hidden", id: "ix-next")) // of a chat that is known by now
        model.receiveLiveInteraction(try card("blocked", blocked: true)) // Orca's
        await settle()
        #expect(buzzes.count == 2)
        hub.put("hidden", listed: false)
        await hint("hidden", in: model)
        #expect(shown(model).contains("ix-next") && buzzes.count == 2) // shown again, and no news
    }

    /// The hub fails: an ordinary card is not kept back for it.
    @Test func aCardWhoseChatCannotBeReadIsAnnounced() async throws {
        let hub = Hub(), buzzes = Buzzes()
        hub.exact = .fail
        let model = try await app(hub, buzzes: buzzes)
        model.receiveLiveInteraction(try card("unlisted"))
        await settle()
        #expect(buzzes.count == 1 && model.watchSummary().interactions.map(\.id) == ["ix-unlisted"])
    }
}
