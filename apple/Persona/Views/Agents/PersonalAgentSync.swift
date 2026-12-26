import Foundation

/// What the hub's `agents` events named since a list listener last looked (`PersonalAgentSync.changes()`).
/// Empty `session_ids` (or a reconnect) sets `everything = true`; bursts while a listener is busy fold together
/// without dropping either named session IDs or a full-reload signal.
nonisolated struct PersonalAgentChange: Equatable, Sendable {
    var sessionIDs: Set<String> = []
    /// Full refresh needed: an event had empty `session_ids` (prefs, removed list, source status, or reconnect).
    var everything = false

    static let all = PersonalAgentChange(everything: true)

    static func from(_ ids: [String]) -> Self {
        ids.isEmpty ? .all : Self(sessionIDs: Set(ids))
    }

    func merged(_ other: Self) -> Self {
        Self(sessionIDs: sessionIDs.union(other.sessionIDs), everything: everything || other.everything)
    }
}

/// The hub's `{"type":"agents","session_ids":[…]}` events: lists and open sessions re-pull on them. An empty list
/// means "something changed" and wakes every listener for a full reload; named IDs let lists re-read rows only.
@MainActor
final class PersonalAgentSync {
    static let shared = PersonalAgentSync()

    /// Re-read source status (`GET /api/v1/agents`) alongside a named-session refresh once the last successful read
    /// is this old, matching web `SOURCES_FRESH_MS` (60 s).
    nonisolated static let sourcesFreshness: Duration = .seconds(60)

    private var listListeners: [UUID: AsyncStream<PersonalAgentChange>.Continuation] = [:]
    private var sessionListeners: [UUID: (id: String, cont: AsyncStream<Void>.Continuation)] = [:]

    /// Fires on every list event, preserving named `session_ids` versus empty full-reload signals. Bursts fold
    /// together without losing `everything` or any named session ID.
    func changes() -> AsyncStream<PersonalAgentChange> {
        AsyncStream(bufferingPolicy: .bufferingNewest(1)) { cont in
            let key = UUID()
            listListeners[key] = cont
            cont.onTermination = { [weak self] _ in Task { @MainActor in self?.listListeners[key] = nil } }
        }
    }

    /// Fires on events touching one session (or an empty-list event). Bursts collapse into one.
    func changes(of id: String) -> AsyncStream<Void> {
        AsyncStream(bufferingPolicy: .bufferingNewest(1)) { cont in
            let key = UUID()
            sessionListeners[key] = (id, cont)
            cont.onTermination = { [weak self] _ in Task { @MainActor in self?.sessionListeners[key] = nil } }
        }
    }

    func received(_ ids: [String]) {
        let change = PersonalAgentChange.from(ids)
        for cont in listListeners.values {
            if case .dropped(let unread) = cont.yield(change) {
                cont.yield(unread.merged(change))
            }
        }
        for l in sessionListeners.values where ids.isEmpty || ids.contains(l.id) {
            l.cont.yield()
        }
    }
}
