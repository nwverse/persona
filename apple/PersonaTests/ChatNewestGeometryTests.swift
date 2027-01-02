import PersonaKit
import PersonaWire
import SwiftUI
import Testing
import UIKit
@testable import Persona

@MainActor struct ChatNewestGeometryTests {
    private func fixture(offset: CGFloat) -> (ChatPin, UIScrollView) {
        let list = UIScrollView(frame: CGRect(x: 0, y: 0, width: 320, height: 640))
        list.contentInsetAdjustmentBehavior = .never
        list.contentSize = CGSize(width: 320, height: 2400)
        list.contentInset = UIEdgeInsets(top: 10, left: 0, bottom: 100, right: 0)
        list.contentOffset = CGPoint(x: 0, y: offset)
        let pin = ChatPin()
        pin.attach(list, owner: ObjectIdentifier(list))
        return (pin, list)
    }

    @Test func actualInsetsCorrectStaleNewestStateWithoutMovingTheList() throws {
        let (pin, list) = fixture(offset: -10)
        var follow = ChatFollow()
        follow.scrolled(gap: 1480)
        follow.follow()
        #expect(!follow.near)
        let before = list.contentOffset
        let gap = try #require(pin.measuredNewestGap)
        #expect(gap == 0)
        follow.scrolled(gap: gap)
        #expect(follow.near && follow.follows && follow.mode == .following)
        #expect(list.contentOffset == before)
    }

    @Test func anExistingNewestEdgeCanBeRestoredAfterUIKitMoves() {
        let (pin, list) = fixture(offset: -10)
        list.contentOffset = CGPoint(x: 12, y: 58)
        #expect(pin.measuredNewestGap == 68)
        #expect(pin.restoreNewestEdge())
        #expect(list.contentOffset == CGPoint(x: 12, y: -10))
        #expect(pin.measuredNewestGap == 0)
    }

    @Test func anInterruptedJumpDoesNotInventNearOrFollowing() throws {
        let (pin, list) = fixture(offset: 400)
        var follow = ChatFollow()
        follow.read()
        let before = list.contentOffset
        follow.scrolled(gap: try #require(pin.measuredNewestGap))
        #expect(!follow.near && !follow.follows && follow.mode == .reading)
        #expect(list.contentOffset == before)
    }

    @Test func measuringNearDoesNotOverwriteReadingIntent() throws {
        let (pin, list) = fixture(offset: -10)
        var follow = ChatFollow()
        follow.read()
        follow.scrolled(gap: try #require(pin.measuredNewestGap))
        #expect(follow.near && !follow.follows && follow.mode == .reading)
        #expect(list.contentOffset.y == -10)
    }

    @Test func anotherVisibleOwnerDoesNotKeepAHiddenViewsCompletionEligible() {
        let model = AppModel()
        let key = SessionKey(group: "geometry-fixture", machineID: "box", sessionID: UUID().uuidString)
        model.chat(key).apply([], span: ItemSpan(), backlog: true, hasMore: false)
        let hidden = UUID(), visible = UUID()
        model.subscribe(key, by: hidden)
        model.subscribe(key, by: visible)
        #expect(model.isSubscribed(key, by: hidden))
        model.unsubscribe(key, by: hidden)
        #expect(model.isSubscribed(key))
        #expect(!model.isSubscribed(key, by: hidden))
        #expect(model.isSubscribed(key, by: visible))
        model.unsubscribe(key, by: visible)
        #expect(!model.isSubscribed(key, by: visible))
    }

    @Test func aMissingScrollContainerIsNotAZeroMeasurement() {
        #expect(ChatPin().measuredNewestGap == nil)
    }

    @Test func clearedScrollPositionSupportsProgrammaticRowScrollWithoutEnablingIDTracking() {
        var plain = ScrollPosition()
        #expect(plain.viewID(type: String.self) == nil)
        plain.scrollTo(id: "row-20", anchor: .center)
        #expect(plain.viewID(type: String.self) == "row-20")
        plain.scrollTo(edge: .top)
        #expect(plain.viewID(type: String.self) == nil)
        #expect(plain.edge == .top)

        // `ScrollPosition(idType: String.self)` retains its idType across `.scrollTo(edge: .top)`, distinguishing it
        // from a plain `ScrollPosition()` and causing SwiftUI to track `.scrollTargetLayout()` IDs on user drags.
        var typed = ScrollPosition(idType: String.self)
        typed.scrollTo(edge: .top)
        #expect(plain != typed)
    }

    @Test func plainScrollPositionScrollsToRowIDAndStaysUserPositionedAfterOverscroll() async throws {
        struct Harness: View {
            @State var position = ScrollPosition()
            let onReady: (Binding<ScrollPosition>) -> Void
            var body: some View {
                ScrollView {
                    LazyVStack(spacing: Theme.Space.m) {
                        Color.clear.frame(height: Theme.Size.line).padding(.bottom, -Theme.Size.line).id("chat-bottom")
                        ForEach(0..<40, id: \.self) { i in
                            Text("Row \(i)")
                                .frame(maxWidth: .infinity, minHeight: 60)
                                .flippedBack()
                                .id("row-\(i)")
                        }
                    }
                    .scrollTargetLayout()
                }
                .flippedBack()
                .contentMargins(.top, 72, for: .scrollContent)
                .scrollPosition($position)
                .onAppear { onReady($position) }
            }
        }

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 951, height: 669)
        var posBinding: Binding<ScrollPosition>?
        let host = UIHostingController(rootView: Harness { posBinding = $0 })
        window.rootViewController = host
        window.makeKeyAndVisible()
        defer {
            window.isHidden = true
            window.rootViewController = nil
        }

        func findScrollView(in view: UIView) -> UIScrollView? {
            if let sv = view as? UIScrollView { return sv }
            for sub in view.subviews { if let found = findScrollView(in: sub) { return found } }
            return nil
        }

        var found: UIScrollView?
        for _ in 0..<40 {
            if let sv = findScrollView(in: window), sv.contentSize.height > 100 {
                found = sv
                break
            }
            try await Task.sleep(for: .milliseconds(50))
        }
        let list = try #require(found)
        let binding = try #require(posBinding)

        // Programmatic `scrollTo(id:anchor:)` works on a plain `ScrollPosition()`.
        binding.wrappedValue.scrollTo(id: "row-20", anchor: .center)
        try await Task.sleep(for: .milliseconds(250))
        #expect(list.contentOffset.y > 200)

        // Returning to `.edge(.top)` and driving a user overscroll leaves `$position` user-positioned without
        // writing the zero-height bottom sentinel ID.
        binding.wrappedValue.scrollTo(edge: .top)
        try await Task.sleep(for: .milliseconds(250))
        let del = list.delegate
        let newestY = -list.adjustedContentInset.top
        del?.scrollViewWillBeginDragging?(list)
        list.setContentOffset(CGPoint(x: list.contentOffset.x, y: newestY - 90), animated: false)
        del?.scrollViewDidScroll?(list)
        try await Task.sleep(for: .milliseconds(80))
        var target = CGPoint(x: list.contentOffset.x, y: newestY)
        del?.scrollViewWillEndDragging?(list, withVelocity: CGPoint(x: 0, y: 0.5), targetContentOffset: &target)
        del?.scrollViewDidEndDragging?(list, willDecelerate: true)
        list.setContentOffset(CGPoint(x: list.contentOffset.x, y: newestY), animated: false)
        del?.scrollViewDidScroll?(list)
        del?.scrollViewDidEndDecelerating?(list)
        try await Task.sleep(for: .milliseconds(300))

        #expect(binding.wrappedValue.viewID(type: String.self) == nil)
        #expect(binding.wrappedValue.isPositionedByUser)
        #expect(abs(list.contentOffset.y - newestY) <= 0.5)
    }

    @Test func duoLandscapeOverscrollBounceAfterLetGoDoesNotStepIntoFooter() async throws {
        let savedStyle = AppStyle.current
        defer { AppStyle.current = savedStyle }
        for style in [AppStyle.beautiful, AppStyle.glass] {
            AppStyle.current = style
            try await assertDuoOverscrollStaysPinnedAtNewest(style: style)
        }
    }

    private func assertDuoOverscrollStaysPinnedAtNewest(style: AppStyle) async throws {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 951, height: 669)
        let stateDir = FileManager.default.temporaryDirectory.appending(path: "duo-bounce-test-\(UUID())")
        defer { try? FileManager.default.removeItem(at: stateDir) }
        let model = AppModel(
            stateFolder: stateDir,
            readHubRegistry: { .registry(HubRegistry()) }
        )
        let key = SessionKey(machineID: "m1", sessionID: "duo-bounce-\(style.rawValue)")
        let rawSession = #"{"machine_id":"m1","session_id":"duo-bounce-\#(style.rawValue)","title":"Assistant","cwd":"","status":"working","state":"working","assistant":true,"steers_queue":true}"#
        var session = try JSONDecoder().decode(Session.self, from: Data(rawSession.utf8))
        session.assistant = true
        model.applySessions([key.machineRef: [session]], complete: false)
        let store = model.chat(key)
        store.stopCaching()

        let baseTime = Date.now.addingTimeInterval(-53)
        var items: [Item] = []
        var seq = 0
        for i in 1...40 {
            seq += 1
            items.append(Item(id: "u-\(i)", seq: seq, ts: baseTime.addingTimeInterval(Double(i)), role: "user", kind: .text, text: "Prompt \(i): verify unfolded landscape scroll stability."))
            seq += 1
            items.append(Item(id: "a-\(i)", seq: seq, ts: baseTime.addingTimeInterval(Double(i)), role: "assistant", kind: .text, text: "Reply \(i):\n- Checked inverted transcript geometry.\n- Confirmed footer insets stay constant."))
        }
        seq += 1
        items.append(Item(id: "plan-1", seq: seq, ts: baseTime, role: "assistant", kind: .toolUse, toolUseID: "plan-call-1", toolName: "TodoWrite", toolInput: .object(["todos": .array([
            .object(["content": .string("Step 1"), "status": .string("completed")]),
            .object(["content": .string("Step 2"), "status": .string("completed")]),
            .object(["content": .string("Step 3"), "status": .string("completed")]),
            .object(["content": .string("Step 4"), "status": .string("completed")]),
        ])])))
        seq += 1
        items.append(Item(id: "plan-res-1", seq: seq, ts: baseTime, role: "user", kind: .toolResult, text: "ok", toolUseID: "plan-call-1"))
        seq += 1
        items.append(Item(id: "u-live", seq: seq, ts: baseTime, role: "user", kind: .text, text: "Check the latest transcript layout."))
        seq += 1
        items.append(Item(id: "c-live-1", seq: seq, ts: baseTime, role: "assistant", kind: .toolUse, toolUseID: "call-1", toolName: "Read", toolInput: .object(["file_path": .string("ShellView.swift")])))
        model.handle(.items(key, items, backlog: true, hasMore: false, span: ItemSpan(history: "h1", from: nil, to: seq), moreAfter: false), group: key.group)

        let root = NavigationStack {
            ChatView(key: key, style: .assistant)
                .environment(\.shellChat, true)
                .safeAreaPadding(.top, SplitTopPadState.minimum)
                .ignoresSafeArea(.container, edges: .top)
        }
        .environment(model)
        .environment(\.horizontalSizeClass, .regular)
        .environment(\.splitDetail, SplitDetail(isFirstPage: true, listHidden: true, sideBars: true, roots: true))
        .environment(\.duoExpandedSafeBottom, 34)
        .environment(\.duoSideBarEdge, .trailing)
        .environment(\.tabIsActive, true)
        .environment(\.scenePhase, .active)

        let host = UIHostingController(rootView: root)
        window.rootViewController = host
        window.makeKeyAndVisible()
        defer {
            window.isHidden = true
            window.rootViewController = nil
        }

        func findProbe(in v: UIView) -> ChatPin.Finder.Probe? {
            if let p = v as? ChatPin.Finder.Probe { return p }
            for sub in v.subviews { if let found = findProbe(in: sub) { return found } }
            return nil
        }

        var foundPin: ChatPin?
        for _ in 0..<50 {
            if let p = findProbe(in: window)?.pin, let l = p.list, l.contentSize.height > 100 {
                foundPin = p
                break
            }
            try await Task.sleep(for: .milliseconds(50))
        }
        let pin = try #require(foundPin)
        let list = try #require(pin.list)

        // Wait for `settleAtEnd()` and trigger `pin.letGo?()`, matching the exact path taken after toggling a work
        // line, tapping Jump to Latest, or sending a message.
        try await Task.sleep(for: .milliseconds(500))
        pin.letGo?()
        try await Task.sleep(for: .milliseconds(150))

        // Drive a real UIScrollViewDelegate overscroll bounce back to the newest edge.
        let del = list.delegate
        let newestY = -list.adjustedContentInset.top
        del?.scrollViewWillBeginDragging?(list)
        list.setContentOffset(CGPoint(x: list.contentOffset.x, y: newestY - 90), animated: false)
        del?.scrollViewDidScroll?(list)
        try await Task.sleep(for: .milliseconds(60))
        var target = CGPoint(x: list.contentOffset.x, y: newestY)
        del?.scrollViewWillEndDragging?(list, withVelocity: CGPoint(x: 0, y: 0.5), targetContentOffset: &target)
        del?.scrollViewDidEndDragging?(list, willDecelerate: true)
        for step in 1...8 {
            let y = newestY - 90 * CGFloat(8 - step) / 8
            list.setContentOffset(CGPoint(x: list.contentOffset.x, y: y), animated: false)
            del?.scrollViewDidScroll?(list)
            try await Task.sleep(for: .milliseconds(25))
        }
        del?.scrollViewDidEndDecelerating?(list)

        // Sample across >2 full 1-second `WorkLine` timer ticks: `HostingScrollView.updateContext` must never step
        // `contentOffset.y` forward into the footer (`+24/+12/+12 pt`).
        var maxPositiveGap: CGFloat = 0
        for _ in 0..<24 {
            try await Task.sleep(for: .milliseconds(100))
            let gap = list.contentOffset.y + list.adjustedContentInset.top
            maxPositiveGap = max(maxPositiveGap, gap)
        }
        #expect(maxPositiveGap <= 0.5, "style=\(style) drifted into footer by \(maxPositiveGap) pt after overscroll bounce")

        // Verify reading further up in history stays anchored without pulling back while `WorkLine` ticks.
        let readingY = newestY + 350
        del?.scrollViewWillBeginDragging?(list)
        list.setContentOffset(CGPoint(x: list.contentOffset.x, y: readingY), animated: false)
        del?.scrollViewDidScroll?(list)
        try await Task.sleep(for: .milliseconds(60))
        var readingTarget = CGPoint(x: list.contentOffset.x, y: readingY)
        del?.scrollViewWillEndDragging?(list, withVelocity: .zero, targetContentOffset: &readingTarget)
        del?.scrollViewDidEndDragging?(list, willDecelerate: false)
        try await Task.sleep(for: .milliseconds(1500))
        #expect(abs(list.contentOffset.y - readingY) <= 1, "style=\(style) reading offset drifted from \(readingY) to \(list.contentOffset.y)")
    }
}
