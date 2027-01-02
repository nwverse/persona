import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The chats of an Orca bot (#50237): the questions its row lists and where each opens, the order of the Bots page, the
/// list the sheet shows, and starting a chat exactly once. Every id and word here is made up.
@MainActor struct BotChatsTests {
    private static let row = "bot_orca-1:endpoint"
    private static let path = "/api/v1/agents/sessions/bot_orca-1%3Aendpoint/chats"
    private static let bot = BotAddress(group: "", machine: "m1", bot: "b-1")!
    private static let target = BotChatTarget(row: BotRowID(rawValue: row), address: bot)
    private static let asked = BotChatRequests.Key(account: "phone", target: target)
    private static let other = BotChatTarget(row: BotRowID(rawValue: "bot_orca-2:endpoint"), address: BotAddress(group: "", machine: "m1", bot: "b-2")!)

    /// The server's own example (#50238).
    private static let waiting = """
    {"botId":"b-1","machineId":"m1","machineName":"Studio","sessionId":"home1","agent":"claude","status":"needs_you","needsYou":2,"openItems":2,
     "ask":"Choose a color?","chatsAvailable":true,"waiting":[{"id":"q1","sessionId":"side1","chatTitle":"Paint","ask":"Choose a color?"},
     {"id":"q2","sessionId":"old1","chatTitle":"Sketch","ask":"Proceed?","closed":true}]}
    """

    private static func json(_ bot: String?, id: String = row, title: String = "Helper", rank: Int64 = 100, unread: Int = 0) -> String {
        let carried = bot.map { #","bot":"# + $0 } ?? ""
        return #"{"id":"\#(id)","source":"s","sessionKey":"endpoint","provider":"\#(bot == nil ? "muse" : "bot")","title":"\#(title)","canSend":true,"#
            + #""unreadCount":\#(unread),"rankTimeMs":\#(rank)\#(carried)}"#
    }

    /// One more text field of an object, or none. Apart from the text around it: `test_apple_state_initial_values.py` never
    /// ends on a raw string inside another.
    private static func field(_ name: String, _ value: String?) -> String { value.map { #","\#(name)":"\#($0)""# } ?? "" }

    private func session(_ bot: String?, id: String = row, title: String = "Helper", rank: Int64 = 100, unread: Int = 0) throws -> PersonalAgentSession {
        try JSON.decoder.decode(PersonalAgentSession.self, from: Data(Self.json(bot, id: id, title: title, rank: rank, unread: unread).utf8))
    }

    private func folder() -> URL {
        FileManager.default.temporaryDirectory.appending(path: "bot-chats-" + UUID().uuidString, directoryHint: .isDirectory)
    }

    private func wait(_ condition: () async -> Bool) async throws {
        let deadline = ContinuousClock.now.advanced(by: .seconds(3))
        while await !condition(), ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(5)) }
        #expect(await condition())
    }

    // MARK: The questions on a bot's row

    @Test func everyQuestionOpensTheChatThatAsksIt() throws {
        let s = try session(Self.waiting)
        let bot = try #require(s.bot)
        #expect(bot.waits && bot.chatsAvailable && bot.botId == BotID(rawValue: "b-1") && bot.machineName == "Studio")
        #expect(bot.waiting.map(\.id.rawValue) == ["q1", "q2"], "as the server orders them")
        #expect(bot.waiting.map { s.chat(asking: $0, group: "work") } == [
            SessionKey(group: "work", machineID: "m1", sessionID: "side1"), SessionKey(group: "work", machineID: "m1", sessionID: "old1"),
        ])
        #expect(bot.waiting.map(\.closed) == [false, true])
        #expect(s.botChat(group: "work") == SessionKey(group: "work", machineID: "m1", sessionID: "home1"), "the row itself still opens Home")
        #expect(s.botChatTarget(group: "") == Self.target)
        #expect(bot.line(preview: "Done") == StateName.needsYou.text, "the questions stand under the row, not in its line too")
    }

    @Test func aQuestionPersonaCannotOpenNeverOpensHome() throws {
        let s = try session(#"{"botId":"b-1","machineId":"m1","sessionId":"home1","status":"needs_you","needsYou":1,"waiting":[{"id":"q","ask":"Which one?"},{"id":"r","sessionId":" ","terminalOnly":true}]}"#)
        let questions = try #require(s.bot?.waiting)
        #expect(questions.count == 2)
        for q in questions { #expect(s.chat(asking: q, group: "") == nil) }
        #expect(questions.map(\.terminalOnly) == [false, true])
    }

    /// The asking chat's own row says whether it is closed, and only that decides (#50238): the bot's row and the fold follow it.
    @Test func aClosedChatsQuestionIsAnsweredInTheHomeChatAndOnlyThatOne() throws {
        let row = try session(Self.waiting), side = SessionKey(machineID: "m1", sessionID: "side1")
        #expect(row.answers(askedIn: Self.old, status: .offline, group: "") == Self.home)
        for open in [SessionStatus.idle, .working, .blocked, .done, .unknown] {
            #expect(row.answers(askedIn: Self.old, status: open, group: "") == nil, "\(open), though the bot's row still says closed")
            #expect(row.answers(askedIn: side, status: open, group: "") == nil, "an open branch answers itself")
        }
        #expect(row.answers(askedIn: side, status: .offline, group: "") == Self.home, "closed, though the bot's row does not say so yet")
        #expect(row.answers(askedIn: Self.home, status: .offline, group: "") == nil)
        #expect(row.answers(askedIn: SessionKey(machineID: "m2", sessionID: "old1"), status: .offline, group: "") == nil, "another computer's, of the same ids")
        #expect(row.answers(askedIn: Self.old, status: .offline, group: "g2") == nil, "another hub's")
        #expect(try session(Self.waiting.replacingOccurrences(of: #""sessionId":"home1","#, with: "")).answers(askedIn: Self.old, status: .offline, group: "") == nil,
                "no list has the new Home Chat yet")
    }

    // MARK: What the page says of an answer, around a message written on it

    /// A message as the page has it from the moment it is sent (`sendNow`).
    private func written(_ state: PendingMessage.State = .sending, _ change: (inout PendingMessage) -> Void = { _ in }) -> PendingMessage {
        var m = PendingMessage(text: "One moment", images: [], state: state)
        m.dispatched = true
        change(&m)
        return m
    }

    private static let old = SessionKey(machineID: "m1", sessionID: "old1"), home = SessionKey(machineID: "m1", sessionID: "home1")

    /// The page of the closed chat, by rows that still say it is closed.
    private func question(_ pending: [PendingMessage] = [], held: Bool = false, after: UUID? = nil, status: SessionStatus = .offline,
                          chat: SessionKey = old, bot: String = waiting) throws -> BotAnswerPlace.Question? {
        BotAnswerPlace.Question(chat, status: status, row: try session(bot), group: "", pending: pending, held: held, after: after)
    }

    private static func chats(closed: Bool, home: String = "home1", bot: String = "b-1", machine: String = "m1") -> String {
        let state = closed ? #","closed":true"# : ""
        return #"{"machineId":"\#(machine)","botId":"\#(bot)","canCreate":true,"chats":[{"chatId":"h","sessionId":"\#(home)","home":true},{"chatId":"o","sessionId":"old1"\#(state)}]}"#
    }

    @Test func whereAnAnswerGoesIsSaidOnlyOnceTheComputerHasSaidSo() async throws {
        let hub = FakeHub(), place = BotAnswerPlace(), asked = try #require(try question())
        #expect(place.home(asked) == nil, "the rows alone are not enough")
        hub.on("GET", Self.path, json: Self.chats(closed: true))
        await place.ask(asked, api: hub.client)
        #expect(place.home(asked) == Self.home)
        hub.on("GET", Self.path, json: Self.chats(closed: false))
        await place.ask(asked, api: hub.client)
        #expect(place.home(asked) == nil && hub.sent("GET", Self.path).count == 2, "open: said once, and not asked again")
    }

    /// The rows go on saying closed for seconds. From the message's first frame until its outcome is known nothing is said, and
    /// what was heard before it does not come back after it.
    @Test func aMessageFromThePageTakesTheWordBackAtOnceAndForAsLongAsItsOutcomeIsOpen() async throws {
        let hub = FakeHub(), place = BotAnswerPlace(), before = try #require(try question())
        hub.on("GET", Self.path, json: Self.chats(closed: true))
        await place.ask(before, api: hub.client)
        #expect(place.home(before) == Self.home)
        let open: [PendingMessage] = [written(), written(.sent), written(.waiting), written(.waiting) { $0.dispatched = false },
                                      written(.failed) { $0.mayHaveArrived = true }, written(.failed)]
        for message in open { #expect(place.home(try question([message], after: message.id)) == nil, "\(message.state)") }
        #expect(place.home(try question([], held: true)) == nil, "the hub keeps it and sends it by itself")
        // It went in: its bubble is gone, the rows are as old as before.
        let sent = UUID(), after = try #require(try question(after: sent))
        #expect(place.home(after) == nil, "no frame shows the word from before it")
        hub.on("GET", Self.path, json: Self.chats(closed: false))
        await place.ask(after, api: hub.client)
        #expect(place.home(after) == nil)
        #expect(try question(after: sent, status: .working) == nil, "the rows have it")
    }

    /// A message that certainly never reached the chat left it closed, which the computer is asked again. Of two, one is enough.
    @Test func aRefusedMessageBringsTheWordBackOnceTheComputerRepeatsIt() async throws {
        let refused = written(.failed) { $0.refused = true }, never = written(.failed) { $0.dispatched = false }
        #expect(try question([refused, written(.failed) { $0.mayHaveArrived = true }]) == nil && question([refused, written()]) == nil)
        for list in [[refused], [never], [refused, never]] {
            let hub = FakeHub(), place = BotAnswerPlace(), again = try #require(try question(list, after: refused.id))
            #expect(place.home(again) == nil)
            hub.on("GET", Self.path, json: Self.chats(closed: true))
            await place.ask(again, api: hub.client)
            #expect(place.home(again) == Self.home)
        }
        #expect(try question([written()]) == nil, "sent again it is on its way again")
    }

    /// An answer that was asked for before the message, and comes after it, is about before.
    @Test func aLateAnswerFromBeforeTheMessageSaysNothing() async throws {
        let hub = FakeHub(), gate = AsyncStream<Void>.makeStream(), place = BotAnswerPlace(), before = try #require(try question())
        hub.onAsync("GET", Self.path) { _ in
            for await _ in gate.stream { break }
            return Data(Self.chats(closed: true).utf8)
        }
        let asking = Task { await place.ask(before, api: hub.client) }
        try await wait { !hub.sent("GET", Self.path).isEmpty }
        asking.cancel() // the page's task goes with its question
        await place.ask(nil, api: hub.client)
        gate.continuation.yield()
        await asking.value
        #expect(place.home(before) == nil)
        #expect(try place.home(question(after: UUID())) == nil)
    }

    @Test func aListThatDoesNotSayIsAskedAgainAndClaimsNothingMeanwhile() async throws {
        let hub = FakeHub(), place = BotAnswerPlace(), asked = try #require(try question())
        hub.on("GET", Self.path) { _ in throw APIError(status: 502, message: "away") }
        await place.ask(asked, api: hub.client, pause: .milliseconds(1))
        #expect(place.home(asked) == nil && hub.sent("GET", Self.path).count == 3)
        for odd in [Self.chats(closed: true, bot: "b-2"), Self.chats(closed: true, machine: "m2"), // the same bot elsewhere, by name or id
                    #"{"machineId":"m1","botId":"b-1","chats":[{"chatId":"o","sessionId":"old1","closed":true}]}"#] { // no Home Chat yet
            hub.on("GET", Self.path, json: odd)
            await place.ask(asked, api: hub.client, pause: .milliseconds(1))
            #expect(place.home(asked) == nil, "\(odd)")
        }
        hub.on("GET", Self.path, json: Self.chats(closed: true, home: "home2"))
        await place.ask(asked, api: hub.client, pause: .milliseconds(1))
        #expect(place.home(asked) == nil, "Home moved on again: the rows bring the new one")
    }

    @Test func otherChatsHaveNothingToAsk() throws {
        #expect(try question(status: .idle, chat: SessionKey(machineID: "m1", sessionID: "side1")) == nil, "an open branch answers itself")
        #expect(try question(chat: SessionKey(machineID: "m2", sessionID: "old1")) == nil, "another computer's bot, of the same name and ids")
        #expect(try question(bot: Self.waiting.replacingOccurrences(of: #""chatsAvailable":true,"#, with: "")) == nil, "a hub that lists no chats, or not yet")
        #expect(BotAnswerPlace.Question(Self.old, status: .offline, row: nil, group: "", pending: [], held: false, after: nil) == nil)
    }

    @Test func anOddQuestionNeverCostsTheOthers() throws {
        let s = try session(#"{"machineId":"m1","status":"needs_you","waiting":[7,{"ask":"no id"},{"id":"a","sessionId":3,"ask":["x"],"closed":"yes"},{"id":"a","sessionId":"twice"},{"id":"b","sessionId":"s","ask":"One\n  line"}]}"#)
        let questions = try #require(s.bot?.waiting)
        #expect(questions.map(\.id.rawValue) == ["a", "b"])
        #expect(questions[0].sessionId == nil && questions[0].ask == nil && !questions[0].closed)
        #expect(questions[1].ask == "One line")
        for odd in ["3", "{}", "null", #""q""#] {
            #expect(try session(#"{"machineId":"m1","status":"idle","waiting":\#(odd)}"#).bot?.waiting.isEmpty == true, "\(odd)")
        }
    }

    /// An older hub sends none of it: the row says and opens what it did.
    @Test func anOlderHubsRowIsAsItWas() throws {
        let s = try session(#"{"machineId":"m1","sessionId":"home1","status":"needs_you","needsYou":1,"ask":"Merge it?"}"#)
        let bot = try #require(s.bot)
        #expect(bot.waiting.isEmpty && !bot.chatsAvailable && bot.botId == nil)
        #expect(bot.line(preview: nil) == "Merge it?" && s.botChatTarget(group: "") == nil && s.botAddress(group: "") == nil)
        #expect(s.botChat(group: "") == SessionKey(machineID: "m1", sessionID: "home1"))
        #expect(try session(#"{"botId":"b-1","machineId":"m1","status":"idle"}"#).botChatTarget(group: "") == nil, "its chats are not listed")
    }

    @Test func aSavedRowReadsBack() throws {
        let s = try session(Self.waiting)
        #expect(try JSONDecoder().decode(PersonalAgentSession.self, from: JSONEncoder().encode(s)) == s)
    }

    @Test func onlyBotsThatShareANameSayTheirComputer() throws {
        func bot(_ machine: String, _ name: String?) -> String {
            #"{"botId":"b-1","machineId":"\#(machine)"\#(Self.field("machineName", name)),"status":"idle"}"#
        }
        let rows = [try session(bot("m1", "Studio"), id: "1", title: "Helper"), try session(bot("m2", "Laptop"), id: "2", title: "helper"),
                    try session(bot("m3", nil), id: "3", title: "Helper"), try session(bot("m1", "Studio"), id: "4", title: "Nightly"),
                    try session(nil, id: "5", title: "Nightly")]
        #expect(rows.botComputers() == ["1": "Studio", "2": "Laptop", "3": "m3"])
        #expect(Array(rows.prefix(1)).botComputers().isEmpty)
        #expect([rows[0], try session(bot("m1", "Studio"), id: "6", title: "Helper")].botComputers().isEmpty, "one computer tells nothing apart")
    }

    // MARK: Order, filter and count

    private func prefs(_ change: (inout PersonalAgentPrefs) -> Void = { _ in }) -> PersonalAgentPrefs {
        var p = PersonalAgentPrefs()
        change(&p)
        return p
    }

    @Test func botsThatWaitComeFirstThenPinsThenTheRest() throws {
        let asks = #"{"machineId":"m1","status":"needs_you","needsYou":1}"#, rests = #"{"machineId":"m1","status":"idle"}"#
        let list = [try session(rests, id: "new", rank: 900), try session(asks, id: "asks-old", rank: 100), try session(rests, id: "pin", rank: 50),
                    try session(asks, id: "asks-pin", rank: 10), try session(asks, id: "asks-b", rank: 200), try session(asks, id: "asks-a", rank: 200),
                    try session(nil, id: "plain", rank: 800, unread: 4)]
        let p = prefs { $0.pins = ["pin", "asks-pin"]; $0.view.group = "none" }
        let groups = PersonalAgentArrange.arrange(list, prefs: p)
        #expect(groups.map(\.id) == ["waiting", "pinned", "all"])
        #expect(groups.map { $0.sessions.map(\.id) } == [["asks-pin", "asks-a", "asks-b", "asks-old"], ["pin"], ["new", "plain"]])
        #expect(groups[0].label == StateName.needsYou.text)
    }

    /// Whatever the view, in whatever order the rows come: the same bots stand first in the same order, no row is lost or
    /// drawn twice, and the filter shows exactly the bots the count counts.
    @Test func theOrderHoldsForAnyArrivalAndView() throws {
        var random = SystemRandomNumberGenerator()
        let states = ["needs_you", "working", "paused", "idle", "unavailable", "on_holiday"]
        for _ in 0 ..< 60 {
            let list = try (0 ..< 12).map { i in
                let state = states.randomElement(using: &random)!
                return try session(i % 5 == 4 ? nil : #"{"machineId":"m1","status":"\#(state)","needsYou":\#(Int.random(in: 0 ... 2, using: &random))}"#,
                                   id: "r\(i)", rank: Int64.random(in: 1 ... 3, using: &random), unread: Int.random(in: 0 ... 1, using: &random))
            }
            for group in ["none", "provider", "date"] {
                for sort in ["updated", "unread", "name"] {
                    let p = prefs { $0.pins = ["r3", "r7"]; $0.view.group = group; $0.view.sort = sort; $0.sections = [.init(id: "w", name: "Work")]; $0.assign = ["r1": "w"] }
                    let first = PersonalAgentArrange.arrange(list, prefs: p), again = PersonalAgentArrange.arrange(list.shuffled(using: &random), prefs: p)
                    #expect(first.map(\.id) == again.map(\.id))
                    #expect(first.first { $0.id == "waiting" }?.sessions.map(\.id) == again.first { $0.id == "waiting" }?.sessions.map(\.id))
                    #expect(first.flatMap(\.sessions).map(\.id).sorted() == list.map(\.id).sorted(), "each row once")
                    let waits = Set(list.filter { $0.bot?.status == .needsYou }.map(\.id))
                    #expect(Set((first.first { $0.id == "waiting" }?.sessions ?? []).map(\.id)) == waits)
                    var filtered = p
                    filtered.view.show = AgentShow.needsYou.rawValue
                    #expect(Set(PersonalAgentArrange.arrange(list, prefs: filtered).flatMap(\.sessions).map(\.id)) == waits, "waiting is not unread")
                }
            }
        }
    }

    // MARK: The list of chats

    private static let list = """
    {"machineId":"m1","botId":"b-1","canCreate":true,"chats":[
      {"chatId":"c1","sessionId":"home1","title":"Home","home":true,"lastActiveMs":456},{"chatId":"c5","sessionId":"side2","title":"Newer","lastActiveMs":300},
      {"chatId":"c2","sessionId":"side1","title":"Paint","lastActiveMs":123},{"chatId":"c6","closed":true,"automatic":true,"lastActiveMs":9},
      {"chatId":"c3","sessionId":"run1","automatic":true},{"chatId":"c4","title":"Sketch","closed":true,"canOpen":true},{"chatId":"c7"}]}
    """

    private func decoded(_ json: String) throws -> BotChatList { try JSON.decoder.decode(BotChatList.self, from: Data(json.utf8)) }

    @Test func chatsStandInTheirOwnSectionsInTheHubsOrder() throws {
        let sections = try decoded(Self.list).checked(for: Self.target).sections
        #expect(sections.home.map(\.id.rawValue) == ["c1"])
        #expect(sections.other.map(\.id.rawValue) == ["c5", "c2", "c7"])
        #expect(sections.automatic.map(\.id.rawValue) == ["c3"])
        #expect(sections.closed.map(\.id.rawValue) == ["c6", "c4"], "a closed run is closed first")
        #expect(sections.other.map(\.way) == [.session(SessionID("side2")), .session(SessionID("side1")), .unlisted], "open, and in no list yet: neither opened nor given up")
        #expect(sections.closed.map(\.way) == [.unavailable, .open])
    }

    @Test func aListForAnotherBotOrComputerIsRefused() throws {
        for json in [#"{"machineId":"m2","botId":"b-1","chats":[]}"#, #"{"machineId":"m1","botId":"b-2","chats":[]}"#] {
            let list = try decoded(json)
            #expect(throws: BotChatError.self) { try list.checked(for: Self.target) }
        }
        let odd = try decoded(#"{"machineId":"m1","botId":"b-1","canCreate":"yes","chats":[3,{"title":"no id"},{"chatId":""},{"chatId":"a","home":1},{"chatId":"a"}]}"#)
        #expect(odd.chats.map(\.id.rawValue) == ["a"] && !odd.canCreate && !odd.chats[0].home)
    }

    @Test func aReceiptOpensOnlyWhatWasAskedFor() throws {
        func receipt(_ machine: String = "m1", _ bot: String = "b-1", _ chat: String = "c4", _ session: String = "old1") throws -> BotChatReceipt {
            try JSON.decoder.decode(BotChatReceipt.self, from: Data(#"{"machineId":"\#(machine)","botId":"\#(bot)","chatId":"\#(chat)","sessionId":"\#(session)"}"#.utf8))
        }
        let chat = BotChatID(rawValue: "c4")
        #expect(try receipt().destination(for: Self.target, opening: chat) == SessionKey(machineID: "m1", sessionID: "old1"))
        #expect(try receipt().destination(for: Self.target) == SessionKey(machineID: "m1", sessionID: "old1"))
        for wrong in [try receipt("m2"), try receipt("m1", "b-2"), try receipt("m1", "b-1", "c9"), try receipt("m1", "b-1", "c4", "")] {
            #expect(throws: BotChatError.self) { try wrong.destination(for: Self.target, opening: chat) }
        }
    }

    // MARK: One new chat per request

    /// What the hub would see: every id it was sent, and what it answers with.
    private actor Sends {
        private(set) var ids: [UUID] = []
        var answers: [Result<BotChatReceipt, any Error>]
        init(_ answers: [Result<BotChatReceipt, any Error>]) { self.answers = answers }
        func send(_ id: UUID) throws -> BotChatReceipt {
            ids.append(id)
            return try answers.removeFirst().get()
        }
    }

    private func made(_ session: String) throws -> Result<BotChatReceipt, any Error> {
        .success(try JSON.decoder.decode(BotChatReceipt.self, from: Data(#"{"machineId":"m1","botId":"b-1","chatId":"c-\#(session)","sessionId":"\#(session)"}"#.utf8)))
    }

    @Test func aLostAnswerIsAskedForAgainWithTheSameID() async throws {
        let folder = folder(), sends = Sends([.failure(URLError(.networkConnectionLost)), .failure(APIError(status: 502, message: "away")),
                                              .failure(APIError(status: 404, message: "unknown")), try made("new1"), try made("new2")])
        var requests = BotChatRequests(folder: folder)
        for _ in 0 ..< 2 {
            await #expect(throws: (any Error).self) { try await requests.start(Self.asked) { try await sends.send($0) } }
            #expect(await requests.outcome(Self.asked) == .unconfirmed)
        }
        #expect(await requests.outcome(.init(account: "phone", target: Self.other)) == nil, "another bot has nothing to finish")
        // The app was closed meanwhile; and a refusal now says nothing about the first two tries.
        requests = BotChatRequests(folder: folder)
        #expect(await requests.outcome(Self.asked) == .unconfirmed)
        await #expect(throws: (any Error).self) { try await requests.start(Self.asked) { try await sends.send($0) } }
        #expect(await requests.outcome(Self.asked) == .unconfirmed)
        #expect(try await requests.start(Self.asked) { try await sends.send($0) } == SessionKey(machineID: "m1", sessionID: "new1"))
        #expect(await requests.outcome(Self.asked) == nil)
        // Confirmed: Orca starts another chat for an id once that chat has a message, so the next one gets its own.
        #expect(try await requests.start(Self.asked) { try await sends.send($0) } == SessionKey(machineID: "m1", sessionID: "new2"))
        let ids = await sends.ids
        #expect(Set(ids.prefix(4)).count == 1 && ids.count == 5 && ids[4] != ids[0])
        #expect(await BotChatRequests(folder: folder).outcome(Self.asked) == nil)
    }

    /// No answer in time, a dropped connection and every 5xx are one thing: not known yet. The hub may still be starting the
    /// chat, so the same id asks again, also after a restart, and only its answer ends the request.
    @Test func everyAnswerThatDoesNotSayKeepsTheID() async throws {
        let unsure: [any Error] = [URLError(.timedOut), URLError(.networkConnectionLost), URLError(.notConnectedToInternet), CancellationError(),
                                   APIError(status: 502, message: "no", fields: ["code": "bot_chat_unavailable"])]
            + [500, 502, 503, 504].map { APIError(status: $0, message: "no") }
        for error in unsure {
            let folder = folder(), sends = Sends([.failure(error), .failure(error), try made("one")])
            for _ in 0 ..< 2 {
                let requests = BotChatRequests(folder: folder)
                await #expect(throws: (any Error).self, "\(error)") { try await requests.start(Self.asked) { try await sends.send($0) } }
                #expect(await requests.outcome(Self.asked) == .unconfirmed, "\(error)")
            }
            let requests = BotChatRequests(folder: folder)
            #expect(try await requests.start(Self.asked) { try await sends.send($0) }.sessionID == "one", "\(error)")
            let ids = await sends.ids
            #expect(ids.count == 3 && Set(ids).count == 1, "\(error)")
            #expect(await requests.outcome(Self.asked) == nil, "\(error)")
        }
    }

    /// The same app paired again, or with another hub, lists the same bot: the request before is not that account's to send,
    /// where its id would start a second chat, and waits for the account that made it.
    @Test func aRequestIsOnlyEverSentByTheAccountThatMadeIt() async throws {
        let folder = folder(), sends = Sends([.failure(URLError(.timedOut)), try made("theirs"), try made("mine")])
        let requests = BotChatRequests(folder: folder), another = BotChatRequests.Key(account: "paired again", target: Self.target)
        await #expect(throws: (any Error).self) { try await requests.start(Self.asked) { try await sends.send($0) } }
        #expect(await requests.outcome(another) == nil)
        #expect(try await requests.start(another) { try await sends.send($0) }.sessionID == "theirs")
        let later = BotChatRequests(folder: folder)
        #expect(await later.outcome(Self.asked) == .unconfirmed)
        #expect(try await later.start(Self.asked) { try await sends.send($0) }.sessionID == "mine")
        let ids = await sends.ids
        #expect(ids[0] == ids[2] && ids[1] != ids[0])
    }

    /// Once a try has an unknown outcome, a refusal of a later one is about now, not about that try.
    @Test func aRefusalAfterAnUnknownOutcomeKeepsTheID() async throws {
        for status in [400, 401, 403, 404] {
            let sends = Sends([.failure(URLError(.networkConnectionLost)), .failure(APIError(status: status, message: "no")), try made("one")])
            let requests = BotChatRequests(folder: folder())
            for _ in 0 ..< 2 {
                await #expect(throws: (any Error).self) { try await requests.start(Self.asked) { try await sends.send($0) } }
                #expect(await requests.outcome(Self.asked) == .unconfirmed, "\(status)")
            }
            #expect(try await requests.start(Self.asked) { try await sends.send($0) }.sessionID == "one")
            #expect(Set(await sends.ids).count == 1, "\(status)")
        }
    }

    private static func refusal(_ status: Int, _ code: String) -> Result<BotChatReceipt, any Error> {
        .failure(APIError(status: status, message: "no", fields: ["code": code]))
    }

    /// The hub made the request once and cannot say which chat it became. The same id would only hear that again, and a new
    /// one could make a second chat, so nothing is sent until the user, with the chats in sight, asks for another.
    @Test func anUnresolvedRequestIsNeverSentAgainByItself() async throws {
        let folder = folder(), sends = Sends([Self.refusal(409, "bot_chat_unresolved"), try made("other")])
        var requests = BotChatRequests(folder: folder)
        await #expect(throws: BotChatError.unresolved) { try await requests.start(Self.asked) { try await sends.send($0) } }
        requests = BotChatRequests(folder: folder)
        #expect(await requests.outcome(Self.asked) == .unresolved, "after a restart too")
        for _ in 0 ..< 2 { await #expect(throws: BotChatError.unresolved) { try await requests.start(Self.asked) { try await sends.send($0) } } }
        #expect(await sends.ids.count == 1)
        #expect(try await requests.start(Self.asked, another: true) { try await sends.send($0) }.sessionID == "other")
        #expect(Set(await sends.ids).count == 2)
        #expect(await requests.outcome(Self.asked) == nil)
    }

    /// `another` is the answer to an unresolved request only: one that has no answer yet keeps its id whatever is asked.
    @Test func startingAnotherNeverDropsAnUnconfirmedRequest() async throws {
        let sends = Sends([.failure(URLError(.timedOut)), try made("s")]), requests = BotChatRequests(folder: folder())
        await #expect(throws: (any Error).self) { try await requests.start(Self.asked) { try await sends.send($0) } }
        _ = try await requests.start(Self.asked, another: true) { try await sends.send($0) }
        #expect(Set(await sends.ids).count == 1)
    }

    @Test func anIDTheHubKnowsForAnotherBotIsGivenUp() async throws {
        let sends = Sends([Self.refusal(409, "bot_chat_conflict"), try made("s")]), requests = BotChatRequests(folder: folder())
        await #expect(throws: (any Error).self) { try await requests.start(Self.asked) { try await sends.send($0) } }
        #expect(await requests.outcome(Self.asked) == nil)
        _ = try await requests.start(Self.asked) { try await sends.send($0) }
        #expect(Set(await sends.ids).count == 2)
    }

    @Test func aRefusedFirstTryLeavesNothingToFinish() async throws {
        for status in [400, 403, 404] {
            let sends = Sends([.failure(APIError(status: status, message: "no")), try made("s")]), requests = BotChatRequests(folder: folder())
            await #expect(throws: (any Error).self) { try await requests.start(Self.asked) { try await sends.send($0) } }
            #expect(await requests.outcome(Self.asked) == nil, "\(status)")
            _ = try await requests.start(Self.asked) { try await sends.send($0) }
            #expect(Set(await sends.ids).count == 2)
        }
        let conflict = Sends([.failure(APIError(status: 409, message: "unresolved"))]), requests = BotChatRequests(folder: folder())
        await #expect(throws: (any Error).self) { try await requests.start(Self.asked) { try await conflict.send($0) } }
        #expect(await requests.outcome(Self.asked) == .unconfirmed, "a conflict that says no more may have a chat behind it")
    }

    @Test func anAnswerAboutAnotherBotIsNotOpenedAndStaysToFinish() async throws {
        let wrong = try JSON.decoder.decode(BotChatReceipt.self, from: Data(#"{"machineId":"m1","botId":"b-2","chatId":"c","sessionId":"s"}"#.utf8))
        let sends = Sends([.success(wrong), try made("mine")]), requests = BotChatRequests(folder: folder())
        await #expect(throws: BotChatError.self) { try await requests.start(Self.asked) { try await sends.send($0) } }
        #expect(try await requests.start(Self.asked) { try await sends.send($0) }.sessionID == "mine")
        #expect(Set(await sends.ids).count == 1)
    }

    @Test func twoTapsAtOnceSendOne() async throws {
        let gate = AsyncStream<Void>.makeStream(), sends = Sends([try made("one")]), requests = BotChatRequests(folder: folder())
        let first = Task {
            try await requests.start(Self.asked) { id in
                for await _ in gate.stream { break }
                return try await sends.send(id)
            }
        }
        try await wait { do { _ = try await requests.start(Self.asked) { _ in throw CancellationError() }; return false } catch { return error is BotChatError } }
        gate.continuation.yield()
        #expect(try await first.value.sessionID == "one")
        #expect(await sends.ids.count == 1)
    }

    // MARK: The sheet

    @Test func theSheetStartsAndRetriesWithOneID() async throws {
        let hub = FakeHub(), model = BotChatsModel(requests: BotChatRequests(folder: folder()))
        hub.on("GET", Self.path, json: Self.list)
        #expect(await model.start(api: hub.client) == nil, "never before the hub said it may")
        await model.load(Self.target, account: "phone", api: hub.client)
        #expect(model.canStart && model.earlier == nil && model.sections?.other.count == 3 && model.hasUnlisted)

        hub.on("POST", Self.path) { _ in throw URLError(.networkConnectionLost) }
        #expect(await model.start(api: hub.client) == nil)
        #expect(model.earlier == .unconfirmed && model.workFailure != nil && model.work == nil)
        await model.load(Self.target, account: "phone", api: hub.client)
        #expect(model.earlier == .unconfirmed, "reading the list again keeps it")

        hub.on("POST", Self.path, json: #"{"machineId":"m1","botId":"b-1","chatId":"c9","sessionId":"new1"}"#)
        #expect(await model.start(api: hub.client) == SessionKey(machineID: "m1", sessionID: "new1"))
        #expect(model.earlier == nil && model.workFailure == nil)
        let bodies = try hub.sent("POST", Self.path).map { try JSONDecoder().decode([String: String].self, from: #require($0.body)) }
        #expect(bodies.count == 2 && bodies[0] == bodies[1])
        #expect(bodies[0]["machineId"] == "m1" && bodies[0]["botId"] == "b-1" && Set(bodies[0].keys) == ["machineId", "botId", "clientId"])
        #expect(bodies[0]["clientId"].map { $0 == $0.lowercased() && UUID(uuidString: $0) != nil } == true)
    }

    /// The first answer that cannot tell reads the list again and says so; the next tap, on a button that now says it starts
    /// another, is the user's own.
    @Test func anUnresolvedStartReadsTheListAndLetsTheUserChoose() async throws {
        let hub = FakeHub(), model = BotChatsModel(requests: BotChatRequests(folder: folder()))
        hub.on("GET", Self.path, json: Self.list)
        await model.load(Self.target, account: "phone", api: hub.client)
        hub.on("POST", Self.path) { _ in throw APIError(status: 409, message: "unresolved", fields: ["code": "bot_chat_unresolved"]) }
        #expect(await model.start(api: hub.client) == nil)
        #expect(model.earlier == .unresolved && model.workFailure == BotChatError.unresolved.localizedDescription)
        #expect(hub.sent("GET", Self.path).count == 2 && hub.sent("POST", Self.path).count == 1)
        hub.on("POST", Self.path, json: #"{"machineId":"m1","botId":"b-1","chatId":"c9","sessionId":"new1"}"#)
        #expect(await model.start(api: hub.client) == SessionKey(machineID: "m1", sessionID: "new1"))
        let ids = try hub.sent("POST", Self.path).map { try JSONDecoder().decode([String: String].self, from: #require($0.body))["clientId"] }
        #expect(Set(ids).count == 2 && model.earlier == nil)
    }

    /// The bot's computer went away after a lost answer: its row and its list are gone, but the hub knows the request, so it
    /// can be tried again at once. Nothing new may be asked for, and nobody but the user sends it.
    @Test func anUnconfirmedStartCanBeFinishedWhileTheComputerIsAway() async throws {
        let hub = FakeHub(), model = BotChatsModel(requests: BotChatRequests(folder: folder()))
        hub.on("GET", Self.path, json: Self.list)
        await model.load(Self.target, account: "phone", api: hub.client)
        hub.on("POST", Self.path) { _ in throw URLError(.networkConnectionLost) }
        #expect(await model.start(api: hub.client) == nil)
        let away = APIError(status: 404, message: "agents: unknown source \"bot_orca-1\"", fields: ["code": "not_found"])
        hub.on("GET", Self.path) { _ in throw away }
        hub.on("POST", Self.path) { _ in throw away }
        await model.load(Self.target, account: "phone", api: hub.client)
        #expect(model.canStart && model.earlier == .unconfirmed && model.sections != nil && hub.sent("POST", Self.path).count == 1)
        #expect(await model.start(api: hub.client) == nil)
        #expect(model.canStart && model.earlier == .unconfirmed, "refused now: still not known what the first try made")
        hub.on("POST", Self.path, json: #"{"machineId":"m1","botId":"b-1","chatId":"c9","sessionId":"new1"}"#)
        #expect(await model.start(api: hub.client) == SessionKey(machineID: "m1", sessionID: "new1"))
        #expect(!model.canStart && model.earlier == nil, "settled: a new one waits for the list")
        let ids = try hub.sent("POST", Self.path).map { try JSONDecoder().decode([String: String].self, from: #require($0.body))["clientId"] }
        #expect(ids.count == 3 && Set(ids).count == 1)
    }

    @Test func theSheetOfAnotherAccountKnowsNothingOfTheRequest() async throws {
        let hub = FakeHub(), model = BotChatsModel(requests: BotChatRequests(folder: folder()))
        hub.on("GET", Self.path, json: Self.list)
        await model.load(Self.target, account: "phone", api: hub.client)
        hub.on("POST", Self.path) { _ in throw URLError(.timedOut) }
        #expect(await model.start(api: hub.client) == nil)
        #expect(model.earlier == .unconfirmed)
        await model.load(Self.target, account: "paired again", api: hub.client)
        #expect(model.earlier == nil && model.workFailure == nil && model.canStart)
        await model.load(Self.target, account: "phone", api: hub.client)
        #expect(model.earlier == .unconfirmed)
    }

    /// The hub's words for these are a developer's; the sheet says them in the user's.
    @Test func aRefusalIsSaidInPlainWords() async throws {
        let hub = FakeHub(), model = BotChatsModel(requests: BotChatRequests(folder: folder()))
        hub.on("GET", Self.path, json: Self.list)
        await model.load(Self.target, account: "phone", api: hub.client)
        let words = "agents: the bot's computer did not do it; try again with the same clientId"
        for (status, code) in [(502, "bot_chat_unavailable"), (404, "bot_chat_unsupported"), (409, "bot_chat_conflict"), (404, "not_found"),
                               (401, "invalid_token"), (403, "forbidden"), (400, "bad_request"), (500, "internal")] {
            hub.on("POST", Self.path) { _ in throw APIError(status: status, message: words, fields: ["code": code]) }
            #expect(await model.start(api: hub.client) == nil)
            let said = try #require(model.workFailure)
            #expect(!said.isEmpty && !said.contains("clientId") && !said.contains("agents:"), "\(code)")
        }
        hub.on("GET", Self.path) { _ in throw APIError(status: 502, message: words, fields: ["code": "bot_chat_unavailable"]) }
        await model.load(Self.target, account: "phone", api: hub.client)
        #expect(model.failure == BotChatError.words(APIError(status: 502, message: words, fields: ["code": "bot_chat_unavailable"])))
        #expect(BotChatError.words(BotChatError.mismatch) == BotChatError.mismatch.localizedDescription)
    }

    @Test func aListThatCannotBeReadAgainStaysButAllowsNothing() async throws {
        let hub = FakeHub(), model = BotChatsModel(requests: BotChatRequests(folder: folder()))
        hub.on("GET", Self.path, json: Self.list)
        await model.load(Self.target, account: "phone", api: hub.client)
        hub.on("GET", Self.path) { _ in throw APIError(status: 502, message: "away") }
        await model.load(Self.target, account: "phone", api: hub.client)
        #expect(model.failure != nil && model.sections?.home.count == 1 && !model.canStart)
        #expect(await model.start(api: hub.client) == nil)
        #expect(hub.sent("POST", Self.path).isEmpty)
        hub.on("GET", Self.path, json: Self.list.replacingOccurrences(of: #""canCreate":true,"#, with: ""))
        await model.load(Self.target, account: "phone", api: hub.client)
        #expect(model.failure == nil && !model.canStart, "read-only: chats to switch to, none to start")
    }

    /// The sheet moved on to another bot while the first one's answer was on its way.
    @Test func aLateAnswerForTheBotBeforeIsDropped() async throws {
        let hub = FakeHub(), gate = AsyncStream<Void>.makeStream(), model = BotChatsModel(requests: BotChatRequests(folder: folder()))
        hub.onAsync("GET", Self.path) { _ in
            for await _ in gate.stream { break }
            return Data(Self.list.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions/bot_orca-2%3Aendpoint/chats",
               json: #"{"machineId":"m1","botId":"b-2","chats":[{"chatId":"x","sessionId":"x1","title":"Mine"}]}"#)
        let slow = Task { await model.load(Self.target, account: "phone", api: hub.client) }
        try await wait { !hub.sent("GET", Self.path).isEmpty }
        await model.load(Self.other, account: "phone", api: hub.client)
        #expect(model.sections?.other.map(\.title) == ["Mine"] && !model.canStart)
        gate.continuation.yield()
        await slow.value
        #expect(model.target == Self.other && model.sections?.other.map(\.title) == ["Mine"] && !model.canStart && !model.loading)
    }

    @Test func aClosedChatIsOpenedByTheHubAndOnlyThatOne() async throws {
        let hub = FakeHub(), model = BotChatsModel(requests: BotChatRequests(folder: folder()))
        hub.on("GET", Self.path, json: Self.list)
        await model.load(Self.target, account: "phone", api: hub.client)
        let sections = try #require(model.sections)
        let closed = try #require(sections.closed.last), unavailable = try #require(sections.other.last)
        hub.on("POST", Self.path + "/open", json: #"{"machineId":"m1","botId":"b-1","chatId":"c4","sessionId":"old1"}"#)
        #expect(await model.open(closed, api: hub.client) == SessionKey(machineID: "m1", sessionID: "old1"))
        let body = try JSONDecoder().decode([String: String].self, from: #require(hub.sent("POST", Self.path + "/open").first?.body))
        #expect(body == ["machineId": "m1", "botId": "b-1", "chatId": "c4"])
        hub.on("POST", Self.path + "/open", json: #"{"machineId":"m1","botId":"b-1","chatId":"c5","sessionId":"side2"}"#)
        #expect(await model.open(closed, api: hub.client) == nil)
        #expect(model.workFailure == BotChatError.mismatch.localizedDescription)
        #expect(await model.open(unavailable, api: hub.client) == nil)
        #expect(await model.open(try #require(sections.home.first), api: hub.client) == SessionKey(machineID: "m1", sessionID: "home1"))
        #expect(hub.sent("POST", Self.path + "/open").count == 2, "a chat with a session needs no request")
    }

    // MARK: A title kept back from a question

    /// The hub can keep a chat's title from its question while the chat has one, and give it back (#50636). The Bots page says
    /// what each answer says, whichever way it comes: a change, a list read anew, or the next page of an older list. The same
    /// ids on another computer keep theirs, the counts and the order stay, and a tap opens the chat that asks.
    @Test func aQuestionSaysTheTitleItHasNowAndNoEarlierOne() async throws {
        let hub = FakeHub(), list = PersonalAgentListModel(), twin = "bot_orca-9:endpoint", late = "bot_orca-5:endpoint"
        let key = SessionKey(machineID: "m1", sessionID: "side1")
        // The chat's own row has the title throughout.
        let row = try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"m1","session_id":"side1","title":"Paint","cwd":"/tmp/b","status":"idle","bot":{"id":"b-1","name":"Helper"}}"#.utf8))
        func asks(_ title: String?, machine: String = "m1") -> String {
            #"{"botId":"b-1","machineId":"\#(machine)","sessionId":"home1","status":"needs_you","needsYou":1,"ask":"Go on?","waiting":[{"id":"q1","sessionId":"side1","ask":"Go on?"\#(Self.field("chatTitle", title))}]}"#
        }
        func page(_ rows: [String], revision: Int, more: Bool = false) -> Data {
            Data(#"{"sessions":[\#(rows.joined(separator: ","))],"remove":[],"has_more":\#(more),"next_cursor":"next","revision":"\#(revision)","total":3,"counts":{"total":3,"machine":{},"project":{},"group":{},"state":{"needs_you":3},"revision":"\#(revision)"}}"#.utf8)
        }
        var full = page([Self.json(asks("Paint")), Self.json(asks("Paint", machine: "m2"), id: twin)], revision: 1, more: true), change = full
        hub.on("GET", "/api/v1/agents/sessions") { request in
            // The rest of the first list, frozen as it was then.
            if request.query["cursor"] != nil { return page([Self.json(asks("Paint"), id: late, rank: 1)], revision: 1) }
            return request.query["since"] == nil ? full : change
        }
        func says(_ id: String = Self.row) throws -> String {
            let s = try #require(list.page?.rows.first { $0.id == id }), question = try #require(s.bot?.waiting.first)
            #expect(s.chat(asking: question, group: "") == SessionKey(machineID: id == twin ? "m2" : "m1", sessionID: "side1") && question.ask == "Go on?")
            #expect(s.place(of: question, row: nil) == s.place(of: question, row: id == twin ? nil : row), "with or without its session: the row adds nothing")
            return s.place(of: question, row: row)
        }
        await list.load(hub.client, query: SessionListQuery(provider: "bot"), prefs: PersonalAgentPrefsStore(defaults: try #require(UserDefaults(suiteName: "bot-titles-" + UUID().uuidString))))
        #expect(try says() == "在「Paint」中提问" && says(twin) == "在「Paint」中提问" && row.key == key)

        for kept in [nil, "", "  "] as [String?] {
            change = page([Self.json(asks(kept)), Self.json(asks(kept), id: late, rank: 1)], revision: 2)
            await list.page?.synchronize()
            #expect(try says() == "在「另一个聊天」中提问" && says(twin) == "在「Paint」中提问", "a change")
            change = page([Self.json(asks("Paint"))], revision: 3)
            await list.page?.synchronize()
            #expect(try says() == "在「Paint」中提问", "given back")
        }
        change = page([Self.json(asks(nil))], revision: 4)
        await list.page?.synchronize()
        await list.page?.next()
        #expect(try says() == "在「另一个聊天」中提问" && says(late) == "在「另一个聊天」中提问", "nor by an older page of the list")
        #expect(list.page?.rows.map(\.id) == [Self.row, twin, late] && list.page?.counts?.state["needs_you"] == 3)
        #expect(PersonalAgentArrange.arrange(list.page?.rows ?? [], prefs: PersonalAgentPrefs()).first?.sessions.count == 3)

        full = page([Self.json(asks(nil)), Self.json(asks("Paint", machine: "m2"), id: twin)], revision: 5)
        await list.page?.reload()
        #expect(try says() == "在「另一个聊天」中提问" && says(twin) == "在「Paint」中提问", "a list read anew")
    }

    /// The personal list's hub, made up: the rows of each answer, and what becomes of the counts read after them.
    @MainActor private final class TitleHub {
        let hub = FakeHub(), list = PersonalAgentListModel()
        var first: [String], changes: [[String]] = [], rest: [String] = []
        var remove: [String] = [], revision = 1, more = false
        var counts: () async throws -> Void = {}, change: () throws -> Void = {}, later: () throws -> Void = {}

        init(_ first: [String]) {
            self.first = first
            hub.onAsync("GET", "/api/v1/agents/sessions") { [weak self] request in
                guard let self else { throw CancellationError() }
                return try await answer(request)
            }
        }

        private func answer(_ request: LocalRequest) async throws -> Data {
            if request.query["counts"] != nil {
                try await counts()
                return Data(#"{"total":9,"machine":{},"project":{},"group":{},"state":{"needs_you":\#(revision)},"revision":"\#(revision)"}"#.utf8)
            }
            guard request.query["since"] != nil else {
                guard request.query["cursor"] == nil else { try later(); return page(rest, revision: 1, more: false) }
                return page(first, revision: revision, more: more)
            }
            try change()
            let part = request.query["cursor"].flatMap(Int.init) ?? 0
            if part > 0 { try later() }
            return page(changes[part], revision: revision, more: part + 1 < changes.count, next: "\(part + 1)", remove: remove)
        }

        private func page(_ rows: [String], revision: Int, more: Bool, next: String = "next", remove: [String] = []) -> Data {
            let gone = remove.map { "\"" + $0 + "\"" }.joined(separator: ",")
            return Data(#"{"sessions":[\#(rows.joined(separator: ","))],"remove":[\#(gone)],"has_more":\#(more),"next_cursor":"\#(next)","revision":"\#(revision)","total":9}"#.utf8)
        }

        func load(_ query: SessionListQuery = SessionListQuery(provider: "bot"), as api: APIClient? = nil) async throws {
            let prefs = PersonalAgentPrefsStore(defaults: try #require(UserDefaults(suiteName: "bot-titles-" + UUID().uuidString)))
            await list.load(api ?? hub.client, query: query, prefs: prefs)
        }

        var rows: [PersonalAgentSession] { list.page?.rows ?? [] }
        func titles(_ id: String = BotChatsTests.row) -> [String?] { rows.first { $0.id == id }?.bot?.waiting.map(\.chatTitle) ?? [] }
    }

    private static func asks(_ titles: [String?], machine: String = "m1", id: String = row, rank: Int64 = 100, unread: Int = 0, ask: String = "Go on?") -> String {
        let waiting = titles.enumerated().map { n, title in #"{"id":"q\#(n)","sessionId":"side\#(n)","ask":"\#(ask)"\#(field("chatTitle", title))}"# }
        return json(#"{"botId":"b-1","machineId":"\#(machine)","sessionId":"home1","status":"needs_you","needsYou":\#(titles.count),"waiting":[\#(waiting.joined(separator: ","))]}"#, id: id, rank: rank, unread: unread)
    }

    /// A change waits for its counts, and is dropped when they fail. A title it takes back does not wait (#50636): gone at
    /// once, and still gone after the failure. Nothing else of the change shows before all of it has come.
    @Test(arguments: [URLError(.timedOut), APIError(status: 502, message: "away")] as [any Error]) func aTitleTakenBackIsGoneThoughTheCountsFail(_ failure: any Error) async throws {
        let twin = "bot_orca-9:endpoint", gone = "bot_orca-3:endpoint"
        let own = TitleHub([Self.asks(["Paint", "Wood"]), Self.asks(["Paint"], machine: "m2", id: twin), Self.asks(["Stone"], id: gone, rank: 50)])
        try await own.load()
        let before = own.rows
        #expect(own.titles() == ["Paint", "Wood"] && own.list.page?.counts?.state["needs_you"] == 1)
        own.revision = 2
        own.changes = [[Self.asks([nil, "Oak"], rank: 900, unread: 4, ask: "Changed?")]]
        own.remove = [gone]
        var asked = 0, during: [String?] = []
        own.counts = { asked += 1; during = own.titles(); throw failure }
        await own.list.page?.synchronize()
        #expect(asked == 1 && during == [nil, "Wood"], "before the counts are asked for")
        #expect(own.titles() == [nil, "Wood"] && own.titles(twin) == ["Paint"] && own.titles(gone) == ["Stone"])
        #expect(own.rows[0].bot?.waiting.map(\.ask) == ["Go on?", "Go on?"] && own.rows[0].rankTimeMs == 100 && own.rows[0].unreadCount == 0)
        var expected = before
        expected[0] = before[0].withoutWhatIsGone(from: try JSON.decoder.decode(PersonalAgentSession.self, from: Data(own.changes[0][0].utf8)))
        #expect(own.rows == expected && own.rows != before, "the order, the words, the unread and the other rows wait for the whole change")
        #expect(own.list.page?.revision == "1" && own.list.page?.error != nil && own.list.page?.counts?.state["needs_you"] == 1 && own.list.page?.total == 9)
        #expect(own.rows[0].chat(asking: try #require(own.rows[0].bot?.waiting.first), group: "") == SessionKey(machineID: "m1", sessionID: "side0"), "a tap opens the chat that asks")

        // Asked for again from where it was, it comes whole, and with it a title that is given back.
        own.counts = {}
        await own.list.page?.synchronize()
        #expect(own.titles() == [nil, "Oak"] && own.rows.map(\.id) == [Self.row, twin] && own.rows[0].unreadCount == 4 && own.list.page?.error == nil)
        own.revision = 3
        own.changes = [[Self.asks(["Paint", "Oak"])]]
        own.remove = []
        await own.list.page?.synchronize()
        #expect(own.titles() == ["Paint", "Oak"] && own.list.page?.revision == "3")
        #expect(own.hub.sent("GET", "/api/v1/agents/sessions").compactMap { $0.query["since"] } == ["1", "1", "2"])
    }

    /// A change that only takes a title back has changed the row before it is committed (#50861 lands a delta by the rows it
    /// changed): it is still committed, its counts and checkpoint count, and one after it that says nothing touches no row.
    @Test func aTakenBackTitleIsCommittedLikeAnyOtherChange() async throws {
        let twin = "bot_orca-9:endpoint", own = TitleHub([Self.asks(["Paint"]), Self.asks(["Wood"], id: twin)])
        try await own.load()
        var told: [[String]] = [], published = 0
        let list = try #require(own.list.page), tell = list.changed, publish = list.published
        list.changed = { rows in
            told.append(rows.flatMap { $0.bot?.waiting.compactMap(\.chatTitle) ?? [] })
            tell?(rows)
        }
        list.published = {
            published += 1
            publish?()
        }
        own.revision = 2
        own.changes = [[Self.asks([nil])]]
        await list.synchronize()
        #expect(told == [["Wood"]] && published == 1, "told once, without the title")
        #expect(own.titles() == [nil] && own.titles(twin) == ["Wood"] && list.revision == "2" && list.counts?.state["needs_you"] == 2 && list.error == nil)
        let stamp = list.rowsStamp
        own.revision = 3
        own.changes = [[]]
        await list.synchronize()
        #expect(list.rowsStamp == stamp && told.count == 1 && published == 2 && list.revision == "3")
        own.revision = 4
        own.changes = [[Self.asks(["Paint"])]]
        await list.synchronize()
        #expect(own.titles() == ["Paint"] && told.count == 2 && list.rowsStamp != stamp, "given back")
    }

    /// Only an answer with this bot in it takes something back: none at all, one without a readable bot, and another
    /// computer's leave the row. A question it no longer lists is over, or listed under another id for having nothing left to
    /// say. Of a change in parts, what has come counts although a later part fails.
    @Test func onlyAnAnswerThatListsTheChatWithoutATitleTakesItBack() async throws {
        let own = TitleHub([Self.asks(["Paint", "Wood"])])
        try await own.load()
        own.change = { throw URLError(.networkConnectionLost) }
        await own.list.page?.synchronize()
        #expect(own.titles() == ["Paint", "Wood"] && own.list.page?.error != nil, "nothing came")
        own.change = {}
        own.counts = { throw URLError(.timedOut) }
        for (other, why) in [(Self.json(nil), "no bot"), (Self.asks([nil, nil], id: "bot_orca-9:endpoint"), "another computer's"), (Self.asks(["Paint", "Oak"]), "named")] {
            own.changes = [[other]]
            await own.list.page?.synchronize()
            #expect(own.titles() == ["Paint", "Wood"], "\(why)")
        }
        own.changes = [[Self.asks(["Paint", nil])], [Self.asks([nil, nil])]]
        own.counts = {}
        own.later = { throw URLError(.timedOut) }
        await own.list.page?.synchronize()
        #expect(own.titles() == ["Paint", nil] && own.list.page?.revision == "1", "the first part came")
        for over in [Self.asks([]), Self.json(#"{"botId":"b-1","machineId":"m1","status":"idle"}"#), Self.json(#"{"botId":"b-1","machineId":"m1","status":"needs_you","waiting":[{"id":"again","sessionId":"side0","ask":"Now?"}]}"#)] {
            let own = TitleHub([Self.asks(["Paint", "Wood"])])
            try await own.load()
            own.changes = [[over]]
            own.counts = { throw URLError(.timedOut) }
            await own.list.page?.synchronize()
            #expect(own.titles().isEmpty && own.rows.map(\.id) == [Self.row], "nothing of theirs, and nothing new either")
        }
    }

    /// The rest of an older list, a list read anew and cut short, and another account's list bring no title back,
    /// and take none from one another.
    @Test func aTitleTakenBackStaysGoneInOlderPagesAndIsItsAccountsOwn() async throws {
        let late = "bot_orca-5:endpoint"
        let own = TitleHub([Self.asks(["Paint"])])
        own.more = true
        own.rest = [Self.asks(["Paint", "Wood"], id: late, rank: 1)] // as it was when the list was first read
        try await own.load()
        own.revision = 2
        own.changes = [[Self.asks([nil]), Self.asks([nil, "Wood"], id: late, rank: 1)]]
        own.counts = { throw URLError(.timedOut) }
        await own.list.page?.synchronize()
        await own.list.page?.next()
        #expect(own.titles() == [nil] && own.titles(late) == [nil, "Wood"] && own.rows.map(\.id) == [Self.row, late])

        // The older list is gone (409), so it is read anew as deep as it was: its first page came, the next did not.
        let anew = TitleHub([Self.asks(["Paint"])])
        anew.more = true
        try await anew.load()
        anew.first = [Self.asks([nil])]
        anew.revision = 2
        var pages = 0
        anew.later = { pages += 1; throw pages == 1 ? APIError(status: 409, message: "expired") : URLError(.timedOut) }
        await anew.list.page?.next()
        #expect(pages == 2 && anew.titles() == [nil] && anew.list.page?.revision == "1" && anew.list.page?.error != nil)

        // Signed in to another account while the change of the first waits for its counts.
        let first = TitleHub([Self.asks(["Paint"])])
        try await first.load()
        first.revision = 2
        first.changes = [[Self.asks([nil])]]
        var held: CheckedContinuation<Void, Never>?
        first.counts = { await withCheckedContinuation { held = $0 } }
        let old = Task { [page = first.list.page] in await page?.synchronize() }
        try await wait { held != nil }
        #expect(first.titles() == [nil], "while the counts are on their way")
        var other = first.hub.client
        other.config.token = "another"
        first.counts = {}
        first.revision = 1
        try await first.load(as: other)
        held?.resume()
        await old.value
        #expect(first.titles() == ["Paint"] && first.list.page?.revision == "1", "the same ids there: that account's own answer")
    }

    /// A bot whose folder is blocked stays listed, without what its chats say and which they are (#50741): its latest words, its
    /// question, its Home Chat, and of what waits all but a place, some of it under another id. Nothing of it shows any more,
    /// whichever way the row comes and whether or not the counts do. The bot, its state, its counts, its place and its pin stay.
    @Test(arguments: ["change", "counts fail", "anew"]) func aBotSaysNothingTheServerLeavesOut(_ way: String) async throws {
        func bot(_ said: String, preview: String = "") -> String {
            Self.json(#"{"botId":"b-1","machineId":"m1","agent":"claude","status":"needs_you","needsYou":2,"openItems":3,"chatsAvailable":true\#(said)}"#)
                .replacingOccurrences(of: #""unreadCount":0"#, with: #""unreadCount":0"# + preview)
        }
        let full = bot(#","sessionId":"home1","ask":"Roll back?","waiting":[{"id":"chat/side1","sessionId":"side1","chatTitle":"Paint","ask":"Roll back?"},{"id":"q2","sessionId":"home1","ask":"Ship it?"}]"#,
                       preview: #","previewText":"Rolled out.","previewIsMine":true"#)
        let kept = bot(#","waiting":[{"id":"withheld/1","terminalOnly":true},{"id":"q2","terminalOnly":true}]"#)
        let twin = "bot_orca-9:endpoint", same = full.replacingOccurrences(of: Self.row, with: twin).replacingOccurrences(of: #""machineId":"m1""#, with: #""machineId":"m2""#)
        let own = TitleHub([full, same])
        try await own.load()
        let before = own.rows
        #expect(before[0].bot?.line(preview: before[0].previewText) == StateName.needsYou.text && LarkAgentFeed.preview(before[0]) != nil && before[0].botChat(group: "") != nil)

        own.revision = 2
        (own.first, own.changes) = ([kept, same], [[kept]])
        if way == "counts fail" { own.counts = { throw URLError(.timedOut) } }
        if way == "anew" { await own.list.page?.reload() } else { await own.list.page?.synchronize() }
        let row = try #require(own.rows.first), said = try #require(row.bot)
        let shown = String(decoding: try JSONEncoder().encode(row), as: UTF8.self)
        for word in ["Rolled out", "Roll back", "Ship it", "Paint", "home1", "side1"] { #expect(!shown.contains(word), "\(word)") }
        #expect(LarkAgentFeed.preview(row) == nil && said.line(preview: row.previewText) == StateName.needsYou.text)
        #expect(row.botChat(group: "") == nil && row.answers(askedIn: SessionKey(machineID: "m1", sessionID: "side1"), status: .offline, group: "") == nil)
        for question in said.waiting {
            #expect(row.chat(asking: question, group: "") == nil && row.place(of: question, row: nil) == "另一个聊天 · 请在 Orca 中回答")
        }
        #expect(said.waiting.map(\.id.rawValue) == (way == "counts fail" ? ["q2"] : ["withheld/1", "q2"]))
        #expect(said.waits && said.needsYou == 2 && said.chatsAvailable && row.title == "Helper" && row.rankTimeMs == 100 && row.botChatTarget(group: "") == before[0].botChatTarget(group: ""))
        #expect(own.rows.map(\.id) == [Self.row, twin] && own.rows[1] == before[1], "another computer's bot of the same ids says what it did")
        #expect(PersonalAgentArrange.waiting(own.rows, prefs: PersonalAgentPrefs()).map(\.id) == PersonalAgentArrange.waiting(before, prefs: PersonalAgentPrefs()).map(\.id))

        // Shown again, it is all back.
        own.counts = {}
        own.revision = 3
        own.changes = [[full]]
        await own.list.page?.synchronize()
        #expect(own.rows == before && own.list.page?.error == nil)
    }

    /// Its list of chats is empty then, with a new one still offered: what was listed before goes.
    @Test func anEmptyListOfChatsReplacesTheOneBefore() async throws {
        let hub = FakeHub(), model = BotChatsModel(requests: BotChatRequests(folder: folder()))
        hub.on("GET", Self.path, json: Self.list)
        await model.load(Self.target, account: "phone", api: hub.client)
        #expect(model.sections?.home.isEmpty == false)
        hub.on("GET", Self.path, json: #"{"machineId":"m1","botId":"b-1","canCreate":true,"chats":[]}"#)
        await model.load(Self.target, account: "phone", api: hub.client)
        #expect(model.isEmpty && model.canStart && model.failure == nil)
    }

    /// Our own words for a chat without a title: a New Chat is one nobody has named, and only its own row tells.
    @Test func aQuestionWithoutATitleCallsItsChatWhatItIs() throws {
        func says(_ question: String, untitled: Bool? = nil, status: String = "idle") throws -> String {
            let s = try session(#"{"botId":"b-1","machineId":"m1","sessionId":"home1","status":"needs_you","waiting":[{"id":"q"\#(question)}]}"#)
            let row = try untitled.map { try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"m1","session_id":"side1","title":"Secret","cwd":"/tmp/b","status":"\#(status)","bot":{"id":"b-1","name":"Helper","untitled":\#($0)}}"#.utf8)) }
            return s.place(of: try #require(s.bot?.waiting.first), row: row)
        }
        let side = #","sessionId":"side1","ask":"Go on?""#
        #expect(try says(side) == "在「另一个聊天」中提问" && says(side + #","closed":true"#) == "在「之前的聊天」中提问", "no session: by the question alone")
        #expect(try says(side, untitled: false) == "在「另一个聊天」中提问" && says(side, untitled: true) == "在「新聊天」中提问")
        #expect(try says(side, untitled: false, status: "offline") == "在「之前的聊天」中提问" && says(side, untitled: true, status: "offline") == "在「之前的聊天」中提问")
        #expect(try says(side + #","closed":true"#, untitled: true) == "在「新聊天」中提问", "its own row is sooner")
        #expect(try says(#","sessionId":"home1","ask":"Go on?""#) == "在「主聊天」中提问")
        #expect(try says(#","sessionId":"side1""#) == "另一个聊天" && says(#","sessionId":"side1","chatTitle":"Paint""#, untitled: false) == "Paint", "an approval")
        #expect(try says(#","ask":"Go on?""#) == "在「另一个聊天」中提问 · 请在 Orca 中回答")
        #expect(try says(side + #","chatTitle":"Paint","terminalOnly":true"#) == "在「Paint」中提问 · 请在 Orca 中回答")
    }

    // MARK: The bot of a chat's page

    @Test func aPageFindsItsBotByComputerAndIDAndFollowsOnlyIt() async throws {
        let hub = FakeHub(), sync = PersonalAgentSync(), directory = BotDirectory(sync: sync)
        let twin = #"{"botId":"b-1","machineId":"m2","sessionId":"home2","status":"idle"}"#
        func answer(home: String) {
            hub.on("GET", "/api/v1/agents/sessions", json: "{\"sessions\":[" + Self.json(twin, id: "twin") + ","
                + Self.json(Self.waiting.replacingOccurrences(of: "home1", with: home)) + "]}")
        }
        answer(home: "home1")
        let follow = Task { await directory.follow(Self.bot, api: hub.client) }
        defer { follow.cancel() }
        try await wait { directory.row(Self.bot) != nil }
        #expect(directory.target(Self.bot) == Self.target)
        let other = try #require(BotAddress(group: "", machine: "m2", bot: "b-1"))
        #expect(directory.row(other)?.id == "twin" && directory.target(other) == nil, "same id on another computer: another bot, and no list of chats")
        #expect(directory.row(BotAddress(group: "work", machine: "m1", bot: "b-1")) == nil && directory.row(nil) == nil)

        answer(home: "home1b")
        let reads = hub.sent("GET", "/api/v1/agents/sessions").count
        sync.received(["twin"])
        sync.received([Self.row])
        try await wait { directory.row(Self.bot)?.bot?.sessionId == "home1b" }
        #expect(hub.sent("GET", "/api/v1/agents/sessions").count == reads + 1)

        hub.on("GET", "/api/v1/agents/sessions") { _ in throw APIError(status: 502, message: "away") }
        await directory.read(Self.bot, api: hub.client)
        #expect(directory.target(Self.bot) == Self.target, "out of reach, what was known stays")
        hub.on("GET", "/api/v1/agents/sessions", json: #"{"sessions":[]}"#)
        await directory.read(Self.bot, api: hub.client)
        #expect(directory.row(Self.bot) == nil && directory.target(Self.bot) == nil)
    }

    @Test func onlyAChatThatWasHomeHereSaysThatHomeMovedOn() async throws {
        let folder = folder(), homes = BotHomes(folder: folder), old = SessionKey(machineID: "m1", sessionID: "home1"), new = SessionKey(machineID: "m1", sessionID: "home2")
        await homes.load()
        #expect(!homes.moved(old, of: Self.bot, home: false), "an ordinary chat of the bot's")
        homes.opened(old, of: Self.bot)
        #expect(!homes.moved(old, of: Self.bot, home: true) && homes.moved(old, of: Self.bot, home: false))
        #expect(!homes.moved(old, of: Self.other.address, home: false) && !homes.moved(new, of: Self.bot, home: false))
        // The app was closed on it; the notice is there when it comes back.
        await CacheWrites.drain()
        let later = BotHomes(folder: folder)
        await later.load()
        #expect(later.moved(old, of: Self.bot, home: false))
        later.stay(Self.bot)
        #expect(!later.moved(old, of: Self.bot, home: false), "the user went on here")
        homes.opened(new, of: Self.bot)
        #expect(!homes.moved(old, of: Self.bot, home: false) && homes.moved(new, of: Self.bot, home: false), "seen in the new one: the old is one of its other chats")
    }
}
