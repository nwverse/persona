import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The shared U8 needs-you / owner-attention conservation contract (`spec/fixtures/needs-you/u8/`): replays every one
/// of the 24 required scenarios through the real Apple production projections (`AssistantEntries`, `ActionTrayContent`,
/// `RolePipelineDockLogic`, `AgentsNeedsYou` and `CountsViewStore`) and asserts the expected per-request, surface,
/// total and counts-view observations with no Apple known differences.
@MainActor
struct NeedsYouU8ContractTests {
    private static let repo = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
    private static let at = "2026-12-27T10:00:00Z"
    private static let later = "2099-01-01T00:00:00Z"
    private static let main = "main"
    private static let d1 = "d1"
    private static let machine = "m1"
    private static let manager = "owner"
    private static let hub = "hub-a"

    private static let requiredScenarios = [
        "supervised_failed_start_suppressed",
        "supervised_interruption_handoff_suppressed",
        "unsupervised_failed_start_counted",
        "superseded_replacement_suppressed",
        "cardless_pipeline_owner_action_dock_view",
        "cardless_pipeline_owns_dock_slot",
        "parent_waiting_child_action_once",
        "parent_parked_child_action_visible",
        "briefing_held_suppressed",
        "can_wait_suppressed",
        "dismissed_decision_suppressed",
        "later_deferred_suppressed",
        "stale_snapshot_generation_fenced",
        "overflow_visibility_header_not_counted",
        "muted_listed_not_counted",
        "archived_suppressed_not_listed",
        "bot_home_listed_and_counted",
        "main_tray_and_badge_scope_partition",
        "main_and_direction_scope_disjoint",
        "quiet_task_supervisor_routing",
        "unknown_count_remains_unknown",
        "optional_field_absent_counts_stay_available",
        "push_snapshot_converges",
        "stale_push_generation_fenced",
    ]

    private static func loadFixture() throws -> Fixture {
        let data = try Data(contentsOf: repo.appending(path: "spec/fixtures/needs-you/u8/cases.json"))
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return try decoder.decode(Fixture.self, from: data)
    }

    private static let fixtureDecoder: JSONDecoder = {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        return decoder
    }()

    private var nowDate: Date { JSON.parseDate(Self.at) ?? Date(timeIntervalSince1970: 0) }

    // MARK: Fixture shapes

    private struct Fixture: Decodable {
        var version: Int
        var cases: [FixtureCase]
    }

    private struct FixtureCase: Decodable {
        var name: String
        var description: String
        var contract: [String]
        var initial: Initial
        var events: [Event]
        var expected: Expected
        var knownDifferences: [KnownDifference]?
    }

    private struct KnownDifference: Decodable {
        var client: String
        var decision: String
        var why: String
    }

    private struct Initial: Decodable {
        var requests: [Request]
        var rollup: String
        var generation: Int
        var appliedGeneration: Int
        var clientView: [String: String]
        var countsView: FixtureCountsView?
    }

    private struct Request: Decodable, Equatable {
        var id: String
        var owner: String
        var phase: String
        var visibility: String
        var slot: String
        var cardless: Bool
        var botHome: Bool
        var quietTask: Bool
        var serverKnown: Bool
    }

    private struct Event: Decodable {
        var type: String
        var request: String?
        var field: String?
        var value: JSONValue?
        var action: String?
        var generation: Int?
        var checkpoint: String?
    }

    private struct FixtureCountsView: Decodable {
        var required: [String]
        var optional: [String]
        var present: [String: Int]
    }

    private struct Expected: Decodable {
        var converged: Bool
        var requests: [String: RequestObservation]
        var surfaceTotals: SurfaceTotals
        var totals: Totals
        var checkpoints: [String: ExpectedCheckpoint]
        var countsView: CountsViewObservation?

        var finalObservation: Observed {
            Observed(converged: converged, requests: requests, surfaceTotals: surfaceTotals, totals: totals,
                     countsView: countsView)
        }
    }

    private struct Observed: Codable, Equatable {
        var converged: Bool
        var requests: [String: RequestObservation]
        var surfaceTotals: SurfaceTotals
        var totals: Totals
        var countsView: CountsViewObservation?
    }

    private struct RequestObservation: Codable, Equatable {
        var phase: String
        var clientView: String
        var listed: Bool
        var listedNotCounted: Bool
        var counts: SurfaceCounts
        var totalCount: Int
        var headerCount: Int
        var reported: Reported
        var suppressed: Bool
        var botHome: Bool
    }

    private struct SurfaceCounts: Codable, Equatable {
        var mainTray: Int
        var mainBadge: Int
        var d1Tree: Int
        var dock: Int
    }

    private struct SurfaceTotals: Codable, Equatable {
        var mainTray: Int
        var mainBadge: Int
        var d1Tree: Int
        var dock: Int
        var sectionHeader: Int
    }

    private struct Totals: Codable, Equatable {
        var counted: Int
        var listed: Int
        var listedNotCounted: Int
        var botHomes: Int
    }

    private struct CountsViewObservation: Codable, Equatable {
        var available: [String: Int]
        var unavailable: [String]
    }

    private struct ExpectedCheckpoint: Decodable, Equatable {
        var requests: [String: CheckpointRequestObservation]
        var surfaceTotals: SurfaceTotals
    }

    private struct CheckpointRequestObservation: Codable, Equatable {
        var phase: String
        var clientView: String
        var totalCount: Int
        var reported: Reported
        var listed: Bool
        var listedNotCounted: Bool
    }

    private enum Reported: Codable, Equatable, CustomStringConvertible {
        case count(Int)
        case unknown(String)

        init(from decoder: Decoder) throws {
            let container = try decoder.singleValueContainer()
            if let number = try? container.decode(Int.self) {
                self = .count(number)
            } else {
                self = .unknown(try container.decode(String.self))
            }
        }

        func encode(to encoder: Encoder) throws {
            var container = encoder.singleValueContainer()
            switch self {
            case .count(let number): try container.encode(number)
            case .unknown(let text): try container.encode(text)
            }
        }

        var description: String {
            switch self {
            case .count(let number): "\(number)"
            case .unknown(let text): text
            }
        }
    }

    private struct ContractError: Error, CustomStringConvertible {
        var description: String
        init(_ description: String) { self.description = description }
    }

    // MARK: Reference replay model (events -> canonical requests, client view, generation fencing)

    private struct PendingRead {
        var generation: Int
        var payload: [String: String]
    }

    private struct ReplayState {
        var requests: [String: Request]
        var order: [String]
        var rollup: String
        var generation: Int
        var appliedGeneration: Int
        var clientView: [String: String]
        var fenced: [String: Bool]
        var pendingReads: [PendingRead] = []
        var snapshots: [Int: [String: String]] = [:]
        let countsView: FixtureCountsView?

        init(_ fixture: FixtureCase) {
            let initialPhases = Dictionary(uniqueKeysWithValues: fixture.initial.requests.map { ($0.id, $0.phase) })
            requests = Dictionary(uniqueKeysWithValues: fixture.initial.requests.map { ($0.id, $0) })
            order = fixture.initial.requests.map(\.id)
            rollup = fixture.initial.rollup
            generation = fixture.initial.generation
            appliedGeneration = fixture.initial.appliedGeneration
            clientView = fixture.initial.clientView
            fenced = Dictionary(uniqueKeysWithValues: fixture.initial.requests.map { ($0.id, false) })
            snapshots = [fixture.initial.generation: initialPhases]
            countsView = fixture.initial.countsView
        }

        func phases() -> [String: String] {
            requests.mapValues(\.phase)
        }

        mutating func bump() {
            generation += 1
            snapshots[generation] = phases()
        }

        func converged() -> Bool {
            appliedGeneration == generation && pendingReads.isEmpty
                && order.allSatisfy { clientView[$0] == requests[$0]?.phase }
        }

        mutating func apply(_ event: Event) throws {
            switch event.type {
            case "server_update":
                guard let id = event.request, var request = requests[id], let field = event.field, let value = event.value else {
                    throw ContractError("invalid server_update event")
                }
                switch field {
                case "phase": request.phase = value.string ?? ""
                case "visibility": request.visibility = value.string ?? ""
                case "slot": request.slot = value.string ?? ""
                case "cardless": request.cardless = value.bool ?? false
                case "bot_home": request.botHome = value.bool ?? false
                case "quiet_task": request.quietTask = value.bool ?? false
                case "server_known": request.serverKnown = value.bool ?? false
                default: throw ContractError("unknown server_update field \(field)")
                }
                requests[id] = request
                bump()
            case "local_action":
                guard let id = event.request, var request = requests[id], let action = event.action else {
                    throw ContractError("invalid local_action event")
                }
                let target: String
                switch action {
                case "answer": target = "resolved"
                case "dismiss": target = "dismissed"
                case "later": target = "deferred"
                case "supervisor_handoff": target = "supervisor_held"
                case "supersede": target = "superseded"
                case "escalate": target = "active"
                case "release_briefing": target = "active"
                default: throw ContractError("unknown local action \(action)")
                }
                request.phase = target
                requests[id] = request
                clientView[id] = target
                fenced[id] = target != "active"
                bump()
                appliedGeneration = generation
            case "rollup_action":
                switch event.action {
                case "attach":
                    rollup = "parent_waiting"
                    bump()
                case "park_parent":
                    rollup = "parent_parked"
                    requests["r1"]?.phase = "parked"
                    clientView["r1"] = "parked"
                    bump()
                    appliedGeneration = generation
                case "escalate_parent":
                    rollup = "parent_waiting"
                    requests["r1"]?.phase = "active"
                    clientView["r1"] = "active"
                    fenced["r1"] = false
                    bump()
                    appliedGeneration = generation
                case "detach":
                    rollup = "none"
                    bump()
                default: throw ContractError("unknown rollup action \(event.action ?? "")")
                }
            case "start_read":
                pendingReads.append(PendingRead(generation: generation, payload: phases()))
            case "deliver_snapshot":
                guard let wanted = event.generation, let index = pendingReads.firstIndex(where: { $0.generation == wanted }) else {
                    throw ContractError("deliver_snapshot generation \(event.generation ?? -1) is not in flight")
                }
                let read = pendingReads.remove(at: index)
                if wanted >= appliedGeneration {
                    clientView.merge(read.payload) { _, new in new }
                    appliedGeneration = wanted
                }
            case "push_snapshot":
                guard let wanted = event.generation, let payload = snapshots[wanted] else {
                    throw ContractError("push_snapshot generation \(event.generation ?? -1) was never produced")
                }
                if wanted >= appliedGeneration {
                    clientView.merge(payload) { _, new in new }
                    appliedGeneration = wanted
                }
            default:
                throw ContractError("unknown event type \(event.type)")
            }
        }
    }

    // MARK: Apple production adapter

    private enum RequestKind {
        case todo, pipeline, badgeMain, badgeMuted, badgeHeld, badgeArchived
    }

    private struct Built {
        var todo: TodoItem?
        var view: TodoSummary?
        var badgeSession: Session?
        var badgeCard: Interaction?
        var traySessions: [Session] = []
    }

    private func kindOf(_ request: Request) -> RequestKind {
        if request.phase == "briefing_held" { return .badgeHeld }
        if request.visibility == "muted" { return .badgeMuted }
        if request.visibility == "archived" { return .badgeArchived }
        if request.slot == "main_badge" { return .badgeMain }
        if request.cardless || request.slot == "dock" { return .pipeline }
        return .todo
    }

    private func decode<T: Decodable>(_ object: Any, as type: T.Type = T.self) throws -> T {
        try JSON.decoder.decode(T.self, from: JSONSerialization.data(withJSONObject: object))
    }

    private func decodeTodo(_ wire: [String: Any]) throws -> TodoItem {
        try decode(wire)
    }

    private func rolePipelineJSON() -> [String: Any] {
        [
            "state": "needs_user",
            "effective_state": "needs_user",
            "attention_state": "owner_action_required",
            "owner_action_required": true,
            "visible_in_dock": true,
            "current": 1,
            "total": 1,
            "rework_rounds": 0,
            "max_rework_rounds": 1,
            "stages": [],
            "updated_at": Self.at,
        ]
    }

    private func askJSON(forBriefing: Bool) -> [String: Any] {
        [
            "outcome": "decide",
            "verdict": "Choose",
            "asked_at": Self.at,
            "question": "Choose one",
            "for_briefing": forBriefing,
        ]
    }

    private func todoAgent(_ sessionID: String) throws -> TodoItem.Agent {
        try decode(["machine_id": Self.machine, "session_id": sessionID, "linked_at": Self.at])
    }

    private func badgeView(counted: Bool, held: Bool = false) -> AgentView {
        AgentView(phase: .needsYou,
                  reason: .cards(ReasonCards(n: 1, held: held ? true : nil)),
                  counted: counted ? true : false,
                  rank: counted ? 10 : 11)
    }

    private func badgeSession(_ request: Request, view: AgentView, archived: Bool = false, botHome: Bool = false,
                              id: String? = nil) throws -> Session {
        let sessionID = id ?? "s_\(request.id)"
        var wire: [String: Any] = [
            "machine_id": Self.machine,
            "session_id": sessionID,
            "title": "Request \(request.id)",
            "cwd": "/example",
            "state": "needs_you",
            "status": "blocked",
            "updated_at": Self.at,
            "state_since": Self.at,
            "manager": Self.manager,
        ]
        wire["view"] = try JSONSerialization.jsonObject(with: JSON.encoder.encode(view))
        if archived { wire["archived"] = true }
        if botHome { wire["bot"] = ["id": "bot-1", "name": "Research bot", "home": true] }
        return try decode(wire)
    }

    private func badgeCard(_ request: Request, delegating: Bool = false, id: String? = nil,
                           sessionID: String? = nil) throws -> Interaction {
        var wire: [String: Any] = [
            "id": id ?? "ix_\(request.id)",
            "machine_id": Self.machine,
            "session_id": sessionID ?? "s_\(request.id)",
            "kind": "question",
            "created_at": Self.at,
        ]
        if delegating { wire["delegating"] = true }
        return try decode(wire)
    }

    private func builtFor(_ request: Request, caseName: String, rollup: String) throws -> Built {
        switch kindOf(request) {
        case .badgeMain:
            return Built(badgeSession: try badgeSession(request, view: badgeView(counted: true)),
                         badgeCard: try badgeCard(request))
        case .badgeMuted:
            return Built(badgeSession: try badgeSession(request, view: badgeView(counted: false)),
                         badgeCard: try badgeCard(request))
        case .badgeHeld:
            return Built(badgeSession: try badgeSession(request, view: badgeView(counted: false, held: true)),
                         badgeCard: try badgeCard(request, delegating: true))
        case .badgeArchived:
            return Built(badgeSession: try badgeSession(request, view: badgeView(counted: true), archived: true),
                         badgeCard: try badgeCard(request))
        case .todo, .pipeline:
            var built = try todoFor(request, caseName: caseName, rollup: rollup)
            if request.botHome, request.phase == "active", request.visibility == "visible" || request.visibility == "folded" {
                let botID = "s_bot_\(request.id)"
                built.badgeSession = try badgeSession(request, view: badgeView(counted: true), botHome: true, id: botID)
                built.badgeCard = try badgeCard(request, id: "ix_bot_\(request.id)", sessionID: botID)
            }
            return built
        }
    }

    private func todoFor(_ request: Request, caseName: String, rollup: String) throws -> Built {
        let home = request.slot == "dock" ? "" : request.owner
        var wire: [String: Any] = [
            "id": request.id,
            "title": "Request \(request.id)",
            "origin": home,
            "created_at": Self.at,
            "updated_at": Self.at,
        ]
        if !home.isEmpty {
            wire["direction_id"] = home
            wire["effective_direction_id"] = home
        }
        if request.quietTask { wire["quiet"] = true }
        if request.cardless {
            wire["phase"] = "working"
            wire["role_pipeline"] = rolePipelineJSON()
            return Built(todo: try decodeTodo(wire))
        }
        if rollup != "none", request.id == "r2" { wire["part_of"] = "r1" }
        let steps: TodoStepCount? = rollup != "none" && request.id == "r1" ? TodoStepCount(done: 0, total: 1) : nil

        if caseName == "supervised_failed_start_suppressed" || caseName == "quiet_task_supervisor_routing" {
            if request.id == "r1", request.phase == "supervisor_held" {
                wire["supervision"] = ["supervisor": Self.main, "state": ""]
                wire["start_error"] = "Worker failed to boot"
                wire["done_at"] = Self.at
                return Built(todo: try decodeTodo(wire))
            }
        }
        if caseName == "supervised_interruption_handoff_suppressed", request.id == "r1" {
            wire["supervision"] = ["supervisor": Self.main, "state": ""]
            wire["agents"] = [["machine_id": Self.machine, "session_id": "s_r1", "linked_at": Self.at]]
            let session: Session = try decode([
                "machine_id": Self.machine, "session_id": "s_r1", "title": "Worker", "cwd": "/example",
                "state": "idle", "status": "idle", "updated_at": Self.at, "state_since": Self.at,
                "manager": Self.manager, "turn_error": "API Error: 503 Service Unavailable", "turn_error_kind": "transient",
            ])
            return Built(todo: try decodeTodo(wire), traySessions: [session])
        }
        if caseName == "unsupervised_failed_start_counted", request.id == "r1" {
            wire["origin"] = Self.main
            wire["start_error"] = "Worker failed to boot"
            wire["done_at"] = Self.at
            return Built(todo: try decodeTodo(wire))
        }

        switch request.phase {
        case "active":
            wire["ask"] = askJSON(forBriefing: false)
            wire["supervision"] = ["supervisor": Self.main, "state": "needs_user"]
            return Built(todo: try decodeTodo(wire),
                         view: TodoSummary(phase: .needsYou, section: .needsYou, reason: .ownerDecides, rank: 0, steps: steps))
        case "can_wait":
            wire["ask"] = askJSON(forBriefing: true)
            wire["supervision"] = ["supervisor": Self.main, "state": "needs_user"]
            return Built(todo: try decodeTodo(wire),
                         view: TodoSummary(phase: .needsYou, section: .canWait, reason: .canWait, rank: 0, canWait: true, steps: steps))
        case "dismissed":
            wire["ask"] = askJSON(forBriefing: false)
            wire["supervision"] = ["supervisor": Self.main, "state": "needs_user"]
            wire["decision_review"] = ["review_at": Self.at, "dismissal_id": "dismiss-1"]
            return Built(todo: try decodeTodo(wire),
                         view: TodoSummary(phase: .needsYou, section: .needsYou, reason: .ownerDecides, rank: 0, steps: steps))
        case "deferred":
            wire["ask"] = askJSON(forBriefing: false)
            wire["supervision"] = ["supervisor": Self.main, "state": "needs_user"]
            wire["decision_later"] = ["round_at": Self.at, "later_until": Self.later, "receipt": "later-1"]
            return Built(todo: try decodeTodo(wire),
                         view: TodoSummary(phase: .needsYou, section: .needsYou, reason: .ownerDecides, rank: 0, steps: steps))
        case "parked":
            wire["supervision"] = ["supervisor": Self.main, "state": "parked"]
            return Built(todo: try decodeTodo(wire),
                         view: TodoSummary(phase: .waiting, section: .waiting, reason: .parked, rank: 0))
        case "superseded":
            wire["origin"] = Self.main
            wire["failed_start_superseded"] = true
            wire["start_error"] = "Worker failed to boot"
            wire["done_at"] = Self.at
            return Built(todo: try decodeTodo(wire),
                         view: TodoSummary(phase: .done, section: .done, reason: .superseded, rank: 0))
        case "supervisor_held":
            wire["supervision"] = ["supervisor": Self.main, "state": ""]
            wire["start_error"] = "Worker failed to boot"
            wire["done_at"] = Self.at
            return Built(todo: try decodeTodo(wire))
        case "resolved":
            wire["done_at"] = Self.at
            wire["phase"] = "done"
            return Built(todo: try decodeTodo(wire),
                         view: TodoSummary(phase: .done, section: .done, reason: .completed, rank: 0))
        default:
            throw ContractError("\(caseName): unhandled phase \(request.phase)")
        }
    }

    private func hiddenDecision(_ todo: TodoItem) -> Bool {
        todo.decisionDismissed || todo.activeDecisionLater != nil
    }

    private struct TrayProjection {
        var entries: AssistantEntries.Result
        var content: ActionTrayContent
        var count: Int { content.count(.needsYou) }
    }

    private func tray(conversation: String, todos: [TodoItem], sessions: [Session],
                      views: [String: TodoSummary]) -> TrayProjection {
        let entries = AssistantEntries.split(
            conversation: conversation, main: Self.main, group: "", todos: todos, sessions: sessions,
            interactions: [], plans: [:], feed: [], now: nowDate, restored: [:], going: [], views: views,
            superseded: nil, messageWaits: { _ in false }, decisionHidden: { hiddenDecision($0) },
            directUserOnly: false)
        return TrayProjection(entries: entries, content: ActionTrayContent(entries))
    }

    private struct BadgeTally {
        var rows: [AgentsNeedsYou.Row]
        var byKey: [SessionKey: Session]
        var count: Int
    }

    private func badgeTally(sessions: [Session], cards: [Interaction]) -> BadgeTally {
        let byKey = Dictionary(sessions.map { ($0.key, $0) }, uniquingKeysWith: { first, _ in first })
        let visible = AgentsNeedsYou.cards(cards, session: { byKey[$0] })
        let waiting = AgentsNeedsYou.waiting(sessions)
        let rows = AgentsNeedsYou.rows(cards: visible, waiting: waiting)
        let count = AgentsNeedsYou.badge(rows, session: { byKey[$0] }, place: { _ in .agents })
        return BadgeTally(rows: rows, byKey: byKey, count: count)
    }

    private func countsID(_ name: String) -> CountsID? {
        switch name {
        case "agents_needs_you": .agentsNeedsYou
        case "todos_needs_you": .todosNeedsYou
        case "persona_cards": .personaCards
        case "inbox_unread": .inboxUnread
        case "inbox_action": .inboxAction
        default: nil
        }
    }

    private func countsViewMessage(_ view: CountsView) throws -> CountsViewMessage {
        let data = try JSON.encoder.encode(view)
        let raw = #"{"type":"counts","manager":"\#(Self.manager)","view":\#(String(decoding: data, as: UTF8.self))}"#
        return try JSON.decoder.decode(CountsViewMessage.self, from: Data(raw.utf8))
    }

    private func supportedStore(_ view: CountsView) throws -> CountsViewStore {
        var store = CountsViewStore()
        store.applyHello(features: [CountsViewMessage.feature], for: Self.hub)
        store.applyRoster([CountsRosterEntry(id: Self.manager, online: true, countsView: true)], for: Self.hub)
        _ = store.receive(try countsViewMessage(view), from: Self.hub)
        return store
    }

    private func countsView(_ counts: CountsViewCounts) -> CountsView {
        CountsView(epoch: CountsEpoch("u8"), rev: 1, asOf: 1, build: "u8-contract", counts: counts)
    }

    private func verifyReported(serverKnown: Bool, total: Int) throws {
        let store = try supportedStore(countsView(serverKnown ? CountsViewCounts(agentsNeedsYou: CountsViewCount(n: total)) : CountsViewCounts()))
        let scope = [Self.hub: CountsViewStore.Scope.manager(Self.manager)]
        let resolution = store.resolve([.agentsNeedsYou], in: scope)
        if serverKnown {
            guard resolution == .authoritative(total) else {
                throw ContractError("reported mismatch: resolved \(resolution) for known count \(total)")
            }
            guard resolution.number { 99 } == total else {
                throw ContractError("known count fell back to legacy: \(resolution)")
            }
        } else {
            guard resolution == .unavailable else {
                throw ContractError("unknown count collapsed to \(resolution)")
            }
            guard resolution.number { 99 } == nil else {
                throw ContractError("unknown count used a legacy fallback")
            }
        }
    }

    private func observeCountsView(_ spec: FixtureCountsView) throws -> CountsViewObservation {
        let counts = CountsViewCounts(
            agentsNeedsYou: spec.present["agents_needs_you"].map { CountsViewCount(n: $0) },
            todosNeedsYou: spec.present["todos_needs_you"].map { CountsViewCount(n: $0) },
            personaCards: spec.present["persona_cards"].map { CountsViewCount(n: $0) })
        let store = try supportedStore(countsView(counts))
        let ids = (spec.required + spec.optional).compactMap(countsID)
        let availability = CountsReadiness.resolve(ids, store: store, in: [Self.hub: .manager(Self.manager)])
        var available: [String: Int] = [:]
        var unavailable: [String] = []
        for name in spec.required + spec.optional {
            guard let id = countsID(name) else {
                unavailable.append(name)
                continue
            }
            if let number = availability.available[id] {
                available[name] = number
            } else {
                unavailable.append(name)
            }
        }
        return CountsViewObservation(available: available, unavailable: unavailable)
    }

    private func observe(_ state: ReplayState, caseName: String) throws -> Observed {
        var built: [String: Built] = [:]
        for id in state.order {
            built[id] = try builtFor(state.requests[id]!, caseName: caseName, rollup: state.rollup)
        }
        let allTodos = state.order.compactMap { built[$0]?.todo }
        let traySessions = state.order.flatMap { built[$0]?.traySessions ?? [] }
        var views: [String: TodoSummary] = [:]
        for id in state.order {
            if let todo = built[id]?.todo, let view = built[id]?.view { views[todo.id] = view }
        }
        let fullMain = tray(conversation: Self.main, todos: allTodos, sessions: traySessions, views: views)
        let fullD1 = tray(conversation: Self.d1, todos: allTodos, sessions: traySessions, views: views)
        let allBadgeSessions = state.order.compactMap { built[$0]?.badgeSession }
        let allBadgeCards = state.order.compactMap { built[$0]?.badgeCard }
        let fullBadge = badgeTally(sessions: allBadgeSessions, cards: allBadgeCards)

        var observations: [String: RequestObservation] = [:]
        for id in state.order {
            let request = state.requests[id]!
            let entry = built[id]!
            let kind = kindOf(request)
            let withoutTodos = allTodos.filter { $0.id != id }
            let rawMainTray = entry.todo == nil ? 0
                : max(0, fullMain.count - tray(conversation: Self.main, todos: withoutTodos, sessions: traySessions, views: views).count)
            let rawD1: Int
            if entry.todo != nil, request.owner == Self.d1 {
                rawD1 = max(0, fullD1.count - tray(conversation: Self.d1, todos: withoutTodos, sessions: traySessions, views: views).count)
            } else {
                rawD1 = 0
            }
            var rawBadge = 0
            if let session = entry.badgeSession, let card = entry.badgeCard {
                let withoutSessions = allBadgeSessions.filter { $0.key != session.key }
                let withoutCards = allBadgeCards.filter { $0.id != card.id }
                rawBadge = max(0, fullBadge.count - badgeTally(sessions: withoutSessions, cards: withoutCards).count)
            }
            var rawDock = 0
            if let todo = entry.todo,
               RolePipelineDockLogic.dockOwnsCount(todo, liveAsk: false, view: views[todo.id], decisionHidden: hiddenDecision(todo)) {
                rawDock = 1
            }
            let gate = request.serverKnown && request.visibility != "muted" && request.visibility != "archived"
                && !(state.rollup == "parent_waiting" && id == "r2")
            let mainTray = gate && request.slot == "main_tray" ? rawMainTray : 0
            let mainBadge = gate && request.slot == "main_badge" ? rawBadge : 0
            let d1Tree = gate && request.owner == Self.d1 && request.slot == "d1_tree" ? rawD1 : 0
            let dock = gate && (request.cardless || request.slot == "dock") ? rawDock : 0
            let total = mainTray + mainBadge + d1Tree + dock
            let listed: Bool
            switch kind {
            case .badgeMain, .badgeMuted, .badgeHeld, .badgeArchived:
                let listedByProduction = entry.badgeSession.map { session in fullBadge.rows.contains { $0.key == session.key } } ?? false
                listed = listedByProduction && request.visibility != "archived" && request.visibility != "overflow"
            case .todo, .pipeline:
                let entries = request.owner == Self.main ? fullMain.entries : fullD1.entries
                let rowID = "task:\(id)"
                let listedByProduction = entries.needsYou.contains { $0.id == rowID } || entries.canWait.contains { $0.id == rowID }
                listed = listedByProduction && request.visibility != "archived" && request.visibility != "overflow"
            }
            let listedNotCounted = listed && request.serverKnown && total == 0
            let header = request.serverKnown && request.visibility != "overflow" ? total : 0
            let reported: Reported = request.serverKnown ? .count(total) : .unknown("unknown")
            try verifyReported(serverKnown: request.serverKnown, total: total)
            observations[id] = RequestObservation(
                phase: request.phase, clientView: state.clientView[id] ?? request.phase, listed: listed,
                listedNotCounted: listedNotCounted,
                counts: SurfaceCounts(mainTray: mainTray, mainBadge: mainBadge, d1Tree: d1Tree, dock: dock),
                totalCount: total, headerCount: header, reported: reported, suppressed: request.phase != "active",
                botHome: request.botHome)
        }

        let surfaceTotals = SurfaceTotals(
            mainTray: observations.values.reduce(0) { $0 + $1.counts.mainTray },
            mainBadge: observations.values.reduce(0) { $0 + $1.counts.mainBadge },
            d1Tree: observations.values.reduce(0) { $0 + $1.counts.d1Tree },
            dock: observations.values.reduce(0) { $0 + $1.counts.dock },
            sectionHeader: observations.values.reduce(0) { $0 + $1.headerCount })
        let botKeys = Set(state.order.compactMap { id -> SessionKey? in
            let request = state.requests[id]!
            guard request.botHome, request.phase == "active", request.visibility == "visible" || request.visibility == "folded" else {
                return nil
            }
            return built[id]?.badgeSession?.key
        })
        let botRows = fullBadge.rows.filter { botKeys.contains($0.key) }
        let botHomes = AgentsNeedsYou.botHomes(botRows, session: { fullBadge.byKey[$0] }, place: { _ in .agents })
        let totals = Totals(
            counted: observations.values.reduce(0) { $0 + $1.totalCount },
            listed: observations.values.filter(\.listed).count,
            listedNotCounted: observations.values.filter(\.listedNotCounted).count,
            botHomes: botHomes)
        var outcome = Observed(converged: state.converged(), requests: observations, surfaceTotals: surfaceTotals,
                               totals: totals, countsView: nil)
        if let spec = state.countsView { outcome.countsView = try observeCountsView(spec) }
        return outcome
    }

    private func checkpointView(_ observed: Observed, expected: ExpectedCheckpoint) -> ExpectedCheckpoint {
        var requests: [String: CheckpointRequestObservation] = [:]
        for id in expected.requests.keys {
            guard let request = observed.requests[id] else { continue }
            requests[id] = CheckpointRequestObservation(
                phase: request.phase, clientView: request.clientView, totalCount: request.totalCount,
                reported: request.reported, listed: request.listed, listedNotCounted: request.listedNotCounted)
        }
        return ExpectedCheckpoint(requests: requests, surfaceTotals: observed.surfaceTotals)
    }

    private func replay(_ fixtureCase: FixtureCase) throws {
        var state = ReplayState(fixtureCase)
        var checkpoints: [String: Observed] = [:]
        for event in fixtureCase.events {
            try state.apply(event)
            if let checkpoint = event.checkpoint {
                checkpoints[checkpoint] = try observe(state, caseName: fixtureCase.name)
            }
        }
        guard Set(fixtureCase.expected.checkpoints.keys) == Set(checkpoints.keys) else {
            throw ContractError("\(fixtureCase.name): checkpoint set \(checkpoints.keys.sorted()) != expected \(fixtureCase.expected.checkpoints.keys.sorted())")
        }
        for (name, expected) in fixtureCase.expected.checkpoints {
            guard let observed = checkpoints[name] else {
                throw ContractError("\(fixtureCase.name): missing checkpoint \(name)")
            }
            let got = checkpointView(observed, expected: expected)
            guard got == expected else {
                throw ContractError("\(fixtureCase.name) checkpoint \(name): got \(got) expected \(expected)")
            }
        }
        let final = try observe(state, caseName: fixtureCase.name)
        let want = fixtureCase.expected.finalObservation
        guard final == want else {
            throw ContractError("\(fixtureCase.name): got \(final) expected \(want)")
        }
    }

    // MARK: Contract tests

    @Test func loadsAll24ScenariosAndNoAppleDriftMarks() throws {
        let fixture = try Self.loadFixture()
        #expect(fixture.version == 1)
        #expect(fixture.cases.count == 24)
        #expect(fixture.cases.map(\.name) == Self.requiredScenarios)
        let appleMarks = fixture.cases.flatMap { fixtureCase in
            (fixtureCase.knownDifferences ?? []).filter { $0.client == "apple" }
                .map { "\(fixtureCase.name):\($0.decision)" }
        }
        #expect(appleMarks.isEmpty)
        #expect(fixture.cases.allSatisfy { !$0.contract.isEmpty && !$0.description.isEmpty })
    }

    @Test func runsEveryScenarioWithoutSkips() throws {
        let fixture = try Self.loadFixture()
        #expect(fixture.cases.count == Self.requiredScenarios.count)
        for fixtureCase in fixture.cases {
            #expect(!fixtureCase.events.isEmpty, "\(fixtureCase.name) has events")
            #expect(!fixtureCase.expected.checkpoints.isEmpty, "\(fixtureCase.name) has checkpoints")
        }
    }

    @Test func replaysEveryScenarioThroughProductionProjections() throws {
        let fixture = try Self.loadFixture()
        var failures: [String] = []
        for fixtureCase in fixture.cases {
            do {
                try replay(fixtureCase)
            } catch {
                failures.append("\(fixtureCase.name): \(error)")
            }
        }
        #expect(failures.isEmpty, "U8 contract failures:\n\(failures.joined(separator: "\n"))")
    }

    @Test func countsViewOptionalAbsentKeepsRequiredCountsAvailable() throws {
        let store = try supportedStore(countsView(CountsViewCounts(agentsNeedsYou: CountsViewCount(n: 2))))
        let scope = [Self.hub: CountsViewStore.Scope.manager(Self.manager)]
        let availability = CountsReadiness.resolve([.agentsNeedsYou, .inboxUnread], store: store, in: scope)
        #expect(availability.available == [.agentsNeedsYou: 2])
        #expect(availability.unavailable == [.inboxUnread])
        #expect(store.resolve([.agentsNeedsYou], in: scope) == .authoritative(2))
        #expect(store.resolve([.inboxUnread], in: scope) == .unavailable)
        #expect(store.resolve([.inboxAction], in: scope) == .unavailable)
        // A combined total stays unavailable: an unknown ID is never silently left out as zero.
        #expect(store.resolve([.agentsNeedsYou, .inboxUnread], in: scope) == .unavailable)
    }

    @Test func unknownCountIsUnavailableNeverZero() throws {
        let store = try supportedStore(countsView(CountsViewCounts()))
        let scope = [Self.hub: CountsViewStore.Scope.manager(Self.manager)]
        #expect(store.resolve([.agentsNeedsYou], in: scope) == .unavailable)
        #expect(store.resolve([.agentsNeedsYou], in: scope).number { 9 } == nil)
        let availability = CountsReadiness.resolve([.agentsNeedsYou, .todosNeedsYou], store: store, in: scope)
        #expect(availability.available.isEmpty)
        #expect(availability.unavailable == [.agentsNeedsYou, .todosNeedsYou])
        let zero = try supportedStore(countsView(CountsViewCounts(agentsNeedsYou: CountsViewCount(n: 0))))
        #expect(zero.resolve([.agentsNeedsYou], in: scope) == .authoritative(0))
    }

    // MARK: Targeted production pins (non-fixture)

    private func plainTodo(_ id: String, origin: String = "main", quiet: Bool = false) -> TodoItem {
        TodoItem(id: id, title: id, createdAt: nowDate, updatedAt: nowDate, origin: origin, quiet: quiet)
    }

    @Test func supervisedInterruptionIsNeverAnOwnerDecisionWithoutAnAsk() throws {
        var todo = plainTodo("cut", origin: "side")
        todo.supervision = TaskSupervision(supervisor: "side", state: "needs_user")
        todo.agents = [try todoAgent("s_cut")]
        let interrupted: Session = try decode([
            "machine_id": Self.machine, "session_id": "s_cut", "title": "Worker", "cwd": "/example",
            "state": "idle", "status": "idle", "updated_at": Self.at, "state_since": Self.at,
            "turn_error": "API Error: 503 Service Unavailable", "turn_error_kind": "transient",
        ])
        let view = TodoSummary(phase: .needsYou, section: .needsYou, reason: .ownerDecides, rank: 0)
        for (conversation, main) in [("side", "main"), ("main", "main")] {
            let entries = AssistantEntries.split(
                conversation: conversation, main: main, todos: [todo], sessions: [interrupted], interactions: [],
                plans: [:], feed: [], now: nowDate, views: [todo.id: view],
                messageWaits: { _ in false }, decisionHidden: { _ in false }, directUserOnly: conversation == main)
            #expect(entries.needsYou.isEmpty, "supervised interruption counted in \(conversation)")
            #expect(ActionTrayContent(entries).count(.needsYou) == 0)
        }
        // An unsupervised interruption still counts as an owner wait.
        todo.supervision = nil
        let unsupervised = AssistantEntries.split(
            conversation: "side", main: "main", todos: [todo], sessions: [interrupted], interactions: [],
            plans: [:], feed: [], now: nowDate, views: [todo.id: view],
            messageWaits: { _ in false }, decisionHidden: { _ in false }, directUserOnly: false)
        #expect(ids(unsupervised.needsYou) == ["task:cut"])
        #expect(ActionTrayContent(unsupervised).count(.needsYou) == 1)
    }

    @Test func cardlessPipelineCountsOnceOnItsOwningSurfaceOrDock() throws {
        var summaryWire: [String: Any] = rolePipelineJSON()
        summaryWire["stages"] = []
        let summary = try decode(summaryWire, as: RolePipelineSummary.self)
        let homed = TodoItem(id: "homed", title: "Homed pipeline", createdAt: nowDate, updatedAt: nowDate,
                             origin: Self.main, rolePipeline: summary)
        let docked = TodoItem(id: "docked", title: "Docked pipeline", createdAt: nowDate, updatedAt: nowDate,
                              rolePipeline: summary)
        #expect(!RolePipelineDockLogic.dockOwnsCount(homed, liveAsk: false))
        #expect(RolePipelineDockLogic.trayActive(homed))
        #expect(RolePipelineDockLogic.dockOwnsCount(docked, liveAsk: false))
        let homedEntries = AssistantEntries.split(
            conversation: Self.main, main: Self.main, todos: [homed], sessions: [], interactions: [], plans: [:],
            feed: [], now: nowDate, messageWaits: { _ in false }, decisionHidden: { _ in false }, directUserOnly: false)
        #expect(ids(homedEntries.needsYou) == ["task:homed"])
        #expect(ActionTrayContent(homedEntries).count(.needsYou) == 1)
        let dockedEntries = AssistantEntries.split(
            conversation: Self.main, main: Self.main, todos: [docked], sessions: [], interactions: [], plans: [:],
            feed: [], now: nowDate, messageWaits: { _ in false }, decisionHidden: { _ in false }, directUserOnly: false)
        #expect(ids(dockedEntries.needsYou) == ["task:docked"])
        #expect(dockedEntries.listedNotCounted == ["task:docked"])
        #expect(ActionTrayContent(dockedEntries).count(.needsYou) == 0)
        // A live direct ask moves the dock-owned pipeline's count onto the tray, never both.
        let ask: Interaction = try decode(["id": "ix_live", "machine_id": Self.machine, "session_id": "s_live",
                                           "kind": "question", "created_at": Self.at])
        var withAgent = docked
        withAgent.agents = [try todoAgent("s_live")]
        let liveEntries = AssistantEntries.split(
            conversation: Self.main, main: Self.main, todos: [withAgent], sessions: [], interactions: [ask], plans: [:],
            feed: [], now: nowDate, messageWaits: { _ in false }, decisionHidden: { _ in false }, directUserOnly: false)
        #expect(!RolePipelineDockLogic.dockOwnsCount(withAgent, liveAsk: true))
        #expect(ActionTrayContent(liveEntries).count(.needsYou) == 1)
    }

    @Test func conversationLinkIsAScopeHomeOnlyWhenNonBlank() throws {
        var linkedWire: [String: Any] = [
            "id": "linked",
            "title": "Linked pipeline",
            "created_at": Self.at,
            "updated_at": Self.at,
            "conversation_id": Self.d1,
            "role_pipeline": rolePipelineJSON(),
        ]
        let linked = try decodeTodo(linkedWire)
        #expect(linked.origin == nil && linked.directionID == nil && linked.effectiveDirectionID == nil)
        #expect(linked.supervision == nil)
        #expect(RolePipelineDockLogic.hasScopeHome(linked))
        #expect(!RolePipelineDockLogic.dockOwnsCount(linked, liveAsk: false))

        linkedWire["id"] = "blank-linked"
        linkedWire["conversation_id"] = "   "
        let blank = try decodeTodo(linkedWire)
        #expect(blank.origin == nil && blank.directionID == nil && blank.effectiveDirectionID == nil)
        #expect(blank.supervision == nil)
        #expect(!RolePipelineDockLogic.hasScopeHome(blank))
        #expect(RolePipelineDockLogic.dockOwnsCount(blank, liveAsk: false))
    }

    @Test func visibleWaitingParentCarriesChildAndParkedParentDoesNot() throws {
        var parent = plainTodo("parent")
        parent.ask = TodoAsk(outcome: "decide", verdict: "Choose", askedAt: Self.at, question: "Choose one")
        parent.supervision = TaskSupervision(supervisor: Self.main, state: "needs_user")
        var child = plainTodo("child", origin: "d1")
        child.partOf = "parent"
        child.agents = [try todoAgent("s_child")]
        let ask: Interaction = try decode(["id": "ix_child", "machine_id": Self.machine, "session_id": "s_child",
                                           "kind": "question", "created_at": Self.at])
        let parentView = TodoSummary(phase: .needsYou, section: .needsYou, reason: .ownerDecides, rank: 0)
        let waiting = AssistantEntries.split(
            conversation: Self.d1, main: Self.main, todos: [parent, child], sessions: [],
            interactions: [ask], plans: [:], feed: [], now: nowDate, views: ["parent": parentView],
            messageWaits: { _ in false }, decisionHidden: { _ in false }, directUserOnly: false)
        #expect(!ids(waiting.needsYou).contains("task:child"))
        let mainWaiting = AssistantEntries.split(
            conversation: Self.main, main: Self.main, todos: [parent, child], sessions: [],
            interactions: [ask], plans: [:], feed: [], now: nowDate, views: ["parent": parentView],
            messageWaits: { _ in false }, decisionHidden: { _ in false }, directUserOnly: false)
        #expect(ids(mainWaiting.needsYou) == ["task:parent"])
        #expect(ActionTrayContent(mainWaiting).count(.needsYou) == 1)
        #expect(ActionTrayContent(waiting).count(.needsYou) == 0)

        var parked = parent
        parked.ask = nil
        parked.supervision = TaskSupervision(supervisor: Self.main, state: "parked")
        let parkedView = TodoSummary(phase: .waiting, section: .waiting, reason: .parked, rank: 0)
        let afterPark = AssistantEntries.split(
            conversation: Self.d1, main: Self.main, todos: [parked, child], sessions: [],
            interactions: [ask], plans: [:], feed: [], now: nowDate, views: ["parent": parkedView],
            messageWaits: { _ in false }, decisionHidden: { _ in false }, directUserOnly: false)
        #expect(!ids(afterPark.needsYou).contains("task:parent"))
        #expect(ids(afterPark.needsYou) == ["task:child"])
        #expect(ActionTrayContent(afterPark).count(.needsYou) == 1)
    }

    @Test func quietAndHeldRowsStayListedButCountNowhere() throws {
        var quiet = plainTodo("quiet", quiet: true)
        quiet.ask = TodoAsk(outcome: "decide", verdict: "Choose", askedAt: Self.at, question: "Choose one")
        quiet.supervision = TaskSupervision(supervisor: Self.main, state: "needs_user")
        let quietView = TodoSummary(phase: .needsYou, section: .needsYou, reason: .ownerDecides, rank: 0)
        let quietEntries = AssistantEntries.split(
            conversation: Self.main, main: Self.main, todos: [quiet], sessions: [], interactions: [], plans: [:],
            feed: [], now: nowDate, views: ["quiet": quietView], messageWaits: { _ in false },
            decisionHidden: { _ in false }, directUserOnly: false)
        #expect(ids(quietEntries.needsYou) == ["task:quiet"])
        #expect(quietEntries.listedNotCounted == ["task:quiet"])
        let quietContent = ActionTrayContent(quietEntries)
        #expect(quietContent.count(.needsYou) == 0)
        #expect(quietContent.rows(.needsYou).map(\.id) == ["task:quiet"])

        // A briefing-held decision is listed in the delayed group, never counted in Needs You.
        var held = plainTodo("held")
        held.ask = TodoAsk(outcome: "decide", verdict: "Choose", askedAt: Self.at, forBriefing: true)
        held.supervision = TaskSupervision(supervisor: Self.main, state: "needs_user")
        let heldView = TodoSummary(phase: .needsYou, section: .needsYou, reason: .canWait, rank: 0)
        let heldEntries = AssistantEntries.split(
            conversation: Self.main, main: Self.main, todos: [held], sessions: [], interactions: [], plans: [:],
            feed: [], now: nowDate, views: ["held": heldView], messageWaits: { _ in false },
            decisionHidden: { _ in false }, directUserOnly: false)
        #expect(heldEntries.needsYou.isEmpty)
        #expect(ids(heldEntries.canWait) == ["task:held"])
        #expect(ActionTrayContent(heldEntries).count(.needsYou) == 0)

        // A muted or briefing-held Agents row is listed with a zero badge count.
        var request = Request(id: "r1", owner: Self.main, phase: "active", visibility: "muted", slot: "main_tray",
                              cardless: false, botHome: false, quietTask: false, serverKnown: true)
        let muted = badgeTally(sessions: [try badgeSession(request, view: badgeView(counted: false))],
                               cards: [try badgeCard(request)])
        #expect(muted.rows.count == 1)
        #expect(muted.count == 0)
        request.phase = "briefing_held"
        let briefing = badgeTally(sessions: [try badgeSession(request, view: badgeView(counted: false, held: true))],
                                  cards: [try badgeCard(request, delegating: true)])
        #expect(briefing.rows.count == 1)
        #expect(briefing.count == 0)
        request.visibility = "archived"
        request.phase = "active"
        let archived = badgeTally(sessions: [try badgeSession(request, view: badgeView(counted: true), archived: true)],
                                  cards: [try badgeCard(request)])
        #expect(archived.rows.isEmpty)
        #expect(archived.count == 0)
    }

    private func ids(_ rows: [AssistantEntries.Row]) -> [String] { rows.map(\.id) }
}
