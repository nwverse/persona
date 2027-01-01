import SwiftUI
import Testing
@testable import Persona

@Suite("Duo Folded Codex Overlay Drawer")
struct DuoFoldedCodexDrawerTests {
    @Test("Activation gate activates strictly on iPhone Duo folded cover screen")
    func activationGateStrictPostureScoping() {
        // Folded iPhone Duo cover screen (trailing rail and 180-degree rotated leading rail).
        #expect(DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: 466
        ))
        #expect(DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: .leading,
            windowWidth: 466
        ))
        #expect(DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: nil
        ))

        // Unfolded iPhone Duo portrait: regular width, no vertical side-bar edge, width 669 pt.
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: false,
            railEdge: nil,
            windowWidth: 669
        ))

        // Unfolded iPhone Duo landscape: regular width, trailing/leading side-bar edge, width 951 pt.
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: false,
            railEdge: .trailing,
            windowWidth: 951
        ))
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: false,
            railEdge: .leading,
            windowWidth: 951
        ))

        // Ordinary iPhone (portrait compact and Max landscape regular): no vertical side-bar edge.
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: nil,
            windowWidth: 393
        ))
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: false,
            railEdge: nil,
            windowWidth: 852
        ))

        // iPad (full screen and compact Slide Over): never active.
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: false,
            isCompactWidth: false,
            railEdge: nil,
            windowWidth: 1024
        ))
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: false,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: 375
        ))

        // Boundary and invalid widths never activate.
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: Theme.Shell.outerDisplayWidest
        ))
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: 0
        ))
        #expect(!DuoFoldedCodexDrawerLayout.isActive(
            isPhone: true,
            isCompactWidth: true,
            railEdge: .trailing,
            windowWidth: .nan
        ))
    }

    @Test("Right rail morphing curves prevent double buttons and respect Reduce Motion")
    func railMorphingCurvesAndReduceMotion() {
        // Resting closed state: closed rail at full opacity, open rail invisible, zero blur.
        #expect(DuoFoldedCodexDrawerLayout.railMode(progress: 0) == .closed)
        #expect(DuoFoldedCodexDrawerLayout.closedRailOpacity(progress: 0) == 1)
        #expect(DuoFoldedCodexDrawerLayout.openRailOpacity(progress: 0) == 0)
        #expect(DuoFoldedCodexDrawerLayout.pageBlurRadius(progress: 0, reduceMotion: false) == 0)

        // Resting open state: closed rail gone, open rail full opacity, blur at full token radius.
        #expect(DuoFoldedCodexDrawerLayout.railMode(progress: 1) == .open)
        #expect(DuoFoldedCodexDrawerLayout.closedRailOpacity(progress: 1) == 0)
        #expect(DuoFoldedCodexDrawerLayout.openRailOpacity(progress: 1) == 1)
        #expect(DuoFoldedCodexDrawerLayout.pageBlurRadius(progress: 1, reduceMotion: false) == Theme.Shell.codexDrawerBlur)

        // Mid-transition cross-fade never shows both rails at full opacity.
        let midClosed = DuoFoldedCodexDrawerLayout.closedRailOpacity(progress: 0.5)
        let midOpen = DuoFoldedCodexDrawerLayout.openRailOpacity(progress: 0.5)
        #expect(midClosed > 0 && midClosed < 0.5)
        #expect(midOpen > 0 && midOpen < 0.6)

        // Clamping out-of-range progress values.
        #expect(DuoFoldedCodexDrawerLayout.closedRailOpacity(progress: -0.5) == 1)
        #expect(DuoFoldedCodexDrawerLayout.openRailOpacity(progress: 1.5) == 1)

        // Reduce Motion disables scale and blur animations.
        #expect(DuoFoldedCodexDrawerLayout.closedRailScale(progress: 0.5, reduceMotion: true) == 1)
        #expect(DuoFoldedCodexDrawerLayout.openRailScale(progress: 0.5, reduceMotion: true) == 1)
        #expect(DuoFoldedCodexDrawerLayout.pageBlurRadius(progress: 1, reduceMotion: true) == 0)
        #expect(DuoFoldedCodexDrawerLayout.openRailScale(progress: 0, reduceMotion: false) < 1)
        #expect(DuoFoldedCodexDrawerLayout.openRailScale(progress: 1, reduceMotion: false) == 1)
    }

    @Test("Right rail column geometry clears cover screen status bar ring")
    func railGeometryClearsStatusBarRing() {
        let safeInset: CGFloat = 84
        let columnWidth = DuoFoldedCodexDrawerLayout.railColumnWidth(inset: safeInset)
        let outerPad = DuoFoldedCodexDrawerLayout.railOuterPadding(inset: safeInset)
        let topClearance = DuoFoldedCodexDrawerLayout.railTopClearance(windowWidth: 466)

        #expect(columnWidth == TabSwitchLayout.sideColumn(inset: safeInset))
        #expect(outerPad == Theme.Shell.sideColumnEdge)
        #expect(columnWidth + outerPad == safeInset)
        #expect(topClearance == Theme.Shell.systemBarTopOuter)
    }

    @MainActor @Test("AssistantDrawer codex overlay triggers reveal callback and closes cleanly")
    func codexOverlayDrawerOpenAndCloseCallbacks() {
        let drawer = AssistantDrawer()
        drawer.codexOverlay = true
        drawer.reduceMotion = true
        var revealCount = 0
        drawer.onWillRevealSidebar = { revealCount += 1 }

        #expect(!drawer.isOut)
        #expect(DuoFoldedCodexDrawerLayout.railMode(progress: drawer.progress) == .closed)

        drawer.open()
        #expect(drawer.isOut)
        #expect(drawer.progress == 1)
        #expect(revealCount == 1)
        #expect(DuoFoldedCodexDrawerLayout.railMode(progress: drawer.progress) == .open)

        var closeTapped = false
        let closeAction = {
            closeTapped = true
            drawer.close()
        }
        closeAction()

        #expect(closeTapped)
        #expect(!drawer.isOut)
        #expect(drawer.progress == 0)
        #expect(DuoFoldedCodexDrawerLayout.railMode(progress: drawer.progress) == .closed)
    }
}
