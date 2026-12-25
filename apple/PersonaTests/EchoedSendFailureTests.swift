import Foundation
import PersonaWire
import Testing
@testable import Persona

/// Send is tapped before the app has caught up with the chat: the same words from a little earlier, which carry no
/// `client_msg_id`, come in while the request is out and take its bubble. Whatever the send then turns out to be must still
/// be said: a refusal with its Retry, an unknown outcome checked with the hub before anything goes again.
@MainActor
@Suite(.serialized, .timeLimit(.minutes(1)))
struct EchoedSendFailureTests {
    private let key = SessionKey(machineID: "m", sessionID: "echoed")
    private let messages = "/api/v1/sessions/m/echoed/messages"

    /// The request is out until the test lets it end.
    private final class Gate {
        var error: Error?
        var open = false
        /// The chat's lines so far, as the hub serves them.
        var lines: [JSONValue] = []
    }

    private static let unknown = APIError(status: 502, message: "The connection broke while typing", fields: ["code": "rpc_error", "delivered": "unknown"])

    private func op(_ id: UUID) -> String { "/api/v1/ops/\(id.uuidString.lowercased())" }

    /// The app connected to `hub`, with the chat in its list; a send waits for `gate`. `folder`: another run's disk.
    private func connected(_ hub: FakeHub, _ gate: Gate, features: [String] = SyncHub.features,
                           folder: URL? = nil) async throws -> (AppModel, SyncSocket) {
        hub.on("GET", "/api/v1/sessions/m/echoed/items") { request in
            let after = request.query["after_seq"].flatMap(Int.init)
            var page: [String: JSONValue] = ["items": .array(gate.lines.filter { ($0["seq"]?.int ?? 0) > after ?? 0 }), "history": .string("h1"),
                                             "to_seq": .number(Double(gate.lines.count)), "has_more": .bool(false), "more_after": .bool(false)]
            if let after { page["from_seq"] = .number(Double(after)) }
            return SyncHub.json(page)
        }
        hub.onAsync("POST", messages) { _ in
            while !gate.open { try await Task.sleep(for: .milliseconds(5)) }
            if let error = gate.error { throw error }
            return Data(#"{"ok":true}"#.utf8)
        }
        let model = AppModel(stateFolder: folder ?? FileManager.default.temporaryDirectory.appending(path: "echoed-\(UUID().uuidString)"))
        if folder != nil { model.restoreOutbox() }
        let socket = SyncSocket()
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { socket })
        LiveConnection.makeLocal = nil
        model.connectOnly(.demo)
        try await until { socket.deliver != nil }
        let row: JSONValue = .object(["machine_id": .string(key.machineID), "session_id": .string(key.sessionID), "title": .string("Chat"),
                                      "cwd": .string("/tmp/p"), "status": .string("idle"), "state": .string("idle"), "rev": .number(1)])
        socket.send(.object(["type": .string("hello"), "server_version": .string("test"), "resumed": .bool(false),
                             "features": .array(features.map { .string($0) })]))
        socket.send(.object(["type": .string("sessions"), "machine_id": .string(key.machineID), "sessions": .array([row])]))
        try await until { model.session(key) != nil && model.socket(key.group)?.takesWrites == true }
        try #require(model.socket(key.group)?.takesWrites == true)
        return (model, socket)
    }

    private func until(_ done: () -> Bool) async throws {
        for _ in 0..<400 where !done() { try await Task.sleep(for: .milliseconds(10)) }
    }

    /// A line 「继续」 of the chat, written a minute ago, comes in; tied to a message only when `id` is given.
    private func line(_ seq: Int, _ model: AppModel, _ socket: SyncSocket, _ gate: Gate, id: UUID? = nil) async throws {
        var item: [String: JSONValue] = ["id": .string("l\(seq)#0"), "seq": .number(Double(seq)), "role": .string("user"), "kind": .string("text"),
                                         "text": .string("继续"), "ts": .string(ISO8601DateFormatter().string(from: Date.now.addingTimeInterval(-60)))]
        if let id { item["client_msg_id"] = .string(id.uuidString) }
        gate.lines.append(.object(item))
        socket.send(.object(["type": .string("items"), "machine_id": .string(key.machineID), "session_id": .string(key.sessionID),
                             "history": .string("h1"), "from_seq": .number(Double(seq - 1)), "to_seq": .number(Double(seq)), "items": .array([.object(item)])]))
        try await until { model.chat(key).items.count == seq }
        try #require(model.chat(key).items.count == seq)
    }

    /// Taps Send, then lets the chat's older 「继续」 come in while the request is out.
    private func sendBehind(_ model: AppModel, _ socket: SyncSocket, _ hub: FakeHub, _ gate: Gate) async throws -> PendingMessage {
        #expect(model.sendNow(key, text: "继续"))
        let sent = try #require(model.chat(key).pending.first)
        try await until { !hub.sent("POST", messages).isEmpty }
        try #require(hub.sent("POST", messages).count == 1)
        try await line(1, model, socket, gate)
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
        let sent = try await sendBehind(model, socket, hub, gate)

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
        let sent = try await sendBehind(model, socket, hub, gate)
        if let receipt { hub.on("GET", op(sent.id), json: #"{"state":"\#(receipt)"}"#) }
        gate.error = Self.unknown
        gate.open = true
        try await until { !hub.sent("GET", op(sent.id)).isEmpty && model.chat(key).pending.allSatisfy { $0.state == .failed } }
        #expect(hub.sent("GET", op(sent.id)).count == 1, "nobody asked the hub what became of it")
        #expect(model.echoed.isEmpty)
        #expect(model.chat(key).pending.map(\.state) == (receipt == "done" ? [] : [.failed]))
        #expect(hub.sent("POST", messages).count == 1, "typed a second time")
    }

    /// A hub that keeps no receipts cannot say: the words settle it, as they always did there.
    @Test func withoutReceiptsTheWordsSettleIt() async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate, features: SyncHub.features.filter { $0 != "client_ops" })
        defer { finish(model) }
        let sent = try await sendBehind(model, socket, hub, gate)
        gate.error = Self.unknown
        gate.open = true
        try await until { model.echoed.isEmpty }
        #expect(model.echoed.isEmpty && model.chat(key).pending.isEmpty)
        #expect(hub.sent("GET", op(sent.id)).isEmpty && hub.sent("POST", messages).count == 1)
    }

    /// The hub cannot be asked, whether the words came in while the request was out or later while the message waited: the
    /// bubble stays, waiting, and nothing is shown as being worked on. The app is killed and started again: the bubble is
    /// there, and the hub is asked once it can be.
    @Test(arguments: [true, false]) func outOfReachTheBubbleStaysAndIsAskedAboutAfterARelaunch(whileOut: Bool) async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        var sent = PendingMessage(text: "继续", images: [])
        hub.on("GET", op(sent.id)) { _ in throw URLError(.notConnectedToInternet) }
        if whileOut {
            sent = try await sendBehind(model, socket, hub, gate)
            hub.on("GET", op(sent.id)) { _ in throw URLError(.notConnectedToInternet) }
            gate.error = Self.unknown
            gate.open = true
        } else {
            sent.dispatched = true
            sent.state = .waiting
            model.chat(key).pending = [sent]
            try await line(1, model, socket, gate)
            model.flushOutbox()
        }
        let posts = hub.sent("POST", messages).count
        try await until { !hub.sent("GET", op(sent.id)).isEmpty }
        #expect(!hub.sent("GET", op(sent.id)).isEmpty, "nobody asked the hub")
        #expect(model.chat(key).pending.map(\.id) == [sent.id] && model.chat(key).pending.first?.state == .waiting)
        #expect(model.chat(key).sendFeedback.map { $0.phase == .finished } ?? true, "still shown as being worked on")
        model.writeOutbox()
        await CacheWrites.drain()
        finish(model)

        gate.error = nil
        gate.open = true
        hub.on("GET", op(sent.id), json: #"{"state":"unknown"}"#)
        let before = hub.sent("GET", op(sent.id)).count
        let (next, _) = try await connected(hub, gate, folder: model.stateFolder)
        defer { finish(next) }
        next.flushOutbox()
        try await until { next.chat(key).pending.first?.state == .failed }
        #expect(hub.sent("GET", op(sent.id)).count > before, "the next launch did not ask")
        #expect(next.chat(key).pending.map(\.id) == [sent.id] && next.chat(key).pending.first?.mayHaveArrived == true)
        #expect(hub.sent("POST", messages).count == posts, "typed a second time")
    }

    /// The link is up and the hub does not say, for a minute: the bubble says that it may have gone, and never that it did not.
    @Test func aMinuteWithoutAnAnswerSaysItMayHaveGone() async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        var waiting = PendingMessage(text: "继续", images: [])
        waiting.dispatched = true
        waiting.state = .waiting
        waiting.stalledSince = Date.now.addingTimeInterval(-OutboxWait.connectedLimit)
        model.chat(key).pending = [waiting]
        hub.on("GET", op(waiting.id), json: #"{"state":"pending"}"#)
        try await line(1, model, socket, gate)
        model.flushOutbox()
        try await until { model.chat(key).pending.first?.state == .failed }
        #expect(model.chat(key).pending.first?.state == .failed && model.chat(key).pending.first?.mayHaveArrived == true)
        #expect(hub.sent("POST", messages).isEmpty)
    }

    /// Items can be read before the hub's first hello of a run, when nobody knows yet whether it keeps receipts: asked later.
    @Test func beforeTheFirstHelloTheWordsDoNotTakeIt() throws {
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "echoed-\(UUID().uuidString)"))
        var waiting = PendingMessage(text: "继续", images: [])
        waiting.dispatched = true
        waiting.state = .waiting
        model.chat(key).pending = [waiting]
        model.chat(key).merge([Item(id: "l1#0", seq: 1, ts: .now, role: "user", kind: .text, text: "继续", toolUseID: nil, toolName: nil,
                                    toolInput: nil, isError: nil, image: nil)])
        #expect(model.chat(key).pending.map(\.wordsSeen) == [true])
    }

    /// Killed while the request was out and its words had come in: the bubble is back, and the hub is asked first.
    @Test func aRequestOutWhenTheAppWasKilledIsAskedAbout() async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        let sent = try await sendBehind(model, socket, hub, gate)
        #expect(model.chat(key).pending.isEmpty)
        var later = PendingMessage(text: "And then the tests", images: [])
        later.state = .waiting
        model.chat(key).pending = [later]
        model.writeOutbox()
        await CacheWrites.drain()
        let restored = AppModel(stateFolder: model.stateFolder)
        restored.restoreOutbox()
        #expect(restored.chat(key).pending.map(\.id) == [sent.id, later.id], "in the order they were written")
        #expect(restored.chat(key).pending.first?.state == .waiting && restored.chat(key).pending.map(\.wordsSeen) == [true, nil])
        finish(model)

        // The hub has the first: it is not sent again, and the one after it goes.
        gate.open = true
        let posts = hub.sent("POST", messages).count
        hub.on("GET", op(sent.id), json: #"{"state":"done"}"#)
        let (next, _) = try await connected(hub, gate, folder: model.stateFolder)
        defer { finish(next) }
        next.flushOutbox()
        try await until { next.chat(key).pending.map(\.state) == [.sent] }
        #expect(!hub.sent("GET", op(sent.id)).isEmpty, "nobody asked the hub")
        #expect(next.chat(key).pending.map(\.id) == [later.id])
        let after = hub.sent("POST", messages).dropFirst(posts).compactMap { $0.headers[OpRetry.header]?.lowercased() }
        #expect(after == [later.id.uuidString.lowercased()])
    }

    /// The failure came first and the older words after it: they do not take the failed bubble, unless the hub has the message.
    /// Retry then asks once more, and sends it as a new message only because the person says so.
    @Test(arguments: ["done", "unknown", "out of reach"]) func wordsThatComeAfterTheFailureDoNotTakeItsBubble(hubSays: String) async throws {
        let hub = FakeHub(), gate = Gate()
        gate.error = Self.unknown
        gate.open = true
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        #expect(model.sendNow(key, text: "继续"))
        try await until { model.chat(key).pending.first?.state == .failed }
        let failed = try #require(model.chat(key).pending.first)
        try #require(failed.state == .failed && failed.mayHaveArrived == true)
        if hubSays == "out of reach" {
            hub.on("GET", op(failed.id)) { _ in throw URLError(.notConnectedToInternet) }
        } else {
            hub.on("GET", op(failed.id), json: #"{"state":"\#(hubSays)"}"#)
        }

        try await line(1, model, socket, gate)
        try await until { !hub.sent("GET", op(failed.id)).isEmpty }
        #expect(hub.sent("GET", op(failed.id)).count == 1, "nobody asked the hub")
        if hubSays == "done" {
            try await until { model.chat(key).pending.isEmpty }
            #expect(model.chat(key).pending.isEmpty && hub.sent("POST", messages).count == 1)
            return
        }
        try await Task.sleep(for: .milliseconds(100))
        #expect(model.chat(key).pending.map(\.id) == [failed.id] && model.chat(key).pending.first?.state == .failed)
        #expect(hub.sent("POST", messages).count == 1, "sent without the person")
        guard hubSays == "unknown" else { return }
        gate.error = nil
        model.retry(key, try #require(model.chat(key).pending.first))
        try await until { model.chat(key).pending.first?.state == .sent }
        let posts = hub.sent("POST", messages).compactMap { $0.headers[OpRetry.header]?.lowercased() }
        #expect(posts.count == 2 && posts.first == failed.id.uuidString.lowercased() && Set(posts).count == 2)
    }

    /// Retry on a message that may have gone, and the hub cannot be asked: it stays failed under its id. It went as a new
    /// message, and the first one had arrived.
    @Test func aRetryTheHubDoesNotAnswerSendsNothing() async throws {
        let hub = FakeHub(), gate = Gate()
        gate.error = Self.unknown
        gate.open = true
        let (model, _) = try await connected(hub, gate)
        defer { finish(model) }
        #expect(model.sendNow(key, text: "继续"))
        try await until { model.chat(key).pending.first?.state == .failed }
        let failed = try #require(model.chat(key).pending.first)
        gate.error = nil
        hub.on("GET", op(failed.id)) { _ in throw URLError(.notConnectedToInternet) }
        model.retry(key, failed)
        try await until { !hub.sent("GET", op(failed.id)).isEmpty && model.chat(key).pending.first?.state == .failed }
        #expect(!hub.sent("GET", op(failed.id)).isEmpty, "nobody asked the hub")
        #expect(model.chat(key).pending.map(\.id) == [failed.id] && model.chat(key).pending.first?.state == .failed)
        #expect(model.chat(key).pending.first?.mayHaveArrived == true && model.chat(key).pending.first?.failure?.isEmpty == false)
        #expect(hub.sent("POST", messages).count == 1, "typed a second time")

        hub.on("GET", op(failed.id), json: #"{"state":"done"}"#) // it had gone
        model.retry(key, try #require(model.chat(key).pending.first))
        try await until { model.chat(key).pending.first?.state == .sent }
        #expect(model.chat(key).pending.map(\.id) == [failed.id] && hub.sent("POST", messages).count == 1)
    }

    /// Retry asks the hub about the first try, and the same words come in again meanwhile: checked, not forgotten.
    @Test func aRetryWhoseBubbleGoesMeanwhileIsSaidToo() async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        let sent = try await sendBehind(model, socket, hub, gate)
        hub.on("GET", op(sent.id), json: #"{"state":"unknown"}"#)
        gate.error = Self.unknown
        gate.open = true
        try await until { model.chat(key).pending.first?.state == .failed }
        let failed = try #require(model.chat(key).pending.first)

        let asked = Gate(), before = hub.sent("GET", op(sent.id)).count
        hub.onAsync("GET", op(sent.id)) { _ in
            while !asked.open { try await Task.sleep(for: .milliseconds(5)) }
            return Data(#"{"state":"unknown"}"#.utf8)
        }
        model.retry(key, failed)
        try await until { hub.sent("GET", op(sent.id)).count > before }
        try await line(2, model, socket, gate)
        #expect(model.chat(key).pending.isEmpty)
        asked.open = true
        try await until { model.chat(key).pending.first?.state == .failed }
        #expect(model.chat(key).pending.map(\.id) == [sent.id])
        #expect(hub.sent("POST", messages).count == 1, "typed a second time")
    }

    /// The network was gone and the socket had not noticed: the request left, no answer came, and the message waits. The same
    /// words then come into the chat. The hub is asked first: it never saw the message, which goes as any other; it has it,
    /// and that line was the copy; it cannot be asked, and the message stays, unsent, until it can.
    @Test(arguments: ["none", "done", "out of reach"]) func aMessageThatMayHaveGoneIsAskedAboutBeforeItsWordsTakeIt(hubSays: String) async throws {
        let hub = FakeHub(), gate = Gate()
        gate.open = true
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        var waiting = PendingMessage(text: "继续", images: [])
        waiting.dispatched = true
        waiting.state = .waiting
        model.chat(key).pending = [waiting]
        if hubSays == "done" { hub.on("GET", op(waiting.id), json: #"{"state":"done"}"#) }
        if hubSays == "out of reach" { hub.on("GET", op(waiting.id)) { _ in throw URLError(.notConnectedToInternet) } }

        try await line(1, model, socket, gate)
        #expect(model.chat(key).pending.map(\.id) == [waiting.id], "gone before anybody was asked")
        model.flushOutbox()
        try await until { !hub.sent("GET", op(waiting.id)).isEmpty }
        #expect(!hub.sent("GET", op(waiting.id)).isEmpty, "nobody asked the hub")
        if hubSays == "out of reach" {
            try await Task.sleep(for: .milliseconds(200))
            #expect(model.chat(key).pending.map(\.state) == [.waiting] && hub.sent("POST", messages).isEmpty)
            hub.on("GET", op(waiting.id), json: #"{"state":"done"}"#) // it can be asked again: it had gone
            model.flushOutbox()
        }
        try await until { hubSays == "none" ? model.chat(key).pending.first?.state == .sent : model.chat(key).pending.isEmpty }
        let posts = hub.sent("POST", messages).compactMap { $0.headers[OpRetry.header]?.lowercased() }
        #expect(posts == (hubSays == "none" ? [waiting.id.uuidString.lowercased()] : []))
        #expect(model.chat(key).pending.map(\.state) == (hubSays == "none" ? [.sent] : []))
    }

    /// The hand-off sheet: the message's own copy came while the hub still said "unknown". Reported as failed, the person
    /// sent it again.
    @Test func aHandOffWhoseCopyIsInTheChatWasSent() async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        var result: InboxHandOffModel.AgentSendResult?
        let sending = Task { @MainActor in result = await model.sendForHandOff(key, text: "继续") }
        defer { sending.cancel() }
        try await until { !hub.sent("POST", messages).isEmpty }
        let sent = try #require(model.chat(key).pending.first)
        try await line(1, model, socket, gate, id: sent.id)
        gate.error = Self.unknown
        gate.open = true
        try await until { result != nil }
        #expect(try #require(result).delivered)
        #expect(hub.sent("POST", messages).count == 1)
    }
}
