import Foundation

/// One hub group's last successful watch fetch (docs/protocol/multi-hub.md「Watch, Siri, Mac, and demo mode」): the live sessions, pending cards and
/// machines its own hub returned. A failed refresh keeps the group's last value, so a group's cards are never
/// replaced with nothing just because that group did not answer this time (#4369).
nonisolated struct WatchGroupData: Equatable, Sendable {
    var sessions: [Session]
    var interactions: [Interaction]
    var machines: [Machine]

    static let empty = WatchGroupData(sessions: [], interactions: [], machines: [])
}

/// What the phone knows of waiting cards' chats that the watch's own reads may not say: a hub leaves a chat out of its list while it
/// cannot ask the chat's computer, and an older one marks no card of a blocked bot.
nonisolated struct WatchChats: Codable, Equatable, Sendable {
    static let empty = WatchChats()

    /// In folders the user hides.
    var hidden: Set<SessionKey> = []
    /// Kept to Orca (`BotBlocks`).
    var shut: Set<SessionKey> = []

    /// The cards the watch shows, those of a shut chat without their words.
    func shown(_ cards: [Interaction]) -> [Interaction] {
        cards.filter { !CardVisibility.hides($0) { hidden.contains($0) ? true : nil } }
            .map { !$0.isWithheld && shut.contains($0.sessionKey) ? $0.withheld() : $0 }
    }

    /// The watch's own read had `rows` beside `cards`. A row says of its chat what is so, and no hub lists one that is shut; a chat
    /// without a row stays as it was. `isNewer`: it was asked for after the phone's word, else it takes nothing back.
    func reading(_ rows: [Session], cards: [Interaction], isNewer: Bool) -> WatchChats {
        let waiting = Set(cards.flatMap { [$0.sessionKey, $0.requestHomeKey] })
        var next = WatchChats(hidden: hidden.intersection(waiting), shut: shut.intersection(waiting))
        for row in rows where waiting.contains(row.key) {
            if row.hiddenByDirectory == true { next.hidden.insert(row.key) } else if isNewer { next.hidden.remove(row.key) }
            if isNewer, !row.isWithheld { next.shut.remove(row.key) }
        }
        return next
    }

    /// Without what was known of chats of `groups`.
    func leaving(_ groups: Set<String>) -> WatchChats {
        WatchChats(hidden: hidden.filter { !groups.contains($0.group) }, shut: shut.filter { !groups.contains($0.group) })
    }

    /// The phone's word, with what the watch found out itself of chats whose cards the phone did not pass on. Nil from an older phone.
    func hearing(_ phone: WatchChats?, cards: [Interaction]) -> WatchChats {
        let passed = Set(cards.map(\.sessionKey))
        return WatchChats(hidden: hidden.subtracting(passed).union(phone?.hidden ?? []), shut: phone?.shut ?? [])
    }
}

/// Protocol/build admission rejection recorded for a watch hub group after HTTP 409 `app_too_old` / `hub_too_old`.
nonisolated struct WatchGroupCompat: Equatable, Sendable {
    var compat: HubCompat
    var message: String?

    /// Extracts an admission incompatibility (`app_too_old` / `hub_too_old`) from an error, or `nil` for any other error.
    static func of(_ error: Error) -> WatchGroupCompat? {
        guard let apiError = error as? APIError, let compat = apiError.hubCompat, compat != .ok else { return nil }
        let trimmed = apiError.message.trimmingCharacters(in: .whitespacesAndNewlines)
        return WatchGroupCompat(compat: compat, message: trimmed.isEmpty ? nil : trimmed)
    }

    /// Headline for a single-hub incompatibility card on Apple Watch.
    var title: String {
        switch compat {
        case .appTooOld: String(localized: "App Update Required")
        case .hubTooOld: String(localized: "Hub Update Required")
        case .ok: ""
        }
    }

    /// Localized upgrade guidance distinguishing Persona app updates from Persona server updates.
    var guidance: String {
        compat.defaultFailureMessage
    }

    /// Per-group localized upgrade guidance for multi-hub incompatibility banners on Apple Watch.
    func groupBanner(name: String?) -> String {
        let trimmed = name?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        switch compat {
        case .appTooOld:
            return trimmed.isEmpty
                ? String(localized: "A hub group needs a newer Persona app. Update the app to reconnect.")
                : String(localized: "“\(trimmed)” needs a newer Persona app. Update the app to reconnect.")
        case .hubTooOld:
            return trimmed.isEmpty
                ? String(localized: "A hub group is too old for this app. Update the Persona server to reconnect.")
                : String(localized: "“\(trimmed)” is too old for this app. Update the Persona server to reconnect.")
        case .ok:
            return ""
        }
    }
}

/// One watch hub group's incompatibility banner item (stable identity by group key).
nonisolated struct WatchIncompatibleGroupItem: Equatable, Sendable, Identifiable {
    var group: String
    var compat: WatchGroupCompat
    var id: String { group }
}

/// Pure decisions behind the watch's refresh: keeping a failed group's last cards, never buzzing twice for the same
/// card, and what a phone summary carries and whether it is still news. The watch and its tests use these; Foundation only, no UI.
nonisolated enum WatchGroupRefresh {
    /// Pure output of applying a watch refresh or phone summary (`WatchModel.apply`).
    struct Applied: Equatable, Sendable {
        var sessions: [Session]
        var interactions: [Interaction]
        var petInteractions: [Interaction]
    }

    /// Pure pipeline behind `WatchModel.apply`: drops quiet tasks (#1731), folds side sessions (#7944), omits listed
    /// bots' Home Chats when a surface shows Bots (#42034; Watch has no Bots section so `botsShown` stays false there),
    /// hides muted, delegating, and supervisor-held cards from the wrist list (`WatchInteractions.leavingMuted`), and
    /// keeps non-muted plus supervisor-held cards for `WatchPet.status` (`WatchInteractions.forPet`).
    /// Leaves out what folders the user hides have, and says nothing of a shut chat's card (`WatchChats`).
    @MainActor static func apply(sessions: [Session], interactions: [Interaction], sideFoldGroups: Set<String> = [],
                                 botsShown: Bool = false, listedBotChats: Set<SessionKey> = [], chats: WatchChats = .empty) -> Applied {
        // Agents of quiet tasks and their questions are the main conversation's to tell (#1731), by the hub's word.
        let (sessions, interactions) = QuietTasks.leavingOut(sessions: sessions.filter { $0.hiddenByDirectory != true },
                                                             interactions: chats.shown(interactions), quiet: \.quiet)
        // A side session lives in its parent's chat (#7944): no row of its own on the wrist, the parent in its folded state.
        // The phone's summary is folded already; folding it again changes nothing.
        let folded = SideFold.fold(sessions, groups: sideFoldGroups).listed
        let omitted = BotHomeChats.omittedKeys(in: folded, botsShown: botsShown, listedChats: listedBotChats)
        let shownSessions = omitted.isEmpty ? folded : folded.filter { !omitted.contains($0.key) }
        let shownInteractions = BotHomeChats.visibleCards(interactions, excluding: omitted)
        // A muted agent's or space's card never reaches the wrist (#4360): it is neither shown nor buzzed for.
        let shown = WatchInteractions.leavingMuted(shownInteractions)
        func rank(_ s: Session) -> Int { s.state.priority }
        let visibleSessions = shownSessions.filter { $0.state.isLive && !$0.assistant || $0.state == .needsYou || $0.state == .working }
            .sorted { rank($0) != rank($1) ? rank($0) < rank($1) : $0.sortDate > $1.sortDate }
        return Applied(sessions: visibleSessions, interactions: shown, petInteractions: WatchInteractions.forPet(shownInteractions))
    }

    /// Keep each failed group's last successful data and replace every group that answered. Groups not attempted this
    /// round (no credential yet) keep their old data as well. `staleFailed` lists the failed groups whose earlier data
    /// stays on screen, sorted for a stable banner order; a group that failed before its first success is absent —
    /// there is no earlier data of it to show.
    static func mergeGroups(old: [String: WatchGroupData], new: [String: WatchGroupData], failures: Set<String>)
        -> (data: [String: WatchGroupData], staleFailed: [String]) {
        var stored = old
        for (group, data) in new { stored[group] = data }
        return (stored, failures.filter { stored[$0] != nil }.sorted())
    }

    /// Groups eligible to query on this refresh. Automatic polls skip groups already rejected at admission so the
    /// 8-second loop does not create a retry storm; manual retries probe every configured group again.
    static func pollableGroups(_ groups: [String], incompatible: [String: WatchGroupCompat], manual: Bool) -> [String] {
        manual ? groups : groups.filter { incompatible[$0] == nil }
    }

    /// Reconciles per-group admission incompatibilities after a refresh: drops removed groups and groups that
    /// answered successfully, preserves skipped incompatible groups, and records newly detected rejections.
    static func reconcileIncompatibilities(current: [String: WatchGroupCompat], activeGroups: [String],
                                           succeeded: Set<String>, detected: [String: WatchGroupCompat]) -> [String: WatchGroupCompat] {
        let active = Set(activeGroups)
        var next = current.filter { active.contains($0.key) && !succeeded.contains($0.key) }
        for (group, compat) in detected where active.contains(group) {
            next[group] = compat
        }
        return next
    }

    /// Whole-page incompatibility for single-hub configurations; multi-hub configurations show per-group banners.
    static func blockingIncompatibility(groups: [String], incompatible: [String: WatchGroupCompat]) -> WatchGroupCompat? {
        guard groups.count == 1, let only = groups.first else { return nil }
        return incompatible[only]
    }

    /// Multi-hub incompatibility banners in stable `groups` order; empty for single-hub (handled by `blockingIncompatibility`).
    static func incompatibleGroupItems(groups: [String], incompatible: [String: WatchGroupCompat]) -> [WatchIncompatibleGroupItem] {
        guard groups.count > 1 else { return [] }
        return groups.compactMap { g in incompatible[g].map { WatchIncompatibleGroupItem(group: g, compat: $0) } }
    }

    /// True when every configured group is currently rejected at admission.
    static func allGroupsIncompatible(groups: [String], incompatible: [String: WatchGroupCompat]) -> Bool {
        !groups.isEmpty && groups.allSatisfy { incompatible[$0] != nil }
    }

    /// Whether a phone summary is news to the watch. Its application context replays at launch and can arrive late, so
    /// a summary older than what the watch already shows (say, its own direct fetch) must not put old state back (#6257).
    static func acceptsSummary(at: Date, lastUpdate: Date?) -> Bool {
        guard let lastUpdate else { return true }
        return at > lastUpdate
    }

    /// When a summary's data dates from: its own time, never later than now, in case the phone's clock runs ahead.
    static func dataDate(ofSummaryAt at: Date, now: Date = .now) -> Date { min(at, now) }

    /// The agents a phone summary carries, most recently updated first: everyone who needs the user or is working,
    /// however long ago they last updated, and the others up to `limit` in all. The watch replaces its list with the
    /// summary, so a busy agent left out would vanish from the wrist until the next direct fetch (#6257).
    static func summarySessions(_ sessions: [Session], limit: Int = 20) -> [Session] {
        func busy(_ s: Session) -> Bool { s.state == .needsYou || s.state == .working }
        var room = limit - sessions.filter(busy).count
        return sessions.sorted { ($0.updatedAt ?? .distantPast) > ($1.updatedAt ?? .distantPast) }.filter { s in
            if busy(s) { return true }
            guard room > 0 else { return false }
            room -= 1
            return true
        }
    }

    /// The uids the wrist has never been told about: only those get a haptic. A card that vanished with a failed
    /// group and returns when it recovers is already in `seen`, so it stays quiet.
    static func newHapticUids(seen: Set<String>, current: [Interaction]) -> [String] {
        var seen = seen
        return current.map(\.uid).filter { seen.insert($0).inserted }
    }

    /// Whether the cards seen for the first time (`fresh`) call for attention: not a blocked bot's, which is Orca's, nor one that only
    /// shows again because its chat is hidden or shut no more (`revealed`).
    static func buzzes(for fresh: [String], in cards: [Interaction], revealed: Set<SessionKey>) -> Bool {
        let fresh = Set(fresh)
        return cards.contains { fresh.contains($0.uid) && !$0.isWithheld && !revealed.contains($0.sessionKey) }
    }

    /// The uids already buzzed for, oldest first and de-duplicated. New uids append; when more than `limit` are kept
    /// the oldest drop, so the persisted record cannot grow without end. A card answered on the wrist is removed by
    /// the caller before the next save.
    static func rememberSeen(_ stored: [String], adding uids: [String], limit: Int = 200) -> [String] {
        var known = Set(stored)
        var out = stored
        for uid in uids where known.insert(uid).inserted { out.append(uid) }
        if out.count > limit { out.removeFirst(out.count - limit) }
        return out
    }
}
