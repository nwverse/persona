import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The Orca bots on the Bots page (#41199): how the hub's `bot` object reads, what a bot's row says, where a tap goes and
/// what the conversation page draws. The scheme runs in zh-Hans.
@MainActor struct PersonalAgentBotTests {
    private static let full = """
    {"machineId":"studio","machineName":"Studio","sessionId":"6f1c","agent":"claude","purpose":"Reviews pull requests",
     "status":"needs_you","needsYou":2,"openItems":3,"ask":"Merge the fix today?"}
    """

    /// A row as the hub sends it, with `bot` as given.
    private static func json(_ bot: String?, preview: String? = nil) -> String {
        var fields = [#""id":"bot_orca-0a1b2c3d4e5f:endpoint""#, #""source":"bot_orca-0a1b2c3d4e5f""#, #""sessionKey":"endpoint""#,
                      #""provider":"bot""#, #""title":"Research bot""#, #""canSend":true"#, #""unreadCount":0"#,
                      #""rankTimeMs":1800000000000"#]
        if let preview { fields.append("\"previewText\":\"" + preview + "\"") }
        if let bot { fields.append(#""bot":"# + bot) }
        return "{" + fields.joined(separator: ",") + "}"
    }

    private func row(_ bot: String?, preview: String? = nil) throws -> PersonalAgentSession {
        try JSON.decoder.decode(PersonalAgentSession.self, from: Data(Self.json(bot, preview: preview).utf8))
    }

    // MARK: Decoding

    @Test func aBotReadsAsTheHubSaysIt() throws {
        let bot = try #require(try row(Self.full).bot)
        #expect(bot.machineId == "studio" && bot.sessionId == "6f1c")
        #expect(bot.status == .needsYou && bot.needsYou == 2)
        #expect(bot.ask == "Merge the fix today?" && bot.purpose == "Reviews pull requests")
        #expect(bot.agent == "claude" && bot.agentLabel == nil)
    }

    @Test func aRowWithoutABotIsAsBefore() throws {
        let plain = try row(nil)
        #expect(plain.bot == nil && plain.title == "Research bot")
        let saved = try JSONEncoder().encode(plain)
        #expect(!String(decoding: saved, as: UTF8.self).contains("\"bot\":"), "a row without one saves as it did")
        #expect(try JSONDecoder().decode(PersonalAgentSession.self, from: saved) == plain)
    }

    @Test func aSavedBotReadsBack() throws {
        let bot = try row(Self.full, preview: "Done")
        #expect(try JSONDecoder().decode(PersonalAgentSession.self, from: JSONEncoder().encode(bot)) == bot)
    }

    @Test func anOddBotNeverCostsTheRow() throws {
        for odd in [#""n/a""#, "[]", "3", "null", "true"] {
            let s = try row(odd)
            #expect(s.bot == nil && s.title == "Research bot", "\(odd)")
        }
        let fields = try #require(try row(#"{"machineId":7,"sessionId":false,"status":{},"needsYou":"two","ask":4}"#).bot)
        #expect(fields.machineId.isEmpty && fields.sessionId == nil && fields.status == .idle && fields.needsYou == 0 && fields.ask == nil)
        #expect(try row(#"{"machineId":"studio","status":"on_holiday","needsYou":0}"#).bot?.status == .idle, "a state from a newer hub")
        let list = "[" + Self.json(#""n/a""#) + "," + Self.json(Self.full) + "]"
        #expect(try JSON.decoder.decode([PersonalAgentSession].self, from: Data(list.utf8)).count == 2)
    }

    // MARK: The row

    private func line(_ bot: String, preview: String? = nil) throws -> String? {
        let s = try row(bot, preview: preview)
        return s.bot?.line(preview: s.previewText)
    }

    @Test func aRowSaysWhatMattersNow() throws {
        #expect(try line(Self.full, preview: "Done") == "Merge the fix today?")
        #expect(try line(#"{"status":"needs_you","needsYou":1}"#, preview: "Done") == "需要你")
        #expect(try line(#"{"status":"needs_you","needsYou":1,"ask":" "}"#) == "需要你")
        #expect(try line(#"{"status":"working","purpose":"Reviews"}"#, preview: "Done") == "工作中")
        #expect(try line(#"{"status":"paused"}"#, preview: "Done") == "已暂停")
        #expect(try line(#"{"status":"unavailable"}"#, preview: "Done") == "离线")
    }

    @Test func anIdleBotSaysItsLatestWordsElseItsPurpose() throws {
        #expect(try line(#"{"status":"idle","purpose":"Reviews"}"#, preview: #"All\n  green"#) == "All green")
        #expect(try line(#"{"status":"idle","purpose":"Reviews"}"#) == "Reviews")
        #expect(try line(#"{"status":"idle"}"#) == nil)
        #expect(try line(#"{"status":"on_holiday","purpose":"Reviews"}"#, preview: "Done") == "Done")
    }

    /// Every row the server sends for a bot (spec/fixtures/agent-bots/rows.json, #41188) reads as it is meant.
    @Test func theServersRowsRead() throws {
        let repo = URL(filePath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let file = try Data(contentsOf: repo.appending(path: "spec/fixtures/agent-bots/rows.json"))
        let cases = try #require(try JSONSerialization.jsonObject(with: file) as? [[String: Any]])
        let words = ["working": "工作中", "paused": "已暂停", "unavailable": "离线"]
        var states: Set<String> = []
        for one in cases {
            let name = one["name"] as? String ?? ""
            var row = try #require(one["row"] as? [String: Any])
            let sent = try #require(row["bot"] as? [String: Any]), state = try #require(sent["status"] as? String)
            states.insert(state)
            row.merge(["id": "bot_orca-1:endpoint", "source": "bot_orca-1", "sessionKey": "endpoint", "provider": "bot", "unreadCount": 0]) { own, _ in own }
            let s = try JSON.decoder.decode(PersonalAgentSession.self, from: JSONSerialization.data(withJSONObject: row))
            let bot = try #require(s.bot, "\(name)")
            #expect(bot.status.rawValue == state && bot.needsYou == sent["needsYou"] as? Int, "\(name)")
            #expect((s.botChat(group: "") != nil) == (sent["sessionId"] != nil), "\(name)")
            #expect(bot.kind?.brand != nil, "\(name)")
            let said = state == "needs_you" ? sent["ask"] as? String ?? "需要你" : words[state] ?? row["previewText"] as? String ?? sent["purpose"] as? String
            #expect(bot.line(preview: s.previewText) == said, "\(name)")
        }
        #expect(states == ["needs_you", "working", "paused", "idle", "unavailable"])
    }

    @Test func itsHueFollowsTheAssistantsRule() {
        // The sum of the id's UTF-8 bytes modulo five, as on the web and Android (docs/design/DESIGN_SYSTEM.md 3.8).
        let id = "bot_orca-0a1b2c3d4e5f:endpoint"
        #expect(Theme.Hue.avatarIndex(id) == 2709 % 5 && Theme.Hue.avatars.count == 5)
        #expect(AssistantSwitcherText.hue(HubManager(id: id, name: "x", online: true), defaultID: "assistant") == Theme.Hue.avatarIndex(id))
    }

    @Test func itsAvatarHasTheMarkOfItsAgent() throws {
        func kind(_ bot: String) throws -> AgentKind? { try row(bot).bot?.kind }
        #expect(try kind(Self.full) == AgentKind(brand: Theme.Brand.claude, name: "Claude Code", surface: nil))
        #expect(try kind(#"{"agent":"some_new_agent","agentLabel":"Antigravity"}"#)?.brand == Theme.Brand.agy, "one the hub had to name")
        let other = try kind(#"{"agent":"some_new_agent","agentLabel":"Hedgehog"}"#)
        #expect(other?.brand == nil && other?.letter == "H")
        for none in [#"{"status":"idle"}"#, #"{"agent":""}"#, #"{"agent":7}"#] { #expect(try kind(none) == nil, "\(none)") }
    }

    @Test func itsProviderReadsAsAWord() {
        #expect(PersonalAgentArrange.providerLabel("bot") == "机器人")
        #expect(PersonalAgentArrange.providerLabel("some_new_bot") == "some_new_bot")
    }

    // MARK: Where a tap goes

    @Test func aTapOpensTheBotsOwnChat() throws {
        let bot = try row(Self.full)
        #expect(bot.botChat(group: "") == SessionKey(machineID: "studio", sessionID: "6f1c"))
        #expect(bot.botChat(group: "work") == SessionKey(group: "work", machineID: "studio", sessionID: "6f1c"))
    }

    @Test func withoutAListedChatTheConversationPageOpens() throws {
        #expect(try row(nil).botChat(group: "") == nil)
        #expect(try row(#"{"machineId":"studio","status":"idle"}"#).botChat(group: "") == nil)
        #expect(try row(#"{"machineId":"studio","sessionId":"","status":"idle"}"#).botChat(group: "") == nil)
        #expect(try row(#"{"sessionId":"6f1c","status":"idle"}"#).botChat(group: "") == nil)
    }

    /// Spotlight and the Open Personal Agent intent: the chat opens as a notification's does, though no list has its row.
    @Test func askedForFromOutsideABotsChatOpens() throws {
        let model = AppModel()
        model.selectedTab = .assistant
        model.shellSettings = true
        let bot = PersonalAgentEntity(try row(Self.full)).session
        let chat = try #require(bot.botChat(group: model.hub?.group ?? ""))
        #expect(model.session(chat) == nil)
        model.showPersonalAgent(bot)
        #expect(model.openChat == chat && model.openPersonalAgent == nil)
        #expect(model.selectedTab == .chats && !model.shellSettings)
    }

    @Test func askedForFromOutsideAnyOtherOpensItsConversation() throws {
        let model = AppModel()
        model.selectedTab = .assistant
        model.shellSettings = true
        model.openChat = SessionKey(machineID: "studio", sessionID: "kept")
        let plain = PersonalAgentEntity(try row(nil)).session
        model.showPersonalAgent(plain)
        #expect(model.openPersonalAgent == plain && model.openChat == nil)
        #expect(model.selectedTab == .chats && !model.shellSettings)
    }

    // MARK: The conversation page

    private func messages(_ json: String) throws -> [PersonalAgentMessage] {
        try JSON.decoder.decode([PersonalAgentMessage].self, from: Data(json.utf8))
    }

    @Test func theWorkBetweenTheWordsIsOneLine() throws {
        let list = try messages("""
        [{"externalId":"1","role":"user","blocks":[{"type":"text","text":"Is the **build** green?"}]},
         {"externalId":"2","role":"reasoning","blocks":[{"type":"text","text":"Look at the last run."}]},
         {"externalId":"3","role":"assistant","blocks":[{"type":"tool-call","name":"Read","status":"completed","input":{"file_path":"/home/example/build.log"}},
           {"type":"tool-result","text":"ok"},{"type":"text","text":"Yes."}]},
         {"externalId":"4","role":"assistant","blocks":[{"type":"text","text":"Shipping it."}]}]
        """)
        let lines = PersonalAgentLine.lines(of: list)
        #expect(lines.map(\.id) == ["1", "steps:2", "3", "4"])
        guard case .words(let mine) = lines[0], case .steps(id: _, let steps) = lines[1], case .words(let reply) = lines[2] else {
            Issue.record("words, steps, words"); return
        }
        #expect(mine.plainText == "Is the **build** green?", "the user's own words as typed")
        #expect(steps.map(\.kind) == [.thinking, .call("Read"), .output])
        #expect(steps.map(\.text) == ["Look at the last run.", "build.log", "ok"])
        #expect(reply.plainText == "Yes.", "Copy and Forward take the words, not a tool's output")
        #expect(PersonalAgentStep.summary(steps) == "2 个步骤", "a tool's answer belongs to its call")
        #expect(PersonalAgentStep.summary([steps[0]]) == "思考过程")
    }

    @Test func moreWorkJoinsTheSameLine() throws {
        let one = try messages(#"[{"externalId":"1","role":"reasoning","blocks":[{"type":"text","text":"a"}]}]"#)
        let two = try one + messages(#"[{"externalId":"2","role":"reasoning","blocks":[{"type":"text","text":"b"}]}]"#)
        #expect(PersonalAgentLine.lines(of: one).map(\.id) == ["steps:1"])
        #expect(PersonalAgentLine.lines(of: two).map(\.id) == ["steps:1"], "an opened line stays open as the work goes on")
    }

    @Test func noBlockIsEverDrawnAsJSON() throws {
        let list = try messages("""
        [{"externalId":"1","role":"assistant","blocks":[{"type":"tool_call","name":"mcp__github__create_issue","status":"failed","input":{"labels":{"a":1}}},
           {"type":"background-task","taskId":"t","label":"npm run dev","state":"running","meta":{"a":1}},
           {"type":"subagent","label":"Explore","tokens":{"in":1}},
           {"type":"brand_new_block","payload":{"deep":[1,2]}},{"type":"reaction"}]}]
        """)
        let lines = PersonalAgentLine.lines(of: list)
        #expect(lines.count == 1)
        guard case .steps(id: _, let steps) = try #require(lines.first) else { Issue.record("steps"); return }
        #expect(steps.count == 5)
        for step in steps { #expect(!(step.title + step.text).contains("{"), "\(step.kind)") }
        #expect(steps[0].title == "GitHub · Create issue · 失败")
        #expect(steps[1].text == "npm run dev" && steps[2].text == "Explore")
        #expect(steps[3].title == "Brand new block" && steps[3].text.isEmpty)
    }

    @Test func wordsOfOtherKindsStay() throws {
        let list = try messages("""
        [{"externalId":"1","role":"system","blocks":[{"type":"text","text":"The account was paused."}]},
         {"externalId":"2","role":"assistant","blocks":[{"type":"text","text":" \\n"}]},
         {"externalId":"3","role":"assistant","blocks":[{"type":"reaction","emoji":"👍"},{"type":"attachment","kind":"file","name":"a.pdf"}]}]
        """)
        let lines = PersonalAgentLine.lines(of: list)
        #expect(lines.map(\.id) == ["1", "3"], "a text with nothing in it draws nothing")
        guard case .words(let reply) = try #require(lines.last) else { Issue.record("words"); return }
        #expect(reply.blocks.map(\.type) == ["reaction", "attachment"])
    }
}
