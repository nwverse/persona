import SwiftUI
#if os(iOS)
import UIKit
#endif

/// Where a top bar the app draws itself stands when the status bar leaves room beside it (#7682, docs/apple/ios.md
/// "iPhone Duo"): on the open iPhone Duo upright the clock, battery/Wi-Fi ring, and any active Dynamic Island Live
/// Activity or screen-recording indicator take only the trailing end of their row, and the system's own bars share
/// that row. Zero everywhere else: the bar is under the status bar, as it always was.
///
/// Tracks live status-bar and Dynamic Island width changes via public iOS 27.1+ UIKit APIs
/// (`UIView.LayoutRegion.bar(onEdge: .top, extent:)` observed through a constrained Auto Layout tracker subview,
/// plus active `UIView.reservedRegions(kind: .occlusion)`), SwiftUI's reactive `GeometryProxy.duoOcclusionFrames()`,
/// and a defensive partial-width `statusBarFrame` check.
nonisolated struct StatusBarRow: Equatable, Sendable {
    /// How far the bar moves up from the safe area's top, and how much less the page leaves free for it.
    var lift: CGFloat = 0
    /// What the bar's content keeps clear at each end, from the page's edges.
    var leading: CGFloat = 0
    var trailing: CGFloat = 0

    static let none = StatusBarRow()

    /// Breathing clearance between the floating top bar and a non-edge-anchored floating system occlusion pill
    /// (such as a detached clock, recording indicator, or Dynamic Island pill) when it extends past `bar`.
    static let floatingOcclusionGap: CGFloat = Theme.Space.s

    /// Minimum usable bar width retained when clamping extreme or out-of-band occlusion rects.
    static let minimumUsableWidth: CGFloat = 220

    /// From the system's own bar region plus active top-row occlusion regions and defensive partial-width
    /// `statusBarFrame`: a row of `rowHeight`, starting `topInset` under the bar's top, centred where the system
    /// centres its bar. `none` unless that region is above the safe area's top, so a system that puts its bars
    /// under the status bar (every other iPhone, folded Duo, unfolded Duo landscape, the iPad) moves nothing.
    static func fit(
        bar: CGRect,
        occlusionFrames: [CGRect] = [],
        statusBarFrame: CGRect = .zero,
        pageWidth: CGFloat,
        safeTop: CGFloat,
        rowHeight: CGFloat,
        topInset: CGFloat,
        rightToLeft: Bool = false
    ) -> StatusBarRow {
        guard pageWidth.isFinite, safeTop.isFinite, rowHeight.isFinite, topInset.isFinite,
              pageWidth > 0, safeTop > 0, rowHeight > 0,
              !bar.isEmpty,
              bar.minX.isFinite, bar.minY.isFinite, bar.width.isFinite, bar.height.isFinite,
              bar.minX >= -1, bar.maxX <= pageWidth + 1, bar.midY < safeTop
        else { return .none }

        let top = (bar.midY - rowHeight / 2 - topInset).rounded()
        guard top >= 0, top < safeTop else { return .none }

        let baselineLeft = max(0, bar.minX)
        let baselineRight = max(0, pageWidth - bar.maxX)
        var left = baselineLeft
        var right = baselineRight

        let barBandTop = min(top, bar.minY)
        let barBandBottom = max(safeTop, top + topInset + max(rowHeight, Theme.Size.avatarXL))
        let maxOcclusionWidth = pageWidth * 0.65

        func incorporateTopOcclusion(_ rect: CGRect, minHeight: CGFloat = 0) {
            guard !rect.isEmpty,
                  rect.minX.isFinite, rect.minY.isFinite,
                  rect.width.isFinite, rect.height.isFinite,
                  rect.minY >= 0,
                  rect.minY < safeTop,
                  rect.height > minHeight,
                  rect.maxY > barBandTop,
                  rect.minY < barBandBottom,
                  rect.maxX > 0,
                  rect.minX < pageWidth,
                  rect.width < maxOcclusionWidth,
                  !(rect.minX < pageWidth * 0.35 && rect.maxX > pageWidth * 0.65)
            else { return }

            if rect.midX >= pageWidth * 0.5 {
                let isEdgeBand = rect.minY <= 1 || rect.maxX >= pageWidth - 1
                let gap = isEdgeBand ? 0 : floatingOcclusionGap
                let needed = max(0, pageWidth - max(0, rect.minX) + gap)
                right = max(right, needed)
            } else {
                let isEdgeBand = rect.minY <= 1 || rect.minX <= 1
                let gap = isEdgeBand ? 0 : floatingOcclusionGap
                let needed = max(0, min(pageWidth, rect.maxX) + gap)
                left = max(left, needed)
            }
        }

        // 1. Live system occlusion regions (`reservedRegions(kind: .occlusion)`) in the top status-bar row
        //    (clock, battery/Wi-Fi ring, screen-recording indicator, Dynamic Island Live Activities).
        for rect in occlusionFrames {
            incorporateTopOcclusion(rect)
        }

        // 2. Defensive partial-width `statusBarFrame` fallback (ignores full-width bars and Duo's `width × 2`
        //    placeholder rect).
        incorporateTopOcclusion(statusBarFrame, minHeight: 2)

        // Clamp extra occlusion growth beyond `bar` so pathological rects cannot crush the bar off-screen.
        let baselineWidth = max(0, pageWidth - baselineLeft - baselineRight)
        let minRetainedWidth = min(baselineWidth, minimumUsableWidth)
        let maxInsetSum = max(baselineLeft + baselineRight, pageWidth - minRetainedWidth)
        if left + right > maxInsetSum {
            let extraLeft = max(0, left - baselineLeft)
            let extraRight = max(0, right - baselineRight)
            let extraBudget = max(0, maxInsetSum - baselineLeft - baselineRight)
            if extraLeft + extraRight > 0 {
                let scale = extraBudget / (extraLeft + extraRight)
                left = baselineLeft + extraLeft * scale
                right = baselineRight + extraRight * scale
            }
        }

        let quantizedLeft = left.rounded(.up)
        let quantizedRight = right.rounded(.up)
        return StatusBarRow(
            lift: safeTop - top,
            leading: rightToLeft ? quantizedRight : quantizedLeft,
            trailing: rightToLeft ? quantizedLeft : quantizedRight
        )
    }
}

extension EnvironmentValues {
    /// Set by the page that draws the bar, for the bar and for what leaves it room.
    @Entry var statusBarRow = StatusBarRow.none
}

extension View {
    /// Measures the page's `StatusBarRow` while `enabled` and hands it down as `\.statusBarRow`. Always `none` before
    /// iOS 27.1 and when built with Xcode 26.
    func readsStatusBarRow(enabled: Bool) -> some View { modifier(StatusBarRowScope(enabled: enabled)) }
}

/// Moves a page's floating bar, and what hangs under it, up into the status bar's row. An offset, so the fog behind the
/// bar still measures the whole safe area and reaches the screen's top.
struct BesideStatusBar: ViewModifier {
    @Environment(\.statusBarRow) private var row
    func body(content: Content) -> some View { content.offset(y: -row.lift) }
}

/// The margins of a bar's row: clear of the status bar where they share a row, `least` elsewhere.
struct StatusBarRowMargins: ViewModifier {
    let least: CGFloat
    @Environment(\.statusBarRow) private var row
    func body(content: Content) -> some View {
        content.padding(.leading, max(least, row.leading)).padding(.trailing, max(least, row.trailing))
    }
}

/// The first of a bar's rows, at least as tall as the status bar's row is deep: the next one starts under the clock, never
/// beside it at the page's full width.
struct StatusBarRowHeight: ViewModifier {
    @Environment(\.statusBarRow) private var row
    func body(content: Content) -> some View { content.frame(minHeight: row.lift, alignment: .top) }
}

/// The room a conversation leaves under the bar besides the bar's own (`assistantTopExtra`), less what the bar moved up.
struct TopExtraBesideStatusBar: ViewModifier {
    let extra: CGFloat
    @Environment(\.statusBarRow) private var row
    func body(content: Content) -> some View { content.environment(\.assistantTopExtra, extra - row.lift) }
}

private struct StatusBarRowScope: ViewModifier {
    let enabled: Bool
    @State private var row = StatusBarRow.none

    func body(content: Content) -> some View {
        content
            .environment(\.statusBarRow, enabled ? row : .none)
            .onChange(of: enabled) { _, next in
                if !next, row != .none { row = .none }
            }
            #if compiler(>=6.4) && os(iOS) // `UIView.LayoutRegion.bar` & `reservedRegions` are in the iOS 27.1 SDK
            .background {
                if enabled, #available(iOS 27.1, *) {
                    StatusBarRowProbeHost { next, reduceMotion in
                        guard row != next else { return }
                        // Animate live width updates (Dynamic Island / recording expand & collapse) without sliding
                        // the bar on initial mount or posture switch.
                        if row.lift > 0, next.lift > 0, !reduceMotion {
                            withAnimation(Theme.Motion.layout) { row = next }
                        } else {
                            row = next
                        }
                    }
                    .ignoresSafeArea(.container, edges: .top)
                    .allowsHitTesting(false)
                    .accessibilityHidden(true)
                }
            }
            #endif
    }
}

#if compiler(>=6.4) && os(iOS)
/// Isolates SwiftUI `GeometryProxy.duoOcclusionFrames()` and `accessibilityReduceMotion` observation inside the
/// non-interactive background so disabled callers pay zero environment subscriptions and occlusion changes that do
/// not alter the quantized `StatusBarRow` never redraw `StatusBarRowScope` (P5, P7).
@available(iOS 27.1, *)
private struct StatusBarRowProbeHost: View {
    let read: (StatusBarRow, Bool) -> Void
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var occlusionFrames: [CGRect] = []

    var body: some View {
        StatusBarRowReader(occlusionFrames: occlusionFrames) { next in
            read(next, reduceMotion)
        }
        .onGeometryChange(for: [CGRect].self) { proxy in
            proxy.duoOcclusionFrames()
        } action: { frames in
            if occlusionFrames != frames {
                occlusionFrames = frames
            }
        }
    }
}

/// A clear view behind the page, up to the screen's top, that asks UIKit where a bar goes on the page's top edge and
/// tracks live Dynamic Island / recording changes via an Auto Layout tracker constrained to the top bar guide.
/// Its own frame never depends on what it reports, and deliveries coalesce onto the next main run-loop turn so
/// SwiftUI state updates never run synchronously inside UIKit layout (docs/apple/performance.md, P7).
@available(iOS 27.1, *)
private struct StatusBarRowReader: UIViewRepresentable {
    let occlusionFrames: [CGRect]
    let read: (StatusBarRow) -> Void

    func makeUIView(context: Context) -> Probe { Probe(occlusionFrames: occlusionFrames, read: read) }

    func updateUIView(_ view: Probe, context: Context) {
        view.read = read
        view.updateOcclusionFrames(occlusionFrames)
    }

    final class Probe: UIView {
        private final class BarGuideTracker: UIView {
            var onLayout: (() -> Void)?

            override func layoutSubviews() {
                super.layoutSubviews()
                onLayout?()
            }
        }

        var read: (StatusBarRow) -> Void
        private var swiftUIOcclusionFrames: [CGRect]
        private let tracker = BarGuideTracker()
        private weak var trackedHostView: UIView?
        private var barGuide: UILayoutGuide?
        private var trackerConstraints: [NSLayoutConstraint] = []
        private var lastReported: StatusBarRow?
        private var pendingReport: StatusBarRow?
        private var deliveryScheduled = false

        init(occlusionFrames: [CGRect], read: @escaping (StatusBarRow) -> Void) {
            self.swiftUIOcclusionFrames = occlusionFrames
            self.read = read
            super.init(frame: .zero)
            isUserInteractionEnabled = false
            tracker.isUserInteractionEnabled = false
            tracker.isHidden = true
            tracker.translatesAutoresizingMaskIntoConstraints = false
            tracker.onLayout = { [weak self] in self?.publish() }
            addSubview(tracker)
        }

        @available(*, unavailable) required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

        func updateOcclusionFrames(_ newFrames: [CGRect]) {
            guard swiftUIOcclusionFrames != newFrames else { return }
            swiftUIOcclusionFrames = newFrames
            setNeedsLayout()
        }

        override func willMove(toWindow newWindow: UIWindow?) {
            super.willMove(toWindow: newWindow)
            if newWindow == nil {
                detachTracker()
            }
        }

        override func didMoveToWindow() {
            super.didMoveToWindow()
            if window != nil {
                setNeedsLayout()
            }
        }

        override func safeAreaInsetsDidChange() {
            super.safeAreaInsetsDidChange()
            setNeedsLayout()
        }

        override func layoutSubviews() {
            super.layoutSubviews()
            attachTrackerIfNeeded()
            publish()
        }

        /// Queries the enclosing view controller's root view (falling back to the window) because a SwiftUI-hosted
        /// representable view itself has no safe area and reports an inaccurate `UIView.LayoutRegion`
        /// (docs/lessons/ios.md, #7682).
        private func hostView() -> UIView? {
            var next: UIResponder? = self
            while let responder = next, !(responder is UIViewController) { next = responder.next }
            if let vcView = (next as? UIViewController)?.viewIfLoaded { return vcView }
            return window
        }

        private func attachTrackerIfNeeded() {
            guard window != nil, let host = hostView() else {
                detachTracker()
                return
            }
            if trackedHostView === host, barGuide != nil { return }
            detachTracker()

            // The edge's type is spelled out: `bar` is overloaded on it.
            let guide = host.layoutGuide(for: .bar(onEdge: NSDirectionalRectEdge.top, extent: Theme.Size.tapTarget))
            let constraints = [
                tracker.topAnchor.constraint(equalTo: guide.topAnchor),
                tracker.bottomAnchor.constraint(equalTo: guide.bottomAnchor),
                tracker.leadingAnchor.constraint(equalTo: guide.leadingAnchor),
                tracker.trailingAnchor.constraint(equalTo: guide.trailingAnchor),
            ]
            for constraint in constraints {
                constraint.priority = .defaultHigh
            }
            NSLayoutConstraint.activate(constraints)
            trackedHostView = host
            barGuide = guide
            trackerConstraints = constraints
        }

        private func detachTracker() {
            if !trackerConstraints.isEmpty {
                NSLayoutConstraint.deactivate(trackerConstraints)
                trackerConstraints.removeAll()
            }
            trackedHostView = nil
            barGuide = nil
            lastReported = nil
            pendingReport = nil
        }

        private func publish() {
            guard let window, let host = trackedHostView ?? hostView(), let guide = barGuide else { return }
            var combinedOcclusions = host.reservedRegions(kind: .occlusion).compactMap { region -> CGRect? in
                guard region.isActive, !region.frame.isEmpty else { return nil }
                return region.frame
            }
            // Merge SwiftUI's reactive occlusion frames when the probe aligns with the host's bounds and origin,
            // converting each rect into `host`'s local coordinate space.
            let originInHost = convert(bounds.origin, to: host)
            if abs(bounds.width - host.bounds.width) <= 1,
               abs(originInHost.x) <= 1,
               abs(originInHost.y) <= 1 {
                combinedOcclusions.append(contentsOf: swiftUIOcclusionFrames.map { convert($0, to: host) })
            }
            let statusBarFrame: CGRect = if let raw = window.windowScene?.statusBarManager?.statusBarFrame, !raw.isEmpty {
                host.convert(raw, from: window)
            } else {
                .zero
            }
            let next = StatusBarRow.fit(
                bar: guide.layoutFrame,
                occlusionFrames: combinedOcclusions,
                statusBarFrame: statusBarFrame,
                pageWidth: host.bounds.width,
                safeTop: host.safeAreaInsets.top,
                rowHeight: Theme.Size.tapTarget,
                topInset: AssistantTopBar.topInset,
                rightToLeft: host.effectiveUserInterfaceLayoutDirection == .rightToLeft
            )
            pendingReport = next
            guard !deliveryScheduled else { return }
            deliveryScheduled = true
            DispatchQueue.main.async { [weak self] in
                guard let self else { return }
                self.deliveryScheduled = false
                guard self.window != nil, let delivered = self.pendingReport else { return }
                self.pendingReport = nil
                if delivered != self.lastReported {
                    self.lastReported = delivered
                    self.read(delivered)
                }
            }
        }
    }
}
#endif
