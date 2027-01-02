#if os(iOS)
import Foundation
import SwiftUI
import Testing
import UIKit
import Vision
@testable import Persona

/// Regression tests for `AgentsTopBar` in iPhone Conversation-first (`phoneChats`) mode:
/// - Leading button switches from the Persona face avatar to the roomy two-stroke `HistoryMark` circle button
///   (matching Chat's `AssistantTopBar.phoneChatRow` and More's `PhoneMorePage`) while non-`phoneChats` modes keep
///   the standard avatar button;
/// - Leading and trailing circular glass controls (`work-sidebar-button`, `agents-options`, `agents-new`) match
///   Chat's `Theme.PhoneChats.doneHeight` diameter and `Theme.Size.icon` fitted glyph sizing without `.shellTopBarScaled()`
///   enlargement;
/// - `AgentsTopBar` wires `.phoneScreenshotStatusBarMark` on its full-width, safe-area-flush outer container and hides
///   the mark whenever the Agents tab is inactive, searching, covered by More/pin, or behind the drawer.
@MainActor @Suite(.serialized) struct AgentsTopBarPhoneChatsTests {
    private static var appleRoot: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
    }

    @Test func usesPhoneChatBarAppliesOnlyToPortraitBottomTabPhoneChats() {
        #expect(AgentsTopBar.usesPhoneChatBar(railEdge: nil, tabBar: true, phoneChats: true))
        #expect(!AgentsTopBar.usesPhoneChatBar(railEdge: nil, tabBar: true, phoneChats: false))
        #expect(!AgentsTopBar.usesPhoneChatBar(railEdge: nil, tabBar: false, phoneChats: true))
        #expect(!AgentsTopBar.usesPhoneChatBar(railEdge: .leading, tabBar: true, phoneChats: true))
        #expect(!AgentsTopBar.usesPhoneChatBar(railEdge: .trailing, tabBar: true, phoneChats: true))
    }

    @Test func phoneStatusBarMarkVisibilityGating() {
        #expect(AgentsTopBar.showsPhoneStatusBarMark(
            atRoot: true, tabIsActive: true, searching: false, moreShown: false, pinShown: false, drawerIsOut: false
        ))
        // Pushed chat / non-root navigation hides the Agents list mark without fading the capture host.
        #expect(!AgentsTopBar.showsPhoneStatusBarMark(
            atRoot: false, tabIsActive: true, searching: false, moreShown: false, pinShown: false, drawerIsOut: false
        ))
        #expect(!AgentsTopBar.showsPhoneStatusBarMark(
            tabIsActive: false, searching: false, moreShown: false, pinShown: false, drawerIsOut: false
        ))
        #expect(!AgentsTopBar.showsPhoneStatusBarMark(
            tabIsActive: true, searching: true, moreShown: false, pinShown: false, drawerIsOut: false
        ))
        // Search-cancel transition: searching is already false while AgentsTopBarFade is still restoring the bar.
        #expect(!AgentsTopBar.showsPhoneStatusBarMark(
            tabIsActive: true, searching: false, headerFloating: true, headerUp: false,
            moreShown: false, pinShown: false, drawerIsOut: false
        ))
        #expect(!AgentsTopBar.showsPhoneStatusBarMark(
            tabIsActive: true, searching: false, headerFloating: false, headerUp: true,
            moreShown: false, pinShown: false, drawerIsOut: false
        ))
        #expect(!AgentsTopBar.showsPhoneStatusBarMark(
            tabIsActive: true, searching: false, moreShown: true, pinShown: false, drawerIsOut: false
        ))
        #expect(!AgentsTopBar.showsPhoneStatusBarMark(
            tabIsActive: true, searching: false, moreShown: false, pinShown: true, drawerIsOut: false
        ))
        #expect(!AgentsTopBar.showsPhoneStatusBarMark(
            tabIsActive: true, searching: false, moreShown: false, pinShown: false, drawerIsOut: true
        ))
        // Pager slide / stand-in transitions: ShellBarAtRest fades the bar or slides it off the Agents slot.
        #expect(!AgentsTopBar.showsPhoneStatusBarMark(
            tabIsActive: true, searching: false, moreShown: false, pinShown: false, drawerIsOut: false,
            pagerMoving: true
        ))
        #expect(!AgentsTopBar.showsPhoneStatusBarMark(
            tabIsActive: true, searching: false, moreShown: false, pinShown: false, drawerIsOut: false,
            pagerLingering: true
        ))
        #expect(!AgentsTopBar.showsPhoneStatusBarMark(
            tabIsActive: true, searching: false, moreShown: false, pinShown: false, drawerIsOut: false,
            standIn: true
        ))
        #expect(!AgentsTopBar.showsPhoneStatusBarMark(
            tabIsActive: true, searching: false, moreShown: false, pinShown: false, drawerIsOut: false,
            onAgentsSlot: false
        ))
    }

    @Test func agentsTopBarSourceWiresPhoneChatsSizingHistoryMarkAndScreenshotMark() throws {
        let topBarSource = try String(
            contentsOf: Self.appleRoot.appending(path: "Persona/Views/Chats/AgentsTopBarAndChrome.swift"),
            encoding: .utf8
        )
        let chatsSource = try String(
            contentsOf: Self.appleRoot.appending(path: "Persona/Views/Chats/ChatsView.swift"),
            encoding: .utf8
        )
        let shellComponentsSource = try String(
            contentsOf: Self.appleRoot.appending(path: "Persona/DesignSystem/ShellComponents.swift"),
            encoding: .utf8
        )

        // Leading drawer trigger uses capsule roomy HistoryMark in phoneChats and keeps standard avatar otherwise.
        let triggerStart = try #require(chatsSource.range(of: "extension AgentsTopBar {"))
        let triggerRest = chatsSource[triggerStart.lowerBound...]
        let triggerEnd = triggerRest.range(of: "\n}\n")?.upperBound ?? triggerRest.endIndex
        let triggerBody = String(triggerRest[..<triggerEnd])
        #expect(triggerBody.contains("ShellPersonaButton.capsule(id: \"work-sidebar-button\", key: nil, history: true)"))
        #expect(triggerBody.contains("ShellPersonaButton(id: \"work-sidebar-button\")"))
        #expect(triggerBody.contains("phoneMore: usesPhoneChatBar"))

        // ShellCircleLabel supports phoneChats sizing identical to AssistantTopBar's trailing button.
        let labelStart = try #require(shellComponentsSource.range(of: "struct ShellCircleLabel: View {"))
        let labelRest = shellComponentsSource[labelStart.lowerBound...]
        let labelEnd = labelRest.range(of: "\n}\n")?.upperBound ?? labelRest.endIndex
        let labelBody = String(labelRest[..<labelEnd])
        #expect(labelBody.contains("var phoneChats = false"))
        #expect(labelBody.contains("Theme.PhoneChats.doneHeight"))
        #expect(labelBody.contains("Theme.Size.icon"))
        #expect(labelBody.contains("ChromeCircleLabel(symbol: symbol, style: .glass, metrics: .shell)"))

        // AgentsTopBar phoneChats branch avoids `.shellTopBarScaled()` and stays free of per-frame pager reads.
        let barStart = try #require(topBarSource.range(of: "struct AgentsTopBar: View"))
        let barRest = topBarSource[barStart.lowerBound...]
        let barEnd = barRest.range(of: "\n}\n")?.upperBound ?? barRest.endIndex
        let barBody = String(barRest[..<barEnd])
        #expect(!barBody.contains("pager.page"), "AgentsTopBar must not observe ShellPager.position on every frame")

        let phoneBranchStart = try #require(barBody.range(of: "} else if usesPhoneChatBar {"))
        let tabBranchStart = try #require(barBody.range(of: "} else if shell.tabBar {"))
        let phoneBranchBody = String(barBody[phoneBranchStart.lowerBound..<tabBranchStart.lowerBound])
        #expect(!phoneBranchBody.contains(".shellTopBarScaled()"))
        #expect(phoneBranchBody.contains(".dynamicTypeSize(...Theme.Shell.topBarLargestTypeSize)"))
        #expect(phoneBranchBody.contains("AssistantTopBar.height"))

        // Dedicated AgentsStatusBarScreenshotMark stays outside fading top-bar transitions, short-circuits on
        // bannerEnabled/moving/lingering/standIn before reading pager.page, and delegates to `.phoneScreenshotStatusBarMark`.
        let markHostStart = try #require(topBarSource.range(of: "struct AgentsStatusBarScreenshotMark: View"))
        let markHostRest = topBarSource[markHostStart.lowerBound...]
        let markHostEnd = markHostRest.range(of: "\n}\n")?.upperBound ?? markHostRest.endIndex
        let markHostBody = String(markHostRest[..<markHostEnd])
        #expect(markHostBody.contains("ScreenshotBanner.wrapsPhoneStatusBar(bannerEnabled)"))
        #expect(markHostBody.contains("phoneScreenshotStatusBarMark(visible: visible)"))
        #expect(markHostBody.contains("guard !pager.moving, !pager.lingering, !standIn else { return false }"))
        #expect(chatsSource.contains("AgentsStatusBarScreenshotMark(shell: shell, header: header, atRoot: path.isEmpty, searching: searching)"))
    }

    private func automation(_ enabled: Bool) throws {
        let library = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        defer { dlclose(library) }
        let set = try #require(dlsym(library, "_AXSSetAutomationEnabled"))
        typealias SetEnabled = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: SetEnabled.self)(enabled ? 1 : 0)
    }

    @Test func mountedPhoneChatsAgentsTopBarMatchesChatButtonDiameterAndStatusBarHostFrame() async throws {
        try automation(true)
        defer { try? automation(false) }

        let folder = FileManager.default.temporaryDirectory.appending(path: "agents-topbar-phonechats-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        defer { try? FileManager.default.removeItem(at: folder) }
        model.forgetRestoredForTests()

        let shell = ShellState(page: 1, pageCount: 2)
        shell.tabBar = true
        shell.phoneChats = true
        let menuActions = AgentsListMenu.Actions()

        final class FrameBox {
            var bar: CGRect = .zero
        }
        let box = FrameBox()

        let view = Color.clear
            .overlay(alignment: .top) {
                AgentsTopBar(shell: shell, menuActions: menuActions) {}
                    .background {
                        GeometryReader { g in
                            Color.clear
                                .onAppear { box.bar = g.frame(in: .global) }
                                .onChange(of: g.frame(in: .global)) { _, f in box.bar = f }
                        }
                    }
            }
            .overlay(alignment: .top) {
                AgentsStatusBarScreenshotMark(shell: shell, header: nil, atRoot: true, searching: false)
            }
            .environment(model)
            .environment(\.shell, shell)
            .environment(\.tabIsActive, true)

        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow()
        window.frame = CGRect(x: 0, y: 0, width: 402, height: 874)
        let root = UIViewController()
        window.rootViewController = root
        window.makeKeyAndVisible()
        defer { window.isHidden = true }

        let host = UIHostingController(rootView: view)
        root.addChild(host)
        root.view.addSubview(host.view)
        host.view.frame = window.bounds
        host.didMove(toParent: root)
        window.layoutIfNeeded()
        let own = host.view.safeAreaInsets
        host.additionalSafeAreaInsets = UIEdgeInsets(top: max(0, 62 - own.top), left: 0, bottom: 0, right: 0)
        for _ in 0..<10 {
            try await Task.sleep(for: .milliseconds(50))
            window.layoutIfNeeded()
        }

        let elements = RuntimeCLI.elements(matching: [:])
            .filter { RuntimeCLI.view(of: $0.object)?.window === window }
        let byID = Dictionary(elements.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })

        let expectedDiameter = Theme.PhoneChats.doneHeight
        for id in ["work-sidebar-button", "agents-options", "agents-new"] {
            let frame = try #require(byID[id]?.frame, "missing \(id) in mounted AgentsTopBar (ax IDs: \(byID.keys.sorted()))")
            #expect(abs(frame.width - expectedDiameter) <= 1.0, "\(id) width \(frame.width) != \(expectedDiameter)")
            #expect(abs(frame.height - expectedDiameter) <= 1.0, "\(id) height \(frame.height) != \(expectedDiameter)")
        }

        let barFrame = box.bar
        #expect(barFrame.width > 0, "agents-top-bar was not laid out")
        #expect(abs(barFrame.minX) <= 1.0, "agents-top-bar must span window leading edge, got \(barFrame.minX)")
        #expect(abs(window.bounds.width - barFrame.maxX) <= 1.0, "agents-top-bar must span window trailing edge, got \(barFrame.maxX)")
        let effectiveSafeTop = max(window.safeAreaInsets.top, 62)
        let slot = PhoneScreenshotStatusBarLayout.slot(
            hostFrameInWindow: barFrame,
            windowBounds: window.bounds,
            safeAreaInsets: UIEdgeInsets(top: effectiveSafeTop, left: 0, bottom: 34, right: 0),
            contentWidth: 132
        )
        #expect(slot != nil, "AgentsTopBar frame \(barFrame) must satisfy PhoneScreenshotStatusBarLayout.slot")
    }

    @Test func phoneChatsAgentsTopBarDrawsStatusBarWatermarkInCapturesWhenEnabled() async throws {
        guard UIDevice.current.userInterfaceIdiom == .phone else { return }
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let bounds = scene.coordinateSpace.bounds
        guard bounds.height > bounds.width else { return }

        let defaults = UserDefaults.standard
        let priorBanner = defaults.object(forKey: ScreenshotBannerPrefs.enabledKey)
        defer {
            if let priorBanner {
                defaults.set(priorBanner, forKey: ScreenshotBannerPrefs.enabledKey)
            } else {
                defaults.removeObject(forKey: ScreenshotBannerPrefs.enabledKey)
            }
        }

        let folder = FileManager.default.temporaryDirectory.appending(path: "agents-topbar-watermark-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        defer { try? FileManager.default.removeItem(at: folder) }
        model.forgetRestoredForTests()

        let shell = ShellState(page: 1, pageCount: 2)
        shell.tabBar = true
        shell.phoneChats = true
        let menuActions = AgentsListMenu.Actions()

        func capture(bannerEnabled: Bool, style: UIUserInterfaceStyle, header: AgentsHeader? = nil, atRoot: Bool = true, searching: Bool = false, tabIsActive: Bool = true, label: String) async throws -> UIImage {
            defaults.set(bannerEnabled, forKey: ScreenshotBannerPrefs.enabledKey)
            let view = Theme.groupedPage
                .ignoresSafeArea()
                .overlay(alignment: .top) {
                    if atRoot {
                        AgentsTopBar(shell: shell, menuActions: menuActions) {}
                    }
                }
                .overlay(alignment: .top) {
                    AgentsStatusBarScreenshotMark(shell: shell, header: header, atRoot: atRoot, searching: searching)
                }
                .environment(model)
                .environment(\.shell, shell)
                .environment(\.tabIsActive, tabIsActive)

            let window = UIWindow(windowScene: scene)
            window.frame = bounds
            window.windowLevel = .alert + 1
            window.overrideUserInterfaceStyle = style
            window.rootViewController = UIHostingController(rootView: view)
            window.makeKeyAndVisible()
            defer { window.isHidden = true }

            for _ in 0..<12 {
                try await Task.sleep(for: .milliseconds(50))
                window.layoutIfNeeded()
            }

            let format = UIGraphicsImageRendererFormat()
            format.scale = 2
            let image = UIGraphicsImageRenderer(size: bounds.size, format: format).image { _ in
                _ = window.drawHierarchy(in: window.bounds, afterScreenUpdates: true)
            }
            if let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"], let png = image.pngData() {
                try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
                try? png.write(to: URL(fileURLWithPath: dir).appendingPathComponent("\(label).png"))
            }
            return image
        }

        func statusBarText(in image: UIImage) throws -> [String] {
            let cg = try #require(image.cgImage)
            let scale = CGFloat(cg.width) / image.size.width
            let cropRect = CGRect(
                x: image.size.width * 0.25 * scale,
                y: 0,
                width: image.size.width * 0.5 * scale,
                height: 64 * scale
            ).integral
            let cropped = try #require(cg.cropping(to: cropRect))
            let req = VNRecognizeTextRequest()
            req.recognitionLevel = .accurate
            req.usesLanguageCorrection = false
            try VNImageRequestHandler(cgImage: cropped).perform([req])
            return (req.results ?? []).compactMap { $0.topCandidates(1).first?.string }
        }

        for (name, style) in [("light", UIUserInterfaceStyle.light), ("dark", UIUserInterfaceStyle.dark)] {
            let onImage = try await capture(bannerEnabled: true, style: style, label: "capture-agents-on-\(name)")
            let onWords = try statusBarText(in: onImage)
            #expect(onWords.contains { $0.localizedCaseInsensitiveContains("nwverse") || $0.localizedCaseInsensitiveContains("persona") },
                    "\(name) banner ON must render nwverse/persona in status bar capture: \(onWords)")

            let offImage = try await capture(bannerEnabled: false, style: style, label: "capture-agents-off-\(name)")
            let offWords = try statusBarText(in: offImage)
            #expect(!offWords.contains { $0.localizedCaseInsensitiveContains("nwverse") || $0.localizedCaseInsensitiveContains("persona") },
                    "\(name) banner OFF must not render repository mark: \(offWords)")
        }

        let searchingImage = try await capture(bannerEnabled: true, style: .light, searching: true, label: "capture-agents-searching-light")
        let searchingWords = try statusBarText(in: searchingImage)
        #expect(!searchingWords.contains { $0.localizedCaseInsensitiveContains("nwverse") || $0.localizedCaseInsensitiveContains("persona") },
                "searching must hide status bar mark: \(searchingWords)")

        let cancelingHeader = AgentsHeader()
        cancelingHeader.floating = true
        let cancelingImage = try await capture(bannerEnabled: true, style: .light, header: cancelingHeader, searching: false, label: "capture-agents-canceling-light")
        let cancelingWords = try statusBarText(in: cancelingImage)
        #expect(!cancelingWords.contains { $0.localizedCaseInsensitiveContains("nwverse") || $0.localizedCaseInsensitiveContains("persona") },
                "search-cancel transition (floating header) must hide status bar mark: \(cancelingWords)")

        let pushedImage = try await capture(bannerEnabled: true, style: .light, atRoot: false, label: "capture-agents-pushed-light")
        let pushedWords = try statusBarText(in: pushedImage)
        #expect(!pushedWords.contains { $0.localizedCaseInsensitiveContains("nwverse") || $0.localizedCaseInsensitiveContains("persona") },
                "non-root navigation must hide status bar mark: \(pushedWords)")

        let inactiveImage = try await capture(bannerEnabled: true, style: .light, tabIsActive: false, label: "capture-agents-inactive-light")
        let inactiveWords = try statusBarText(in: inactiveImage)
        #expect(!inactiveWords.contains { $0.localizedCaseInsensitiveContains("nwverse") || $0.localizedCaseInsensitiveContains("persona") },
                "inactive tab must hide status bar mark: \(inactiveWords)")
    }
}
#endif
