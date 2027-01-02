import SwiftUI
import Testing
#if os(iOS)
import UIKit
#endif
@testable import Persona

@MainActor
@Suite("Duo Folded Minimal Navigation & Swipe Suppression")
struct DuoFoldedMinimalNavigationTests {
    @Test("Folded Duo in Compact Floating Capsules always routes to SidebarRoot to prevent navigation deadlock")
    func rootViewRoutesFoldedDuoMinimalModeToSidebarRoot() {
        for edge in [HorizontalEdge.trailing, .leading] {
            // Compact Floating Capsules on folded Duo: routes to SidebarRoot across all navigation picks and
            // Conversation-first states so Agents, Messages, Conversations, Places, and Settings stay reachable
            // inside the frosted Codex drawer without the legacy horizontal pager or floating vertical rail.
            for usesPhoneChats in [true, false] {
                for nav in ["", "tabs", "sidebar", "separate"] {
                    #expect(RootView.usesSidebarLayout(
                        offered: true,
                        isPhone: true,
                        usesShell: true,
                        usesPhoneChats: usesPhoneChats,
                        compactFloatingChrome: true,
                        railEdge: edge,
                        navigation: nav
                    ), "Expected SidebarRoot on folded Duo (\(edge)) with compactFloatingChrome + usesPhoneChats=\(usesPhoneChats) + nav=\(nav)")
                }
            }

            // Default fresh install (`compactFloatingChrome == false`) stays 100% unchanged.
            #expect(!RootView.usesSidebarLayout(
                offered: true, isPhone: true, usesShell: true, usesPhoneChats: false,
                compactFloatingChrome: false, railEdge: edge, navigation: ""
            ))
            #expect(!RootView.usesSidebarLayout(
                offered: true, isPhone: true, usesShell: true, usesPhoneChats: true,
                compactFloatingChrome: false, railEdge: edge, navigation: "sidebar"
            ))
            #expect(RootView.usesSidebarLayout(
                offered: true, isPhone: true, usesShell: true, usesPhoneChats: false,
                compactFloatingChrome: false, railEdge: edge, navigation: "sidebar"
            ))
        }
    }

    @Test("Cold launch uses live bar edge on frame 0 while background snapshots hold captured bar edge")
    func resolvedBarEdgeHandlesColdLaunchAndBackgroundSnapshots() {
        // Cold launch (`isAway == true`, `capturedActive == nil`): uses live edge so frame 0 builds the right root tree.
        #expect(RootView.resolvedBarEdge(live: .trailing, capturedActive: nil, isAway: true) == .trailing)
        #expect(RootView.resolvedBarEdge(live: nil, capturedActive: nil, isAway: true) == nil)

        // Active scene (`isAway == false`): always follows live edge.
        #expect(RootView.resolvedBarEdge(live: .trailing, capturedActive: .some(nil), isAway: false) == .trailing)
        #expect(RootView.resolvedBarEdge(live: nil, capturedActive: .some(.trailing), isAway: false) == nil)

        // Background snapshot (`isAway == true`, captured value exists): holds captured edge even if live flips.
        #expect(RootView.resolvedBarEdge(live: nil, capturedActive: .some(.trailing), isAway: true) == .trailing)
        #expect(RootView.resolvedBarEdge(live: .trailing, capturedActive: .some(nil), isAway: true) == nil)
    }

    @Test("Ordinary iPhone, unfolded Duo, iPad, and non-iOS postures remain unchanged")
    func nonFoldedDuoPosturesUnchanged() {
        // Ordinary compact iPhone (`railEdge == nil`): Compact Floating Capsules never changes root navigation.
        for compactFloating in [false, true] {
            #expect(!RootView.usesSidebarLayout(
                offered: true, isPhone: true, usesShell: true, usesPhoneChats: true,
                compactFloatingChrome: compactFloating, railEdge: nil, navigation: "sidebar"
            ))
            #expect(!RootView.usesSidebarLayout(
                offered: true, isPhone: true, usesShell: true, usesPhoneChats: false,
                compactFloatingChrome: compactFloating, railEdge: nil, navigation: ""
            ))
            #expect(RootView.usesSidebarLayout(
                offered: true, isPhone: true, usesShell: true, usesPhoneChats: false,
                compactFloatingChrome: compactFloating, railEdge: nil, navigation: "sidebar"
            ))
        }

        // Unfolded Duo portrait (`usesShell == false, railEdge == nil`) and landscape (`usesShell == false, railEdge == .trailing`).
        for edge: HorizontalEdge? in [nil, .trailing, .leading] {
            #expect(RootView.usesSidebarLayout(
                offered: true, isPhone: true, usesShell: false, usesPhoneChats: true,
                compactFloatingChrome: true, railEdge: edge, navigation: ""
            ))
            #expect(!RootView.usesSidebarLayout(
                offered: true, isPhone: true, usesShell: false, usesPhoneChats: false,
                compactFloatingChrome: true, railEdge: edge, navigation: "separate"
            ))
        }

        // iPad (`isPhone == false`) and non-iOS (`offered == false`).
        #expect(!RootView.usesSidebarLayout(
            offered: true, isPhone: false, usesShell: true, usesPhoneChats: false,
            compactFloatingChrome: true, railEdge: .trailing, navigation: ""
        ))
        #expect(!RootView.usesSidebarLayout(
            offered: false, isPhone: true, usesShell: true, usesPhoneChats: true,
            compactFloatingChrome: true, railEdge: .trailing, navigation: ""
        ))
    }

    @Test("ShellView folded minimal gate activates strictly on folded Duo with Compact Floating Capsules enabled")
    func shellViewFoldedMinimalChromeGate() {
        #expect(ShellView.usesFoldedMinimalChrome(
            compactFloatingChrome: true, isPhone: true, isCompactWidth: true, railEdge: .trailing
        ))
        #expect(ShellView.usesFoldedMinimalChrome(
            compactFloatingChrome: true, isPhone: true, isCompactWidth: true, railEdge: .leading
        ))
        #expect(!ShellView.usesFoldedMinimalChrome(
            compactFloatingChrome: false, isPhone: true, isCompactWidth: true, railEdge: .trailing
        ))
        #expect(!ShellView.usesFoldedMinimalChrome(
            compactFloatingChrome: true, isPhone: true, isCompactWidth: true, railEdge: nil
        ))
        #expect(!ShellView.usesFoldedMinimalChrome(
            compactFloatingChrome: true, isPhone: true, isCompactWidth: false, railEdge: .trailing
        ))
        #expect(!ShellView.usesFoldedMinimalChrome(
            compactFloatingChrome: true, isPhone: false, isCompactWidth: true, railEdge: .trailing
        ))
    }

    @Test("ShellState snaps route switches without pager motion when foldedMinimalChrome is enabled")
    func shellStateSnapsWithoutMovingInFoldedMinimalChrome() {
        let shell = ShellState(page: 0, pageCount: 2)
        shell.foldedMinimalChrome = true

        shell.select(0, animated: true) // initial route
        shell.select(1, animated: true)
        #expect(shell.page == 1)
        #expect(shell.pager.page == 1)
        #expect(!shell.pager.moving, "foldedMinimalChrome must not enter animated cross-fade motion")

        shell.select(0, animated: true)
        #expect(shell.page == 0)
        #expect(shell.pager.page == 0)
        #expect(!shell.pager.moving)
    }

    @Test("Disabling horizontal pager in folded minimal mode restores Assistant swipe-to-quote")
    func assistantSwipeToQuoteEnabledWhenHorizontalPagerDisabled() {
        #expect(!ChatStyle.assistant.allowsSwipeQuotes(inHorizontalPager: true))
        #expect(ChatStyle.assistant.allowsSwipeQuotes(inHorizontalPager: false))
    }

    #if os(iOS)
    @Test("DrawerPan refuses left-swipe paging when pager is nil while keeping right-swipe Codex drawer")
    func drawerPanBlocksLeftSwipeAndPreservesRightSwipeDrawer() {
        let root = UIView(frame: CGRect(x: 0, y: 0, width: 466, height: 800))
        let drawer = AssistantDrawer()
        let coordinator = DrawerPan.Coordinator(drawer: drawer)
        coordinator.pager = nil
        coordinator.codexEdgeOpens = true
        coordinator.edgeOpens = false

        // Left swipe on Assistant must be refused (never triggers pager / Agents preview).
        let leftSwipe = coordinator.closedDecision(from: CGPoint(x: 300, y: 400), dx: -80, dy: 4, in: root)
        #expect(leftSwipe.refusal == "direction")

        // Right swipe from middle or leading edge still opens the frosted Codex drawer.
        let rightSwipeMid = coordinator.closedDecision(from: CGPoint(x: 180, y: 400), dx: 80, dy: 4, in: root)
        #expect(rightSwipeMid.refusal == nil && rightSwipeMid.mode == .drawer)

        let rightSwipeEdge = coordinator.closedDecision(from: CGPoint(x: 20, y: 400), dx: 80, dy: 4, in: root)
        #expect(rightSwipeEdge.refusal == nil && rightSwipeEdge.mode == .drawer)
    }
    #endif
}
