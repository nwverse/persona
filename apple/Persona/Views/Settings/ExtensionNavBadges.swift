import Observation

/// Whether an extension's badges count in navigation (#53043): what its hub last said and, drawn over that, what the owner
/// just chose. Its entries, what they add up to on Settings and its own switch all read it here, so they change together.
@MainActor @Observable final class ExtensionNavBadges {
    /// One assistant's extension on one hub: an answer that comes after a switch to another stays with its own.
    nonisolated struct Key: Hashable, Sendable {
        let hub: String
        let group: String
        /// The assistant's id, the default one's too (nil until the roster is read), so that making another one the default
        /// does not hand it this one's.
        let assistant: String?
        let owner: String
    }

    /// One tap on the switch. Its id keeps a save that ends late from ending a later tap's.
    private struct Choice {
        let id: Int
        let key: Key
        let on: Bool
        /// When the hub took it; nil while it is being sent.
        var takenAt: Int?
        /// The list is being read for it: an event meanwhile may still be from before it.
        var reading = false
    }

    /// The hub's last word on each, from a read or an event, never from a save's answer: that one may be older than an event
    /// that came before it.
    private var said: [Key: Bool] = [:]
    private var choices: [Choice] = []
    /// The moment each of those words holds for.
    @ObservationIgnored private var saidAt: [Key: Int] = [:]
    @ObservationIgnored private var clock = 0

    /// nil: nothing heard yet.
    func isOn(_ key: Key) -> Bool? { choices.last { $0.key == key }?.on ?? said[key] }
    func isSending(_ key: Key) -> Bool { choices.contains { $0.key == key && $0.takenAt == nil } }

    /// The moment a read is asked for, to hand to `hear` with its answer.
    func now() -> Int {
        clock += 1
        return clock
    }

    /// The hub's word. A read's holds for when it was asked (`asked`), an event's for when it came, and the newest stands. It
    /// shows once it is newer than what the owner chose.
    func hear(_ on: Bool, for key: Key, asked: Int? = nil) {
        let at = asked ?? now()
        if at >= saidAt[key] ?? 0 {
            saidAt[key] = at
            if said[key] != on { said[key] = on }
        }
        let settles = { (choice: Choice) -> Bool in
            guard choice.key == key, let taken = choice.takenAt else { return false }
            return at > taken && (asked != nil || !choice.reading)
        }
        if choices.contains(where: settles) { choices.removeAll(where: settles) }
    }

    /// Shows `on` from now on; the id is for what becomes of it.
    func choose(_ on: Bool, for key: Key) -> Int {
        let id = now()
        choices.append(Choice(id: id, key: key, on: on))
        return id
    }

    /// The hub took it, and the list is read again: what that says shows, and this until then.
    func taken(_ id: Int) {
        guard let i = choices.firstIndex(where: { $0.id == id }) else { return }
        let key = choices[i].key
        choices[i].takenAt = now()
        choices[i].reading = true
        choices.removeAll { $0.key == key && $0.id < id }
    }

    /// That read ended. When it did not say (it failed), this still shows, until the next read or event that does.
    func readEnded(for id: Int) {
        guard let i = choices.firstIndex(where: { $0.id == id }) else { return }
        choices[i].reading = false
    }

    /// The hub did not take it: what the hub last said shows again.
    func drop(_ id: Int) {
        choices.removeAll { $0.id == id }
    }
}
