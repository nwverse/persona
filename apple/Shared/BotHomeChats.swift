import Foundation
import PersonaWire

/// Pure visibility rule for Orca bots' Home Chats in the Agents list (#42034).
///
/// When a surface shows its Bots page or section (`botsShown == true`) and a bot already has a visible row there
/// (`listedChats` contains the session's key), that bot's open Home Chat (`session.isBotHome`) is left out of the
/// Agents list, its groups, quick filters, and counts so the bot is listed once.
///
/// Until Bots finishes loading, when Bots is hidden, when a bot has no row in Bots (e.g. removed from Bots or
/// belonging to another hub), or while searching (`searching == true`), the chat stays in the list so nothing is out
/// of reach and nothing flickers at launch. The Home Chat of a bot that is blocked on its computer is left out as well: its row
/// in Bots stays and no longer names it (`BotBlocked`). Every bot session that stays in the list carries a small "Bot" mark.
nonisolated enum BotHomeChats {
    /// Whether `session` is left out of the Agents list: only an open Home Chat (`bot.home == true`) when Bots is shown
    /// on this surface, the bot has a visible row pointing at this chat, and the user is not searching.
    static func omits(_ session: Session, botsShown: Bool, listedChats: Set<SessionKey>, searching: Bool = false) -> Bool {
        guard !searching, botsShown, session.isBotHome else { return false }
        return session.isWithheld || listedChats.contains(session.key)
    }

    /// Removes listed bots' open Home Chats from `sessions`, preserving order.
    static func visible(_ sessions: [Session], botsShown: Bool, listedChats: Set<SessionKey>, searching: Bool = false) -> [Session] {
        guard !searching, botsShown else { return sessions }
        return sessions.filter { !omits($0, botsShown: botsShown, listedChats: listedChats, searching: searching) }
    }

    /// Keys of sessions omitted by `omits`, computed once per projection to keep Needs You cards, Highlights groups,
    /// and empty workspace containers in sync without re-evaluating per row.
    static func omittedKeys(in sessions: [Session], botsShown: Bool, listedChats: Set<SessionKey>, searching: Bool = false) -> Set<SessionKey> {
        guard !searching, botsShown else { return [] }
        var out: Set<SessionKey> = []
        for session in sessions where omits(session, botsShown: botsShown, listedChats: listedChats, searching: searching) {
            out.insert(session.key)
        }
        return out
    }

    /// Removes interaction cards whose session or folded home session is in `excluding`.
    static func visibleCards(_ cards: [Interaction], excluding: Set<SessionKey>) -> [Interaction] {
        guard !excluding.isEmpty else { return cards }
        return cards.filter { !excluding.contains($0.sessionKey) && !excluding.contains($0.requestHomeKey) }
    }

    /// Orca workspace keys (`HostWorkspace.key`) that held omitted bot Home Chats and no remaining rendered session:
    /// By Repository drops such an empty bot folder container too, even if workspace discovery listed it.
    static func omittedWorkspaceKeys(omitted: [Session], kept: [Session]) -> Set<String> {
        guard !omitted.isEmpty else { return [] }
        let fromOmitted = Set(omitted.compactMap(orcaWorkspaceKey))
        guard !fromOmitted.isEmpty else { return [] }
        let fromKept = Set(kept.compactMap(orcaWorkspaceKey))
        return fromOmitted.subtracting(fromKept)
    }

    private static func orcaWorkspaceKey(_ session: Session) -> String? {
        guard session.spaceKind == "orca" else { return nil }
        let explicit = session.workspaceID.flatMap { $0.isEmpty ? nil : $0 }
        guard let spaceID = explicit ?? session.spaceID, !spaceID.isEmpty else { return nil }
        return session.machineRef.path + "/orca:" + spaceID
    }
}
