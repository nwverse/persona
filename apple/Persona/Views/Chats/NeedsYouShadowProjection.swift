import Foundation
import PersonaWire
#if DEBUG && os(iOS) // PersonaCore is linked into the iPhone app only (apple/project.yml)
import OSLog
import PersonaCore
#endif

#if DEBUG && os(iOS)
/// One complete Needs You snapshot as the Agents list reads it. Immutable and value-typed so the comparison runs off
/// the main actor without touching view state.
nonisolated struct NeedsYouShadowSnapshot: Sendable {
    var sessions: [Session]
    var interactions: [Interaction]
    var mutes: Pins
    var quiet: Set<String>
    var multiHub: Bool
}

/// The sanitized difference record: fixed domain/rule names, counts and flags only, never titles, names, paths or IDs.
nonisolated struct NeedsYouShadowMismatch: Error, Equatable, Sendable {
    let domain = "needs_you"
    let rule: String
    let sessions: Int
    let interactions: Int
    let muted: Int
    let quiet: Int
    let rows: Int
    let badgeRows: Int
    let badge: Int
    let header: Int
    let hasView: Bool
    let multiHub: Bool

    init(rule: String, snapshot: NeedsYouShadowSnapshot?, rows: Int = 0, badgeRows: Int = 0, badge: Int = 0, header: Int = 0) {
        self.rule = rule
        sessions = snapshot?.sessions.count ?? 0
        interactions = snapshot?.interactions.count ?? 0
        muted = snapshot.map { $0.mutes.sessions.count + $0.mutes.spaces.count + $0.mutes.allowed.count } ?? 0
        quiet = snapshot?.quiet.count ?? 0
        self.rows = rows
        self.badgeRows = badgeRows
        self.badge = badge
        self.header = header
        hasView = snapshot?.sessions.contains { $0.view != nil } ?? false
        multiHub = snapshot?.multiHub ?? false
    }
}

nonisolated struct NeedsYouShadowToken: Equatable, Sendable {
    let revision: UInt64
    let fingerprint: Int

    init(snapshot: NeedsYouShadowSnapshot, revision: UInt64) {
        self.revision = revision
        var hasher = Hasher()
        hasher.combine(revision)
        hasher.combine(snapshot.sessions)
        hasher.combine(snapshot.interactions)
        hasher.combine(snapshot.mutes)
        hasher.combine(snapshot.quiet)
        hasher.combine(snapshot.multiHub)
        fingerprint = hasher.finalize()
    }
}

nonisolated struct NeedsYouShadowOutcome: Equatable, Sendable {
    var compared: Bool
    var rules: [String]
}

/// The core's needs_you result. Rows keep the shared fixture shape (`agent:<machine>/<session>` or `card:<id>`).
nonisolated struct NeedsYouCoreProjection: Decodable, Equatable, Sendable {
    struct Row: Decodable, Equatable, Sendable {
        let id: String
        let cards: [String]
    }

    let rows: [Row]
    let badgeRows: [Row]
    let badge: Int
    let header: Int
    let botHomes: Int

    enum CodingKeys: String, CodingKey {
        case rows, badge, header
        case badgeRows = "badge_rows"
        case botHomes = "bot_homes"
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        rows = try container.decode([Row].self, forKey: .rows)
        badgeRows = try container.decode([Row].self, forKey: .badgeRows)
        badge = try container.decode(Int.self, forKey: .badge)
        header = try container.decode(Int.self, forKey: .header)
        botHomes = try container.decodeIfPresent(Int.self, forKey: .botHomes) ?? 0
    }
}

/// The comparable shape of the Needs You projection. Native fields come from the production `AgentsNeedsYou` rules
/// over the submitted snapshot, never from a second implementation.
nonisolated struct NeedsYouComparable: Equatable, Sendable {
    struct Row: Equatable, Sendable {
        var id: String
        var cards: [String]
    }

    var rows: [Row]
    var badgeRows: [Row]
    var badge: Int
    var header: Int
    var botHomes: Int

    init(native snapshot: NeedsYouShadowSnapshot) {
        let byKey = Dictionary(snapshot.sessions.map { ($0.key, $0) }, uniquingKeysWith: { a, _ in a })
        let listed = SideFold.fold(snapshot.sessions, groups: [""]).listed
        let pending = snapshot.interactions.sorted { ($0.createdAt ?? .distantPast) < ($1.createdAt ?? .distantPast) }
        let waiting = AgentsNeedsYou.waiting(listed)
        let nativeRows = AgentsNeedsYou.rows(cards: AgentsNeedsYou.cards(pending, session: { byKey[$0] }), waiting: waiting)
        func place(_ key: SessionKey) -> TabBadges.Place {
            TabBadges.place(key, session: byKey[key], quiet: snapshot.quiet.contains(AppModel.pinKey(session: key)), mutes: snapshot.mutes)
        }
        let counted = AgentsNeedsYou.counted(nativeRows, session: { byKey[$0] }, place: place)
        rows = nativeRows.map { Row(id: $0.id, cards: $0.cards.map(\.id)) }
        header = counted.count
        // As AppModel.countBadges counts it: every pending card but a directory-hidden session's, every waiting session.
        let visible = pending.filter { byKey[$0.sessionKey]?.hiddenByDirectory != true }
        let badgeCandidates = AgentsNeedsYou.rows(cards: visible, waiting: waiting)
        let countedForBadge = AgentsNeedsYou.counted(badgeCandidates, session: { byKey[$0] }, place: place)
        badgeRows = countedForBadge.map { Row(id: $0.id, cards: $0.cards.map(\.id)) }
        badge = AgentsNeedsYou.badge(badgeCandidates, session: { byKey[$0] }, place: place)
        botHomes = AgentsNeedsYou.botHomes(badgeCandidates, session: { byKey[$0] }, place: place)
    }

    init(core projection: NeedsYouCoreProjection) {
        rows = projection.rows.map { Row(id: $0.id, cards: $0.cards) }
        badgeRows = projection.badgeRows.map { Row(id: $0.id, cards: $0.cards) }
        badge = projection.badge
        header = projection.header
        botHomes = projection.botHomes
    }

    static func differences(native: Self, core: Self) -> [String] {
        var rules: [String] = []
        func add(_ rule: String) { if !rules.contains(rule) { rules.append(rule) } }
        func compareRows(_ nativeRows: [Row], _ coreRows: [Row], membership: String, order: String, cards: String) {
            let nativeIDs = nativeRows.map(\.id)
            let coreIDs = coreRows.map(\.id)
            if Set(nativeIDs) != Set(coreIDs) { add(membership) }
            if nativeIDs != coreIDs { add(order) }
            let nativeCards = Dictionary(nativeRows.map { ($0.id, $0.cards) }, uniquingKeysWith: { a, _ in a })
            let coreCards = Dictionary(coreRows.map { ($0.id, $0.cards) }, uniquingKeysWith: { a, _ in a })
            for (id, value) in nativeCards where coreCards[id] != nil && coreCards[id] != value {
                add(cards)
            }
        }
        compareRows(native.rows, core.rows, membership: "row-membership", order: "row-order", cards: "row-cards")
        compareRows(native.badgeRows, core.badgeRows, membership: "badge-membership", order: "badge-order", cards: "badge-cards")
        if native.badge != core.badge || native.header != core.header { add("badge-count") }
        if native.botHomes != core.botHomes { add("bot-homes") }
        return rules
    }
}

nonisolated enum NeedsYouShadowInput {
    private struct Payload: Encodable {
        let sessions: [Session]
        let interactions: [Interaction]
        let mutes: Pins
        let quiet: [String]
    }

    static func encode(_ snapshot: NeedsYouShadowSnapshot) throws -> String {
        let payload = Payload(sessions: snapshot.sessions, interactions: snapshot.interactions,
                              mutes: snapshot.mutes, quiet: snapshot.quiet.sorted())
        return String(decoding: try shadowJSONEncoder().encode(payload), as: UTF8.self)
    }
}

nonisolated enum NeedsYouShadowComparator {
    static func compare(_ snapshot: NeedsYouShadowSnapshot,
                        project: @Sendable (String) throws -> String = PersonaCoreProjections.needsYou) -> NeedsYouShadowOutcome {
        // The shared core projects a manager snapshot without a view and without hub groups; a local gap is reported
        // under its own rule instead of being fed to the core or silently dropped.
        if snapshot.multiHub || snapshot.sessions.contains(where: { !$0.group.isEmpty }) {
            return .init(compared: false, rules: ["multi-hub-gap"])
        }
        if snapshot.sessions.contains(where: { $0.view != nil }) {
            return .init(compared: false, rules: ["agent-view-gap"])
        }
        let keys = Set(snapshot.sessions.map(\.key))
        if snapshot.interactions.contains(where: { !$0.sessionID.isEmpty && !keys.contains($0.sessionKey) }) {
            return .init(compared: false, rules: ["orphan-card-session-gap"])
        }
        let json: String
        do { json = try NeedsYouShadowInput.encode(snapshot) }
        catch { return .init(compared: false, rules: ["input-encode-error"]) }
        let output: String
        do { output = try project(json) }
        catch { return .init(compared: true, rules: ["core-call-error"]) }
        let core: NeedsYouCoreProjection
        do { core = try JSONDecoder().decode(NeedsYouCoreProjection.self, from: Data(output.utf8)) }
        catch { return .init(compared: true, rules: ["core-decode-error"]) }
        let native = NeedsYouComparable(native: snapshot)
        let coreComparable = NeedsYouComparable(core: core)
        return .init(compared: true, rules: NeedsYouComparable.differences(native: native, core: coreComparable))
    }
}

/// A latest-only serial worker: it compares off the main actor and reports sanitized differences only.
nonisolated final class NeedsYouShadow: @unchecked Sendable {
    typealias Report = @Sendable (NeedsYouShadowMismatch) -> Void
    private let core: Core
    private let queue: ProjectionShadowQueue<NeedsYouShadowSnapshot>

    init(report: @escaping Report, project: (@Sendable (String) throws -> String)? = nil) {
        let core = Core(report: report, project: project ?? PersonaCoreProjections.needsYou)
        self.core = core
        queue = ProjectionShadowQueue(compare: { core.compare($0) }, drained: { core.drainSummary() })
    }

    var isIdle: Bool { queue.isIdle }

    func submit(_ snapshot: NeedsYouShadowSnapshot, token: NeedsYouShadowToken? = nil) {
        let token = token ?? NeedsYouShadowToken(snapshot: snapshot, revision: 0)
        guard core.accept(token) else { return }
        queue.submit(snapshot)
    }

    private nonisolated final class Core: @unchecked Sendable {
        private let lock = NSLock()
        private var lastToken: NeedsYouShadowToken?
        private var compared = 0
        private var mismatches = 0
        private var reportedCompared = -1
        private let report: Report
        private let project: @Sendable (String) throws -> String

        init(report: @escaping Report, project: @escaping @Sendable (String) throws -> String) {
            self.report = report
            self.project = project
        }

        func accept(_ token: NeedsYouShadowToken) -> Bool {
            lock.lock()
            defer { lock.unlock() }
            if lastToken == token { return false }
            lastToken = token
            return true
        }

        func compare(_ snapshot: NeedsYouShadowSnapshot) {
            let outcome = NeedsYouShadowComparator.compare(snapshot, project: project)
            if outcome.compared {
                lock.lock()
                compared += 1
                lock.unlock()
            }
            var rows = 0, badgeRows = 0, badge = 0, header = 0
            if outcome.compared {
                let native = NeedsYouComparable(native: snapshot)
                rows = native.rows.count
                badgeRows = native.badgeRows.count
                badge = native.badge
                header = native.header
            }
            for rule in outcome.rules {
                if outcome.compared && !Self.scopeRules.contains(rule) {
                    lock.lock()
                    mismatches += 1
                    lock.unlock()
                }
                report(NeedsYouShadowMismatch(rule: rule, snapshot: snapshot, rows: rows, badgeRows: badgeRows, badge: badge, header: header))
            }
        }

        func drainSummary() {
            lock.lock()
            guard compared > reportedCompared else {
                lock.unlock()
                return
            }
            reportedCompared = compared
            let compared = compared, mismatches = mismatches
            lock.unlock()
            report(NeedsYouShadowMismatch(rule: "summary-compared-\(compared)-mismatches-\(mismatches)", snapshot: nil))
        }

        private static let scopeRules: Set<String> = [
            "multi-hub-gap", "agent-view-gap", "orphan-card-session-gap",
            "input-encode-error", "core-call-error", "core-decode-error",
        ]
    }
}

/// A cheap launch-owned switch. The view submits immutable snapshots; this object never publishes view state.
@MainActor final class NeedsYouShadowObserver {
    private var worker: NeedsYouShadow?
    private var checked = false
    var enabled: Bool { worker != nil }

    init() {}
    init(testWorker: NeedsYouShadow?) {
        worker = testWorker
        checked = true
    }

    func enable() {
        guard !checked else { return }
        checked = true
        guard ProcessInfo.processInfo.arguments.contains("-showNeedsYouShadow") else { return }
        worker = NeedsYouShadow(report: Self.report)
    }

    func submit(sessions: [Session], interactions: [Interaction], mutes: Pins, quiet: Set<String>,
                multiHub: Bool, revision: UInt64) {
        guard let worker else { return }
        let snapshot = NeedsYouShadowSnapshot(sessions: sessions, interactions: interactions, mutes: mutes,
                                              quiet: quiet, multiHub: multiHub)
        worker.submit(snapshot, token: NeedsYouShadowToken(snapshot: snapshot, revision: revision))
    }

    private static nonisolated func report(_ mismatch: NeedsYouShadowMismatch) {
        os_log(.error, log: OSLog(subsystem: "Persona.Diagnostics", category: "NeedsYouShadow"),
               "domain=%{public}@ rule=%{public}@ sessions=%d interactions=%d muted=%d quiet=%d rows=%d badge_rows=%d badge=%d header=%d has_view=%{public}@ multi_hub=%{public}@",
               mismatch.domain, mismatch.rule, mismatch.sessions, mismatch.interactions, mismatch.muted, mismatch.quiet,
               mismatch.rows, mismatch.badgeRows, mismatch.badge, mismatch.header,
               mismatch.hasView ? "yes" : "no", mismatch.multiHub ? "yes" : "no")
    }
}
#else
/// Zero-cost stub outside Debug iOS: no PersonaCore import, no worker, no shadow calls.
@MainActor final class NeedsYouShadowObserver {
    var enabled: Bool { false }
    init() {}
    func enable() {}
    func submit(sessions: [Session], interactions: [Interaction], mutes: Pins, quiet: Set<String>,
                multiHub: Bool, revision: UInt64) {}
}
#endif
