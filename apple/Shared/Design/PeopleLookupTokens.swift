import SwiftUI

// Inline person pills and profile card (`people_lookup`, #51808): design tokens shared across Apple targets.
// Kept in `Shared/Design/` so watchOS and widget targets compile cleanly without hard-coded numbers in views.
nonisolated extension Theme {
    enum PeopleLookup {
        /// Circular inline avatar diameter inside a person pill (16–18 pt at default text size, scaled via Dynamic Type).
        static let pillAvatarSize: CGFloat = 17
        /// Horizontal padding inside the inline capsule around the avatar + display name.
        static let pillHorizontalPad: CGFloat = 5
        /// Vertical padding inside the inline capsule around the text run.
        static let pillVerticalPad: CGFloat = 1.5
        /// Trailing gap between the circular avatar and the first letter of the display name.
        static let pillAvatarGap: CGFloat = 4
        /// Subtle border width on the inline capsule and profile card.
        static let pillBorderWidth: CGFloat = 0.5
        /// Corner radius fallback when drawing pill segments (full capsule uses `height / 2`).
        static let pillCornerRatio: CGFloat = 0.5
        /// Monogram font scale inside the 17 pt inline avatar disc.
        static let pillMonogramScale: CGFloat = 0.56
        /// Light/dark adaptive capsule fill behind inline person pills.
        #if os(watchOS)
        static let pillFill = Color.white.opacity(0.12)
        static let pillStroke = Color.white.opacity(0.18)
        #else
        static let pillFill = Color(uiColor: .tertiarySystemFill)
        static let pillStroke = Color(uiColor: .separator).opacity(0.35)
        #endif

        /// Profile card popover width on iPad / iPhone compact popover.
        static let cardWidth: CGFloat = 312
        /// Field label column width inside the profile card.
        static let fieldLabelWidth: CGFloat = 84
        /// Maximum profile card fields displayed (matches server cap).
        static let maxFields = 12
        /// Profile card avatar diameter.
        static let cardAvatarSize: CGFloat = Size.avatarL
        /// Minimum scale factor for long display names / button labels on one line.
        static let minimumScale: CGFloat = 0.78
    }
}
