import Foundation
import PersonaWire
import Testing
@testable import Persona

/// Send Now names the queue on screen (spec/fixtures/queue-send-now, #53353): Codex sends only the first message of the
/// queue the owner saw and refuses a request that names none.
@MainActor @Suite(.serialized)
struct QueueSendNowTests {
    private let key = SessionKey(machineID: "m1", sessionID: "s1")
    private let sendNow = "/api/v1/sessions/m1/s1/queue/send-now"

    private static func cases() throws -> [[String: Any]] {
        let repo = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: repo.appending(path: "spec/fixtures/queue-send-now/cases.json"))
        let all = try JSONSerialization.jsonObject(with: data) as? [String: Any]
        return try #require(all?["cases"] as? [[String: Any]])
    }

    private func row(_ value: Any) throws -> Session {
        try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: value))
    }

    private func codex(_ revision: String, _ queued: [String]) -> [String: Any] {
        ["machine_id": "m1", "session_id": "s1", "agent": "codex", "title": "t", "cwd": "/tmp/p", "status": "working",
         "state": "working", "queued": queued,
         "capabilities": ["read": true, "send": true, "queue_send_now": true, "queue_edit": true, "queue_revision": revision]]
    }

    private func model(_ hub: FakeHub, showing value: Any) throws -> AppModel {
        let model = AppModel(stateFolder: URL.temporaryDirectory.appending(path: UUID().uuidString))
        var client = hub.client
        client.sessionLookup = true
        model.apiForTests = client
        model.applySessions([key.machineRef: [try row(value)]])
        return model
    }

    private func refusal(_ request: LocalRequest, _ body: String) -> APIError {
        APIError(status: 409, message: "refused", rawBody: Data(body.utf8), requestPath: request.path)
    }

    private func body(_ request: LocalRequest?) throws -> NSDictionary? {
        guard let data = request?.body else { return nil }
        return try JSONSerialization.jsonObject(with: data) as? NSDictionary
    }

    @Test func everyCaseOffersAndNamesTheQueueItShows() async throws {
        let cases = try Self.cases()
        #expect(!cases.isEmpty)
        for sample in cases {
            let name = try #require(sample["name"] as? String)
            let expected = try #require(sample["expected"] as? [String: Any])
            let input = try #require(sample["input"] as? [String: Any])
            var shown: Session?
            for value in try #require(input["rows"] as? [Any]) { shown = try row(value).preservingDetails(from: shown) }
            let session = try #require(shown)
            #expect(session.queued == expected["shows"] as? [String], "\(name)")
            #expect(session.offersSendNow == expected["offered"] as? Bool, "\(name)")
            guard let request = expected["request"] else { continue }
            let hub = FakeHub()
            hub.on("POST", sendNow, json: #"{"sent":true}"#)
            try await hub.client.sendQueuedNow(key, revision: session.shownQueueRevision)
            #expect(hub.sent("POST", sendNow).count == 1, "\(name)")
            #expect(try body(hub.sent("POST", sendNow).first) == request as? NSDictionary, "\(name)")
        }
    }

    /// The queue moved on since the press: the error shows with the queue that waits now, and sending it is theirs to ask.
    @Test func aChangedQueueIsShownAndNotSentInItsPlace() async throws {
        let hub = FakeHub()
        let model = try model(hub, showing: codex("rev-a", ["same words"]))
        hub.on("POST", sendNow) { request in
            throw refusal(request, #"{"code":"send_now_unrecognized","reason":"codex_head_changed","error":"changed"}"#)
        }
        let newer = try JSONSerialization.data(withJSONObject: ["sessions": [codex("rev-b", ["same words", "one more"])], "revision": "r2"])
        hub.on("GET", "/api/v1/sessions") { _ in newer }

        await model.sendQueuedNow(key, seen: model.session(key)?.shownQueueRevision)
        #expect(hub.sent("POST", sendNow).count == 1, "nothing is sent again by itself")
        #expect(try body(hub.sent("POST", sendNow).first) == ["expected_queue_revision": "rev-a"] as NSDictionary)
        #expect(model.toast?.style == .error)
        #expect(model.session(key)?.queued == ["same words", "one more"])
        #expect(model.session(key)?.shownQueueRevision == "rev-b", "the next press names what is on screen now")
    }

    /// Agreeing to stop background tasks is agreeing to the message that was pressed, not to one that took its place.
    @Test func confirmingLaterStillNamesTheQueueThatWasPressed() async throws {
        let hub = FakeHub()
        let model = try model(hub, showing: codex("rev-a", ["same words"]))
        hub.on("POST", sendNow) { request in
            guard String(decoding: request.body ?? Data(), as: UTF8.self).contains("stop_background") else {
                throw refusal(request, #"{"code":"busy","reason":"background_tasks","error":"busy"}"#)
            }
            return Data(#"{"sent":true}"#.utf8)
        }
        await model.sendQueuedNow(key, seen: "rev-a")
        let pending = try #require(model.pendingBackgroundSendNow)
        #expect(pending == BackgroundSendNow(key: key, revision: "rev-a"))

        model.applySessions([key.machineRef: [try row(codex("rev-b", ["same words"]))]])
        #expect(model.pendingBackgroundSendNow == pending, "a newer queue does not change what was asked")
        await model.sendQueuedNow(pending.key, seen: pending.revision, stopBackground: true)
        #expect(try body(hub.sent("POST", sendNow).last) == ["expected_queue_revision": "rev-a", "stop_background": true] as NSDictionary)
        #expect(model.pendingBackgroundSendNow == nil)
    }

    /// An agent whose queue has no name keeps the confirmation it had.
    @Test func confirmingWithoutANameSendsOnlyTheConsent() async throws {
        let hub = FakeHub()
        hub.on("POST", sendNow, json: #"{"sent":true}"#)
        try await hub.client.sendQueuedNow(key, revision: nil, stopBackground: true)
        #expect(try body(hub.sent("POST", sendNow).first) == ["stop_background": true] as NSDictionary)
    }
}
