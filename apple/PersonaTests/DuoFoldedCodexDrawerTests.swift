import SwiftUI
import Testing
import UIKit
@testable import Persona

@Suite("Duo Folded Codex Overlay Drawer", .serialized)
struct DuoFoldedCodexDrawerTests {
    @Test("Activation gate activates strictly on iPhone Duo folded cover screen")
    func activationGateStrictPostureScoping() {
        // Folded iPhone Duo cover screen (trailing rail and 180-degree rotated leading rail).
        #expect(DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: 466
        ))
        #expect(DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: .leading,
            windowWidth: 466
        ))
        #expect(DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: nil
        ))

        // Unfolded iPhone Duo portrait: regular width, no vertical side-bar edge, width 669 pt.
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: false,
            railEdge: nil,
            windowWidth: 669
        ))

        // Unfolded iPhone Duo landscape: regular width, trailing/leading side-bar edge, width 951 pt.
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: false,
            railEdge: .trailing,
            windowWidth: 951
        ))
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: false,
            railEdge: .leading,
            windowWidth: 951
        ))

        // Ordinary iPhone (portrait compact and Max landscape regular): no vertical side-bar edge.
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: nil,
            windowWidth: 393
        ))
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: false,
            railEdge: nil,
            windowWidth: 852
        ))

        // iPad (full screen and compact Slide Over): never active.
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: false,
            isCompactWidth: false,
            railEdge: nil,
            windowWidth: 1024
        ))
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: false,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: 375
        ))

        // Boundary and invalid widths never activate.
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: Theme.Shell.outerDisplayWidest
        ))
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: 0
        ))
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: .nan
        ))
    }

    @Test("Right rail morphing curves prevent double buttons and respect Reduce Motion")
    func railMorphingCurvesAndReduceMotion() {
        // Resting closed state: closed rail at full opacity, open rail invisible, zero blur.
        #expect(DuoFoldedCodexDrawerLayout.railMode(progress: 0) == .closed)
        #expect(DuoFoldedCodexDrawerLayout.closedRailOpacity(progress: 0) == 1)
        #expect(DuoFoldedCodexDrawerLayout.openRailOpacity(progress: 0) == 0)
        #expect(DuoFoldedCodexDrawerLayout.pageBlurRadius(progress: 0, reduceMotion: false) == 0)

        // Resting open state: closed rail gone, open rail full opacity, blur at full token radius.
        #expect(DuoFoldedCodexDrawerLayout.railMode(progress: 1) == .open)
        #expect(DuoFoldedCodexDrawerLayout.closedRailOpacity(progress: 1) == 0)
        #expect(DuoFoldedCodexDrawerLayout.openRailOpacity(progress: 1) == 1)
        #expect(DuoFoldedCodexDrawerLayout.pageBlurRadius(progress: 1, reduceMotion: false) == Theme.Shell.codexDrawerBlur)

        // Mid-transition cross-fade never shows both rails at full opacity.
        let midClosed = DuoFoldedCodexDrawerLayout.closedRailOpacity(progress: 0.5)
        let midOpen = DuoFoldedCodexDrawerLayout.openRailOpacity(progress: 0.5)
        #expect(midClosed > 0 && midClosed < 0.5)
        #expect(midOpen > 0 && midOpen < 0.6)

        // Clamping out-of-range progress values.
        #expect(DuoFoldedCodexDrawerLayout.closedRailOpacity(progress: -0.5) == 1)
        #expect(DuoFoldedCodexDrawerLayout.openRailOpacity(progress: 1.5) == 1)

        // Reduce Motion disables scale and blur animations.
        #expect(DuoFoldedCodexDrawerLayout.closedRailScale(progress: 0.5, reduceMotion: true) == 1)
        #expect(DuoFoldedCodexDrawerLayout.openRailScale(progress: 0.5, reduceMotion: true) == 1)
        #expect(DuoFoldedCodexDrawerLayout.pageBlurRadius(progress: 1, reduceMotion: true) == 0)
        #expect(DuoFoldedCodexDrawerLayout.openRailScale(progress: 0, reduceMotion: false) < 1)
        #expect(DuoFoldedCodexDrawerLayout.openRailScale(progress: 1, reduceMotion: false) == 1)
    }

    @Test("Right rail column geometry clears cover screen status bar ring")
    func railGeometryClearsStatusBarRing() {
        let safeInset: CGFloat = 84
        let columnWidth = DuoFoldedCodexDrawerLayout.railColumnWidth(inset: safeInset)
        let outerPad = DuoFoldedCodexDrawerLayout.railOuterPadding(inset: safeInset)
        let topClearance = DuoFoldedCodexDrawerLayout.railTopClearance(windowWidth: 466)

        #expect(columnWidth == TabSwitchLayout.sideColumn(inset: safeInset))
        #expect(outerPad == Theme.Shell.sideColumnEdge)
        #expect(columnWidth + outerPad == safeInset)
        #expect(topClearance == Theme.Shell.systemBarTopOuter)
    }

    @MainActor @Test("AssistantDrawer codex overlay triggers reveal callback and closes cleanly")
    func codexOverlayDrawerOpenAndCloseCallbacks() {
        let drawer = AssistantDrawer()
        drawer.codexOverlay = true
        drawer.reduceMotion = true
        var revealCount = 0
        drawer.onWillRevealSidebar = { revealCount += 1 }

        #expect(!drawer.isOut)
        #expect(DuoFoldedCodexDrawerLayout.railMode(progress: drawer.progress) == .closed)

        drawer.open()
        #expect(drawer.isOut)
        #expect(drawer.progress == 1)
        #expect(revealCount == 1)
        #expect(DuoFoldedCodexDrawerLayout.railMode(progress: drawer.progress) == .open)

        var closeTapped = false
        let closeAction = {
            closeTapped = true
            drawer.close()
        }
        closeAction()

        #expect(closeTapped)
        #expect(!drawer.isOut)
        #expect(drawer.progress == 0)
        #expect(DuoFoldedCodexDrawerLayout.railMode(progress: drawer.progress) == .closed)
    }

    @MainActor @Test("Folded Codex drawer yields row swipe dismiss in both rail orientations and keeps swipe-to-close")
    func codexOverlayRowSwipeDismissAndDrawerClose() {
        let root = UIView(frame: CGRect(x: 0, y: 0, width: 466, height: 800))
        let sidebar = UIView(frame: CGRect(x: 0, y: 0, width: 382, height: 800))
        let list = UICollectionView(frame: CGRect(x: 0, y: 80, width: 382, height: 680),
                                    collectionViewLayout: UICollectionViewFlowLayout())
        let row = UICollectionViewCell(frame: CGRect(x: 0, y: 20, width: 382, height: 56))
        row.contentView.addSubview(SwipeRowMark.Marker())
        list.addSubview(row)
        sidebar.addSubview(list)
        root.addSubview(sidebar)

        for leading in [false, true] {
            let drawer = AssistantDrawer()
            drawer.codexOverlay = true
            drawer.codexOverlayOnLeading = leading
            drawer.reduceMotion = true
            drawer.sidebarView = sidebar
            drawer.open()

            let pan = DrawerPan.Coordinator(drawer: drawer)
            // Conversation row owns both reveal (dx < 0) and dismiss (dx > 0).
            #expect(pan.openRefusal(from: CGPoint(x: 160, y: 120), dx: -24, dy: 2, in: root) == "a row's swipe")
            #expect(pan.openRefusal(from: CGPoint(x: 160, y: 120), dx: 24, dy: 2, in: root) == "a row's swipe")
            // Empty list space with no open swipe action still allows leftward drag to close the drawer.
            #expect(pan.openRefusal(from: CGPoint(x: 160, y: 400), dx: -24, dy: 2, in: root) == nil)
        }
    }

    @Test("Open Codex rail close button relies on native surface without stacking softShadow")
    func codexRailCloseButtonOmitsStackedSoftShadow() throws {
        let appleRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let source = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Shell/DuoFoldedCodexDrawer.swift"),
            encoding: .utf8
        )
        #expect(source.contains(".surface(interactive: true, in: .circle)"))
        #expect(source.contains(".overlay(Circle().strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline))"))
        #expect(!source.contains("StyleSpec.current.softShadow"))
    }

    @Test("Blank rail dismiss geometry and activation gate follow open state and side-bar inset")
    func railBlankDismissGeometryAndActivation() {
        // Folded Duo side-bar insets: dismiss strip matches the exact rail inset and never intrudes into the list.
        #expect(DuoFoldedCodexDrawerLayout.railBlankDismissWidth(inset: 84) == 84)
        #expect(DuoFoldedCodexDrawerLayout.railBlankDismissWidth(inset: 92) == 92)

        // Zero, negative, or non-finite insets never activate a dismiss target.
        #expect(DuoFoldedCodexDrawerLayout.railBlankDismissWidth(inset: 0) == 0)
        #expect(DuoFoldedCodexDrawerLayout.railBlankDismissWidth(inset: -12) == 0)
        #expect(DuoFoldedCodexDrawerLayout.railBlankDismissWidth(inset: .nan) == 0)
        #expect(DuoFoldedCodexDrawerLayout.railBlankDismissWidth(inset: .infinity) == 0)

        // Closed and mid-drag states stay non-interactive; open states enable blank-area dismissal.
        #expect(!DuoFoldedCodexDrawerLayout.allowsBlankAreaDismiss(progress: 0, inset: 84))
        #expect(!DuoFoldedCodexDrawerLayout.allowsBlankAreaDismiss(progress: 0.25, inset: 84))
        #expect(!DuoFoldedCodexDrawerLayout.allowsBlankAreaDismiss(progress: 0.5, inset: 84))
        #expect(DuoFoldedCodexDrawerLayout.allowsBlankAreaDismiss(progress: 0.51, inset: 84))
        #expect(DuoFoldedCodexDrawerLayout.allowsBlankAreaDismiss(progress: 1, inset: 84))
        #expect(DuoFoldedCodexDrawerLayout.allowsBlankAreaDismiss(progress: 1.4, inset: 84))
        #expect(!DuoFoldedCodexDrawerLayout.allowsBlankAreaDismiss(progress: -0.2, inset: 84))
        #expect(!DuoFoldedCodexDrawerLayout.allowsBlankAreaDismiss(progress: 1, inset: 0))
    }

    @MainActor @Test("Rail overlay blank-area backdrop covers rail strip without blocking buttons or list in both edges")
    func railOverlayBlankDismissCoversRailStripAndPreservesButtons() async throws {
        try Self.setAutomation(true)
        defer { try? Self.setAutomation(false) }

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)

        for edge in [HorizontalEdge.trailing, HorizontalEdge.leading] {
            let drawer = AssistantDrawer()
            drawer.codexOverlay = true
            drawer.codexOverlayOnLeading = edge == .leading
            drawer.reduceMotion = true

            var newChatTaps = 0
            var settingsTaps = 0
            var searchTaps = 0

            let overlay = DuoFoldedCodexRailOverlay(drawer: drawer, edge: edge) {
                VStack(spacing: Theme.Shell.sideRailSpacing) {
                    Button {
                        drawer.close()
                    } label: {
                        Color.clear.frame(width: Theme.Shell.systemBarItem, height: Theme.Shell.systemBarItem)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Close Sidebar")
                    .accessibilityIdentifier("duo-folded-drawer-close")

                    Button {
                        newChatTaps += 1
                    } label: {
                        Color.clear.frame(width: Theme.Shell.systemBarItem, height: Theme.Shell.systemBarItem)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("New Chat")
                    .accessibilityIdentifier("sidebar-new")

                    Spacer(minLength: Theme.Space.s)

                    VStack(spacing: Theme.Space.xxs) {
                        Button {
                            settingsTaps += 1
                        } label: {
                            Color.clear.frame(width: Theme.Shell.systemBarItem, height: Theme.Size.tapTarget)
                        }
                        .buttonStyle(.plain)
                        .accessibilityLabel("Settings")
                        .accessibilityIdentifier("sidebar-settings")

                        Button {
                            searchTaps += 1
                        } label: {
                            Color.clear.frame(width: Theme.Shell.systemBarItem, height: Theme.Size.tapTarget)
                        }
                        .buttonStyle(.plain)
                        .accessibilityLabel("Search")
                        .accessibilityIdentifier("sidebar-search")
                    }
                }
                .frame(maxHeight: .infinity)
            }

            let window = UIWindow(windowScene: scene)
            window.frame = CGRect(x: 0, y: 0, width: 466, height: 800)
            let root = UIViewController()
            window.rootViewController = root
            window.makeKeyAndVisible()
            defer {
                window.isHidden = true
                window.rootViewController = nil
            }

            let host = UIHostingController(rootView: overlay)
            root.addChild(host)
            root.view.addSubview(host.view)
            host.view.frame = window.bounds
            host.didMove(toParent: root)
            window.layoutIfNeeded()
            let own = host.view.safeAreaInsets
            host.additionalSafeAreaInsets = UIEdgeInsets(
                top: 0,
                left: edge == .leading ? max(0, 84 - own.left) : 0,
                bottom: max(0, 21 - own.bottom),
                right: edge == .trailing ? max(0, 84 - own.right) : 0
            )
            await Self.settleLayout(in: window)

            // Closed drawer: blank-area dismiss element must not exist.
            let closedElements = Self.windowElements(in: window)
            #expect(!closedElements.contains { $0.id == "assistant-drawer-close" })

            // Open drawer: blank-area dismiss backdrop mounts cleanly over the exact 84 pt rail strip.
            drawer.open()
            await Self.settleLayout(in: window)

            let openElements = Self.windowElements(in: window)
            let byID = Dictionary(openElements.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
            let dismissElement = try #require(byID["assistant-drawer-close"], "missing blank-area dismiss backdrop for \(edge)")

            let frame = dismissElement.frame
            #expect(abs(frame.width - 84) <= 2, "expected 84 pt rail dismiss width, got \(frame)")
            if edge == .trailing {
                #expect(frame.minX >= 380, "trailing dismiss backdrop intrudes into sidebar: \(frame)")
                #expect(frame.maxX <= 468, "trailing dismiss backdrop overflows window: \(frame)")
            } else {
                #expect(frame.minX <= 2, "leading dismiss backdrop misses screen edge: \(frame)")
                #expect(frame.maxX <= 86, "leading dismiss backdrop intrudes into sidebar: \(frame)")
            }
            // Covers above top controls, middle blank area, and bottom margin through the bottom safe area.
            #expect(frame.minY <= 2, "dismiss backdrop does not reach top edge: \(frame)")
            #expect(frame.maxY >= 798, "dismiss backdrop does not reach bottom safe area: \(frame)")
            #expect(frame.height >= 796, "dismiss backdrop height too small: \(frame)")
            #expect(dismissElement.object.accessibilityTraits.contains(.button))

            // Rail action buttons stay accessible and trigger only their own action without closing.
            let closeButton = try #require(byID["duo-folded-drawer-close"])
            let newChatButton = try #require(byID["sidebar-new"])
            let settingsButton = try #require(byID["sidebar-settings"])
            let searchButton = try #require(byID["sidebar-search"])
            #expect(closeButton.frame.width > 0 && closeButton.frame.height > 0)
            #expect(newChatButton.frame.maxY < settingsButton.frame.minY)

            try #require(newChatButton.object.accessibilityActivate())
            try #require(settingsButton.object.accessibilityActivate())
            try #require(searchButton.object.accessibilityActivate())
            #expect(newChatTaps == 1)
            #expect(settingsTaps == 1)
            #expect(searchTaps == 1)
            #expect(drawer.isOut)
            #expect(drawer.progress == 1)

            // Activating the blank-area dismiss backdrop closes the drawer via AssistantDrawer.close().
            let activated = dismissElement.object.accessibilityActivate()
            #expect(activated)
            #expect(!drawer.isOut)
            #expect(drawer.progress == 0)
            #expect(DuoFoldedCodexDrawerLayout.railMode(progress: drawer.progress) == .closed)

            await Self.settleLayout(in: window)
            let dismissedElements = Self.windowElements(in: window)
            #expect(!dismissedElements.contains { $0.id == "assistant-drawer-close" })
        }
    }

    @Test("Both ShellView and SidebarRoot share AssistantDrawerLayout Codex overlay rail wiring")
    func codexOverlaySharedAcrossShellAndSidebarRoot() throws {
        let appleRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let drawerLayout = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Assistant/AssistantDrawerLayout.swift"),
            encoding: .utf8
        )
        let shellView = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Shell/ShellView.swift"),
            encoding: .utf8
        )
        let splitNavigation = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/SplitNavigation.swift"),
            encoding: .utf8
        )

        #expect(drawerLayout.contains("DuoFoldedCodexRailOverlay(drawer: drawer, edge: edge)"))
        #expect(shellView.contains("codexRailEdge: railEdge"))
        #expect(shellView.contains("DuoFoldedCodexRail("))
        #expect(splitNavigation.contains("codexRailEdge: sideBarEdge"))
        #expect(splitNavigation.contains("DuoFoldedUnifiedCodexRail(state: unified, drawer: drawer)"))
    }

    @MainActor
    private static func windowElements(in window: UIWindow) -> [RuntimeCLI.Element] {
        RuntimeCLI.elements(matching: [:])
            .filter { RuntimeCLI.view(of: $0.object)?.window === window }
    }

    @MainActor
    private static func settleLayout(in window: UIWindow) async {
        for _ in 0..<4 {
            window.setNeedsLayout()
            window.layoutIfNeeded()
            try? await Task.sleep(for: .milliseconds(50))
        }
        window.layoutIfNeeded()
    }

    @MainActor
    private static func setAutomation(_ on: Bool) throws {
        let handle = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        defer { dlclose(handle) }
        let set = try #require(dlsym(handle, "_AXSSetAutomationEnabled"))
        typealias Enable = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: Enable.self)(on ? 1 : 0)
    }
}
