import Foundation
import PersonaWire
import Testing
@testable import Persona

/// The front lane (#52083): a message to the busy main conversation that Persona answered beside it, or handed to a
/// direction's lead. It is in no transcript, so the feed's receipt is its one copy, and the app must neither keep its
/// bubble nor send it twice.
@MainActor
struct FrontLaneTests {
    private let key = SessionKey(machineID: "m", sessionID: "main")
    private let path = "/api/v1/sessions/m/main/messages"

    private func settings(_ extra: String = #","front_lane":true"#, main: String = "main") throws -> APIClient.AssistantState {
        let json = #"{"machine_id":"m","launcher":"claude","cwd":"/","conversations":[],"main":"\#(main)"\#(extra)}"#
        return try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(json.utf8))
    }

    private func fixture(_ extra: String = #","front_lane":true"#, main: String = "main", assistant: Bool = true,
                         reply: String = #"{"ok":true,"front_lane":"answer"}"#) throws -> (AppModel, FakeHub) {
        let hub = FakeHub()
        hub.on("POST", path, json: reply)
        let app = AppModel(stateFolder: URL.temporaryDirectory.appending(path: "front-lane-" + UUID().uuidString))
        app.forgetRestoredForTests()
        app.apiForTests = hub.client
        app.assistantSettingsSaved(try settings(extra, main: main))
        let json = #"{"machine_id":"m","session_id":"main","status":"working","assistant":\#(assistant)}"#
        app.applySessions([key.machineRef: [try JSON.decoder.decode(Session.self, from: Data(json.utf8))]])
        return (app, hub)
    }

    private func bodies(_ hub: FakeHub) throws -> [[String: Any]] {
        try hub.sent("POST", path).map { post in
            // Two steps: one #require inside another does not compile.
            let body = try #require(post.body)
            return try #require(try JSONSerialization.jsonObject(with: body) as? [String: Any])
        }
    }

    private func notice(_ frontLane: String, id: String = "n1") throws -> FeedItem {
        let json = #"{"id":"\#(id)","conversation":"main","at":"2026-12-31T10:00:00Z","kind":"notice","body":{"text":"For an older app","front_lane":\#(frontLane)}}"#
        return try JSON.decoder.decode(FeedItem.self, from: Data(json.utf8))
    }

    private func typed(_ app: AppModel, _ text: String = "When is the dentist?") throws -> PendingMessage {
        #expect(app.sendNow(key, text: text, isOwnerComposer: true))
        return try #require(app.chat(key).pending.last)
    }

    // MARK: The receipt

    @Test func theNoticeCarriesTheMessageAndWhatBecameOfIt() throws {
        let answered = try #require(try notice(#"{"client_msg_id":"A1","said":"When is the dentist?","answer":"**Friday** at 3"}"#).frontLane)
        #expect(answered.clientMsgID == "A1" && answered.said == "When is the dentist?" && answered.answer == "**Friday** at 3")
        #expect(answered.lead == nil && answered.part == nil && !answered.canTakeBack)

        let handed = try #require(try notice(#"{"client_msg_id":"A2","part":1,"said":"Move the button up","answer":"","lead":{"id":"lead-1","title":"Web","state":"waiting","waits":"busy"}}"#).frontLane)
        #expect(handed.part == 1 && handed.lead == FrontLaneReceipt.Lead(id: "lead-1", title: "Web", state: .waiting, waits: .busy))
        #expect(handed.canTakeBack)

        // Part 0 is the message itself, as the web reads it.
        #expect(try notice(#"{"client_msg_id":"A3","part":0,"said":"x","answer":"y"}"#).frontLane?.part == nil)
        // `waits` only says why it waits.
        #expect(try notice(#"{"client_msg_id":"A4","said":"x","lead":{"id":"l","title":"Web","state":"handed","waits":"busy"}}"#).frontLane?.lead?.waits == nil)
    }

    @Test func anUnknownLeadStateNamesTheLeadAndOffersNothing() throws {
        let receipt = try #require(try notice(#"{"client_msg_id":"A1","said":"x","lead":{"id":"lead-1","title":"Web","state":"escalated","waits":"offline"}}"#).frontLane)
        let lead = try #require(receipt.lead)
        #expect(lead.state == nil && lead.waits == nil && !receipt.canTakeBack)
        #expect(FrontLaneLeadRow.status(lead) == nil)
        #expect(FrontLaneLeadRow.words(lead) == String(localized: "Handed to \("Web")"))
        // Forgotten hand-overs send no state at all.
        let forgotten = try #require(try notice(#"{"client_msg_id":"A1","said":"x","lead":{"id":"lead-1","title":"Web"}}"#).frontLane?.lead)
        #expect(forgotten.state == nil && FrontLaneLeadRow.status(forgotten) == nil)
    }

    @Test func everyKnownLeadStateHasItsWords() throws {
        func lead(_ state: FrontLaneReceipt.Lead.State, _ waits: FrontLaneReceipt.Lead.Wait? = nil) -> FrontLaneReceipt.Lead {
            FrontLaneReceipt.Lead(id: "lead-1", title: "Web", state: state, waits: waits)
        }
        #expect(FrontLaneLeadRow.status(lead(.waiting)) == String(localized: "waiting for it to start"))
        #expect(FrontLaneLeadRow.status(lead(.waiting, .busy)) == String(localized: "it is working and takes this next"))
        #expect(FrontLaneLeadRow.status(lead(.waiting, .offline)) == String(localized: "its computer is offline"))
        #expect(FrontLaneLeadRow.status(lead(.handed)) == String(localized: "working on it, the result comes back here"))
        #expect(FrontLaneLeadRow.status(lead(.answered)) == String(localized: "the result is in this chat"))
        #expect(FrontLaneLeadRow.status(lead(.refused)) == String(localized: "it could not take this, so Persona has it"))
        #expect(FrontLaneLeadRow.status(lead(.returned)) == nil, "a returned message has a line of its own")
        #expect(FrontLaneLeadRow.words(lead(.handed)).hasPrefix(String(localized: "Handed to \("Web")") + " · "))
    }

    @Test func anOlderHubsNoticeIsStillALine() throws {
        let json = #"[{"id":"n1","conversation":"main","at":"2026-12-31T10:00:00Z","kind":"notice","body":{"text":"Routines run again"}},{"id":"n2","conversation":"main","at":"2026-12-31T10:00:01Z","kind":"notice","body":{"text":"Both, for an older app","front_lane":{"client_msg_id":"A1","said":"x"}}},{"id":"n3","conversation":"main","at":"2026-12-31T10:00:02Z","kind":"routed","body":{"text":"x","front_lane":{"client_msg_id":"A1","said":"x","answer":"y"}}}]"#
        let list = try JSON.decoder.decode([FeedItem].self, from: Data(json.utf8))
        #expect(list[0].frontLane == nil && list[0].noticeText == "Routines run again")
        #expect(list[1].frontLane == nil && list[1].noticeText != nil, "neither an answer nor a lead: the hub's own line")
        #expect(list[2].frontLane == nil, "only a notice carries a receipt")
    }

    // MARK: The send's answer

    @Test func onlyAnAnswerSaysThatTheMessageWasTaken() throws {
        func reply(_ json: String) throws -> APIClient.SendReply { try JSON.decoder.decode(APIClient.SendReply.self, from: Data(json.utf8)) }
        #expect(try reply(#"{"ok":true,"front_lane":"answer"}"#).answeredBeside)
        #expect(try !reply(#"{"ok":true}"#).answeredBeside, "a bare receipt is an ordinary send")
        #expect(try !reply(#"{"ok":true,"front_lane":"later"}"#).answeredBeside, "an answer this build does not know takes nothing away")
        let kept = try reply(#"{"delivered":"later"}"#)
        #expect(kept.kept && !kept.answeredBeside)
        #expect(!APIClient.SendReply().answeredBeside, "what an answer the app cannot read falls back to")
    }

    @Test func aTakenMessageLeavesWithNoErrorNoRetryAndNoCopy() async throws {
        let (app, hub) = try fixture()
        let pending = try typed(app)
        #expect(pending.frontLane == true && pending.frontLaneFollows == nil)
        let outcome = await app.sendPending(key, pending)
        #expect(outcome == .taken)
        #expect(app.chat(key).pending.isEmpty && app.echoed[key] == nil, "the feed's receipt is its one copy")
        #expect(app.toast == nil)
        #expect(app.settleSend(key, pending.id, outcome) == nil)
        #expect(app.chat(key).pending.isEmpty)
        #expect(hub.sent("POST", path).count == 1)
        #expect(hub.sent("POST", path).first?.headers["X-Persona-Features"] == "front_lane")
        #expect(app.chat(key).sendFeedback?.phase != .processing)
    }

    @Test func anOrdinaryAnswerIsStillAnOrdinarySend() async throws {
        let (app, hub) = try fixture(reply: #"{"ok":true}"#)
        let pending = try typed(app)
        #expect(await app.sendPending(key, pending) == .sent)
        #expect(app.chat(key).pending.map(\.id) == [pending.id], "its bubble waits for the transcript's copy")
        #expect(hub.sent("POST", path).first?.headers["X-Persona-Features"] == "front_lane")
    }

    // MARK: Who declares it

    @Test(arguments: [
        #","front_lane":false"#, // the switch is off
        "", // an older manager: neither the field nor the feature
        #","front_lane":null"#, // never chosen, and no channel turned it on
        #","front_lane":true,"features":[{"id":"front_lane","effective":false}]"#, // the manager decided against it
    ])
    func offOrOlderChangesNothing(_ extra: String) async throws {
        let (app, hub) = try fixture(extra, reply: #"{"ok":true}"#)
        let first = try typed(app, "One")
        let second = try typed(app, "Two")
        #expect(first.frontLane == nil && second.frontLane == nil && second.frontLaneFollows == nil)
        #expect(await app.sendPending(key, second) == .sent)
        let post = try #require(hub.sent("POST", path).first)
        #expect(post.headers["X-Persona-Features"] == nil)
        let body = try #require(try bodies(hub).first)
        #expect(Set(body.keys).isDisjoint(with: ["front_lane_follows", "front_lane_back", "front_lane_back_part"]))
    }

    @Test func theManagersDecisionTurnsItOn() throws {
        let (app, _) = try fixture(#","front_lane":null,"features":[{"id":"front_lane","effective":true}]"#)
        #expect(app.frontLaneOffered(key))
        #expect(try typed(app).frontLane == true)
    }

    @Test func onlyTheOwnersComposerInTheMainConversationDeclaresIt() async throws {
        let (app, hub) = try fixture(reply: #"{"ok":true}"#)
        // Written by the app, a card's button, or another conversation: never answered beside it.
        #expect(app.sendNow(key, text: "Continue"))
        #expect(app.sendNow(key, text: "Prep for the 3pm", via: .card, isOwnerComposer: true))
        #expect(app.chat(key).pending.allSatisfy { $0.frontLane == nil && $0.frontLaneFollows == nil })
        for message in app.chat(key).pending { #expect(await app.sendPending(key, message) == .sent) }
        #expect(hub.sent("POST", path).allSatisfy { $0.headers["X-Persona-Features"] == nil })

        let (other, _) = try fixture(main: "another")
        #expect(!other.frontLaneOffered(key), "not the main conversation")
        #expect(try typed(other).frontLane == nil)

        let (agent, _) = try fixture(assistant: false)
        #expect(!agent.frontLaneOffered(key), "an Agent's chat draws no feed")
        #expect(try typed(agent).frontLane == nil)
    }

    @Test func aMarkIsNotEnoughWithoutAPageThatShowsTheReceipt() throws {
        var message = PendingMessage(text: "x", images: [])
        message.frontLane = true
        let row = { (assistant: Bool) in
            try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"m","session_id":"main","status":"idle","assistant":\#(assistant)}"#.utf8))
        }
        #expect(AppModel.declaresFrontLane(message, to: try row(true)))
        #expect(!AppModel.declaresFrontLane(message, to: try row(false)))
        message.via = .intent
        #expect(!AppModel.declaresFrontLane(message, to: try row(true)), "Siri's and a Shortcut's are not typed in the app")
        message.via = nil
        message.frontLane = nil
        #expect(!AppModel.declaresFrontLane(message, to: try row(true)))
        message.frontLaneBack = "A1"
        #expect(AppModel.declaresFrontLane(message, to: try row(true)), "taking one back is offered by the receipt itself")
    }

    @Test func everyOtherSenderDeclaresNothing() async throws {
        // The watch, the share sheet, Siri, a notification's reply and calls send through `send`, which declares nothing.
        let hub = FakeHub()
        hub.on("POST", path, json: #"{"ok":true}"#)
        try await hub.client.send(key, text: "From the watch", clientMsgID: UUID().uuidString)
        try await hub.client.send(key, text: "Shared", clientMsgID: UUID().uuidString, via: .share)
        try await hub.client.send(key, text: "Asked", clientMsgID: UUID().uuidString, via: .intent)
        #expect(hub.sent("POST", path).count == 3)
        #expect(hub.sent("POST", path).allSatisfy { $0.headers["X-Persona-Features"] == nil })

        #expect(APIClient.sendFeatureHeaders(holdsAgentMessages: false, showsFrontLane: false).isEmpty)
        #expect(APIClient.sendFeatureHeaders(holdsAgentMessages: true, showsFrontLane: false) == ["X-Persona-Features": "agent_message_hold"])
        #expect(APIClient.sendFeatureHeaders(holdsAgentMessages: false, showsFrontLane: true) == ["X-Persona-Features": "front_lane"])
        #expect(APIClient.sendFeatureHeaders(holdsAgentMessages: true, showsFrontLane: true) == ["X-Persona-Features": "agent_message_hold, front_lane"])
    }

    // MARK: Messages written together

    @Test func aMessageFollowsTheOneWrittenLessThanTwoSecondsBefore() {
        var grouping = FrontLaneGrouping()
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        let a = UUID(), b = UUID(), c = UUID(), d = UUID()
        #expect(grouping.sentAfter(a, in: key, owner: "me", at: start) == nil)
        #expect(grouping.sentAfter(b, in: key, owner: "me", at: start.addingTimeInterval(1.5)) == a)
        #expect(grouping.sentAfter(c, in: key, owner: "me", at: start.addingTimeInterval(3.5)) == nil, "two seconds after b")
        #expect(grouping.sentAfter(d, in: key, owner: "me", at: start.addingTimeInterval(4)) == c)
        #expect(grouping.sentAfter(d, in: key, owner: "me", at: start.addingTimeInterval(4.25)) == nil, "a message never follows itself")
    }

    @Test func groupingStaysInOneConversationHubAndAccount() {
        var grouping = FrontLaneGrouping()
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        let first = UUID()
        #expect(grouping.sentAfter(first, in: key, owner: "me", at: start) == nil)
        let otherChat = SessionKey(machineID: "m", sessionID: "lead-1")
        let otherHub = SessionKey(group: "work", machineID: "m", sessionID: "main")
        #expect(grouping.sentAfter(UUID(), in: otherChat, owner: "me", at: start.addingTimeInterval(0.5)) == nil)
        #expect(grouping.sentAfter(UUID(), in: otherHub, owner: "me", at: start.addingTimeInterval(0.5)) == nil)
        #expect(grouping.sentAfter(UUID(), in: key, owner: "someone else", at: start.addingTimeInterval(1)) == nil)
        // The other account's message is now the conversation's newest: the first owner's next one follows nothing.
        #expect(grouping.sentAfter(UUID(), in: key, owner: "me", at: start.addingTimeInterval(1.5)) == nil)
        grouping.reset()
        #expect(grouping.sentAfter(UUID(), in: key, owner: "me", at: start.addingTimeInterval(1.6)) == nil)
    }

    @Test func theFollowedMessageGoesWithTheSendAndARenewedOneCarriesNone() async throws {
        let (app, hub) = try fixture(reply: #"{"ok":true}"#)
        let first = try typed(app, "Move the download button up")
        let second = try typed(app, "and make it blue")
        #expect(second.frontLaneFollows == first.id.uuidString)
        // The outbox keeps it: a retry under the same id must say the same (the hub's operation receipt).
        var restored = try JSON.decoder.decode(PendingMessage.self, from: JSON.encoder.encode(second))
        #expect(restored.frontLane == true && restored.frontLaneFollows == first.id.uuidString)
        #expect(await app.sendPending(key, restored) == .sent)
        let body = try #require(try bodies(hub).first)
        #expect(body["front_lane_follows"] as? String == first.id.uuidString)
        #expect(body["client_msg_id"] as? String == second.id.uuidString)
        #expect(hub.sent("POST", path).first?.headers["X-Persona-Features"] == "front_lane", "the restored message still declares it")
        // Sent again as a new message, it was not written right after anything.
        restored.renewAfterRefusal()
        #expect(restored.frontLaneFollows == nil && restored.frontLane == true)
    }

    // MARK: The feed

    @Test func theFeedNamesOnlyMessagesItShowsWhole() throws {
        let items = [
            try notice(#"{"client_msg_id":"A1","said":"x","answer":"y"}"#, id: "n1"),
            try notice(#"{"client_msg_id":"A2","part":1,"said":"x","answer":"y"}"#, id: "n2"),
            try notice(#"{"client_msg_id":"A3","said":"x","lead":{"id":"l","title":"Web","state":"waiting"}}"#, id: "n3"),
            try notice(#"{"client_msg_id":"A4","said":"x"}"#, id: "n4"),
        ]
        #expect(FrontLaneReceipt.wholeMessages(in: items) == ["A1", "A3"])
    }

    @Test(arguments: [PendingMessage.State.sending, .waiting, .failed, .sent])
    func theFeedsReceiptTakesTheBubbleWhenTheReplyNeverCame(_ state: PendingMessage.State) async throws {
        let (app, hub) = try fixture()
        var lost = PendingMessage(text: "When is the dentist?", images: [])
        lost.state = state
        lost.dispatched = true
        let other = PendingMessage(text: "Something else", images: [])
        app.chat(key).pending = [lost, other]
        app.frontLaneShown([lost.id.uuidString.lowercased()], in: "another conversation")
        #expect(app.chat(key).pending.count == 2)
        app.frontLaneShown([lost.id.uuidString.lowercased()], in: key.sessionID)
        #expect(app.chat(key).pending.map(\.id) == [other.id], "one copy: the feed's")
        // The reply comes after all, or the outbox asks again: nothing comes back and nothing is sent twice.
        #expect(app.settleSend(key, lost.id, .taken) == nil)
        #expect(app.chat(key).pending.map(\.id) == [other.id])
        #expect(hub.sent("POST", path).isEmpty)
    }

    /// Deleted while its reply was in doubt, then taken after all: Undo must not put a second copy beside the feed's.
    @Test func undoBringsNothingBackOnceTheFeedHasTheMessage() throws {
        let (app, _) = try fixture()
        let here = SessionKey(machineID: "m", sessionID: "front-lane-undo")
        var lost = PendingMessage(text: "When is the dentist?", images: [])
        lost.state = .failed
        app.undoDiscard(here, lost, at: 0)
        #expect(app.chat(here).pending.map(\.id) == [lost.id], "nothing has it yet: Undo works")

        app.chat(here).pending = []
        let json = #"{"id":"undo-\#(lost.id.uuidString)","conversation":"front-lane-undo","at":"2026-12-31T10:00:00Z","kind":"notice","body":{"text":"x","front_lane":{"client_msg_id":"\#(lost.id.uuidString.lowercased())","said":"When is the dentist?","answer":"Friday"}}}"#
        TasksStore.shared.received(try JSON.decoder.decode(FeedItem.self, from: Data(json.utf8)))
        defer { TasksStore.shared.forget() }
        app.undoDiscard(here, lost, at: 0)
        #expect(app.chat(here).pending.isEmpty)
    }

    @Test func theFeedsReceiptAlsoTakesAMessageWhoseWordsCameIn() throws {
        let (app, _) = try fixture()
        let message = PendingMessage(text: "When is the dentist?", images: [])
        app.echoed[key] = [message]
        app.frontLaneShown([message.id.uuidString], in: key.sessionID)
        #expect(app.echoed[key] == nil && app.chat(key).pending.isEmpty)
    }

    @Test func theReceiptBeforeTheReplyLeavesNoSecondCopy() async throws {
        let (app, hub) = try fixture()
        let pending = try typed(app)
        hub.on("POST", path) { _ in
            // The feed's notice reaches the app while the request is still out.
            app.frontLaneShown([pending.id.uuidString], in: self.key.sessionID)
            return Data(#"{"ok":true,"front_lane":"answer"}"#.utf8)
        }
        let outcome = await app.sendPending(key, pending)
        #expect(outcome == .taken && app.settleSend(key, pending.id, outcome) == nil)
        #expect(app.chat(key).pending.isEmpty && app.echoed[key] == nil && app.toast == nil)
        #expect(hub.sent("POST", path).count == 1)
    }

    // MARK: Send to Persona instead

    private func waiting(part: Int? = nil) -> FrontLaneReceipt {
        FrontLaneReceipt(clientMsgID: "A1", part: part, said: "Move the download button up",
                         lead: FrontLaneReceipt.Lead(id: "lead-1", title: "Web", state: .waiting, waits: .busy))
    }

    @Test func takingBackSendsTheSameWordsOnceAndAsksTheSameAfterARelaunch() async throws {
        let (app, hub) = try fixture(reply: #"{"ok":true}"#)
        let receipt = waiting(part: 1)
        #expect(app.takeBackFromLead(receipt, in: key))
        #expect(!app.takeBackFromLead(receipt, in: key), "a second tap sends nothing")
        #expect(app.isTakingBack(receipt, in: key) && !app.isTakingBack(waiting(), in: key))
        let queued = try #require(app.chat(key).pending.first)
        #expect(app.chat(key).pending.count == 1)
        #expect(queued.text == "Move the download button up" && queued.frontLaneBack == "A1" && queued.frontLaneBackPart == 1)
        #expect(queued.frontLane == nil && queued.frontLaneFollows == nil && queued.id.uuidString != "A1")

        // What the outbox wrote is what the next launch sends.
        let restored = try JSON.decoder.decode(PendingMessage.self, from: JSON.encoder.encode(queued))
        #expect(restored.frontLaneBack == "A1" && restored.frontLaneBackPart == 1)
        #expect(await app.sendPending(key, restored) == .sent)
        #expect(hub.requests.filter { $0.method == "POST" }.map(\.path) == [path], "never the resume or new-session path")
        let body = try #require(try bodies(hub).first)
        #expect(body["front_lane_back"] as? String == "A1" && body["front_lane_back_part"] as? Int == 1)
        #expect(body["text"] as? String == "Move the download button up")
        #expect(body["client_msg_id"] as? String == queued.id.uuidString)
        #expect(hub.sent("POST", path).first?.headers["X-Persona-Features"] == "front_lane")

        // A retry after a refusal goes under a new id and still asks the same.
        var again = restored
        again.renewAfterRefusal()
        #expect(again.frontLaneBack == "A1" && again.frontLaneBackPart == 1)
    }

    @Test func aWholeMessageTakenBackNamesNoPart() async throws {
        let (app, hub) = try fixture(reply: #"{"ok":true}"#)
        #expect(app.takeBackFromLead(waiting(), in: key))
        let queued = try #require(app.chat(key).pending.first)
        #expect(await app.sendPending(key, queued) == .sent)
        let body = try #require(try bodies(hub).first)
        #expect(body["front_lane_back"] as? String == "A1" && body["front_lane_back_part"] == nil)
    }

    @Test func aLeadThatHasItByNowKeepsItAndSaysSo() async throws {
        let (app, hub) = try fixture()
        #expect(app.takeBackFromLead(waiting(), in: key))
        let queued = try #require(app.chat(key).pending.first)
        #expect(await app.sendPending(key, queued) == .taken)
        #expect(app.toast?.message == String(localized: "The lead may have it already, so it stays there"))
        #expect(app.chat(key).pending.isEmpty, "its words stay with the lead: no bubble, no retry")
        #expect(hub.sent("POST", path).count == 1)
    }

    @Test func theReceiptLeavesItsWordsToTheOutgoingBubbleUntilThatBubbleGoes() async throws {
        // One visible copy: while the take-back waits in the outbox its bubble has the words, and the receipt draws
        // them again once that bubble went without the main conversation taking the message.
        let (app, _) = try fixture()
        let receipt = waiting()
        #expect(!app.isTakingBack(receipt, in: key))
        #expect(app.takeBackFromLead(receipt, in: key))
        #expect(app.isTakingBack(receipt, in: key))
        let queued = try #require(app.chat(key).pending.first)
        #expect(await app.sendPending(key, queued) == .taken, "the lead keeps it")
        #expect(!app.isTakingBack(receipt, in: key))

        // A try the owner deleted gives the words back too.
        #expect(app.takeBackFromLead(receipt, in: key))
        #expect(app.isTakingBack(receipt, in: key))
        app.chat(key).pending.removeAll()
        #expect(!app.isTakingBack(receipt, in: key))
    }

    @Test(arguments: [FrontLaneReceipt.Lead.State?.some(.handed), .some(.answered), .some(.returned), .some(.refused), nil])
    func onlyAWaitingMessageCanBeTakenBack(_ state: FrontLaneReceipt.Lead.State?) throws {
        let (app, hub) = try fixture()
        let receipt = FrontLaneReceipt(clientMsgID: "A1", said: "x", lead: FrontLaneReceipt.Lead(id: "lead-1", title: "Web", state: state, waits: nil))
        #expect(!receipt.canTakeBack && !app.takeBackFromLead(receipt, in: key))
        #expect(!app.takeBackFromLead(FrontLaneReceipt(clientMsgID: "A1", said: "x", answer: "y"), in: key))
        #expect(app.chat(key).pending.isEmpty && hub.sent("POST", path).isEmpty)
    }
}
