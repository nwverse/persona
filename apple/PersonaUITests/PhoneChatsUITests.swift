import XCTest

/// A paired, isolated iPhone. Use MOCK_MANAGERS=1 for the shared Agent list, search and return cases.
/// Every interaction uses the actual shell, including touches that cross stacks.
@MainActor final class PhoneChatsUITests: XCTestCase {
    private let app = XCUIApplication()
    private let longChat = "server/b2e4d6f8-0000-4000-8000-000000000004"
    private let main = "server/b2e4d6f8-0000-4000-8000-000000000001"
    private let agent = "macbook/a1f3c2d4-0000-4000-8000-000000000001"

    // Explicit appearance overrides for tests verifying floating-capsule vs full-bar chrome regardless of default.
    private let fullBars = ["-chat.compactFloatingChrome", "NO"]
    private let floatingBars = ["-chat.compactFloatingChrome", "YES"]

    private func launch(_ extra: [String] = [], phoneChats: Bool = true) throws {
        continueAfterFailure = false
        let hub = try XCTUnwrap(ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"])
        guard let url = URL(string: hub), ["localhost", "127.0.0.1"].contains(url.host) else { throw XCTSkip("Use the loopback fixture") }
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-AppleLanguages", "(zh-Hans)", "-labs.phoneChats", phoneChats ? "YES" : "NO",
                               "-app.navigation", "sidebar", "-showScrollState", "YES", "-dev.openChat", ""] + extra
        app.launchPinned(navigation: false)
    }

    private func item(_ id: String) -> XCUIElement {
        let label: String
        switch id {
        case "assistant-new": label = "新对话"
        case "assistant-session-copy-id": label = "拷贝会话 ID"
        case "phone-agent-controls": label = "Agent 操作"
        default: return app.descendants(matching: .any)[id].firstMatch
        }
        let row = NSPredicate(format: "identifier == %@ OR (identifier == '' AND label == %@)", id, label)
        return app.buttons.matching(row).element
    }

    private func tap(_ id: String) {
        let target = item(id)
        XCTAssertTrue(target.waitForExistence(timeout: 12), "Missing \(id)")
        target.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5)).tap()
    }

    private func drag(_ source: String, to target: XCUICoordinate) {
        let start = item(source)
        XCTAssertTrue(start.waitForExistence(timeout: 8))
        start.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5))
            .press(forDuration: 0.65, thenDragTo: target, withVelocity: .slow, thenHoldForDuration: 0.25)
    }

    private func position(_ id: String, _ x: CGFloat = 0.5) -> XCUICoordinate {
        item(id).coordinate(withNormalizedOffset: .init(dx: x, dy: 0.5))
    }

    func testDragEditCancelAndEmptyResults() throws {
        try launch(["-openAssistant", main] + fullBars)
        let key = NSPredicate(format: "label CONTAINS %@", "key=" + main)
        let state = item("chat.scrollState")
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: key, object: state)], timeout: 15), .completed)
        let composer = item("shell-composer-field")
        XCTAssertTrue(composer.waitForExistence(timeout: 10))
        let before = composer.frame.midY
        tap("phone-tab-more")
        XCTAssertTrue(item("more-card-agents").waitForExistence(timeout: 12))
        let search = item("more-search")
        let baseline = search.frame.midY
        XCTAssertEqual(before, baseline, accuracy: 5, "Compare the two resting fields before editing as well as after")
        drag("more-card-agents", to: position("phone-bar"))
        XCTAssertTrue(item("phone-bar-done").waitForExistence(timeout: 5))
        XCTAssertTrue(item("phone-tab-agents").exists)
        tap("more-card-inbox")
        XCTAssertTrue(item("phone-tab-inbox").waitForExistence(timeout: 5))
        drag("phone-tab-inbox", to: position("phone-bar", 0.26))
        XCTAssertLessThan(item("phone-tab-inbox").frame.midX, item("phone-tab-agents").frame.midX)
        drag("phone-tab-inbox", to: app.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.45)))
        XCTAssertTrue(item("more-card-inbox").waitForExistence(timeout: 4))
        tap("phone-bar-cancel")
        XCTAssertTrue(item("more-card-agents").waitForExistence(timeout: 4))
        XCTAssertFalse(item("phone-tab-inbox").exists)
        tap("more-search")
        search.typeText("zzzzzzzz")
        XCTAssertTrue(item("more-card-inbox").waitForNonExistence(timeout: 5))
        tap("phone-bar-edit")
        tap("more-card-agents")
        drag("phone-tab-agents", to: app.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.4)))
        XCTAssertTrue(item("more-card-agents").waitForExistence(timeout: 4))
        tap("phone-bar-done")
        XCTAssertTrue(search.waitForExistence(timeout: 4))
        XCTAssertEqual(search.frame.midY, baseline, accuracy: 3)
        tap("phone-tab-assistant")
        XCTAssertTrue(composer.waitForExistence(timeout: 10))
        XCTAssertTrue(key.evaluate(with: state))
        XCTAssertEqual(composer.frame.midY, baseline, accuracy: 5)
    }

    func testSearchNewDraftAndAgentCard() throws {
        try launch(["-openAssistant", main] + fullBars)
        tap("assistant-sidebar-button")
        let rows = app.buttons.matching(identifier: "sidebar-conversation")
        XCTAssertTrue(rows.firstMatch.waitForExistence(timeout: 8))
        tap("assistant-sidebar-search")
        let search = item("assistant-sidebar-search")
        search.typeText("zzzzzzzz")
        XCTAssertTrue(rows.firstMatch.waitForNonExistence(timeout: 8))
        XCTAssertTrue(item("sidebar-main").exists)
        XCTAssertTrue(app.drawerNewChatButton.exists)
        tap("sidebar-new")
        let welcome = item("assistant-welcome")
        XCTAssertTrue(welcome.waitForExistence(timeout: 8))
        tap("shell-composer-field")
        let field = item("shell-composer-field")
        field.typeText("starter")
        let draft = try XCTUnwrap(field.value as? String)
        XCTAssertTrue(draft.hasSuffix("starter"))
        XCUIDevice.shared.press(.home)
        XCTAssertTrue(app.wait(for: .runningBackground, timeout: 5) || app.state == .runningBackgroundSuspended)
        app.terminate()
        // Restore the draft with the full Assistant menu used below, not the corner menu.
        try launch(fullBars)
        XCTAssertTrue(welcome.waitForExistence(timeout: 15))
        let restored = NSPredicate(format: "value == %@", draft)
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: restored, object: field)], timeout: 8), .completed)
        tap("shell-composer-field")
        app.typeKey("a", modifierFlags: .command)
        app.typeText(XCUIKeyboardKey.delete.rawValue)
        tap("assistant-sidebar-button")
        tap("sidebar-main")
        XCTAssertTrue(welcome.waitForNonExistence(timeout: 8))
        tap("phone-tab-more")
        tap("more-card-agents")
        XCTAssertTrue(item("agents-new").waitForExistence(timeout: 10))
        tap("phone-tab-assistant")
        tap("assistant-chat-more")
        XCTAssertTrue(item("assistant-new").waitForExistence(timeout: 8))
        tap("assistant-new")
        XCTAssertTrue(welcome.waitForExistence(timeout: 8))
    }

    func testDraftAndReadingAnchorSurviveBackgroundAndRelaunch() throws {
        try launch(["-openAssistant", longChat, "-composerBaseline", "YES", "-probes", "NO"])
        let state = item("chat.scrollState")
        XCTAssertTrue(state.waitForExistence(timeout: 20))
        let target = NSPredicate(format: "label CONTAINS %@", "key=" + longChat)
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: target, object: state)], timeout: 12), .completed)
        let field = item("shell-composer-field")
        if item("compact-floating-compose").waitForExistence(timeout: 2) { tap("compact-floating-compose") }
        tap("shell-composer-field")
        field.typeText("draft")
        let top = app.coordinate(withNormalizedOffset: .init(dx: 0.4, dy: 0.2))
        let bottom = app.coordinate(withNormalizedOffset: .init(dx: 0.4, dy: 0.63))
        for _ in 0..<3 { top.press(forDuration: 0.04, thenDragTo: bottom) }
        XCTAssertTrue(item("phone-tab-more").waitForExistence(timeout: 5), "dragging dismissed the keyboard")
        let read = NSPredicate(format: "label CONTAINS 'bottom=0' AND NOT label CONTAINS 'top=-' AND label CONTAINS 'mode=reading'")
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: read, object: state)], timeout: 10), .completed)
        let anchor = try XCTUnwrap(state.label.split(separator: " ").first { $0.hasPrefix("top=") }).dropFirst(4)
        let draft = try XCTUnwrap(field.value as? String)
        XCTAssertTrue(draft.hasSuffix("draft"))
        XCUIDevice.shared.press(.home)
        XCTAssertTrue(app.wait(for: .runningBackground, timeout: 5) || app.state == .runningBackgroundSuspended)
        app.terminate()
        XCTAssertTrue(app.wait(for: .notRunning, timeout: 8))
        try launch(["-composerBaseline", "YES", "-probes", "NO"])
        let resumed = NSPredicate(format: "label CONTAINS %@ AND label CONTAINS 'restoredVisible=1' AND label CONTAINS 'bottom=0'", "restored=" + anchor)
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: resumed, object: state)], timeout: 20), .completed)
        XCTAssertTrue(target.evaluate(with: state), "A checkpoint from another chat is not a restoration")
        XCTAssertTrue(field.waitForExistence(timeout: 8))
        XCTAssertEqual(field.value as? String, draft)
        let jump = app.buttons["回到最新"].firstMatch
        XCTAssertTrue(jump.waitForExistence(timeout: 8))
        jump.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5)).tap()
        let latest = NSPredicate(format: "label CONTAINS 'bottom=1' AND label CONTAINS 'arrow=0' AND label CONTAINS 'newestShown=1'")
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: latest, object: state)], timeout: 10), .completed)
        XCTAssertTrue(jump.waitForNonExistence(timeout: 3))
        tap("shell-composer-field")
        app.typeKey("a", modifierFlags: .command)
        app.typeText(XCUIKeyboardKey.delete.rawValue)
        XCTAssertFalse((field.value as? String)?.hasSuffix("draft") == true)
        XCUIDevice.shared.press(.home)
        XCTAssertTrue(app.wait(for: .runningBackground, timeout: 5) || app.state == .runningBackgroundSuspended)
    }

    func testSelectionSurvivesARelaunchAndTargetedOpensWin() throws {
        try launch(["-openAssistant", main] + fullBars)
        XCTAssertTrue(item("assistant-sidebar-button").waitForExistence(timeout: 15))
        let edge = app.coordinate(withNormalizedOffset: .init(dx: 0.015, dy: 0.49))
        edge.press(forDuration: 0.06, thenDragTo: app.coordinate(withNormalizedOffset: .init(dx: 0.83, dy: 0.5)))
        let mainRow = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@", "主对话")).firstMatch
        XCTAssertTrue(mainRow.waitForExistence(timeout: 8))
        XCTAssertFalse(item("shell-tab-agents").exists)
        let rows = app.buttons.matching(identifier: "sidebar-conversation")
        XCTAssertTrue(rows.firstMatch.waitForExistence(timeout: 8))
        let row = rows.firstMatch
        let name = row.label.components(separatedBy: CharacterSet(charactersIn: ",，")).first!
        row.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5)).tap()
        XCTAssertTrue(mainRow.waitForNonExistence(timeout: 5))
        let title = item("persona-avatar")
        XCTAssertTrue(title.waitForExistence(timeout: 8))
        XCTAssertTrue(title.label.contains(name))
        tap("phone-tab-more")
        tap("phone-tab-assistant")
        XCTAssertTrue(title.label.contains(name))
        app.terminate()
        try launch(fullBars)
        XCTAssertTrue(title.waitForExistence(timeout: 15))
        XCTAssertTrue(title.label.contains(name))
        app.terminate()
        try launch(["-openAssistant", longChat, "-simulateTap", agent, "-probes", "YES"])
        let exact = app.staticTexts.matching(identifier: "chat.scrollState").matching(NSPredicate(format: "label CONTAINS %@", agent)).firstMatch
        XCTAssertTrue(exact.waitForExistence(timeout: 20), "The exact Agent must open even without a pinned tab")
    }

    func testCompactAgentBarsFollowAppearanceExceptForTheTrialHeader() throws {
        // Cover default (unset, currently false), explicit YES, and explicit NO for both regular and trial roots.
        let modes: [(args: [String], floating: Bool)] = [([], false), (floatingBars, true), (fullBars, false)]
        for trial in [false, true] {
            for mode in modes {
                let floating = mode.floating
                let regular = trial ? [] : ["-tab", "dev", "-holdChromeOpen", "YES"]
                try launch(["-openSession", agent] + regular + mode.args, phoneChats: trial)
                let exact = app.staticTexts.matching(identifier: "chat.scrollState")
                    .matching(NSPredicate(format: "label CONTAINS %@", "key=" + agent)).firstMatch
                XCTAssertTrue(exact.waitForExistence(timeout: 20))
                let header = floating && !trial ? "chat-top-context" : "chat.title"
                XCTAssertTrue(item(header).waitForExistence(timeout: 8))
                XCTAssertEqual(item("chat-top-context").exists, floating && !trial)
                XCTAssertEqual(item("phone-agent-history").exists, trial)
                let input = item(floating ? "compact-floating-compose" : "shell-composer-field")
                XCTAssertTrue(input.waitForExistence(timeout: 8) && input.isHittable)
                if trial {
                    XCTAssertTrue(item("phone-agent-history").isHittable && item("chat.more").isHittable)
                    XCTAssertFalse(app.buttons["chat.title"].exists)
                }
                app.terminate()
            }
        }
    }

    /// Use MOCK_LONG_HISTORY=1 so the Agent can scroll away from the newest reply, even on a tall phone.
    func testAgentHistoryStaysPutWhenTheEmptyComposerFolds() throws {
        try launch(["-openSession", agent, "-probes", "YES"] + floatingBars)
        let history = item("phone-agent-history"), title = item("chat.title")
        XCTAssertTrue(history.waitForExistence(timeout: 20) && app.waitAgentsDrawn(true), app.shellTrace)
        let state = item("chat.scrollState")
        let latest = NSPredicate(format: "label CONTAINS %@ AND label CONTAINS 'bottom=1' AND label CONTAINS 'newestShown=1'", "key=" + agent)
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: latest, object: state)], timeout: 12), .completed)
        let y = title.frame.midY
        tap("compact-floating-compose")
        let field = item("shell-composer-field")
        XCTAssertTrue(field.waitForExistence(timeout: 8) && field.isHittable)
        let keyboard = app.keyboards.firstMatch
        XCTAssertTrue(keyboard.waitForExistence(timeout: 8))
        let start = app.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.27))
        start.press(forDuration: 0.05, thenDragTo: app.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5)))
        XCTAssertTrue(keyboard.waitForNonExistence(timeout: 5))
        // A change in keyboard height can consume a scroll delta. Drag again with the list at full height.
        start.press(forDuration: 0.05, thenDragTo: app.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.75)))
        XCTAssertTrue(item("compact-floating-compose").waitForExistence(timeout: 8))
        let away = NSPredicate(format: "label CONTAINS 'bottom=0' AND label CONTAINS 'arrow=1'")
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: away, object: state)], timeout: 8), .completed)
        XCTAssertTrue(item("compact-floating-scroll-bottom").waitForExistence(timeout: 8))
        XCTAssertEqual(title.frame.midY, y, accuracy: 1)
        XCTAssertTrue(history.isHittable && item("chat.more").isHittable)
        tap("compact-floating-scroll-bottom")
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: latest, object: state)], timeout: 10), .completed)
        tap("chat.more")
        tap("phone-agent-controls")
        XCTAssertTrue(app.sheets.firstMatch.waitForExistence(timeout: 8))
    }

    func testAgentListHistorySearchAndReturn() throws {
        try launch(["-openAssistant", main, "-probes", "YES"])
        func enterAgents() {
            XCTAssertTrue(app.waitAgentsDrawn(false), app.shellTrace)
            if item("phone-tab-agents").exists { tap("phone-tab-agents") }
            else { tap("phone-tab-more"); tap("more-card-agents") }
            XCTAssertTrue(app.waitAgentsDrawn(true), app.shellTrace)
            XCTAssertFalse(app.shellShown?.isMore ?? true)
        }
        let exact = app.staticTexts.matching(identifier: "chat.scrollState")
            .matching(NSPredicate(format: "label CONTAINS %@", "key=" + agent)).firstMatch
        func verifyFront() {
            XCTAssertTrue(app.waitAgentsDrawn(true), app.shellTrace)
            XCTAssertTrue(exact.waitForExistence(timeout: 15))
            XCTAssertTrue(item("phone-agent-history").isHittable)
            XCTAssertTrue(item("chat.more").isHittable)
            XCTAssertEqual(app.shellShown?.drawerOpen, false)
        }
        XCTAssertTrue(item("assistant-sidebar-button").waitForExistence(timeout: 15))
        XCTAssertTrue(item("assistant-top-context").waitForExistence(timeout: 8))
        enterAgents()
        if item("phone-agent-history").waitForExistence(timeout: 2) { tap("phone-agent-history") }
        XCTAssertTrue(item("agents-new").waitForExistence(timeout: 10))
        let search = app.searchFields.firstMatch
        XCTAssertTrue(search.waitForExistence(timeout: 8))
        search.tap()
        app.typeText("小组件")
        let row = app.descendants(matching: .any).matching(NSPredicate(format: "identifier == %@ AND label CONTAINS %@", "agents.row", "小组件")).firstMatch
        XCTAssertTrue(row.waitForExistence(timeout: 10))
        row.tap()
        verifyFront()
        tap("phone-agent-history")
        XCTAssertTrue(item("phone-agent-close").waitForExistence(timeout: 10))
        XCTAssertFalse(item("chat.more").isHittable)
        XCTAssertTrue(item("agents-new").isHittable && search.isHittable)
        XCTAssertFalse(item("assistant-sidebar-button").isHittable)
        tap("phone-agent-close")
        XCTAssertTrue(exact.waitForExistence(timeout: 10))
        verifyFront()
        let edge = app.coordinate(withNormalizedOffset: .init(dx: 0.015, dy: 0.5))
        edge.press(forDuration: 0.06, thenDragTo: app.coordinate(withNormalizedOffset: .init(dx: 0.85, dy: 0.5)))
        XCTAssertTrue(item("phone-agent-close").waitForExistence(timeout: 8))
        XCTAssertTrue(item("agents-new").isHittable && search.isHittable)
        XCTAssertFalse(item("chat.more").isHittable)
        app.swipeLeft()
        XCTAssertTrue(item("phone-agent-close").waitForNonExistence(timeout: 8))
        verifyFront()
        tap("phone-tab-assistant")
        XCTAssertTrue(item("assistant-sidebar-button").waitForExistence(timeout: 10))
        enterAgents()
        verifyFront()
        app.terminate()
        try launch(["-probes", "YES"])
        XCTAssertTrue(item("assistant-sidebar-button").waitForExistence(timeout: 15))
        enterAgents()
        verifyFront()
    }

    /// With one assistant, two different Agent sessions wait. The same badge must not be a second VoiceOver stop.
    func testAgentGroupsAndAnotherAgentsRequest() throws {
        try launch(["-openSession", agent, "-probes", "YES", "-dev.compact", "YES"])
        let history = item("phone-agent-history")
        XCTAssertTrue(history.waitForExistence(timeout: 20))
        XCTAssertTrue(app.waitAgentsDrawn(true), app.shellTrace)
        eventually("the shell reports other Agents waiting", within: 12) {
            guard history.isHittable, let value = history.value as? String, !value.isEmpty else { return ["No waiting badge"] }
            guard history.label == "Agents", value == "2 个需要你" else { return ["Unexpected Agent history announcement"] }
            return []
        }
        XCTAssertFalse(item("sidebar-button-needs").exists, "The visible badge must not repeat the button's value")
        tap("phone-agent-history")
        let target = "macbook/a1f3c2d4-0000-4000-8000-000000000002"
        let photos = "studio/a1f3c2d4-0000-4000-8000-000000000005"
        eventually("the three visible sections have disjoint session keys", within: 15) {
            guard self.item("phone-agent-close").isHittable, self.item("agents-new").isHittable,
                  let groups = self.app.probe("phone-agent-groups", as: [String: [String]].self, page: "agents"),
                  let needs = groups["needs"], needs.contains(target), needs.contains(photos),
                  let running = groups["running"], running.contains(self.agent),
                  let recent = groups["recent"], !recent.isEmpty else { return ["Waiting for grouped list"] }
            let keys = needs + running + recent
            return Set(keys).count == keys.count ? [] : ["One Agent appears more than once"]
        }
        let pending = app.descendants(matching: .any).matching(NSPredicate(format: "identifier == %@ AND label CONTAINS %@", "agents.interaction", "单元测试")).firstMatch
        XCTAssertTrue(pending.waitForExistence(timeout: 8) && pending.isHittable)
        pending.tap()
        let exact = app.staticTexts.matching(identifier: "chat.scrollState")
            .matching(NSPredicate(format: "label CONTAINS %@", "key=" + target)).firstMatch
        XCTAssertTrue(exact.waitForExistence(timeout: 12))
        XCTAssertTrue(app.waitAgentsDrawn(true), app.shellTrace)
        XCTAssertTrue(history.isHittable && item("chat.more").isHittable)
        XCTAssertEqual(app.shellShown?.drawerOpen, false)
        XCTAssertTrue(item("pending-cards").waitForExistence(timeout: 8))
        XCTAssertTrue(item("shell-composer-field").exists)
        XCTAssertFalse(item("compact-floating-compose").exists)
    }

    private func openCurrentAgentFiles() {
        let history = item("phone-agent-history")
        XCTAssertTrue(history.waitForExistence(timeout: 20))
        XCTAssertTrue(app.waitAgentsDrawn(true), app.shellTrace)
        tap("phone-agent-history")
        let field = app.searchFields.firstMatch
        XCTAssertTrue(field.waitForExistence(timeout: 8))
        field.tap()
        app.typeText("小组件")
        let current = app.buttons.matching(NSPredicate(format: "identifier == %@ AND label CONTAINS %@", "agents.row", "小组件")).firstMatch
        XCTAssertTrue(current.waitForExistence(timeout: 10) && current.isHittable)
        current.press(forDuration: 1.2)
        app.openAgentMenuMore()
        let files = app.buttons["文件"].firstMatch
        XCTAssertTrue(files.waitForExistence(timeout: 8) && files.isHittable)
        files.tap()
        let pane = item("files.pane")
        XCTAssertTrue(pane.waitForExistence(timeout: 15))
        XCTAssertEqual(app.shellShown?.drawerOpen, false)
    }

    func testSameAgentMessageLinkReturnsFromFilesAndHighlightsTheTarget() throws {
        try launch(["-openSession", agent, "-probes", "YES", "-dev.compact", "NO"])
        let answer = app.descendants(matching: .any).matching(NSPredicate(format: "identifier BEGINSWITH %@", "chat.answer.")).firstMatch
        XCTAssertTrue(answer.waitForExistence(timeout: 20))
        let identifier = answer.identifier
        let target = String(identifier.dropFirst("chat.answer.".count))
        XCTAssertFalse(target.isEmpty)
        openCurrentAgentFiles()
        var link = try XCTUnwrap(URLComponents(string: "persona://open/s/" + agent))
        link.queryItems = [URLQueryItem(name: "at", value: target)]
        app.open(try XCTUnwrap(link.url))
        XCTAssertTrue(item("files.pane").waitForNonExistence(timeout: 10))
        let highlighted = app.descendants(matching: .any).matching(identifier: "probe.chat")
            .matching(NSPredicate(format: "value CONTAINS %@ AND value CONTAINS %@", "highlighted", target)).firstMatch
        XCTAssertTrue(highlighted.waitForExistence(timeout: 12), "The message was not reached in the remounted transcript")
        XCTAssertTrue(item(identifier).isHittable)
        XCTAssertTrue(item("phone-agent-history").isHittable && item("chat.scrollState").label.contains("key=" + agent))
    }

    func testCurrentAgentRowOpensFilesAndItsEdgeReturnsToChat() throws {
        try launch(["-openSession", agent, "-probes", "YES", "-dev.compact", "NO"])
        openCurrentAgentFiles()
        let pane = item("files.pane")
        let history = item("phone-agent-history")
        let edge = app.coordinate(withNormalizedOffset: .init(dx: 0.015, dy: 0.5))
        edge.press(forDuration: 0.05, thenDragTo: app.coordinate(withNormalizedOffset: .init(dx: 0.9, dy: 0.5)),
                   withVelocity: .fast, thenHoldForDuration: 0)
        XCTAssertTrue(pane.waitForNonExistence(timeout: 8))
        XCTAssertTrue(history.waitForExistence(timeout: 8) && history.isHittable)
        XCTAssertEqual(app.shellShown?.drawerOpen, false)
        XCTAssertTrue(app.waitAgentsDrawn(true), app.shellTrace)
        XCTAssertTrue(item("chat.scrollState").label.contains("key=" + agent))
    }

    func testAgentTitleIsStaticAndInfoLivesInMore() throws {
        for disconnected in [false, true] {
            let extra = disconnected ? ["-showConnection", "waiting"] : []
            try launch(["-openSession", agent, "-probes", "YES"] + extra)
            let title = item("chat.title")
            XCTAssertTrue(title.waitForExistence(timeout: 20))
            XCTAssertTrue(app.waitAgentsDrawn(true), app.shellTrace)
            XCTAssertFalse(app.buttons["chat.title"].exists)
            let point = position("chat.title")
            point.tap()
            point.press(forDuration: 0.7)
            XCTAssertFalse(app.sheets.firstMatch.exists)
            XCTAssertFalse(app.popovers.firstMatch.exists)
            XCTAssertFalse(app.menus.firstMatch.exists)
            XCTAssertTrue(item("chat.more").isHittable)
            tap("chat.more")
            let action = disconnected ? "chat-connection-action" : "chat-overview-action"
            XCTAssertTrue(item(action).waitForExistence(timeout: 8), action)
            tap(action)
            if disconnected {
                XCTAssertTrue(app.popovers.firstMatch.waitForExistence(timeout: 8))
            } else {
                XCTAssertTrue(app.sheets.firstMatch.waitForExistence(timeout: 8))
            }
            app.terminate()
        }
    }

    func testTitleAndMoreMenuInOrdinaryAndMainChats() throws {
        let ordinary = "server/b2e4d6f8-0000-4000-8000-000000000002"
        try launch(["-openAssistant", ordinary] + fullBars)
        checkNewChatFromMenu(ordinary, title: "早报 · 周三")
        tap("assistant-sidebar-button")
        tap("sidebar-main")
        checkNewChatFromMenu(main, title: "助手")
        checkStaticTitleAndDismissMenu("助手", hasChat: false)
        XCTAssertTrue(item("assistant-welcome").exists)
    }

    private func checkNewChatFromMenu(_ key: String, title: String) {
        let selected = app.staticTexts.matching(identifier: "chat.scrollState")
            .matching(NSPredicate(format: "label CONTAINS %@", "key=" + key)).firstMatch
        XCTAssertTrue(selected.waitForExistence(timeout: 15))
        let welcome = item("assistant-welcome")
        XCTAssertFalse(welcome.exists)
        let field = item("shell-composer-field")
        XCTAssertTrue(field.waitForExistence(timeout: 10))
        let original = field.value as? String ?? ""
        let insertDraft = key != main && original.isEmpty
        let draft = insertDraft ? "2468" : original
        if insertDraft {
            tap("shell-composer-field")
            field.typeText(draft)
            XCTAssertEqual(field.value as? String, draft)
            app.tapChatMargin(above: field)
        }

        checkStaticTitleAndDismissMenu(title, hasChat: true)
        XCTAssertTrue(selected.exists)
        XCTAssertFalse(welcome.exists)
        XCTAssertTrue(field.exists)
        XCTAssertEqual(field.value as? String ?? "", draft)
        if insertDraft {
            tap("shell-composer-field")
            app.typeKey("a", modifierFlags: .command)
            app.typeText(XCUIKeyboardKey.delete.rawValue)
            XCTAssertEqual(field.value as? String ?? "", original)
        }
        tap("assistant-chat-more")
        tap("assistant-new")
        XCTAssertTrue(welcome.waitForExistence(timeout: 8))
    }

    private func checkStaticTitleAndDismissMenu(_ name: String, hasChat: Bool) {
        let titles = app.descendants(matching: .any).matching(identifier: "persona-avatar")
        XCTAssertTrue(titles.matching(NSPredicate(format: "label == %@", name)).firstMatch.waitForExistence(timeout: 8))
        XCTAssertEqual(titles.count, 1)
        XCTAssertNotEqual(titles.firstMatch.elementType, .button)
        let newChat = item("assistant-new")
        XCTAssertFalse(newChat.exists)
        tap("persona-avatar")
        XCTAssertFalse(newChat.exists)
        let more = item("assistant-chat-more")
        XCTAssertTrue(more.isHittable)
        XCTAssertGreaterThan(more.frame.midX, titles.firstMatch.frame.maxX)
        tap("assistant-chat-more")
        XCTAssertTrue(newChat.waitForExistence(timeout: 5))
        let row = newChat.frame, screen = app.frame
        guard let root = try? app.snapshot() else { return XCTFail("Missing menu snapshot") }
        var menu = CGRect.null
        func collectRows(_ node: XCUIElementSnapshot) {
            let frame = node.frame
            if node.elementType == .button, !frame.isEmpty, frame.intersects(screen),
               abs(frame.minX - row.minX) < 1, abs(frame.maxX - row.maxX) < 1 {
                menu = menu.union(frame)
            }
            for child in node.children { collectRows(child) }
        }
        collectRows(root)
        XCTAssertEqual(menu.minY, row.minY, "New Chat must be the topmost button in the menu column")
        XCTAssertGreaterThan(menu.maxY, row.maxY, "Expected another menu row below New Chat")
        XCTAssertEqual(newChat.isEnabled, hasChat)
        XCTAssertEqual(item("assistant-session-copy-id").exists, hasChat)
        let gutter = menu.minX - screen.minX
        XCTAssertGreaterThan(gutter, 0)
        let outside = app.coordinate(withNormalizedOffset: .zero)
            .withOffset(.init(dx: gutter / 2, dy: menu.midY - screen.minY))
        XCTAssertFalse(menu.contains(outside.screenPoint))
        outside.tap()
        XCTAssertTrue(newChat.waitForNonExistence(timeout: 5))
        XCTAssertEqual(titles.firstMatch.label, name)
    }
}
