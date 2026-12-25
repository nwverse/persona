import Foundation
import Synchronization
import Testing
@testable import Persona
import PersonaWire

/// The HTML pages a reply shows (`visualization` items, #41217): what the item says, where its card stands, how the page is
/// read, and what the card says without one. The scheme runs in zh-Hans.
@MainActor struct ReplyPageTests {
    private func decode(_ json: String) throws -> Item { try JSON.decoder.decode(Item.self, from: Data(json.utf8)) }

    /// A page of the reply at `seq`, `page` its `visualization` object as the hub sends it.
    private func page(_ seq: Int, _ part: Int = 1, _ page: String = #"{"path":"latency-by-region.html","title":"Latency by region"}"#) throws -> Item {
        try decode("{\"id\":\"\(seq)#\(part)\",\"seq\":\(seq),\"role\":\"assistant\",\"kind\":\"visualization\",\"visualization\":\(page)}")
    }

    private func item(_ seq: Int, _ kind: ItemKind, role: String = "assistant", text: String? = nil, tool: String? = nil,
                      input: JSONValue? = nil, id: String? = nil) -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: nil, role: role, kind: kind, text: text, toolUseID: id, toolName: tool, toolInput: input,
             isError: nil, image: nil)
    }

    // MARK: The item

    @Test func aPageKeepsItsKindAndItsName() throws {
        let orca = try page(2, 1, #"{"path":"latency-by-region.html","title":" Latency\n by region "}"#)
        #expect(orca.kind == .visualization)
        #expect(orca.visualization?.name == "Latency by region" && orca.visualization?.wide == false)
        let codex = try page(2, 1, #"{"path":"/home/example/.codex/visualizations/2026/12/24/s1/chart.html","mode":"wide"}"#)
        #expect(codex.visualization?.name == "chart.html" && codex.visualization?.wide == true)
        #expect(try page(2, 1, #"{"path":"C:\\pages\\errors.html","title":""}"#).visualization?.name == "errors.html")
        #expect(try JSON.decoder.decode(Item.self, from: JSON.encoder.encode(orca)) == orca, "the chat's cache keeps it")
    }

    @Test func anOddPageNeverCostsTheItem() throws {
        for odd in [#""n/a""#, "[]", "3", #"{"path":7,"title":false,"mode":[]}"#] {
            let item = try page(2, 1, odd)
            #expect(item.kind == .visualization && item.visualization?.name == "", "\(odd)")
        }
        #expect(try decode(#"{"id":"m","seq":1,"role":"assistant","kind":"text","text":"Hi"}"#).visualization == nil)
    }

    @Test func itsPageIsReadFromItsOwnChat() throws {
        let stamped = ChatStore.withImageRefs([try page(2)], SessionKey(group: "work", machineID: "studio", sessionID: "s1"))
        #expect(stamped.first?.visualization?.ref == "work|studio/s1/2#1")
    }

    // MARK: Where its card stands

    private func kinds(_ lines: [ChatLine]) -> [String] {
        lines.map { line in
            switch line.content {
            case .row(.user): "user"
            case .row(.assistant): "answer"
            case .row(.page(let item)): "page " + item.id
            case .work(_, let items, _, _, _): "work \(items.count)"
            case .turnChanges: "changes"
            default: "other"
            }
        }
    }

    private func lines(_ items: [Item], live: String? = nil) -> [ChatLine] {
        ChatLines(openWork: [], includeTurnChanges: true, turnChangesCwd: "/home/example/app")
            .build(ChatStore.rebuild(items, settled: nil).blocks, live: live)
    }

    private var asked: Item { item(1, .text, role: "user", text: "Which region is slow?") }
    private func call(_ seq: Int) -> [Item] {
        [item(seq, .toolUse, tool: "Bash", id: "t\(seq)"), item(seq + 1, .toolResult, role: "user", text: "ok", id: "t\(seq)")]
    }

    @Test func aReplysPagesFollowItsWords() throws {
        let reply = [asked] + call(2) + [item(4, .text, text: "Europe is."), try page(4), try page(4, 2)]
        #expect(kinds(lines(reply)) == ["user", "work 1", "answer", "page 4#1", "page 4#2"])
        #expect(kinds(lines(reply, live: "1#0")) == ["user", "work 1", "answer", "page 4#1", "page 4#2"], "while the turn runs too")
    }

    @Test func aPageShownOnTheWayStaysOutOfTheWork() throws {
        let reply = [asked, item(2, .text, text: "The first numbers:"), try page(2)] + call(3) + [item(5, .text, text: "Europe is.")]
        #expect(kinds(lines(reply)) == ["user", "work 2", "page 2#1", "answer"])
    }

    @Test func aPageAloneIsAnAnswer() throws {
        let reply = [asked, try page(2)]
        #expect(kinds(lines(reply)) == ["user", "page 2#1"])
    }

    @Test func whatFollowsAnAnswerStillFollowsItsPages() throws {
        let edit = [item(2, .toolUse, tool: "Edit", input: .object(["file_path": .string("/home/example/app/main.swift"), "old_string": .string("a"),
                                                                     "new_string": .string("b")]), id: "e"),
                    item(3, .toolResult, role: "user", text: "ok", id: "e")]
        let done = [asked] + edit + [item(4, .text, text: "Done.")]
        #expect(kinds(lines(done)) == ["user", "work 1", "answer", "changes"])
        let shown = done + [try page(4)]
        #expect(kinds(lines(shown)) == ["user", "work 1", "answer", "page 4#1", "changes"])
    }

    @Test func aPageAloneEndsTheWaitForAReply() throws {
        var feedback = ChatSendFeedback(id: UUID(), startedAt: .now, afterSequence: 1)
        feedback.echo(sequence: 2)
        let reply = try page(3)
        #expect(feedback.answered(by: reply))
    }

    // MARK: Reading it

    private final class Reads: Sendable { let count = Mutex(0) }

    @Test func aPageIsReadOnceAndKeepsItsHeight() async throws {
        let pages = ReplyPages(), ref = "studio/s1/2#1"
        let reads = Reads()
        for _ in 0 ..< 2 {
            let html = try await pages.read(ref) { reads.count.withLock { $0 += 1 }; return "<h1>Latency</h1>" }
            #expect(html == "<h1>Latency</h1>")
        }
        #expect(reads.count.withLock { $0 } == 1 && pages.page(ref) == "<h1>Latency</h1>")
        #expect(pages.height(ref) == nil)
        pages.keep(220, for: ref)
        #expect(pages.height(ref) == 220)
        await #expect(throws: URLError.self) { _ = try await pages.read("studio/s1/3#1") { throw URLError(.timedOut) } }
        let again = try await pages.read("studio/s1/3#1") { "now" }
        #expect(again == "now", "a read that failed is tried again")
    }

    @Test func thePageComesFromItsItemsRoute() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/sessions/studio/s1/items/2%231/visualization") { _ in Data("<h1>Latency</h1>".utf8) }
        let html = try await hub.client.replyPage(ref: "studio/s1/2#1")
        #expect(html == "<h1>Latency</h1>")
        await #expect(throws: APIError.self) { _ = try await hub.client.replyPage(ref: "studio") }
    }

    /// Its doctype comes first, or its body would be as tall as its window; the policy still comes before anything of the page.
    @Test func aPageIsLoadedAsADocumentOfItsOwn() {
        let page = sandboxDocument("<h1>Latency</h1>", standards: true), card = sandboxDocument("<h1>Latency</h1>", standards: false)
        #expect(page == "<!doctype html>\n" + card)
        #expect(card.hasPrefix(#"<meta http-equiv="Content-Security-Policy" content="default-src 'none';"#) && card.hasSuffix("<h1>Latency</h1>"))
    }

    @Test func theIPhoneAppSaysItDrawsThem() {
        #expect(LiveConnection.helloFeatures(RequestClientMetadata(platform: .iOS, surface: .app, version: "1")).contains("visualizations"))
        for other in [RequestClientMetadata(platform: .macOS, surface: .app, version: "1"), RequestClientMetadata(platform: .visionOS, surface: .app, version: "1"),
                      RequestClientMetadata(platform: .watchOS, surface: .app, version: "1"), RequestClientMetadata(platform: .iOS, surface: .systemExtension, version: "1")] {
            #expect(!LiveConnection.helloFeatures(other).contains("visualizations"), "\(other.value)")
        }
    }

    /// Every read of items says so too: one may reach the hub before the socket's hello, and what it brings is kept.
    @Test func everyReadOfItemsSaysIt() async throws {
        let hub = FakeHub(), key = SessionKey(machineID: "studio", sessionID: "s1")
        let items = "/api/v1/sessions/studio/s1/items", whole = items + "/2%231/full"
        hub.on("GET", items, json: #"{"items":[],"has_more":false}"#)
        hub.on("GET", whole, json: #"{"id":"2#1","seq":2,"role":"assistant","kind":"visualization","visualization":{"path":"chart.html"}}"#)
        _ = try await hub.client.items(key, beforeSeq: nil)
        _ = try await hub.client.items(key, afterSeq: 1)
        _ = try await hub.client.itemRange(key, from: 1, through: 2)
        let linked = try await hub.client.fullItem(key, id: "2#1")
        #expect(linked.kind == .visualization)
        let reads = hub.sent("GET", items) + hub.sent("GET", whole)
        #expect(reads.count == 4)
        for read in reads { #expect(read.headers["X-Persona-Features"] == "tool_views, visualizations", "\(read.path) \(read.query)") }
    }

    // MARK: Without a page

    @Test func theReaderIsToldOnlyWhatTheyCanActOn() {
        let away = "Orca isn’t running on that computer. Open Orca there to see this page."
        #expect(ReplyPageCard.remedy(APIError(status: 409, message: away, fields: ["code": "runtime_away", "reason": "orca_away_page"])) == away)
        #expect(ReplyPageCard.remedy(APIError(status: 502, message: "offline", fields: ["code": "node_unreachable", "user_message": "Studio is offline."])) == "Studio is offline.")
        #expect(ReplyPageCard.remedy(APIError(status: 404, message: "Not found", fields: ["code": "not_found"])) == nil)
        #expect(ReplyPageCard.remedy(URLError(.timedOut)) == nil)
    }

    @Test func theWatchNamesThePage() throws {
        let shown = WatchMessage.latest([asked, item(2, .text, text: "Europe is."), try page(2)])
        #expect(shown.map(\.text) == ["Which region is slow?", "Europe is.", "[页面：Latency by region]"])
    }
}
