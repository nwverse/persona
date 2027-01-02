#if os(iOS)
import Foundation
import Observation
import PersonaKit
import PersonaWire
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// Unit tests for unfocused single-line capsule collapse (including drafts and staged content),
/// internal containment of quotes/comments/attachments inside `ShellComposerBar`'s surface, and
/// single-line draft scroll settling without extra TextKit layout (#53076).
@MainActor @Suite(.serialized) struct ComposerPresentationTests {
    @Test func composerPresentationDefaultsPreserveCardAndLabsOptInCollapsesUnfocusedDrafts() {
        #expect(!ComposerCapsulePrefs.enabledByDefault)

        // Default (Labs off): unfocused drafts and attachments keep the familiar expanded card.
        #expect(ComposerPresentation(onPhone: true, dictating: false, focused: false, hasDraft: false, hasAttachments: false) == .capsule)
        #expect(ComposerPresentation(onPhone: false, dictating: false, focused: false, hasDraft: false, hasAttachments: false) == .line)
        #expect(ComposerPresentation(onPhone: true, dictating: false, focused: false, hasDraft: true, hasAttachments: false) == .card)
        #expect(ComposerPresentation(onPhone: false, dictating: false, focused: false, hasDraft: true, hasAttachments: false) == .card)
        #expect(ComposerPresentation(onPhone: true, dictating: false, focused: false, hasDraft: false, hasAttachments: true) == .card)

        // Labs opt-in (compactCapsule: true): unfocused states collapse to single-line capsule (compact) or line (regular),
        // even when a draft or staged attachment/quote is present.
        for hasDraft in [false, true] {
            for hasAttachments in [false, true] {
                #expect(ComposerPresentation(
                    onPhone: true, dictating: false, focused: false,
                    hasDraft: hasDraft, hasAttachments: hasAttachments, compactCapsule: true
                ) == .capsule)
                #expect(ComposerPresentation(
                    onPhone: false, dictating: false, focused: false,
                    hasDraft: hasDraft, hasAttachments: hasAttachments, compactCapsule: true
                ) == .line)
            }
        }

        // Focused states expand into the card unless inline dictation bar is active.
        #expect(ComposerPresentation(onPhone: true, dictating: false, focused: true, hasDraft: false, hasAttachments: false, compactCapsule: true) == .card)
        #expect(ComposerPresentation(onPhone: false, dictating: false, focused: true, hasDraft: false, hasAttachments: false, compactCapsule: true) == .card)
        #expect(ComposerPresentation(onPhone: true, dictating: false, focused: true, hasDraft: true, hasAttachments: true, compactCapsule: true) == .card)
        #expect(ComposerPresentation(onPhone: true, dictating: true, focused: true, hasDraft: true, hasAttachments: true, compactCapsule: true) == .capsule)
        #expect(ComposerPresentation(onPhone: false, dictating: true, focused: true, hasDraft: true, hasAttachments: true, compactCapsule: true) == .line)
    }

    @MainActor @Observable final class HostedState {
        var text = ""
        var selection: TextSelection?
        var focused = false
        var quotes: [ContextRef] = []
        var comments: [MessageComment] = []
        var running = false
        var sentCount = 0
    }

    private struct DummyModes: View, Equatable {
        var body: some View { EmptyView() }
    }

    private struct HostedShellComposer: View {
        @Bindable var state: HostedState
        let sizeClass: UserInterfaceSizeClass

        var body: some View {
            ShellComposerBar(
                placeholder: "Follow up",
                text: $state.text,
                selection: $state.selection,
                focused: $state.focused,
                canSend: !state.text.isEmpty || !state.quotes.isEmpty || !state.comments.isEmpty,
                hasAttachments: !state.quotes.isEmpty || !state.comments.isEmpty,
                stop: state.running ? {} : nil,
                modesTitle: SessionModes.ComposerTitle(model: "GPT-6.1 Sol", effort: "Low"),
                quotes: $state.quotes,
                send: { state.sentCount += 1 },
                attach: { EmptyView() },
                modes: { DummyModes() },
                top: {
                    if !state.comments.isEmpty {
                        CommentCardsRow(comments: $state.comments, embedded: true)
                    }
                }
            )
            .frame(width: sizeClass == .compact ? 360 : 620)
            .environment(\.horizontalSizeClass, sizeClass)
        }
    }

    @Test func unfocusedDraftAndQuotesStayCompactUnderLabsAndRestoreCardWhenTurnedOff() throws {
        let previous = UserDefaults.standard.object(forKey: ComposerCapsulePrefs.enabledKey)
        defer {
            if let previous {
                UserDefaults.standard.set(previous, forKey: ComposerCapsulePrefs.enabledKey)
            } else {
                UserDefaults.standard.removeObject(forKey: ComposerCapsulePrefs.enabledKey)
            }
        }
        UserDefaults.standard.set(true, forKey: ComposerCapsulePrefs.enabledKey)

        let state = HostedState()
        state.text = "First line\nSecond line"
        state.running = true

        let host = UIHostingController(rootView: HostedShellComposer(state: state, sizeClass: .regular))
        let window = try makeKeyWindow(host: host, width: 700, height: 600)
        defer { teardown(window) }

        try #require(settle(window) { self.findTextView(in: host.view) != nil })
        let initialTextView = try #require(findTextView(in: host.view))
        #expect(initialTextView.text == "First line\nSecond line")
        #expect(!initialTextView.showsVerticalScrollIndicator, "collapsed single-line preview must hide scroll indicators")
        #expect(abs(initialTextView.contentOffset.y) <= 0.5, "collapsed single-line preview must start at the first line")

        let collapsedHeight = host.view.systemLayoutSizeFitting(CGSize(width: 620, height: 400)).height

        // Focus expands into the card while preserving the exact same UITextView instance.
        state.focused = true
        try #require(settle(window) {
            host.view.systemLayoutSizeFitting(CGSize(width: 620, height: 400)).height > collapsedHeight + 12
        })
        let focusedTextView = try #require(findTextView(in: host.view))
        #expect(focusedTextView === initialTextView, "focus transition must preserve single UITextView identity")

        // Blur collapses back cleanly while keeping draft text intact and still showing staged quote inside card.
        state.quotes = [ContextRef.quote("Quoted line", from: "Persona", msg: "m1")]
        state.focused = false
        try #require(settle(window) {
            self.findTextView(in: host.view)?.showsVerticalScrollIndicator == false
        })
        let afterBlurTextView = try #require(findTextView(in: host.view))
        #expect(afterBlurTextView === initialTextView, "blur transition must preserve single UITextView identity")
        #expect(afterBlurTextView.text == "First line\nSecond line")

        // Turning Labs off restores the familiar expanded card without losing draft text or staged quotes.
        UserDefaults.standard.set(false, forKey: ComposerCapsulePrefs.enabledKey)
        try #require(settle(window) {
            host.view.systemLayoutSizeFitting(CGSize(width: 620, height: 400)).height > collapsedHeight + 12
        })
        #expect(state.text == "First line\nSecond line")
        #expect(state.quotes.count == 1)
    }

    @Test func deviceLabsCompactRestingComposerDefaultsOffAndPersists() throws {
        let suiteName = "persona.tests.compact-composer.\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suiteName))
        defer { defaults.removePersistentDomain(forName: suiteName) }

        #expect(defaults.object(forKey: ComposerCapsulePrefs.enabledKey) == nil)
        let defaultSection = DeviceLabsSection(decision: nil, defaults: defaults)
        #expect(!defaultSection.compactRestingComposer)

        defaults.set(true, forKey: ComposerCapsulePrefs.enabledKey)
        let optedInSection = DeviceLabsSection(decision: nil, defaults: defaults)
        #expect(optedInSection.compactRestingComposer)

        defaults.set(false, forKey: ComposerCapsulePrefs.enabledKey)
        let rolledBackSection = DeviceLabsSection(decision: nil, defaults: defaults)
        #expect(!rolledBackSection.compactRestingComposer)
    }

    private func findTextView(in root: UIView) -> UITextView? {
        if let tv = root as? UITextView { return tv }
        for subview in root.subviews {
            if let hit = findTextView(in: subview) { return hit }
        }
        return nil
    }

    private func makeKeyWindow(host: UIViewController, width: CGFloat, height: CGFloat) throws -> (UIWindow, UIViewController) {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: width, height: height)
        window.rootViewController = host
        window.makeKeyAndVisible()
        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()
        return (window, host)
    }

    private func settle(_ window: (UIWindow, UIViewController), timeout: TimeInterval = 2.0, until predicate: () -> Bool) -> Bool {
        let deadline = Date.now.addingTimeInterval(timeout)
        while Date.now < deadline {
            window.0.layoutIfNeeded()
            if predicate() { return true }
            RunLoop.main.run(mode: .default, before: Date.now.addingTimeInterval(0.02))
        }
        window.0.layoutIfNeeded()
        return predicate()
    }

    private func teardown(_ window: (UIWindow, UIViewController)) {
        window.0.isHidden = true
        window.0.rootViewController = nil
    }
}
#endif
