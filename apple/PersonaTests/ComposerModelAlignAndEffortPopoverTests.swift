#if os(iOS)
import BeautifulUI
import Foundation
import Observation
import PersonaModuleAPI
import PersonaWire
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// Regression tests for:
/// 1. Expanded `ShellComposerBar` model button flush-left alignment beside `+` (default & Chats First, compact & regular)
///    and collapsed single-line hiding of the model button.
/// 2. Non-modal `PhoneEffortPanel` presentation anchored cleanly above the composer card with 0 pt composer/model-button
///    displacement across open, cancel, apply, and outside-tap dismissal.
@MainActor @Suite(.serialized) struct ComposerModelAlignAndEffortPopoverTests {
    @MainActor @Observable final class HostState {
        var text = ""
        var selection: TextSelection?
        var focused = false
        var selectedEffort = "high"
        var appliedEfforts: [String] = []
    }

    private struct StaticModes: View, Equatable {
        nonisolated static func == (_: Self, _: Self) -> Bool { true }
        var body: some View {
            Button("Gemini 4 Neon") {}
        }
    }

    private struct HostedComposer: View {
        @Bindable var state: HostState
        var phoneComposer: Bool
        var regularWidth: Bool
        var includeEffortChoice: Bool
        var compactModelVariant: Bool = false
        var showStop: Bool = true
        var placeholder: String = "Add a note (queued)"
        var modelTitle: SessionModes.ComposerTitle = SessionModes.composerTitle(model: "Gemini 4 Neon", effort: "High")!
        var colorScheme: ColorScheme = .light

        private var placement: UIPlacementProjection? {
            guard compactModelVariant else { return nil }
            let entry = UIPlacementEntry(
                id: ComposerActionPlacement.model.id,
                binding: .init(hosts: ["ios"]),
                visibility: .pinned,
                variant: ComposerModelVariant.compact.id
            )
            let base = UIPlacementBucket(scope: .init("global"), regionId: ComposerActionPlacement.region.id, entries: [entry])
            let phone = UIPlacementBucket(scope: .init("ios:compact"), regionId: ComposerActionPlacement.region.id, entries: [entry])
            return UIPlacementProjection(
                layout: .init(baseline: [base], overrides: [phone]),
                recommendation: .init(baseline: [base]),
                scope: .iPhone,
                region: ComposerActionPlacement.region
            )
        }

        private var effortChoice: PhoneEffortChoice? {
            guard includeEffortChoice else { return nil }
            let options = [
                SessionModes.Option(id: "low", title: "Low", detail: "", symbol: Theme.Icon.effort),
                SessionModes.Option(id: "medium", title: "Medium", detail: "", symbol: Theme.Icon.effort),
                SessionModes.Option(id: "high", title: "High", detail: "", symbol: Theme.Icon.effort),
                SessionModes.Option(id: "xhigh", title: "Extra High", detail: "", symbol: Theme.Icon.effort),
            ]
            return PhoneEffortChoice(owner: "session-test", options: options, selected: state.selectedEffort) { next in
                state.selectedEffort = next
                state.appliedEfforts.append(next)
            }
        }

        var body: some View {
            VStack(spacing: 0) {
                Color.clear.frame(maxHeight: .infinity)
                ShellComposerBar(
                    placeholder: placeholder,
                    text: $state.text,
                    selection: $state.selection,
                    focused: $state.focused,
                    canSend: !state.text.isEmpty,
                    stop: showStop ? {} : nil,
                    modesTitle: modelTitle,
                    modesDisclosure: true,
                    send: {},
                    attach: { EmptyView() },
                    modes: { StaticModes() }
                )
                .environment(\.phoneChatComposer, phoneComposer)
                .environment(\.phoneEffortChoice, effortChoice)
                .environment(\.composerPlacement, placement)
                .padding(.horizontal, phoneComposer ? Theme.PhoneChats.inset : Theme.Space.m)
                .padding(.bottom, Theme.Space.m)
            }
            .background(Theme.pageBackground)
            .environment(\.horizontalSizeClass, regularWidth ? .regular : .compact)
            .environment(\.colorScheme, colorScheme)
        }
    }

    // MARK: - Requirement 1: Flush-left model alignment when expanded, hidden when collapsed

    @Test func expandedComposerAlignsModelButtonFlushLeftBesidePlusAcrossLayoutsAndWidths() async throws {
        try await withAutomationEnabled {
            let cases: [(label: String, phone: Bool, regular: Bool, width: CGFloat, scheme: ColorScheme)] = [
                ("default-compact-light", false, false, 390, .light),
                ("default-compact-dark", false, false, 390, .dark),
                ("phone-compact-light", true, false, 390, .light),
                ("phone-compact-dark", true, false, 390, .dark),
                ("regular-duo-portrait-light", false, true, 669, .light),
                ("regular-ipad-light", false, true, 760, .light),
            ]

            for item in cases {
                let state = HostState()
                state.focused = true
                let view = HostedComposer(
                    state: state,
                    phoneComposer: item.phone,
                    regularWidth: item.regular,
                    includeEffortChoice: item.phone,
                    colorScheme: item.scheme
                )
                let (window, restore) = try makeWindow(view: view, width: item.width, height: 420, scheme: item.scheme)
                defer { teardown(window, restore: restore) }

                let frames = try await waitForElements(
                    ["shell-composer-add", "shell-composer-modes", "shell-composer-mic", "shell-composer-stop"],
                    in: window
                )
                let plus = try #require(frames["shell-composer-add"], "\(item.label): missing plus")
                let modes = try #require(frames["shell-composer-modes"], "\(item.label): missing modes")
                let mic = try #require(frames["shell-composer-mic"], "\(item.label): missing mic")
                let stop = try #require(frames["shell-composer-stop"], "\(item.label): missing stop")

                // 44 pt minimum tap targets preserved.
                #expect(plus.height >= Theme.Size.tapTarget - 1, "\(item.label): plus height \(plus.height)")
                #expect(modes.height >= Theme.Size.tapTarget - 1, "\(item.label): modes height \(modes.height)")
                #expect(mic.height >= Theme.Size.tapTarget - 1, "\(item.label): mic height \(mic.height)")

                // Horizontal ordering: + | model | ... | mic | stop.
                #expect(plus.maxX <= modes.minX + 0.5, "\(item.label): modes overlapped plus (\(plus.maxX) vs \(modes.minX))")
                #expect(modes.maxX <= mic.minX + 0.5, "\(item.label): modes overlapped mic (\(modes.maxX) vs \(mic.minX))")
                #expect(mic.maxX <= stop.minX + 0.5, "\(item.label): mic overlapped stop")

                // Model sits immediately next to + (Theme.Space.xs = 4 pt), eliminating the old 16+ pt rowGap void.
                let plusToModesGap = modes.minX - plus.maxX
                #expect(plusToModesGap <= Theme.Space.xs + 1.5,
                        "\(item.label): gap from + to model (\(plusToModesGap) pt) exceeded compact Theme.Space.xs")

                // Trailing controls stay flush right with clear separation from the left-aligned model button.
                let modesToMicGap = mic.minX - modes.maxX
                #expect(modesToMicGap > plusToModesGap + Theme.Space.s,
                        "\(item.label): model should sit flush-left beside + rather than near mic (leftGap=\(plusToModesGap), rightGap=\(modesToMicGap))")

                // Shared horizontal row baseline.
                #expect(abs(plus.midY - modes.midY) <= 1.5, "\(item.label): baseline mismatch plus(\(plus.midY)) vs modes(\(modes.midY))")
                #expect(abs(modes.midY - mic.midY) <= 1.5, "\(item.label): baseline mismatch modes(\(modes.midY)) vs mic(\(mic.midY))")

                saveShotIfRequested(window, name: "composer-expanded-\(item.label)")
            }
        }
    }

    @Test func expandedComposerHandlesNarrowWidthAndCompactModelVariantWithoutClippingTrailingControls() async throws {
        try await withAutomationEnabled {
            // 1. Narrow cover-screen width (290 pt) with full title shrinks model label cleanly while protecting mic & stop.
            let narrowState = HostState()
            narrowState.focused = true
            let narrowView = HostedComposer(
                state: narrowState,
                phoneComposer: true,
                regularWidth: false,
                includeEffortChoice: true,
                colorScheme: .light
            )
            let (narrowWin, restoreNarrow) = try makeWindow(view: narrowView, width: 290, height: 360, scheme: .light)
            defer { teardown(narrowWin, restore: restoreNarrow) }

            let narrowFrames = try await waitForElements(
                ["shell-composer-add", "shell-composer-modes", "shell-composer-mic", "shell-composer-stop"],
                in: narrowWin
            )
            let plus = try #require(narrowFrames["shell-composer-add"])
            let modes = try #require(narrowFrames["shell-composer-modes"])
            let mic = try #require(narrowFrames["shell-composer-mic"])
            let stop = try #require(narrowFrames["shell-composer-stop"])
            #expect(modes.minX - plus.maxX <= Theme.Space.xs + 1.5)
            #expect(modes.maxX <= mic.minX - Theme.Space.xs + 1.5,
                    "narrow modes (\(modes.maxX)) must leave room before mic (\(mic.minX))")
            #expect(mic.width >= Theme.Size.tapTarget - 1)
            #expect(stop.width >= Theme.Size.tapTarget - 1)

            // 2. Compact icon-only model variant stays flush left next to + with 44 pt tap target.
            let compactState = HostState()
            compactState.focused = true
            let compactView = HostedComposer(
                state: compactState,
                phoneComposer: false,
                regularWidth: false,
                includeEffortChoice: false,
                compactModelVariant: true,
                colorScheme: .light
            )
            let (compactWin, restoreCompact) = try makeWindow(view: compactView, width: 390, height: 360, scheme: .light)
            defer { teardown(compactWin, restore: restoreCompact) }

            let compactFrames = try await waitForElements(
                ["shell-composer-add", "shell-composer-modes", "shell-composer-mic"],
                in: compactWin
            )
            let cPlus = try #require(compactFrames["shell-composer-add"])
            let cModes = try #require(compactFrames["shell-composer-modes"])
            let cMic = try #require(compactFrames["shell-composer-mic"])
            #expect(cModes.minX - cPlus.maxX <= Theme.Space.xs + 1.5)
            #expect(cModes.width >= Theme.Size.tapTarget - 1 && cModes.height >= Theme.Size.tapTarget - 1)
            #expect(cMic.minX - cModes.maxX > Theme.Space.xl)
        }
    }

    @Test func collapsedComposerHidesModelButtonOnCompactAndRegularWidths() async throws {
        try await withAutomationEnabled {
            let cases: [(label: String, phone: Bool, regular: Bool, width: CGFloat)] = [
                ("collapsed-default-compact", false, false, 390),
                ("collapsed-phone-compact", true, false, 390),
                ("collapsed-regular-duo", false, true, 669),
            ]
            for item in cases {
                let state = HostState()
                state.focused = false
                state.text = ""
                let view = HostedComposer(
                    state: state,
                    phoneComposer: item.phone,
                    regularWidth: item.regular,
                    includeEffortChoice: item.phone,
                    showStop: false
                )
                let (window, restore) = try makeWindow(view: view, width: item.width, height: 320, scheme: .light)
                defer { teardown(window, restore: restore) }

                let frames = try await waitForElements(["shell-composer-add", "shell-composer-mic"], in: window)
                #expect(frames["shell-composer-add"] != nil, "\(item.label): missing plus")
                #expect(frames["shell-composer-mic"] != nil, "\(item.label): missing mic")
                let modesPresent = elementFrame(id: "shell-composer-modes", in: window) != nil
                #expect(!modesPresent, "\(item.label): collapsed composer must hide the model button")

                saveShotIfRequested(window, name: "composer-\(item.label)")
            }
        }
    }

    // MARK: - Requirement 2: PhoneEffortPanel geometry & zero-jump open/dismiss

    @Test func phoneEffortPopoverGeometryAlwaysClearsComposerCardAndSafeArea() {
        let window = CGRect(x: 0, y: 0, width: 393, height: 852)
        let safe = UIEdgeInsets(top: 59, left: 0, bottom: 34, right: 0)
        // Composer card docked above keyboard.
        let card = CGRect(x: 12, y: 410, width: 369, height: 108)
        let trigger = CGRect(x: 60, y: 468, width: 150, height: 44)

        let frame = PhoneEffortPopoverGeometry.panelFrame(
            windowBounds: window,
            safeAreaInsets: safe,
            cardFrame: card,
            triggerFrame: trigger,
            preferredWidth: Theme.Size.box280,
            fittedHeight: 204,
            edgeMargin: Theme.Space.m,
            verticalGap: Theme.Space.s
        )
        #expect(frame.maxY <= card.minY - Theme.Space.s + 0.5, "panel must float strictly above composer card (maxY=\(frame.maxY), card.minY=\(card.minY))")
        #expect(frame.minY >= safe.top + Theme.Space.m - 0.5, "panel must stay below top safe area")
        #expect(frame.minX >= safe.left + Theme.Space.m - 0.5)
        #expect(frame.maxX <= window.maxX - safe.right - Theme.Space.m + 0.5)
        #expect(frame.width == Theme.Size.box280)
        #expect(frame.height == 204)

        // Tight vertical space above card (>= minimumUsableHeight) stays above card and enables scrolling.
        let tightCard = CGRect(x: 12, y: 220, width: 369, height: 108)
        let tight = PhoneEffortPopoverGeometry.placement(
            windowBounds: window,
            safeAreaInsets: safe,
            cardFrame: tightCard,
            triggerFrame: trigger,
            preferredWidth: Theme.Size.box280,
            fittedHeight: 240,
            edgeMargin: Theme.Space.m,
            verticalGap: Theme.Space.s
        )
        #expect(tight.frame.minY >= safe.top + Theme.Space.m - 0.5)
        #expect(tight.frame.maxY <= tightCard.minY - Theme.Space.s + 0.5)
        #expect(tight.frame.height >= Theme.Size.box120)
        #expect(tight.scrollsVertically, "constrained height must enable vertical scrolling so Cancel/Apply stay reachable")

        // Extreme constrained viewport (e.g. compact landscape with tall draft leaving < minimumUsableHeight above card)
        // falls back to a usable scrollable frame inside the safe vertical band instead of collapsing to 0 pt.
        let extremeCard = CGRect(x: 12, y: 120, width: 369, height: 108)
        let extreme = PhoneEffortPopoverGeometry.placement(
            windowBounds: CGRect(x: 0, y: 0, width: 667, height: 375),
            safeAreaInsets: UIEdgeInsets(top: 20, left: 0, bottom: 20, right: 0),
            cardFrame: extremeCard,
            triggerFrame: trigger,
            preferredWidth: Theme.Size.box280,
            fittedHeight: 220,
            edgeMargin: Theme.Space.m,
            verticalGap: Theme.Space.s
        )
        #expect(extreme.frame.height >= Theme.Size.box120, "panel must never collapse to unusable height (\(extreme.frame.height))")
        #expect(extreme.frame.minY >= 20 + Theme.Space.m - 0.5)
        #expect(extreme.frame.maxY <= 375 - 20 - Theme.Space.m + 0.5)
    }

    @Test func phoneEffortPanelOpenCancelApplyAndOutsideTapKeepComposerAndBaselineStable() async throws {
        try await withAutomationEnabled {
            for scheme in [ColorScheme.light, ColorScheme.dark] {
                let state = HostState()
                state.focused = true
                let view = HostedComposer(
                    state: state,
                    phoneComposer: true,
                    regularWidth: false,
                    includeEffortChoice: true,
                    showStop: true,
                    placeholder: "补充说明（会排队发送）",
                    modelTitle: SessionModes.composerTitle(model: "Gemini 4 Neon", effort: "高")!,
                    colorScheme: scheme
                )
                let (window, restore) = try makeWindow(view: view, width: 390, height: 680, scheme: scheme)
                defer { teardown(window, restore: restore) }

                _ = try await waitForElements(
                    ["shell-composer-add", "shell-composer-modes", "shell-composer-mic", "shell-composer-stop"],
                    in: window
                )
                let field = try #require(findComposerTextView(in: window))
                // Wait for initial focus / keyboard presentation to settle completely before measuring baseline frames.
                try await waitUntil("composer text view became first responder") {
                    window.layoutIfNeeded()
                    return field.isFirstResponder
                }
                try await waitForStableFrame(of: field, in: window)

                let fieldFrameBefore = field.convert(field.bounds, to: window)
                let modesView = try #require(findMenuIslandView(in: window))
                let modesFrameBefore = modesView.convert(modesView.bounds, to: window)
                let modesAxBefore = try #require(elementFrame(id: "shell-composer-modes", in: window))

                // 1. Open PhoneEffortPanel by tapping the model button.
                try await activateButton("shell-composer-modes", in: window)
                let panelElements = try await waitForElements(
                    ["composer-effort-menu", "composer-effort-slider", "composer-effort-cancel", "composer-effort-apply"],
                    in: window
                )
                // Wait for entrance fade animation (180 ms) to settle so screenshot captures full opacity.
                try await Task.sleep(for: .milliseconds(260))
                window.layoutIfNeeded()

                let cancelFrame = try #require(panelElements["composer-effort-cancel"])
                let menuFrame = try #require(panelElements["composer-effort-menu"])
                let fieldFrameOpen = field.convert(field.bounds, to: window)
                let modesFrameOpen = modesView.convert(modesView.bounds, to: window)

                // Panel floats strictly above the text input line (never covers the composer text row).
                #expect(cancelFrame.maxY <= fieldFrameOpen.minY,
                        "PhoneEffortPanel (\(cancelFrame.maxY)) must stay strictly above the composer text input line (\(fieldFrameOpen.minY))")
                #expect(menuFrame.minY >= window.safeAreaInsets.top,
                        "PhoneEffortPanel top (\(menuFrame.minY)) must not clip above window safe area")

                // Composer text field and model button moved 0 pt when opening, and first responder stayed intact.
                #expect(field.isFirstResponder, "opening PhoneEffortPanel must not drop keyboard focus")
                #expect(abs(fieldFrameOpen.minY - fieldFrameBefore.minY) <= 0.5,
                        "composer text field jumped on open (\(fieldFrameBefore.minY) -> \(fieldFrameOpen.minY))")
                #expect(abs(modesFrameOpen.midY - modesFrameBefore.midY) <= 0.5,
                        "model button baseline shifted on open (\(modesFrameBefore.midY) -> \(modesFrameOpen.midY))")
                #expect(modesView.alpha > 0.99 && !modesView.isHidden,
                        "model button must remain visible while PhoneEffortPanel is open")

                saveShotIfRequested(window, name: "effort-panel-open-\(scheme == .dark ? "dark" : "light")")

                // 2. Dismiss via Cancel and sample frames continuously through the entire dismissal window (400 ms).
                try await activateButton("composer-effort-cancel", in: window)
                for sampleIndex in 0..<20 {
                    window.layoutIfNeeded()
                    let liveField = field.convert(field.bounds, to: window)
                    let liveModes = modesView.convert(modesView.bounds, to: window)
                    #expect(field.isFirstResponder, "sample \(sampleIndex): dismissing PhoneEffortPanel dropped focus")
                    #expect(abs(liveField.minY - fieldFrameBefore.minY) <= 0.5,
                            "sample \(sampleIndex): composer field jumped during dismiss (\(fieldFrameBefore.minY) -> \(liveField.minY))")
                    #expect(abs(liveModes.midY - modesFrameBefore.midY) <= 0.5,
                            "sample \(sampleIndex): model button baseline dropped during dismiss (\(modesFrameBefore.midY) -> \(liveModes.midY))")
                    #expect(modesView.alpha > 0.99 && !modesView.isHidden,
                            "sample \(sampleIndex): model button vanished during dismiss")
                    try await Task.sleep(for: .milliseconds(20))
                }
                #expect(elementFrame(id: "composer-effort-cancel", in: window) == nil,
                        "PhoneEffortPanel must be dismissed after tapping Cancel")

                // Verify accessibility frame of model button returned identically on baseline.
                let modesAxAfter = try #require(elementFrame(id: "shell-composer-modes", in: window))
                #expect(abs(modesAxAfter.midY - modesAxBefore.midY) <= 1.0,
                        "model button AX midY shifted after dismiss (\(modesAxBefore.midY) -> \(modesAxAfter.midY))")

                saveShotIfRequested(window, name: "effort-panel-closed-\(scheme == .dark ? "dark" : "light")")

                // 3. Re-open, move the UISlider to "xhigh", tap Apply, and assert the new effort is applied with 0 pt shift.
                try await activateButton("shell-composer-modes", in: window)
                _ = try await waitForElements(["composer-effort-slider", "composer-effort-apply"], in: window)
                let applyOverlay = try #require(
                    window.rootViewController?.view.subviews.last { $0 is PhoneEffortOverlayContainer } as? PhoneEffortOverlayContainer
                )
                let applyPanelView = try #require(applyOverlay.panelView)
                let uiSlider = try #require(findView(ofType: UISlider.self, in: applyPanelView))
                uiSlider.setValue(3, animated: false)
                uiSlider.sendActions(for: .valueChanged)
                try await waitUntil("effort preview updated to Extra High and Apply enabled") {
                    window.layoutIfNeeded()
                    let preview = self.findAccessibilityElement(id: "composer-effort-preview", in: window)
                    let applyEnabled = RuntimeCLI.elements(matching: ["id": "composer-effort-apply"]).first {
                        RuntimeCLI.view(of: $0.object)?.window === window
                    }?.traits.contains(.notEnabled) == false
                    return (preview?.accessibilityLabel == "Extra High" || preview?.accessibilityValue == "Extra High") && applyEnabled
                }
                try await activateButton("composer-effort-apply", in: window)
                try await waitUntil("Apply dismissed PhoneEffortPanel and recorded choice") {
                    self.elementFrame(id: "composer-effort-apply", in: window) == nil && state.selectedEffort == "xhigh"
                }
                #expect(state.appliedEfforts == ["xhigh"], "Apply must invoke choice.apply with the selected slider level")
                let fieldAfterApply = field.convert(field.bounds, to: window)
                let modesAfterApply = modesView.convert(modesView.bounds, to: window)
                #expect(abs(fieldAfterApply.minY - fieldFrameBefore.minY) <= 0.5)
                #expect(abs(modesAfterApply.midY - modesFrameBefore.midY) <= 0.5)

                // 4. Re-open and exercise real outside-tap vs inside-panel hit testing & dismissal through PhoneEffortOverlayContainer.
                try await activateButton("shell-composer-modes", in: window)
                _ = try await waitForElements(["composer-effort-cancel"], in: window)
                let overlay = try #require(
                    window.rootViewController?.view.subviews.last { $0 is PhoneEffortOverlayContainer } as? PhoneEffortOverlayContainer
                )
                let panelView = try #require(overlay.panelView)
                let insidePoint = CGPoint(x: panelView.frame.midX, y: panelView.frame.midY)
                let outsidePoint = CGPoint(x: overlay.bounds.minX + 4, y: overlay.bounds.minY + 4)
                #expect(overlay.hitTest(insidePoint, with: nil) !== overlay, "touches inside panel must forward to panel controls")
                #expect(overlay.hitTest(outsidePoint, with: nil) === overlay, "touches outside panel must land on overlay backdrop")
                #expect(!overlay.dismissIfOutside(insidePoint), "touch inside panel must not dismiss")
                #expect(elementFrame(id: "composer-effort-cancel", in: window) != nil, "panel stays open after inside touch")
                #expect(overlay.dismissIfOutside(outsidePoint), "touch outside panel must dismiss")
                try await waitUntil("PhoneEffortPanel dismissed via outside tap") {
                    self.elementFrame(id: "composer-effort-cancel", in: window) == nil
                }
                let fieldAfterOutsideTap = field.convert(field.bounds, to: window)
                let modesAfterOutsideTap = modesView.convert(modesView.bounds, to: window)
                #expect(abs(fieldAfterOutsideTap.minY - fieldFrameBefore.minY) <= 0.5)
                #expect(abs(modesAfterOutsideTap.midY - modesFrameBefore.midY) <= 0.5)

                // 5. Re-open and dismiss via VoiceOver escape with 0 pt displacement.
                try await activateButton("shell-composer-modes", in: window)
                _ = try await waitForElements(["composer-effort-cancel"], in: window)
                let escapeOverlay = try #require(
                    window.rootViewController?.view.subviews.last { $0 is PhoneEffortOverlayContainer } as? PhoneEffortOverlayContainer
                )
                #expect(escapeOverlay.accessibilityPerformEscape())
                try await waitUntil("PhoneEffortPanel dismissed via VoiceOver escape") {
                    self.elementFrame(id: "composer-effort-cancel", in: window) == nil
                }
                let fieldAfterEscape = field.convert(field.bounds, to: window)
                let modesAfterEscape = modesView.convert(modesView.bounds, to: window)
                #expect(abs(fieldAfterEscape.minY - fieldFrameBefore.minY) <= 0.5)
                #expect(abs(modesAfterEscape.midY - modesFrameBefore.midY) <= 0.5)
            }
        }
    }

    private func waitForStableFrame(of view: UIView, in window: UIWindow) async throws {
        var last = CGRect.null
        var stableSamples = 0
        let deadline = ContinuousClock.now + .seconds(2)
        while ContinuousClock.now < deadline {
            window.layoutIfNeeded()
            let current = view.convert(view.bounds, to: window)
            if abs(current.minY - last.minY) <= 0.25 && abs(current.height - last.height) <= 0.25 {
                stableSamples += 1
                if stableSamples >= 8 { return }
            } else {
                stableSamples = 0
                last = current
            }
            try await Task.sleep(for: .milliseconds(25))
        }
    }

    // MARK: - Helpers

    private func makeWindow<V: View>(
        view: V,
        width: CGFloat,
        height: CGFloat,
        scheme: ColorScheme
    ) throws -> (UIWindow, () -> Void) {
        let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
        let scene = try #require(scenes.first { $0.activationState == .foregroundActive } ?? scenes.first)
        let previousKey = scene.keyWindow
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: width, height: height)
        window.overrideUserInterfaceStyle = scheme == .dark ? .dark : .light
        let host = UIHostingController(rootView: view)
        host.overrideUserInterfaceStyle = scheme == .dark ? .dark : .light
        window.rootViewController = host
        window.makeKeyAndVisible()
        window.layoutIfNeeded()
        return (window, {
            let wasKey = window.isKeyWindow
            window.isHidden = true
            window.rootViewController = nil
            if wasKey { previousKey?.makeKey() }
        })
    }

    private func teardown(_ window: UIWindow, restore: () -> Void) {
        restore()
        _ = window
    }

    private func waitForElements(_ ids: [String], in window: UIWindow) async throws -> [String: CGRect] {
        var found: [String: CGRect] = [:]
        try await waitUntil("Missing elements \(ids)") {
            window.layoutIfNeeded()
            found = [:]
            for id in ids {
                if let frame = self.elementFrame(id: id, in: window) {
                    found[id] = frame
                }
            }
            return found.count == ids.count
        }
        return found
    }

    private func elementFrame(id: String, in window: UIWindow) -> CGRect? {
        let matches = RuntimeCLI.elements(matching: ["id": id]).filter { element in
            guard let view = RuntimeCLI.view(of: element.object) else { return false }
            return view.window === window
        }
        guard let first = matches.first else { return nil }
        return first.frame
    }

    private func findAccessibilityElement(id: String, in window: UIWindow) -> NSObject? {
        RuntimeCLI.elements(matching: ["id": id]).first { element in
            guard let view = RuntimeCLI.view(of: element.object) else { return false }
            return view.window === window
        }?.object
    }

    private func activateButton(_ id: String, in window: UIWindow) async throws {
        var control: NSObject?
        try await waitUntil("Missing button \(id)") {
            window.layoutIfNeeded()
            control = RuntimeCLI.elements(matching: ["id": id, "trait": "button"]).first { element in
                guard let view = RuntimeCLI.view(of: element.object) else { return false }
                return view.window === window && !element.traits.contains(.notEnabled)
            }?.object
            return control != nil
        }
        let target = try #require(control)
        try #require(target.accessibilityActivate(), "Failed to activate \(id)")
    }

    private func waitUntil(_ reason: String, until condition: () -> Bool) async throws {
        let deadline = ContinuousClock.now + .seconds(3)
        while !condition() {
            if ContinuousClock.now >= deadline {
                Issue.record("Timed out: \(reason)")
                return
            }
            try await Task.sleep(for: .milliseconds(25))
        }
    }

    private func findComposerTextView(in view: UIView) -> ComposerTextView? {
        findView(ofType: ComposerTextView.self, in: view)
    }

    private func findView<T: UIView>(ofType type: T.Type, in view: UIView) -> T? {
        if let match = view as? T { return match }
        for subview in view.subviews {
            if let found = findView(ofType: type, in: subview) { return found }
        }
        return nil
    }

    private func findMenuIslandView(in view: UIView) -> UIView? {
        if let vc = view.next as? MenuIslandController { return vc.view }
        for subview in view.subviews {
            if let found = findMenuIslandView(in: subview) { return found }
        }
        return nil
    }

    private func saveShotIfRequested(_ window: UIWindow, name: String) {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_COMPOSER_SHOTS"], !dir.isEmpty else { return }
        window.layoutIfNeeded()
        let image = UIGraphicsImageRenderer(bounds: window.bounds).image { _ in
            window.drawHierarchy(in: window.bounds, afterScreenUpdates: true)
        }
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        try? image.pngData()?.write(to: URL(fileURLWithPath: "\(dir)/\(name).png"))
    }

    private func withAutomationEnabled(_ body: () async throws -> Void) async throws {
        let handle = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        let setSym = try #require(dlsym(handle, "_AXSSetAutomationEnabled"))
        let getSym = try #require(dlsym(handle, "_AXSAutomationEnabled"))
        typealias SetFn = @convention(c) (Int32) -> Void
        typealias GetFn = @convention(c) () -> Int32
        let set = unsafeBitCast(setSym, to: SetFn.self)
        let get = unsafeBitCast(getSym, to: GetFn.self)
        let wasEnabled = get() != 0
        if !wasEnabled { set(1) }
        defer { if !wasEnabled { set(0) } }
        try await body()
    }
}
#endif
