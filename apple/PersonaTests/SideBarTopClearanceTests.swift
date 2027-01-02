import CoreGraphics
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// Regression tests for dynamic vertical side-bar top clearance on iPhone Duo (`SideBarTopClearance`).
/// Covers resting folded/unfolded states, Dynamic Island Live Activity expansion and collapse, 180-degree
/// leading/trailing rotation, RTL layout direction, stale cross-posture isolation, unified consumers
/// (`CompactFloatingFoldedRail`, `DuoFoldedCodexRailOverlay`, `DuoTrailingActionRail`, `ShellSideRail`,
/// `SideColumn`), and live mounted rail rendering.
@Suite("Duo Side Bar Dynamic Top Clearance")
struct SideBarTopClearanceTests {
    private static let outerBounds = CGRect(x: 0, y: 0, width: 466, height: 678)
    private static let innerLandscapeBounds = CGRect(x: 0, y: 0, width: 951, height: 669)

    @Test("Resting folded outer Duo resolves to 174 pt baseline from live iOS 27.2 regions")
    func restingOuterDisplayMatchesBaseline() throws {
        // Real iOS 27.2 iPhone Duo outer-display measurements:
        // bar(trailing, 48) = (394, 174, 48, 470), occlusion = [camera (399.67, 29.33, 37, 37), status strip (382, 0, 84, 174)],
        // statusBarFrame = (0, 0, 466, 2) placeholder.
        let measured = try #require(SideBarTopClearance.measure(
            edge: .trailing,
            barFrame: CGRect(x: 394, y: 174, width: 48, height: 470),
            occlusionFrames: [
                CGRect(x: 399.67, y: 29.33, width: 37, height: 37),
                CGRect(x: 382, y: 0, width: 84, height: 174),
            ],
            statusBarFrame: CGRect(x: 0, y: 0, width: 466, height: 2),
            pageBounds: Self.outerBounds,
            sideSafeInset: 84
        ))

        #expect(measured == SideBarTopClearance(top: Theme.Shell.systemBarTopOuter, windowWidth: 466, edge: .trailing))
        #expect(SideBarTopClearance.resolvedTop(
            windowWidth: 466,
            edge: .trailing,
            measured: measured,
            pageHeight: Self.outerBounds.height,
            sideSafeInset: 84
        ) == Theme.Shell.systemBarTopOuter)
    }

    @Test("Dynamic Island Live Activity expansion shifts clearance downward and collapse restores resting baseline")
    func liveActivityExpansionAndCollapse() throws {
        // 1. Live Activity shifts UIKit bar region downward to 242.4 pt (quantized upward to 243 pt).
        let expandedByBar = try #require(SideBarTopClearance.measure(
            edge: .trailing,
            barFrame: CGRect(x: 394, y: 242.4, width: 48, height: 401.6),
            occlusionFrames: [CGRect(x: 382, y: 0, width: 84, height: 242.4)],
            statusBarFrame: CGRect(x: 0, y: 0, width: 466, height: 2),
            pageBounds: Self.outerBounds,
            sideSafeInset: 84
        ))
        #expect(expandedByBar.top == 243)

        // 2. Occlusion region alone (e.g. SwiftUI GeometryProxy.reservedRegions) also pushes clearance down.
        let expandedByOcclusion = try #require(SideBarTopClearance.measure(
            edge: .trailing,
            barFrame: .zero,
            occlusionFrames: [CGRect(x: 382, y: 0, width: 84, height: 248)],
            pageBounds: Self.outerBounds,
            sideSafeInset: 84
        ))
        #expect(expandedByOcclusion.top == 248)

        // 3. When both bar region and occlusion are reported, the deeper bottom wins so nothing overlaps.
        let expandedCombined = try #require(SideBarTopClearance.measure(
            edge: .trailing,
            barFrame: CGRect(x: 394, y: 236, width: 48, height: 408),
            occlusionFrames: [CGRect(x: 382, y: 0, width: 84, height: 248)],
            pageBounds: Self.outerBounds,
            sideSafeInset: 84
        ))
        #expect(expandedCombined.top == 248)

        // 4. Defensive vertical side-strip statusBarFrame also raises clearance when deeper.
        let expandedByStatusBar = try #require(SideBarTopClearance.measure(
            edge: .trailing,
            barFrame: CGRect(x: 394, y: 174, width: 48, height: 470),
            statusBarFrame: CGRect(x: 382, y: 0, width: 84, height: 252),
            pageBounds: Self.outerBounds,
            sideSafeInset: 84
        ))
        #expect(expandedByStatusBar.top == 252)

        // 5. Collapse back to resting state returns cleanly to 174 pt.
        let collapsed = try #require(SideBarTopClearance.measure(
            edge: .trailing,
            barFrame: CGRect(x: 394, y: 174, width: 48, height: 470),
            occlusionFrames: [CGRect(x: 382, y: 0, width: 84, height: 174)],
            pageBounds: Self.outerBounds,
            sideSafeInset: 84
        ))
        #expect(collapsed.top == Theme.Shell.systemBarTopOuter)
    }

    @Test("Unfolded inner landscape tracks 124 pt baseline and expanded heights without stale cross-posture bleed")
    func unfoldedInnerLandscapeAndCrossPostureIsolation() throws {
        let restingInner = try #require(SideBarTopClearance.measure(
            edge: .trailing,
            barFrame: CGRect(x: 879, y: 124, width: 48, height: 511),
            occlusionFrames: [CGRect(x: 867, y: 0, width: 84, height: 124)],
            pageBounds: Self.innerLandscapeBounds,
            sideSafeInset: 84
        ))
        #expect(restingInner == SideBarTopClearance(top: Theme.Shell.systemBarTopInner, windowWidth: 951, edge: .trailing))

        let expandedInner = try #require(SideBarTopClearance.measure(
            edge: .trailing,
            barFrame: CGRect(x: 879, y: 188, width: 48, height: 447),
            occlusionFrames: [CGRect(x: 867, y: 0, width: 84, height: 188)],
            pageBounds: Self.innerLandscapeBounds,
            sideSafeInset: 84
        ))
        #expect(expandedInner.top == 188)

        // Stale outer-display clearance (466 pt, 248 pt) must NOT bleed into unfolded landscape (951 pt).
        let outerExpanded = SideBarTopClearance(top: 248, windowWidth: 466, edge: .trailing)
        #expect(SideBarTopClearance.resolvedTop(
            windowWidth: 951,
            edge: .trailing,
            measured: outerExpanded,
            pageHeight: 669,
            sideSafeInset: 84
        ) == Theme.Shell.systemBarTopInner)

        // Stale inner-display clearance (951 pt, 188 pt) must NOT bleed into folded outer display (466 pt).
        #expect(SideBarTopClearance.resolvedTop(
            windowWidth: 466,
            edge: .trailing,
            measured: expandedInner,
            pageHeight: 678,
            sideSafeInset: 84
        ) == Theme.Shell.systemBarTopOuter)

        // Edge mismatch (.trailing measurement on .leading rail) falls back to baseline.
        #expect(SideBarTopClearance.resolvedTop(
            windowWidth: 466,
            edge: .leading,
            measured: outerExpanded,
            pageHeight: 678,
            sideSafeInset: 84
        ) == Theme.Shell.systemBarTopOuter)

        // Nil edge (non-vertical-bar posture such as unfolded portrait 669 pt) stays at baseline.
        #expect(SideBarTopClearance.resolvedTop(
            windowWidth: 669,
            edge: nil,
            measured: outerExpanded,
            pageHeight: 951,
            sideSafeInset: 0
        ) == Theme.Shell.systemBarTopInner)
    }

    @Test("180-degree leading edge and RTL direction filter occlusions to the active physical side strip")
    func leadingEdgeAndRTLFiltering() throws {
        // Leading edge (LTR = physical left): ignores trailing-side occlusion, honors leading-side occlusion.
        let leadingExpanded = try #require(SideBarTopClearance.measure(
            edge: .leading,
            barFrame: CGRect(x: 24, y: 240, width: 48, height: 404),
            occlusionFrames: [
                CGRect(x: 382, y: 0, width: 84, height: 310), // wrong edge: must be ignored
                CGRect(x: 0, y: 0, width: 84, height: 244),   // active leading edge
            ],
            pageBounds: Self.outerBounds,
            sideSafeInset: 84,
            rightToLeft: false
        ))
        #expect(leadingExpanded.top == 244)

        // Trailing edge in RTL = physical left strip.
        let rtlTrailing = try #require(SideBarTopClearance.measure(
            edge: .trailing,
            barFrame: CGRect(x: 24, y: 238, width: 48, height: 406),
            occlusionFrames: [
                CGRect(x: 382, y: 0, width: 84, height: 300), // physical right = leading in RTL, ignored
                CGRect(x: 0, y: 0, width: 84, height: 246),   // physical left = trailing in RTL
            ],
            pageBounds: Self.outerBounds,
            sideSafeInset: 84,
            rightToLeft: true
        ))
        #expect(rtlTrailing.top == 246)
    }

    @Test("Invalid, bottom-edge, center-screen, and pathological rects are ignored or safely clamped")
    func invalidAndOutOfBandInputsAreGuarded() throws {
        // Non-positive or NaN page bounds return nil.
        #expect(SideBarTopClearance.measure(
            edge: .trailing,
            barFrame: .zero,
            pageBounds: .zero,
            sideSafeInset: 84
        ) == nil)
        #expect(SideBarTopClearance.measure(
            edge: .trailing,
            barFrame: .zero,
            pageBounds: CGRect(x: 0, y: 0, width: CGFloat.nan, height: 678),
            sideSafeInset: 84
        ) == nil)

        // Center-screen occlusion, bottom home-indicator occlusion, horizontal top status bar, and
        // wrong-side barFrame all leave baseline untouched.
        let guarded = try #require(SideBarTopClearance.measure(
            edge: .trailing,
            barFrame: CGRect(x: 24, y: 260, width: 48, height: 380), // wrong physical side
            occlusionFrames: [
                CGRect(x: 120, y: 40, width: 220, height: 260),      // center content, not side strip
                CGRect(x: 382, y: 610, width: 84, height: 68),       // bottom edge, minY >= 50% height
            ],
            statusBarFrame: CGRect(x: 0, y: 0, width: 466, height: 59), // full-width horizontal bar
            pageBounds: Self.outerBounds,
            sideSafeInset: 84
        ))
        #expect(guarded.top == Theme.Shell.systemBarTopOuter)

        // Short synthetic bar (e.g. non-Duo simulator with -sideBars YES) never drops below baseline.
        let shortSynthetic = try #require(SideBarTopClearance.measure(
            edge: .trailing,
            barFrame: CGRect(x: 394, y: 18, width: 48, height: 620),
            pageBounds: Self.outerBounds,
            sideSafeInset: 84
        ))
        #expect(shortSynthetic.top == Theme.Shell.systemBarTopOuter)

        // Ceiling clamp prevents extreme values from pushing controls off-screen.
        let ceiling = SideBarTopClearance.resolvedTop(
            windowWidth: 466,
            edge: .trailing,
            measured: SideBarTopClearance(top: 900, windowWidth: 466, edge: .trailing),
            pageHeight: 678,
            sideSafeInset: 84
        )
        #expect(ceiling == 678 - Theme.Shell.systemBarItem - Theme.Shell.sideRailFoot)
    }

    @MainActor @Test("All Duo right-rail layouts and SideColumn share identical dynamic top clearance")
    func allDuoRailConsumersStayAlignedAcrossLiveActivityChanges() {
        let expandedOuter = SideBarTopClearance(top: 244, windowWidth: 466, edge: .trailing)
        let expandedInner = SideBarTopClearance(top: 190, windowWidth: 951, edge: .trailing)

        // 1. Folded outer Duo: open Codex rail & closed CompactFloatingFoldedRail align pixel-for-pixel at 244 pt.
        let openRailTop = DuoFoldedCodexDrawerLayout.railTopClearance(
            windowWidth: 466,
            edge: .trailing,
            clearance: expandedOuter,
            pageHeight: 678,
            sideSafeInset: 84
        )
        let closedZeroPadOffset = CompactFloatingFoldedRailLayout.topOffset(
            windowWidth: 466,
            containerTopPad: 0,
            edge: .trailing,
            clearance: expandedOuter,
            pageHeight: 678,
            sideSafeInset: 84
        )
        let closedClassicPadOffset = CompactFloatingFoldedRailLayout.topOffset(
            windowWidth: 466,
            containerTopPad: SplitTopPadState.minimum,
            edge: .trailing,
            clearance: expandedOuter,
            pageHeight: 678,
            sideSafeInset: 84
        )
        #expect(openRailTop == 244)
        #expect(closedZeroPadOffset == 244)
        #expect(SplitTopPadState.minimum + closedClassicPadOffset == 244)

        // 2. Inline occlusion frames work identically even without a root SideBarTopClearance in the environment.
        let inlineOcclusion = [CGRect(x: 382, y: 0, width: 84, height: 246)]
        #expect(CompactFloatingFoldedRailLayout.topOffset(
            windowWidth: 466,
            containerTopPad: 0,
            edge: .trailing,
            occlusionFrames: inlineOcclusion,
            pageHeight: 678,
            sideSafeInset: 84
        ) == 246)

        // 3. Unfolded inner landscape DuoTrailingActionRail shifts to 190 pt.
        #expect(DuoTrailingActionRailLayout.topClearance(
            windowWidth: 951,
            edge: .trailing,
            clearance: expandedInner,
            pageHeight: 669,
            sideSafeInset: 84
        ) == 190)

        // 4. SideColumn room shrinks when Live Activity expands, restores when it collapses, and preserves a
        //    surviving rail's dynamic clearance when a sibling rail disappears during a transition.
        let sideColumn = SideColumn()
        let railA = UUID(), railB = UUID()
        sideColumn.report(railA, top: 380, windowWidth: 466, topClearance: Theme.Shell.systemBarTopOuter)
        #expect(sideColumn.room == 380 - Theme.Shell.systemBarTopOuter)
        sideColumn.updateTopClearance(244, for: railA, windowWidth: 466)
        #expect(sideColumn.room == CGFloat(380 - 244))
        sideColumn.report(railB, top: 390, windowWidth: 466, topClearance: 244)
        sideColumn.report(railB, top: nil, windowWidth: 466)
        #expect(sideColumn.room == CGFloat(380 - 244), "disappearing sibling rail must not wipe active rail's dynamic clearance")
        sideColumn.updateTopClearance(Theme.Shell.systemBarTopOuter, for: railA, windowWidth: 466)
        #expect(sideColumn.room == 380 - Theme.Shell.systemBarTopOuter)
    }

    @MainActor @Test("Mounted CompactFloatingFoldedRail and DuoFoldedCodexRailOverlay shift dynamically with SideBarTopClearance")
    func mountedFoldedRailsTrackDynamicTopClearance() async throws {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)

        func measureButtonMinY(clearance: SideBarTopClearance?, showOpenDrawer: Bool) async throws -> CGFloat {
            let drawer = AssistantDrawer()
            drawer.codexOverlay = true
            drawer.reduceMotion = true
            if showOpenDrawer { drawer.open() }

            final class Box { var minY: CGFloat? }
            let box = Box()

            let rootView: AnyView
            if showOpenDrawer {
                rootView = AnyView(
                    Color.clear
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .overlay {
                            DuoFoldedCodexRailOverlay(drawer: drawer, edge: .trailing) {
                                Button(action: {}) {
                                    Circle().frame(width: Theme.Shell.systemBarItem, height: Theme.Shell.systemBarItem)
                                }
                                .onGeometryChange(for: CGFloat.self) { $0.frame(in: .named("rail-test-space")).minY } action: {
                                    box.minY = $0
                                }
                            }
                        }
                        .coordinateSpace(.named("rail-test-space"))
                        .environment(\.sideBarTopClearance, clearance)
                )
            } else {
                rootView = AnyView(
                    Color.clear
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .overlay {
                            CompactFloatingFoldedRail(
                                edge: .trailing,
                                hasPrimary: false,
                                primary: { EmptyView() },
                                actions: {
                                    Button(action: {}) {
                                        Circle().frame(width: Theme.Shell.systemBarItem, height: Theme.Shell.systemBarItem)
                                    }
                                    .onGeometryChange(for: CGFloat.self) { $0.frame(in: .named("rail-test-space")).minY } action: {
                                        box.minY = $0
                                    }
                                }
                            )
                        }
                        .coordinateSpace(.named("rail-test-space"))
                        .environment(\.duoFoldedCodexTopPad, 0)
                        .environment(\.sideBarTopClearance, clearance)
                )
            }

            let window = UIWindow(windowScene: scene)
            window.frame = Self.outerBounds
            let root = UIViewController()
            window.rootViewController = root
            window.makeKeyAndVisible()
            defer { window.isHidden = true }

            let host = UIHostingController(rootView: rootView)
            root.addChild(host)
            root.view.addSubview(host.view)
            host.view.frame = Self.outerBounds
            host.didMove(toParent: root)
            window.layoutIfNeeded()
            let own = host.view.safeAreaInsets
            host.additionalSafeAreaInsets = UIEdgeInsets(
                top: 0,
                left: 0,
                bottom: max(0, 34 - own.bottom),
                right: max(0, 84 - own.right)
            )
            for _ in 0..<8 {
                try await Task.sleep(for: .milliseconds(50))
                window.layoutIfNeeded()
            }

            // `rail-test-space` starts below `host.view.safeAreaInsets.top`, so `minY` is directly relative
            // to the container's safe-area top on both iPhone Duo (top == 0) and standard CI simulators (top == 62).
            return try #require(box.minY, "missing mounted rail button measurement")
        }

        let restingClearance = SideBarTopClearance(top: Theme.Shell.systemBarTopOuter, windowWidth: 466, edge: .trailing)
        let expandedClearance = SideBarTopClearance(top: 244, windowWidth: 466, edge: .trailing)

        let closedRestingY = try await measureButtonMinY(clearance: restingClearance, showOpenDrawer: false)
        let closedExpandedY = try await measureButtonMinY(clearance: expandedClearance, showOpenDrawer: false)
        let openRestingY = try await measureButtonMinY(clearance: restingClearance, showOpenDrawer: true)
        let openExpandedY = try await measureButtonMinY(clearance: expandedClearance, showOpenDrawer: true)

        #expect(abs(closedRestingY - Theme.Shell.systemBarTopOuter) <= 2,
                "closed rail resting minY expected ~174, got \(closedRestingY)")
        #expect(abs(closedExpandedY - 244) <= 2,
                "closed rail expanded minY expected ~244, got \(closedExpandedY)")
        #expect(closedExpandedY - closedRestingY >= 68,
                "closed rail must shift down by Live Activity delta (+70 pt), got \(closedExpandedY - closedRestingY)")

        #expect(abs(openRestingY - Theme.Shell.systemBarTopOuter) <= 2,
                "open rail resting minY expected ~174, got \(openRestingY)")
        #expect(abs(openExpandedY - 244) <= 2,
                "open rail expanded minY expected ~244, got \(openExpandedY)")
        #expect(abs(closedExpandedY - openExpandedY) <= 1,
                "closed and open rails must remain pixel-aligned when Live Activity expands")
    }

    @MainActor @Test("readsSideBarTop publishes live clearance on iPhone Duo without feedback loops")
    func liveSideBarTopReaderPublishesClearance() async throws {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        var observed: SideBarTopClearance?

        struct ReaderHarness: View {
            let onChange: (SideBarTopClearance?) -> Void
            @Environment(\.sideBarTopClearance) private var clearance

            var body: some View {
                Color.clear
                    .onChange(of: clearance, initial: true) { _, next in onChange(next) }
            }
        }

        let content = ReaderHarness { observed = $0 }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .readsSideBarTop(edge: .trailing)

        let window = UIWindow(windowScene: scene)
        window.frame = scene.windows.first(where: { !$0.isHidden })?.bounds ?? Self.outerBounds
        window.rootViewController = UIHostingController(rootView: content)
        window.makeKeyAndVisible()
        defer { window.isHidden = true }

        for _ in 0..<8 {
            try await Task.sleep(for: .milliseconds(50))
            window.layoutIfNeeded()
        }

        #if compiler(>=6.4)
        if #available(iOS 27.1, *) {
            let live = try #require(observed, "expected readsSideBarTop to publish clearance on iOS 27.1+")
            let expectedBaseline = TabSwitchLayout.systemBarTop(windowWidth: window.bounds.width)
            #expect(live.top >= expectedBaseline)
            #expect(live.edge == .trailing)
            #expect(abs(live.windowWidth - window.bounds.width.rounded()) <= 1)
        }
        #else
        #expect(observed == nil)
        #endif
    }
}
