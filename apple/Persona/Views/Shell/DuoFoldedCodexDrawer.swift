import SwiftUI
import PersonaWire

extension EnvironmentValues {
    /// Active vertical bar edge when the Codex-style full-screen frosted overlay drawer is active
    /// on iPhone Duo's folded outer cover screen (`DuoFoldedCodexDrawerLayout.isActive`).
    /// Strictly nil on unfolded Duo (portrait and landscape), ordinary iPhones, iPads, macOS, and visionOS.
    @Entry var duoFoldedCodexEdge: HorizontalEdge? = nil

    /// Drawer instance driving the folded Duo Codex overlay rail morphing.
    /// Observed only by small scoped modifiers (`ShellRailDrawerFade`, `DuoFoldedCodexRailOverlay`,
    /// `DuoFoldedCodexPageOverlay`) so parent pages never redraw while dragging (P5).
    @Entry var duoFoldedCodexDrawer: AssistantDrawer? = nil

    /// Top padding applied by `AssistantDrawerLayout` above `page` while the folded Duo Codex overlay
    /// is active, so closed-state vertical rail controls inside `page` align pixel-for-pixel with
    /// `DuoFoldedCodexRailOverlay` without reading global window frames (P7).
    @Entry var duoFoldedCodexTopPad: CGFloat = 0
}

/// Posture gate and geometry contract for the Codex-style full-screen frosted overlay drawer and
/// in-place right vertical rail morphing, strictly scoped to iPhone Duo's folded cover screen.
nonisolated enum DuoFoldedCodexDrawerLayout {
    enum RailMode: Equatable, Sendable {
        case closed
        case open
    }

    /// Strict activation gate: phone idiom + compact horizontal size class + system vertical side-bar edge,
    /// with optional full window-width upper bound (`< Theme.Shell.outerDisplayWidest`).
    /// Always returns `false` on unfolded Duo (portrait or landscape), normal iPhones, iPads, macOS, and visionOS.
    static func isActive(
        isPhone: Bool,
        isCompactWidth: Bool,
        railEdge: HorizontalEdge?,
        windowWidth: CGFloat? = nil
    ) -> Bool {
        guard isPhone, isCompactWidth, railEdge != nil else { return false }
        if let windowWidth {
            return windowWidth.isFinite && windowWidth > 0 && windowWidth < Theme.Shell.outerDisplayWidest
        }
        return true
    }

    /// Discrete rail state derived from drawer progress (`0` closed ... `1` open).
    static func railMode(progress: CGFloat) -> RailMode {
        progress > 0.5 ? .open : .closed
    }

    /// Opacity of the closed-state page rail (`ShellSideRail`) during the morph: fades out cleanly
    /// before the open-state rail reaches full prominence so no double buttons appear.
    static func closedRailOpacity(progress: CGFloat) -> Double {
        let clamped = min(1, max(0, Double(progress)))
        return max(0, 1 - clamped * 1.35)
    }

    /// Opacity of the open-state Codex vertical rail (`×` + blue New Chat + bottom `[⚙ / 🔍]` capsule).
    static func openRailOpacity(progress: CGFloat) -> Double {
        let clamped = min(1, max(0, Double(progress)))
        return max(0, min(1, (clamped - 0.12) / 0.88))
    }

    /// Subtle scale factor for the fading closed-state rail (1.0 when Reduce Motion is enabled).
    static func closedRailScale(progress: CGFloat, reduceMotion: Bool) -> CGFloat {
        guard !reduceMotion else { return 1 }
        let clamped = min(1, max(0, progress))
        return 1 - 0.06 * clamped
    }

    /// Subtle scale factor for the appearing open-state rail (1.0 when Reduce Motion is enabled).
    static func openRailScale(progress: CGFloat, reduceMotion: Bool) -> CGFloat {
        guard !reduceMotion else { return 1 }
        let clamped = min(1, max(0, progress))
        return 0.94 + 0.06 * clamped
    }

    /// Soft-focus blur radius applied to the underlying page while opening (0 at rest or under Reduce Motion).
    static func pageBlurRadius(progress: CGFloat, reduceMotion: Bool) -> CGFloat {
        guard !reduceMotion else { return 0 }
        let clamped = min(1, max(0, progress))
        return clamped * Theme.Shell.codexDrawerBlur
    }

    /// Width of the rail column centered beneath the Dynamic Island and status-bar clock/battery ring.
    static func railColumnWidth(inset: CGFloat) -> CGFloat {
        TabSwitchLayout.sideColumn(inset: inset)
    }

    /// Distance from the physical screen edge to the rail column, matching `ShellSideRail`.
    static func railOuterPadding(inset: CGFloat) -> CGFloat {
        max(0, inset - railColumnWidth(inset: inset))
    }

    /// Minimum top clearance beneath the cover screen's Dynamic Island, clock, and battery/signal ring,
    /// dynamically following expanded Live Activities when live clearance or occlusion frames are available.
    static func railTopClearance(
        windowWidth: CGFloat,
        edge: HorizontalEdge? = nil,
        clearance: SideBarTopClearance? = nil,
        occlusionFrames: [CGRect] = [],
        pageHeight: CGFloat = 0,
        sideSafeInset: CGFloat = 0,
        rightToLeft: Bool = false
    ) -> CGFloat {
        TabSwitchLayout.systemBarTop(
            windowWidth: windowWidth,
            edge: edge,
            clearance: clearance,
            occlusionFrames: occlusionFrames,
            pageHeight: pageHeight,
            sideSafeInset: sideSafeInset,
            rightToLeft: rightToLeft
        )
    }

    /// Hit-test width of the open-drawer rail strip's blank-area tap-to-dismiss backdrop.
    /// Matches the side-bar safe-area strip (`inset`) so tapping any empty space in the rail column
    /// dismisses the drawer without intruding into the adjacent conversation list.
    static func railBlankDismissWidth(inset: CGFloat) -> CGFloat {
        guard inset.isFinite, inset > 0 else { return 0 }
        return inset
    }

    /// Whether tapping non-button blank space in the rail column should dismiss the folded Duo Codex drawer.
    static func allowsBlankAreaDismiss(progress: CGFloat, inset: CGFloat) -> Bool {
        railMode(progress: progress) == .open && railBlankDismissWidth(inset: inset) > 0
    }
}

#if os(iOS)
/// Scoped modifier on `ShellSideRail`: fades and disables the closed-state rail in place only while
/// the folded Duo Codex overlay drawer is opening or open. Complete no-op on every other posture.
struct ShellRailDrawerFade: ViewModifier {
    @Environment(\.duoFoldedCodexEdge) private var codexEdge
    @Environment(\.duoFoldedCodexDrawer) private var drawer

    func body(content: Content) -> some View {
        if codexEdge != nil, let drawer {
            content.modifier(ActiveFade(drawer: drawer))
        } else {
            content
        }
    }

    private struct ActiveFade: ViewModifier {
        let drawer: AssistantDrawer
        @Environment(\.accessibilityReduceMotion) private var reduceMotion

        func body(content: Content) -> some View {
            let progress = drawer.progress
            content
                .opacity(DuoFoldedCodexDrawerLayout.closedRailOpacity(progress: progress))
                .scaleEffect(DuoFoldedCodexDrawerLayout.closedRailScale(progress: progress, reduceMotion: reduceMotion))
                .allowsHitTesting(progress == 0)
                .accessibilityHidden(progress > 0)
        }
    }
}

/// Full-bleed frosted glass veil drawn over the blurred page during folded Duo Codex overlay presentation.
/// Only this view observes `drawer.progress` so neither the page nor the sidebar redraws per frame (P5).
struct DuoFoldedCodexGlassVeil: View {
    let drawer: AssistantDrawer
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

    var body: some View {
        if drawer.isOut {
            Group {
                if reduceTransparency {
                    Theme.pageBackground
                } else {
                    Rectangle()
                        .fill(.ultraThinMaterial)
                        .overlay(Theme.Shell.codexDrawerTint)
                }
            }
            .ignoresSafeArea()
            .opacity(Double(drawer.progress))
            .allowsHitTesting(false)
            .accessibilityHidden(true)
        }
    }
}

/// Scoped page modifier for folded Duo Codex overlay mode: keeps the underlying chat/page at full width,
/// applies smooth progressive soft-focus blur and full-screen frosted glass veil while opening, and stays
/// zero-overhead at rest (`progress == 0`).
struct DuoFoldedCodexPageOverlay: ViewModifier {
    let drawer: AssistantDrawer
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    func body(content: Content) -> some View {
        let progress = drawer.progress
        let out = progress > 0
        let blur = DuoFoldedCodexDrawerLayout.pageBlurRadius(progress: progress, reduceMotion: reduceMotion)
        content
            .blur(radius: blur)
            .allowsHitTesting(!out)
            .accessibilityHidden(out)
            .overlay { DuoFoldedCodexGlassVeil(drawer: drawer) }
    }
}

/// Positions the open-drawer Codex vertical rail in the exact same edge column as `ShellSideRail`,
/// directly beneath the cover screen's Dynamic Island, clock, and battery/signal ring.
/// Non-button blank space in that rail strip acts as a tap-to-dismiss backdrop matching `DrawerPageMotion`.
struct DuoFoldedCodexRailOverlay<Rail: View>: View {
    let drawer: AssistantDrawer
    let edge: HorizontalEdge
    @ViewBuilder var content: () -> Rail
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.sideBarTopClearance) private var sideBarTopClearance
    @Environment(\.layoutDirection) private var layoutDirection

    var body: some View {
        let progress = drawer.progress
        let opacity = DuoFoldedCodexDrawerLayout.openRailOpacity(progress: progress)
        let interactive = DuoFoldedCodexDrawerLayout.railMode(progress: progress) == .open
        let alignment: Alignment = edge == .trailing ? .topTrailing : .topLeading
        GeometryReader { inside in
            GeometryReader { whole in
                let inset = max(0, whole.size.width - inside.size.width)
                let column = DuoFoldedCodexDrawerLayout.railColumnWidth(inset: inset)
                let outerPad = DuoFoldedCodexDrawerLayout.railOuterPadding(inset: inset)
                let topMin = DuoFoldedCodexDrawerLayout.railTopClearance(
                    windowWidth: whole.size.width,
                    edge: edge,
                    clearance: sideBarTopClearance,
                    occlusionFrames: whole.duoOcclusionFrames(),
                    pageHeight: whole.size.height,
                    sideSafeInset: inset,
                    rightToLeft: layoutDirection == .rightToLeft
                )
                let dismissWidth = DuoFoldedCodexDrawerLayout.railBlankDismissWidth(inset: inset)
                let canDismiss = DuoFoldedCodexDrawerLayout.allowsBlankAreaDismiss(progress: progress, inset: inset)
                ZStack(alignment: alignment) {
                    if canDismiss {
                        Color.clear
                            .contentShape(.rect)
                            .onTapGesture { drawer.close() }
                            .frame(width: dismissWidth)
                            .frame(maxHeight: .infinity)
                            .accessibilityElement()
                            .accessibilityLabel("Close Sidebar")
                            .accessibilityAddTraits(.isButton)
                            .accessibilityAction { drawer.close() }
                            .accessibilityAction(.escape) { drawer.close() }
                            .accessibilityIdentifier("assistant-drawer-close")
                            .accessibilitySortPriority(-1)
                            .ignoresSafeArea(.container, edges: [.top, .bottom])
                    }
                    content()
                        .dynamicTypeSize(Theme.Shell.switchTypeSize)
                        .frame(width: column)
                        .padding(.top, topMin)
                        .padding(.bottom, Theme.Shell.sideRailFoot)
                        .padding(edge == .trailing ? .trailing : .leading, outerPad)
                        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: alignment)
                        .animation(reduceMotion ? nil : Theme.Motion.layout, value: topMin)
                        .opacity(opacity)
                        .scaleEffect(DuoFoldedCodexDrawerLayout.openRailScale(progress: progress, reduceMotion: reduceMotion))
                        .allowsHitTesting(interactive)
                        .accessibilityHidden(!interactive)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: alignment)
            }
            .ignoresSafeArea(.container, edges: edge == .trailing ? .trailing : .leading)
        }
    }
}

/// Open-drawer right vertical rail for iPhone Duo's folded cover screen:
/// - Top (directly under Dynamic Island + clock/battery ring): circular glass `×` close button
///   + vibrant blue circular New Chat button;
/// - Bottom-right: vertical glass capsule (`⚙` Settings on top + `🔍` Search on bottom).
///
/// Reuses `AssistantSidebar(part: .footer, footerAxis: .vertical, foldedCodexRail: true)` for the
/// governed New Chat, Settings, and Search entries so zero unmanaged controls are introduced.
struct DuoFoldedCodexRail: View {
    let close: () -> Void
    let newConversation: () -> Void
    let openSettings: () -> Void
    let sharedUI: AssistantSidebarUI
    var onOpenExtension: ((ExtensionNavRoute) -> Void)? = nil
    var shownAgentKey: SessionKey? = nil

    var body: some View {
        VStack(spacing: Theme.Shell.sideRailSpacing) {
            Button(action: close) {
                ThemedIcon(Theme.Icon.close)
                    .font(Theme.Font.heading)
                    .foregroundStyle(Color.primary)
                    .scaledFrame(width: Theme.Shell.systemBarItem, height: Theme.Shell.systemBarItem)
                    .surface(interactive: true, in: .circle)
                    .overlay(Circle().strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline))
                    .contentShape(.circle)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(String(localized: "Close Sidebar"))
            .accessibilityIdentifier("duo-folded-drawer-close")

            AssistantSidebar(
                current: nil,
                open: { _ in },
                openDirectionAgent: { _ in },
                newConversation: newConversation,
                openProfile: {},
                openRoutines: {},
                openKnowledge: {},
                openSettings: openSettings,
                drawer: nil,
                onOpenExtension: onOpenExtension,
                shownAgentKey: shownAgentKey,
                part: .footer,
                footerAxis: .vertical,
                foldedCodexRail: true,
                shared: sharedUI
            )
            .frame(maxHeight: .infinity)
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("duo-folded-codex-rail")
    }
}

/// Scoped wrapper for `SplitNavigation.drawerLayout` (Merged layout on folded Duo): reads `AppModel` and
/// `PadRouter` inside its own body so `SplitNavigation` itself never subscribes to `AppModel` (P5).
struct DuoFoldedUnifiedCodexRail: View {
    @Environment(AppModel.self) private var model
    @Environment(\.padRouter) private var router
    let state: UnifiedSidebar
    let drawer: AssistantDrawer

    var body: some View {
        DuoFoldedCodexRail(
            close: {
                Haptics.tap()
                drawer.close()
            },
            newConversation: {
                Haptics.tap()
                if state.part == .agents, model.selectedTabNow != .assistant { model.selectedTab = .assistant }
                router?.show(.newConversation)
                drawer.close()
            },
            openSettings: {
                Haptics.tap()
                drawer.close()
                model.shellSettings = true
            },
            sharedUI: state.ui,
            onOpenExtension: { route in
                router?.show(.extensionPage(route))
                drawer.close()
            },
            shownAgentKey: state.shownAgent ?? state.directionAgent
        )
    }
}

/// Vertical stack layout that optionally reverses child order without duplicating views in source.
/// Used by `AssistantSidebar.shellFooter` in folded Duo Codex rail mode so Settings sits above Search
/// inside the bottom-right glass capsule while keeping a single governed control per action.
struct FoldedRailPairLayout: Layout {
    var spacing: CGFloat = Theme.Space.xxs
    var reversed: Bool

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        var width: CGFloat = 0
        var height: CGFloat = 0
        for (index, subview) in subviews.enumerated() {
            let size = subview.sizeThatFits(proposal)
            width = max(width, size.width)
            height += size.height
            if index > 0 { height += spacing }
        }
        return CGSize(width: width, height: height)
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        let ordered = reversed ? Array(subviews.reversed()) : Array(subviews)
        var y = bounds.minY
        for subview in ordered {
            let size = subview.sizeThatFits(proposal)
            let x = bounds.midX - size.width / 2
            subview.place(at: CGPoint(x: x, y: y), proposal: ProposedViewSize(size))
            y += size.height + spacing
        }
    }
}

/// Soft alpha fade mask along the bottom edge (and subtly along the rail side) of the folded Duo
/// Codex overlay drawer list so scrolled rows dissolve seamlessly into the translucent frosted glass.
struct DuoFoldedCodexListMask: ViewModifier {
    let edge: HorizontalEdge?

    func body(content: Content) -> some View {
        if let edge {
            content
                .mask {
                    GeometryReader { geo in
                        let height = max(geo.size.height, 1)
                        let width = max(geo.size.width, 1)
                        let bottomStop = max(0, 1 - Theme.Shell.codexDrawerBottomFade / height)
                        let railStop = max(0, 1 - Theme.Shell.codexDrawerRailFade / width)
                        LinearGradient(
                            stops: [
                                .init(color: .black, location: 0),
                                .init(color: .black, location: bottomStop),
                                .init(color: .clear, location: 1),
                            ],
                            startPoint: .top,
                            endPoint: .bottom
                        )
                        .mask {
                            LinearGradient(
                                stops: [
                                    .init(color: .black, location: 0),
                                    .init(color: .black, location: railStop),
                                    .init(color: .black.opacity(0.25), location: 1),
                                ],
                                startPoint: edge == .trailing ? .leading : .trailing,
                                endPoint: edge == .trailing ? .trailing : .leading
                            )
                        }
                    }
                }
        } else {
            content
        }
    }
}
#endif
