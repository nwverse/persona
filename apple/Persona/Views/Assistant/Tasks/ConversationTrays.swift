import Foundation
import PersonaWire

/// A conversation's tray as the manager sorts it (#25810, docs/protocol/protocol.md "Conversation tray"; read since
/// #27118): the hub sends it with the feed answer and as `assistant_tray`, and In Progress is drawn from it, as on the
/// web since #26144. In Progress's number is the tray's; against a hub without trays the entry shows no number and still
/// opens (#25810 D5). The other entries keep the app's own sorting until they move too.
nonisolated enum ConversationTrays {
    /// Whether `next` replaces the tray kept: a new epoch (the manager restarted), or a rev at least as high in the same
    /// one (the web's `newerTray`).
    static func newer(_ next: ConversationTray, than kept: ConversationTray?) -> Bool {
        guard let kept else { return true }
        return kept.epoch != next.epoch || next.rev >= kept.rev
    }

    /// The app's own entries with In Progress as the tray says it (the web's `withTrayRunning`).
    struct Running: Equatable, Sendable {
        var entries: AssistantEntries.Result
        /// Each listed task's root (`task:` taken off the tray's `root`), itself when top-level: what In Progress folds by.
        var roots: [String: String]
        /// The tray's number for In Progress.
        var count: Int
    }

    /// What the tray says of In Progress, applied to the app's entries: the rows the hub lists, in its order and folded
    /// under its roots, and its number. A row is drawn from the app's own row for the same key, wherever the app filed it
    /// (In Progress, shelved, Parked, Persona reviewing); a row the app files under Needs You or To Verify stays there, as
    /// a card the owner just got is newer than the tray, and a row the app knows nothing of yet is left out until it does.
    /// A row the app has in In Progress that the tray does not list stays at the foot: the owner just moved it there (an
    /// answered card) and the next tray says where it goes. Nil without a tray, or one that does not sort In Progress:
    /// the entries are the app's and the number unknown.
    static func running(_ entries: AssistantEntries.Result, tray: ConversationTray?,
                        parent: (String) -> String? = { _ in nil }) -> Running? {
        guard let hub = tray?.entries.running else { return nil }
        var rows: [String: AssistantEntries.Row] = [:]
        for row in entries.running + entries.shelved + entries.parked + entries.review where rows[row.id] == nil { rows[row.id] = row }
        let owners = Set((entries.needsYou + entries.verify).map(\.id))
        let listed = Set(((hub.rows ?? []) + (hub.shelved ?? [])).map(\.key.rawValue))
        var roots: [String: String] = [:]
        func pick(_ list: [ConversationTrayRow]?) -> [AssistantEntries.Row] {
            (list ?? []).compactMap { r -> AssistantEntries.Row? in
                guard !owners.contains(r.key.rawValue), let row = rows[r.key.rawValue] else { return nil }
                if case .task(let id, _, _) = row {
                    let root = r.root?.rawValue ?? ""
                    roots[id] = root.hasPrefix("task:") ? String(root.dropFirst("task:".count)) : id
                }
                return row
            }
        }
        var running = pick(hub.rows)
        let shelved = pick(hub.shelved)
        let foot = entries.running.filter { !listed.contains($0.id) }
        // the app's own roots over its In Progress, as it folds without a tray (the web's `runningRoots`)
        let ownRoots = ActionTrayContent.taskRoots(entries.running.compactMap { if case .task(let id, _, _) = $0 { id } else { nil } },
                                                   parent: parent)
        for row in foot {
            running.append(row)
            if case .task(let id, _, _) = row { roots[id] = ownRoots[id] ?? id }
        }
        let taken = Set((running + shelved).map(\.id))
        var out = entries
        out.running = running
        out.shelved = shelved
        out.parked = entries.parked.filter { !taken.contains($0.id) }
        out.review = entries.review.filter { !taken.contains($0.id) }
        return Running(entries: out, roots: roots, count: hub.n)
    }
}
