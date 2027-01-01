#if os(iOS)
import QuartzCore
import SwiftUI
import UIKit

/// Manages the iOS Show Touches screen-recording overlay (Settings › About › Developing Persona).
///
/// Design invariants:
/// - Off by default: zero overlay windows, zero gesture watchers, zero observers, zero display links.
/// - Non-intercepting: overlay windows set `isUserInteractionEnabled = false`, return `nil` from `hitTest`,
///   never become key, and hide themselves from VoiceOver. Window watchers never recognize, prevent, delay, or cancel.
/// - Zero idle overhead when on: each scene's overlay window stays hidden and its `CADisplayLink` is invalidated
///   as soon as all touches and fade-out trails finish.
@MainActor
final class TouchOverlayController {
    static let shared = TouchOverlayController()

    private(set) var isEnabled = false
    private let defaults: UserDefaults
    private let config: TouchOverlayConfig
    private var scenes: [ObjectIdentifier: SceneHost] = [:]
    private var watched: [ObjectIdentifier: WatchedWindow] = [:]
    private var observers: [NSObjectProtocol] = []

    /// Weak link to a watched window and its passive recognizer so closed windows are never retained.
    private struct WatchedWindow {
        weak var window: UIWindow?
        weak var watcher: TouchOverlayWatcher?
    }

    init(defaults: UserDefaults = .standard, config: TouchOverlayConfig = TouchOverlayConfig()) {
        self.defaults = defaults
        self.config = config
    }

    /// Reads the persisted switch once after launch and activates only when enabled.
    func syncFromDefaults() {
        setEnabled(TouchOverlayPrefs.isEnabled(defaults: defaults))
    }

    /// Turns the touch overlay on or off immediately, tearing down all resources when off.
    func setEnabled(_ enabled: Bool) {
        guard enabled != isEnabled else { return }
        isEnabled = enabled
        if enabled {
            start()
        } else {
            stop()
        }
    }

    // MARK: Inspection (unit tests)

    var watchedWindowCount: Int {
        watched.values.reduce(into: 0) { count, entry in
            if entry.window != nil, entry.watcher != nil { count += 1 }
        }
    }

    var activeOverlayWindowCount: Int {
        scenes.values.reduce(into: 0) { count, host in
            if host.overlayWindow != nil { count += 1 }
        }
    }

    var isAnimating: Bool {
        scenes.values.contains { $0.isAnimating }
    }

    func isWatcherAttached(to window: UIWindow) -> Bool {
        window.gestureRecognizers?.contains { $0 is TouchOverlayWatcher } ?? false
    }

    // MARK: Lifecycle

    private func start() {
        for scene in UIApplication.shared.connectedScenes {
            if let windowScene = scene as? UIWindowScene {
                attach(to: windowScene)
            }
        }
        let center = NotificationCenter.default
        for name in [UIWindow.didBecomeVisibleNotification, UIWindow.didBecomeKeyNotification] {
            observers.append(center.addObserver(forName: name, object: nil, queue: .main) { @Sendable [weak self] note in
                let window = note.object as? UIWindow
                MainActor.assumeIsolated {
                    if let window { self?.watch(window) }
                }
            })
        }
        observers.append(center.addObserver(forName: UIWindow.didBecomeHiddenNotification, object: nil, queue: .main) { @Sendable [weak self] note in
            let window = note.object as? UIWindow
            MainActor.assumeIsolated {
                if let window { self?.unwatch(window) }
            }
        })
        observers.append(center.addObserver(forName: UIScene.didActivateNotification, object: nil, queue: .main) { @Sendable [weak self] note in
            let scene = note.object as? UIWindowScene
            MainActor.assumeIsolated {
                if let scene { self?.attach(to: scene) }
            }
        })
        observers.append(center.addObserver(forName: UIScene.didDisconnectNotification, object: nil, queue: .main) { @Sendable [weak self] note in
            let scene = note.object as? UIWindowScene
            MainActor.assumeIsolated {
                if let scene { self?.tearDown(scene: scene) }
            }
        })
        for name in [UIApplication.willResignActiveNotification, UIApplication.didEnterBackgroundNotification] {
            observers.append(center.addObserver(forName: name, object: nil, queue: .main) { @Sendable [weak self] _ in
                MainActor.assumeIsolated { self?.clearAllTouches() }
            })
        }
    }

    private func stop() {
        let center = NotificationCenter.default
        for observer in observers {
            center.removeObserver(observer)
        }
        observers.removeAll()

        for entry in watched.values {
            if let window = entry.window, let watcher = entry.watcher {
                window.removeGestureRecognizer(watcher)
            }
        }
        watched.removeAll()

        for host in scenes.values {
            host.tearDown()
        }
        scenes.removeAll()
    }

    private func attach(to scene: UIWindowScene) {
        guard isEnabled else { return }
        for window in scene.windows {
            watch(window)
        }
    }

    private func tearDown(scene: UIWindowScene) {
        let key = ObjectIdentifier(scene)
        scenes.removeValue(forKey: key)?.tearDown()
        pruneDeadWatchedWindows()
    }

    /// Attaches a passive watcher to `window` if eligible. Skips our own overlay windows and duplicate attachments.
    func watch(_ window: UIWindow) {
        guard isEnabled, !(window is TouchOverlayWindow), !window.isHidden else { return }
        pruneDeadWatchedWindows()
        let key = ObjectIdentifier(window)
        if let existing = watched[key], existing.window === window, existing.watcher?.view === window {
            return
        }
        let watcher = TouchOverlayWatcher(controller: self)
        window.addGestureRecognizer(watcher)
        watched[key] = WatchedWindow(window: window, watcher: watcher)
    }

    /// Detaches the watcher from `window` and fades out any touches that originated in it.
    func unwatch(_ window: UIWindow) {
        let key = ObjectIdentifier(window)
        if let entry = watched.removeValue(forKey: key), let watcher = entry.watcher {
            window.removeGestureRecognizer(watcher)
        }
        if let scene = window.windowScene, let host = scenes[ObjectIdentifier(scene)] {
            host.cancelWindow(TouchOverlayWindowID(window), now: CACurrentMediaTime())
        }
    }

    /// Clears all active touches and hides overlay windows while keeping watchers attached.
    func clearAllTouches() {
        for host in scenes.values {
            host.clearTouches()
        }
    }

    // MARK: Touch Dispatch

    fileprivate func touchBegan(id: TouchOverlayID, touch: UITouch, in window: UIWindow) {
        guard isEnabled, let host = host(for: window) else { return }
        let point = host.convert(touch: touch, in: window)
        host.begin(id: id, windowID: TouchOverlayWindowID(window), at: point, now: CACurrentMediaTime())
    }

    fileprivate func touchMoved(id: TouchOverlayID, touch: UITouch, in window: UIWindow) {
        guard isEnabled, let host = host(for: window) else { return }
        let point = host.convert(touch: touch, in: window)
        host.move(id: id, windowID: TouchOverlayWindowID(window), at: point, now: CACurrentMediaTime())
    }

    fileprivate func touchEnded(id: TouchOverlayID, touch: UITouch, in window: UIWindow) {
        guard isEnabled, let scene = window.windowScene, let host = scenes[ObjectIdentifier(scene)] else { return }
        let point = host.convert(touch: touch, in: window)
        host.end(id: id, at: point, now: CACurrentMediaTime())
    }

    fileprivate func touchCancelled(id: TouchOverlayID, in window: UIWindow) {
        guard isEnabled, let scene = window.windowScene, let host = scenes[ObjectIdentifier(scene)] else { return }
        host.cancel(id: id, now: CACurrentMediaTime())
    }

    private func host(for window: UIWindow) -> SceneHost? {
        guard let scene = window.windowScene else { return nil }
        let key = ObjectIdentifier(scene)
        if let existing = scenes[key] {
            existing.syncReferenceWindow(window)
            return existing
        }
        let created = SceneHost(scene: scene, referenceWindow: window, config: config) { [weak self] in
            self?.liveTouchState(in: scene) ?? (live: [], ended: [])
        }
        scenes[key] = created
        return created
    }

    private func liveTouchState(in scene: UIWindowScene) -> (live: Set<TouchOverlayID>, ended: Set<TouchOverlayID>) {
        var live: Set<TouchOverlayID> = []
        var ended: Set<TouchOverlayID> = []
        for entry in watched.values {
            guard let window = entry.window, window.windowScene === scene, let watcher = entry.watcher else { continue }
            let state = watcher.reconcileLiveTouches()
            live.formUnion(state.live)
            ended.formUnion(state.ended)
        }
        return (live, ended)
    }

    /// Converts a point from `sourceWindow` into `overlayWindow` through window-base coordinates
    /// so touches in secondary windows (alerts, popovers, sheets) with distinct frames or transforms stay aligned.
    static func convertPoint(_ point: CGPoint, from sourceWindow: UIWindow, to overlayWindow: UIWindow) -> CGPoint {
        if sourceWindow === overlayWindow { return point }
        let basePoint = sourceWindow.convert(point, to: nil as UIWindow?)
        return overlayWindow.convert(basePoint, from: nil as UIWindow?)
    }

    private func pruneDeadWatchedWindows() {
        watched = watched.filter { $0.value.window != nil && $0.value.watcher != nil }
    }
}

// MARK: - Per-Scene Overlay Host

@MainActor
private final class SceneHost {
    private weak var scene: UIWindowScene?
    private weak var referenceWindow: UIWindow?
    private var engine: TouchOverlayEngine
    private let liveTouchProvider: @MainActor () -> (live: Set<TouchOverlayID>, ended: Set<TouchOverlayID>)
    private(set) var overlayWindow: TouchOverlayWindow?
    private var displayLink: CADisplayLink?

    var isAnimating: Bool { displayLink != nil }

    init(
        scene: UIWindowScene,
        referenceWindow: UIWindow,
        config: TouchOverlayConfig,
        liveTouchProvider: @escaping @MainActor () -> (live: Set<TouchOverlayID>, ended: Set<TouchOverlayID>)
    ) {
        self.scene = scene
        self.referenceWindow = referenceWindow
        self.engine = TouchOverlayEngine(config: config)
        self.liveTouchProvider = liveTouchProvider
    }

    func syncReferenceWindow(_ window: UIWindow) {
        if window.windowLevel == .normal {
            referenceWindow = window
        } else if referenceWindow == nil || referenceWindow?.isHidden == true {
            referenceWindow = scene?.windows.first { !($0 is TouchOverlayWindow) && !$0.isHidden && $0.windowLevel == .normal } ?? window
        }
        overlayWindow?.syncAppearance(from: referenceWindow)
    }

    func convert(touch: UITouch, in sourceWindow: UIWindow) -> CGPoint {
        let local = touch.location(in: sourceWindow)
        guard let overlayWindow = ensureOverlayWindow() else { return local }
        return TouchOverlayController.convertPoint(local, from: sourceWindow, to: overlayWindow)
    }

    func begin(id: TouchOverlayID, windowID: TouchOverlayWindowID, at point: CGPoint, now: TimeInterval) {
        guard ensureOverlayWindow() != nil else { return }
        engine.begin(id: id, windowID: windowID, at: point, now: now)
        presentAndRender(now: now)
    }

    func move(id: TouchOverlayID, windowID: TouchOverlayWindowID, at point: CGPoint, now: TimeInterval) {
        guard ensureOverlayWindow() != nil else { return }
        if engine.tracks[id] == nil {
            engine.begin(id: id, windowID: windowID, at: point, now: now)
        } else {
            engine.move(id: id, at: point, now: now)
        }
        presentAndRender(now: now)
    }

    func end(id: TouchOverlayID, at point: CGPoint, now: TimeInterval) {
        engine.end(id: id, at: point, now: now)
        presentAndRender(now: now)
    }

    func cancel(id: TouchOverlayID, now: TimeInterval) {
        engine.cancel(id: id, now: now)
        presentAndRender(now: now)
    }

    func cancelWindow(_ windowID: TouchOverlayWindowID, now: TimeInterval) {
        engine.cancelWindow(windowID, now: now)
        if !engine.isIdle {
            presentAndRender(now: now)
        }
    }

    func clearTouches() {
        engine.removeAll()
        stopDisplayLink()
        overlayWindow?.canvasView.clearAll()
        overlayWindow?.isHidden = true
    }

    func tearDown() {
        clearTouches()
        overlayWindow?.rootViewController = nil
        overlayWindow = nil
    }

    private func ensureOverlayWindow() -> TouchOverlayWindow? {
        if let overlayWindow {
            overlayWindow.syncAppearance(from: referenceWindow)
            return overlayWindow
        }
        guard let scene else { return nil }
        let created = TouchOverlayWindow(windowScene: scene) { [weak self] in
            self?.referenceWindow
        } onBoundsSizeChanged: { [weak self] in
            self?.handleBoundsSizeChanged()
        }
        created.syncAppearance(from: referenceWindow)
        overlayWindow = created
        return created
    }

    private func handleBoundsSizeChanged() {
        let now = CACurrentMediaTime()
        engine.clearTrails(now: now)
        if engine.isIdle {
            stopDisplayLink()
            overlayWindow?.canvasView.clearAll()
            overlayWindow?.isHidden = true
        } else {
            renderFrame(now: now)
        }
    }

    private func presentAndRender(now: TimeInterval) {
        guard let overlayWindow else { return }
        if overlayWindow.isHidden, !engine.isIdle {
            overlayWindow.syncAppearance(from: referenceWindow)
            overlayWindow.isHidden = false
            overlayWindow.rootViewController?.setNeedsStatusBarAppearanceUpdate()
        }
        renderFrame(now: now)
        if !engine.isIdle {
            startDisplayLinkIfNeeded()
        }
    }

    private func renderFrame(now: TimeInterval) {
        let reconciliation = liveTouchProvider()
        for id in reconciliation.live {
            engine.heartbeat(id: id, now: now)
        }
        for id in reconciliation.ended {
            engine.cancel(id: id, now: now)
        }
        engine.prune(now: now)
        if engine.isIdle {
            stopDisplayLink()
            overlayWindow?.canvasView.clearAll()
            overlayWindow?.isHidden = true
            return
        }
        let states = engine.renderStates(at: now, reduceMotion: UIAccessibility.isReduceMotionEnabled)
        overlayWindow?.canvasView.render(states)
    }

    private func startDisplayLinkIfNeeded() {
        guard displayLink == nil else { return }
        let target = DisplayLinkProxy(host: self)
        let link = CADisplayLink(target: target, selector: #selector(DisplayLinkProxy.tick(_:)))
        link.preferredFrameRateRange = CAFrameRateRange(
            minimum: Theme.TouchOverlay.minimumFrameRate,
            maximum: Theme.TouchOverlay.maximumFrameRate,
            preferred: Theme.TouchOverlay.preferredFrameRate
        )
        link.add(to: .main, forMode: .common)
        displayLink = link
    }

    private func stopDisplayLink() {
        displayLink?.invalidate()
        displayLink = nil
    }

    private final class DisplayLinkProxy: NSObject {
        weak var host: SceneHost?
        init(host: SceneHost) { self.host = host }

        @objc func tick(_ link: CADisplayLink) {
            let alive = MainActor.assumeIsolated { () -> Bool in
                guard let host else { return false }
                host.renderFrame(now: CACurrentMediaTime())
                return true
            }
            if !alive {
                link.invalidate()
            }
        }
    }
}

// MARK: - Passive Window Gesture Watcher

/// Observes every touch delivered to its host `UIWindow` without ever recognizing, preventing, delaying, or cancelling.
@MainActor
final class TouchOverlayWatcher: UIGestureRecognizer, UIGestureRecognizerDelegate {
    private struct WeakTouch {
        weak var touch: UITouch?
    }

    private weak var controller: TouchOverlayController?
    private var activeTouches: [TouchOverlayID: WeakTouch] = [:]

    init(controller: TouchOverlayController) {
        self.controller = controller
        super.init(target: nil, action: nil)
        cancelsTouchesInView = false
        delaysTouchesBegan = false
        delaysTouchesEnded = false
        requiresExclusiveTouchType = false
        delegate = self
    }

    /// Reconciles live `UITouch` objects against UIKit's current touch phase so stationary long presses stay alive
    /// while any touch whose end/cancel callback was dropped fades out promptly.
    func reconcileLiveTouches() -> (live: Set<TouchOverlayID>, ended: Set<TouchOverlayID>) {
        guard !activeTouches.isEmpty else { return ([], []) }
        var live: Set<TouchOverlayID> = []
        var ended: Set<TouchOverlayID> = []
        for (id, box) in activeTouches {
            guard let touch = box.touch else {
                ended.insert(id)
                continue
            }
            switch touch.phase {
            case .began, .moved, .stationary:
                live.insert(id)
            case .ended, .cancelled, .regionExited:
                ended.insert(id)
            case .regionEntered, .regionMoved:
                live.insert(id)
            @unknown default:
                live.insert(id)
            }
        }
        for id in ended {
            activeTouches.removeValue(forKey: id)
        }
        return (live, ended)
    }

    override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent) {
        guard let window = view as? UIWindow else { return }
        for touch in touches {
            let id = TouchOverlayID(touch)
            activeTouches[id] = WeakTouch(touch: touch)
            controller?.touchBegan(id: id, touch: touch, in: window)
        }
    }

    override func touchesMoved(_ touches: Set<UITouch>, with event: UIEvent) {
        guard let window = view as? UIWindow else { return }
        for touch in touches {
            let id = TouchOverlayID(touch)
            activeTouches[id] = WeakTouch(touch: touch)
            controller?.touchMoved(id: id, touch: touch, in: window)
        }
    }

    override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent) {
        guard let window = view as? UIWindow else { return }
        for touch in touches {
            let id = TouchOverlayID(touch)
            activeTouches.removeValue(forKey: id)
            controller?.touchEnded(id: id, touch: touch, in: window)
        }
        if activeTouches.isEmpty {
            state = .failed
        }
    }

    override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent) {
        guard let window = view as? UIWindow else { return }
        for touch in touches {
            let id = TouchOverlayID(touch)
            activeTouches.removeValue(forKey: id)
            controller?.touchCancelled(id: id, in: window)
        }
        if activeTouches.isEmpty {
            state = .failed
        }
    }

    override func reset() {
        super.reset()
        guard !activeTouches.isEmpty else { return }
        let remaining = Array(activeTouches.keys)
        activeTouches.removeAll()
        if let window = view as? UIWindow {
            for id in remaining {
                controller?.touchCancelled(id: id, in: window)
            }
        }
    }

    override func canPrevent(_ preventedGestureRecognizer: UIGestureRecognizer) -> Bool { false }
    override func canBePrevented(by preventingGestureRecognizer: UIGestureRecognizer) -> Bool { false }

    func gestureRecognizer(_ gestureRecognizer: UIGestureRecognizer, shouldRecognizeSimultaneouslyWith otherGestureRecognizer: UIGestureRecognizer) -> Bool { true }
    func gestureRecognizer(_ gestureRecognizer: UIGestureRecognizer, shouldRequireFailureOf otherGestureRecognizer: UIGestureRecognizer) -> Bool { false }
    func gestureRecognizer(_ gestureRecognizer: UIGestureRecognizer, shouldBeRequiredToFailBy otherGestureRecognizer: UIGestureRecognizer) -> Bool { false }
}

// MARK: - Non-Intercepting Top-Most Overlay Window

/// Transparent top-most overlay window that never intercepts touch events, never becomes key,
/// and forwards status-bar and orientation rules from the underlying shell window.
@MainActor
final class TouchOverlayWindow: UIWindow {
    static let overlayLevel = UIWindow.Level(rawValue: UIWindow.Level.alert.rawValue + 100)

    let canvasView: TouchOverlayCanvasView

    init(
        windowScene: UIWindowScene,
        shellWindow: @escaping @MainActor () -> UIWindow?,
        onBoundsSizeChanged: @escaping @MainActor () -> Void
    ) {
        let canvas = TouchOverlayCanvasView(onBoundsSizeChanged: onBoundsSizeChanged)
        self.canvasView = canvas
        super.init(windowScene: windowScene)
        configure(canvas: canvas, shellWindow: shellWindow)
    }

    /// Initializer used by unit tests without requiring a live `UIWindowScene`.
    init(
        frame: CGRect,
        shellWindow: @escaping @MainActor () -> UIWindow? = { nil },
        onBoundsSizeChanged: @escaping @MainActor () -> Void = {}
    ) {
        let canvas = TouchOverlayCanvasView(onBoundsSizeChanged: onBoundsSizeChanged)
        self.canvasView = canvas
        super.init(frame: frame)
        configure(canvas: canvas, shellWindow: shellWindow)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    private func configure(
        canvas: TouchOverlayCanvasView,
        shellWindow: @escaping @MainActor () -> UIWindow?
    ) {
        windowLevel = Self.overlayLevel
        backgroundColor = .clear
        isOpaque = false
        isUserInteractionEnabled = false
        accessibilityElementsHidden = true
        let controller = TouchOverlayViewController(canvasView: canvas, shellWindow: shellWindow)
        rootViewController = controller
        isHidden = true
    }

    func syncAppearance(from source: UIWindow?) {
        guard let source else { return }
        if overrideUserInterfaceStyle != source.overrideUserInterfaceStyle {
            overrideUserInterfaceStyle = source.overrideUserInterfaceStyle
        }
    }

    override var canBecomeKey: Bool { false }

    override func hitTest(_ point: CGPoint, with event: UIEvent?) -> UIView? { nil }
}

@MainActor
private final class TouchOverlayViewController: UIViewController {
    private let canvasView: TouchOverlayCanvasView
    private let shellWindow: @MainActor () -> UIWindow?

    init(canvasView: TouchOverlayCanvasView, shellWindow: @escaping @MainActor () -> UIWindow?) {
        self.canvasView = canvasView
        self.shellWindow = shellWindow
        super.init(nibName: nil, bundle: nil)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func loadView() {
        view = canvasView
    }

    override var prefersStatusBarHidden: Bool {
        ToastWindowStatusBar.shouldHideStatusBar(in: shellWindow())
    }

    override var preferredStatusBarStyle: UIStatusBarStyle {
        ToastWindowStatusBar.resolvedStatusBarStyle(in: shellWindow())
    }

    override var supportedInterfaceOrientations: UIInterfaceOrientationMask {
        AppOrientation.mask
    }
}

// MARK: - CoreAnimation Renderer

/// Renders active touch indicators and tapered swipe trails using `CALayer` / `CAShapeLayer`
/// so high-frequency finger movement never triggers SwiftUI layout or view-body re-evaluation.
@MainActor
final class TouchOverlayCanvasView: UIView {
    private let onBoundsSizeChanged: @MainActor () -> Void
    private var nodes: [TouchOverlayID: TouchNode] = [:]
    private var lastBoundsSize: CGSize = .zero

    init(onBoundsSizeChanged: @escaping @MainActor () -> Void) {
        self.onBoundsSizeChanged = onBoundsSizeChanged
        super.init(frame: .zero)
        backgroundColor = .clear
        isOpaque = false
        isUserInteractionEnabled = false
        accessibilityElementsHidden = true
        autoresizingMask = [.flexibleWidth, .flexibleHeight]
        registerForTraitChanges([UITraitUserInterfaceStyle.self]) { (self: TouchOverlayCanvasView, _) in
            self.applyPaletteToAllNodes()
        }
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func layoutSubviews() {
        super.layoutSubviews()
        let currentSize = bounds.size
        guard currentSize != .zero else { return }
        if lastBoundsSize != .zero, lastBoundsSize != currentSize {
            lastBoundsSize = currentSize
            onBoundsSizeChanged()
        } else {
            lastBoundsSize = currentSize
        }
    }

    func render(_ states: [TouchOverlayRenderState]) {
        CATransaction.begin()
        CATransaction.setDisableActions(true)
        defer { CATransaction.commit() }

        let palette = resolvedPalette()
        var liveIDs = Set<TouchOverlayID>()
        liveIDs.reserveCapacity(states.count)

        for state in states {
            liveIDs.insert(state.id)
            let node: TouchNode
            if let existing = nodes[state.id] {
                node = existing
            } else {
                let created = TouchNode(palette: palette)
                layer.addSublayer(created.rootLayer)
                nodes[state.id] = created
                node = created
            }
            node.update(state: state, palette: palette)
        }

        if nodes.count > liveIDs.count {
            for (id, node) in nodes where !liveIDs.contains(id) {
                node.rootLayer.removeFromSuperlayer()
                nodes.removeValue(forKey: id)
            }
        }
    }

    func clearAll() {
        guard !nodes.isEmpty else { return }
        CATransaction.begin()
        CATransaction.setDisableActions(true)
        for node in nodes.values {
            node.rootLayer.removeFromSuperlayer()
        }
        nodes.removeAll()
        CATransaction.commit()
    }

    private func applyPaletteToAllNodes() {
        guard !nodes.isEmpty else { return }
        CATransaction.begin()
        CATransaction.setDisableActions(true)
        let palette = resolvedPalette()
        for node in nodes.values {
            node.apply(palette: palette)
        }
        CATransaction.commit()
    }

    private func resolvedPalette() -> TouchPalette {
        let dark = traitCollection.userInterfaceStyle == .dark
        let accent = UIColor(Theme.accent).resolvedColor(with: traitCollection)
        let halo = UIColor(Theme.TouchOverlay.haloColor).resolvedColor(with: traitCollection)
        let centerDot = UIColor(Theme.TouchOverlay.centerDotColor).resolvedColor(with: traitCollection)
        let shadow = UIColor(Theme.TouchOverlay.shadowColor).resolvedColor(with: traitCollection)
        let fillAlpha = dark ? Theme.TouchOverlay.darkFillOpacity : Theme.TouchOverlay.lightFillOpacity
        return TouchPalette(
            fill: accent.withAlphaComponent(fillAlpha).cgColor,
            ring: accent.withAlphaComponent(Theme.TouchOverlay.ringOpacity).cgColor,
            halo: halo.withAlphaComponent(Theme.TouchOverlay.haloOpacity).cgColor,
            centerDot: centerDot.withAlphaComponent(Theme.TouchOverlay.centerDotOpacity).cgColor,
            trail: accent.cgColor,
            shadow: shadow.cgColor
        )
    }

    private struct TouchPalette {
        let fill: CGColor
        let ring: CGColor
        let halo: CGColor
        let centerDot: CGColor
        let trail: CGColor
        let shadow: CGColor
    }

    /// Reusable `CALayer` group for one touch point and its banded tapered trail.
    private final class TouchNode {
        let rootLayer = CALayer()
        private let trailBandLayers: [CAShapeLayer]
        private let indicatorLayer = CALayer()
        private let haloLayer = CAShapeLayer()
        private let ringLayer = CAShapeLayer()
        private let centerDotLayer = CAShapeLayer()

        init(palette: TouchPalette) {
            let bandCount = max(1, Theme.TouchOverlay.trailBands)
            var bands: [CAShapeLayer] = []
            bands.reserveCapacity(bandCount)
            for idx in 0..<bandCount {
                let layer = CAShapeLayer()
                layer.fillColor = nil
                layer.lineCap = .round
                layer.lineJoin = .round
                let progress = CGFloat(idx + 1) / CGFloat(bandCount)
                let widthScale = Theme.TouchOverlay.trailTailWidthScale + (1 - Theme.TouchOverlay.trailTailWidthScale) * progress
                layer.lineWidth = Theme.TouchOverlay.trailMaxWidth * widthScale
                rootLayer.addSublayer(layer)
                bands.append(layer)
            }
            self.trailBandLayers = bands

            let diameter = Theme.TouchOverlay.dotDiameter
            let indicatorBounds = CGRect(x: 0, y: 0, width: diameter, height: diameter)
            indicatorLayer.bounds = indicatorBounds

            let haloPath = UIBezierPath(ovalIn: indicatorBounds).cgPath
            haloLayer.frame = indicatorBounds
            haloLayer.path = haloPath
            haloLayer.fillColor = nil
            haloLayer.lineWidth = Theme.TouchOverlay.haloStrokeWidth
            haloLayer.shadowRadius = Theme.TouchOverlay.shadowRadius
            haloLayer.shadowOffset = CGSize(width: 0, height: Theme.TouchOverlay.shadowOffsetY)
            haloLayer.shadowOpacity = Theme.TouchOverlay.shadowOpacity
            haloLayer.shadowPath = haloPath

            let inset = Theme.TouchOverlay.haloStrokeWidth
            let ringRect = indicatorBounds.insetBy(dx: inset, dy: inset)
            ringLayer.frame = indicatorBounds
            ringLayer.path = UIBezierPath(ovalIn: ringRect).cgPath
            ringLayer.lineWidth = Theme.TouchOverlay.ringStrokeWidth

            let dotSize = Theme.TouchOverlay.centerDotDiameter
            let dotRect = CGRect(
                x: (diameter - dotSize) / 2,
                y: (diameter - dotSize) / 2,
                width: dotSize,
                height: dotSize
            )
            centerDotLayer.frame = indicatorBounds
            centerDotLayer.path = UIBezierPath(ovalIn: dotRect).cgPath
            centerDotLayer.strokeColor = nil

            indicatorLayer.addSublayer(haloLayer)
            indicatorLayer.addSublayer(ringLayer)
            indicatorLayer.addSublayer(centerDotLayer)
            rootLayer.addSublayer(indicatorLayer)

            apply(palette: palette)
        }

        func apply(palette: TouchPalette) {
            haloLayer.strokeColor = palette.halo
            haloLayer.shadowColor = palette.shadow
            ringLayer.fillColor = palette.fill
            ringLayer.strokeColor = palette.ring
            centerDotLayer.fillColor = palette.centerDot
            for band in trailBandLayers {
                band.strokeColor = palette.trail
            }
        }

        func update(state: TouchOverlayRenderState, palette: TouchPalette) {
            indicatorLayer.position = state.location
            indicatorLayer.opacity = Float(state.opacity)
            indicatorLayer.transform = CATransform3DMakeScale(state.scale, state.scale, 1)

            let bandCount = trailBandLayers.count
            guard !state.trailSegments.isEmpty else {
                for band in trailBandLayers {
                    band.path = nil
                    band.opacity = 0
                }
                return
            }

            let paths = (0..<bandCount).map { _ in CGMutablePath() }
            var peakOpacity = Array(repeating: Double(0), count: bandCount)
            var hasContent = Array(repeating: false, count: bandCount)
            let tailScale = Theme.TouchOverlay.trailTailWidthScale

            for segment in state.trailSegments {
                let normalizedWidth = tailScale < 1
                    ? Double((segment.widthScale - tailScale) / (1 - tailScale))
                    : 1
                let rawIndex = Int((normalizedWidth * Double(bandCount)).rounded(.down))
                let bandIndex = min(bandCount - 1, max(0, rawIndex))
                let path = paths[bandIndex]
                path.move(to: segment.start)
                path.addLine(to: segment.end)
                hasContent[bandIndex] = true
                if segment.opacity > peakOpacity[bandIndex] {
                    peakOpacity[bandIndex] = segment.opacity
                }
            }

            for idx in 0..<bandCount {
                let layer = trailBandLayers[idx]
                if hasContent[idx] {
                    layer.path = paths[idx]
                    layer.opacity = Float(peakOpacity[idx] * Double(Theme.TouchOverlay.trailMaxOpacity))
                } else {
                    layer.path = nil
                    layer.opacity = 0
                }
            }
        }
    }
}
#endif
