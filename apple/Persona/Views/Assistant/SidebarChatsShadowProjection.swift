import Foundation
import PersonaWire
#if DEBUG && os(iOS) // PersonaCore is linked into the iPhone app only (apple/project.yml)
import OSLog
import PersonaCore
#endif

#if DEBUG && os(iOS)
/// One complete sidebar snapshot as the Persona chat list reads it. Immutable and value-typed so the comparison runs
/// off the main actor without touching view state.
nonisolated struct SidebarChatsShadowSnapshot: Sendable {
    var conversations: [Session]
    var assistantMachine: String?
    var main: SessionKey?
    var background: String?
    var leaders: [String]
    var pinnedIDs: [String]
    var orthogonal: Bool
    var withTasks: Bool
    var order: [String]
    var groups: [ConversationGroup]
    var recentLimit: Int
    var running: Set<String>
    var needsYou: Set<String>
    var tasks: AssistantTaskChats
    var filedChats: [String: Set<FiledChat>]
    var keeps: Set<SessionKey>
    var asking: Set<String>
    var outside: [String: DirectionTree.Direction]
    var open: Bool

    init(conversations: [Session], facts: AssistantSidebarGroups.Facts) {
        self.conversations = conversations
        assistantMachine = facts.assistantMachine
        main = facts.main
        background = facts.background
        leaders = facts.leaders
        pinnedIDs = facts.pinnedIDs
        orthogonal = facts.orthogonal
        withTasks = facts.withTasks
        order = facts.order
        groups = facts.groups
        recentLimit = facts.recentLimit
        running = facts.running
        needsYou = facts.needsYou
        tasks = facts.tasks
        filedChats = facts.filedChats
        keeps = facts.keeps
        asking = facts.asking
        outside = facts.outside
        open = facts.open
    }

    func facts() -> AssistantSidebarGroups.Facts {
        AssistantSidebarGroups.Facts(main: main, background: background, leaders: leaders, outside: outside,
                                     pinnedIDs: pinnedIDs, orthogonal: orthogonal, tasks: tasks, withTasks: withTasks,
                                     order: order, groups: groups, recentLimit: recentLimit, running: running,
                                     needsYou: needsYou, filedChats: filedChats, keeps: keeps, asking: asking,
                                     assistantMachine: assistantMachine, open: open)
    }
}

/// The sanitized difference record: fixed domain/rule names, counts and flags only, never titles, names, tags, paths
/// or IDs.
nonisolated struct SidebarChatsShadowMismatch: Error, Equatable, Sendable {
    let domain = "sidebar_chats"
    let rule: String
    let conversations: Int
    let leaders: Int
    let pinned: Int
    let groups: Int
    let filed: Int
    let running: Int
    let needsYou: Int
    let order: Int
    let outside: Int
    let orthogonal: Bool
    let withTasks: Bool
    let hasFiled: Bool
    let hasRunning: Bool
    let hasNeedsYou: Bool
    let hasOutside: Bool
    let open: Bool
    let recentLimit: Int

    init(rule: String, snapshot: SidebarChatsShadowSnapshot?) {
        self.rule = rule
        conversations = snapshot?.conversations.count ?? 0
        leaders = snapshot?.leaders.count ?? 0
        pinned = snapshot?.pinnedIDs.count ?? 0
        groups = snapshot?.groups.count ?? 0
        filed = snapshot?.filedChats.count ?? 0
        running = snapshot?.running.count ?? 0
        needsYou = snapshot?.needsYou.count ?? 0
        order = snapshot?.order.count ?? 0
        outside = snapshot?.outside.count ?? 0
        orthogonal = snapshot?.orthogonal ?? false
        withTasks = snapshot?.withTasks ?? false
        hasFiled = snapshot.map { !$0.filedChats.isEmpty } ?? false
        hasRunning = snapshot.map { !$0.running.isEmpty } ?? false
        hasNeedsYou = snapshot.map { !$0.needsYou.isEmpty } ?? false
        hasOutside = snapshot.map { !$0.outside.isEmpty } ?? false
        open = snapshot?.open ?? false
        recentLimit = snapshot?.recentLimit ?? 0
    }
}

nonisolated struct SidebarChatsShadowToken: Equatable, Sendable {
    let fingerprint: Int

    init(snapshot: SidebarChatsShadowSnapshot) {
        var hasher = Hasher()
        hasher.combine(snapshot.conversations)
        hasher.combine(snapshot.assistantMachine)
        hasher.combine(snapshot.main)
        hasher.combine(snapshot.background)
        hasher.combine(snapshot.leaders)
        hasher.combine(snapshot.pinnedIDs)
        hasher.combine(snapshot.orthogonal)
        hasher.combine(snapshot.withTasks)
        hasher.combine(snapshot.order)
        hasher.combine(snapshot.groups)
        hasher.combine(snapshot.recentLimit)
        hasher.combine(snapshot.running)
        hasher.combine(snapshot.needsYou)
        hasher.combine(snapshot.tasks.ids.sorted())
        hasher.combine(snapshot.tasks.topics)
        for key in snapshot.filedChats.keys.sorted() {
            hasher.combine(key)
            hasher.combine(snapshot.filedChats[key])
        }
        hasher.combine(snapshot.keeps)
        hasher.combine(snapshot.asking)
        for key in snapshot.outside.keys.sorted() {
            hasher.combine(key)
            hasher.combine(snapshot.outside[key])
        }
        hasher.combine(snapshot.open)
        fingerprint = hasher.finalize()
    }
}

nonisolated struct SidebarChatsShadowOutcome: Equatable, Sendable {
    var compared: Bool
    var rules: [String]
}

nonisolated struct SidebarChatsCoreProjection: Decodable, Equatable, Sendable {
    struct Group: Decodable, Equatable, Sendable {
        let tag: String
        let color: String
        let chats: [String]
    }

    let directions: [String]
    let pinned: [String]
    let groups: [Group]
    let waiting: [String]
    let recent: [String]
}

/// The comparable shape of the shared sidebar projection. Native fields come from the production `arrange` over the
/// submitted snapshot, never from a second implementation.
nonisolated struct SidebarChatsComparable: Equatable, Sendable {
    struct Group: Equatable, Sendable {
        var tag: String
        var color: String
        var chats: [String]
    }

    var directions: [String]
    var pinned: [String]
    var groups: [Group]
    var waiting: [String]
    var recent: [String]

    init(native snapshot: SidebarChatsShadowSnapshot) {
        let chats = AssistantSidebarGroups.arrange(snapshot.conversations, snapshot.facts())
        directions = chats.directions.map(\.id)
        pinned = chats.pinned.map(\.sessionID)
        groups = chats.groups.map { Group(tag: $0.group.tag, color: $0.group.color, chats: $0.sessions.map(\.sessionID)) }
        waiting = chats.sections.waiting.map(\.sessionID)
        recent = chats.sections.recent.map(\.sessionID)
    }

    init(core projection: SidebarChatsCoreProjection) {
        directions = projection.directions
        pinned = projection.pinned
        groups = projection.groups.map { Group(tag: $0.tag, color: $0.color, chats: $0.chats) }
        waiting = projection.waiting
        recent = projection.recent
    }

    static func differences(native: Self, core: Self) -> [String] {
        var rules: [String] = []
        func add(_ rule: String) { if !rules.contains(rule) { rules.append(rule) } }
        if native.directions != core.directions { add("directions") }
        if native.pinned != core.pinned { add("pinned") }
        if native.groups != core.groups { add("groups") }
        if native.waiting != core.waiting { add("waiting") }
        if native.recent != core.recent { add("recent") }
        return rules
    }
}

nonisolated enum SidebarChatsShadowInput {
    private struct Payload: Encodable {
        let assistant: Assistant
        let conversations: [Session]
        let running: [String]
        let needsYou: [String]
        let taskChats: [String]
        let filed: [String: [String]]
        let recentLimit: Int

        enum CodingKeys: String, CodingKey {
            case assistant, conversations, running, filed
            case needsYou = "needs_you"
            case taskChats = "task_chats"
            case recentLimit = "recent_limit"
        }
    }

    private struct Assistant: Encodable {
        let machineID: String
        let main: String?
        let backgroundSupervisor: String?
        let leaders: [String]
        let pinnedConversations: [Pin]
        let conversationPinsOrthogonal: Bool
        let recentTaskChats: Bool
        let conversationOrder: [String]
        let conversationGroups: [SavedGroup]
        let conversationGroupsConditional: Bool
        let conversationTagFilters: [String]

        enum CodingKeys: String, CodingKey {
            case machineID = "machine_id"
            case main
            case backgroundSupervisor = "background_supervisor"
            case leaders
            case pinnedConversations = "pinned_conversations"
            case conversationPinsOrthogonal = "conversation_pins_orthogonal"
            case recentTaskChats = "recent_task_chats"
            case conversationOrder = "conversation_order"
            case conversationGroups = "conversation_groups"
            case conversationGroupsConditional = "conversation_groups_conditional"
            case conversationTagFilters = "conversation_tag_filters"
        }
    }

    private struct Pin: Encodable {
        let conversationID: String
        enum CodingKeys: String, CodingKey { case conversationID = "conversation_id" }
    }

    private struct SavedGroup: Encodable {
        let tag: String
        let color: String
    }

    static func encode(_ snapshot: SidebarChatsShadowSnapshot) throws -> String {
        let assistant = Assistant(
            machineID: snapshot.assistantMachine ?? "",
            main: snapshot.main?.sessionID,
            backgroundSupervisor: snapshot.background,
            leaders: snapshot.leaders,
            pinnedConversations: snapshot.pinnedIDs.map { Pin(conversationID: $0) },
            conversationPinsOrthogonal: snapshot.orthogonal,
            recentTaskChats: snapshot.withTasks,
            conversationOrder: snapshot.order,
            conversationGroups: snapshot.groups.map { SavedGroup(tag: $0.tag, color: $0.color) },
            conversationGroupsConditional: false,
            conversationTagFilters: [])
        // The core names filed chats by logical session id; keep the hub's matching rule for the same machine,
        // execution machine and assistant machine.
        var filed: [String: [String]] = [:]
        for (direction, chats) in snapshot.filedChats {
            let ids = snapshot.conversations.filter { session in
                chats.contains { $0.names(session, assistantMachine: snapshot.assistantMachine) }
            }.map(\.sessionID)
            let unique = Array(Set(ids)).sorted()
            if !unique.isEmpty { filed[direction] = unique }
        }
        let taskChats = snapshot.conversations.filter { snapshot.tasks.contains($0) }.map(\.sessionID)
        let payload = Payload(
            assistant: assistant,
            conversations: snapshot.conversations,
            running: snapshot.running.sorted(),
            needsYou: snapshot.needsYou.sorted(),
            taskChats: taskChats,
            filed: filed,
            recentLimit: snapshot.recentLimit == Int.max ? 0 : snapshot.recentLimit)
        return String(decoding: try shadowJSONEncoder().encode(payload), as: UTF8.self)
    }
}

nonisolated enum SidebarChatsShadowComparator {
    static func compare(_ snapshot: SidebarChatsShadowSnapshot,
                        project: @Sendable (String) throws -> String = PersonaCoreProjections.sidebarChats) -> SidebarChatsShadowOutcome {
        // Identities the shared core rejects (blank or duplicate) are reported under their own rule.
        let conversations = snapshot.conversations
        if conversations.contains(where: {
            $0.machineID.trimmingCharacters(in: .whitespaces).isEmpty || $0.sessionID.trimmingCharacters(in: .whitespaces).isEmpty
        }) || Set(conversations.map(\.sessionID)).count != conversations.count {
            return .init(compared: false, rules: ["duplicate-session-gap"])
        }
        if (snapshot.assistantMachine ?? "").trimmingCharacters(in: .whitespaces).isEmpty {
            return .init(compared: false, rules: ["missing-assistant-machine-gap"])
        }
        // Outside (external) direction rows have no representation in the shared assistant snapshot.
        if !snapshot.outside.isEmpty {
            return .init(compared: false, rules: ["outside-directions-gap"])
        }
        let facts = snapshot.facts()
        let chats = AssistantSidebarGroups.arrange(conversations, facts)
        // The iPhone folds attention rows past its own limit; the shared projection keeps every attention row.
        if !snapshot.open && !chats.sections.folded.isEmpty {
            return .init(compared: false, rules: ["attention-fold-gap"])
        }
        if !snapshot.filedChats.isEmpty {
            let matched = filedMatches(snapshot, facts: facts)
            if matched.contains(where: { snapshot.keeps.contains($0) }) {
                return .init(compared: false, rules: ["filed-keeps-gap"])
            }
            if matched.contains(where: { snapshot.asking.contains($0.sessionID) }) {
                return .init(compared: false, rules: ["filed-asking-gap"])
            }
        }
        // A chat moved to Agents that waits on the owner (or is pinned or a leader) stays on the iPhone while the
        // shared projection leaves listed_in_agents out of every section.
        if conversations.contains(where: { session in
            session.listedInAgents == true
                && (AssistantSidebarGroups.attention(of: session) == .waiting
                    || snapshot.pinnedIDs.contains(session.sessionID) || snapshot.leaders.contains(session.sessionID))
        }) {
            return .init(compared: false, rules: ["listed-in-agents-gap"])
        }
        let json: String
        do { json = try SidebarChatsShadowInput.encode(snapshot) }
        catch { return .init(compared: false, rules: ["input-encode-error"]) }
        let output: String
        do { output = try project(json) }
        catch { return .init(compared: true, rules: ["core-call-error"]) }
        let core: SidebarChatsCoreProjection
        do { core = try JSONDecoder().decode(SidebarChatsCoreProjection.self, from: Data(output.utf8)) }
        catch { return .init(compared: true, rules: ["core-decode-error"]) }
        let native = SidebarChatsComparable(native: snapshot)
        let coreComparable = SidebarChatsComparable(core: core)
        return .init(compared: true, rules: SidebarChatsComparable.differences(native: native, core: coreComparable))
    }

    private static func filedMatches(_ snapshot: SidebarChatsShadowSnapshot,
                                     facts: AssistantSidebarGroups.Facts) -> Set<SessionKey> {
        guard !facts.filedChats.isEmpty else { return [] }
        let pinnedRows = AssistantSidebarGroups.pinned(snapshot.conversations, pinnedIDs: facts.pinnedIDs,
                                                       leaders: facts.leaders, main: facts.main, background: facts.background,
                                                       orthogonal: facts.orthogonal)
        let shownPinnedIDs = pinnedRows.map(\.sessionID)
        let allDirections = AssistantSidebarGroups.directions(snapshot.conversations, leaders: facts.leaders,
                                                              main: facts.main, outside: facts.outside)
        let listed = AssistantSidebarGroups.ordered(snapshot.conversations, leaders: facts.orthogonal ? [] : facts.leaders,
                                                    pinned: shownPinnedIDs, main: facts.main, background: facts.background,
                                                    tasks: facts.tasks, withTasks: facts.withTasks, order: facts.order)
        let groups = ConversationGroups.split(listed.filter { $0.listedInAgents != true }, into: facts.groups).sections
        let grouped = Set(groups.flatMap { $0.sessions.map(\.key) })
        let free = grouped.isEmpty ? listed : listed.filter { !grouped.contains($0.key) }
        let leaders = Set(facts.leaders)
        let shown = facts.orthogonal
            ? shownPinnedIDs.filter(leaders.contains) + allDirections.filter { $0.session == nil && $0.canDisclose }.map(\.id)
            : allDirections.filter(\.canDisclose).map(\.id)
        return AssistantSidebarGroups.filed(free, under: shown, chats: facts.filedChats, assistantMachine: facts.assistantMachine)
    }
}

/// A latest-only serial worker: it compares off the main actor and reports sanitized differences only.
nonisolated final class SidebarChatsShadow: @unchecked Sendable {
    typealias Report = @Sendable (SidebarChatsShadowMismatch) -> Void
    private let core: Core
    private let queue: ProjectionShadowQueue<SidebarChatsShadowSnapshot>

    init(report: @escaping Report, project: (@Sendable (String) throws -> String)? = nil) {
        let core = Core(report: report, project: project ?? PersonaCoreProjections.sidebarChats)
        self.core = core
        queue = ProjectionShadowQueue(compare: { core.compare($0) }, drained: { core.drainSummary() })
    }

    var isIdle: Bool { queue.isIdle }

    func submit(_ snapshot: SidebarChatsShadowSnapshot, token: SidebarChatsShadowToken? = nil) {
        let token = token ?? SidebarChatsShadowToken(snapshot: snapshot)
        guard core.accept(token) else { return }
        queue.submit(snapshot)
    }

    private nonisolated final class Core: @unchecked Sendable {
        private let lock = NSLock()
        private var lastToken: SidebarChatsShadowToken?
        private var compared = 0
        private var mismatches = 0
        private var reportedCompared = -1
        private let report: Report
        private let project: @Sendable (String) throws -> String

        init(report: @escaping Report, project: @escaping @Sendable (String) throws -> String) {
            self.report = report
            self.project = project
        }

        func accept(_ token: SidebarChatsShadowToken) -> Bool {
            lock.lock()
            defer { lock.unlock() }
            if lastToken == token { return false }
            lastToken = token
            return true
        }

        func compare(_ snapshot: SidebarChatsShadowSnapshot) {
            let outcome = SidebarChatsShadowComparator.compare(snapshot, project: project)
            if outcome.compared {
                lock.lock()
                compared += 1
                lock.unlock()
            }
            for rule in outcome.rules {
                if outcome.compared && !Self.scopeRules.contains(rule) {
                    lock.lock()
                    mismatches += 1
                    lock.unlock()
                }
                report(SidebarChatsShadowMismatch(rule: rule, snapshot: snapshot))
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
            report(SidebarChatsShadowMismatch(rule: "summary-compared-\(compared)-mismatches-\(mismatches)", snapshot: nil))
        }

        private static let scopeRules: Set<String> = [
            "duplicate-session-gap", "missing-assistant-machine-gap", "outside-directions-gap", "attention-fold-gap",
            "filed-keeps-gap", "filed-asking-gap", "listed-in-agents-gap",
            "input-encode-error", "core-call-error", "core-decode-error",
        ]
    }
}

/// A cheap launch-owned switch. The sidebar submits immutable snapshots; this object never publishes view state.
@MainActor final class SidebarChatsShadowObserver {
    private var worker: SidebarChatsShadow?
    private var checked = false
    var enabled: Bool { worker != nil }

    init() {}
    init(testWorker: SidebarChatsShadow?) {
        worker = testWorker
        checked = true
    }

    func enable() {
        guard !checked else { return }
        checked = true
        guard ProcessInfo.processInfo.arguments.contains("-showSidebarChatsShadow") else { return }
        worker = SidebarChatsShadow(report: Self.report)
    }

    func submit(conversations: [Session], facts: AssistantSidebarGroups.Facts) {
        guard let worker else { return }
        let snapshot = SidebarChatsShadowSnapshot(conversations: conversations, facts: facts)
        worker.submit(snapshot, token: SidebarChatsShadowToken(snapshot: snapshot))
    }

    private static nonisolated func report(_ mismatch: SidebarChatsShadowMismatch) {
        os_log(.error, log: OSLog(subsystem: "Persona.Diagnostics", category: "SidebarChatsShadow"),
               "domain=%{public}@ rule=%{public}@ conversations=%d leaders=%d pinned=%d groups=%d filed=%d running=%d needs_you=%d order=%d outside=%d orthogonal=%{public}@ with_tasks=%{public}@ has_filed=%{public}@ has_running=%{public}@ has_needs_you=%{public}@ has_outside=%{public}@ open=%{public}@ recent_limit=%d",
               mismatch.domain, mismatch.rule, mismatch.conversations, mismatch.leaders, mismatch.pinned, mismatch.groups,
               mismatch.filed, mismatch.running, mismatch.needsYou, mismatch.order, mismatch.outside,
               mismatch.orthogonal ? "yes" : "no", mismatch.withTasks ? "yes" : "no",
               mismatch.hasFiled ? "yes" : "no", mismatch.hasRunning ? "yes" : "no",
               mismatch.hasNeedsYou ? "yes" : "no", mismatch.hasOutside ? "yes" : "no", mismatch.open ? "yes" : "no",
               mismatch.recentLimit)
    }
}
#else
/// Zero-cost stub outside Debug iOS: no PersonaCore import, no worker, no shadow calls.
@MainActor final class SidebarChatsShadowObserver {
    var enabled: Bool { false }
    init() {}
    func enable() {}
    func submit(conversations: [Session], facts: AssistantSidebarGroups.Facts) {}
}
#endif
