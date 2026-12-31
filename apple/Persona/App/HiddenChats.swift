import Foundation
import Observation

/// The chats of waiting cards that work in folders the user hides, by the hub's last word on each. No page of a list has them, so the app
/// asks for each by its id (`AppModel.lookUpCardSessions`), and an answer without a row says nothing: it is the same when the hub could
/// not ask the chat's computer. What was said holds until the hub says otherwise, also from the first frame after a restart.
/// Kept per account, ids only: the same computer and chat on another hub or for another account are others.
@MainActor @Observable final class HiddenChats {
    static let limit = 200
    private static let file = "hidden-chats"

    /// Those of the accounts the app has now.
    private(set) var now: Set<SessionKey> = []

    @ObservationIgnored var account: (_ group: String) -> String? = { _ in nil }
    @ObservationIgnored private var kept: [String: Set<SessionKey>] = [:]
    @ObservationIgnored private let folder: URL?

    init(folder: URL? = nil) { self.folder = folder }

    func contains(_ key: SessionKey) -> Bool { !now.isEmpty && now.contains(key) }

    /// Before anything saved is shown.
    func restore() {
        for (account, chats) in LocalStateStore.load(Self.file, as: [String: Set<SessionKey>].self, in: folder) ?? [:] where kept[account] == nil {
            kept[account] = chats
        }
        publish()
    }

    /// What the hub said of `key`. `waiting`: the chats a card waits in, which stay when there are too many.
    func note(_ key: SessionKey, hidden: Bool, waiting: Set<SessionKey>) {
        let account = account(key.group) ?? ""
        var chats = kept[account] ?? []
        guard hidden ? chats.insert(key).inserted : chats.remove(key) != nil else { return }
        if chats.count > Self.limit { chats.formIntersection(waiting.union([key])) }
        kept[account] = chats.isEmpty ? nil : chats
        LocalStateStore.saveIfChanged(Self.file, kept, in: folder)
        publish()
    }

    /// Again after a group has another account.
    func publish() {
        var next = Set<SessionKey>()
        for (account, chats) in kept { next.formUnion(chats.lazy.filter { (self.account($0.group) ?? "") == account }) }
        if next != now { now = next }
    }
}
