import Foundation
import PersonaWire
import Testing
import UIKit
@testable import Persona

/// The new-conversation page's call (#31254, docs/assistant/voice.md 6.14): where there is no conversation yet, the
/// composer's phone icon shows wherever the hub's voice extension takes a call; its tap says "Calling…" at once, asks the
/// hub's side and the microphone before anything is opened, opens the conversation with an empty first message (the
/// call-first start, with the page's picks and the main flag), moves the page to it and calls it there. The iPhone's is
/// a system call (`PersonaCalls.callOpening`), the iPad's the voice chat in the app (`StarterDialer`).
@MainActor @Suite(.serialized, .timeLimit(.minutes(1)))
struct StarterCallTests {
    nonisolated private static let voiceRunning = #"{"extensions":[{"id":"voice","name":"Voice","kind":"voice","status":"running"}]}"#
    nonisolated private static let voiceWaiting = #"{"extensions":[{"id":"voice","name":"Voice","kind":"voice","status":"needs_setup","needs_setup":["The realtime service's address and key"]}]}"#
    nonisolated private static let noVoice = #"{"extensions":[]}"#
    nonisolated private static let protocol2 = #"{"protocol":2,"features":["target","runs"]}"#
    nonisolated private static let opened = #"{"session":{"machine_id":"m1","session_id":"new-call-1","status":"idle","state":"idle","assistant":true}}"#

    /// A hub with `extensions`, its voice extension's /info (nil: none), and the call-first start answered by `start`.
    private func hub(extensions: String = Self.voiceRunning, info: String? = Self.protocol2,
                     start: FakeHub.Route? = nil) -> FakeHub {
        let fake = FakeHub()
        fake.on("GET", "/api/v1/extensions", json: extensions)
        if let info { fake.on("GET", "/api/v1/extensions/voice/info", json: info) }
        fake.on("POST", "/api/v1/assistant/conversations", start ?? { _ in Data(Self.opened.utf8) })
        return fake
    }

    private func client(_ fake: FakeHub, group: String) -> APIClient {
        var api = fake.client
        api.extensionsAPI = true
        api.group = group
        return api
    }

    private func body(_ request: LocalRequest?) -> [String: Any] {
        guard let data = request?.body, let json = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { return [:] }
        return json
    }

    private func waitUntil(_ condition: () -> Bool) async throws {
        let deadline = ContinuousClock.now.advanced(by: .seconds(5))
        while !condition(), ContinuousClock.now < deadline { await Task.yield() }
        try #require(condition())
    }

    // MARK: The phone icon

    /// The icon shows on the new-conversation page only where the hub's voice extension takes a call: one that runs,
    /// speaks protocol 2 and is set up. No voice extension, one not set up, an older one, a device that may only answer,
    /// and a hub not asked yet: none. A conversation's page without a conversation still offers none.
    @Test func theIconShowsWhereTheHubTakesACall() async {
        let cases: [(String, String?, Bool, String)] = [
            (Self.voiceRunning, Self.protocol2, true, "usable"),
            (Self.noVoice, nil, false, "no voice extension"),
            (Self.voiceWaiting, nil, false, "not set up"),
            (Self.voiceRunning, #"{"protocol":1}"#, false, "protocol 1"),
        ]
        for (extensions, info, offered, why) in cases {
            let group = "g-starter-icon-" + UUID().uuidString
            await VoiceSupport.shared.refresh(group: group, api: client(hub(extensions: extensions, info: info), group: group), platform: .phone)
            #expect(ConversationVoiceState.shared.offersStarterCall(group: group) == offered, "\(why)")
            #expect(VoiceSupport.shared.availability(for: nil, group: group) == .noConversation,
                    "without `opens` a page with no conversation offers none (\(why))")
            VoiceSupport.shared.forget(group: group)
        }
        let limited = FakeHub()
        limited.on("GET", "/api/v1/extensions", json: Self.voiceRunning)
        limited.on("GET", "/api/v1/extensions/voice/info") { _ in throw APIError(status: 403, message: "forbidden") }
        let group = "g-starter-limited-" + UUID().uuidString
        await VoiceSupport.shared.refresh(group: group, api: client(limited, group: group), platform: .phone)
        #expect(!ConversationVoiceState.shared.offersStarterCall(group: group), "a device that may only answer")
        VoiceSupport.shared.forget(group: group)
        #expect(!ConversationVoiceState.shared.offersStarterCall(group: "g-never-asked-" + UUID().uuidString), "not known yet")
    }

    /// What the icon says to VoiceOver: a call to the assistant on the iPhone, the voice chat in the app elsewhere.
    @Test func theIconsLabel() {
        let label = ConversationVoiceState.shared.starterIconLabel(group: "g")
        if PersonaCalls.shared.ownerCall?.phase.isLive == true { return }
        #expect(label == (VoiceEntry.placesSystemCall ? String(localized: "Call \(AppModel.shared.assistantShownName)")
                                                    : String(localized: "Start Voice Chat")))
    }

    /// Persona's own new conversation has the icon (`ShellHome` on the iPhone, `AssistantHome` on the iPad, both its
    /// main page before there is a main conversation); Health's and a space's starters pass no call and have none.
    @Test func onlyPersonasNewConversationHasTheIcon() throws {
        let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let page = try String(contentsOf: apple.appending(path: "Persona/Views/Assistant/AssistantView.swift"), encoding: .utf8)
        #expect(page.components(separatedBy: "call: starterCall)").count - 1 == 2, "ShellHome and AssistantHome")
        #expect(page.contains("voice: voiceEntry, voiceLabel: call.flatMap { model.voice?.starterIconLabel(group: $0.group) }"))
        #expect(page.contains("guard !disabled, let call, let voice = model.voice, voice.offersStarterCall(group: call.group) else { return nil }"))
        let shell = try String(contentsOf: apple.appending(path: "Persona/Views/Shell/ShellHome.swift"), encoding: .utf8)
        #expect(shell.contains("offersClear: cleared && pending == nil, call: call, send: send)"))
        for path in ["Modules/Health/HealthView.swift", "Persona/Views/Spaces/SpaceHomeView.swift"] {
            let other = try String(contentsOf: apple.appending(path: path), encoding: .utf8)
            #expect(other.contains("StarterComposer(") && !other.contains("StarterCall("), "\(path)")
        }
    }

    // MARK: The call-first start

    /// The page's start with nothing sent: an empty first message and no images, with the page's picks, `main` only on
    /// the main page before there is a main conversation, and the start's op id on a hub that keeps receipts.
    @Test func theCallFirstStartSendsAnEmptyFirstMessage() async throws {
        let fake = hub()
        let api = client(fake, group: "g-start")
        let choice = FailedStart.Choice(launcher: "codex", model: "gpt-5", effort: "high", permissionMode: "plan", main: true)
        let s = try await StarterCall.start(api: api, choice: choice, receipts: false)
        #expect(s.key == SessionKey(group: "g-start", machineID: "m1", sessionID: "new-call-1"))
        let sent = body(fake.sent("POST", "/api/v1/assistant/conversations").last)
        #expect(sent["prompt"] as? String == "")
        #expect(sent["images"] == nil)
        #expect(sent["main"] as? Bool == true)
        #expect(sent["launcher"] as? String == "codex" && sent["model"] as? String == "gpt-5")
        #expect(sent["effort"] as? String == "high" && sent["permission_mode"] as? String == "plan")

        _ = try await StarterCall.start(api: api, choice: .init(launcher: nil, model: nil, effort: nil, permissionMode: nil, main: false),
                                        receipts: true)
        let plain = fake.sent("POST", "/api/v1/assistant/conversations").last
        #expect(body(plain)["main"] == nil, "a new conversation beside the main one")
        #expect(body(plain)["prompt"] as? String == "")
        #expect(plain?.headers.keys.contains { $0.lowercased() == "x-persona-op-id" } == true, "the durable start's id")
    }

    // MARK: The iPhone: a system call that opens its conversation

    /// Places a call from the new-conversation page on `fake` (`PersonaCalls.callOpening`'s path), the microphone allowed
    /// unless `microphone` says no, recording what the page saw.
    private final class PageSide {
        var opened = 0
        var shown: [SessionKey] = []
        var callingWhenOpened = false
    }

    private func callFromStarter(_ fake: FakeHub, rig: CallRig, page: PageSide, microphone: Bool = true,
                                 whileOpening: (@MainActor () async -> Void)? = nil) async -> String {
        let group = "g-starter-call-" + UUID().uuidString
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "starter-call-" + UUID().uuidString))
        model.forgetRestoredForTests()
        let api = client(fake, group: group)
        model.apiForTests = api
        let starter = StarterCall(group: group, open: {
            page.opened += 1
            page.callingWhenOpened = rig.calls.presented && rig.calls.ownerCall?.phase.isLive == true
            await whileOpening?()
            let s = try await StarterCall.start(api: api, choice: .init(launcher: nil, model: nil, effort: nil, permissionMode: nil, main: true),
                                                receipts: false)
            model.adopt(s)
            return s.key
        }, show: { page.shown.append($0) })
        await rig.calls.call(nil, group: group, origin: .app, opening: starter, model: model, routeTimeout: .seconds(5),
                             micPermission: { microphone })
        return group
    }

    /// "Calling…" is up before the conversation opens; the conversation is opened (an empty first message, `main` on the
    /// main page), the page moves to it, and the call is placed to it: its engine bound to that conversation.
    @Test func theCallOpensItsConversationAndCallsIt() async throws {
        let fake = hub()
        let rig = CallRig()
        let page = PageSide()
        let group = await callFromStarter(fake, rig: rig, page: page)
        defer { VoiceSupport.shared.forget(group: group) }

        let key = SessionKey(group: group, machineID: "m1", sessionID: "new-call-1")
        #expect(page.opened == 1 && page.callingWhenOpened, "Calling… before the conversation opened")
        #expect(page.shown == [key], "the page moved to the conversation")
        let sent = body(fake.sent("POST", "/api/v1/assistant/conversations").last)
        #expect(sent["prompt"] as? String == "" && sent["main"] as? Bool == true)
        let call = try #require(rig.calls.ownerCall)
        #expect(call.phase.isLive && rig.calls.refusal == nil)
        #expect((call.engine as? OwnerCallEngine)?.key == key, "the call is the opened conversation's")
        #expect(rig.calls.isOwnerCallConversation(key))
        #expect(rig.system.starts.count == 1, "the system was asked to start it")
    }

    /// The hub's side is asked before anything is opened: no voice extension, or one not set up, refuses the call with
    /// the composer's note, and no conversation is opened. So does a microphone that is not allowed.
    @Test(arguments: [Self.noVoice, Self.voiceWaiting])
    func nothingIsOpenedWhenTheHubTakesNoCall(extensions: String) async throws {
        let fake = hub(extensions: extensions, info: nil)
        let rig = CallRig()
        let page = PageSide()
        let group = await callFromStarter(fake, rig: rig, page: page)
        defer { VoiceSupport.shared.forget(group: group) }

        #expect(page.opened == 0 && page.shown.isEmpty)
        #expect(fake.sent("POST", "/api/v1/assistant/conversations").isEmpty)
        #expect(rig.calls.ownerCall?.phase == .ended(.failed) && rig.system.starts.isEmpty)
        let availability = VoiceSupport.shared.extensionAvailability(group: group)
        #expect(rig.calls.refusal == VoiceSupport.shared.unavailableNote(availability, group: group))
    }

    @Test func nothingIsOpenedWithoutTheMicrophone() async throws {
        let fake = hub()
        let rig = CallRig()
        let page = PageSide()
        let group = await callFromStarter(fake, rig: rig, page: page, microphone: false)
        defer { VoiceSupport.shared.forget(group: group) }

        #expect(page.opened == 0 && fake.sent("POST", "/api/v1/assistant/conversations").isEmpty)
        #expect(rig.calls.refusal == PersonaCalls.microphoneNote && rig.system.starts.isEmpty)
    }

    /// A start that fails ends "Calling…" with "Couldn't open the conversation" and the hub's words; nothing is placed
    /// and the page stays.
    @Test func aFailedStartEndsTheCallWithItsWords() async throws {
        let refused = APIError(status: 502, message: "The assistant didn't answer")
        let fake = hub(start: { _ in throw refused })
        let rig = CallRig()
        let page = PageSide()
        let group = await callFromStarter(fake, rig: rig, page: page)
        defer { VoiceSupport.shared.forget(group: group) }

        #expect(page.opened == 1 && page.shown.isEmpty)
        #expect(rig.calls.ownerCall?.phase == .ended(.failed) && rig.system.starts.isEmpty)
        let note = try #require(rig.calls.refusal)
        #expect(note == VoiceUnavailableNote.notOpened(refused.shown))
        #expect(note.title == String(localized: "Couldn’t open the conversation"))
    }

    /// Hung up while the conversation opens: the page stays where it was and nothing is called (the conversation the
    /// hub opened anyway is listed, empty).
    @Test func aHangUpWhileItOpensCallsNothing() async throws {
        let fake = hub()
        let rig = CallRig()
        let page = PageSide()
        let group = await callFromStarter(fake, rig: rig, page: page, whileOpening: { rig.calls.hangUp() })
        defer { VoiceSupport.shared.forget(group: group) }

        #expect(page.opened == 1 && page.shown.isEmpty, "the page stays")
        #expect(rig.system.starts.isEmpty && !(rig.calls.ownerCall?.phase.isLive ?? false))
        #expect(rig.calls.refusal == nil, "a hang-up is no refusal")
    }

    // MARK: The iPad: "Calling…" in the composer's place, then the voice chat in the app

    /// What the iPad's flow did, by the deps it was given.
    private final class DialerRecord {
        var phases: [StarterDialer.Phase?] = []
        var opened = 0
        var availability: VoiceAvailability = .available(extensionID: "voice")
        var started: [SessionKey] = []
        var said: [(SessionKey, VoiceUnavailableNote)] = []
        var startNote: VoiceUnavailableNote?
        var shown: [SessionKey] = []
    }

    private func dialer(_ record: DialerRecord, sleep: @escaping @Sendable (Duration) async -> Void = { _ in }) -> StarterDialer {
        StarterDialer(deps: .init(check: { _ in record.availability },
                                  note: { availability, _ in VoiceUnavailableNote.make(availability, extensionID: "voice") },
                                  start: { key, _ in
                                      record.started.append(key)
                                      return record.startNote
                                  },
                                  sayInConversation: { record.said.append(($0, $1)) },
                                  sleep: sleep))
    }

    private static let key = SessionKey(group: "g-pad", machineID: "m1", sessionID: "new-call-1")

    /// "Calling…" at once, "Still opening the conversation…" after its wait, then the page moves to the conversation and
    /// the voice chat starts there; the row goes.
    @Test func theIPadsRowCallsThenTheVoiceChatTakesOver() async throws {
        let record = DialerRecord()
        // The wait for the slow line: a few turns of the main actor, so it comes while the conversation opens.
        let dialer = dialer(record, sleep: { _ in for _ in 0..<20 { await Task.yield() } })
        let starter = StarterCall(group: "g-pad", open: {
            record.phases.append(dialer.dialing["g-pad"])
            try await self.waitUntil { dialer.dialing["g-pad"] == .slow }
            record.phases.append(dialer.dialing["g-pad"])
            return Self.key
        }, show: { record.shown.append($0) })
        await dialer.call(starter)
        #expect(record.phases == [.opening, .slow])
        #expect(record.shown == [Self.key] && record.started == [Self.key])
        #expect(dialer.dialing["g-pad"] == nil && dialer.notes["g-pad"] == nil)
        #expect(StarterDialer.slowAfter == .seconds(8))
    }

    /// The hub takes no call: the row goes with the voice alert's note, nothing opened. A failed start: "Couldn't open the
    /// conversation". A refusal the voice chat says once the page moved is said on the conversation's page.
    @Test func theIPadsRowEndsWithWhy() async throws {
        let record = DialerRecord()
        record.availability = .noExtension
        let dialer = dialer(record, sleep: { _ in try? await Task.sleep(for: .seconds(60)) })
        await dialer.call(StarterCall(group: "g-pad", open: {
            record.opened += 1
            return Self.key
        }, show: { record.shown.append($0) }))
        #expect(record.opened == 0 && dialer.dialing["g-pad"] == nil)
        #expect(dialer.notes["g-pad"] == VoiceUnavailableNote.make(.noExtension, extensionID: "voice"))

        record.availability = .available(extensionID: "voice")
        let refused = APIError(status: 409, message: "No computer to run on")
        await dialer.call(StarterCall(group: "g-pad", open: { throw refused }, show: { record.shown.append($0) }))
        #expect(dialer.notes["g-pad"] == .notOpened(refused.shown) && dialer.dialing["g-pad"] == nil)
        #expect(record.shown.isEmpty && record.started.isEmpty)

        record.startNote = .urgentCall
        await dialer.call(StarterCall(group: "g-pad", open: { Self.key }, show: { record.shown.append($0) }))
        #expect(dialer.notes["g-pad"] == nil, "a new call clears the last note")
        #expect(record.said.map(\.0) == [Self.key] && record.said.first?.1 == .urgentCall, "said on the conversation's page")
    }

    /// Hang Up while it opens: the row goes, the page stays where it is and nothing is called.
    @Test func theIPadsHangUpLeavesThePage() async throws {
        let record = DialerRecord()
        let dialer = dialer(record, sleep: { _ in try? await Task.sleep(for: .seconds(60)) })
        await dialer.call(StarterCall(group: "g-pad", open: {
            dialer.cancel(group: "g-pad")
            return Self.key
        }, show: { record.shown.append($0) }))
        #expect(dialer.dialing["g-pad"] == nil && dialer.notes["g-pad"] == nil)
        #expect(record.shown.isEmpty && record.started.isEmpty)
    }
}
