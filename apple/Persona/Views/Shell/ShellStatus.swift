import BeautifulUI
import SwiftUI

/// The hub's link in the shell (docs/apple/shell.md「Connection status and toasts」): Waiting for Network / Connecting… / Updating…, floating just under
/// the top bar like a toast, in the toast window (`ToastWindow`): it takes no touches and moves nothing (#413). It used
/// to take a row of room under the status bar through the window's safe area, and folding that row made SwiftUI lay
/// Agents' navigation stack out again: the list jumped some 210 pt for a few frames and, 2 times in 12, the navigation
/// bar folded the search field pulled out of it.
///
/// The app's toasts float the same way, under the link's pill while it shows (#1053).
@MainActor @Observable final class ShellNotices {
    enum Item: Equatable {
        case link(ConnectionStatus.Phase)
    }

    /// What shows; nil while the hub is reached.
    private(set) var shown: Item?
    /// How many times the link's state came and went (`probe.shell`: a toast must not bring it).
    private(set) var opened = 0
    private(set) var folded = 0
    /// How many views in front say the link in their own title (an agent's chat, Inbox, Machines: `titleSaysLink()`). While
    /// any does the pill stays away: it repeated Connecting… just under the chat's title.
    private(set) var titles = 0
    /// The link's state as the pill shows it: nil while the hub is reached or a title in front already says it.
    var pill: ConnectionStatus.Phase? {
        guard titles == 0, case .link(let phase)? = shown else { return nil }
        return phase
    }

    func titleShowsLink(_ on: Bool) {
        titles = max(0, titles + (on ? 1 : -1))
    }

    func linkChanged(_ phase: ConnectionStatus.Phase) {
        let want: Item? = phase == .online ? nil : .link(phase)
        guard want != shown else { return }
        if want == nil { folded += 1 } else if shown == nil { opened += 1 }
        #if DEBUG
        ShellTrace.shared.note("link \(want == nil ? "fine" : "shows")")
        #endif
        withAnimation(Theme.Motion.standard) { shown = want }
    }
}

/// The link's state in a capsule, floating in the toast window.
struct ShellLinkPill: View {
    let phase: ConnectionStatus.Phase
    var body: some View {
        ConnectionLabel(phase: phase, compact: true)
            .padding(.horizontal, Theme.Space.m)
            .scaledFrame(height: Theme.Size.icon)
            .modifier(ShellStatusSurface())
            .allowsHitTesting(false)
    }
}

/// The link pill's capsule: a material, or in the BeautifulUI style its raised capsule.
struct ShellStatusSurface: ViewModifier {
    func body(content: Content) -> some View {
        content.statusCapsuleSurface()
    }
}

/// The shell's hooks into its window: the toast window above it (`ToastWindow`), and whether a finger is on the screen
/// for the pager (`ShellPager.fingers`): a recognizer on the window that only watches (it never begins, delays or
/// cancels a touch).
struct ShellWindowHooks: UIViewRepresentable {
    let notices: ShellNotices
    let pager: ShellPager

    func makeUIView(context: Context) -> Host {
        let v = Host()
        v.isUserInteractionEnabled = false
        v.isAccessibilityElement = false
        v.notices = notices
        v.pager = pager
        return v
    }

    func updateUIView(_ v: Host, context: Context) {
        v.notices = notices
        v.pager = pager
    }

    static func dismantleUIView(_ v: Host, coordinator: ()) {
        v.toasts?.close()
    }

    final class Host: UIView {
        weak var notices: ShellNotices?
        weak var pager: ShellPager?
        private var watcher: Watcher?
        private(set) var toasts: ToastWindow?

        override func didMoveToWindow() {
            super.didMoveToWindow()
            if let watcher { watcher.view?.removeGestureRecognizer(watcher) }
            guard let window else { return }
            let w = Watcher()
            w.touching = { [weak self] down in self?.pager?.fingers(down: down) }
            window.addGestureRecognizer(w)
            watcher = w
            if toasts?.over !== window, let notices {
                toasts?.close()
                toasts = ToastWindow(over: window, notices: notices)
            }
        }
    }

    final class Watcher: UIGestureRecognizer, UIGestureRecognizerDelegate {
        /// A finger is down, as the touches come and go.
        var touching: (Bool) -> Void = { _ in }
        private var down = 0

        override init(target: Any? = nil, action: Selector? = nil) {
            super.init(target: target, action: action)
            cancelsTouchesInView = false
            delaysTouchesBegan = false
            delaysTouchesEnded = false
            delegate = self
        }

        func gestureRecognizer(_ g: UIGestureRecognizer, shouldRecognizeSimultaneouslyWith other: UIGestureRecognizer) -> Bool { true }

        override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent) {
            if down == 0 { touching(true) }
            down += touches.count
        }

        override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent) { lift(touches) }
        override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent) { lift(touches) }

        private func lift(_ touches: Set<UITouch>) {
            down = max(0, down - touches.count)
            guard down == 0 else { return }
            touching(false)
            state = .failed // back to .possible for the next touch; it never began
        }
    }
}
/// A window above the call's bar (`CallWindow`, iOS) whose content is placed for the pages' top bars, as the toasts'
/// is (just below them): while the bar shows, it gets the bar's room as the pages under it do, so a toast never lies
/// on a top bar the bar moved down (the dictation refusal's note lay on an Agent conversation's title).
@MainActor protocol TakesCallBarRoom: AnyObject {}

#if os(iOS)
/// Status-bar ownership, style resolution, visibility gating, and modal-dismiss recovery for `ToastWindow` and
/// `CallWindow`.
///
/// Key invariants:
/// 1. `ToastWindow` stays hidden (`isHidden == true`) whenever neither a toast nor a link pill is active so it does
///    not hijack UIKit status-bar ownership from the main shell window while idle.
/// 2. While `ToastWindow` (or `CallWindow` in bar mode) is visible, `.default` status-bar style is resolved explicitly
///    against the active decider's / shell window's live `traitCollection.userInterfaceStyle` (`.light` -> `.darkContent`,
///    `.dark` -> `.lightContent`), preventing stale secondary-window traits from drawing white status-bar ink on a
///    light background.
/// 3. Modal traversal ignores controllers that are dismissing or detached from their window (`viewIfLoaded?.window == nil`)
///    so a closing full-screen viewer cannot leave `prefersStatusBarHidden` stuck at `true`.
@MainActor enum ToastWindowStatusBar {
    /// Staggered post-dismiss recovery schedule covering immediate detach, fast dismiss, and zoom-transition settle.
    nonisolated static let dismissRecoveryDelays: [TimeInterval] = [0.0, 0.08, 0.25, 0.55]

    nonisolated static func shouldShowWindow(hasToast: Bool, hasLinkPill: Bool) -> Bool {
        hasToast || hasLinkPill
    }

    /// Resolves `.default` to explicit `.darkContent` / `.lightContent` using the shell/decider's interface style so a
    /// secondary overlay window never renders white-on-white status-bar ink after appearance or fold/unfold transitions.
    nonisolated static func resolvedStyle(
        preferred: UIStatusBarStyle,
        interfaceStyle: UIUserInterfaceStyle
    ) -> UIStatusBarStyle {
        guard preferred == .default else { return preferred }
        switch interfaceStyle {
        case .dark: return .lightContent
        case .light: return .darkContent
        case .unspecified: return .default
        @unknown default: return .default
        }
    }

    /// The active controller deciding status-bar appearance inside `shell`, skipping modals that are dismissing or
    /// detached from any live window.
    static func activeDecider(in shell: UIWindow?) -> UIViewController? {
        var decider = shell?.rootViewController
        var next = decider?.presentedViewController
        while let p = next, !p.isBeingDismissed {
            if let loadedView = p.viewIfLoaded, loadedView.window == nil { break }
            if p.modalPresentationStyle == .fullScreen || p.modalPresentationCapturesStatusBarAppearance {
                decider = p
            }
            next = p.presentedViewController
        }
        return decider
    }

    static func shouldHideStatusBar(in shell: UIWindow?) -> Bool {
        var vc = activeDecider(in: shell)
        while let child = vc?.childForStatusBarHidden, !child.isBeingDismissed {
            if let loadedView = child.viewIfLoaded, loadedView.window == nil { break }
            vc = child
        }
        return vc?.prefersStatusBarHidden ?? false
    }

    /// Resolves the live interface style for status-bar ink, checking explicit `overrideUserInterfaceStyle` on the
    /// active decider and shell window before falling back to `traitCollection.userInterfaceStyle` (which UIKit updates
    /// asynchronously on the next layout pass after an override change).
    static func effectiveInterfaceStyle(
        decider: UIViewController?,
        shell: UIWindow?
    ) -> UIUserInterfaceStyle {
        if let style = decider?.overrideUserInterfaceStyle, style != .unspecified { return style }
        if let style = shell?.overrideUserInterfaceStyle, style != .unspecified { return style }
        if let style = decider?.traitCollection.userInterfaceStyle, style != .unspecified { return style }
        return shell?.traitCollection.userInterfaceStyle ?? .unspecified
    }

    static func resolvedStatusBarStyle(in shell: UIWindow?) -> UIStatusBarStyle {
        var vc = activeDecider(in: shell)
        while let child = vc?.childForStatusBarStyle, !child.isBeingDismissed {
            if let loadedView = child.viewIfLoaded, loadedView.window == nil { break }
            vc = child
        }
        let preferred = vc?.preferredStatusBarStyle ?? .default
        let effectiveStyle = effectiveInterfaceStyle(decider: vc, shell: shell)
        return resolvedStyle(preferred: preferred, interfaceStyle: effectiveStyle)
    }
}
#endif

/// The shell's toasts (`AppModel.toast`) over everything in its scene, the drawer, the pages and a sheet over them, in a
/// window of their own above the shell's: it takes no touches, so what is under a toast takes the tap (a toast over the
/// top bar's switch took the tap meant for it, 2026-11-02), and it moves nothing (opening the status row for a toast
/// pushed the pages and the drawer down and back, #1053). Under the link's pill while that shows; the keyboard is at
/// the bottom, out of its way. Regular-width tabs have one too, without the pill (`ToastWindowHook`).
///
/// The window stays hidden (`isHidden == true`) when neither a toast nor a link pill is shown so UIKit leaves status-bar
/// appearance control with the main shell window while idle, and keeps `overrideUserInterfaceStyle` synchronized with the
/// shell window across appearance, scene-activation, and Duo fold/unfold transitions.
@MainActor final class ToastWindow {
    private(set) weak var over: UIWindow?
    private let model: AppModel
    private weak var notices: ShellNotices?
    private let hideDelay: Duration
    private var window: PassThrough?
    private var traitRegistration: UITraitChangeRegistration?
    private var observers: [NSObjectProtocol] = []
    private var hideTask: Task<Void, Never>?
    private var closed = false

    /// Whether the underlying overlay window is currently hidden (used by unit tests).
    var isWindowHidden: Bool { window?.isHidden ?? true }
    /// Exposed internally for unit tests verifying style and status-bar synchronization.
    var overlayWindow: UIWindow? { window }

    /// `notices`: the hub's link to float above the toast (the shell's); nil for none.
    init(over shell: UIWindow, notices: ShellNotices?, model: AppModel = .shared,
         hideDelay: Duration = .seconds(Theme.Motion.concealTime + 0.15)) {
        self.over = shell
        self.notices = notices
        self.model = model
        self.hideDelay = hideDelay
        guard let scene = shell.windowScene else { return }
        let w = PassThrough(windowScene: scene)
        let hit = w.touchable
        w.windowLevel = .normal + 1
        w.backgroundColor = .clear
        w.overrideUserInterfaceStyle = shell.overrideUserInterfaceStyle
        let host = ToastWindowHost(rootView: ToastWindowRoot(model: model, notices: notices, over: { [weak shell] in shell }) { hit.rect = $0 })
        host.view.backgroundColor = .clear
        host.shell = shell
        w.rootViewController = host
        w.isHidden = true
        window = w
        traitRegistration = shell.registerForTraitChanges([UITraitUserInterfaceStyle.self]) { [weak self] (_: UIWindow, _) in
            self?.syncAppearance()
        }
        let center = NotificationCenter.default
        observers.append(center.addObserver(forName: UIApplication.didBecomeActiveNotification, object: nil, queue: .main) { @Sendable [weak self] _ in
            MainActor.assumeIsolated { self?.syncAppearance() }
        })
        observers.append(center.addObserver(forName: UIScene.didActivateNotification, object: scene, queue: .main) { @Sendable [weak self] _ in
            MainActor.assumeIsolated { self?.syncAppearance() }
        })
        observeContent()
    }

    private var hasActiveContent: Bool {
        #if os(iOS)
        ToastWindowStatusBar.shouldShowWindow(hasToast: model.toast != nil, hasLinkPill: notices?.pill != nil)
        #else
        model.toast != nil || notices?.pill != nil
        #endif
    }

    /// Observes `model.toast` and `notices?.pill` directly through Swift Observation so visibility toggles reliably
    /// even while `window.isHidden == true` (when SwiftUI pauses view updates inside the hidden overlay window) and
    /// without subscribing `ShellView` or `RootView` to toast updates (P5).
    private func observeContent() {
        guard !closed else { return }
        let active = withObservationTracking {
            self.hasActiveContent
        } onChange: { [weak self] in
            Task { @MainActor [weak self] in
                self?.observeContent()
            }
        }
        updateVisibility(active: active)
    }

    private func updateVisibility(active: Bool) {
        guard !closed, let w = window else { return }
        if active {
            hideTask?.cancel()
            hideTask = nil
            syncAppearance()
            if w.isHidden { w.isHidden = false }
            #if os(iOS)
            w.rootViewController?.setNeedsStatusBarAppearanceUpdate()
            #endif
        } else {
            guard !w.isHidden else { return }
            hideTask?.cancel()
            if hideDelay <= .zero || UIAccessibility.isReduceMotionEnabled {
                hideNow()
            } else {
                hideTask = ToastWindowHideDelay.schedule(after: hideDelay) { [weak self] in
                    guard let self, !self.closed, !self.hasActiveContent else { return }
                    self.hideNow()
                }
            }
        }
    }

    private func hideNow() {
        guard let w = window else { return }
        w.touchable.rect = .null
        w.isHidden = true
        #if os(iOS)
        if let shell = over {
            ToastWindowHook.refreshStatusBar(for: shell)
        }
        #endif
    }

    /// Synchronizes `overrideUserInterfaceStyle` from the shell window and requests a status-bar appearance update.
    func syncAppearance() {
        guard !closed, let shell = over, let w = window else { return }
        if w.overrideUserInterfaceStyle != shell.overrideUserInterfaceStyle {
            w.overrideUserInterfaceStyle = shell.overrideUserInterfaceStyle
        }
        #if os(iOS)
        if !w.isHidden {
            w.rootViewController?.setNeedsStatusBarAppearanceUpdate()
        }
        shell.rootViewController?.setNeedsStatusBarAppearanceUpdate()
        #endif
    }

    func close() {
        closed = true
        hideTask?.cancel()
        hideTask = nil
        if let reg = traitRegistration, let shell = over {
            shell.unregisterForTraitChanges(reg)
        }
        traitRegistration = nil
        let center = NotificationCenter.default
        for observer in observers { center.removeObserver(observer) }
        observers = []
        window?.touchable.rect = .null
        window?.isHidden = true
        window = nil
    }

    /// Where a touch is taken: the toast's buttons (Undo, and View beside it), a little around them; nowhere when it has
    /// none.
    final class Touchable {
        var rect = CGRect.null
    }

    /// Takes no touch but on the toast's button: every other one goes to the windows below.
    private final class PassThrough: UIWindow, TakesCallBarRoom {
        let touchable = Touchable()

        override func hitTest(_ point: CGPoint, with event: UIEvent?) -> UIView? {
            guard !touchable.rect.isNull, touchable.rect.insetBy(dx: -Theme.Space.s, dy: -Theme.Space.s).contains(point) else { return nil }
            return super.hitTest(point, with: event)
        }
    }
}

/// Defers hiding `ToastWindow` past the conceal fade-out animation so removing a toast never snaps abruptly.
private enum ToastWindowHideDelay {
    @MainActor static func schedule(
        after delay: Duration,
        action: @escaping @MainActor () -> Void
    ) -> Task<Void, Never> {
        Task { @MainActor in
            try? await Task.sleep(for: delay)
            guard !Task.isCancelled else { return }
            action()
        }
    }
}

/// The toast window's controller. Its window is above the shell's when visible, so it decides the status bar: it decides
/// as UIKit would in the shell's window alone, from the root, the active presented controllers that are full screen or
/// capture the status bar (skipping dismissing or detached modals), and their `childForStatusBarHidden` / `Style`,
/// resolving `.default` against the shell/decider's live interface style so light mode never draws white status-bar text.
private final class ToastWindowHost: UIHostingController<ToastWindowRoot> {
    weak var shell: UIWindow?

    #if os(iOS)
    override var prefersStatusBarHidden: Bool {
        ToastWindowStatusBar.shouldHideStatusBar(in: shell)
    }

    override var preferredStatusBarStyle: UIStatusBarStyle {
        ToastWindowStatusBar.resolvedStatusBarStyle(in: shell)
    }
    #endif
}

/// A toast window (`ToastWindow`, no link pill) over the regular-width tabs (iPad and iPhone
/// Duo open; `RootView`). In `RootView`'s overlay their toasts were drawn under every cover and sheet: Saved to Photos
/// from the image viewer and the share card never showed (#1492).
struct ToastWindowHook: UIViewRepresentable {
    #if os(iOS)
    static func refreshStatusBar(for shell: UIWindow) {
        if let decider = ToastWindowStatusBar.activeDecider(in: shell), decider !== shell.rootViewController {
            decider.setNeedsStatusBarAppearanceUpdate()
        }
        shell.rootViewController?.setNeedsStatusBarAppearanceUpdate()
        for window in shell.windowScene?.windows ?? [] {
            if let host = window.rootViewController as? ToastWindowHost, host.shell === shell {
                if window.overrideUserInterfaceStyle != shell.overrideUserInterfaceStyle {
                    window.overrideUserInterfaceStyle = shell.overrideUserInterfaceStyle
                }
                if !window.isHidden {
                    host.setNeedsStatusBarAppearanceUpdate()
                }
            }
        }
    }

    /// Refreshes status-bar appearance on all visible normal-level windows in active scenes.
    static func refreshStatusBarInActiveScenes() {
        for case let scene as UIWindowScene in UIApplication.shared.connectedScenes {
            for window in scene.windows where !window.isHidden && window.windowLevel == .normal {
                refreshStatusBar(for: window)
            }
        }
    }

    /// Runs staggered status-bar refreshes across modal dismissal animations (e.g. closing `ImageViewer` with hidden
    /// chrome) so UIKit reliably restores visibility even if dismissal finishes after `didMoveToWindow()` fires.
    static func scheduleStatusBarRecovery(
        for shell: UIWindow,
        delays: [TimeInterval] = ToastWindowStatusBar.dismissRecoveryDelays,
        onAttempt: (() -> Void)? = nil
    ) {
        func step(_ index: Int) {
            guard delays.indices.contains(index) else { return }
            let delay = max(0, delays[index])
            let run: @MainActor () -> Void = { [weak shell] in
                guard let shell else { return }
                refreshStatusBar(for: shell)
                onAttempt?()
                // Stop early only once UIKit has completely detached the presented modal and status bar is visible.
                let settled = shell.rootViewController?.presentedViewController == nil
                    && !ToastWindowStatusBar.shouldHideStatusBar(in: shell)
                if !settled {
                    step(index + 1)
                }
            }
            if delay == 0 {
                DispatchQueue.main.async { MainActor.assumeIsolated { run() } }
            } else {
                DispatchQueue.main.asyncAfter(deadline: .now() + delay) { MainActor.assumeIsolated { run() } }
            }
        }
        step(0)
    }
    #endif

    func makeUIView(context: Context) -> Host {
        let v = Host()
        v.isUserInteractionEnabled = false
        v.isAccessibilityElement = false
        return v
    }

    func updateUIView(_ v: Host, context: Context) {}

    static func dismantleUIView(_ v: Host, coordinator: ()) {
        v.toasts?.close()
    }

    final class Host: UIView {
        private(set) var toasts: ToastWindow?

        override func didMoveToWindow() {
            super.didMoveToWindow()
            // Out of its window while a full-screen cover is up: the toast window stays, it is there for that.
            guard let window, toasts?.over !== window else { return }
            toasts?.close()
            toasts = ToastWindow(over: window, notices: nil)
        }
    }
}

/// Top clearance calculation for the floating toast window (`ToastWindowRoot`, #22225).
enum ToastWindowLayout {
    /// When system bars run horizontally across the top, reserve `ShellNavigationClearance` so toasts sit below top
    /// navigation buttons; when bars run down the side (iPhone Duo outer display / open landscape), the top edge has
    /// no horizontal bar to clear, so use `Theme.Space.s`.
    static func topPadding(size: DynamicTypeSize, verticalBars: Bool) -> CGFloat {
        verticalBars ? Theme.Space.s : ShellNavigationClearance.needed(at: size)
    }
}

/// The toast window's content: the hub's link (when it is not reached) and the app's toast just below the top bars, in
/// the app's text size and look. Right under the status bar it lay on the switch (Assistant / Agents unreadable while it
/// showed) and on the drawer's title and search. Where a page in front asks (the Inbox list, `ToastDock`), the toast sits
/// at the bottom of its column instead, above its search field; the link's pill stays at the top.
private struct ToastWindowRoot: View {
    @Environment(\.dynamicTypeSize) private var systemTypeSize
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let model: AppModel
    let notices: ShellNotices?
    /// The window it lies over (`ToastWindow.over`), where a page may ask for the toast at its bottom.
    let over: () -> UIWindow?
    let onActionFrame: (CGRect) -> Void
    /// The part of the window the toast may use (its safe area), in the window's coordinates.
    @State private var area = CGRect.zero
    @State private var place = ToastPlace()
    /// Edge where iOS presents bars vertically (iPhone Duo); nil when horizontal across the top.
    @State private var barEdge: HorizontalEdge?

    private struct Placing: Equatable {
        var toast: UUID?
        var dock: ToastDock.Spot?
    }

    var body: some View {
        let size = Theme.interfaceTypeSize(model.textSize.applied(to: systemTypeSize))
        let toast = model.toast?.id
        let dock = over().flatMap { ToastDock.shared.spot(over: $0) }?.fitted(in: area)
        let spot = place.place(toast, dock: dock)
        // A new toast starts at its own dock. Only a visible toast follows a moving dock.
        let followsDock = !reduceMotion && toast != nil && toast == place.toast
        VStack(spacing: Theme.Space.s) {
            if let phase = notices?.pill {
                ShellLinkPill(phase: phase)
                    .accessibilityIdentifier("shell-connection")
                    .transition(.opacity.combined(with: .scale(scale: 0.92)))
            }
            if spot != nil { Spacer(minLength: Theme.Space.flush) }
            // One overlay wherever it sits, so its timer and VoiceOver's hold go on as it moves.
            ToastOverlay(tapToDismiss: false, edge: spot == nil ? .top : .bottom, onActionFrame: onActionFrame)
                .padding(.leading, spot.map { $0.minX - area.minX } ?? Theme.Space.flush)
                .padding(.trailing, spot.map { area.maxX - $0.maxX } ?? Theme.Space.flush)
                .padding(.bottom, spot.map { area.maxY - $0.bottom + Theme.Space.s } ?? Theme.Space.flush)
        }
            .animation(Theme.Motion.standard, value: notices?.pill)
            .animation(followsDock ? Theme.Motion.state : nil, value: spot)
            .padding(.top, ToastWindowLayout.topPadding(size: size, verticalBars: barEdge != nil))
            .readsVerticalBarEdge($barEdge)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
            // Its own window's space: the root fills the toast window, which no page's scroll or slide moves (only a turn,
            // the keyboard or the call bar's room), and it sets the toast's paddings, never its own frame.
            .onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { area = $0 } // perf-ok: the toast window's own root
            .onChange(of: Placing(toast: toast, dock: dock)) { _, now in place.update(now.toast, dock: now.dock) }
            .environment(model)
            .dynamicTypeSize(size)
            .buiTheme(.persona())
            .tint(Theme.accent)
    }
}

/// A view in a title that says the hub's link itself (`ConnectionLabel`): while it is on screen in front, the shell's
/// floating pill does not say it too. Outside the shell (iPad, Vision Pro) nothing.
private struct TitleSaysLink: ViewModifier {
    @Environment(\.shell) private var shell

    func body(content: Content) -> some View {
        content.onTabVisibility(appear: { shell?.notices.titleShowsLink(true) },
                                disappear: { shell?.notices.titleShowsLink(false) })
    }
}

extension View {
    /// This title says Waiting for Network / Connecting… / Updating… itself: the shell's pill keeps out of its way (`ShellNotices.pill`).
    func titleSaysLink() -> some View { modifier(TitleSaysLink()) }
}
