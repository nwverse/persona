import Foundation

/// Whether the user sees a waiting card, by one rule in the app's lists and counts, for Siri, on the watch and for what buzzes. The hub
/// tells every client of every waiting card, also of one whose chat works in a folder the user hides (docs/protocol/protocol.md,
/// "Agent directory visibility"), so each of them leaves those out itself.
nonisolated enum CardVisibility {
    /// `hides`: whether the hub says that a chat's folder is hidden, nil where nobody knows. A card of a chat that nothing is known of
    /// is shown, unless it is folded under one that is hidden.
    static func hides(_ card: Interaction, by hides: (SessionKey) -> Bool?) -> Bool {
        guard !card.isSessionless else { return false }
        if let own = hides(card.sessionKey) { return own }
        let home = card.requestHomeKey
        return home != card.sessionKey && hides(home) == true
    }

    /// The rows' own word, as a list has them that keeps hidden ones with their mark.
    static func rows(_ sessions: [Session]) -> [SessionKey: Bool] {
        Dictionary(sessions.map { ($0.key, $0.hiddenByDirectory == true) }, uniquingKeysWith: { a, _ in a })
    }
}
