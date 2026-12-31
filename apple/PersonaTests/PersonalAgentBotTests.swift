import Foundation
import SwiftUI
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

    // MARK: The entry

    /// The count beside the Bots entry stands by itself, since two views show it (ChatsView's bar, AgentsList over the
    /// sidebar's list), and stays whole on one line in a bar with no room.
    @Test func theWaitingCountStandsByItselfOnOneLine() {
        func size(_ count: Int, in width: CGFloat) -> CGSize {
            UIHostingController(rootView: BotsWaitingCount(count: count)).sizeThatFits(in: CGSize(width: width, height: 1_000))
        }
        let one = size(1, in: 1_000), many = size(128, in: 1_000), tight = size(128, in: 8)
        #expect(one.width > 0 && one.height > 0 && many.width > one.width)
        #expect(abs(many.height - one.height) <= 1 && abs(tight.height - one.height) <= 1)
        #expect(abs(tight.width - many.width) <= 1)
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
            let listed = sent["waiting"] as? [[String: Any]] ?? [] // the questions stand under the row then (#50237)
            #expect(bot.waiting.map(\.id.rawValue) == listed.compactMap { $0["id"] as? String }, "\(name)")
            #expect(bot.chatsAvailable == (sent["chatsAvailable"] as? Bool ?? false) && bot.botId?.rawValue == sent["botId"] as? String, "\(name)")
            let said = state == "needs_you" ? (listed.isEmpty ? sent["ask"] as? String : nil) ?? "需要你" : words[state] ?? row["previewText"] as? String ?? sent["purpose"] as? String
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
        #expect(steps.map(\.preview) == ["Look at the last run.", "build.log", "ok"])
        #expect(steps[0].text == "Look at the last run." && steps[0].fields.isEmpty)
        #expect(steps[1].fields == [.init(name: "file_path", value: "/home/example/build.log")])
        #expect(steps[2].text == "ok" && steps[2].fields.isEmpty)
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
        for step in steps {
            #expect(!(step.title + step.preview + step.text).contains("{"), "\(step.kind)")
            for field in step.fields {
                #expect(!(field.name + field.value).contains("{"), "\(step.kind) \(field.name)")
            }
        }
        #expect(steps[0].title == "GitHub · Create issue · 失败")
        #expect(steps[0].fields == [.init(name: "labels.a", value: "1")])
        #expect(steps[1].preview == "npm run dev" && steps[1].running && steps[1].fields == [.init(name: "meta.a", value: "1")])
        #expect(steps[2].preview == "Explore" && steps[2].fields == [.init(name: "tokens.in", value: "1")])
        #expect(steps[3].title == "Brand new block" && steps[3].text.isEmpty && steps[3].fields == [.init(name: "payload.deep", value: "1, 2")])
        #expect(steps[4].title == "Reaction" && !steps[4].hasDetails)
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

    // MARK: Full step details (#41747)

    private func onlyStep(_ blockJSON: String, role: String = "assistant") throws -> PersonalAgentStep {
        let list = try messages("[{\"externalId\":\"1\",\"role\":\"\(role)\",\"blocks\":[\(blockJSON)]}]")
        let lines = PersonalAgentLine.lines(of: list)
        guard case .steps(id: _, let steps) = try #require(lines.first), let step = steps.first else {
            throw NSError(domain: "PersonalAgentBotTests", code: 1)
        }
        return step
    }

    @Test func aCallWithSeveralInputFieldsKeepsEveryFieldByName() throws {
        let shell = try onlyStep("""
        {"type":"tool-call","callId":"call_1","name":"Bash","status":"completed","exitCode":0,
         "input":{"command":"go test ./...","cwd":"/home/example/repo","timeoutMs":60000,"dryRun":false,
                  "env":{"CI":"1","LANG":"en_US.UTF-8"}},
         "output":{"head":"ok  example/pkg","byteLength":48,"truncated":false}}
        """)
        #expect(shell.kind == .call("Bash") && !shell.failed && !shell.running)
        #expect(shell.preview == "go test ./...", "folded line shows only the short subject")
        #expect(!shell.preview.contains("/home/example/repo") && !shell.preview.contains("LANG"))
        let byName = Dictionary(uniqueKeysWithValues: shell.fields.map { ($0.name, $0.value) })
        #expect(byName["command"] == "go test ./...")
        #expect(byName["cwd"] == "/home/example/repo")
        #expect(byName["timeoutMs"] == "60000")
        #expect(byName["dryRun"] == "false")
        #expect(byName["env.CI"] == "1")
        #expect(byName["env.LANG"] == "en_US.UTF-8")
        #expect(byName["exitCode"] == "0")
        #expect(byName["output.head"] == "ok  example/pkg")
        #expect(byName["output.byteLength"] == "48")
        #expect(byName["output.truncated"] == "false")
        #expect(byName["callId"] == nil, "top-level envelope ids are omitted")

        // A bridge that encodes `input` as a JSON string still exposes every field by name.
        let spelled = try onlyStep("""
        {"type":"tool-use","name":"shell","state":"running","summary":"Run tests",
         "input":"{\\"command\\":\\"swift test\\",\\"cwd\\":\\"/home/example/app\\"}"}
        """)
        #expect(spelled.running && spelled.preview == "Run tests" && spelled.text == "Run tests")
        #expect(spelled.fields == [
            .init(name: "command", value: "swift test"),
            .init(name: "cwd", value: "/home/example/app"),
        ])
    }

    @Test func nestedAndVeryLongInputStayCompleteWhenOpened() throws {
        let nested = try onlyStep("""
        {"type":"tool-call","name":"Edit","input":{
          "file_path":"/home/example/App.swift",
          "edits":[{"old_string":"let x = 1","new_string":"let x = 2","meta":{"lines":[10,11]}}],
          "options":{"retries":3,"tags":["fix","ios"]}
        }}
        """)
        #expect(nested.preview == "App.swift")
        let nestedByName = Dictionary(uniqueKeysWithValues: nested.fields.map { ($0.name, $0.value) })
        #expect(nestedByName["file_path"] == "/home/example/App.swift")
        #expect(nestedByName["edits.0.old_string"] == "let x = 1")
        #expect(nestedByName["edits.0.new_string"] == "let x = 2")
        #expect(nestedByName["edits.0.meta.lines"] == "10, 11")
        #expect(nestedByName["options.retries"] == "3")
        #expect(nestedByName["options.tags"] == "fix, ios")
        for f in nested.fields { #expect(!f.value.contains("{")) }

        // Very long input and output are cut only in the folded preview, never when opened.
        let longLines = (0 ..< 400).map { "line-\($0): abcdefghijklmnopqrstuvwxyz" }
        let longBody = longLines.joined(separator: "\n")
        let encodedLong = "\"" + longLines.joined(separator: "\\n") + "\""
        let longCall = try onlyStep("{\"type\":\"tool-call\",\"name\":\"Prompt\",\"input\":{\"prompt\":\(encodedLong)}}")
        #expect(longCall.preview.count <= PersonalAgentStep.previewLimit + 1 && longCall.preview.hasPrefix("line-0"))
        #expect(!longCall.preview.contains("\n"))
        #expect(longCall.fields == [.init(name: "prompt", value: longBody)])

        let longResult = try onlyStep("{\"type\":\"tool-result\",\"text\":\(encodedLong)}")
        #expect(longResult.preview.count <= PersonalAgentStep.previewLimit + 1 && longResult.preview.hasSuffix("…"))
        #expect(longResult.text == longBody, "tool output is not truncated when opened")

        // Pathological nesting and field counts stay bounded instead of stalling.
        let deep = String(repeating: "{\"a\":", count: 45) + "1" + String(repeating: "}", count: 45)
        let deepStep = try onlyStep("{\"type\":\"tool-call\",\"name\":\"Deep\",\"input\":\(deep)}")
        #expect(deepStep.fields.count == 1 && deepStep.fields[0].value == "…")

        let widePairs = (0 ..< 550).map { "\"k\($0)\":\($0)" }.joined(separator: ",")
        let wideStep = try onlyStep("{\"type\":\"tool-call\",\"name\":\"Wide\",\"input\":{\(widePairs)}}")
        #expect(wideStep.fields.count == PersonalAgentStep.maxFields + 1)
        #expect(wideStep.fields.last == .init(name: "", value: "…", code: false))
    }

    @Test func aResultWithSeveralPartsKeepsEveryPart() throws {
        // Pure text parts join cleanly into full text.
        let textParts = try onlyStep("""
        {"type":"tool_result","tool_use_id":"t1",
         "content":[{"type":"text","text":"Part one"},{"type":"text","text":"Part two"}]}
        """)
        #expect(textParts.kind == .output && textParts.text == "Part one\nPart two" && textParts.fields.isEmpty)

        // Mixed parts (text + image + resource) preserve every part and field by name.
        let mixed = try onlyStep("""
        {"type":"tool-result","exitCode":0,"is_error":false,
         "content":[{"type":"text","text":"Rendered chart"},
                    {"type":"image","name":"chart.png","mimeType":"image/png"},
                    {"type":"resource","uri":"file:///home/example/out.log"}]}
        """)
        #expect(mixed.kind == .output && !mixed.failed && mixed.preview == "Rendered chart")
        let mixedByName = Dictionary(uniqueKeysWithValues: mixed.fields.map { ($0.name, $0.value) })
        #expect(mixedByName["content.0.text"] == "Rendered chart")
        #expect(mixedByName["content.1.name"] == "chart.png")
        #expect(mixedByName["content.1.mimeType"] == "image/png")
        #expect(mixedByName["content.2.uri"] == "file:///home/example/out.log")
        #expect(mixedByName["exitCode"] == "0")
        #expect(mixedByName["is_error"] == nil)

        // A JSON-spelled tool message expands into named fields instead of raw JSON.
        let jsonTool = try onlyStep(#"{"type":"text","text":"{\"passed\":3,\"failed\":0}"}"#, role: "tool")
        #expect(jsonTool.kind == .output && jsonTool.text.isEmpty)
        #expect(jsonTool.fields == [.init(name: "failed", value: "0"), .init(name: "passed", value: "3")])

        // Thinking keeps only its words, never model signatures; empty redacted thinking is omitted.
        let thought = try onlyStep(#"{"type":"thinking","thinking":"Check the diff.","signature":"c2lnbmF0dXJl"}"#)
        #expect(thought.kind == .thinking && thought.text == "Check the diff." && thought.fields.isEmpty)
        let redacted = try messages(#"[{"externalId":"1","role":"assistant","blocks":[{"type":"redacted_thinking","data":"c2VjcmV0"}]}]"#)
        #expect(PersonalAgentLine.lines(of: redacted).isEmpty)
    }

    // MARK: Incremental off-main-actor projection (#41747)

    private struct SeededRNG {
        var state: UInt64
        mutating func next() -> UInt64 {
            state &+= 0x9e37_79b9_7f4a_7c15
            var z = state
            z = (z ^ (z >> 30)) &* 0xbf58_476d_1ce4_e5b9
            z = (z ^ (z >> 27)) &* 0x94d0_49bb_1331_11eb
            return z ^ (z >> 31)
        }
        mutating func int(in range: ClosedRange<Int>) -> Int {
            let span = UInt64(range.upperBound - range.lowerBound + 1)
            return range.lowerBound + Int(next() % span)
        }
    }

    private func makeMessage(id: String, pos: Int, kind: Int, variant: Int = 0) throws -> PersonalAgentMessage {
        let json: String
        switch kind {
        case 0:
            json = #"{"externalId":"\#(id)","role":"user","position":\#(pos),"blocks":[{"type":"text","text":"Question \#(pos) v\#(variant)"}]}"#
        case 1:
            json = #"{"externalId":"\#(id)","role":"reasoning","position":\#(pos),"blocks":[{"type":"text","text":"Thought \#(pos) v\#(variant)"}]}"#
        case 2:
            let status = variant == 0 ? "running" : "completed"
            json = #"{"externalId":"\#(id)","role":"assistant","position":\#(pos),"blocks":[{"type":"tool-call","name":"Bash","status":"\#(status)","input":{"command":"echo \#(pos)","cwd":"/home/example/r\#(variant)"}}]}"#
        case 3:
            json = #"{"externalId":"\#(id)","role":"assistant","position":\#(pos),"blocks":[{"type":"tool-result","content":[{"type":"text","text":"out \#(pos)"},{"type":"text","text":"v\#(variant)"}]}]}"#
        case 4:
            json = #"{"externalId":"\#(id)","role":"assistant","position":\#(pos),"blocks":[{"type":"tool-call","name":"Read","input":{"file_path":"/a/f\#(pos).swift"}},{"type":"tool-result","text":"ok \#(variant)"},{"type":"text","text":"Answer \#(pos) v\#(variant)"}]}"#
        case 5:
            json = #"{"externalId":"\#(id)","role":"assistant","position":\#(pos),"blocks":[{"type":"text","text":"Reply \#(pos) v\#(variant)"}]}"#
        case 6:
            json = #"{"externalId":"\#(id)","role":"assistant","position":\#(pos),"blocks":[{"type":"text","text":"  \n "}]}"#
        case 7:
            json = #"{"externalId":"\#(id)","role":"system","position":\#(pos),"blocks":[{"type":"background-task","label":"build-\#(pos)","state":"running"}]}"#
        default:
            json = #"{"externalId":"\#(id)","role":"assistant","position":\#(pos),"blocks":[{"type":"reaction","emoji":"👍"},{"type":"attachment","kind":"file","name":"f\#(pos).pdf"}]}"#
        }
        return try JSON.decoder.decode(PersonalAgentMessage.self, from: Data(json.utf8))
    }

    private func referenceApplyLatest(_ existing: [PersonalAgentMessage], _ page: [PersonalAgentMessage]) -> [PersonalAgentMessage] {
        let newest = Set(page.map(\.id))
        let firstPos = page.first?.position ?? .max
        let kept = existing.filter { !newest.contains($0.id) && ($0.position ?? .max) < firstPos }
        return kept + page
    }

    private func referencePrependOlder(_ existing: [PersonalAgentMessage], _ page: [PersonalAgentMessage]) -> [PersonalAgentMessage] {
        let have = Set(existing.map(\.id))
        return page.filter { !have.contains($0.id) } + existing
    }

    /// Randomized equivalence property test: across 100 random histories split at random older-page and tail-event
    /// boundaries (including overlapping reloads, in-place tail edits, no-op reloads, and interleaved older loads),
    /// incremental projection always matches `PersonalAgentLine.lines(of:)` built from the whole history at once.
    @Test func incrementalProjectionMatchesWholeHistoryAcrossRandomSplits() throws {
        var rng = SeededRNG(state: 0x4174_7001_CAFE_BABE)
        for trial in 0 ..< 100 {
            let total = rng.int(in: 2 ... 60)
            var full: [PersonalAgentMessage] = []
            for i in 0 ..< total {
                full.append(try makeMessage(id: "m\(i)", pos: i + 1, kind: rng.int(in: 0 ... 8)))
            }

            // Pick a random initial window in the middle of the history, leaving older prefix and future tail events.
            let start = rng.int(in: 0 ... (total - 1))
            let initialEnd = rng.int(in: start ... (total - 1))
            var olderCursor = start
            var tailEnd = initialEnd

            var projection = PersonalAgentProjection()
            var expected: [PersonalAgentMessage] = []
            var expectedRev = 0

            func assertEquivalent(_ stepLabel: String) {
                #expect(projection.messages == expected, "trial \(trial) \(stepLabel): messages")
                #expect(projection.lines == PersonalAgentLine.lines(of: expected), "trial \(trial) \(stepLabel): lines")
                #expect(projection.revision == expectedRev, "trial \(trial) \(stepLabel): revision")
            }

            let firstPage = Array(full[start ... initialEnd])
            expected = referenceApplyLatest(expected, firstPage)
            let initUpdate = projection.applyLatest(firstPage)
            if initUpdate.changed { expectedRev += 1 }
            assertEquivalent("init")

            // Repeat unchanged reload: revision must not advance.
            let noop = projection.applyLatest(firstPage)
            #expect(!noop.changed)
            assertEquivalent("noop")

            // Randomly interleave tail events (appends + in-place edits of last messages) and older-page prepends.
            var step = 0
            while olderCursor > 0 || tailEnd < total - 1 {
                step += 1
                let canPrepend = olderCursor > 0
                let canAppend = tailEnd < total - 1
                let doPrepend = canPrepend && (!canAppend || rng.int(in: 0 ... 1) == 0)

                if doPrepend {
                    let take = rng.int(in: 1 ... min(8, olderCursor))
                    let overlap = rng.int(in: 0 ... min(2, expected.count))
                    let newStart = olderCursor - take
                    let pageEnd = min(total, olderCursor + overlap)
                    let olderPage = Array(full[newStart ..< pageEnd])
                    let nextExpected = referencePrependOlder(expected, olderPage)
                    let changed = nextExpected != expected
                    expected = nextExpected
                    let update = projection.prependOlder(olderPage)
                    #expect(update.changed == changed)
                    if changed { expectedRev += 1 }
                    olderCursor = newStart
                    assertEquivalent("prepend#\(step)")
                } else {
                    // Optionally mutate the current last message in place (e.g. tool call finishing).
                    let mutateLast = rng.int(in: 0 ... 2) == 0
                    if mutateLast {
                        full[tailEnd] = try makeMessage(id: full[tailEnd].id, pos: tailEnd + 1, kind: rng.int(in: 0 ... 8), variant: step)
                    }
                    let advance = rng.int(in: 1 ... min(5, total - 1 - tailEnd))
                    tailEnd += advance
                    // The newest page reaches back to what is loaded: a page that did not would leave a gap, here as in the app.
                    let pageSize = rng.int(in: advance ... max(advance, min(12, tailEnd - olderCursor + 1)))
                    let pageStart = max(olderCursor, tailEnd - pageSize + 1)
                    let latestPage = Array(full[pageStart ... tailEnd])
                    let nextExpected = referenceApplyLatest(expected, latestPage)
                    let changed = nextExpected != expected
                    expected = nextExpected
                    let update = projection.applyLatest(latestPage)
                    #expect(update.changed == changed)
                    if changed { expectedRev += 1 }
                    assertEquivalent("latest#\(step)")
                }
            }
            #expect(projection.messages.count == total, "trial \(trial) reached full history")
        }
    }

    @Test func openedRunsAndStepsStayOpenAcrossTailEventsAndOlderPages() async throws {
        let transcript = PersonalAgentTranscript()
        let openTools = OpenTools()

        let m1 = try makeMessage(id: "m1", pos: 1, kind: 0) // user words
        let m2 = try makeMessage(id: "m2", pos: 2, kind: 1) // reasoning step
        let m3 = try makeMessage(id: "m3", pos: 3, kind: 2, variant: 0) // running Bash step
        let m4 = try makeMessage(id: "m4", pos: 4, kind: 3, variant: 0) // tool output step
        let m5 = try makeMessage(id: "m5", pos: 5, kind: 5, variant: 0) // assistant reply

        _ = await transcript.applyLatest([m3, m4], warmReplies: false)
        #expect(transcript.revision == 1 && transcript.tailRevision == 1)
        guard case .steps(id: "m3", let initialSteps) = transcript.lines.first else {
            Issue.record("expected initial steps run"); return
        }
        // User opens the run and opens the Bash call step inside it.
        PersonalAgentOpenState.setRunOpen(initialSteps, true, in: openTools)
        PersonalAgentOpenState.setStepOpen(initialSteps[0], true, in: openTools)

        // Unchanged reload: revision stays 1.
        _ = await transcript.applyLatest([m3, m4], warmReplies: false)
        #expect(transcript.revision == 1 && transcript.tailRevision == 1)

        // Tail event finishes m3 and appends m5: revision advances, opened run and step stay open.
        let m3Done = try makeMessage(id: "m3", pos: 3, kind: 2, variant: 1)
        _ = await transcript.applyLatest([m3Done, m4, m5], warmReplies: false)
        #expect(transcript.revision == 2 && transcript.tailRevision == 2)
        guard case .steps(id: "m3", let afterTailSteps) = transcript.lines.first else {
            Issue.record("expected steps after tail"); return
        }
        #expect(PersonalAgentOpenState.isRunOpen(afterTailSteps, in: openTools))
        #expect(PersonalAgentOpenState.isStepOpen(afterTailSteps[0], in: openTools))

        // Older page prepends m1 (user) and m2 (reasoning) which merges into the front of the steps run, changing its
        // line id from "steps:m3" to "steps:m2". The run and opened step stay open, and tailRevision does not advance.
        await transcript.prependOlder([m1, m2], warmReplies: false)
        #expect(transcript.revision == 3 && transcript.tailRevision == 2)
        #expect(transcript.lines.map(\.id) == ["m1", "steps:m2", "m5"])
        guard case .steps(id: "m2", let mergedSteps) = transcript.lines[1] else {
            Issue.record("expected merged steps"); return
        }
        #expect(mergedSteps.count == 3)
        #expect(PersonalAgentOpenState.isRunOpen(mergedSteps, in: openTools), "run stays open after front merge")
        #expect(PersonalAgentOpenState.isStepOpen(mergedSteps[1], in: openTools), "opened step stays open after front merge")

        // Stale snapshot with an older revision is ignored.
        let stale = PersonalAgentTranscriptSnapshot(
            revision: 1, lines: [], messageCount: 0, keptEarlier: false, tailGrew: true, changed: true
        )
        transcript.publish(stale)
        #expect(transcript.revision == 3 && transcript.lines.count == 3)
    }

    @Test func fiveThousandMessageConversationUpdatesIncrementally() async throws {
        var history: [PersonalAgentMessage] = []
        history.reserveCapacity(5001)
        for i in 0 ..< 5000 {
            history.append(try makeMessage(id: "m\(i)", pos: i + 1, kind: i % 6))
        }
        let nextMessage = try makeMessage(id: "m5000", pos: 5001, kind: 2, variant: 1)

        let transcript = PersonalAgentTranscript()
        _ = await transcript.applyLatest(history, warmReplies: false)
        #expect(transcript.revision == 1 && transcript.messageCount == 5000)

        let tailPage = Array(history.suffix(29)) + [nextMessage]
        let start = ContinuousClock.now
        _ = await transcript.applyLatest(tailPage, warmReplies: false)
        let elapsed = start.duration(to: .now)
        let ms = Double(elapsed.components.seconds) * 1000 + Double(elapsed.components.attoseconds) / 1e15
        print("PERF-41747 simulator 5000+1 applyLatest total=\(String(format: "%.3f", ms))ms lines=\(transcript.lines.count)")

        #expect(transcript.revision == 2 && transcript.messageCount == 5001)
        #expect(transcript.lines == PersonalAgentLine.lines(of: history + [nextMessage]))

        // Duplicate reload of the same tail does not advance revision.
        _ = await transcript.applyLatest(tailPage, warmReplies: false)
        #expect(transcript.revision == 2)
    }
}
