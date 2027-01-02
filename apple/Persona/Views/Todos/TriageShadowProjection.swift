import Foundation
import PersonaWire
#if DEBUG && os(iOS) // PersonaCore is linked into the iPhone app only (apple/project.yml)
import OSLog
import PersonaCore
#endif

#if DEBUG && os(iOS)
/// One complete To-dos snapshot as the list reads it. Immutable and value-typed so the comparison runs off the main
/// actor without touching view state.
nonisolated struct TriageShadowSnapshot: Sendable {
    var now: Date
    var sessions: [Session]
    var todos: [TodoItem]
    var restored: [String: Date]
    var views: [String: TodoSummary]
    var calendar: Calendar
    var includeQuiet: Bool
}

/// The sanitized difference record: fixed domain/rule names, counts and flags only, never titles, names, notes, paths
/// or IDs.
nonisolated struct TriageShadowMismatch: Error, Equatable, Sendable {
    let domain = "triage"
    let rule: String
    let sessions: Int
    let todos: Int
    let visibleTodos: Int
    let views: Int
    let restored: Int
    let includeQuiet: Bool
    let calendarIsUTC: Bool
    let hasConcern: Bool
    let hasParked: Bool
    let hasViews: Bool
    let hasPartOf: Bool
    let hasWait: Bool
    let hasPendingCards: Bool

    init(rule: String, snapshot: TriageShadowSnapshot?) {
        self.rule = rule
        sessions = snapshot?.sessions.count ?? 0
        todos = snapshot?.todos.count ?? 0
        let visible = snapshot.map { $0.includeQuiet ? $0.todos : $0.todos.filter { !$0.quiet } } ?? []
        visibleTodos = visible.count
        views = snapshot?.views.count ?? 0
        restored = snapshot?.restored.count ?? 0
        includeQuiet = snapshot?.includeQuiet ?? false
        calendarIsUTC = snapshot.map { $0.calendar.timeZone.secondsFromGMT() == 0 } ?? false
        hasConcern = visible.contains { $0.isConcern }
        hasParked = visible.contains { $0.supervision?.state == "parked" }
        hasViews = snapshot.map { value in visible.contains { value.views[$0.id] != nil } } ?? false
        hasPartOf = visible.contains { $0.partOf != nil }
        hasWait = visible.contains { $0.corePhase == "waiting" && $0.wait != nil }
        hasPendingCards = snapshot?.sessions.contains { $0.pendingInteractions > 0 && $0.state != .needsYou } ?? false
    }
}

nonisolated struct TriageShadowToken: Equatable, Sendable {
    let revision: UInt64
    let fingerprint: Int

    init(snapshot: TriageShadowSnapshot, todosRevision: UInt64, viewsRevision: UInt64) {
        revision = todosRevision &+ (viewsRevision << 32)
        var hasher = Hasher()
        hasher.combine(todosRevision)
        hasher.combine(viewsRevision)
        hasher.combine(snapshot.now)
        hasher.combine(snapshot.sessions)
        hasher.combine(snapshot.todos)
        for key in snapshot.restored.keys.sorted() {
            hasher.combine(key)
            hasher.combine(snapshot.restored[key])
        }
        for key in snapshot.views.keys.sorted() {
            hasher.combine(key)
            hasher.combine(snapshot.views[key])
        }
        hasher.combine(snapshot.calendar)
        hasher.combine(snapshot.includeQuiet)
        fingerprint = hasher.finalize()
    }
}

nonisolated struct TriageShadowOutcome: Equatable, Sendable {
    var compared: Bool
    var rules: [String]
}

nonisolated struct TriageCoreDecision: Decodable, Equatable, Sendable {
    let section: String
    let rule: String
    let last: String
}

nonisolated struct TriageCoreGroups: Decodable, Equatable, Sendable {
    let sections: [String: [[String]]]
    let open: Int
    let shelved: Int
    let finished: Int
    let cancelled: Int

    enum CodingKeys: String, CodingKey {
        case sections, open, shelved, finished, cancelled
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        sections = try container.decode([String: [[String]]].self, forKey: .sections)
        open = try container.decode(Int.self, forKey: .open)
        shelved = try container.decode(Int.self, forKey: .shelved)
        finished = try container.decode(Int.self, forKey: .finished)
        cancelled = try container.decodeIfPresent(Int.self, forKey: .cancelled) ?? 0
    }
}

nonisolated struct TriageCoreRelated: Decodable, Equatable, Sendable {
    let keys: [String]
}

/// The comparable shape of the To-dos triage projection. Native fields come from the production `TodoTriageLogic`
/// rules over the submitted snapshot, never from a second implementation.
nonisolated struct TriageComparable: Equatable, Sendable {
    struct Decision: Equatable, Sendable {
        var section: String
        var rule: String
        var last: Date
    }

    struct Groups: Equatable, Sendable {
        var sections: [String: [[String]]]
        var open: Int
        var shelved: Int
        var finished: Int
        var cancelled: Int
    }

    static func visibleTodos(_ snapshot: TriageShadowSnapshot) -> [TodoItem] {
        snapshot.includeQuiet ? snapshot.todos : snapshot.todos.filter { !$0.quiet }
    }

    static func decision(_ todo: TodoItem, snapshot: TriageShadowSnapshot,
                         lookup: @escaping TodosLogic.SessionLookup) -> Decision {
        let result = TodoTriageLogic.triage(todo, lookup: lookup, now: snapshot.now,
                                            restoredAt: snapshot.restored[todo.id], superseded: false,
                                            calendar: snapshot.calendar, view: nil)
        return Decision(section: result.section.rawValue, rule: result.rule.rawValue, last: result.last)
    }

    static func decision(core: TriageCoreDecision) -> Decision {
        Decision(section: core.section, rule: core.rule, last: JSON.parseDate(core.last) ?? .distantPast)
    }

    static func nativeResult(_ snapshot: TriageShadowSnapshot,
                             lookup: @escaping TodosLogic.SessionLookup) -> TodoTriageResult {
        let visible = visibleTodos(snapshot)
        return TodoTriageLogic.triageTodos(visible, lookup: lookup, now: snapshot.now, restored: [:],
                                           quiet: true, calendar: snapshot.calendar, views: [:],
                                           allTodos: snapshot.todos)
    }

    static func groups(native result: TodoTriageResult) -> Groups {
        var sections: [String: [[String]]] = [:]
        for section in TodoSection.allCases {
            let rows = result.groups(section).map { $0.members.map(\.id) }
            if !rows.isEmpty { sections[section.rawValue] = rows }
        }
        return Groups(sections: sections, open: result.open, shelved: result.shelved,
                      finished: result.finished, cancelled: result.cancelled)
    }

    /// Each member's own production placement, including superseded and roll-up decisions, by id.
    static func placements(_ result: TodoTriageResult) -> [String: TodoTriage] {
        var out: [String: TodoTriage] = [:]
        for section in TodoSection.allCases {
            for group in result.groups(section) {
                for (id, triage) in group.triage { out[id] = triage }
            }
        }
        return out
    }

    static func groups(core: TriageCoreGroups) -> Groups {
        let sections = core.sections.filter { !$0.value.isEmpty }
        return Groups(sections: sections, open: core.open, shelved: core.shelved,
                      finished: core.finished, cancelled: core.cancelled)
    }

    struct GroupCounts: Equatable, Sendable {
        var open: Int
        var shelved: Int
        var finished: Int
        var cancelled: Int
    }

    /// The sections restricted to the members `predicate` keeps; empty rows and sections are dropped.
    static func sections(_ sections: [String: [[String]]], keeping predicate: (String) -> Bool) -> [String: [[String]]] {
        var out: [String: [[String]]] = [:]
        for (section, rows) in sections {
            let kept = rows.map { $0.filter(predicate) }.filter { !$0.isEmpty }
            if !kept.isEmpty { out[section] = kept }
        }
        return out
    }

    /// The bucket one to-do contributes to a count total.
    enum CountBucket: Equatable, Sendable {
        case open, shelved, finished, cancelled
    }

    /// The production `TodoTriageLogic.triageTodos` count for one placement: cancelled and shelved by section, open by
    /// `countsAsOpen`, and the rest finished.
    static func nativeBucket(_ todo: TodoItem, _ triage: TodoTriage) -> CountBucket {
        if triage.section == .cancelled { return .cancelled }
        if triage.section == .shelved { return .shelved }
        return TodoTriageLogic.countsAsOpen(todo, triage) ? .open : .finished
    }

    /// The shared core's `triage.rs` count for one placement: cancelled, shelved and done by section, `just_done` with
    /// the `closed` rule finished, and the rest open.
    static func coreBucket(_ decision: Decision) -> CountBucket {
        switch decision.section {
        case "cancelled": return .cancelled
        case "shelved": return .shelved
        case "done": return .finished
        case "just_done" where decision.rule == "closed": return .finished
        default: return .open
        }
    }

    static func buckets(native todos: [TodoItem], placements: [String: TodoTriage]) -> [String: CountBucket] {
        var out: [String: CountBucket] = [:]
        for todo in todos {
            guard let triage = placements[todo.id] else { continue }
            out[todo.id] = nativeBucket(todo, triage)
        }
        return out
    }

    static func buckets(core decisions: [String: Decision], native placements: [String: TodoTriage],
                        sections: [String: [[String]]]) -> [String: CountBucket] {
        var sectionOf: [String: String] = [:]
        for (section, rows) in sections {
            for row in rows {
                for id in row { sectionOf[id] = section }
            }
        }
        var out: [String: CountBucket] = [:]
        for (id, decision) in decisions {
            let bucket = coreBucket(decision)
            // Core's single-to-do operation always decides with superseded false, while its grouped rows apply
            // coverage. A failed start that native supersedes and the core's rows place under done or just_done is
            // counted finished by the core.
            if bucket == .open, let placement = placements[id], placement.section == .done,
               placement.rule == .superseded, sectionOf[id] == "done" || sectionOf[id] == "just_done" {
                out[id] = .finished
            } else {
                out[id] = bucket
            }
        }
        return out
    }

    /// Counts per to-do bucket, attributed from each to-do's own placement instead of its merged row's section.
    static func counts(_ buckets: [String: CountBucket], ids: Set<String>) -> GroupCounts {
        var open = 0, shelved = 0, finished = 0, cancelled = 0
        for id in ids {
            guard let bucket = buckets[id] else { continue }
            switch bucket {
            case .open: open += 1
            case .shelved: shelved += 1
            case .finished: finished += 1
            case .cancelled: cancelled += 1
            }
        }
        return GroupCounts(open: open, shelved: shelved, finished: finished, cancelled: cancelled)
    }

    static func relatedKeys(_ todo: TodoItem) -> [String] { TodoTriageLogic.relatedKeys(todo) }
}

nonisolated enum TriageShadowInput {
    static func encodeJSON<T: Encodable>(_ value: T) throws -> String {
        String(decoding: try shadowJSONEncoder().encode(value), as: UTF8.self)
    }

    static func triage(now: String, sessionsJSON: String, todoJSON: String, restoredAt: String?) -> String {
        var fields = #""now":"# + quote(now) + #","sessions":"# + sessionsJSON + #","todo":"# + todoJSON
        if let restoredAt { fields += #","restored_at":"# + quote(restoredAt) }
        return #"{"operation":"triage","input":{"# + fields + "}}"
    }

    static func groups(now: String, sessionsJSON: String, todosJSON: String, includeQuiet: Bool) -> String {
        #"{"operation":"groups","input":{"now":"# + quote(now) + #","sessions":"# + sessionsJSON
            + #","todos":"# + todosJSON + #","include_quiet":"# + (includeQuiet ? "true" : "false") + "}}"
    }

    static func related(todoJSON: String) -> String {
        #"{"operation":"related","input":{"todo":"# + todoJSON + "}}"
    }

    private static func quote(_ text: String) -> String {
        let data = (try? JSONSerialization.data(withJSONObject: [text])) ?? Data("[]".utf8)
        let array = String(decoding: data, as: UTF8.self)
        return String(array.dropFirst().dropLast())
    }
}

nonisolated enum TriageShadowComparator {
    static let scopeRules: Set<String> = [
        "missing-timestamp-gap", "views-gap", "due-date-timezone-gap", "wait-state-schema-gap",
        "restored-gap", "part-of-rollup-gap", "pending-card-state-gap",
        "input-encode-error", "core-call-error", "core-decode-error",
    ]

    static func compare(_ snapshot: TriageShadowSnapshot,
                        project: @Sendable (String) throws -> String = PersonaCoreProjections.triage) -> TriageShadowOutcome {
        let visible = TriageComparable.visibleTodos(snapshot)
        var rules: [String] = []
        var compared = false
        func add(_ rule: String) { if !rules.contains(rule) { rules.append(rule) } }
        // The shared core requires created_at/updated_at on every todo and updated_at on every session.
        if visible.contains(where: { $0.createdAt == nil || $0.updatedAt == nil })
            || snapshot.sessions.contains(where: { $0.updatedAt == nil }) {
            return .init(compared: false, rules: ["missing-timestamp-gap"])
        }
        let hasViews = visible.contains { snapshot.views[$0.id] != nil }
        let hasRestored = visible.contains { snapshot.restored[$0.id] != nil }
        let hasConcern = visible.contains { $0.isConcern }
        let hasParked = visible.contains { $0.supervision?.state == "parked" }
        let hasPartOf = visible.contains { $0.partOf != nil }
        let hasWait = visible.contains { $0.corePhase == "waiting" && $0.wait != nil }
        let dueTimezone = snapshot.calendar.timeZone.secondsFromGMT() != 0 && visible.contains { $0.dueDate != nil }
        let lookup = TodosLogic.makeSessionLookup(snapshot.sessions)
        // Apple's triage treats any pending card on an active agent as asking even with an explicit state; the shared
        // core only falls back to pending cards when the session has no state (and Apple's encoder always writes one).
        let pendingCardGap = visible.contains { todo in
            todo.activeAgents.contains { agent in
                guard let session = lookup(agent.machineID, agent.sessionID) else { return false }
                return session.pendingInteractions > 0 && session.state != .needsYou
            }
        }
        let nowText = JSON.formatISO8601(snapshot.now, fractional: true)
        let sessionsJSON: String
        do { sessionsJSON = try TriageShadowInput.encodeJSON(snapshot.sessions) }
        catch { return .init(compared: false, rules: ["input-encode-error"]) }
        var todoJSONs: [String: String] = [:]
        do {
            for todo in visible {
                todoJSONs[todo.id] = try TriageShadowInput.encodeJSON(todo)
            }
        } catch {
            return .init(compared: false, rules: ["input-encode-error"])
        }
        // Related keys depend only on the todo itself and are always comparable.
        for todo in visible {
            guard let todoJSON = todoJSONs[todo.id] else { continue }
            compared = true
            let output: String
            do { output = try project(TriageShadowInput.related(todoJSON: todoJSON)) }
            catch { add("core-call-error"); continue }
            let core: TriageCoreRelated
            do { core = try JSONDecoder().decode(TriageCoreRelated.self, from: Data(output.utf8)) }
            catch { add("core-decode-error"); continue }
            if TriageComparable.relatedKeys(todo) != core.keys { add("related-keys") }
        }

        // The shared triage input has no hub view, no user-calendar due day and no wait_state marker.
        if hasViews { add("views-gap") }
        if dueTimezone { add("due-date-timezone-gap") }
        if hasWait { add("wait-state-schema-gap") }
        if pendingCardGap { add("pending-card-state-gap") }
        // Kept even when a decision matches so grouped counts attribute each to-do from its own core decision.
        var coreDecisions: [String: TriageComparable.Decision] = [:]
        if !hasViews && !dueTimezone && !hasWait && !pendingCardGap {
            for todo in visible {
                guard let todoJSON = todoJSONs[todo.id] else { continue }
                compared = true
                let restoredAt = snapshot.restored[todo.id].map { JSON.formatISO8601($0, fractional: true) }
                let request = TriageShadowInput.triage(now: nowText, sessionsJSON: sessionsJSON, todoJSON: todoJSON,
                                                       restoredAt: restoredAt)
                let output: String
                do { output = try project(request) }
                catch { add("core-call-error"); continue }
                let core: TriageCoreDecision
                do { core = try JSONDecoder().decode(TriageCoreDecision.self, from: Data(output.utf8)) }
                catch { add("core-decode-error"); continue }
                let native = TriageComparable.decision(todo, snapshot: snapshot, lookup: lookup)
                let coreDecision = TriageComparable.decision(core: core)
                coreDecisions[todo.id] = coreDecision
                if native == coreDecision { continue }
                // Known local-semantics gaps are named, never silently swallowed.
                if todo.isConcern {
                    add("known-concern-gap")
                } else if todo.supervision?.state == "parked" {
                    add("known-parked-gap")
                } else {
                    if native.section != coreDecision.section { add("triage-section") }
                    if native.rule != coreDecision.rule { add("triage-rule") }
                    if native.last != coreDecision.last { add("triage-last") }
                }
            }
        }

        // Groups compare only when every list-shaping input exists in the shared schema.
        if hasRestored { add("restored-gap") }
        if hasPartOf { add("part-of-rollup-gap") }
        if !hasViews && !hasRestored && !hasPartOf && !dueTimezone && !hasWait && !pendingCardGap {
            compared = true
            let todosJSON = "[" + visible.compactMap { todoJSONs[$0.id] }.joined(separator: ",") + "]"
            let request = TriageShadowInput.groups(now: nowText, sessionsJSON: sessionsJSON, todosJSON: todosJSON,
                                                   includeQuiet: snapshot.includeQuiet)
            let output: String
            do { output = try project(request) }
            catch { add("core-call-error"); return .init(compared: compared, rules: rules) }
            let core: TriageCoreGroups
            do { core = try JSONDecoder().decode(TriageCoreGroups.self, from: Data(output.utf8)) }
            catch { add("core-decode-error"); return .init(compared: compared, rules: rules) }
            let nativeResult = TriageComparable.nativeResult(snapshot, lookup: lookup)
            let native = TriageComparable.groups(native: nativeResult)
            let coreGroups = TriageComparable.groups(core: core)
            let nativeCounts = TriageComparable.GroupCounts(open: native.open, shelved: native.shelved,
                                                            finished: native.finished, cancelled: native.cancelled)
            let coreCounts = TriageComparable.GroupCounts(open: coreGroups.open, shelved: coreGroups.shelved,
                                                          finished: coreGroups.finished, cancelled: coreGroups.cancelled)
            let sectionsDiffer = native.sections != coreGroups.sections
            let countsDiffer = nativeCounts != coreCounts
            if sectionsDiffer || countsDiffer {
                let visibleIDs = Set(visible.map(\.id))
                let nativePlacements = TriageComparable.placements(nativeResult)
                let nativeBuckets = TriageComparable.buckets(native: visible, placements: nativePlacements)
                let coreBuckets = TriageComparable.buckets(core: coreDecisions, native: nativePlacements,
                                                           sections: coreGroups.sections)
                let concernIDs = Set(visible.filter(\.isConcern).map(\.id))
                let parkedIDs = Set(visible.filter { $0.supervision?.state == "parked" }.map(\.id))
                let gapIDs = concernIDs.union(parkedIDs)
                let ordinaryIDs = visibleIDs.subtracting(gapIDs)
                let ordinaryNative = TriageComparable.sections(native.sections) { !gapIDs.contains($0) }
                let ordinaryCore = TriageComparable.sections(coreGroups.sections) { !gapIDs.contains($0) }
                let ordinarySectionsDiffer = ordinaryNative != ordinaryCore
                let ordinaryCountsDiffer = ordinaryIDs.allSatisfy { nativeBuckets[$0] != nil && coreBuckets[$0] != nil }
                    && TriageComparable.counts(nativeBuckets, ids: ordinaryIDs)
                    != TriageComparable.counts(coreBuckets, ids: ordinaryIDs)
                func gapDiffer(_ ids: Set<String>) -> Bool {
                    let n = TriageComparable.sections(native.sections) { ids.contains($0) }
                    let c = TriageComparable.sections(coreGroups.sections) { ids.contains($0) }
                    if n != c { return true }
                    guard ids.allSatisfy({ nativeBuckets[$0] != nil && coreBuckets[$0] != nil }) else { return false }
                    return TriageComparable.counts(nativeBuckets, ids: ids)
                        != TriageComparable.counts(coreBuckets, ids: ids)
                }
                let concernDiffer = !concernIDs.isEmpty && gapDiffer(concernIDs)
                let parkedDiffer = !parkedIDs.isEmpty && gapDiffer(parkedIDs)
                // Native and core totals each come from their own per-to-do placements; a mismatch between a
                // reported total and its own placements is a count inconsistency, separate from a known gap.
                let derivedNative = TriageComparable.counts(nativeBuckets, ids: visibleIDs)
                let derivedCore = TriageComparable.counts(coreBuckets, ids: visibleIDs)
                let nativeCountsConsistent = visibleIDs.allSatisfy { nativeBuckets[$0] != nil }
                    ? nativeCounts == derivedNative : true
                let coreCountsConsistent = visibleIDs.allSatisfy { coreBuckets[$0] != nil }
                    ? coreCounts == derivedCore : true
                let countsInconsistent = !nativeCountsConsistent || !coreCountsConsistent

                if ordinarySectionsDiffer { add("group-sections") }
                if countsDiffer, ordinaryCountsDiffer || countsInconsistent || (!concernDiffer && !parkedDiffer) {
                    add("group-counts")
                }
                if sectionsDiffer, !ordinarySectionsDiffer, !concernDiffer, !parkedDiffer {
                    add("group-sections")
                }
                if concernDiffer { add("known-concern-gap") }
                if parkedDiffer { add("known-parked-gap") }
            }
        }
        return .init(compared: compared, rules: rules)
    }
}

/// A latest-only serial worker: it compares off the main actor and reports sanitized differences only.
nonisolated final class TriageShadow: @unchecked Sendable {
    typealias Report = @Sendable (TriageShadowMismatch) -> Void
    private let core: Core
    private let queue: ProjectionShadowQueue<TriageShadowSnapshot>

    init(report: @escaping Report, project: (@Sendable (String) throws -> String)? = nil) {
        let core = Core(report: report, project: project ?? PersonaCoreProjections.triage)
        self.core = core
        queue = ProjectionShadowQueue(compare: { core.compare($0) }, drained: { core.drainSummary() })
    }

    var isIdle: Bool { queue.isIdle }

    func submit(_ snapshot: TriageShadowSnapshot, token: TriageShadowToken? = nil) {
        let token = token ?? TriageShadowToken(snapshot: snapshot, todosRevision: 0, viewsRevision: 0)
        guard core.accept(token) else { return }
        queue.submit(snapshot)
    }

    private nonisolated final class Core: @unchecked Sendable {
        private let lock = NSLock()
        private var lastToken: TriageShadowToken?
        private var compared = 0
        private var mismatches = 0
        private var reportedCompared = -1
        private let report: Report
        private let project: @Sendable (String) throws -> String

        init(report: @escaping Report, project: @escaping @Sendable (String) throws -> String) {
            self.report = report
            self.project = project
        }

        func accept(_ token: TriageShadowToken) -> Bool {
            lock.lock()
            defer { lock.unlock() }
            if lastToken == token { return false }
            lastToken = token
            return true
        }

        func compare(_ snapshot: TriageShadowSnapshot) {
            let outcome = TriageShadowComparator.compare(snapshot, project: project)
            if outcome.compared {
                lock.lock()
                compared += 1
                lock.unlock()
            }
            for rule in outcome.rules {
                if outcome.compared && !TriageShadowComparator.scopeRules.contains(rule) {
                    lock.lock()
                    mismatches += 1
                    lock.unlock()
                }
                report(TriageShadowMismatch(rule: rule, snapshot: snapshot))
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
            report(TriageShadowMismatch(rule: "summary-compared-\(compared)-mismatches-\(mismatches)", snapshot: nil))
        }
    }
}

/// A cheap launch-owned switch. The To-dos page submits immutable snapshots; this object never publishes view state.
@MainActor final class TriageShadowObserver {
    private var worker: TriageShadow?
    private var checked = false
    var enabled: Bool { worker != nil }

    init() {}
    init(testWorker: TriageShadow?) {
        worker = testWorker
        checked = true
    }

    func enable() {
        guard !checked else { return }
        checked = true
        guard ProcessInfo.processInfo.arguments.contains("-showTriageShadow") else { return }
        worker = TriageShadow(report: Self.report)
    }

    func submit(now: Date, sessions: [Session], todos: [TodoItem], restored: [String: Date],
                views: [String: TodoSummary], calendar: Calendar, includeQuiet: Bool,
                todosRevision: UInt64, viewsRevision: UInt64) {
        guard let worker else { return }
        let snapshot = TriageShadowSnapshot(now: now, sessions: sessions, todos: todos, restored: restored,
                                            views: views, calendar: calendar, includeQuiet: includeQuiet)
        worker.submit(snapshot, token: TriageShadowToken(snapshot: snapshot, todosRevision: todosRevision,
                                                         viewsRevision: viewsRevision))
    }

    private static nonisolated func report(_ mismatch: TriageShadowMismatch) {
        os_log(.error, log: OSLog(subsystem: "Persona.Diagnostics", category: "TriageShadow"),
               "domain=%{public}@ rule=%{public}@ sessions=%d todos=%d visible_todos=%d views=%d restored=%d include_quiet=%{public}@ calendar_utc=%{public}@ has_concern=%{public}@ has_parked=%{public}@ has_views=%{public}@ has_part_of=%{public}@ has_wait=%{public}@ has_pending_cards=%{public}@",
               mismatch.domain, mismatch.rule, mismatch.sessions, mismatch.todos, mismatch.visibleTodos,
               mismatch.views, mismatch.restored, mismatch.includeQuiet ? "yes" : "no",
               mismatch.calendarIsUTC ? "yes" : "no", mismatch.hasConcern ? "yes" : "no",
               mismatch.hasParked ? "yes" : "no", mismatch.hasViews ? "yes" : "no",
               mismatch.hasPartOf ? "yes" : "no", mismatch.hasWait ? "yes" : "no",
               mismatch.hasPendingCards ? "yes" : "no")
    }
}
#else
/// Zero-cost stub outside Debug iOS: no PersonaCore import, no worker, no shadow calls.
@MainActor final class TriageShadowObserver {
    var enabled: Bool { false }
    init() {}
    func enable() {}
    func submit(now: Date, sessions: [Session], todos: [TodoItem], restored: [String: Date],
                views: [String: TodoSummary], calendar: Calendar, includeQuiet: Bool,
                todosRevision: UInt64, viewsRevision: UInt64) {}
}
#endif
