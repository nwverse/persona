import Foundation

// The question outline's wire (#45454; server/internal/assistantwire/overview_outline.go, routes under
// `/api/v1/assistant/overview-outline`). The manager owns every rule: which tab a row is in, read at its current
// revision, cleared, and the per-tab counts. This file only reads its answers and writes the bodies it accepts, which
// refuse unknown fields. Decoding is tolerant, as the web client's (`web/src/lib/overview-outline.ts`): an odd value
// reads as its default and never drops the rest of the answer. Foundation only, so its logic is tested without a UI.

/// A node's level: a group, a subgroup, or an item (a question settled in a conversation, or a reference to a task).
nonisolated enum OutlineKind: String, Sendable, Hashable, CaseIterable {
    case group
    case subgroup
    case question
    case taskRef = "task_ref"

    var isLeaf: Bool { self == .question || self == .taskRef }
}

/// Where a node's question or task stands.
nonisolated enum OutlineStatus: String, Sendable, Hashable, CaseIterable {
    case inProgress = "in_progress"
    case blocked
    case concluded
    case interrupted
}

/// The five tabs, in the order the sheet shows them: unread first, then what is still moving, then the rest.
nonisolated enum OutlineView: String, Sendable, Hashable, CaseIterable, Identifiable {
    case unread
    case activeBlocked = "active_blocked"
    case all
    case read
    case cleared

    var id: String { rawValue }
}

/// One outline row. `read` and `cleared` are the manager's; clients never derive them from timestamps.
nonisolated struct OutlineNode: Decodable, Identifiable, Hashable, Sendable {
    var id: String
    var directionID: String
    var parentID: String
    var sortOrder: Int64
    var kind: OutlineKind
    var title: String
    var summary: String
    var status: OutlineStatus
    var sourceConversationID: String
    var sourceMessageAnchor: String
    var sourceTodoID: String
    var read: Bool
    var cleared: Bool
    var userAdded: Bool
    var updatedAt: Date?
    var children: [OutlineNode]

    init(id: String, directionID: String = "", parentID: String = "", sortOrder: Int64 = 0, kind: OutlineKind = .question,
         title: String, summary: String = "", status: OutlineStatus = .concluded, sourceConversationID: String = "",
         sourceMessageAnchor: String = "", sourceTodoID: String = "", read: Bool = false, cleared: Bool = false,
         userAdded: Bool = false, updatedAt: Date? = nil, children: [OutlineNode] = []) {
        self.id = id
        self.directionID = directionID
        self.parentID = parentID
        self.sortOrder = sortOrder
        self.kind = kind
        self.title = title
        self.summary = summary
        self.status = status
        self.sourceConversationID = sourceConversationID
        self.sourceMessageAnchor = sourceMessageAnchor
        self.sourceTodoID = sourceTodoID
        self.read = read
        self.cleared = cleared
        self.userAdded = userAdded
        self.updatedAt = updatedAt
        self.children = children
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        func text(_ key: CodingKeys) -> String { ((try? c.decodeIfPresent(String.self, forKey: key)) ?? nil) ?? "" }
        func flag(_ key: CodingKeys) -> Bool { ((try? c.decodeIfPresent(Bool.self, forKey: key)) ?? nil) ?? false }
        id = text(.id)
        directionID = text(.directionID)
        parentID = text(.parentID)
        sortOrder = ((try? c.decodeIfPresent(Int64.self, forKey: .sortOrder)) ?? nil) ?? 0
        kind = OutlineKind(rawValue: text(.kind)) ?? .question
        title = text(.title)
        summary = text(.summary)
        status = OutlineStatus(rawValue: text(.status)) ?? .concluded
        sourceConversationID = text(.sourceConversationID)
        sourceMessageAnchor = text(.sourceMessageAnchor)
        sourceTodoID = text(.sourceTodoID)
        read = flag(.read)
        cleared = flag(.cleared)
        userAdded = flag(.userAdded)
        updatedAt = OutlineTime.parse(text(.updatedAt))
        children = ((try? c.decodeIfPresent([OutlineNode].self, forKey: .children)) ?? nil) ?? []
    }

    private enum CodingKeys: String, CodingKey {
        case id, kind, title, summary, status, read, cleared, children
        case directionID = "direction_id", parentID = "parent_id", sortOrder = "sort_order"
        case sourceConversationID = "source_conversation_id", sourceMessageAnchor = "source_message_anchor"
        case sourceTodoID = "source_todo_id", userAdded = "user_added", updatedAt = "updated_at"
    }
}

/// One block of the answer: a direction (the default grouping) with its tree of groups and items.
nonisolated struct OutlineSection: Decodable, Identifiable, Hashable, Sendable {
    var key: String
    var label: String
    var nodes: [OutlineNode]

    var id: String { key }

    init(key: String, label: String = "", nodes: [OutlineNode]) {
        self.key = key
        self.label = label
        self.nodes = nodes
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        key = ((try? c.decodeIfPresent(String.self, forKey: .key)) ?? nil) ?? ""
        label = ((try? c.decodeIfPresent(String.self, forKey: .label)) ?? nil) ?? ""
        nodes = ((try? c.decodeIfPresent([OutlineNode].self, forKey: .nodes)) ?? nil) ?? []
    }

    private enum CodingKeys: String, CodingKey { case key, label, nodes }
}

/// The per-tab item counts of the same scope, so every filter shows its number from one read.
nonisolated struct OutlineCounts: Decodable, Hashable, Sendable {
    var all = 0
    var unread = 0
    var read = 0
    var activeBlocked = 0
    var cleared = 0

    init(all: Int = 0, unread: Int = 0, read: Int = 0, activeBlocked: Int = 0, cleared: Int = 0) {
        (self.all, self.unread, self.read, self.activeBlocked, self.cleared) = (all, unread, read, activeBlocked, cleared)
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        func n(_ key: CodingKeys) -> Int { max(0, ((try? c.decodeIfPresent(Int.self, forKey: key)) ?? nil) ?? 0) }
        (all, unread, read, activeBlocked, cleared) = (n(.all), n(.unread), n(.read), n(.activeBlocked), n(.cleared))
    }

    func count(_ view: OutlineView) -> Int {
        switch view {
        case .all: all
        case .unread: unread
        case .read: read
        case .activeBlocked: activeBlocked
        case .cleared: cleared
        }
    }

    private enum CodingKeys: String, CodingKey { case all, unread, read, cleared, activeBlocked = "active_blocked" }
}

/// The answer of `GET /api/v1/assistant/overview-outline`.
nonisolated struct OutlineAnswer: Decodable, Hashable, Sendable {
    var view: OutlineView
    var sections: [OutlineSection]
    var counts: OutlineCounts

    init(view: OutlineView = .all, sections: [OutlineSection] = [], counts: OutlineCounts = .init()) {
        (self.view, self.sections, self.counts) = (view, sections, counts)
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        view = OutlineView(rawValue: ((try? c.decodeIfPresent(String.self, forKey: .view)) ?? nil) ?? "") ?? .all
        sections = ((try? c.decodeIfPresent([OutlineSection].self, forKey: .sections)) ?? nil) ?? []
        counts = ((try? c.decodeIfPresent(OutlineCounts.self, forKey: .counts)) ?? nil) ?? .init()
    }

    private enum CodingKeys: String, CodingKey { case view, sections, counts }
}

/// The automatic summary's rules for one scope (`GET`/`PUT`/`DELETE …/prompt-config`): the global default or a direction.
nonisolated struct OutlinePromptConfig: Decodable, Hashable, Sendable {
    static let globalScope = "global"

    var scope: String
    var customInstructions: String
    var requireExplicitSubject: Bool
    var inherited: Bool
    var effectivePrompt: String

    init(scope: String = globalScope, customInstructions: String = "", requireExplicitSubject: Bool = true,
         inherited: Bool = false, effectivePrompt: String = "") {
        self.scope = scope
        self.customInstructions = customInstructions
        self.requireExplicitSubject = requireExplicitSubject
        self.inherited = inherited
        self.effectivePrompt = effectivePrompt
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let raw = ((try? c.decodeIfPresent(String.self, forKey: .scope)) ?? nil) ?? ""
        scope = raw.isEmpty ? Self.globalScope : raw
        customInstructions = ((try? c.decodeIfPresent(String.self, forKey: .customInstructions)) ?? nil) ?? ""
        requireExplicitSubject = ((try? c.decodeIfPresent(Bool.self, forKey: .requireExplicitSubject)) ?? nil) ?? true
        inherited = ((try? c.decodeIfPresent(Bool.self, forKey: .inherited)) ?? nil) ?? false
        effectivePrompt = ((try? c.decodeIfPresent(String.self, forKey: .effectivePrompt)) ?? nil) ?? ""
    }

    private enum CodingKeys: String, CodingKey {
        case scope, inherited
        case customInstructions = "custom_instructions", requireExplicitSubject = "require_explicit_subject"
        case effectivePrompt = "effective_prompt"
    }
}

// MARK: Request bodies (the manager refuses unknown fields: only these keys are ever sent)

/// `POST …/nodes`: "Add to Question Outline". A group title finds or makes a top-level group of that name.
nonisolated struct OutlineNodeAddBody: Encodable, Sendable, Equatable {
    var directionID: String
    var title: String
    var parentID: String?
    var groupTitle: String?
    var kind: String? = OutlineKind.question.rawValue
    var sourceKind: String? = "chat"
    var status: String? = OutlineStatus.concluded.rawValue
    var sourceConversationID: String?
    var sourceMessageAnchor: String?

    private enum CodingKeys: String, CodingKey {
        case title, kind, status
        case directionID = "direction_id", parentID = "parent_id", groupTitle = "group_title", sourceKind = "source_kind"
        case sourceConversationID = "source_conversation_id", sourceMessageAnchor = "source_message_anchor"
    }
}

/// `PATCH …/nodes/{id}`: rename, or move under another group of its direction (every edit locks the node).
nonisolated struct OutlineNodeEditBody: Encodable, Sendable, Equatable {
    var title: String?
    var parentID: String?
    var moveToRoot: Bool?

    private enum CodingKeys: String, CodingKey {
        case title
        case parentID = "parent_id", moveToRoot = "move_to_root"
    }
}

/// `POST …/clear-read`: a direction's read items ("" the main conversation's), or every direction's without one.
nonisolated struct OutlineClearReadBody: Encodable, Sendable, Equatable {
    var directionID: String?

    private enum CodingKeys: String, CodingKey { case directionID = "direction_id" }
}

/// `PUT …/prompt-config`: the owner's rules for one scope.
nonisolated struct OutlinePromptConfigBody: Encodable, Sendable, Equatable {
    var scope: String
    var customInstructions: String
    var requireExplicitSubject: Bool

    private enum CodingKeys: String, CodingKey {
        case scope
        case customInstructions = "custom_instructions", requireExplicitSubject = "require_explicit_subject"
    }
}

// MARK: Pure rules the views share

/// Wire times: RFC 3339 with or without fractions; "", Go's zero time or anything unreadable is no time.
nonisolated enum OutlineTime {
    nonisolated(unsafe) private static let fractional: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }()
    nonisolated(unsafe) private static let whole: ISO8601DateFormatter = {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime]
        return f
    }()

    static func parse(_ raw: String) -> Date? {
        let s = raw.trimmingCharacters(in: .whitespaces)
        guard !s.isEmpty, !s.hasPrefix("0001-01-01") else { return nil }
        return fractional.date(from: s) ?? whole.date(from: s)
    }
}

/// What a scope of the outline reads: one direction ("" the main conversation) or every direction (nil).
nonisolated struct OutlineScope: Hashable, Sendable {
    var direction: String?

    static let everyDirection = OutlineScope(direction: nil)

    /// The query of a read, without the direction (`directionItems`).
    func query(view: OutlineView, timeZone: String) -> [String: String] {
        var q = ["view": view.rawValue, "group_by": "direction"]
        if !timeZone.isEmpty { q["tz"] = timeZone }
        return q
    }

    /// The direction of a read as its own query item, which keeps an empty value: `direction_id=` is the main
    /// conversation's outline, and no `direction_id` at all reads every direction. (A plain query drops empty values.)
    var directionItems: [URLQueryItem] {
        direction.map { [URLQueryItem(name: "direction_id", value: $0)] } ?? []
    }
}

nonisolated enum OutlineRules {
    /// Every item under `nodes`, in the order the tree draws them.
    static func leaves(_ nodes: [OutlineNode]) -> [OutlineNode] {
        nodes.flatMap { $0.kind.isLeaf ? [$0] : leaves($0.children) }
    }

    static func leaves(_ answer: OutlineAnswer?) -> [OutlineNode] {
        (answer?.sections ?? []).flatMap { leaves($0.nodes) }
    }

    /// The most recently changed item that is blocked, else the most recent one still moving: the slim bar's one line.
    static func headline(_ answer: OutlineAnswer?) -> OutlineNode? {
        let open = leaves(answer).filter { !$0.cleared }
        func latest(_ statuses: Set<OutlineStatus>) -> OutlineNode? {
            open.filter { statuses.contains($0.status) }.max { ($0.updatedAt ?? .distantPast) < ($1.updatedAt ?? .distantPast) }
        }
        return latest([.blocked]) ?? latest([.inProgress, .interrupted])
    }

    /// Overview's summary: blocked items first, then unread conclusions, each newest first; at most `limit`.
    static func overviewItems(_ answer: OutlineAnswer?, limit: Int = 5) -> [OutlineNode] {
        let open = leaves(answer).filter { !$0.cleared }
        let newest: (OutlineNode, OutlineNode) -> Bool = { ($0.updatedAt ?? .distantPast) > ($1.updatedAt ?? .distantPast) }
        let blocked = open.filter { $0.status == .blocked }.sorted(by: newest)
        let unread = open.filter { $0.status == .concluded && !$0.read }.sorted(by: newest)
        return Array((blocked + unread).prefix(max(0, limit)))
    }

    /// Every message anchor the answer's items came from, for the "In Question Outline" marks.
    static func anchors(_ answer: OutlineAnswer?) -> Set<String> {
        Set(leaves(answer).map(\.sourceMessageAnchor).filter { !$0.isEmpty })
    }

    /// The groups and subgroups of `section` an item or a group can go under: all of them but `excluding` and what is
    /// inside it.
    static func groups(in section: OutlineSection, excluding: String? = nil) -> [OutlineNode] {
        func walk(_ nodes: [OutlineNode]) -> [OutlineNode] {
            nodes.flatMap { n -> [OutlineNode] in
                guard !n.kind.isLeaf, n.id != excluding else { return [] }
                return [n] + walk(n.children)
            }
        }
        return walk(section.nodes)
    }

    /// The section `id` is drawn in.
    static func section(of id: String, in answer: OutlineAnswer?) -> OutlineSection? {
        func holds(_ nodes: [OutlineNode]) -> Bool { nodes.contains { $0.id == id || holds($0.children) } }
        return answer?.sections.first { holds($0.nodes) }
    }

    /// The node `id`, anywhere in the answer.
    static func node(_ id: String, in answer: OutlineAnswer?) -> OutlineNode? {
        func find(_ nodes: [OutlineNode]) -> OutlineNode? {
            for n in nodes {
                if n.id == id { return n }
                if let hit = find(n.children) { return hit }
            }
            return nil
        }
        return answer?.sections.lazy.compactMap { find($0.nodes) }.first
    }

    /// Merging group `source` into `target`: each of its direct children moves under `target`, then `source`, empty, is
    /// cleared (the web's merge does the same). Nil when `target` is not another group of the same direction.
    static func mergeMoves(source: String, target: String, in answer: OutlineAnswer?) -> [String]? {
        guard source != target, let section = section(of: source, in: answer),
              groups(in: section, excluding: source).contains(where: { $0.id == target }),
              let group = node(source, in: answer), !group.kind.isLeaf else { return nil }
        return group.children.map(\.id)
    }

    /// The answer with one node changed where it is (an acknowledged row, a renamed one) while a refresh is on its way.
    static func replacing(_ node: OutlineNode, in answer: OutlineAnswer) -> OutlineAnswer {
        func swap(_ nodes: [OutlineNode]) -> [OutlineNode] {
            nodes.map { n in
                if n.id == node.id {
                    var updated = node
                    if updated.children.isEmpty { updated.children = n.children }
                    return updated
                }
                var copy = n
                copy.children = swap(n.children)
                return copy
            }
        }
        var out = answer
        out.sections = answer.sections.map { OutlineSection(key: $0.key, label: $0.label, nodes: swap($0.nodes)) }
        return out
    }

    /// The answer without node `id` (cleared from a tab that no longer shows it).
    static func removing(_ id: String, from answer: OutlineAnswer) -> OutlineAnswer {
        func drop(_ nodes: [OutlineNode]) -> [OutlineNode] {
            nodes.filter { $0.id != id }.map { n in
                var copy = n
                copy.children = drop(n.children)
                return copy
            }
        }
        var out = answer
        out.sections = answer.sections.map { OutlineSection(key: $0.key, label: $0.label, nodes: drop($0.nodes)) }
        return out
    }

    /// The default title of a message added to the outline: its first sentence, without Markdown's line marks, short
    /// enough for one row.
    static func draftTitle(_ text: String, limit: Int = 80) -> String {
        let line = text.split(whereSeparator: \.isNewline)
            .map { $0.drop { "#>*-+ \t".contains($0) }.trimmingCharacters(in: .whitespaces) }
            .first { !$0.isEmpty } ?? ""
        var sentence = line
        if let end = line.firstIndex(where: { "。！？!?".contains($0) }) { // i18n-ignore: sentence ends in CJK text
            sentence = String(line[...end])
        } else if let range = line.range(of: ". ") {
            sentence = String(line[..<range.lowerBound]) + "."
        }
        guard sentence.count > limit else { return sentence }
        return String(sentence.prefix(limit - 1)) + "…"
    }
}
