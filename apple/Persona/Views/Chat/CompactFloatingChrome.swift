import Foundation
import PersonaModuleAPI
import PersonaWire
import SwiftUI

/// Persistent preference for compact-screen floating corner capsules (folded iPhone Duo / compact iPhone).
/// Strictly gated to `horizontalSizeClass == .compact`; regular-width screens (unfolded Duo / iPad) are unaffected.
nonisolated enum CompactFloatingChromePrefs {
    static let enabledKey = "chat.compactFloatingChrome"
    /// Disabled by default so compact iPhones keep the standard top bar and persistent composer unless
    /// the user explicitly opts in under Settings › Appearance.
    static let enabledByDefault = false
}

/// Pure token-backed layout metrics for compact floating capsules and full-bleed scroll margins.
nonisolated enum CompactFloatingChromeMetrics {
    /// Clearance above the oldest message when scrolled to the very top of the transcript, keeping the first
    /// line readable below the top-left capsule while letting messages scroll edge-to-edge past it.
    static let topScrollRoom: CGFloat = Theme.Size.avatarXL

    /// Clearance above the oldest message in compact floating mode:
    /// - Ordinary compact iPhone (`hasVerticalRail == false`): full `topScrollRoom` (`48 pt`) to clear the top-left capsule;
    /// - Folded iPhone Duo (`hasVerticalRail == true`): modest `Theme.Space.s` (`8 pt`) breathing room because the
    ///   controls live in the vertical side rail instead of the top-left corner.
    static func topScrollRoom(hasVerticalRail: Bool) -> CGFloat {
        hasVerticalRail ? Theme.Space.s : topScrollRoom
    }

    /// Clearance below the newest message when scrolled to the bottom of the transcript in collapsed floating mode,
    /// so the latest reply rests cleanly above the bottom-right floating capsule and home indicator.
    static func bottomScrollClearance(safeBottom: CGFloat) -> CGFloat {
        max(0, safeBottom) + Theme.Size.tapTarget + Theme.Space.m
    }
}

/// Snapshot of inputs governing whether compact floating chrome is eligible and whether the composer must stay expanded.
nonisolated struct CompactFloatingChromeInputs: Equatable, Sendable {
    var preferenceEnabled: Bool
    var isCompactWidth: Bool
    var isBackgroundActivity: Bool = false
    var isViewingSubagent: Bool = false
    var isInVoiceCall: Bool = false
    var isHostedSheet: Bool = false
    var isChatPane: Bool = true
    var isPickMode: Bool = false
    var isSideBars: Bool = false
    var hasFoldedDuoRail: Bool = false

    var isFocused: Bool = false
    var hasDraft: Bool = false
    var hasAttachments: Bool = false
    var isDictating: Bool = false
    var hasMentionMenu: Bool = false
    var hasBlockingFooterContent: Bool = false
    var attachPresented: Bool = false

    /// Compact floating chrome is strictly limited to compact single-screen chat sessions.
    var isEligible: Bool {
        preferenceEnabled
            && isCompactWidth
            && !isBackgroundActivity
            && !isViewingSubagent
            && !isInVoiceCall
            && !isHostedSheet
            && isChatPane
            && !isPickMode
            && (!isSideBars || hasFoldedDuoRail)
    }

    var canCollapse: Bool { isEligible && !mustStayExpanded }

    /// Any active composition, draft, attachment, dictation, mention menu, or critical card keeps the full composer open.
    var mustStayExpanded: Bool {
        isFocused
            || hasDraft
            || hasAttachments
            || isDictating
            || hasMentionMenu
            || hasBlockingFooterContent
            || attachPresented
    }
}

/// Pure, unit-testable state machine for compact floating chrome collapse/expand transitions and scroll anti-flicker.
nonisolated struct CompactFloatingChromeState: Equatable, Sendable {
    enum ComposerMode: Equatable, Sendable {
        case floatingPill
        case expanded
    }

    /// Cumulative user drag distance (pt) required to auto-collapse an empty expanded composer.
    static let collapseDragThreshold: CGFloat = 24
    /// Grace period (seconds) after an explicit expand tap so keyboard-animation scroll shifts never snap back.
    static let expandGraceInterval: TimeInterval = 0.35
    static let initial = CompactFloatingChromeState()

    var manuallyExpanded: Bool = false
    var dragAccumulated: CGFloat = 0
    var lastExpandedAt: Date = .distantPast

    func mode(for inputs: CompactFloatingChromeInputs) -> ComposerMode {
        !manuallyExpanded && inputs.canCollapse ? .floatingPill : .expanded
    }

    func isCollapsed(for inputs: CompactFloatingChromeInputs) -> Bool {
        mode(for: inputs) == .floatingPill
    }

    mutating func expandManually(now: Date = .now) {
        manuallyExpanded = true
        dragAccumulated = 0
        lastExpandedAt = now
    }

    mutating func collapseImmediately() {
        manuallyExpanded = false
        dragAccumulated = 0
    }

    mutating func beginDrag() {
        dragAccumulated = 0
    }

    mutating func endDrag() {
        dragAccumulated = 0
    }

    /// Records user-driven vertical scroll delta during an interactive drag.
    /// Returns `true` when the threshold is crossed and the composer transitions from expanded to collapsed.
    @discardableResult
    mutating func recordDrag(
        delta: CGFloat,
        userDragging: Bool,
        inputs: CompactFloatingChromeInputs,
        now: Date = .now
    ) -> Bool {
        guard userDragging, manuallyExpanded, inputs.canCollapse else { return false }
        guard now.timeIntervalSince(lastExpandedAt) >= Self.expandGraceInterval else { return false }
        dragAccumulated += abs(delta)
        if dragAccumulated >= Self.collapseDragThreshold {
            manuallyExpanded = false
            dragAccumulated = 0
            return true
        }
        return false
    }

    /// Called when keyboard focus ends or an empty draft finishes sending.
    /// Returns `true` when the composer collapses back to the floating pill.
    @discardableResult
    mutating func handleFocusOrDraftSettled(
        inputs: CompactFloatingChromeInputs,
        now: Date = .now
    ) -> Bool {
        guard manuallyExpanded, inputs.canCollapse else { return false }
        guard now.timeIntervalSince(lastExpandedAt) >= Self.expandGraceInterval else { return false }
        manuallyExpanded = false
        dragAccumulated = 0
        return true
    }

    /// Pure gating helper for top-left compact floating chrome in Persona `AssistantTopBar`.
    static func showsAssistantCompactFloatingTopBar(
        preferenceEnabled: Bool,
        isCompactWidth: Bool,
        sidebarIsColumn: Bool,
        hasConversationKey: Bool
    ) -> Bool {
        preferenceEnabled && isCompactWidth && !sidebarIsColumn && hasConversationKey
    }

    /// Pure gating helper for whether the top-left compact floating capsule shows an offline connection icon button.
    @MainActor static func showsOfflineConnectionButton(connection: ConnectionStatus.Phase) -> Bool {
        connection != .online
    }

    /// Pure gating helper for the compact floating top-bar / folded-rail Session Info shortcut on Agent chats:
    /// appears when online and the `.overview` header placement is `.pinned` (its iPhone default); `.more`
    /// keeps Session Overview inside `•••` More and `.hidden` omits it from both.
    @MainActor static func showsCompactOverviewShortcut(
        connection: ConnectionStatus.Phase,
        placements: AppleShellPlacements
    ) -> Bool {
        connection == .online && placements.effectiveHeaderVisibility(.overview) == .pinned
    }

    /// Pure gating helper for the compact floating bottom-capsule Terminal shortcut: requires an Agent
    /// chat with terminal capability and an effective header visibility of `.pinned`.
    static func showsCompactTerminalShortcut(
        isAgentChat: Bool,
        canTerminal: Bool,
        placements: AppleShellPlacements
    ) -> Bool {
        isAgentChat && canTerminal && placements.effectiveHeaderVisibility(.terminal) == .pinned
    }
}

/// Posture gate and vertical alignment geometry for migrating `CompactFloatingChrome` top controls from
/// the top-left corner capsule into the vertical side rail, strictly scoped to iPhone Duo's folded cover screen.
nonisolated enum CompactFloatingFoldedRailLayout {
    /// Strict activation gate: requires `CompactFloatingChrome` enabled AND `DuoFoldedCodexDrawerLayout.isActive(...)`
    /// (folded iPhone Duo cover screen only). Always `false` on ordinary compact iPhones, unfolded Duo (portrait or
    /// landscape), iPad, macOS, visionOS, and default non-floating mode.
    static func isActive(
        preferenceEnabled: Bool,
        isPhone: Bool,
        isCompactWidth: Bool,
        railEdge: HorizontalEdge?,
        windowWidth: CGFloat? = nil
    ) -> Bool {
        guard preferenceEnabled else { return false }
        return DuoFoldedCodexDrawerLayout.isActive(
            isPhone: isPhone,
            isCompactWidth: isCompactWidth,
            railEdge: railEdge,
            windowWidth: windowWidth
        )
    }

    /// Local top padding inside a page container padded by `containerTopPad` so the closed-state
    /// vertical rail aligns pixel-for-pixel with `DuoFoldedCodexRailOverlay` at the dynamic vertical bar top
    /// (`TabSwitchLayout.systemBarTop(...)`), staying clear of the Dynamic Island (including expanded Live
    /// Activities) and clock/battery ring.
    static func topOffset(
        windowWidth: CGFloat,
        containerTopPad: CGFloat,
        edge: HorizontalEdge? = nil,
        clearance: SideBarTopClearance? = nil,
        occlusionFrames: [CGRect] = [],
        pageHeight: CGFloat = 0,
        sideSafeInset: CGFloat = 0,
        rightToLeft: Bool = false
    ) -> CGFloat {
        let topMin = DuoFoldedCodexDrawerLayout.railTopClearance(
            windowWidth: windowWidth,
            edge: edge,
            clearance: clearance,
            occlusionFrames: occlusionFrames,
            pageHeight: pageHeight,
            sideSafeInset: sideSafeInset,
            rightToLeft: rightToLeft
        )
        guard containerTopPad.isFinite, containerTopPad >= 0 else { return topMin }
        return max(0, topMin - containerTopPad)
    }

    /// Top padding applied by `AssistantDrawerLayout` above `page`.
    /// When iPhone Duo's folded cover screen runs in compact floating vertical-rail mode (`foldedCompactRail == true`),
    /// no horizontal top bar sits over the page, so the page starts flush at `0` (letting scrolled chat bubbles pass
    /// cleanly to the physical top edge without a hard 24 pt clip band) while `duoFoldedCodexTopPad` receives `0` so
    /// `topOffset(windowWidth:containerTopPad:)` keeps the closed vertical rail aligned pixel-for-pixel with
    /// `DuoFoldedCodexRailOverlay` at `174 pt`. Classic non-compact mode, ordinary iPhones, and unfolded postures
    /// preserve `SplitTopPadState.pad(...)` unchanged.
    static func pageTopPad(
        sideBars: Bool,
        ownSafeTop: CGFloat,
        minimum: CGFloat = SplitTopPadState.minimum,
        foldedCompactRail: Bool
    ) -> CGFloat {
        guard !foldedCompactRail else { return 0 }
        return SplitTopPadState.pad(sideBars: sideBars, listSafeTop: 0, own: ownSafeTop, minimum: minimum)
    }
}

#if os(iOS)
/// The display link retains its target until the first tick returns false.
@MainActor private func nextComposerFrame() async {
    await withCheckedContinuation { continuation in
        _ = FrameTicker { _ in
            continuation.resume()
            return false
        }
    }
}

/// Leave the first chat frame free to draw the transcript. An early tap bypasses the
/// warm-up delay. Once mounted, the editor never leaves this slot on a scroll collapse.
struct CompactFloatingFooter: ViewModifier {
    let isCollapsed: () -> Bool
    let usesZeroHeight: () -> Bool
    @State private var mounted = false

    func body(content: Content) -> some View {
        let collapsed = isCollapsed()
        if !mounted && collapsed {
            Color.clear.frame(height: .zero)
                .allowsHitTesting(false)
                .accessibilityHidden(true)
                .task {
                    await nextComposerFrame()
                    if !Task.isCancelled { mounted = true }
                }
        } else {
            // Keep the natural measurement through width changes. Bottom alignment lets
            // the shell appear in place before the next tick updates scroll clearance.
            let zeroHeight = usesZeroHeight()
            content
                .fixedSize(horizontal: false, vertical: zeroHeight)
                .frame(height: zeroHeight ? 0 : nil, alignment: .bottom)
                .opacity(collapsed ? 0 : 1)
                .allowsHitTesting(!collapsed)
                .accessibilityHidden(collapsed)
                .onAppear { mounted = true }
        }
    }
}

/// Observe the request here so submitting and consuming it do not rebuild the composer.
struct CompactFloatingFocus: ViewModifier {
    let controller: CompactFloatingController?
    let focus: () -> Void

    func body(content: Content) -> some View {
        let request = controller?.pendingFocusRequest
        content.task(id: request) {
            guard let controller, let request, await controller.focusAfterExpansion(request) else { return }
            focus()
        }
    }
}

/// Observe the attach request here so submitting and consuming it do not rebuild the composer.
/// Keeps `pendingAttachRequest` alive across the expansion settle delay so `.task(id:)` never self-cancels.
struct CompactFloatingAttach: ViewModifier {
    let controller: CompactFloatingController?
    let open: () -> Void

    func body(content: Content) -> some View {
        let request = controller?.pendingAttachRequest
        content.task(id: request) {
            guard let controller, let request, await controller.attachAfterExpansion(request) else { return }
            open()
        }
    }
}

/// Snapshot of draft and attachment presence used to keep `CompactFloatingController` synchronized across
/// live edits and in-place conversation switches.
nonisolated struct CompactFloatingDraftPresence: Equatable, Sendable {
    var hasDraft: Bool
    var hasAttachments: Bool

    @MainActor static func read(for key: SessionKey, in model: AppModel) -> Self {
        let draftEmpty = model.draftState(key).isEmpty
        let held = model.composerAttachments(key)
        let hasAttachments = !held.images.isEmpty
            || !held.files.items.isEmpty
            || !held.videos.items.isEmpty
            || !(model.composerContexts[key]?.isEmpty ?? true)
            || !(model.composerComments[key]?.isEmpty ?? true)
        return Self(hasDraft: !draftEmpty, hasAttachments: hasAttachments)
    }
}

/// Per-chat coordinator for compact floating chrome; cheap, side-effect-free `init()` (P3).
@MainActor @Observable final class CompactFloatingController {
    // A drag updates the accumulator on every scroll sample. Only publish mode changes.
    @ObservationIgnored var state: CompactFloatingChromeState = .initial {
        didSet {
            guard oldValue.manuallyExpanded != state.manuallyExpanded else { return }
            if state.manuallyExpanded {
                if pendingFocusRequest == nil { reservesFooterSpace = true }
            } else {
                reservesFooterSpace = false
                pendingFocusRequest = nil
                pendingAttachRequest = nil
                pendingDictationRequest = nil
            }
        }
    }
    // A Compose tap only swaps the visible controls in its first frame. Reflow the
    // viewport with the keyboard request, or immediately for attach and dictation.
    private(set) var reservesFooterSpace = false
    var manuallyExpanded: Bool { reservesFooterSpace || pendingFocusRequest != nil }
    var hasDraft = false
    var hasAttachments = false
    var isDictating = false
    var isAttachPresented = false
    private(set) var pendingFocusRequest: UUID? {
        didSet {
            if pendingFocusRequest == nil && state.manuallyExpanded { reservesFooterSpace = true }
        }
    }
    var pendingAttachRequest: UUID?
    var pendingDictationRequest: DictationRequest?

    init() {}

    func expandAndFocus(now: Date = .now) {
        pendingFocusRequest = UUID()
        state.expandManually(now: now)
        pendingAttachRequest = nil
        pendingDictationRequest = nil
    }

    func expandAndAttach(now: Date = .now) {
        state.expandManually(now: now)
        pendingFocusRequest = nil
        pendingDictationRequest = nil
        pendingAttachRequest = UUID()
    }

    func expandAndDictate(now: Date = .now) {
        state.expandManually(now: now)
        pendingFocusRequest = nil
        pendingAttachRequest = nil
        pendingDictationRequest = DictationRequest()
    }

    /// SwiftUI can start a task before committing the shell. Wait for the next display
    /// tick before asking UIKit for the keyboard. FrameTicker stops on the first tick.
    func focusAfterExpansion(_ id: UUID) async -> Bool {
        guard pendingFocusRequest == id else { return false }
        await nextComposerFrame()
        return !Task.isCancelled && takeFocus(id)
    }

    /// Keep the attach request alive across the expansion settle delay so SwiftUI's `.task(id:)`
    /// does not cancel itself before opening Photos or Files; consume only after the wait succeeds.
    func attachAfterExpansion(
        _ id: UUID,
        wait: @MainActor () async -> Void = { try? await Task.sleep(for: .milliseconds(60)) }
    ) async -> Bool {
        guard pendingAttachRequest == id else { return false }
        await wait()
        return !Task.isCancelled && takeAttach(id)
    }

    func takeFocus(_ id: UUID) -> Bool {
        guard pendingFocusRequest == id else { return false }
        pendingFocusRequest = nil
        return true
    }

    func takeAttach(_ id: UUID) -> Bool {
        guard pendingAttachRequest == id else { return false }
        pendingAttachRequest = nil
        return true
    }

    func takeDictation(_ request: DictationRequest) -> Bool {
        guard pendingDictationRequest == request else { return false }
        pendingDictationRequest = nil
        return true
    }

    func resetForConversationSwitch(hasDraft: Bool = false, hasAttachments: Bool = false) {
        state.collapseImmediately()
        self.hasDraft = hasDraft
        self.hasAttachments = hasAttachments
        isDictating = false
        isAttachPresented = false
        pendingFocusRequest = nil
        pendingAttachRequest = nil
        pendingDictationRequest = nil
    }
}

// MARK: - Top-Left Minimalist Floating Capsule & Folded Duo Vertical Rail

extension EnvironmentValues {
    /// True inside `CompactFloatingFoldedRail` on folded iPhone Duo so shared compact-floating controls scale to
    /// 48 pt vertical rail targets (`Theme.Shell.systemBarItem`) without duplicating button or menu declarations.
    @Entry var compactFloatingVerticalRail = false
}

/// Hosts compact floating top controls in either:
/// - `CompactFloatingFoldedRail` on the vertical side rail (strictly iPhone Duo folded cover screen), or
/// - `CompactFloatingTopCapsule` in the top-leading corner (ordinary compact iPhone, unchanged).
struct CompactFloatingTopChrome<Primary: View, Actions: View>: View {
    @Environment(\.duoFoldedCodexEdge) private var duoFoldedCodexEdge
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    var leadingInset: CGFloat
    var hasPrimary: Bool = true
    @ViewBuilder var primary: () -> Primary
    @ViewBuilder var actions: () -> Actions

    var body: some View {
        if let edge = duoFoldedCodexEdge,
           CompactFloatingFoldedRailLayout.isActive(
               preferenceEnabled: true,
               isPhone: UIDevice.current.userInterfaceIdiom == .phone,
               isCompactWidth: horizontalSizeClass == .compact,
               railEdge: edge
           ) {
            CompactFloatingFoldedRail(edge: edge, hasPrimary: hasPrimary, primary: primary, actions: actions)
        } else {
            CompactFloatingTopCapsule {
                if hasPrimary { primary() }
                actions()
            }
            .padding(.leading, leadingInset)
            .padding(.top, AssistantTopBar.topInset)
        }
    }
}

/// Vertical Liquid Glass control rail rendered on iPhone Duo's folded cover screen under `CompactFloatingChrome`.
/// Aligned to `TabSwitchLayout.systemBarTop(windowWidth:)` and `TabSwitchLayout.sideColumn(inset:)` so the primary
/// menu button (`≡` / Back) and secondary action group (`...`, offline status, Session Info) sit directly beneath the
/// Dynamic Island + clock/battery ring and morph smoothly in place into `DuoFoldedCodexRailOverlay` via
/// `ShellRailDrawerFade`.
struct CompactFloatingFoldedRail<Primary: View, Actions: View>: View {
    @Environment(\.duoFoldedCodexTopPad) private var containerTopPad
    @Environment(\.sideBarTopClearance) private var sideBarTopClearance
    @Environment(\.layoutDirection) private var layoutDirection
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let edge: HorizontalEdge
    var hasPrimary: Bool = true
    @ViewBuilder var primary: () -> Primary
    @ViewBuilder var actions: () -> Actions

    var body: some View {
        GeometryReader { inside in
            GeometryReader { whole in
                let inset = max(0, whole.size.width - inside.size.width)
                let column = DuoFoldedCodexDrawerLayout.railColumnWidth(inset: inset)
                let outerPad = DuoFoldedCodexDrawerLayout.railOuterPadding(inset: inset)
                let effectiveHeight = whole.size.height + max(0, containerTopPad.isFinite ? containerTopPad : 0)
                let topOffset = CompactFloatingFoldedRailLayout.topOffset(
                    windowWidth: whole.size.width,
                    containerTopPad: containerTopPad,
                    edge: edge,
                    clearance: sideBarTopClearance,
                    occlusionFrames: whole.duoOcclusionFrames(offsetY: containerTopPad),
                    pageHeight: effectiveHeight,
                    sideSafeInset: inset,
                    rightToLeft: layoutDirection == .rightToLeft
                )
                VStack(spacing: Theme.Shell.systemBarBackGap) {
                    if hasPrimary {
                        railGroup { primary() }
                    }
                    railGroup { actions() }
                }
                .environment(\.compactFloatingVerticalRail, true)
                .dynamicTypeSize(Theme.Shell.switchTypeSize)
                .frame(width: column)
                .padding(.top, topOffset)
                .padding(.bottom, Theme.Shell.sideRailFoot)
                .padding(edge == .trailing ? .trailing : .leading, outerPad)
                .frame(
                    maxWidth: .infinity,
                    maxHeight: .infinity,
                    alignment: edge == .trailing ? .topTrailing : .topLeading
                )
                .animation(reduceMotion ? nil : Theme.Motion.layout, value: topOffset)
                .modifier(ShellRailDrawerFade())
            }
            .ignoresSafeArea(.container, edges: edge == .trailing ? .trailing : .leading)
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("compact-floating-folded-rail")
    }

    private func railGroup<GroupContent: View>(@ViewBuilder _ content: () -> GroupContent) -> some View {
        VStack(spacing: Theme.Shell.systemBarItemGap) {
            content()
        }
        .scaledFrame(minWidth: Theme.Shell.systemBarItem, minHeight: Theme.Shell.systemBarItem)
        .surface(interactive: true, in: .capsule)
        .overlay(Capsule().strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline))
    }
}

/// Compact top-left Liquid Glass capsule holding 2–4 circular icon controls.
/// Sized strictly to its intrinsic width so trailing empty space never intercepts touches or scrolling.
struct CompactFloatingTopCapsule<Content: View>: View {
    @ViewBuilder var content: () -> Content

    var body: some View {
        HStack(spacing: Theme.Space.sm) {
            content()
        }
        .padding(.horizontal, Theme.Space.sm)
        .padding(.vertical, Theme.Space.xs)
        .scaledFrame(minHeight: Theme.Size.tapTarget)
        .surface(interactive: false, in: .capsule)
        .overlay(Capsule().strokeBorder(Color.primary.opacity(0.10), lineWidth: Theme.Size.hairline))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("compact-floating-top-capsule")
    }
}

/// Minimalist circular icon label for `CompactFloatingTopCapsule` (no heavy inner disc so top-left and bottom-right
/// Liquid Glass capsules share one cohesive airy aesthetic). Scales to 48 pt inside `CompactFloatingFoldedRail`.
struct CompactFloatingTopIconLabel: View {
    @Environment(\.compactFloatingVerticalRail) private var verticalRail
    let symbol: String
    var tint: Color = .primary
    var font: Font = Theme.Font.secondaryMedium

    var body: some View {
        ChromeCircleLabel(symbol: symbol, tint: tint, style: .bare, metrics: verticalRail ? .compactFloatingRail() : .compactFloating(font: font))
    }
}

/// Minimalist two-stroke `HistoryMark` label for `CompactFloatingTopCapsule`, centered in the same
/// `Theme.Size.wellM` bare circular well as `CompactFloatingTopIconLabel` (inside the 44 pt capsule) with
/// vertical tap-target outset so its hit area stays >= 44 pt without overlapping sibling buttons or inflating
/// the capsule height. Expands to 48 pt inside `CompactFloatingFoldedRail`.
struct CompactFloatingHistoryMarkLabel: View {
    @Environment(\.compactFloatingVerticalRail) private var verticalRail

    var body: some View {
        if verticalRail {
            HistoryMark()
                .dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .scaledFrame(width: Theme.Shell.systemBarItem, height: Theme.Shell.systemBarItem)
                .contentShape(.circle)
        } else {
            HistoryMark()
                .dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .scaledFrame(width: Theme.Size.wellM, height: Theme.Size.wellM)
                .contentShape(.circle)
                .tapTargetOutset(.vertical)
        }
    }
}

/// Compact red attention dot tucked neatly inside the top-left sidebar button when Agents or Inbox need the user;
/// delegates to `SidebarWaitingBadge(style: .dot)`.
struct CompactFloatingWaitingDot: View {
    @Environment(\.compactFloatingVerticalRail) private var verticalRail

    var body: some View {
        SidebarWaitingBadge.dot()
            .padding(verticalRail ? Theme.Space.xs : Theme.Space.flush)
    }
}

/// Connection status & optional Session Info control for `CompactFloatingTopCapsule` and `CompactFloatingFoldedRail`.
/// Shows a caution offline icon (opening Connection Details) whenever `connection != .online`; when online and
/// `showsOverview` is true (Agent chats with `.overview` pinned), renders a plain `Theme.Icon.info` button opening
/// `SessionOverviewSheet`, matching `ChatView.infoTitleButton`.
struct CompactFloatingOfflineStatus: View {
    @Environment(AppModel.self) private var model
    let connection: ConnectionStatus.Phase
    var id: String = "compact-floating-connection"
    var showsOverview: Bool = false
    var overviewID: String = "chat-top-info"
    var onOverview: (() -> Void)? = nil
    let action: () -> Void

    var body: some View {
        let isOffline = CompactFloatingChromeState.showsOfflineConnectionButton(connection: connection)
        if isOffline || (showsOverview && onOverview != nil) {
            Button {
                Haptics.tap()
                if isOffline {
                    action()
                } else {
                    onOverview?()
                }
            } label: {
                CompactFloatingTopIconLabel(
                    symbol: isOffline ? Theme.Icon.offline : Theme.Icon.info,
                    tint: isOffline ? Theme.caution : .primary,
                    font: isOffline ? Theme.Font.captionStrong : Theme.Font.secondaryMedium
                )
            }
            .chromeCircleControl(
                label: isOffline
                    ? ConnectionLabel.text(connection, hubRestarting: model.hubUpdate?.restarting == true)
                    : String(localized: "Session Info"),
                id: isOffline ? id : overviewID
            )
        }
    }
}

// MARK: - Bottom-Right Minimalist Floating Action Capsule + Independent Scroll-to-Bottom Button

/// Compact bottom-right floating action capsule + optional working Stop button + independent circular ↓ button.
/// Placed in `.overlay(alignment: .bottomTrailing)` with intrinsic width so the leading side stays 100% pass-through.
struct CompactFloatingBottomCluster: View {
    let isWorking: Bool
    let canInterrupt: Bool
    let showTerminal: Bool
    let queuedCount: Int
    let showScrollToBottom: Bool
    let onStop: () -> Void
    let onAttach: () -> Void
    let onTerminal: () -> Void
    let onDictate: () -> Void
    let onExpand: () -> Void
    let onScrollToBottom: () -> Void

    var body: some View {
        HStack(alignment: .center, spacing: Theme.Space.s) {
            if isWorking && canInterrupt {
                Button(action: onStop) {
                    ChromeCircleLabel(
                        symbol: Theme.Icon.interrupt,
                        tint: Theme.danger,
                        style: .glass,
                        metrics: .compactFloatingAction(font: Theme.Font.captionStrong)
                    )
                }
                .chromeCircleControl(label: String(localized: "Stop [Compact Floating]"), id: "compact-floating-stop")
                .overlay(Circle().strokeBorder(Theme.danger.opacity(0.28), lineWidth: Theme.Size.hairline))
                .transition(.scale.combined(with: .opacity))
            }

            HStack(spacing: Theme.Space.xs) {
                capsuleButton(
                    symbol: Theme.Icon.add,
                    label: String(localized: "Attach [Compact Floating]"),
                    id: "compact-floating-attach",
                    action: onAttach
                )
                if showTerminal {
                    capsuleButton(
                        symbol: Theme.Icon.terminal,
                        label: String(localized: "Terminal"),
                        id: "compact-floating-terminal",
                        action: onTerminal
                    )
                }
                capsuleButton(
                    symbol: Theme.Icon.dictate,
                    label: String(localized: "Dictate [Compact Floating]"),
                    id: "compact-floating-dictate",
                    action: onDictate
                )
                composeButton
            }
            .padding(.horizontal, Theme.Space.sm)
            .padding(.vertical, Theme.Space.xs)
            .scaledFrame(minHeight: Theme.Size.tapTarget)
            .surface(interactive: false, in: .capsule)
            .overlay(Capsule().strokeBorder(Color.primary.opacity(0.10), lineWidth: Theme.Size.hairline))
            .accessibilityIdentifier("compact-floating-composer-capsule")

            if showScrollToBottom {
                Button(action: onScrollToBottom) {
                    ChromeCircleLabel(
                        symbol: Theme.Icon.down,
                        style: .glass,
                        metrics: .compactFloatingAction(font: Theme.Font.bodyStrong)
                    )
                }
                .chromeCircleControl(label: String(localized: "Jump to Latest"), id: "compact-floating-scroll-bottom")
                .overlay(Circle().strokeBorder(Color.primary.opacity(0.10), lineWidth: Theme.Size.hairline))
                .overlay { JumpArrowTouch(action: onScrollToBottom) }
                .transition(.scale.combined(with: .opacity))
            }
        }
        .animation(Theme.Motion.state, value: showScrollToBottom)
        .animation(Theme.Motion.state, value: isWorking && canInterrupt)
    }

    private func capsuleButton(symbol: String, label: String, id: String, action: @escaping () -> Void) -> some View {
        Button {
            Haptics.tap()
            action()
        } label: {
            ChromeCircleLabel(symbol: symbol, style: .bare, metrics: .compactBottom)
        }
        .chromeCircleControl(label: label, id: id)
    }

    private var composeButton: some View {
        Button(action: onExpand) {
            ZStack(alignment: .topTrailing) {
                ThemedIcon(Theme.Icon.conversation)
                    .font(Theme.Font.secondaryMedium)
                    .foregroundStyle(isWorking ? Theme.accent : Color.primary)
                    .dynamicTypeSize(...DynamicTypeSize.xxLarge)
                    .scaledFrame(width: Theme.Size.wellL, height: Theme.Size.wellL)
                    .background(isWorking ? Theme.accentTint : Color.clear, in: .circle)
                    .contentShape(.circle)
                if queuedCount > 0 {
                    Text("\(queuedCount)")
                        .font(Theme.Font.labelHeavy)
                        .foregroundStyle(Theme.onSolid)
                        .padding(.horizontal, Theme.Space.xs)
                        .scaledFrame(minWidth: Theme.Size.markM, minHeight: Theme.Size.markM)
                        .background(Theme.accent, in: .capsule)
                        .allowsHitTesting(false)
                }
            }
        }
        .buttonStyle(.plain)
        .accessibilityLabel(
            isWorking
                ? String(localized: "Interject or Message [Compact Floating]")
                : String(localized: "Write Message [Compact Floating]")
        )
        .accessibilityIdentifier("compact-floating-compose")
    }
}

/// Scoped background observer that keeps `CompactFloatingController` synchronized with draft & attachment presence
/// without subscribing outer `ChatView.body` to per-keystroke edits (P5).
struct CompactFloatingDraftObserver: View {
    private struct Snapshot: Equatable {
        var key: SessionKey
        var presence: CompactFloatingDraftPresence
    }

    @Environment(AppModel.self) private var model
    let key: SessionKey
    let controller: CompactFloatingController
    let onDraftOrAttachmentSettled: () -> Void

    var body: some View {
        let snapshot = Snapshot(key: key, presence: .read(for: key, in: model))
        Color.clear
            .onChange(of: snapshot, initial: true) { old, next in
                let sameKey = old.key == next.key
                let draftChanged = controller.hasDraft != next.presence.hasDraft
                let attachmentsChanged = controller.hasAttachments != next.presence.hasAttachments
                if draftChanged {
                    controller.hasDraft = next.presence.hasDraft
                }
                if attachmentsChanged {
                    controller.hasAttachments = next.presence.hasAttachments
                }
                if sameKey && ((draftChanged && !next.presence.hasDraft) || (attachmentsChanged && !next.presence.hasAttachments)) {
                    onDraftOrAttachmentSettled()
                }
            }
    }
}
#endif
