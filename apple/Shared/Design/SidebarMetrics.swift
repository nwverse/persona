import Foundation
import PersonaDesign

extension Theme {
    /// Sidebar rows use a minimum height and padding, not the text's own height, so a row is as tall in every language.
    /// Sizes go through `scaledFrame`, so they still follow the text size.
    nonisolated enum Sidebar {
        private static let metrics = SidebarMetrics()

        /// A one-line row's height.
        static var row: CGFloat { CGFloat(metrics.row) }
        /// The least space above and below a row's text (a two-line row, a larger text size, a taller script).
        static var rowPadding: CGFloat { CGFloat(metrics.padding) }
        /// The box a row's symbol is drawn in, and the column it sits in (wide symbols scale down into the box).
        static var glyph: CGFloat { CGFloat(metrics.glyph) }
        static var glyphColumn: CGFloat { CGFloat(metrics.column) }
        /// Between a row's symbol and its words.
        static var gap: CGFloat { CGFloat(metrics.gap) }
        /// A conversation's round mark.
        static var mark: CGFloat { CGFloat(metrics.mark) }
        /// The selected or hovered row's rounded shade.
        static var radius: CGFloat { CGFloat(metrics.radius) }
    }
}
