import SwiftUI

// The new conversation layout's tokens (#1666, docs/apple/ios.md "New conversation layout"): the message boxes and the
// right-edge navigator of Persona's main conversation. A file of their own, away from Theme.swift. Shared/, so the
// watch compiles them; it draws none of it.

nonisolated extension Theme {
    /// Lightweight provenance rows are not user bubbles, regardless of the conversation layout preference.
    enum MessageSource {
        static let previewLines = 3
        static let foldCharacters = 240
    }

    /// Inline pinned action icons under a chat message (`MessagePinnedActions`, `PinnedReactionPicker`, #53047, #53284):
    /// restrained metadata-scale icons arranged in compact horizontal slots with a downward-biased 44 pt vertical touch
    /// area so adjacent icons stay tight without overlapping horizontally or stealing long-presses from the last line of text.
    enum MessageActionIcon {
        /// Symbol font level matching message metadata lines (`Theme.Font.caption`, 13 pt `.footnote` at default size).
        static let font = Theme.Font.caption
        /// Compact SF Symbol scale so action icons stay quieter than message body copy while scaling with Dynamic Type.
        static let scale: Image.Scale = .small
        /// Compact visual button slot width & height (`Theme.Size.iconL`, 26 pt at default Dynamic Type, scaling up with text)
        /// so adjacent ~14 pt icons sit ~11–12 pt apart instead of 30 pt apart.
        static let slotWidth = Theme.Size.iconL
        static let slotHeight = Theme.Size.iconL
        /// Spacing between adjacent compact action slots (`Theme.Space.flush`, 0 pt — zero dead gap and zero horizontal hit overlap).
        static let spacing = Theme.Space.flush
        /// Optical outer-edge inset pulled flush with message text / bubble edges (`Theme.Space.sm`, 6 pt).
        static let edgeInset = Theme.Space.sm
        /// Gap between the compact action strip and inline timestamp/cost metadata (`Theme.Space.s`, 8 pt).
        static let metadataSpacing = Theme.Space.s
        /// Compact vertical gap above the action / merged footer row under a message (`Theme.Space.xs`, 4 pt).
        static let topSpacing = Theme.Space.xs
        /// Downward-biased vertical hit-target outsets (`Theme.Space.xxs` 2 pt top + `Theme.Space.l` 16 pt bottom):
        /// `slotHeight (26) + 2 + 16 = 44 pt` (`Theme.Size.tapTarget`) while leaving a 2 pt buffer below the message's last line.
        static let hitTopOutset = Theme.Space.xxs
        static let hitBottomOutset = Theme.Space.l
        /// Minimum vertical touch target for each action button (`Theme.Size.tapTarget`, 44 pt).
        static let tapTarget = Theme.Size.tapTarget
    }

    /// Every message of the new layout sits in a box: the user's pale blue, Persona's and its agents' pale gray. Their
    /// words stay the primary text color in both modes (dark: deep boxes under light words), well past 4.5:1.
    enum ChatBox {
        /// The user's own messages.
        static let user = Color(light: 0xE3EDFD, dark: 0x1C2F47)
        /// Persona's answers, its messages to a task's agent, an agent's reports and Persona's notes to itself.
        static let persona = Color(light: 0xF0F0F3, dark: 0x2A2A2E)
        /// The hex values above, for the contrast test (`ChatLayoutTests`).
        static let userHex: (light: UInt32, dark: UInt32) = (0xE3EDFD, 0x1C2F47)
        static let personaHex: (light: UInt32, dark: UInt32) = (0xF0F0F3, 0x2A2A2E)
    }
}

nonisolated extension Theme.Size {
    /// The band along the conversation's right edge where a finger held still opens the navigator (`ChatEdgeScrub`):
    /// inside the list's side margin, so no message's own touch is taken.
    static let edgeBand: CGFloat = 16
    /// A tick of the navigator, one per message the user typed, and the one under the finger.
    static let edgeTick: CGFloat = 10
    static let edgeTickPicked: CGFloat = 22
    /// The room between two ticks: at most (a short conversation spreads no further) and at least (more messages than
    /// fit show only the newest).
    static let edgeTickGapMax: CGFloat = 14
    static let edgeTickGapMin: CGFloat = 5
}

nonisolated extension Theme.Motion {
    /// How long a finger stays put in the right edge's band before the navigator opens (`ChatEdgeScrub`): a swipe that
    /// starts there without it scrolls the list (#2615).
    static let edgeScrubHold: TimeInterval = 0.3
}
