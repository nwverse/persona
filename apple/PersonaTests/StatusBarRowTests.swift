import CoreGraphics
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// The Assistant's and Agent chat's top bar beside the status bar on the open iPhone Duo upright
/// (#7682, #53186, `StatusBarRow`). The Duo's resting numbers are those UIKit gave on its simulator,
/// and the expanded Live Activity / screen-recording geometries match real unfolded Duo portrait captures.
@Suite("Duo Upright Status Bar Row Clearance")
struct StatusBarRowTests {
    private static let duoPortraitWidth: CGFloat = 669
    private static let duoPortraitHeight: CGFloat = 951
    private static let duoPortraitSafeTop: CGFloat = 82
    private static let restingBar = CGRect(x: 16, y: 26, width: 509, height: 44)

    private func fit(
        _ bar: CGRect,
        occlusionFrames: [CGRect] = [],
        statusBarFrame: CGRect = .zero,
        width: CGFloat = duoPortraitWidth,
        safeTop: CGFloat = duoPortraitSafeTop,
        rightToLeft: Bool = false
    ) -> StatusBarRow {
        .fit(
            bar: bar,
            occlusionFrames: occlusionFrames,
            statusBarFrame: statusBarFrame,
            pageWidth: width,
            safeTop: safeTop,
            rowHeight: 44,
            topInset: 2,
            rightToLeft: rightToLeft
        )
    }

    /// The region is in the status bar's row, short of the clock: the bar's buttons are centred on it.
    @Test func theBarMovesUpBesideTheStatusBar() {
        let row = fit(Self.restingBar)
        #expect(row == StatusBarRow(lift: 58, leading: 16, trailing: 144))
        #expect(82 - row.lift + 2 + 22 == 48, "the buttons' centre is the region's")
    }

    @Test func theEndsFollowTheLayoutDirection() {
        let row = fit(Self.restingBar, rightToLeft: true)
        #expect(row.leading == 144 && row.trailing == 16)
    }

    /// Bars under the status bar (other iPhones, the iPad), and no safe area at the top (bars down the side).
    @Test func nothingMovesWhereTheSystemsBarIsUnderTheStatusBar() {
        #expect(fit(CGRect(x: 16, y: 62, width: 370, height: 44), width: 402, safeTop: 62) == .none)
        #expect(fit(CGRect(x: 0, y: 82, width: 669, height: 44)) == .none)
        #expect(fit(CGRect(x: 16, y: 26, width: 851, height: 44), width: 951, safeTop: 0) == .none)
        // Folded outer Duo (466 x 678 pt, vertical side bar, safeTop == 0).
        #expect(fit(CGRect(x: 16, y: 26, width: 350, height: 44), width: 466, safeTop: 0) == .none)
    }

    /// Not laid out yet, or a region the bar cannot stand in.
    @Test func anUnusableRegionMovesNothing() {
        #expect(fit(.zero) == .none)
        #expect(fit(CGRect(x: 0, y: 0, width: 500, height: 20)) == .none, "the row would start above the screen")
        #expect(fit(CGRect(x: 300, y: 26, width: 509, height: 44)) == .none, "past the page's edge")
        #expect(fit(CGRect(x: 16, y: 26, width: CGFloat.nan, height: 44)) == .none)
    }

    /// The bar never moves up past the screen's top.
    @Test(arguments: [24, 26, 40, 60, 81] as [CGFloat])
    func theLiftStaysWithinTheSafeArea(y: CGFloat) {
        let row = fit(CGRect(x: 16, y: y, width: 509, height: 44))
        #expect(row.lift >= 0 && row.lift <= 82)
    }

    @Test("Resting top-right occlusion band and camera cutout keep the exact 144 pt baseline")
    func restingOcclusionsPreserveBaseline() {
        let row = fit(
            Self.restingBar,
            occlusionFrames: [
                CGRect(x: 605, y: 29, width: 37, height: 37),   // camera cutout inside status bar
                CGRect(x: 525, y: 0, width: 144, height: 82),   // resting clock + battery band
            ],
            statusBarFrame: CGRect(x: 0, y: 0, width: 669, height: 2)
        )
        #expect(row == StatusBarRow(lift: 58, leading: 16, trailing: 144))
    }

    @Test("Dynamic Island Live Activity and screen recording expand trailing clearance and collapse cleanly")
    func liveActivityAndScreenRecordingExpansionAndCollapse() {
        // 1. Live Activity + screen recording: UIKit bar guide shrinks leftward (`maxX == 435`).
        let shrunkBar = fit(CGRect(x: 16, y: 26, width: 419, height: 44))
        #expect(shrunkBar == StatusBarRow(lift: 58, leading: 16, trailing: 234))

        // 2. Edge-anchored occlusion band expands leftward to 435 even if `bar` stays at resting 509 pt.
        let edgeOcclusionExpanded = fit(
            Self.restingBar,
            occlusionFrames: [CGRect(x: 435, y: 0, width: 234, height: 82)]
        )
        #expect(edgeOcclusionExpanded == StatusBarRow(lift: 58, leading: 16, trailing: 234))

        // 3. Detached floating system pills (clock `443..548`, recording dot `560..600`, Dynamic Island `605..646`)
        //    add `floatingOcclusionGap` (8 pt) so the capsule border never touches the clock digits.
        let floatingRecordingPills = fit(
            Self.restingBar,
            occlusionFrames: [
                CGRect(x: 443, y: 26, width: 105, height: 44),
                CGRect(x: 560, y: 28, width: 40, height: 40),
                CGRect(x: 605, y: 28, width: 41, height: 40),
            ]
        )
        #expect(floatingRecordingPills == StatusBarRow(lift: 58, leading: 16, trailing: 234))

        // 4. Recording stops while Live Activity remains (clock shifts right to `468..563`, island `577..646`).
        let liveActivityOnly = fit(
            Self.restingBar,
            occlusionFrames: [
                CGRect(x: 468, y: 26, width: 95, height: 44),
                CGRect(x: 577, y: 28, width: 69, height: 40),
            ]
        )
        #expect(liveActivityOnly == StatusBarRow(lift: 58, leading: 16, trailing: 209))

        // 5. Combined bar shrink + deeper occlusion takes the stricter clearance and quantizes subpixels upward.
        let combinedSubpixel = fit(
            CGRect(x: 16.2, y: 26, width: 444.5, height: 44),
            occlusionFrames: [CGRect(x: 434.4, y: 0, width: 234.6, height: 82)]
        )
        #expect(combinedSubpixel == StatusBarRow(lift: 58, leading: 17, trailing: 235))

        // 6. Defensive partial-width `statusBarFrame` also expands trailing clearance when deeper.
        let partialStatusBar = fit(
            Self.restingBar,
            statusBarFrame: CGRect(x: 450, y: 0, width: 219, height: 82)
        )
        #expect(partialStatusBar == StatusBarRow(lift: 58, leading: 16, trailing: 219))

        // 7. Full collapse back to resting state restores exact 144 pt trailing margin.
        let collapsed = fit(
            Self.restingBar,
            occlusionFrames: [CGRect(x: 525, y: 0, width: 144, height: 82)]
        )
        #expect(collapsed == StatusBarRow(lift: 58, leading: 16, trailing: 144))
    }

    @Test("RTL layout maps physical-left top occlusions to trailing clearance")
    func rtlTopLeftOcclusionMapsToTrailing() {
        // In RTL, the status bar and Dynamic Island occupy the physical left corner (0..234),
        // and the top bar sits to their right (`bar = (144, 26, 509, 44)` at rest).
        let rtlBar = CGRect(x: 144, y: 26, width: 509, height: 44)
        let expanded = fit(
            rtlBar,
            occlusionFrames: [CGRect(x: 0, y: 0, width: 234, height: 82)],
            rightToLeft: true
        )
        #expect(expanded == StatusBarRow(lift: 58, leading: 16, trailing: 234))

        // Floating pill on the physical left adds `floatingOcclusionGap`.
        let floating = fit(
            rtlBar,
            occlusionFrames: [CGRect(x: 121, y: 26, width: 105, height: 44)],
            rightToLeft: true
        )
        #expect(floating == StatusBarRow(lift: 58, leading: 16, trailing: 234))
    }

    @Test("Full-width, bottom-edge, center-straddling, and extreme rects are ignored or safely clamped")
    func outOfBandAndExtremeOcclusionsAreGuarded() {
        let guarded = fit(
            Self.restingBar,
            occlusionFrames: [
                CGRect(x: 0, y: 0, width: 669, height: 82),      // full-width horizontal band: ignored
                CGRect(x: 200, y: 10, width: 269, height: 60),   // center-straddling rect: ignored
                CGRect(x: 420, y: 920, width: 249, height: 31),  // bottom home-indicator area: ignored
                CGRect(x: 420, y: 120, width: 249, height: 60),  // below top safe area: ignored
            ],
            statusBarFrame: CGRect(x: 0, y: 0, width: 669, height: 82) // full-width horizontal status bar: ignored
        )
        #expect(guarded == StatusBarRow(lift: 58, leading: 16, trailing: 144))

        // Extreme right occlusion (width 430 < 65% of 669 = 434.85) is clamped to retain at least `minimumUsableWidth`.
        let clamped = fit(
            Self.restingBar,
            occlusionFrames: [CGRect(x: 239, y: 0, width: 430, height: 82)]
        )
        let retainedWidth = Self.duoPortraitWidth - clamped.leading - clamped.trailing
        #expect(retainedWidth >= StatusBarRow.minimumUsableWidth - 1)
        #expect(clamped.trailing > 144)
    }

    @MainActor @Test("Mounted ConversationCapsuleTopBar stops cleanly before status bar and preserves trailing buttons")
    func mountedTopCapsuleRespectsDynamicStatusBarRow() async throws {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)

        struct MeasuredFrames {
            var capsule: CGRect = .zero
            var info: CGRect = .zero
            var more: CGRect = .zero
        }

        func measure(row: StatusBarRow) async throws -> MeasuredFrames {
            final class FrameCapture { var frames = MeasuredFrames() }
            let capture = FrameCapture()

            let content = Color.clear
                .frame(width: Self.duoPortraitWidth, height: Self.duoPortraitHeight)
                .overlay(alignment: .top) {
                    ConversationCapsuleTopBar(compact: false) {
                        ConversationTopBarCircleButton(
                            symbol: Theme.Icon.sidebar,
                            label: "Show Sidebar",
                            size: Theme.Size.wellL,
                            font: Theme.Font.bodyStrong,
                            circleStyle: .glass,
                            action: {}
                        )
                    } leading: {
                        Circle()
                            .fill(Color.secondary.opacity(0.2))
                            .frame(width: Theme.Size.wellL, height: Theme.Size.wellL)
                    } center: {
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text("persona optimization long conversation title that truncates cleanly")
                                .font(Theme.Font.bodyStrong)
                                .lineLimit(1)
                                .truncationMode(.tail)
                            Text("Working… · Ubuntu · 62% · extra status metadata")
                                .font(Theme.Font.caption)
                                .lineLimit(1)
                                .truncationMode(.tail)
                        }
                        .fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    } trailing: {
                        HStack(spacing: Theme.Space.s) {
                            ConversationTopBarCircleButton(
                                symbol: Theme.Icon.info,
                                label: "Session Info",
                                id: "assistant-top-info",
                                action: {}
                            )
                            .onGeometryChange(for: CGRect.self) { $0.frame(in: .named("capsule-test-space")) } action: {
                                capture.frames.info = $0
                            }
                            ConversationTopBarCircleLabel(symbol: Theme.Icon.more)
                                .onGeometryChange(for: CGRect.self) { $0.frame(in: .named("capsule-test-space")) } action: {
                                    capture.frames.more = $0
                                }
                        }
                    }
                    .onGeometryChange(for: CGRect.self) { $0.frame(in: .named("capsule-test-space")) } action: {
                        capture.frames.capsule = $0
                    }
                    .modifier(StatusBarRowMargins(least: Theme.Space.m))
                    .padding(.top, AssistantTopBar.topInset)
                    .frame(maxWidth: .infinity, minHeight: AssistantTopBar.height, alignment: .top)
                }
                .coordinateSpace(.named("capsule-test-space"))
                .environment(\.statusBarRow, row)

            let window = UIWindow(windowScene: scene)
            window.frame = CGRect(x: 0, y: 0, width: Self.duoPortraitWidth, height: Self.duoPortraitHeight)
            let host = UIHostingController(rootView: content)
            window.rootViewController = host
            window.makeKeyAndVisible()
            defer { window.isHidden = true }

            for _ in 0..<8 {
                try await Task.sleep(for: .milliseconds(50))
                window.layoutIfNeeded()
            }
            return capture.frames
        }

        let restingRow = StatusBarRow(lift: 58, leading: 16, trailing: 144)
        let liveActivityRow = StatusBarRow(lift: 58, leading: 16, trailing: 209)
        let recordingRow = StatusBarRow(lift: 58, leading: 16, trailing: 234)

        let resting = try await measure(row: restingRow)
        let liveActivity = try await measure(row: liveActivityRow)
        let recording = try await measure(row: recordingRow)

        for (label, row, measured) in [
            ("resting", restingRow, resting),
            ("live-activity", liveActivityRow, liveActivity),
            ("recording+live-activity", recordingRow, recording),
        ] {
            let statusBarStart = Self.duoPortraitWidth - row.trailing
            #expect(measured.capsule.width > 200, "\(label): capsule missing or collapsed: \(measured.capsule)")
            #expect(measured.capsule.maxX <= statusBarStart + 1,
                    "\(label): capsule maxX (\(measured.capsule.maxX)) overlaps status bar start (\(statusBarStart))")
            #expect(measured.info.width >= 30, "\(label): info button clipped: \(measured.info)")
            #expect(measured.more.width >= 30, "\(label): more button clipped: \(measured.more)")
            #expect(measured.info.maxX <= measured.more.minX + 1, "\(label): info overlaps more")
            #expect(measured.more.maxX <= measured.capsule.maxX + 1, "\(label): more escapes capsule")
            #expect(measured.more.maxX <= statusBarStart + 1, "\(label): more overlaps status bar")
        }

        // Expanding status bar shrinks the capsule width monotonically so trailing buttons shift cleanly left.
        #expect(liveActivity.capsule.maxX < resting.capsule.maxX - 60)
        #expect(recording.capsule.maxX < liveActivity.capsule.maxX - 20)
    }

    @Observable final class ToggleModel {
        var enabled = true
        var latest = StatusBarRow.none
        var updates = 0
    }

    @MainActor @Test("readsStatusBarRow resets cleanly when disabled and publishes without feedback loops")
    func liveStatusBarRowReaderLifecycle() async throws {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)

        struct Harness: View {
            let state: ToggleModel
            var body: some View {
                Reader(state: state)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .readsStatusBarRow(enabled: state.enabled)
            }
        }

        struct Reader: View {
            let state: ToggleModel
            @Environment(\.statusBarRow) private var row
            var body: some View {
                Color.clear
                    .onChange(of: row, initial: true) { _, next in
                        state.latest = next
                        state.updates += 1
                    }
            }
        }

        let state = ToggleModel()
        let window = UIWindow(windowScene: scene)
        window.frame = scene.windows.first(where: { !$0.isHidden })?.bounds
            ?? CGRect(x: 0, y: 0, width: Self.duoPortraitWidth, height: Self.duoPortraitHeight)
        let host = UIHostingController(rootView: Harness(state: state))
        window.rootViewController = host
        window.makeKeyAndVisible()
        defer { window.isHidden = true }

        for _ in 0..<8 {
            try await Task.sleep(for: .milliseconds(50))
            window.layoutIfNeeded()
        }
        let settledUpdates = state.updates
        #expect(settledUpdates >= 1 && settledUpdates <= 4,
                "expected coalesced initial publish with zero feedback loops, got \(settledUpdates)")

        // On unfolded iPhone Duo upright (phone idiom, regular width portrait with top safe area), `lift` and
        // `trailing` are > 0; on iPad, folded outer Duo, landscape, and standard iPhone, `StatusBarRow` stays `.none`.
        if UIDevice.current.userInterfaceIdiom == .phone,
           window.bounds.width >= 600,
           window.bounds.height > window.bounds.width,
           host.view.safeAreaInsets.top > 0 {
            #if compiler(>=6.4)
            if #available(iOS 27.1, *) {
                #expect(state.latest.lift > 0)
                #expect(state.latest.trailing >= 100)
            }
            #endif
        } else {
            #expect(state.latest == .none)
        }

        // Additional layout passes without geometry changes must not re-publish (P7).
        for _ in 0..<4 {
            host.view.setNeedsLayout()
            window.layoutIfNeeded()
            try await Task.sleep(for: .milliseconds(40))
        }
        #expect(state.updates == settledUpdates, "steady-state layout passes must not trigger redundant updates")

        // Disabling resets to `.none` immediately with no stale posture bleed.
        state.enabled = false
        for _ in 0..<4 {
            try await Task.sleep(for: .milliseconds(40))
            window.layoutIfNeeded()
        }
        #expect(state.latest == .none)
    }
}
