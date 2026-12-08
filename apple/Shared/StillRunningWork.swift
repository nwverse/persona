import Foundation
import PersonaWire

/// What a closed task's Agent still has running (#25811, hub #25875): the hub closes a task the owner marks done or
/// passes in the app at once, without the main chat's confirmation card, and says in its answer what the task's Agent
/// keeps running (`still_running`), so the app can say so and offer its background work and Undo. Absent when nothing
/// runs, and from a hub before it. Decoded by hand until the generated `TodoStillRunning` lands (#25875); its own name so
/// the two never clash.
nonisolated struct StillRunningWork: Decodable, Equatable, Sendable {
    /// What keeps running, in the hub's order (loop, background, monitor, wake).
    enum Kind: String, Sendable { case loop, background, monitor, wake }

    var machineID: String
    var sessionID: String
    /// The Agent's title.
    var agent: String
    var kinds: [Kind]
    /// When a wake-up is due (with `wake`).
    var wakeAt: Date?

    enum CodingKeys: String, CodingKey {
        case agent, kinds
        case machineID = "machine_id", sessionID = "session_id", wakeAt = "wake_at"
    }

    init(machineID: String, sessionID: String, agent: String, kinds: [Kind], wakeAt: Date? = nil) {
        self.machineID = machineID
        self.sessionID = sessionID
        self.agent = agent
        self.kinds = kinds
        self.wakeAt = wakeAt
    }

    /// Odd fields never fail the answer they came in: a kind this app does not know is left out.
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        machineID = (try? c.decodeIfPresent(String.self, forKey: .machineID)).flatMap { $0 } ?? ""
        sessionID = (try? c.decodeIfPresent(String.self, forKey: .sessionID)).flatMap { $0 } ?? ""
        agent = (try? c.decodeIfPresent(String.self, forKey: .agent)).flatMap { $0 } ?? ""
        var seen = Set<Kind>()
        kinds = ((try? c.decodeIfPresent([String].self, forKey: .kinds)).flatMap { $0 } ?? [])
            .compactMap(Kind.init(rawValue:)).filter { seen.insert($0).inserted }
        wakeAt = (try? c.decodeIfPresent(String.self, forKey: .wakeAt)).flatMap { $0 }.flatMap(JSON.parseDate)
    }

    /// Worth saying: an Agent and at least one thing it keeps running.
    var isSaid: Bool { !sessionID.isEmpty && !kinds.isEmpty }
}

/// A to-do write's answer: the to-do, and what its Agent still runs once the write closed it.
nonisolated struct TodoWriteReply: Sendable {
    var todo: TodoItem
    var stillRunning: StillRunningWork?
}
