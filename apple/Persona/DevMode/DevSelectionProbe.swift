import QuartzCore
import UIKit

/// A fixed number of the newest values, oldest first: older ones are dropped and counted.
nonisolated struct DevRing<Element> {
    let capacity: Int
    private var storage: [Element] = []
    private var head = 0
    /// How many values were dropped to make room.
    private(set) var dropped = 0

    init(capacity: Int) {
        precondition(capacity > 0)
        self.capacity = capacity
        storage.reserveCapacity(capacity)
    }

    var count: Int { storage.count }
    var isEmpty: Bool { storage.isEmpty }

    mutating func append(_ value: Element) {
        if storage.count < capacity {
            storage.append(value)
        } else {
            storage[head] = value
            head = (head + 1) % capacity
            dropped += 1
        }
    }

    /// The values kept, oldest first.
    var elements: [Element] { Array(storage[head...] + storage[..<head]) }

    mutating func removeAll() {
        storage.removeAll(keepingCapacity: true)
        head = 0
        dropped = 0
    }
}

/// One moment of a text-selection drag, in points: where the finger, the page and the selection's handle were. Numbers
/// and yes / no only, so nothing a page shows can be recorded.
nonisolated struct DevSelectionSample: Equatable, Sendable {
    struct Box: Equatable, Sendable {
        var x: Double, y: Double, width: Double, height: Double

        init(_ r: CGRect) {
            x = Self.round(r.minX); y = Self.round(r.minY); width = Self.round(r.width); height = Self.round(r.height)
        }

        var json: [Double] { [x, y, width, height] }
        static func round(_ v: CGFloat) -> Double { (Double(v) * 10).rounded() / 10 }
    }

    /// Milliseconds since the drag began.
    var ms: Int
    /// The finger is still down.
    var touching: Bool
    /// The finger in the window.
    var fingerX: Double
    var fingerY: Double
    /// The scroll view under the selection: its offset, content height, visible height and adjusted insets.
    var offsetY: Double
    var contentHeight: Double
    var viewHeight: Double
    var insetTop: Double
    var insetBottom: Double
    /// The window's safe area.
    var safeTop: Double
    var safeBottom: Double
    /// The selection handle nearest the finger, the loupe and the tab bar, in the window, when there is one.
    var handle: Box?
    var loupe: Box?
    var tabBar: Box?

    /// The columns of `json`, in order (`samples` in a `selection_drag` line).
    static let columns = ["ms", "touching", "finger_x", "finger_y", "offset_y", "content_height", "view_height",
                          "inset_top", "inset_bottom", "safe_top", "safe_bottom", "handle", "loupe", "tab_bar"]

    var json: [Any] {
        [ms, touching, fingerX, fingerY, offsetY, contentHeight, viewHeight, insetTop, insetBottom, safeTop, safeBottom,
         handle.map { $0.json as Any } ?? NSNull(), loupe.map { $0.json as Any } ?? NSNull(), tabBar.map { $0.json as Any } ?? NSNull()]
    }
}

/// Developing Persona's selection-drift probe: while the switch is on, a drag of a text selection's handle is sampled
/// about 30 times a second, from the touch until a moment after the finger lifts, and written as one `selection_drag`
/// line (docs/operations/developing-persona.md). It is for a page that scrolls by itself while a handle is dragged: the
/// line says whether the finger stayed still while the page moved, where the handle and the loupe were, whether the
/// content's height changed as it moved, and the insets and tab bar around it.
///
/// What it records is geometry only: no text of the page or the selection, no view's content, no class name.
///
/// Off, nothing of it exists: no recognizer on any window, no display link (`DevMode` starts and stops it with the
/// recording).
@MainActor final class DevSelectionProbe {
    /// What a finished drag writes: the line's fields.
    typealias Write = @Sendable (_ fields: [String: Any]) -> Void

    /// The view a drag's samples are read from: a list (collection or table view) or any other scroll view.
    enum Host: String, CaseIterable, Sendable { case list, stack, none }

    struct Tuning: Sendable {
        /// Samples a second.
        var rate = 30
        /// The most samples one drag keeps (the newest): 30 s at 30 a second.
        var capacity = 900
        /// How long sampling goes on after the finger lifts: a page that keeps moving shows in it.
        var tail: TimeInterval = 1.5
        /// How far from a handle's frame a touch may start and still drag it.
        var reach: CGFloat = 30
    }

    static let shared = DevSelectionProbe()

    private(set) var isEnabled = false
    private var tuning = Tuning()
    private var write: Write?
    private var watchers: [ObjectIdentifier: (window: UIWindow?, watcher: Watcher)] = [:]
    private var keyObserver: NSObjectProtocol?
    private var episode: Episode?
    private var link: CADisplayLink?

    /// One drag under way: what it samples and where.
    private struct Episode {
        weak var window: UIWindow?
        weak var scroll: UIScrollView?
        var handles: [Weak] = []
        weak var loupe: UIView?
        weak var tabBar: UIView?
        var host: Host
        var began: CFTimeInterval
        var lifted: CFTimeInterval?
        var finger: CGPoint
        var samples: DevRing<DevSelectionSample>
        var lastLoupeSearch: CFTimeInterval = 0
    }

    private struct Weak { weak var view: UIView? }

    init() {}

    /// Watches every window of the app's scenes from now on (on: the switch turned on). Again while on: nothing.
    func start(tuning: Tuning = Tuning(), write: @escaping Write) {
        guard !isEnabled else { return }
        isEnabled = true
        self.tuning = tuning
        self.write = write
        for scene in UIApplication.shared.connectedScenes {
            for window in (scene as? UIWindowScene)?.windows ?? [] { watch(window) }
        }
        keyObserver = NotificationCenter.default.addObserver(forName: UIWindow.didBecomeKeyNotification, object: nil, queue: .main) { [weak self] note in
            let window = note.object as? UIWindow
            MainActor.assumeIsolated { if let window { self?.watch(window) } }
        }
    }

    /// Stops watching and drops a drag under way without writing it.
    func stop() {
        guard isEnabled else { return }
        isEnabled = false
        if let keyObserver { NotificationCenter.default.removeObserver(keyObserver) }
        keyObserver = nil
        for (_, w) in watchers { w.window?.removeGestureRecognizer(w.watcher) }
        watchers = [:]
        endSampling()
        episode = nil
        write = nil
    }

    /// The windows it watches (tests).
    var watchedWindows: Int { watchers.values.filter { $0.window != nil }.count }

    /// Adds the watcher to `window` (once).
    func watch(_ window: UIWindow) {
        guard isEnabled, watchers[ObjectIdentifier(window)]?.window == nil else { return }
        let watcher = Watcher(probe: self)
        window.addGestureRecognizer(watcher)
        watchers[ObjectIdentifier(window)] = (window, watcher)
    }

    // MARK: A drag

    /// A finger came down at `point` in `window`: a drag of a selection's handle starts when a handle is within reach.
    func touchBegan(at point: CGPoint, in window: UIWindow, now: CFTimeInterval = CACurrentMediaTime()) {
        guard isEnabled, episode == nil else { return }
        let handles = Self.views(in: window, matching: Self.isHandle)
        let near = handles.filter { $0.convert($0.bounds, to: window).insetBy(dx: -tuning.reach, dy: -tuning.reach).contains(point) }
        guard !near.isEmpty else { return }
        let scroll = near.lazy.compactMap(Self.scrollView(above:)).first ?? Self.scrollView(at: point, in: window)
        let host: Host = switch scroll {
        case is UICollectionView, is UITableView: .list
        case .some: .stack
        case .none: .none
        }
        let tabBar = Self.views(in: window, matching: { $0 is UITabBar }).first
        episode = Episode(window: window, scroll: scroll, handles: handles.map { Weak(view: $0) }, tabBar: tabBar, host: host,
                          began: now, finger: point, samples: DevRing(capacity: tuning.capacity))
        sample(now: now)
        startSampling()
    }

    func touchMoved(to point: CGPoint) {
        episode?.finger = point
    }

    /// The finger lifted (or the touch was cancelled): sampling goes on for `Tuning.tail`, then the line is written.
    func touchEnded(now: CFTimeInterval = CACurrentMediaTime()) {
        guard episode != nil, episode?.lifted == nil else { return }
        episode?.lifted = now
    }

    /// Takes one sample, and writes the drag once its tail is over.
    func sample(now: CFTimeInterval = CACurrentMediaTime()) {
        guard isEnabled, var e = episode else { return }
        if let lifted = e.lifted, now - lifted >= tuning.tail {
            finish(e, now: now)
            return
        }
        let window = e.window
        let scroll = e.scroll
        if e.loupe == nil, now - e.lastLoupeSearch > 0.2, let w = window {
            e.lastLoupeSearch = now
            e.loupe = w.windowScene?.windows.lazy.compactMap { Self.views(in: $0, matching: Self.isLoupe).first }.first
        }
        let handle = e.handles.compactMap(\.view).filter { $0.window != nil && !$0.isHidden }
            .map { $0.convert($0.bounds, to: nil) }
            .min { Self.distance($0, e.finger) < Self.distance($1, e.finger) }
        let loupe = e.loupe.flatMap { $0.window != nil && !$0.isHidden && $0.alpha > 0.01 ? $0.convert($0.bounds, to: nil) : nil }
        let tab = e.tabBar.flatMap { $0.window != nil && !$0.isHidden ? $0.convert($0.bounds, to: nil) : nil }
        let r = DevSelectionSample.Box.round
        e.samples.append(DevSelectionSample(
            ms: Int(((now - e.began) * 1000).rounded()), touching: e.lifted == nil,
            fingerX: r(e.finger.x), fingerY: r(e.finger.y),
            offsetY: r(scroll?.contentOffset.y ?? 0), contentHeight: r(scroll?.contentSize.height ?? 0),
            viewHeight: r(scroll?.bounds.height ?? 0),
            insetTop: r(scroll?.adjustedContentInset.top ?? 0), insetBottom: r(scroll?.adjustedContentInset.bottom ?? 0),
            safeTop: r(window?.safeAreaInsets.top ?? 0), safeBottom: r(window?.safeAreaInsets.bottom ?? 0),
            handle: handle.map(DevSelectionSample.Box.init), loupe: loupe.map(DevSelectionSample.Box.init),
            tabBar: tab.map(DevSelectionSample.Box.init)))
        episode = e
    }

    /// The line a drag writes: its host, how long it lasted, how many samples were dropped, and the samples.
    static func fields(host: Host, samples: DevRing<DevSelectionSample>, durationMs: Int) -> [String: Any] {
        ["host": host.rawValue, "duration_ms": durationMs, "dropped": samples.dropped,
         "columns": DevSelectionSample.columns, "samples": samples.elements.map(\.json)]
    }

    private func finish(_ e: Episode, now: CFTimeInterval) {
        endSampling()
        episode = nil
        guard !e.samples.isEmpty else { return }
        write?(Self.fields(host: e.host, samples: e.samples, durationMs: Int(((now - e.began) * 1000).rounded())))
    }

    private func startSampling() {
        guard link == nil else { return }
        let link = CADisplayLink(target: Tick(probe: self), selector: #selector(Tick.fire))
        let rate = Float(tuning.rate)
        link.preferredFrameRateRange = CAFrameRateRange(minimum: rate, maximum: rate, preferred: rate)
        link.add(to: .main, forMode: .common)
        self.link = link
    }

    private func endSampling() {
        link?.invalidate()
        link = nil
    }

    // MARK: Finding the views

    /// A selection handle (grabber) the system draws: by the identifiers its views carry, never their text.
    static func isHandle(_ v: UIView) -> Bool {
        if let id = v.accessibilityIdentifier, id.hasPrefix("com.apple.text.grabber") { return true }
        let name = NSStringFromClass(type(of: v))
        return name.contains("SelectionGrabber") || name.contains("SelectionHandle")
    }

    /// The text loupe the system shows while a handle is dragged.
    static func isLoupe(_ v: UIView) -> Bool {
        NSStringFromClass(type(of: v)).contains("Loupe")
    }

    /// The first scroll view above `view` that scrolls up and down.
    static func scrollView(above view: UIView) -> UIScrollView? {
        var next = view.superview
        while let v = next {
            if let s = v as? UIScrollView, s.contentSize.height > s.bounds.height + 1 || s.alwaysBounceVertical { return s }
            next = v.superview
        }
        return nil
    }

    /// The smallest scroll view that scrolls up and down and holds `point` (the handles may be drawn outside it).
    static func scrollView(at point: CGPoint, in window: UIWindow) -> UIScrollView? {
        views(in: window, matching: { $0 is UIScrollView }).compactMap { $0 as? UIScrollView }
            .filter { ($0.contentSize.height > $0.bounds.height + 1 || $0.alwaysBounceVertical) && $0.convert($0.bounds, to: window).contains(point) }
            .min { $0.bounds.width * $0.bounds.height < $1.bounds.width * $1.bounds.height }
    }

    /// The views under `root` that `match` (depth first, at most `limit` looked at).
    static func views(in root: UIView, matching match: (UIView) -> Bool, limit: Int = 20_000) -> [UIView] {
        var out: [UIView] = [], stack = [root], seen = 0
        while let v = stack.popLast(), seen < limit {
            seen += 1
            if match(v) { out.append(v) }
            stack.append(contentsOf: v.subviews)
        }
        return out
    }

    private static func distance(_ r: CGRect, _ p: CGPoint) -> CGFloat {
        hypot(r.midX - p.x, r.midY - p.y)
    }

    /// The display link's target (it keeps its target).
    private final class Tick: NSObject {
        weak var probe: DevSelectionProbe?
        init(probe: DevSelectionProbe) { self.probe = probe }
        @objc func fire() { MainActor.assumeIsolated { probe?.sample() } }
    }

    /// Follows a window's touches without taking any: it never recognizes, cannot be prevented, recognizes alongside
    /// every other recognizer and neither delays nor cancels a touch.
    final class Watcher: UIGestureRecognizer, UIGestureRecognizerDelegate {
        private weak var probe: DevSelectionProbe?
        private weak var tracked: UITouch?

        init(probe: DevSelectionProbe) {
            self.probe = probe
            super.init(target: nil, action: nil)
            cancelsTouchesInView = false
            delaysTouchesBegan = false
            delaysTouchesEnded = false
            delegate = self
        }

        override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent) {
            guard tracked == nil, touches.count == 1, let t = touches.first, let window = view as? UIWindow else { return }
            tracked = t
            probe?.touchBegan(at: t.location(in: window), in: window)
        }

        override func touchesMoved(_ touches: Set<UITouch>, with event: UIEvent) {
            guard let t = tracked, touches.contains(t) else { return }
            probe?.touchMoved(to: t.location(in: view))
        }

        override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent) { lifted(touches) }
        override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent) { lifted(touches) }

        private func lifted(_ touches: Set<UITouch>) {
            guard let t = tracked, touches.contains(t) else { return }
            tracked = nil
            probe?.touchEnded()
            state = .failed
        }

        override func reset() {
            super.reset()
            tracked = nil
        }

        override func canPrevent(_ preventedGestureRecognizer: UIGestureRecognizer) -> Bool { false }
        override func canBePrevented(by preventingGestureRecognizer: UIGestureRecognizer) -> Bool { false }
        func gestureRecognizer(_ g: UIGestureRecognizer, shouldRecognizeSimultaneouslyWith other: UIGestureRecognizer) -> Bool { true }
    }
}
