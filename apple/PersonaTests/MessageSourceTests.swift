import SwiftUI
import Testing
@testable import Persona
import PersonaModuleAPI
import PersonaWire

@MainActor
struct MessageSourceTests {
    private func item(_ text: String = "Update", source: JSONValue? = nil, id: String = "m1") -> Item {
        var item = Item(id: id, seq: 1, ts: nil, role: "user", kind: .text, text: text,
                        toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        item.source = source
        return item
    }

    private func metadata(_ kind: String = "conversation", id: String = "source-1", title: String = "Release review") -> JSONValue {
        .object(["kind": .string(kind), "conversation_id": .string(id), "title": .string(title)])
    }

    private func relay(_ title: String = "Release &amp; review") -> String {
        """
        <persona-context kind="context" title="来自对话「\(title)」" url="">
        这条消息不是用户本人发的，是 Persona 的另一段对话（source-1）用 conversation_send 发来的，第 1 跳（最多 4 跳）。
        按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 source-1；只是确认收到就不要回，免得两段对话来回发。
        </persona-context>
        Ready for review.
        """ // i18n-ignore: exact legacy relay fixture
    }

    @Test func additiveMetadataSurvivesDecodingAndCacheEncoding() throws {
        let raw = #"{"id":"m","seq":1,"role":"user","kind":"text","text":"Update","source":{"kind":"conversation","conversation_id":"source-1","title":"Review","future":true}}"#
        let decoded = try JSON.decoder.decode(Item.self, from: Data(raw.utf8))
        #expect(MessageSource.of(decoded)?.name == "Review")
        #expect(MessageSource.of(decoded)?.conversationID == "source-1")
        #expect(try JSON.decoder.decode(Item.self, from: JSON.encoder.encode(decoded)).source == decoded.source)
        #expect(ChatCache.folder == "chats-v29")
    }

    @Test func missingMalformedAndFutureFieldsDoNotDropTheItem() throws {
        for value in ["null", "false", "42", "[]", #"{"kind":42,"title":false}"#, #"{"kind":"future","title":42}"#] {
            let raw = #"{"id":"m","seq":1,"role":"user","kind":"text","text":"Update","source":\#(value)}"#
            let decoded = try JSON.decoder.decode(Item.self, from: Data(raw.utf8))
            #expect(decoded.text == "Update")
            if value.contains("future") { #expect(MessageSource.of(decoded)?.kind == "future") }
        }
        #expect(MessageSource.of(item()) == nil)
    }

    @Test func preciseLegacyRelayEnvelopeIsNotUserInput() {
        let message = item(relay())
        #expect(MessageSource.of(message)?.name == "Release & review")
        #expect(MessageSource.body(message) == "Ready for review.")
        #expect(MessageSource.of(item(relay().replacingOccurrences(of: "</persona-context>", with: ""))) == nil)
        #expect(MessageSource.of(item("Please inspect this example:\n" + relay())) == nil)
        #expect(MessageSource.of(item("⏰ Check this later")) == nil)
        #expect(MessageSource.of(item("📋 Review my notes")) == nil)
        var typed = message
        typed.clientMsgID = "sent-by-app"
        #expect(MessageSource.of(typed) == nil)
        typed.clientMsgID = nil
        typed.from = "Peer"
        #expect(MessageSource.of(typed) == nil)
        typed.from = nil
        typed.role = "assistant"
        #expect(MessageSource.of(typed) == nil)
    }

    @Test func legacySchedulingAndSupervisionStayOnSourceSide() {
        let scheduled = item("⏰ Morning review（定时任务，每 30 分钟）\n\nReview build status.") // i18n-ignore: exact legacy schedule fixture
        #expect(MessageSource.of(scheduled)?.kind == "patrol")
        #expect(MessageSource.body(scheduled) == "Review build status.")
        let supervision = item("""
        📋 督办：你派出去的任务有 1 个要你处理
        （这是 Persona 的督办消息，不是用户发的。这一轮默认折叠。）
        <persona-supervision level="triage" />
        1. Check the test report.
        """) // i18n-ignore: exact legacy supervision fixture
        #expect(MessageSource.of(supervision)?.kind == "supervision")
        #expect(MessageSource.body(supervision) == "1. Check the test report.")
        #expect(MessageSource.of(item("📋 督办：你派出去的任务有 1 个要你处理\nMy own notes")) == nil) // i18n-ignore: partial legacy envelope
    }

    @Test func structuredSourceWinsOverTextHeuristics() {
        var message = item(relay(), source: metadata("supervision", title: "Patrol"))
        message.clientMsgID = "runtime-generated"
        #expect(MessageSource.of(message)?.kind == "supervision")
        #expect(MessageSource.of(message)?.name == "Patrol")
        message.source = .object(["kind": .string("future-source")])
        #expect(MessageSource.of(message)?.kind == "future-source")
    }

    @Test func onlyAdjacentIdenticalSourceIdentitiesShareTheirLabel() {
        let a = item(source: metadata(), id: "a")
        let b = item(source: metadata(title: "Renamed review"), id: "b")
        let c = item(source: metadata(id: "source-2"), id: "c")
        let own = item(id: "own")
        let lines = ChatLines.sourceRuns([.row(.user(a)), .row(.user(b)), .row(.user(c)), .row(.user(own)), .row(.user(a))])
        #expect(lines.map(\.showsSource) == [true, false, true, true, true])
        #expect(EdgeScrubState.marks(lines).map(\.id) == ["own"])
        let separated = ChatLines.sourceRuns([.row(.user(a)), .row(.assistant(own)), .row(.user(b))])
        #expect(separated.last?.showsSource == true)
    }

    @Test(arguments: ["notice", "patrol", "followup", "extension", "conversation"])
    func promotedBackgroundSourcesUseCompactHeadersInTheMainTimeline(kind: String) {
        let message = item("Model-facing details.", source: metadata(kind))
        let row = ChatLine.row(.user(message))
        let shown = ChatLines.sourceRuns([row], compactBackgroundSources: true)
        #expect(shown.first?.compactSourceLabel == (kind == "conversation" ? nil : "Release review"))
        #expect(ChatLines.sourceRuns([row]).first?.compactSourceLabel == nil)

        var child = row
        child.inFoldedRound = true
        #expect(ChatLines.sourceRuns([child], compactBackgroundSources: true).first?.compactSourceLabel == nil)
    }

    @Test func watchPreservesProvenanceAndStripsTheModelEnvelope() {
        let result = WatchMessage.latest([item(relay())])
        #expect(result.first?.source?.kind == "conversation")
        #expect(result.first?.text == "Ready for review.")
    }

    @Test func persistedMetadataAndUserSentinelsAreAuthoritative() {
        func wrap(_ body: String, metadata: String) -> String {
            "<persona-context kind=\"message-source\" title=\"\">\n" + metadata + "\n</persona-context>\n" + body
        }
        let persisted = item(wrap("Ready", metadata: #"{"kind":"patrol","title":"Morning review","conversation_id":"source-1"}"#))
        #expect(MessageSource.of(persisted)?.kind == "patrol")
        #expect(MessageSource.body(persisted) == "Ready")
        #expect(ContextRef.parse(persisted.text ?? "").refs.isEmpty)
        #expect(WatchText.shown(persisted.text ?? "") == "Ready")
        for invalid in [#"{"author":"user"}"#, #"{"kind":42}"#, "not json"] {
            let protected = item(wrap(relay(), metadata: invalid))
            #expect(MessageSource.of(protected) == nil)
            #expect(Injected.of(protected) == nil)
            let nested = item(wrap(persisted.text ?? "", metadata: invalid))
            #expect(MessageSource.of(nested) == nil)
            let scheduled = item(wrap("⏰ Morning review（定时任务）\n\nReview the build.", metadata: invalid)) // i18n-ignore: legacy schedule fixture
            #expect(MessageSource.of(scheduled) == nil)
            #expect(Injected.of(scheduled) == nil)
        }
        let context = "<persona-context kind=\"context\" title=\"Selected notes\" url=\"\">Keep this context</persona-context>\n"
        let withContext = item(context + relay())
        #expect(MessageSource.of(withContext)?.kind == "conversation")
        #expect(ContextRef.parse(MessageSource.body(withContext)).refs.map(\.title) == ["Selected notes"])
        #expect(MessageSource.of(item(relay().replacingOccurrences(of: "发回 source-1", with: "发回 source-2"))) == nil) // i18n-ignore: mismatched relay ids
    }

    @Test func aRelayCannotConsumeAnUnrelatedPendingMessage() {
        let external = item("Update", source: metadata())
        #expect(!PendingMessage.arrived(PendingMessage(text: "Update", images: [], createdAt: nil), as: external))
    }

    /// Select Text in its menu (`InPlaceSelect`): the lifted card has its words in a text view.
    @Test func aLiftedSourceMessageHasItsWordsToSelect() async throws {
        let message = Item(id: "sup#0", seq: 1, role: "user", kind: .text, text: "Two tasks need a look")
        let menu = MessageMenu()
        let card = SourceMessage(item: message, source: MessageSource(kind: "supervision", title: "Retry loop"))
            .environment(menu).environment(\.liftCopy, true).environment(\.liftSelect, InPlaceSelect(at: nil))
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow()
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 600)
        window.rootViewController = UIHostingController(rootView: card)
        window.isHidden = false
        defer { window.isHidden = true }
        func words(_ view: UIView) -> [String] { ((view as? UITextView).map { [$0.text ?? ""] } ?? []) + view.subviews.flatMap(words) }
        for _ in 0..<40 where words(window).isEmpty {
            window.layoutIfNeeded()
            try await Task.sleep(for: .milliseconds(50))
        }
        #expect(words(window).contains { $0.contains("Two tasks need a look") })
    }

    // MARK: A message the page cut

    private static let ending = "Last line: approve the refund"

    /// The hub, holding its answers back until told.
    private final class Hub {
        var asked = 0
        var answers: [CheckedContinuation<String, Error>] = []
        func read() async throws -> String {
            asked += 1
            return try await withCheckedThrowingContinuation { answers.append($0) }
        }
        func answer(_ result: Result<String, Error>) { answers.removeFirst().resume(with: result) }
    }

    /// A long source message never opened in the chat, and what lifts it, on a screen.
    private func onScreen(_ menu: MessageMenu, _ hub: Hub, compact: String?) -> UIWindow {
        var message = Item(id: "sup#0", seq: 1, role: "user", kind: .text, text: "First line: two tasks need a look")
        message.fullSize = 90_000
        let page = ZStack {
            SourceMessage(item: message, source: MessageSource(kind: "supervision", title: "Retry loop"), compactLabel: compact)
            MessageLiftLayer(menu: menu)
        }
        .environment(menu)
        .environment(\.loadFullText, { _ in try await hub.read() })
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow()
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.rootViewController = UIHostingController(rootView: page)
        window.isHidden = false
        return window
    }

    private func until(_ window: UIWindow, _ done: () -> Bool) async throws {
        for _ in 0..<60 where !done() {
            window.layoutIfNeeded()
            try await Task.sleep(for: .milliseconds(50))
        }
    }

    /// Presses the message, again until its row, which has just come on screen, takes it.
    private func press(_ window: UIWindow, _ menu: MessageMenu, selecting: Bool = false) async throws {
        try await until(window) {
            guard menu.lift == nil else { return true }
            menu.selected = menu.selected == nil ? "sup#0" : nil
            menu.selectAfterLift = selecting ? "sup#0" : nil
            return false
        }
        try #require(menu.lift != nil)
    }

    private func selected(_ view: UIView) -> [String] {
        ((view as? UITextView).map { [$0.text ?? ""] } ?? []) + view.subviews.flatMap(selected)
    }

    private func tap(_ placement: MessageFooterPlacement, _ menu: MessageMenu) throws {
        let bar = try #require(menu.lift?.bar)
        try #require(MessageActionBar.actions(for: bar, menu: menu, placement: nil).first { $0.placement == placement }).perform()
    }

    private var whole: String { (["First line: two tasks need a look"] + (2...40).map { "Line \($0)" } + [Self.ending]).joined(separator: "\n") }

    /// Lifted without having been opened: Select Text has every word once the hub answers, and nothing before.
    @Test(arguments: [nil, "Morning check"]) func selectTextOnACutMessageWaitsForAllOfIt(compact: String?) async throws {
        let menu = MessageMenu(), hub = Hub()
        let window = onScreen(menu, hub, compact: compact)
        defer { window.isHidden = true }
        try await press(window, menu, selecting: true)
        try await until(window) { hub.asked > 0 }
        #expect(selected(window).isEmpty) // not the start of it
        try #require(hub.asked == 1)
        hub.answer(.success(whole))
        try await until(window) { selected(window).contains { $0.contains(Self.ending) } }
        #expect(selected(window).contains { $0.contains("First line") && $0.contains(Self.ending) })
        #expect(hub.asked == 1)
    }

    /// Tapped before the hub answers, Copy, Quote, Forward and Share run with all of the message, once it has.
    @Test(arguments: [MessageFooterPlacement.copy, .quote, .forward, .shareImage])
    func theBarNeverHandsOverTheStartOfACutMessage(_ placement: MessageFooterPlacement) async throws {
        let menu = MessageMenu(), hub = Hub()
        var got: [String] = []
        menu.quote = { text, _, _, _ in got.append(text) }
        if placement == .forward { menu.forward = { got.append($0.text) } }
        UIPasteboard.general.string = "before"
        let window = onScreen(menu, hub, compact: nil)
        defer { window.isHidden = true }
        try await press(window, menu)
        try await until(window) { hub.asked > 0 }
        try tap(placement, menu)
        #expect(got.isEmpty && menu.sharing == nil && UIPasteboard.general.string == "before")
        try #require(hub.asked == 1)
        hub.answer(.success(whole))
        func words() -> String? {
            switch placement {
            case .copy: UIPasteboard.general.string
            case .shareImage: menu.sharing?.text
            default: got.first
            }
        }
        try await until(window) { words()?.contains(Self.ending) == true }
        #expect(words()?.contains(Self.ending) == true)
        #expect(menu.lift == nil) // done, it closes
    }

    /// The hub cannot be reached: the lifted message says so, nothing is copied, and another try gets it all.
    @Test func aCutMessageThatCannotBeReadSaysSo() async throws {
        let menu = MessageMenu(), hub = Hub()
        UIPasteboard.general.string = "before"
        let window = onScreen(menu, hub, compact: nil)
        defer { window.isHidden = true }
        try await press(window, menu)
        try await until(window) { hub.asked > 0 }
        #expect(menu.lift?.reading == .reading)
        try tap(.copy, menu)
        hub.answer(.failure(URLError(.notConnectedToInternet)))
        try await until(window) { menu.lift?.reading != .reading }
        #expect(menu.lift?.reading == .failed(String(localized: "Can't reach the hub")))
        #expect(UIPasteboard.general.string == "before")
        menu.readLift()
        try await until(window) { hub.asked > 1 }
        hub.answer(.success(whole))
        try await until(window) { menu.lift?.bar.rest == nil }
        #expect(menu.lift?.reading == .read(whole) && menu.lift?.bar.text.contains(Self.ending) == true)
        #expect(UIPasteboard.general.string == "before") // the tap that failed is not kept
    }

    /// A swipe or a shortcut on the row itself, nothing lifted; one for a chat that is no longer shown is dropped.
    @Test func aCutMessagesRowActionsWaitTooAndStayInTheirChat() async throws {
        let menu = MessageMenu(), hub = Hub()
        let here = SessionKey(machineID: "box", sessionID: "a"), there = SessionKey(machineID: "box", sessionID: "b")
        let bar = MessageBarInfo(id: "sup#0", text: "First line", isUser: false, pending: false,
                                 rest: MessageRest(read: { try await hub.read() }, words: { $0 }))
        var got: [String] = []
        for (next, expected) in [(here, [whole]), (there, [])] as [(SessionKey, [String])] {
            got = []
            menu.shows(here, viewing: nil, readOnly: false)
            menu.withWhole(bar) { got.append($0.text) }
            for _ in 0..<40 where hub.answers.isEmpty { try await Task.sleep(for: .milliseconds(10)) }
            #expect(got.isEmpty)
            menu.shows(next, viewing: nil, readOnly: false)
            hub.answer(.success(whole))
            try await Task.sleep(for: .milliseconds(100))
            #expect(got == expected)
        }
    }

    /// The chat moves on, to another conversation or a sub-Agent, while a lifted message loads: it closes, and what was
    /// tapped never runs on the new one.
    @Test(arguments: [false, true]) func aLiftedMessageClosesWhenTheChatMovesOn(toSubagent: Bool) async throws {
        let menu = MessageMenu(), hub = Hub()
        let here = SessionKey(machineID: "box", sessionID: "a"), there = SessionKey(machineID: "box", sessionID: "b")
        let agent = Subagent(id: "x", sessionID: "a@x", type: "Explore", description: "Look", toolUseID: "t", running: true)
        var quoted: [String] = []
        menu.shows(here, viewing: nil, readOnly: false)
        let window = onScreen(menu, hub, compact: nil)
        defer { window.isHidden = true }
        try await press(window, menu)
        try await until(window) { hub.asked > 0 }
        menu.quote = { text, _, _, _ in quoted.append(text) }
        try tap(.quote, menu)
        menu.shows(here, viewing: nil, readOnly: false) // the same page again
        #expect(menu.lift != nil)
        menu.shows(toSubagent ? here : there, viewing: toSubagent ? agent : nil, readOnly: false)
        #expect(menu.lift == nil && menu.selected == nil)
        hub.answer(.success(whole))
        try await Task.sleep(for: .milliseconds(100))
        #expect(quoted.isEmpty && menu.lift == nil)
    }

    private func cutBar(_ hub: Hub, id: String = "other#0") -> MessageBarInfo {
        MessageBarInfo(id: id, text: "First line", isUser: false, pending: false,
                       rest: MessageRest(read: { try await hub.read() }, words: { $0 }))
    }

    /// Another message lifted while a swipe or a shortcut still reads its own: the earlier one does not run over it.
    @Test func liftingAMessageDropsAnEarlierRowAction() async throws {
        let menu = MessageMenu(), earlier = Hub(), hub = Hub()
        var got: [String] = []
        menu.withWhole(cutBar(earlier)) { got.append($0.text) }
        for _ in 0..<40 where earlier.answers.isEmpty { try await Task.sleep(for: .milliseconds(10)) }
        try #require(earlier.asked == 1)
        let window = onScreen(menu, hub, compact: nil)
        defer { window.isHidden = true }
        try await press(window, menu)
        try await until(window) { hub.asked > 0 }
        #expect(menu.copyToast == nil) // nothing is loading for it any more
        earlier.answer(.success(whole))
        try await Task.sleep(for: .milliseconds(100))
        #expect(got.isEmpty && menu.lift?.reading == .reading)
        hub.answer(.success(whole))
        try await until(window) { menu.lift?.bar.rest == nil }
        #expect(menu.lift?.reading == .read(whole))
    }

    /// Only the last action asked for runs, also when that one has all of its words at hand: Quote as a swipe asks for it,
    /// and shortcuts, which on a whole message run at once.
    @Test(arguments: [nil, .copy, .shareImage] as [MessageFooterPlacement?])
    func anActionOnAWholeMessageDropsAnEarlierRowAction(_ shortcut: MessageFooterPlacement?) async throws {
        let menu = MessageMenu(), hub = Hub()
        var ran: [String] = []
        menu.withWhole(cutBar(hub)) { _ in ran.append("earlier") }
        for _ in 0..<40 where hub.answers.isEmpty { try await Task.sleep(for: .milliseconds(10)) }
        try #require(hub.asked == 1)
        let short = MessageBarInfo(id: "short#0", text: "Short", isUser: false, pending: false)
        if let shortcut {
            let base = UIPlacementBucket(scope: .init("global"), regionId: MessageFooterPlacement.region.id,
                                         entries: [.init(id: shortcut.id, binding: .init(hosts: ["ios"]), visibility: .hidden)])
            let phone = UIPlacementBucket(scope: .init("ios:compact"), regionId: MessageFooterPlacement.region.id,
                                          entries: [.init(id: shortcut.id, visibility: .pinned)])
            let placement = UIPlacementProjection(layout: .init(baseline: [base], overrides: [phone]),
                                                  recommendation: .init(baseline: [base]), scope: .iPhone,
                                                  region: MessageFooterPlacement.region)
            try #require(MessageActionBar.actions(for: short, menu: menu, placement: placement, pinned: true).first).perform()
            #expect(shortcut == .copy ? UIPasteboard.general.string == "Short" : menu.sharing?.text == "Short")
            if shortcut == .copy { #expect(menu.copyToast?.style == .success) }
        } else {
            menu.withWhole(short) { ran.append($0.text) }
        }
        let expected = shortcut == nil ? ["Short"] : []
        #expect(ran == expected)
        hub.answer(.success(whole))
        try await Task.sleep(for: .milliseconds(100))
        #expect(ran == expected)
    }

    /// SwiftUI makes its accessibility elements only while something asks for them.
    private func automation(_ on: Bool) throws {
        let handle = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        let set = try #require(dlsym(handle, "_AXSSetAutomationEnabled"))
        typealias Enable = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: Enable.self)(on ? 1 : 0)
    }

    /// Quote on the row of a cut message that came with an HTML page has all of its words, then the page's name. So has
    /// Copy, on the pasteboard it was given.
    @Test func quoteAndCopyOnACutMessageHaveAllOfItAndItsPages() async throws {
        try automation(true)
        defer { try? automation(false) }
        let board = UIPasteboard.withUniqueName()
        defer { UIPasteboard.remove(withName: board.name) }
        let reply = Item(id: "reply#0", seq: 2, role: "assistant", kind: .text, text: "First line")
        let page = try JSON.decoder.decode(Item.self, from: Data(#"""
        {"id":"reply#1","seq":2,"role":"assistant","kind":"visualization","visualization":{"path":"latency.html","title":"Latency by region"}}
        """#.utf8))
        let expected = whole + "\n\n" + ReplyPage.label("Latency by region")
        let menu = MessageMenu(), hub = Hub()
        var quoted: [String] = []
        menu.items = { [reply, page] }
        menu.quote = { text, _, _, _ in quoted.append(text) }
        menu.swipeQuotes = true
        let rest = MessageRest(read: { try await hub.read() }, words: { $0 })
        let row = Text(verbatim: "First line")
            .messageActionBar(id: reply.id, text: "First line", isUser: false, starItem: reply, rest: rest)
            .environment(menu)
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(rootView: row)
        window.isHidden = false
        defer { window.isHidden = true }
        let name = String(localized: "Quote")
        func quote() -> UIAccessibilityCustomAction? {
            RuntimeCLI.elements(matching: [:]).filter { RuntimeCLI.view(of: $0.object)?.window === window }
                .lazy.compactMap { ($0.object.accessibilityCustomActions ?? []).first { $0.name == name } }.first
        }
        try await until(window) { quote() != nil }
        let action = try #require(quote())
        _ = action.actionHandler?(action)
        try await until(window) { !hub.answers.isEmpty }
        try #require(hub.answers.count == 1)
        #expect(quoted.isEmpty)
        hub.answer(.success(whole))
        try await until(window) { !quoted.isEmpty }
        #expect(quoted == [expected])

        UIPasteboard.general.string = "before"
        let bar = MessageBarInfo(id: reply.id, text: "First line", isUser: false, pending: false, starItem: reply, rest: rest)
        try #require(MessageActionBar.actions(for: bar, menu: menu, placement: nil, pasteboard: board).first { $0.placement == .copy }).perform()
        try await until(window) { !hub.answers.isEmpty }
        try #require(hub.answers.count == 1)
        hub.answer(.success(whole))
        try await until(window) { board.string != nil }
        #expect(board.string == expected)
        #expect(UIPasteboard.general.string == "before")
    }

    /// With collaboration roles on, a supervision message is a card: its Quote in the chat has all of the message too.
    @Test func quoteOnACutSupervisionCardHasAllOfIt() async throws {
        try automation(true)
        defer { try? automation(false) }
        let folder = FileManager.default.temporaryDirectory.appending(path: "supervision-card-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }
        let hub = FakeHub(), model = AppModel(stateFolder: folder)
        model.linkHooksForTests = (transport: hub.client.transport!, socket: { SyncSocket() })
        model.connectOnly(.demo)
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.linksUpForTests = true
        let group = try #require(model.hub?.group)
        let key = SessionKey(group: group, machineID: "box", sessionID: "conv-sup")
        let session = #"{"machine_id":"box","session_id":"conv-sup","title":"Main","status":"idle","state":"idle","assistant":true,"manager":"assistant","cwd":"/tmp"}"#
        hub.on("GET", "/api/v1/assistant", json: """
        {"manager":"assistant","machine_id":"box","launcher":"runner","cwd":"/tmp","main":"conv-sup","collaboration_roles":true,"conversations":[\(session)]}
        """)
        hub.on("GET", "/api/v1/sessions/box/conv-sup/items", json: """
        {"items":[{"id":"sup#0","seq":1,"role":"user","kind":"text","text":"First line: two tasks need a look","full_size":90000,"source":{"kind":"supervision","title":"Retry loop"}}],"history":"h1","has_more":false}
        """)
        hub.on("GET", "/api/v1/sessions/box/conv-sup/items/sup%230/full", json: """
        {"id":"sup#0","seq":1,"role":"user","kind":"text","text":"First line: two tasks need a look\\n\(Self.ending)"}
        """)
        model.applySessions([MachineRef(group: group, id: "box"): [try JSON.decoder.decode(Session.self, from: Data(session.utf8))]])
        await model.refreshAssistant()
        try #require(model.collaborationRolesEnabled(for: key))
        await model.loadInitial(key)
        try #require(model.chat(key).items.first?.fullSize == 90_000)

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(rootView: NavigationStack { ChatView(key: key) }.environment(model))
        window.isHidden = false
        defer { window.isHidden = true }
        func elements() -> [RuntimeCLI.Element] {
            RuntimeCLI.elements(matching: [:]).filter { RuntimeCLI.view(of: $0.object)?.window === window }
        }
        let name = String(localized: "Quote")
        func quote() -> UIAccessibilityCustomAction? {
            elements().lazy.compactMap { ($0.object.accessibilityCustomActions ?? []).first { $0.name == name } }.first
        }
        try await until(window) { quote() != nil }
        #expect(elements().contains { $0.id == "supervision-role-activity" }) // the card, not a source message
        let action = try #require(quote())
        _ = action.actionHandler?(action)
        try await until(window) { model.composerContexts[key]?.isEmpty == false }
        let words = try #require(model.composerContexts[key]?.first?.text)
        #expect(words.contains("First line") && words.contains(Self.ending))
    }
}
