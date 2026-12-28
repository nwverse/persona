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
    private func onScreen(_ menu: MessageMenu, _ hub: Hub, compact: String?, pin: ChatPin? = nil) -> UIWindow {
        var message = Item(id: "sup#0", seq: 1, role: "user", kind: .text, text: "First line: two tasks need a look")
        message.fullSize = 90_000
        let page = ZStack {
            SourceMessage(item: message, source: MessageSource(kind: "supervision", title: "Retry loop"), compactLabel: compact)
            MessageLiftLayer(menu: menu)
        }
        .environment(menu)
        .environment(\.loadFullText, { _ in try await hub.read() })
        .environment(\.chatPin, pin)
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

    // MARK: Reading the rest of a cut message leaves the chat where it is

    /// Lifting a cut message, and Copy and Quote on it, read the rest of it: its row stays closed, so the chat is not told
    /// that a row opened (it would stop following the newest end).
    @Test(arguments: [nil, .copy, .quote] as [MessageFooterPlacement?])
    func readingTheRestOfAClosedMessageOpensNothing(_ action: MessageFooterPlacement?) async throws {
        let menu = MessageMenu(), hub = Hub(), pin = ChatPin()
        var toggles: [Bool] = []
        pin.toggled = { toggles.append($0); return (keep: false, rise: false) }
        var quoted: [String] = []
        menu.quote = { text, _, _, _ in quoted.append(text) }
        let window = onScreen(menu, hub, compact: nil, pin: pin)
        defer { window.isHidden = true }
        try await press(window, menu)
        try await until(window) { hub.asked > 0 }
        if let action { try tap(action, menu) }
        try #require(hub.asked == 1)
        hub.answer(.success(whole))
        try await until(window) { action == nil ? menu.lift?.reading == .read(whole) : menu.lift == nil }
        #expect(action == nil ? menu.lift?.reading == .read(whole) : menu.lift == nil)
        if action == .quote { #expect(quoted.first?.contains(Self.ending) == true) }
        #expect(toggles.isEmpty)
    }

    /// Opened, also while Quote reads the rest: the row opens in place, and so does the rest under it, once.
    @Test(arguments: [false, true]) func openingACutMessageHoldsItsPlace(whileQuoteReads: Bool) async throws {
        try automation(true)
        defer { try? automation(false) }
        let menu = MessageMenu(), hub = Hub(), pin = ChatPin()
        var toggles: [Bool] = []
        pin.toggled = { toggles.append($0); return (keep: false, rise: false) }
        var quoted: [String] = []
        menu.quote = { text, _, _, _ in quoted.append(text) }
        menu.swipeQuotes = true
        let window = onScreen(menu, hub, compact: nil, pin: pin)
        defer { window.isHidden = true }
        if whileQuoteReads {
            try await until(window) { quoteAction(window) != nil }
            let quote = try #require(quoteAction(window))
            _ = quote.actionHandler?(quote)
            try await until(window) { hub.asked == 1 }
        }
        #expect(toggles.isEmpty)
        try await until(window) { element("message-source-toggle-sup#0", window) != nil }
        #expect(try #require(element("message-source-toggle-sup#0", window)).object.accessibilityActivate())
        let asks = whileQuoteReads ? 2 : 1
        try await until(window) { hub.asked == asks }
        try #require(hub.asked == asks)
        #expect(toggles == [false])
        hub.answer(.success(whole))
        try await until(window) { toggles.count > 1 }
        #expect(toggles == [false, false])
        if whileQuoteReads {
            hub.answer(.success(whole)) // the same words again: nothing more opens
            try await until(window) { !quoted.isEmpty }
            try await Task.sleep(for: .milliseconds(200))
            #expect(quoted.count == 1 && quoted[0].contains(Self.ending))
            #expect(toggles == [false, false])
        }
    }

    private enum Reader: String, CaseIterable { case following, readingUp }

    /// In the chat: Quote on a cut message at the newest end leaves the chat following, and the replies after it come into
    /// view; further up, it leaves the list where it was read.
    @Test(arguments: Reader.allCases) private func quoteOnACutMessageLeavesTheChatWhereItIs(_ reader: Reader) async throws {
        let chat = try await CutChat(self)
        defer { chat.close() }
        if reader == .readingUp { try await chat.scroll(up: 120) }
        let top = try #require(chat.pin.screenY("source-cut#0"))
        try await until(chat.window) { quoteAction(chat.window) != nil }
        let quote = try #require(quoteAction(chat.window))
        _ = quote.actionHandler?(quote)
        try await until(chat.window) { chat.model.composerContexts[chat.key]?.isEmpty == false }
        #expect(chat.model.composerContexts[chat.key]?.first?.text.contains(Self.ending) == true)
        try await Task.sleep(for: .milliseconds(500))
        #expect(!chat.pin.holding)
        if reader == .readingUp {
            #expect(try #require(chat.pin.measuredNewestGap) > 60)
            #expect(try abs(#require(chat.pin.screenY("source-cut#0")) - top) < 2)
        } else {
            try await chat.reply()
            #expect(try #require(chat.pin.measuredNewestGap) < 2)
        }
    }

    /// In the chat: opened at the newest end, the message is held where the user reads it, as before.
    @Test func openingACutMessageInTheChatHoldsIt() async throws {
        let chat = try await CutChat(self)
        defer { chat.close() }
        try await until(chat.window) { element("message-source-toggle-cut#0", chat.window) != nil }
        #expect(try #require(element("message-source-toggle-cut#0", chat.window)).object.accessibilityActivate())
        try await until(chat.window) { chat.asked }
        try await Task.sleep(for: .milliseconds(500))
        #expect(chat.pin.holding)
        try await chat.reply()
        #expect(try #require(chat.pin.measuredNewestGap) > 100)
    }

    private func element(_ id: String, _ window: UIWindow) -> RuntimeCLI.Element? {
        RuntimeCLI.elements(matching: ["id": id]).first { RuntimeCLI.view(of: $0.object)?.window === window }
    }

    private func quoteAction(_ window: UIWindow) -> UIAccessibilityCustomAction? {
        let name = String(localized: "Quote")
        return RuntimeCLI.elements(matching: ["idPrefix": "message-source"]).filter { RuntimeCLI.view(of: $0.object)?.window === window }
            .lazy.compactMap { ($0.object.accessibilityCustomActions ?? []).first { $0.name == name } }.first
    }

    /// A chat at its newest end, whose last message is a relayed one the page cut.
    @MainActor private final class CutChat {
        let window: UIWindow, model: AppModel, key: SessionKey, pin: ChatPin
        private let hub = FakeHub(), folder: URL, tests: MessageSourceTests
        /// A chat of its own: where one was left is remembered for the next time it opens.
        private let id = "conv-cut-" + UUID().uuidString.lowercased()
        private var path: String { "/api/v1/sessions/box/\(id)/items" }
        var asked: Bool { !hub.sent("GET", path + "/cut%230/full").isEmpty }

        init(_ tests: MessageSourceTests) async throws {
            self.tests = tests
            let path = "/api/v1/sessions/box/\(id)/items"
            try tests.automation(true)
            folder = FileManager.default.temporaryDirectory.appending(path: "cut-chat-\(UUID().uuidString)")
            model = AppModel(stateFolder: folder)
            model.linkHooksForTests = (transport: hub.client.transport!, socket: { SyncSocket() })
            model.connectOnly(.demo)
            model.forgetRestoredForTests()
            model.apiForTests = hub.client
            model.linksUpForTests = true
            let group = try #require(model.hub?.group)
            key = SessionKey(group: group, machineID: "box", sessionID: id)
            let session = #"{"machine_id":"box","session_id":"\#(id)","title":"Main","status":"idle","state":"idle","cwd":"/tmp","agent":"claude"}"#
            // As much of it as the page brings: more than the closed row shows.
            let start = tests.whole.split(separator: "\n").prefix(20).joined(separator: "\\n")
            let cut = #"{"id":"cut#0","seq":30,"role":"user","kind":"text","text":"\#(start)","full_size":90000,"source":{"kind":"conversation","id":"source-1","title":"Release review"}}"#
            let earlier = (1..<30).map { #"{"id":"m\#($0)#0","seq":\#($0),"role":"\#($0 % 2 == 0 ? "assistant" : "user")","kind":"text","text":"Earlier reply \#($0)\n\nIts second paragraph"}"# }
            hub.on("GET", path, json: #"{"items":[\#((earlier + [cut]).joined(separator: ","))],"has_more":false}"#)
            let words = tests.whole.replacingOccurrences(of: "\n", with: "\\n")
            hub.on("GET", path + "/cut%230/full", json: #"{"id":"cut#0","seq":30,"role":"user","kind":"text","text":"\#(words)"}"#)
            model.applySessions([MachineRef(group: group, id: "box"): [try JSON.decoder.decode(Session.self, from: Data(session.utf8))]])
            await model.loadInitial(key)
            try #require(model.chat(key).items.last?.fullSize == 90_000)
            let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
            let window = UIWindow(windowScene: scene), shown = key
            window.rootViewController = UIHostingController(rootView: NavigationStack { ChatView(key: shown) }
                .environment(model).environment(\.tabIsActive, true).environment(\.scenePhase, .active))
            window.makeKeyAndVisible()
            self.window = window
            func probe(in view: UIView) -> ChatPin? {
                (view as? ChatPin.Finder.Probe)?.pin ?? view.subviews.lazy.compactMap(probe).first
            }
            try await tests.until(window) { probe(in: window)?.screenY("source-cut#0") != nil }
            pin = try #require(probe(in: window))
            try await Task.sleep(for: .seconds(1)) // the chat settles where it was opened
            try #require(try #require(pin.measuredNewestGap) < 2 && !pin.holding)
        }

        /// The user's finger takes the list, moves it and lets go.
        func scroll(up: CGFloat) async throws {
            let list = try #require(pin.list), touch = try #require(PagePerf.touchers[ObjectIdentifier(pin)])
            touch(list, true)
            list.contentOffset.y += up
            try await Task.sleep(for: .milliseconds(200))
            touch(list, false)
            try await Task.sleep(for: .milliseconds(300))
        }

        /// More than a screen of replies comes in.
        func reply() async throws {
            for seq in 31...36 {
                let text = (1...12).map { "Line \($0) of reply \(seq)" }.joined(separator: "\n\n")
                model.chat(key).merge([Item(id: "m\(seq)#0", seq: seq, role: "assistant", kind: .text, text: text)])
                try await Task.sleep(for: .milliseconds(150))
            }
            try await Task.sleep(for: .milliseconds(700))
        }

        func close() {
            window.isHidden = true
            try? tests.automation(false)
            try? FileManager.default.removeItem(at: folder)
        }
    }
}
