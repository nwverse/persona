import SwiftUI
#if os(iOS)
import UIKit
#endif

/// Dynamic top clearance for iPhone Duo's vertical side-bar column (outer folded cover display and unfolded
/// inner landscape display).
///
/// Tracks the live bottom boundary of the vertical system status bar and Dynamic Island (including expanded
/// Live Activities) via public iOS 27.1+ UIKit APIs (`UIView.LayoutRegion.bar(onEdge:extent:)`,
/// `UIView.reservedRegions(kind: .occlusion)`) and defensive `UIWindowScene.statusBarManager?.statusBarFrame`,
/// falling back cleanly to `TabSwitchLayout.systemBarTop(windowWidth:)` before layout or on older SDKs.
nonisolated struct SideBarTopClearance: Equatable, Sendable {
    /// Quantized vertical top clearance in whole points from the window/page top edge.
    var top: CGFloat
    /// Rounded window width in points for which `top` was measured, preventing stale cross-posture bleed
    /// while folding, unfolding, or rotating between outer and inner displays.
    var windowWidth: CGFloat
    /// Vertical bar edge for which `top` was measured.
    var edge: HorizontalEdge

    /// Computes a quantized vertical top clearance from live UIKit/SwiftUI geometry inputs.
    /// Always stays at or above the posture baseline (`TabSwitchLayout.systemBarTop(windowWidth:)`) and below
    /// a safe ceiling so invalid or out-of-band rects can never push side-rail controls off-screen.
    static func measure(
        edge: HorizontalEdge,
        barFrame: CGRect,
        occlusionFrames: [CGRect] = [],
        statusBarFrame: CGRect = .zero,
        pageBounds: CGRect,
        sideSafeInset: CGFloat,
        rightToLeft: Bool = false
    ) -> SideBarTopClearance? {
        guard pageBounds.width.isFinite, pageBounds.height.isFinite,
              pageBounds.width > 0, pageBounds.height > 0
        else { return nil }

        let baseline = TabSwitchLayout.systemBarTop(windowWidth: pageBounds.width)
        let isPhysicalRight = (edge == .trailing) != rightToLeft
        let safeSide = (sideSafeInset.isFinite && sideSafeInset > 0) ? sideSafeInset : 0
        let stripWidth = max(safeSide, TabSwitchLayout.sideWidth + Theme.Shell.sideColumnEdge)
        let maxOcclusionBottom = pageBounds.height * 0.75

        var candidate = baseline

        // 1. Primary signal: UIKit's `UIView.LayoutRegion.bar(onEdge:extent:)` on the active vertical bar edge.
        //    On iPhone Duo iOS 27.2, `barFrame.minY` starts at 174 pt (outer) / 124 pt (inner) at rest and
        //    shifts downward automatically whenever Dynamic Island expands a Live Activity.
        if !barFrame.isEmpty,
           barFrame.minX.isFinite, barFrame.minY.isFinite,
           barFrame.width.isFinite, barFrame.height.isFinite,
           barFrame.minY >= 0,
           barFrame.height > 0,
           barFrame.maxY <= pageBounds.height + 1,
           barFrame.width <= pageBounds.width * 0.4,
           isPhysicalRight ? (barFrame.midX > pageBounds.midX) : (barFrame.midX < pageBounds.midX),
           barFrame.minY <= maxOcclusionBottom {
            candidate = max(candidate, barFrame.minY)
        }

        // 2. Active system occlusion regions (`reservedRegions(kind: .occlusion)`) inside the vertical bar edge
        //    column (camera cutout / Dynamic Island + vertical status bar band).
        for rect in occlusionFrames {
            guard !rect.isEmpty,
                  rect.minX.isFinite, rect.minY.isFinite,
                  rect.width.isFinite, rect.height.isFinite,
                  rect.minY >= 0,
                  rect.minY < pageBounds.height * 0.5,
                  rect.maxY > 0,
                  rect.maxY <= maxOcclusionBottom
            else { continue }

            let inSideStrip: Bool
            if isPhysicalRight {
                inSideStrip = rect.maxX > pageBounds.width - stripWidth - 1
                    && rect.minX >= pageBounds.width - stripWidth - Theme.Space.m
            } else {
                inSideStrip = rect.minX < stripWidth + 1
                    && rect.maxX <= stripWidth + Theme.Space.m
            }
            if inSideStrip {
                candidate = max(candidate, rect.maxY)
            }
        }

        // 3. Defensive fallback: vertical side-strip `statusBarManager.statusBarFrame` (ignores full-width
        //    horizontal placeholder rects such as `466 × 2` reported on Duo).
        if !statusBarFrame.isEmpty,
           statusBarFrame.minX.isFinite, statusBarFrame.minY.isFinite,
           statusBarFrame.width.isFinite, statusBarFrame.height.isFinite,
           statusBarFrame.minY >= 0,
           statusBarFrame.maxY > 0,
           statusBarFrame.maxY <= maxOcclusionBottom,
           statusBarFrame.width <= stripWidth + Theme.Space.m,
           statusBarFrame.width < pageBounds.width * 0.4,
           isPhysicalRight ? (statusBarFrame.midX > pageBounds.midX) : (statusBarFrame.midX < pageBounds.midX) {
            candidate = max(candidate, statusBarFrame.maxY)
        }

        let maxClearance = max(baseline, pageBounds.height - Theme.Shell.systemBarItem - Theme.Shell.sideRailFoot)
        let quantized = min(candidate, maxClearance).rounded(.up)
        return SideBarTopClearance(
            top: quantized,
            windowWidth: pageBounds.width.rounded(),
            edge: edge
        )
    }

    /// Resolves the effective top clearance for a vertical side-rail consumer at `windowWidth` and `edge`.
    /// Merges the root-measured `SideBarTopClearance` (when matching the current posture's `edge` and rounded
    /// width) with any inline SwiftUI `occlusionFrames`, falling back to `TabSwitchLayout.systemBarTop(windowWidth:)`.
    static func resolvedTop(
        windowWidth: CGFloat,
        edge: HorizontalEdge?,
        measured: SideBarTopClearance?,
        occlusionFrames: [CGRect] = [],
        pageHeight: CGFloat = 0,
        sideSafeInset: CGFloat = 0,
        rightToLeft: Bool = false
    ) -> CGFloat {
        let baseline = TabSwitchLayout.systemBarTop(windowWidth: windowWidth)
        guard let edge, windowWidth.isFinite, windowWidth > 0 else { return baseline }

        var top = baseline
        if let measured,
           measured.edge == edge,
           measured.top.isFinite,
           abs(measured.windowWidth - windowWidth.rounded()) <= 1 {
            top = max(top, measured.top)
        }

        if !occlusionFrames.isEmpty, pageHeight.isFinite, pageHeight > 0,
           let inlineMeasured = measure(
               edge: edge,
               barFrame: .zero,
               occlusionFrames: occlusionFrames,
               pageBounds: CGRect(x: 0, y: 0, width: windowWidth, height: pageHeight),
               sideSafeInset: sideSafeInset,
               rightToLeft: rightToLeft
           ) {
            top = max(top, inlineMeasured.top)
        }

        if pageHeight.isFinite, pageHeight > 0 {
            let maxClearance = max(baseline, pageHeight - Theme.Shell.systemBarItem - Theme.Shell.sideRailFoot)
            top = min(top, maxClearance)
        }
        return top.rounded(.up)
    }
}

extension GeometryProxy {
    /// Active system occlusion regions in window-top coordinates, shifted by `offsetY` when the reader sits
    /// inside a container padded from the window's top edge. Always empty before iOS 27.1 or on Xcode 26.
    nonisolated func duoOcclusionFrames(offsetY: CGFloat = 0) -> [CGRect] {
        #if compiler(>=6.4) && os(iOS)
        if #available(iOS 27.1, *) {
            let dy = (offsetY.isFinite && offsetY > 0) ? offsetY : 0
            return reservedRegions(kind: .occlusion).compactMap { region in
                guard region.isActive, !region.frame.isEmpty else { return nil }
                return dy > 0 ? region.frame.offsetBy(dx: 0, dy: dy) : region.frame
            }
        }
        #endif
        _ = offsetY
        return []
    }
}

extension EnvironmentValues {
    /// Live top clearance measured below iPhone Duo's vertical status bar and Dynamic Island.
    /// `nil` when vertical side bars are inactive or before UIKit layout completes.
    @Entry var sideBarTopClearance: SideBarTopClearance? = nil
}

extension View {
    /// Measures iPhone Duo's live vertical side-bar top clearance while `edge != nil` and publishes it
    /// via `\.sideBarTopClearance`. Zero overhead when `edge == nil` (ordinary iPhones, unfolded Duo portrait,
    /// iPad) and before iOS 27.1 / Xcode 26.
    func readsSideBarTop(edge: HorizontalEdge?) -> some View {
        modifier(SideBarTopScope(edge: edge))
    }
}

private struct SideBarTopScope: ViewModifier {
    let edge: HorizontalEdge?
    @State private var clearance: SideBarTopClearance? = nil

    func body(content: Content) -> some View {
        content
            .environment(\.sideBarTopClearance, edge == nil ? nil : clearance)
            .onChange(of: edge) { _, next in
                if next == nil || clearance?.edge != next {
                    clearance = nil
                }
            }
            #if compiler(>=6.4) && os(iOS) // `UIView.LayoutRegion.bar` & `reservedRegions` are in the iOS 27.1 SDK
            .background {
                if let edge, #available(iOS 27.1, *) {
                    SideBarTopReader(edge: edge) { next in
                        if clearance != next { clearance = next }
                    }
                    .ignoresSafeArea()
                    .allowsHitTesting(false)
                    .accessibilityHidden(true)
                }
            }
            #endif
    }
}

#if compiler(>=6.4) && os(iOS)
/// Background UIKit probe tracking the enclosing view controller's vertical bar layout guide via an Auto Layout
/// tracker subview. Constraining the hidden tracker directly to `layoutGuide(for: .bar(onEdge:extent:))` ensures
/// UIKit invokes `layoutSubviews()` immediately whenever Dynamic Island expands or collapses a Live Activity,
/// even though the window's outer bounds stay unchanged. Its own frame never depends on the published clearance,
/// preventing state-layout feedback loops (docs/apple/performance.md, P7).
@available(iOS 27.1, *)
private struct SideBarTopReader: UIViewRepresentable {
    let edge: HorizontalEdge
    let read: (SideBarTopClearance?) -> Void

    func makeUIView(context: Context) -> Probe { Probe(edge: edge, read: read) }

    func updateUIView(_ view: Probe, context: Context) {
        view.read = read
        view.updateEdge(edge)
    }

    final class Probe: UIView {
        private final class BarGuideTracker: UIView {
            var onLayout: (() -> Void)?

            override func layoutSubviews() {
                super.layoutSubviews()
                onLayout?()
            }
        }

        var read: (SideBarTopClearance?) -> Void
        private var edge: HorizontalEdge
        private let tracker = BarGuideTracker()
        private weak var trackedHostView: UIView?
        private var trackedEdge: HorizontalEdge?
        private var barGuide: UILayoutGuide?
        private var trackerConstraints: [NSLayoutConstraint] = []
        private var lastReported: SideBarTopClearance?

        init(edge: HorizontalEdge, read: @escaping (SideBarTopClearance?) -> Void) {
            self.edge = edge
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

        func updateEdge(_ newEdge: HorizontalEdge) {
            guard edge != newEdge else { return }
            edge = newEdge
            detachTracker()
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
            if trackedHostView === host, trackedEdge == edge, barGuide != nil { return }
            detachTracker()

            let directionalEdge: NSDirectionalRectEdge = (edge == .trailing) ? .trailing : .leading
            let guide = host.layoutGuide(for: .bar(onEdge: directionalEdge, extent: Theme.Shell.systemBarItem))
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
            trackedEdge = edge
            barGuide = guide
            trackerConstraints = constraints
        }

        private func detachTracker() {
            if !trackerConstraints.isEmpty {
                NSLayoutConstraint.deactivate(trackerConstraints)
                trackerConstraints.removeAll()
            }
            trackedHostView = nil
            trackedEdge = nil
            barGuide = nil
        }

        private func publish() {
            guard window != nil, let host = trackedHostView ?? hostView(), let guide = barGuide else { return }
            let rightToLeft = host.effectiveUserInterfaceLayoutDirection == .rightToLeft
            let isPhysicalRight = (edge == .trailing) != rightToLeft
            let sideInset = isPhysicalRight ? host.safeAreaInsets.right : host.safeAreaInsets.left
            let occlusionFrames = host.reservedRegions(kind: .occlusion).compactMap { region -> CGRect? in
                guard region.isActive, !region.frame.isEmpty else { return nil }
                return region.frame
            }
            let statusBarFrame = window?.windowScene?.statusBarManager?.statusBarFrame ?? .zero
            let next = SideBarTopClearance.measure(
                edge: edge,
                barFrame: guide.layoutFrame,
                occlusionFrames: occlusionFrames,
                statusBarFrame: statusBarFrame,
                pageBounds: host.bounds,
                sideSafeInset: sideInset,
                rightToLeft: rightToLeft
            )
            if next != lastReported {
                lastReported = next
                read(next)
            }
        }
    }
}
#endif
