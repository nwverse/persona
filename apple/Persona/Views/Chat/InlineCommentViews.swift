import PersonaKit
import PersonaWire
import SwiftUI
#if os(iOS)
import UIKit
#endif

// MARK: - Device-local Labs preference (off by default)

/// Device-local Labs opt-in for pure TextKit 2 selection quoting (#53446).
/// Off by default so existing users keep 100% of the familiar chat renderer and gestures until they opt in.
nonisolated enum InlineQuotePrefs {
    static let enabledKey = "ui.inlineQuoteSelection"
    static let enabledByDefault = false
}

// MARK: - Inline text quote state models

/// Pending inline quote being created (from a text selection) or edited (from tapping a green quote highlight).
struct InlineCommentDraft: Identifiable, Equatable {
    var id = UUID()
    var quoted: String
    var anchor: TextAnchor?
    var sourceRect: CGRect
    /// Non-nil when editing an existing inline quote highlight in place.
    var editingCommentID: UUID? = nil
    var initialNote: String = ""
}

/// Active stage of the inline quote modal presented in the non-flipped top-level overlay.
enum InlineCommentStage: Equatable {
    case custom(InlineCommentDraft)
}

#if os(iOS)
/// Isolated leaf modifier reading `InlineQuotePrefs.enabledKey` once per chat view and propagating `\.inlineQuoteEnabled`
/// down to message rows so turning the Labs switch on/off takes effect immediately with zero per-row preference reads (P2/P5).
struct InlineQuoteScope: ViewModifier {
    @StoredValue(InlineQuotePrefs.enabledKey) private var enabled = InlineQuotePrefs.enabledByDefault
    let key: SessionKey
    let menu: MessageMenu

    func body(content: Content) -> some View {
        content
            .background {
                if enabled {
                    InlineCommentHighlightsSync(key: key, highlights: menu.inlineHighlights)
                }
            }
            .environment(\.inlineQuoteEnabled, enabled)
            .environment(\.inlineCommentHighlights, enabled ? menu.inlineHighlights : nil)
            .environment(menu)
            .onChange(of: enabled) { _, isOn in
                if !isOn {
                    menu.endInlineSelection()
                    menu.inlineHighlights.update(with: [])
                }
            }
    }
}

/// Isolated leaf observer that syncs `model.composerComments[key]` into `InlineCommentHighlights` so `ChatView.body`
/// never observes composer quote mutations directly (docs/apple/performance.md P5).
struct InlineCommentHighlightsSync: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let highlights: InlineCommentHighlights

    var body: some View {
        let comments = model.composerComments[key] ?? []
        Color.clear.onChange(of: comments, initial: true) { _, next in
            highlights.update(with: next)
        }
    }
}

/// Non-flipped top-level overlay hosting only the standalone quote editor modal
/// (the actual text selection runs natively in single-engine TextKit 2 `MarkdownTextBlockView`
/// with zero overlay view).
struct InlineSelectionLayer: View {
    var menu: MessageMenu

    var body: some View {
        ZStack {
            if let stage = menu.inlineCommentStage {
                switch stage {
                case .custom(let draft):
                    InlineCustomCommentModal(draft: draft, menu: menu)
                        .background { MessageLiftActiveMark() }
                        .transition(.opacity)
                        .zIndex(2)
                }
            }
        }
    }
}
#endif
