import Foundation
import PersonaWire
import Testing
@testable import Persona

/// Send is tapped before the app has caught up with the chat: the same words from a little earlier, which carry no
/// `client_msg_id`, come in while the request is out and take its bubble. Whatever the send then turns out to be must still
/// be said: a refusal with its Retry, an unknown outcome checked with the hub before anything goes again.
@MainActor
@Suite(.serialized)
struct EchoedSendFailureTests {
    private let key = SessionKey(machineID: "m", sessionID: "echoed")
    private let messages = "/api/v1/sessions/m/echoed/messages"

    /// The request is out until the test lets it end.
    private final class Gate {
        var error: Error?
        var open = false
    }

    /// The app connected to `hub`, with the chat in its list and open; a send waits for `gate`.
    private func connected(_ hub: FakeHub, _ gate: Gate) async throws -> (AppModel, SyncSocket) {
        hub.on("GET", "/api/v1/sessions/m/echoed/items", json: #"{"items":[],"to_seq":0,"has_more":false,"history":"h1"}"#)
        hub.onAsync("POST", messages) { _ in
            while !gate.open { try await Task.sleep(for: .milliseconds(5)) }
            if let error = gate.error { throw error }
            return Data(#"{"ok":true}"#.utf8)
        }
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "echoed-\(UUID().uuidString)"))
        let socket = SyncSocket()
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { socket })
        LiveConnection.makeLocal = nil
        model.connectOnly(.demo)
        try await until { socket.deliver != nil }
        let row: JSONValue = .object(["machine_id": .string(key.machineID), "session_id": .string(key.sessionID), "title": .string("Chat"),
                                      "cwd": .string("/tmp/p"), "status": .string("idle"), "state": .string("idle"), "rev": .number(1)])
        socket.send(.object(["type": .string("hello"), "server_version": .string("test"), "resumed": .bool(false),
                             "features": .array(SyncHub.features.map { .string($0) })]))
        socket.send(.object(["type": .string("sessions"), "machine_id": .string(key.machineID), "sessions": .array([row])]))
        try await until { model.session(key) != nil && model.socket(key.group)?.takesWrites == true }
        try #require(model.socket(key.group)?.takesWrites == true)
        return (model, socket)
    }

    private func until(_ done: () -> Bool) async throws {
        for _ in 0..<400 where !done() { try await Task.sleep(for: .milliseconds(10)) }
    }

    /// Taps Send, then lets the chat's older 「继续」 come in while the request is out.
    private func sendBehind(_ model: AppModel, _ socket: SyncSocket, _ hub: FakeHub) async throws -> PendingMessage {
        #expect(model.sendNow(key, text: "继续"))
        let sent = try #require(model.chat(key).pending.first)
        try await until { !hub.sent("POST", messages).isEmpty }
        try #require(hub.sent("POST", messages).count == 1)
        let earlier = ISO8601DateFormatter().string(from: Date.now.addingTimeInterval(-60))
        socket.send(.object(["type": .string("items"), "machine_id": .string(key.machineID), "session_id": .string(key.sessionID),
                             "history": .string("h1"), "from_seq": .number(0), "to_seq": .number(1),
                             "items": .array([.object(["id": .string("l1#0"), "seq": .number(1), "ts": .string(earlier), "role": .string("user"),
                                                       "kind": .string("text"), "text": .string("继续")])])]))
        try await until { !model.chat(key).items.isEmpty }
        try #require(model.chat(key).items.count == 1)
        return sent
    }

    private func finish(_ model: AppModel) {
        model.outboxRetry.values.forEach { $0.cancel() }
        for link in model.links { link.live.disconnect() }
    }

    @Test func aRefusalIsShownWithRetryThoughTheBubbleWent() async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        let sent = try await sendBehind(model, socket, hub)

        gate.error = APIError(status: 409, message: "Finish the draft on the computer first", fields: ["code": "input_draft", "delivered": "none"])
        gate.open = true
        try await until { model.chat(key).pending.first?.state == .failed }
        let failed = try #require(model.chat(key).pending.first, "the send failed and the chat says nothing of it")
        #expect(failed.state == .failed && failed.text == "继续" && failed.failure?.isEmpty == false)

        // Retry sends it, once, as a new message: the hub answers the refused id with that refusal.
        gate.error = nil
        model.retry(key, failed)
        try await until { model.chat(key).pending.first?.state == .sent }
        let posts = hub.sent("POST", messages).compactMap { $0.headers[OpRetry.header]?.lowercased() }
        #expect(posts.count == 2 && posts.first == sent.id.uuidString.lowercased() && Set(posts).count == 2)
    }

    /// No answer: the words that came in may have been this message's own. The hub's receipt says; nothing is sent again.
    @Test(arguments: ["done", "failed", nil] as [String?]) func anUnknownOutcomeIsCheckedAndNotSentAgain(receipt: String?) async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        let sent = try await sendBehind(model, socket, hub)
        let op = "/api/v1/ops/\(sent.id.uuidString.lowercased())"
        if let receipt { hub.on("GET", op, json: #"{"state":"\#(receipt)"}"#) }

        // Out of reach for as long as the send keeps trying.
        gate.error = APIError(status: 502, message: "The connection broke while typing", fields: ["code": "rpc_error", "delivered": "unknown"])
        gate.open = true
        try await until { !hub.sent("GET", op).isEmpty }
        #expect(hub.sent("GET", op).count == 1, "nobody asked the hub what became of it")
        try await until { receipt == "done" || model.chat(key).pending.first?.state == .failed }
        #expect(model.chat(key).pending.map(\.state) == (receipt == "done" ? [] : [.failed]))
        #expect(hub.sent("POST", messages).count == 1, "typed a second time")
    }

    /// The app is killed before the hub could be asked: the next one asks, and says what it learned.
    @Test func itIsStillCheckedAfterTheAppWasKilled() async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        let sent = try await sendBehind(model, socket, hub)
        let op = "/api/v1/ops/\(sent.id.uuidString.lowercased())"
        hub.on("GET", op) { _ in throw URLError(.notConnectedToInternet) }
        gate.error = APIError(status: 502, message: "The connection broke while typing", fields: ["code": "rpc_error", "delivered": "unknown"])
        gate.open = true
        try await until { !hub.sent("GET", op).isEmpty }
        #expect(model.chat(key).pending.isEmpty, "said before anybody knows")
        try await Task.sleep(for: .milliseconds(600)) // the outbox is written 300 ms after a change
        finish(model)

        let next = AppModel(stateFolder: model.stateFolder)
        defer { finish(next) }
        next.forgetRestoredForTests()
        next.apiForTests = hub.client
        next.linksUpForTests = true
        hub.on("GET", op, json: #"{"state":"unknown"}"#)
        next.restoreOutbox()
        #expect(next.chat(key).pending.isEmpty)
        next.flushOutbox()
        try await until { next.chat(key).pending.first?.state == .failed }
        #expect(next.chat(key).pending.map(\.id) == [sent.id] && next.chat(key).pending.first?.mayHaveArrived == true)
        #expect(hub.sent("POST", messages).count == 1, "typed a second time")
    }
}
