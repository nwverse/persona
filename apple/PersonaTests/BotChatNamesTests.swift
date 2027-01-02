import Foundation
import Testing
@testable import Persona
import PersonaWire

/// A bot and which of its chats, wherever one is named (#50237): the chat's header, its cards in Agents and in the Inbox;
/// and a chat asked for by name opens itself, whichever one its page was switched to. The scheme runs in zh-Hans.
@MainActor struct BotChatNamesTests {
    private func session(title: String, bot: String?, status: String = "idle") throws -> Session {
        let bot = bot.map { #","bot":"# + $0 } ?? ""
        return try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"studio","session_id":"s1","title":"\#(title)","cwd":"/home/example/.orca/bots/helper","status":"\#(status)","agent":"grok","space_kind":"orca","space_id":"w","space_name":"helper-folder"\#(bot)}"#.utf8))
    }

    private func card(_ kind: String, title: String, bot: String?, ask: String = "Roll **back** first?") throws -> Interaction {
        let bot = bot.map { #","bot":"# + $0 } ?? ""
        let body = kind == "question" ? #""questions":[{"question":"\#(ask)","header":"h","options":[],"multi_select":false}]"# : #""tool_name":"Bash","summary":"rm *.log""#
        return try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"i1","machine_id":"studio","session_id":"s1","session_title":"\#(title)","kind":"\#(kind)","agent":"grok","agent_label":"Grok",\#(body)\#(bot)}"#.utf8))
    }

    private let home = #"{"id":"b-1","name":"Helper","home":true}"#, side = #"{"id":"b-1","name":"Helper"}"#

    @Test func aHeaderNamesTheBotAndWhichOfItsChats() throws {
        let branch = try session(title: "Blank sign-in page", bot: side)
        #expect(branch.botName == "Helper" && branch.botChatName == "Blank sign-in page")
        let parts = branch.chatSubtitleParts(machine: "Studio", tabShown: false, preferTab: false)
        #expect(parts.full == ["Blank sign-in page", "Studio"] && parts.short == ["Blank sign-in page"], "never the bot's own folder")
        #expect(try session(title: "Helper", bot: home).botChatName == "主聊天")
        #expect(try session(title: "", bot: side).botChatName == "新聊天")
        let plain = try session(title: "Fix", bot: nil)
        #expect(plain.botName == nil && plain.botChatName == nil)
        #expect(plain.chatSubtitleParts(machine: "Studio", tabShown: false, preferTab: false).full == ["Studio", "helper-folder"])
    }

    @Test func aCardNamesTheBotThatAsksAndItsChat() throws {
        let question = try card("question", title: "Blank sign-in page", bot: side)
        #expect(question.title == "Helper 在问你", "not the agent it runs")
        #expect(question.placeLine(machine: "Studio") == "Blank sign-in page · Studio")
        #expect(question.botPlace(nil) == "在「Blank sign-in page」中提问")
        #expect(try card("permission", title: "Helper", bot: home).botPlace(nil) == "在「主聊天」中等你批准")
        let plain = try card("question", title: "Fix", bot: nil)
        #expect(plain.title.contains("Grok") && plain.botPlace(nil) == nil && plain.placeLine(machine: "Studio") == "Fix · Studio")
        for odd in ["3", "{}", "null", #""x""#] { #expect(try card("question", title: "Fix", bot: odd).bot == nil, "\(odd)") }
        #expect(try JSON.decoder.decode(Interaction.self, from: JSON.encoder.encode(question)).bot == question.bot)
    }

    /// Only the hub tells whether anybody named a chat (#50238). Orca's word for one that nobody did is never shown as its name,
    /// and the same word typed by its owner always is.
    @Test func orcasWordForAnUnnamedChatIsNoNameAndTheOwnersIs() throws {
        let unnamed = #"{"id":"b-1","name":"Helper","untitled":true}"#
        for title in ["Home", "Grok Chat", "OMP Chat", "Helper"] {
            #expect(try session(title: title, bot: unnamed).botChatName == "新聊天", "\(title)")
            #expect(try session(title: title, bot: unnamed, status: "offline").botChatName == "之前的聊天", "\(title)")
            for bot in [side, #"{"id":"b-1","name":"Helper","untitled":false}"#, #"{"id":"b-1","name":"Helper","untitled":"x"}"#] {
                #expect(try session(title: title, bot: bot, status: "offline").botChatName == title, "named so, or by an older hub")
                #expect(try card("question", title: title, bot: bot).botPlace(nil) == "在「\(title)」中提问")
            }
            let asks = try card("question", title: title, bot: unnamed)
            #expect(asks.botPlace(try session(title: title, bot: unnamed)) == "在「新聊天」中提问")
            #expect(asks.botPlace(try session(title: title, bot: unnamed, status: "offline")) == "在「之前的聊天」中提问")
            #expect(asks.botPlace(nil) == "在「另一个聊天」中提问" && asks.placeLine(machine: "Studio") == "另一个聊天 · Studio", "without its row neither is claimed, nor Orca's word shown")
            #expect(asks.placeLine(machine: "Studio", sessionTitleOverride: "之前的聊天") == "之前的聊天 · Studio")
        }
        #expect(try session(title: "Helper", bot: #"{"id":"b-1","name":"Helper","home":true,"untitled":true}"#).botChatName == "主聊天")
        // A card keeps the title it was made with: the bot's name, from when its chat was Home. The row has moved on.
        let kept = try card("question", title: "Helper", bot: side), row = try session(title: "Home", bot: unnamed, status: "offline")
        #expect(kept.botPlace(row) == "在「之前的聊天」中提问" && kept.placeLine(machine: "Studio", sessionTitleOverride: kept.botChatName(row)) == "之前的聊天 · Studio")
        #expect(try JSON.decoder.decode(Interaction.self, from: JSON.encoder.encode(card("question", title: "Home", bot: unnamed))).bot?.untitled == true)
    }

    /// While a question waits, its card says what its chat is called now (#50482). The same card comes again, live or in the
    /// list read after a reconnect: it is renamed where it stands, and nothing else about it starts over.
    @Test func aWaitingCardTakesItsChatsNewNameInPlace() throws {
        func waiting(_ id: String, _ title: String, _ bot: String, at second: Int = 1) throws -> Interaction {
            try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"\#(id)","machine_id":"studio","session_id":"s-\#(id)","session_title":"\#(title)","kind":"question","agent":"grok","questions":[{"question":"Go on?","header":"h","options":[],"multi_select":false}],"created_at":"2026-12-30T01:00:0\#(second).000000001Z","bot":\#(bot)}"#.utf8))
        }
        let unnamed = #"{"id":"b-1","name":"Helper","untitled":true}"#
        let first = try waiting("q1", "Helper", home), other = try waiting("q2", "Notes", side, at: 2)
        var elsewhere = first
        elsewhere.group = "office"
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "bot-card-\(UUID().uuidString)"))
        model.forgetRestoredForTests()
        model.replaceInteractions("", [first, other])
        model.replaceInteractions("office", [elsewhere])
        let order = model.pendingInteractions.map(\.uid)
        #expect(order.count == 3 && model.interactions(for: first.sessionKey) == [first])
        let answer = Resolution(answers: ["Go on?": "Yes"])
        #expect(model.interactionStore.answerAttempts.begin(first.uid, answer, occurrence: first.createdAtWire) != nil)

        // Its Home Chat was replaced: the same card, live.
        let replaced = try waiting("q1", "Grok Chat", unnamed)
        #expect(!AppModel.announcesInteraction(replaced, replacing: model.interactions[first.uid]), "nothing new to tell")
        model.receiveLiveInteraction(replaced)
        #expect(model.interactions(for: first.sessionKey) == [replaced] && replaced.botPlace(nil) == "在「另一个聊天」中提问", "Orca's word is no name")

        // Its owner named it while the phone was away: only the list says so. A list asked for earlier takes nothing back.
        let named = try waiting("q1", "Release notes", side)
        model.replaceInteractions("", [named, other])
        model.replaceInteractions("", [first, other], askedAt: .distantPast)
        #expect(model.interactions(for: first.sessionKey) == [named] && named.botPlace(nil) == "在「Release notes」中提问")

        // Then the server keeps the title from the card, live or while the phone was away or closed, and gives it back (#50596).
        for (title, words) in [("", "另一个聊天"), ("Claude Code", "另一个聊天"), ("Release notes", "Release notes")] {
            let now = try waiting("q1", title, side)
            for start in [named, first] {
                model.interactionStore.interactions[first.uid] = start // as a launch restores it
                #expect(!AppModel.announcesInteraction(now, replacing: start))
                model.replaceInteractions("", [now, other])
                #expect(model.interactions(for: first.sessionKey) == [now] && now.botPlace(nil) == "在「\(words)」中提问", "listed")
                model.interactionStore.interactions[first.uid] = start
                model.receiveLiveInteraction(now)
                model.replaceInteractions("", [start, other], askedAt: .distantPast)
                #expect(model.interactions(for: first.sessionKey) == [now], "told, and not undone by an older list")
            }
        }

        #expect(model.pendingInteractions.map(\.uid) == order && model.interactions[other.uid] == other, "no second card, and none moves")
        #expect(model.interactionStore.answerAttempts.progress(first.uid) == .sending, "the answer on its way is not sent again")
        #expect(model.interactionStore.answerAttempts.begin(first.uid, answer, occurrence: named.createdAtWire) == nil)
        #expect(model.interactions[elsewhere.uid] == elsewhere, "another computer's card of the same id is its own")

        // Asked again later under the same id, it is a new question; answered, a late rename does not bring it back.
        let again = try waiting("q1", "Release notes", side, at: 3)
        #expect(AppModel.announcesInteraction(again, replacing: model.interactions[first.uid]))
        model.receiveInteractionResolved(first.id, assistant: nil, group: "")
        model.receiveLiveInteraction(replaced)
        model.replaceInteractions("", [named, other])
        #expect(model.interactions[first.uid] == nil && model.interactions[elsewhere.uid] == elsewhere)
    }

    /// The server can keep a chat's title from its card while the chat's own row has it (#50596). The card then says the bot and
    /// our own words for the chat, wherever it is shown, and the row fills nothing in. The same row beside a card with a title
    /// shows that title, and an ordinary chat's card is called what it was.
    @Test func aCardNeverSaysATitleTheServerKeepsFromIt() throws {
        let secret = "Blank sign-in page", open = try session(title: secret, bot: side), closed = try session(title: secret, bot: side, status: "offline")
        let atHome = try session(title: secret, bot: home)
        func everywhere(_ card: Interaction, _ row: Session?) throws -> [String] {
            let answered = InboxHistoryAnswer(interactionID: "i1", title: "t", isQuestion: true, outcome: .answered, sessionTitle: card.sessionTitle, bot: card.bot)
            return [try #require(card.botPlace(row)), card.placeLine(machine: "Studio"), card.placeLine(machine: "Studio", sessionTitleOverride: card.botChatName(row)),
                    card.chatTitle(row), try #require(card.botLine(row)), card.watchPlace(row), try #require(answered.botPlace(row)), card.title]
        }
        for title in ["", " ", ".", "Persona", "Claude Code", "assistant", "claude code"] {
            let kept = try card("question", title: title, bot: side)
            for (row, words) in [(open, "另一个聊天"), (nil, "另一个聊天"), (closed, "之前的聊天"), (atHome, "主聊天")] as [(Session?, String)] {
                let shown = try everywhere(kept, row)
                #expect(!shown.contains { $0.contains(secret) || (!title.trimmingCharacters(in: .whitespaces).isEmpty && title != "." && $0.contains(title)) }, "\(title) \(shown)")
                #expect(kept.botPlace(row) == "在「\(words)」中提问" && kept.botLine(row) == "Helper · \(words)" && kept.title == "Helper 在问你")
            }
        }
        // No card of an older hub's names a bot; its row does, and so the row's title stays there.
        #expect(try card("question", title: "", bot: nil).chatTitle(open) == "另一个聊天")
        #expect(open.botChatName == secret && closed.botChatName == secret, "the chat's own row and page keep its name")

        let told = try card("question", title: "Paint", bot: side)
        for row in [open, closed, nil] {
            #expect(try everywhere(told, row).allSatisfy { !$0.contains(secret) } && told.botPlace(row) == "在「Paint」中提问" && told.chatTitle(row) == "Paint", "what the card is told, though the row is newer")
        }
        // Told while its chat was Home, it has the bot's name for a title. That is no name of what the chat is now.
        #expect(try card("question", title: "Helper", bot: home).botPlace(open) == "在「另一个聊天」中提问")

        let plain = try card("question", title: "Fix", bot: nil), row = try session(title: "Fix login", bot: nil)
        #expect(plain.chatTitle(row) == "Fix login" && plain.chatTitle(nil) == "Fix" && plain.placeLine(machine: "Studio") == "Fix · Studio")
        #expect(told.strippingBotTitle().sessionTitle == nil && told.strippingBotTitle().bot == told.bot && plain.strippingBotTitle() == plain)
        var tasked = plain
        tasked.taskTitle = "Release"
        #expect(plain.watchPlace(row) == "Fix" && tasked.watchPlace(row) == "任务 · Release")
        #expect(plain.botLine(row) == nil && InboxHistoryAnswer(interactionID: "i1", title: "t", isQuestion: true, outcome: .answered, sessionTitle: "Fix").botPlace(row) == nil)
    }

    /// Where the answer goes is the asking chat's own `status`, whatever its card may be called.
    @Test func aWithheldTitleChangesNothingAboutTheAnswer() throws {
        let bot = try JSON.decoder.decode(PersonalAgentSession.self, from: Data(#"{"id":"r","source":"s","provider":"bot","sessionKey":"r","title":"Helper","canSend":true,"unreadCount":0,"rankTimeMs":1,"bot":{"botId":"b-1","machineId":"studio","sessionId":"home1","status":"needs_you"}}"#.utf8))
        for title in ["", "Claude Code", "Blank sign-in page"] {
            let asks = try card("question", title: title, bot: side)
            func answers(_ status: String) throws -> SessionKey? {
                bot.answers(askedIn: asks.sessionKey, status: try session(title: "Blank sign-in page", bot: side, status: status).status, group: "")
            }
            #expect(try answers("idle") == nil && answers("offline") == SessionKey(machineID: "studio", sessionID: "home1"), "\(title)")
        }
    }

    // MARK: The chat asked for is the one that opens

    @Test func aChatAskedForByNameBringsItsPageBack() {
        let model = AppModel()
        let home = SessionKey(machineID: "studio", sessionID: "home"), side = SessionKey(machineID: "studio", sessionID: "side"), other = SessionKey(machineID: "studio", sessionID: "x")
        model.chatSwitched = [home: side]
        model.askedFor(other)
        model.askedFor(side)
        #expect(model.chatSwitched == [home: side], "asking for another chat leaves the page alone")
        model.askedFor(home)
        #expect(model.chatSwitched == [home: home])
        model.chatSwitched = [:]
        model.askedFor(home)
        #expect(model.chatSwitched.isEmpty, "nothing was switched")
        model.chatSwitched = [home: side]
        model.open(home)
        #expect(model.chatSwitched == [home: home] && model.openChat == home)
    }

    @Test func anInboxQuestionOpensTheVeryChatThatAsks() {
        let home = SessionKey(machineID: "studio", sessionID: "home")
        var steps: [String] = []
        InboxWaitingOpen.session(home, currentHub: "", push: { steps.append("push " + $0.key.sessionID) }, open: { steps.append("open") },
                                 asked: { steps.append("asked " + $0.sessionID) })
        #expect(steps == ["asked home", "push home"])
        steps = []
        InboxWaitingOpen.session(home, currentHub: "work", push: { _ in steps.append("push") }, open: { steps.append("open") }, asked: { _ in steps.append("asked") })
        #expect(steps == ["open"], "opening by itself asks for it")
    }

    @Test func theHeadingSaysWhatWaitsFirst() {
        #expect(AgentsPersonalHeading.spoken(count: 12, waiting: 0) == String(localized: "\(12) agents"))
        #expect(AgentsPersonalHeading.spoken(count: 12, waiting: 2) == StateName.count(.needsYou, 2) + ", " + String(localized: "\(12) agents"))
        #expect(AgentsPersonalHeading.spoken(count: nil, waiting: 1) == StateName.count(.needsYou, 1) && AgentsPersonalHeading.spoken(count: nil, waiting: 0).isEmpty)
    }
}
