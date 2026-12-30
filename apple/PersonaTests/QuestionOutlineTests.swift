import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The question outline on iPhone and iPad (#45454): the wire, the pure rules the views share, the model's reads and
/// writes against `FakeHub`, and the Labs gate that keeps everything off by default.
@MainActor
struct QuestionOutlineTests {
    private static let path = "/api/v1/assistant/overview-outline"

    /// One direction ("" the main conversation) with a group of three items: blocked, unread and read.
    private static func answer(direction: String = "", view: String = "all", unread: Int = 1) -> String {
        #"""
        {"direction_id":"\#(direction)","group_by":"direction","view":"\#(view)","today":"2026-12-28","sections":[{"key":"\#(direction)","nodes":[
          {"id":"g1","direction_id":"\#(direction)","kind":"group","title":"Hotels","status":"concluded","read":false,"cleared":false,"children":[
            {"id":"q1","direction_id":"\#(direction)","parent_id":"g1","kind":"question","title":"Which hotel","status":"blocked","source_conversation_id":"main","source_message_anchor":"m1","read":false,"cleared":false,"updated_at":"2026-12-28T02:00:00.5Z"},
            {"id":"q2","direction_id":"\#(direction)","parent_id":"g1","kind":"question","title":"Budget","status":"concluded","source_message_anchor":"m2","read":false,"cleared":false,"updated_at":"2026-12-28T03:00:00Z"},
            {"id":"q3","direction_id":"\#(direction)","parent_id":"g1","kind":"question","title":"Dates","status":"concluded","read":true,"cleared":false}]},
          {"id":"g2","direction_id":"\#(direction)","kind":"group","title":"Flights","status":"concluded","children":[]}]}],
         "counts":{"all":3,"unread":\#(unread),"read":1,"active_blocked":1,"cleared":0}}
        """#
    }

    private static let node = #"{"id":"q2","kind":"question","title":"Budget","status":"concluded","read":true,"cleared":false}"#

    private final class Seen {
        var toasts: [Toast] = []
    }

    private func model(_ hub: FakeHub, marks: QuestionOutlineMarks = QuestionOutlineMarks(), seen: Seen = Seen(),
                       scope: OutlineScope = OutlineScope(direction: "")) -> QuestionOutlineModel {
        let m = QuestionOutlineModel(deps: .init(api: { hub.client }, toast: { seen.toasts.append($0) }, marks: marks))
        m.bind(scope)
        return m
    }

    private static func json(_ data: Data?) -> [String: Any] {
        data.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] } ?? [:]
    }

    // MARK: Wire and rules

    @Test func decodesTolerantlyAndDerivesTheBarAndOverview() throws {
        let a = try JSONDecoder().decode(OutlineAnswer.self, from: Data(Self.answer().utf8))
        #expect(a.counts == OutlineCounts(all: 3, unread: 1, read: 1, activeBlocked: 1, cleared: 0))
        #expect(OutlineRules.leaves(a).map(\.id) == ["q1", "q2", "q3"])
        #expect(OutlineRules.headline(a)?.id == "q1", "the newest blocked row")
        #expect(OutlineRules.overviewItems(a).map(\.id) == ["q1", "q2"], "blocked, then unread; read rows stay out")
        #expect(OutlineRules.anchors(a) == ["m1", "m2"])
        let odd = try JSONDecoder().decode(OutlineNode.self, from: Data(#"{"id":"x","kind":"widget","status":"later","read":"yes","sort_order":"1"}"#.utf8))
        #expect(odd.kind == .question && odd.status == .concluded && !odd.read && odd.sortOrder == 0)
        #expect(OutlineTime.parse("0001-01-01T00:00:00Z") == nil && OutlineTime.parse("") == nil)
    }

    @Test func draftTitlesTakeTheFirstSentence() {
        #expect(OutlineRules.draftTitle("## Which hotel should we book? Then flights.\nMore") == "Which hotel should we book?")
        #expect(OutlineRules.draftTitle("- Plan the trip. Then pack") == "Plan the trip.")
        #expect(OutlineRules.draftTitle("订哪家酒店。然后订机票") == "订哪家酒店。") // i18n-ignore: model data
        #expect(OutlineRules.draftTitle(String(repeating: "a", count: 120)).count == 80)
    }

    @Test func mergeMovesStayInsideOneDirection() throws {
        let a = try JSONDecoder().decode(OutlineAnswer.self, from: Data(Self.answer().utf8))
        #expect(OutlineRules.mergeMoves(source: "g1", target: "g2", in: a) == ["q1", "q2", "q3"])
        #expect(OutlineRules.mergeMoves(source: "g1", target: "g1", in: a) == nil)
        #expect(OutlineRules.mergeMoves(source: "q1", target: "g2", in: a) == nil, "an item is not a group")
    }

    @Test func requestBodiesSendOnlyKnownFields() throws {
        let add = Self.json(try JSONEncoder().encode(OutlineNodeAddBody(directionID: "", title: "T", groupTitle: "G",
                                                                         sourceConversationID: "main", sourceMessageAnchor: "m1")))
        #expect(Set(add.keys) == ["direction_id", "title", "group_title", "kind", "source_kind", "status",
                                  "source_conversation_id", "source_message_anchor"])
        #expect(Self.json(try JSONEncoder().encode(OutlineNodeEditBody(title: "R"))).keys.sorted() == ["title"])
        #expect(String(decoding: try JSONEncoder().encode(OutlineClearReadBody()), as: UTF8.self) == "{}")
        #expect(OutlineScope(direction: "").query(view: .unread, timeZone: "UTC") == ["view": "unread", "group_by": "direction", "tz": "UTC"])
        // The main conversation's empty direction survives as its own item; every direction sends none.
        #expect(OutlineScope(direction: "").directionItems == [URLQueryItem(name: "direction_id", value: "")])
        #expect(OutlineScope.everyDirection.directionItems.isEmpty)
    }

    // MARK: Model

    @Test func readsTheScopeAndRecordsTheMessagesInIt() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: Self.answer())
        let marks = QuestionOutlineMarks()
        let outline = model(hub, marks: marks)
        await outline.refresh()
        let read = try #require(hub.sent("GET", Self.path).first)
        #expect(read.repeated == [URLQueryItem(name: "direction_id", value: "")] && read.query["view"] == "all")
        #expect(outline.unread == 1 && outline.headline?.id == "q1")
        #expect(marks.contains("m1", direction: "") && !marks.contains("m1", direction: "other"))
        // The main conversation offers All; reading every direction sends no direction.
        #expect(outline.offersAll)
        await outline.setShowsAll(true)
        #expect(hub.sent("GET", Self.path).last?.repeated.isEmpty == true)
    }

    @Test func markingReadShowsAtOnceAndFailuresPutItBack() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: Self.answer())
        hub.on("POST", "\(Self.path)/nodes/q2/ack", json: Self.node)
        let outline = model(hub)
        await outline.refresh()
        let q2 = try #require(OutlineRules.leaves(outline.summary).first { $0.id == "q2" })
        await outline.toggleRead(q2)
        #expect(hub.sent("POST", "\(Self.path)/nodes/q2/ack").count == 1)

        let down = FakeHub()
        down.on("GET", Self.path, json: Self.answer())
        down.on("DELETE", "\(Self.path)/nodes/q3/ack") { _ in throw APIError(status: 503, message: "down") }
        let seen = Seen()
        let failing = model(down, seen: seen)
        await failing.refresh()
        let q3 = try #require(OutlineRules.leaves(failing.summary).first { $0.id == "q3" })
        await failing.toggleRead(q3)
        #expect(OutlineRules.leaves(failing.summary).first { $0.id == "q3" }?.read == true, "put back")
        #expect(seen.toasts.count == 1)
    }

    @Test func clearingOffersUndoThatRestores() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: Self.answer())
        hub.on("POST", "\(Self.path)/nodes/q1/clear", json: #"{"changed":1}"#)
        hub.on("POST", "\(Self.path)/nodes/q1/restore", json: #"{"changed":1}"#)
        let outline = model(hub)
        await outline.refresh()
        let q1 = try #require(OutlineRules.leaves(outline.summary).first { $0.id == "q1" })
        await outline.clear(q1)
        #expect(outline.undo?.node.id == "q1")
        await outline.restore(q1)
        #expect(outline.undo == nil)
        #expect(hub.sent("POST", "\(Self.path)/nodes/q1/restore").count == 1)
    }

    @Test func addingAMessageMarksItAndTellsEveryOutline() async throws {
        let hub = FakeHub()
        var added = false
        // The read after the add finds the new row's message, as the manager stores it.
        hub.on("GET", Self.path) { _ in Data((added ? Self.answer().replacingOccurrences(of: "\"m2\"", with: "\"m9\"") : Self.answer()).utf8) }
        hub.on("POST", "\(Self.path)/nodes") { _ in
            added = true
            return Data(#"{"id":"q9","kind":"question","title":"New","status":"concluded"}"#.utf8)
        }
        let marks = QuestionOutlineMarks()
        let outline = model(hub, marks: marks)
        let before = marks.revision
        let ok = await outline.add(OutlineNodeAddBody(directionID: "", title: "New", groupTitle: "Trips",
                                                      sourceConversationID: "main", sourceMessageAnchor: "m9"))
        #expect(ok && marks.contains("m9", direction: ""))
        #expect(marks.revision != before)
        let body = Self.json(try #require(hub.sent("POST", "\(Self.path)/nodes").first).body)
        #expect(body["group_title"] as? String == "Trips" && body["source_message_anchor"] as? String == "m9")
    }

    @Test func mergeMovesChildrenThenClearsTheGroup() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: Self.answer())
        for id in ["q1", "q2", "q3"] { hub.on("PATCH", "\(Self.path)/nodes/\(id)", json: Self.node) }
        hub.on("POST", "\(Self.path)/nodes/g1/clear", json: #"{"changed":1}"#)
        let outline = model(hub)
        await outline.refresh()
        let g1 = try #require(OutlineRules.node("g1", in: outline.summary))
        let g2 = try #require(OutlineRules.node("g2", in: outline.summary))
        #expect(outline.mergeTargets(for: g1).map(\.id) == ["g2"])
        await outline.merge(g1, into: g2)
        #expect(hub.requests.filter { $0.method == "PATCH" }.count == 3)
        #expect(Self.json(hub.sent("PATCH", "\(Self.path)/nodes/q1").first?.body)["parent_id"] as? String == "g2")
        #expect(hub.sent("POST", "\(Self.path)/nodes/g1/clear").count == 1)
    }

    @Test func clearReadNamesTheScope() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: Self.answer())
        hub.on("POST", "\(Self.path)/clear-read", json: #"{"cleared":1}"#)
        await model(hub).clearRead()
        #expect(Self.json(hub.sent("POST", "\(Self.path)/clear-read").last?.body)["direction_id"] as? String == "")
        await model(hub, scope: .everyDirection).clearRead()
        #expect(Self.json(hub.sent("POST", "\(Self.path)/clear-read").last?.body).isEmpty)
    }

    @Test func followReadsOnceAndSkipsItsOwnEcho() async throws {
        let hub = FakeHub()
        hub.on("GET", Self.path, json: Self.answer())
        hub.on("POST", "\(Self.path)/clear-read", json: #"{"cleared":1}"#)
        let marks = QuestionOutlineMarks()
        let outline = model(hub, marks: marks)
        await outline.follow(marks.revision)
        await outline.follow(marks.revision)
        #expect(hub.sent("GET", Self.path).count == 1)
        await outline.clearRead()
        let reads = hub.sent("GET", Self.path).count
        await outline.follow(marks.revision)
        #expect(hub.sent("GET", Self.path).count == reads, "its own change already read again")
    }

    // MARK: The Labs gate (zero drift while off)

    @Test func theLabGatesEveryChat() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "question-outline-" + UUID().uuidString)
        let app = AppModel(stateFolder: folder)
        func save(_ lab: String?) throws {
            let field = lab.map { #","direction_outline":\#($0)"# } ?? ""
            let json = #"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[],"main":"main","leaders":["d1"]\#(field)}"#
            app.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(json.utf8)))
        }
        for off in [nil, "null", "false"] {
            try save(off)
            #expect(!app.directionOutlineEnabled && app.questionOutlineChats.isEmpty, "\(off ?? "missing") draws nothing")
        }
        try save("true")
        #expect(app.directionOutlineEnabled)
        #expect(app.questionOutlineChats == ["main": "", "d1": "d1"])
    }
}
