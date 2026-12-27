#if os(iOS)
import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct DirectionHandoffTests {
    private let source = SessionKey(machineID: "computer", sessionID: "source")
    private let path = "/api/v1/assistant/directions/source/handoff"
    private let assistant = "/api/v1/assistant"
    private let accepted = """
    {"ok":true,"old_conversation_id":"source","new_conversation_id":"destination","machine_id":"laptop",
     "carried":false,"archived":true,"transferred_todos":3}
    """

    private func snapshot(leaders: [String], manager: String = "selected", extra: String = "") -> String {
        let keys = leaders.map { "\"\($0)\"" }.joined(separator: ",")
        return """
        {"machine_id":"computer","launcher":"default","cwd":"/","manager":"\(manager)","main":"main",
         "leaders":[\(keys)],"conversations":[
         {"machine_id":"computer","session_id":"source","assistant":true,"cwd":"/","title":"Draft","status":"idle","state":"idle"},
         {"machine_id":"laptop","session_id":"destination","assistant":true,"cwd":"/","title":"Next steps","status":"idle","state":"idle"}
         \(extra)]}
        """
    }

    private func flow(_ api: APIClient) -> DirectionHandoffFlow {
        DirectionHandoffFlow(
            scope: DirectionHandoffScope(source: source, manager: "selected", owner: "selected", config: api.config),
            title: "Planning"
        )
    }

    private func body(_ hub: FakeHub) throws -> [String: String] {
        let request = try #require(hub.sent("POST", path).first)
        #expect(request.headers[APIClient.managerHeader] == "selected")
        let data = try #require(request.body)
        return try #require(JSONSerialization.jsonObject(with: data) as? [String: String])
    }

    @Test func reviewFreezesChoicesAndChangesNothingUntilConfirmation() async throws {
        let hub = FakeHub()
        hub.on("POST", path, json: accepted)
        let api = hub.client.showing("selected")
        let model = flow(api)
        model.draft.prompt = "  Continue here.  "
        model.review()
        #expect(hub.sent("POST", path).isEmpty)
        model.edit()
        #expect(model.draft.prompt == "  Continue here.  ")
        model.draft.carryContext = false
        model.review()
        model.draft.prompt = "A later edit"
        model.draft.archiveSource = false
        await model.submit(api: api) { true }
        #expect(model.phase == .received)
        #expect(model.receipt?.transferredTodos == 3)
        #expect(model.receipt?.carried == false)
        #expect(model.confirmedTarget == nil)
        #expect(try body(hub) == ["prompt": "Continue here.", "old_conversation": "archive", "carry": "none"])
        await model.submit(api: api) { true }
        #expect(hub.sent("POST", path).count == 1)
    }

    @Test func existingChatMustBeAnUnambiguousLiveChoice() async throws {
        let hub = FakeHub()
        let api = hub.client.showing("selected")
        let model = flow(api)
        let additional = """
        ,{"session_id":"main","assistant":true,"machine_id":"computer","title":"Main","cwd":"/","status":"idle","state":"idle"}
        ,{"session_id":"other","assistant":true,"machine_id":"computer","title":"Other assistant","manager":"other","cwd":"/","status":"idle","state":"idle"}
        ,{"session_id":"gone","assistant":true,"machine_id":"computer","title":"Archived","archived":true,"cwd":"/","status":"idle","state":"idle"}
        ,{"session_id":"guest","assistant":true,"machine_id":"computer","title":"Guest","guest":true,"cwd":"/","status":"idle","state":"idle"}
        ,{"session_id":"side","assistant":true,"machine_id":"computer","title":"Aside","origin":"aside","cwd":"/","status":"idle","state":"idle"}
        ,{"session_id":"duplicate","assistant":true,"machine_id":"computer","title":"One","cwd":"/","status":"idle","state":"idle"}
        ,{"session_id":"duplicate","assistant":true,"machine_id":"laptop","title":"Two","cwd":"/","status":"idle","state":"idle"}
        """
        hub.on("GET", assistant, json: snapshot(leaders: ["source"], extra: additional))
        hub.on("POST", path, json: accepted)
        model.draft.prompt = "Only for a fresh chat"
        model.draft.destination = .existing
        model.review()
        #expect(model.phase == .editing)
        await model.loadDestinations(api: api) { true }
        #expect(model.visibleDestinations.map(\.key.sessionID) == ["destination"])
        model.query = "Absent"
        #expect(model.visibleDestinations.isEmpty)
        model.query = "next"
        let choice = try #require(model.visibleDestinations.first)
        model.draft.target = choice
        model.draft.archiveSource = false
        model.review()
        await model.submit(api: api) { true }
        let data = try body(hub)
        #expect(data == ["target_conversation_id": "destination", "old_conversation": "keep", "carry": "summary"])
        #expect(hub.sent("GET", assistant).first?.headers[APIClient.managerHeader] == "selected")
    }

    @Test func successfulWriteAndLateDestinationAreSeparate() async throws {
        let hub = FakeHub()
        hub.on("POST", path, json: accepted)
        let api = hub.client.showing("selected")
        let model = flow(api)
        model.review()
        await model.submit(api: api) { true }
        for invalid in [snapshot(leaders: ["source"]), snapshot(leaders: ["destination"], manager: "other"),
                        snapshot(leaders: ["source", "destination"])] {
            hub.on("GET", assistant, json: invalid)
            await model.check(api: api) { true }
            #expect(model.phase == .received)
            #expect(model.receipt?.archived == true)
            #expect(model.confirmedTarget == nil)
        }
        hub.on("GET", assistant, json: snapshot(leaders: ["destination"]))
        await model.check(api: api) { true }
        #expect(model.confirmedTarget == SessionKey(machineID: "laptop", sessionID: "destination"))
        #expect(hub.sent("POST", path).count == 1)
    }

    @Test func uncertainReplyNeverReplaysOrGuessesDestination() async {
        for reply in ["{}", #"{"ok":true}"#, "timeout"] {
            let hub = FakeHub()
            let api = hub.client.showing("selected")
            if reply == "timeout" {
                hub.on("POST", path) { _ in throw URLError(.timedOut) }
            } else {
                hub.on("POST", path, json: reply)
            }
            let model = flow(api)
            model.review()
            await model.submit(api: api) { true }
            #expect(model.phase == .uncertain)
            hub.on("GET", assistant, json: snapshot(leaders: ["source"]))
            await model.check(api: api) { true }
            #expect(model.phase == .uncertain)
            model.review()
            await model.submit(api: api) { true }
            hub.on("GET", assistant, json: snapshot(leaders: ["destination"]))
            await model.check(api: api) { true }
            #expect(model.phase == .movedElsewhere)
            #expect(model.confirmedTarget == nil)
            #expect(hub.sent("POST", path).count == 1)
        }
    }

    @Test func switchingAssistantOrConnectionInvalidatesTheReview() async {
        let hub = FakeHub()
        let api = hub.client.showing("selected")
        for (client, current) in [(hub.client.showing("other"), true), (api, false),
                                  (FakeHub(url: "https://example.invalid").client.showing("selected"), true)] {
            let model = flow(api)
            model.review()
            await model.submit(api: client) { current }
            #expect(model.phase == .unavailable)
            #expect(model.failure == .changedAssistant)
        }
        #expect(hub.sent("POST", path).isEmpty)
    }

    @Test func refusalKeepsTheDraftAndNeverBecomesASuccess() async {
        for code in [400, 403, 404, 405, 409, 503] {
            let hub = FakeHub()
            hub.on("POST", path) { _ in throw APIError(status: code, message: "Refused") }
            let api = hub.client.showing("selected")
            let model = flow(api)
            model.draft.prompt = "Keep this draft"
            model.review()
            await model.submit(api: api) { true }
            #expect(model.draft.prompt == "Keep this draft")
            #expect(model.receipt == nil)
            #expect(model.confirmedTarget == nil)
            #expect(model.failure != nil)
            switch code {
            case 400, 409: #expect(model.phase == .editing)
            case 503: #expect(model.phase == .uncertain)
            default: #expect(model.phase == .unavailable)
            }
        }
    }
}

// The oracle tracks the owner's permission for exactly one attempt. No
// transport failure can recreate that permission. A receipt and a matching
// read are separate requirements for navigation.
extension DirectionHandoffTests {
    private enum Event: Int, CaseIterable {
        case review, back, cancel, accept, timeout, refuse, switchAssistant
        case sourcePresent, destinationPresent, readFailure, wrongOwner
    }

    private struct Oracle {
        enum State: Equatable { case draft, permission, lostReply, departed, acknowledged, disconnected }
        var state = State.draft
        var writes = 0
        var reads = 0
        var open = false

        mutating func step(_ event: Event) {
            switch (state, event) {
            case (.draft, .review):
                state = .permission
            case (.permission, .back):
                state = .draft
            case (.permission, .switchAssistant):
                state = .disconnected
            case (.permission, .accept):
                writes += 1
                state = .acknowledged
            case (.permission, .timeout):
                writes += 1
                state = .lostReply
            case (.permission, .refuse):
                writes += 1
                state = .draft
            case (.acknowledged, .sourcePresent), (.acknowledged, .destinationPresent),
                 (.acknowledged, .wrongOwner), (.acknowledged, .readFailure):
                reads += 1
                open = event == .destinationPresent
            case (.lostReply, .sourcePresent), (.lostReply, .destinationPresent),
                 (.lostReply, .wrongOwner), (.lostReply, .readFailure):
                reads += 1
                if event == .destinationPresent { state = .departed }
            default:
                break
            }
        }

        func matches(_ phase: DirectionHandoffFlow.Phase) -> Bool {
            switch (state, phase) {
            case (.draft, .editing), (.permission, .confirming), (.lostReply, .uncertain),
                 (.departed, .movedElsewhere), (.acknowledged, .received), (.disconnected, .unavailable):
                true
            default:
                false
            }
        }
    }

    private func perform(_ event: Event, on model: DirectionHandoffFlow, hub: FakeHub) async {
        let api = hub.client.showing("selected")
        switch event {
        case .review:
            model.review()
        case .back:
            model.edit()
        case .cancel:
            let attempt = Task { @MainActor in
                // Cancel in the same task, so the outcome does not depend
                // on how quickly the scheduler starts the submission.
                withUnsafeCurrentTask { $0?.cancel() }
                await model.submit(api: api) { true }
            }
            await attempt.value
        case .accept, .timeout, .refuse, .switchAssistant:
            switch event {
            case .timeout:
                hub.on("POST", path) { _ in throw URLError(.timedOut) }
            case .refuse:
                hub.on("POST", path) { _ in throw APIError(status: 409, message: "Busy") }
            default:
                hub.on("POST", path, json: accepted)
            }
            await model.submit(api: api) { event != .switchAssistant }
        case .sourcePresent, .destinationPresent, .wrongOwner, .readFailure:
            if event == .readFailure {
                hub.on("GET", assistant) { _ in throw URLError(.notConnectedToInternet) }
            } else {
                let state = snapshot(leaders: [event == .sourcePresent ? "source" : "destination"],
                                     manager: event == .wrongOwner ? "other" : "selected")
                hub.on("GET", assistant, json: state)
            }
            await model.check(api: api) { true }
        }
    }

    @Test func handoffPermissionAndRecoveryMatchBoundedEventTraces() async {
        // Start with every pair of actions after Review. Continue from each
        // resulting state with twelve seeded actions, including invalid taps.
        let events = Event.allCases
        var random: UInt64 = 32597
        var coverage = Set<String>()
        for first in events {
            for second in events {
                var trace: [Event] = [.review, first, second]
                for _ in 0..<12 {
                    random = random &* 6364136223846793005 &+ 1442695040888963407
                    trace.append(events[Int(random >> 32) % events.count])
                }
                let hub = FakeHub()
                let model = flow(hub.client.showing("selected"))
                model.draft.prompt = "Preserve this"
                var oracle = Oracle()
                for (index, event) in trace.enumerated() {
                    let prior = oracle.state
                    oracle.step(event)
                    await perform(event, on: model, hub: hub)
                    let message = "First \(first), second \(second), step \(index), event \(event)"
                    #expect(oracle.matches(model.phase), "\(message)")
                    #expect(hub.sent("POST", path).count == oracle.writes, "\(message)")
                    #expect(hub.sent("GET", assistant).count == oracle.reads, "\(message)")
                    #expect((model.receipt != nil) == (oracle.state == .acknowledged), "\(message)")
                    let expected = oracle.open ? SessionKey(machineID: "laptop", sessionID: "destination") : nil
                    #expect(model.confirmedTarget == expected, "\(message)")
                    #expect(model.draft.prompt == "Preserve this", "\(message)")
                    #expect(!model.isBusy, "\(message)")
                    if prior == .permission && event == .cancel { coverage.insert("cancel") }
                    if prior == .acknowledged && event == .accept { coverage.insert("duplicate") }
                    if prior == .lostReply && event == .accept { coverage.insert("lost retry") }
                    if oracle.writes > 1 { coverage.insert("new permission") }
                    if oracle.state == .disconnected { coverage.insert("switched") }
                    if oracle.state == .departed { coverage.insert("departed") }
                    if oracle.open { coverage.insert("verified") }
                }
            }
        }
        #expect(coverage == ["cancel", "duplicate", "lost retry", "new permission", "switched", "departed", "verified"])
    }

    @Test func repeatedActionsDuringTheWriteAndReadCannotReenter() async {
        let hub = FakeHub()
        let api = hub.client.showing("selected")
        let model = flow(api)
        let response = Data(accepted.utf8)
        let read = Data(snapshot(leaders: ["destination"]).utf8)
        hub.onAsync("POST", path) { [weak hub] _ in
            guard let hub, hub.sent("POST", self.path).count == 1 else { throw URLError(.badServerResponse) }
            #expect(model.phase == .submitting)
            #expect(model.isBusy)
            model.edit()
            model.review()
            await model.submit(api: hub.client.showing("selected")) { true }
            await model.check(api: hub.client.showing("selected")) { true }
            return response
        }
        hub.onAsync("GET", assistant) { [weak hub] _ in
            guard let hub, hub.sent("GET", self.assistant).count == 1 else { throw URLError(.badServerResponse) }
            #expect(model.phase == .checking)
            #expect(model.isBusy)
            await model.submit(api: hub.client.showing("selected")) { true }
            await model.check(api: hub.client.showing("selected")) { true }
            return read
        }
        model.review()
        await model.submit(api: api) { true }
        await model.check(api: api) { true }
        #expect(hub.sent("GET", assistant).count == 1)
        #expect(hub.sent("POST", path).count == 1)
        #expect(model.confirmedTarget?.sessionID == "destination")
    }
}
#endif
