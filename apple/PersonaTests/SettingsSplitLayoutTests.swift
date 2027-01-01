import SwiftUI
import Testing
import UIKit
@testable import Persona

/// Regression tests for width-adaptive iOS Settings layout (`SettingsSplitLayout`, `SplitNavigation`) and
/// first-level split detail swipe-back guarding (`UINavigationController.minimumInteractivePopDepth`).
@Suite("Settings Adaptive Split Layout & Swipe-Back Guard")
@MainActor
struct SettingsSplitLayoutTests {
    @Test("Unfolded iPhone Duo portrait uses full-width single column and never auto-selects default page")
    func duoPortraitUsesFullWidthSingleColumn() {
        #expect(!SplitColumns.fitsBeside(width: 669, isPad: false))
        let usesSplit = SettingsSplitLayout.usesSideBySideSplit(
            isRegularWidth: true,
            containerWidth: 669,
            isPad: false
        )
        #expect(!usesSplit)
        #expect(!SettingsSplitLayout.shouldAutoSelectDefaultPage(
            usesSideBySideSplit: usesSplit,
            pathIsEmpty: true,
            hasDebugTarget: false
        ))
    }

    @Test("Unfolded iPhone Duo landscape keeps side-by-side split and auto-selects default when empty")
    func duoLandscapeUsesSideBySideSplit() {
        #expect(SplitColumns.fitsBeside(width: 951, isPad: false))
        let usesSplit = SettingsSplitLayout.usesSideBySideSplit(
            isRegularWidth: true,
            containerWidth: 951,
            isPad: false
        )
        #expect(usesSplit)
        #expect(SettingsSplitLayout.shouldAutoSelectDefaultPage(
            usesSideBySideSplit: usesSplit,
            pathIsEmpty: true,
            hasDebugTarget: false
        ))
        #expect(!SettingsSplitLayout.shouldAutoSelectDefaultPage(
            usesSideBySideSplit: usesSplit,
            pathIsEmpty: true,
            hasDebugTarget: true
        ))
    }

    @Test("Narrow regular iPad windows collapse to single column while wide iPads keep side-by-side split")
    func iPadWidthThresholdAdaptsCleanly() {
        // iPad threshold: Theme.Size.sidebar (400) + Theme.Size.splitPageMin (400) = 800 pt.
        #expect(!SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: true, containerWidth: 712, isPad: true))
        #expect(!SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: true, containerWidth: 756, isPad: true))
        #expect(!SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: true, containerWidth: 799, isPad: true))
        #expect(SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: true, containerWidth: 800, isPad: true))
        #expect(SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: true, containerWidth: 1024, isPad: true))

        // Phone threshold: Theme.Size.sidebarPhone (320) + Theme.Size.splitPageMinPhone (440) = 760 pt.
        #expect(!SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: true, containerWidth: 759, isPad: false))
        #expect(SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: true, containerWidth: 760, isPad: false))
    }

    @Test("Compact iPhone, folded Duo outer display, and unmeasured widths never enter side-by-side split")
    func compactAndUnmeasuredNeverEnterSplit() {
        #expect(!SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: false, containerWidth: 393, isPad: false))
        #expect(!SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: false, containerWidth: 951, isPad: false))
        #expect(!SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: true, containerWidth: nil, isPad: false))
        #expect(!SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: true, containerWidth: 0, isPad: true))
    }

    @Test("Portrait and landscape rotations preserve open settingsPath without clobbering subpages")
    func rotationPreservesSettingsPathContinuity() {
        var path = NavigationPath()

        // Portrait (669 pt): opens at directory root, user pushes Assistant -> Memory.
        let portraitSplit = SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: true, containerWidth: 669, isPad: false)
        #expect(!portraitSplit)
        #expect(!SettingsSplitLayout.shouldAutoSelectDefaultPage(
            usesSideBySideSplit: portraitSplit,
            pathIsEmpty: path.isEmpty,
            hasDebugTarget: false
        ))
        path.append(SettingsPage.assistant)
        path.append(AssistantProfileRoute.memory)
        #expect(path.count == 2)

        // Rotate to landscape (951 pt): side-by-side activates, existing deep path is preserved (no overwrite).
        let landscapeSplit = SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: true, containerWidth: 951, isPad: false)
        #expect(landscapeSplit)
        #expect(!SettingsSplitLayout.shouldAutoSelectDefaultPage(
            usesSideBySideSplit: landscapeSplit,
            pathIsEmpty: path.isEmpty,
            hasDebugTarget: false
        ))
        #expect(path.count == 2)

        // Rotate back to portrait (669 pt): path stays intact for full-width back navigation.
        #expect(!SettingsSplitLayout.usesSideBySideSplit(isRegularWidth: true, containerWidth: 669, isPad: false))
        #expect(path.count == 2)
    }

    @Test("Detail close button appears only on hidden-sidebar first-level split detail sheets")
    func detailCloseButtonVisibility() {
        #expect(!SettingsSplitLayout.showsDetailCloseButton(presentedAsSheet: true, split: nil))
        #expect(!SettingsSplitLayout.showsDetailCloseButton(
            presentedAsSheet: true,
            split: SplitDetail(isFirstPage: true, listHidden: false, blocksRootPop: true)
        ))
        #expect(!SettingsSplitLayout.showsDetailCloseButton(
            presentedAsSheet: true,
            split: SplitDetail(isFirstPage: false, listHidden: true, blocksRootPop: true)
        ))
        #expect(!SettingsSplitLayout.showsDetailCloseButton(
            presentedAsSheet: false,
            split: SplitDetail(isFirstPage: true, listHidden: true, blocksRootPop: true)
        ))
        #expect(SettingsSplitLayout.showsDetailCloseButton(
            presentedAsSheet: true,
            split: SplitDetail(isFirstPage: true, listHidden: true, blocksRootPop: true)
        ))
    }

    @Test("Interactive pop policy blocks first-level split detail swipe-back while allowing deeper subpages")
    func interactivePopDepthPolicyAndNavigationController() {
        // Default stack (compact Settings, rootsSwap sidebar): depth 2+ can swipe back to root.
        #expect(!UINavigationController.allowsInteractivePop(viewControllerCount: 1, minimumDepth: 1))
        #expect(UINavigationController.allowsInteractivePop(viewControllerCount: 2, minimumDepth: 1))
        #expect(UINavigationController.allowsInteractivePop(viewControllerCount: 3, minimumDepth: 1))

        // Non-rootsSwap split detail stack (root = empty placeholder, index 1 = first detail): requires depth 3+.
        #expect(!UINavigationController.allowsInteractivePop(viewControllerCount: 1, minimumDepth: 2))
        #expect(!UINavigationController.allowsInteractivePop(viewControllerCount: 2, minimumDepth: 2))
        #expect(UINavigationController.allowsInteractivePop(viewControllerCount: 3, minimumDepth: 2))

        // Verify live UINavigationController delegate enforcement.
        let emptyRoot = UIViewController()
        let firstDetail = UIViewController()
        let secondDetail = UIViewController()
        let nav = UINavigationController(rootViewController: emptyRoot)
        nav.loadViewIfNeeded()
        nav.setViewControllers([emptyRoot, firstDetail], animated: false)

        let recognizer = UIGestureRecognizer()
        #expect(nav.minimumInteractivePopDepth == 1)
        #expect(nav.canSwipeBack)
        #expect(nav.gestureRecognizerShouldBegin(recognizer))

        nav.minimumInteractivePopDepth = 2
        #expect(!nav.canSwipeBack)
        #expect(!nav.gestureRecognizerShouldBegin(recognizer))

        nav.setViewControllers([emptyRoot, firstDetail, secondDetail], animated: false)
        #expect(nav.canSwipeBack)
        #expect(nav.gestureRecognizerShouldBegin(recognizer))
    }

    @Test("SettingsView and SplitNavigation remove portrait overlay hacks and wire adaptive stack + pop guard")
    func sourceGuardsRemoveOverlayWorkaround() throws {
        let apple = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let settingsSource = try String(contentsOf: apple.appending(path: "Persona/Views/Settings/SettingsView.swift"), encoding: .utf8)
        let splitSource = try String(contentsOf: apple.appending(path: "Persona/Views/SplitNavigation.swift"), encoding: .utf8)

        #expect(settingsSource.contains("collapseToStackWhenNarrow: true"))
        #expect(!settingsSource.contains("keepSidebarOpenWhenEmpty"))
        #expect(!settingsSource.contains("Color.clear\n                    .themedPage()"))

        #expect(splitSource.contains("collapseToStackWhenNarrow"))
        #expect(!splitSource.contains("keepSidebarOpenWhenEmpty"))
        #expect(!splitSource.contains("keepOpenWhenEmpty"))
        #expect(splitSource.contains("blocksRootPop: !rootsSwap"))
        #expect(splitSource.contains("SplitDetailPopGuard"))
    }
}
