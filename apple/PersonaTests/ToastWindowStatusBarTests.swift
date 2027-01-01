import SwiftUI
import Testing
import UIKit
@testable import Persona

/// Unit tests for `ToastWindow` idle hiding, appearance/status-bar style synchronization,
/// stale modal filtering, and `ImageViewer` post-dismiss status-bar recovery.
@MainActor struct ToastWindowStatusBarTests {
    private final class StubStatusBarViewController: UIViewController {
        var hidesBar: Bool
        var style: UIStatusBarStyle
        var statusBarUpdateCount = 0

        init(hidesBar: Bool = false, style: UIStatusBarStyle = .default) {
            self.hidesBar = hidesBar
            self.style = style
            super.init(nibName: nil, bundle: nil)
        }

        required init?(coder: NSCoder) { fatalError("init(coder:) is not supported") }

        override var prefersStatusBarHidden: Bool { hidesBar }
        override var preferredStatusBarStyle: UIStatusBarStyle { style }

        override func setNeedsStatusBarAppearanceUpdate() {
            statusBarUpdateCount += 1
            super.setNeedsStatusBarAppearanceUpdate()
        }
    }

    private func activeScene() throws -> UIWindowScene {
        try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
    }

    @Test func resolvedStyleMapsDefaultToLiveInterfaceStyleAndPreservesExplicitOverrides() {
        #expect(ToastWindowStatusBar.resolvedStyle(preferred: .default, interfaceStyle: .light) == .darkContent)
        #expect(ToastWindowStatusBar.resolvedStyle(preferred: .default, interfaceStyle: .dark) == .lightContent)
        #expect(ToastWindowStatusBar.resolvedStyle(preferred: .default, interfaceStyle: .unspecified) == .default)

        // Explicit modal overrides always win over ambient interface style.
        #expect(ToastWindowStatusBar.resolvedStyle(preferred: .lightContent, interfaceStyle: .light) == .lightContent)
        #expect(ToastWindowStatusBar.resolvedStyle(preferred: .darkContent, interfaceStyle: .dark) == .darkContent)
    }

    @Test func windowVisibilityGateHidesWhenIdleAndShowsForToastOrLinkPill() {
        #expect(!ToastWindowStatusBar.shouldShowWindow(hasToast: false, hasLinkPill: false))
        #expect(ToastWindowStatusBar.shouldShowWindow(hasToast: true, hasLinkPill: false))
        #expect(ToastWindowStatusBar.shouldShowWindow(hasToast: false, hasLinkPill: true))
        #expect(ToastWindowStatusBar.shouldShowWindow(hasToast: true, hasLinkPill: true))
    }

    @Test func toastWindowStaysHiddenWhileIdleShowsForContentAndSyncsStyleWithShell() async throws {
        let scene = try activeScene()
        let shell = UIWindow(windowScene: scene)
        let root = StubStatusBarViewController(hidesBar: false, style: .default)
        shell.rootViewController = root
        shell.overrideUserInterfaceStyle = .dark
        shell.isHidden = false
        defer { shell.isHidden = true }

        let model = AppModel()
        model.toast = nil
        let notices = ShellNotices()
        let toastWindow = ToastWindow(over: shell, notices: notices, model: model, hideDelay: .zero)
        defer { toastWindow.close() }
        let overlay = try #require(toastWindow.overlayWindow)
        let host = try #require(overlay.rootViewController)

        // Idle: overlay window stays hidden so UIKit leaves status-bar ownership on the main shell window.
        #expect(toastWindow.isWindowHidden)
        #expect(overlay.overrideUserInterfaceStyle == .dark)

        // Switching shell to light mode synchronizes overrideUserInterfaceStyle and resolved status-bar ink.
        shell.overrideUserInterfaceStyle = .light
        toastWindow.syncAppearance()
        #expect(overlay.overrideUserInterfaceStyle == .light)
        #expect(host.preferredStatusBarStyle == .darkContent)
        #expect(host.prefersStatusBarHidden == false)

        // Showing a link pill reveals the toast window without losing light-mode darkContent ink.
        notices.linkChanged(.connecting)
        try await Task.sleep(for: .milliseconds(50))
        #expect(!toastWindow.isWindowHidden)
        #expect(host.preferredStatusBarStyle == .darkContent)

        // Clearing the link pill hides the window again and refreshes the shell's status-bar appearance.
        let updatesBeforeHide = root.statusBarUpdateCount
        notices.linkChanged(.online)
        try await Task.sleep(for: .milliseconds(50))
        #expect(toastWindow.isWindowHidden)
        #expect(root.statusBarUpdateCount > updatesBeforeHide)

        // Showing a toast reveals the window, and switching to dark mode updates ink to lightContent.
        model.toast = Toast("Saved")
        try await Task.sleep(for: .milliseconds(50))
        #expect(!toastWindow.isWindowHidden)
        shell.overrideUserInterfaceStyle = .dark
        toastWindow.syncAppearance()
        #expect(overlay.overrideUserInterfaceStyle == .dark)
        #expect(host.preferredStatusBarStyle == .lightContent)

        model.toast = nil
        try await Task.sleep(for: .milliseconds(50))
        #expect(toastWindow.isWindowHidden)
    }

    @Test func statusBarRecoveryRestoresVisibilityAfterModalDismissal() async throws {
        let scene = try activeScene()
        let shell = UIWindow(windowScene: scene)
        let root = StubStatusBarViewController(hidesBar: false, style: .default)
        shell.rootViewController = root
        shell.overrideUserInterfaceStyle = .light
        shell.isHidden = false
        defer { shell.isHidden = true }

        // Present a full-screen viewer that hides the status bar (matching ImageViewer with chrome hidden).
        let viewer = StubStatusBarViewController(hidesBar: true, style: .lightContent)
        viewer.modalPresentationStyle = .overFullScreen
        viewer.modalPresentationCapturesStatusBarAppearance = true
        await withCheckedContinuation { continuation in
            root.present(viewer, animated: false) { continuation.resume() }
        }
        #expect(ToastWindowStatusBar.activeDecider(in: shell) === viewer)
        #expect(ToastWindowStatusBar.shouldHideStatusBar(in: shell))
        #expect(ToastWindowStatusBar.resolvedStatusBarStyle(in: shell) == .lightContent)

        // Start staggered recovery while modal is still presented, then dismiss on the next tick to simulate
        // `PagerScrollView.didMoveToWindow()` firing before UIKit finishes tearing down the fullScreenCover.
        var attempts = 0
        ToastWindowHook.scheduleStatusBarRecovery(for: shell, delays: [0.0, 0.04, 0.12]) {
            attempts += 1
        }
        try await Task.sleep(for: .milliseconds(15))
        await withCheckedContinuation { continuation in
            root.dismiss(animated: false) { continuation.resume() }
        }
        try await Task.sleep(for: .milliseconds(160))

        #expect(attempts >= 2)
        #expect(ToastWindowStatusBar.activeDecider(in: shell) === root)
        #expect(!ToastWindowStatusBar.shouldHideStatusBar(in: shell))
        #expect(ToastWindowStatusBar.resolvedStatusBarStyle(in: shell) == .darkContent)
        #expect(root.statusBarUpdateCount > 0)
    }
}
