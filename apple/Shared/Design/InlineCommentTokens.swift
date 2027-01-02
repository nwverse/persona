import SwiftUI

nonisolated extension Theme {
    /// Inline text selection highlights, highlight-action popover, custom quote modal, and compact composer chips.
    enum InlineComment {
        /// Translucent green fill drawn behind quoted text in messages.
        static let highlightFill = Color(light: 0x248A3D, dark: 0x30D158).opacity(0.26)
        /// Subtle horizontal inset around highlighted glyph runs.
        static let highlightPadX: CGFloat = 2
        /// Subtle vertical inset around highlighted glyph runs.
        static let highlightPadY: CGFloat = 1
        /// Corner radius for highlighted text runs.
        static let highlightRadius: CGFloat = 4
        /// Corner radius for the subtle bottom accent bar under highlighted text runs.
        static let highlightUnderlineRadius: CGFloat = 0.75
        /// Corner radius for inline code capsule backgrounds inside TextKit 2 blocks.
        static let inlineCodeRadius: CGFloat = 4
        /// Width of the frosted highlight-action popover (Edit Quote / Remove Quote).
        static let popoverWidth: CGFloat = 224
        /// Minimum vertical clearance below the window top safe area reserved for floating chat navigation headers
        /// so the popover never covers the conversation title bar (e.g. unfolded Duo landscape).
        static let topBarClearance: CGFloat = Theme.Size.tapTarget + Theme.Space.xl
        /// Minimum absolute top inset from the top of the overlay container when `safeAreaInsets.top == 0` in landscape.
        static let topBarMinY: CGFloat = Theme.Size.tapTarget + Theme.Space.xl + Theme.Space.l
        /// Maximum width of the floating custom quote modal card.
        static let modalMaxWidth: CGFloat = 360
        /// Minimum height of the multi-line input well inside the custom quote modal.
        static let modalInputMinHeight: CGFloat = 64
        /// Compact horizontal chip bounds above the composer.
        static let chipMinWidth: CGFloat = 132
        static let chipMaxWidth: CGFloat = 200
        /// Subtle dimmed backdrop behind the floating custom quote modal.
        static let modalScrim = Color.black.opacity(0.32)
    }
}
