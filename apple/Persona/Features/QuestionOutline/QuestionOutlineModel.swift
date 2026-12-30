import Foundation
import Observation

/// What the outline knows across the pages that draw it (#45454): which messages are in each direction's outline (the
/// "In Question Outline" marks), a revision any change bumps so every open outline reads again, and the requests a
/// message makes of the bar above its chat (open at it, add it). Nothing here reads the hub.
@Observable @MainActor final class QuestionOutlineMarks {
    static let shared = QuestionOutlineMarks()

    /// A message's way into the bar above its chat.
    struct Request: Equatable {
        enum Kind: Equatable {
            /// Open the outline at the row that came from `anchor`.
            case open
            /// Add the message: its text drafts the title.
            case add(text: String)
        }

        var conversation: String
        var anchor: String
        var kind: Kind
        let id = UUID()
    }

    private(set) var anchors: [String: Set<String>] = [:]
    private(set) var revision = 0
    var request: Request?

    func contains(_ anchor: String, direction: String) -> Bool {
        !anchor.isEmpty && anchors[direction]?.contains(anchor) == true
    }

    /// A direction's anchors as its last read of every open row found them.
    func record(_ set: Set<String>, direction: String) {
        if anchors[direction] != set { anchors[direction] = set }
    }

    func added(_ anchor: String, direction: String) {
        guard !anchor.isEmpty else { return }
        anchors[direction, default: []].insert(anchor)
    }

    func changed() { revision &+= 1 }
}

/// One outline as a page shows it (MVVM; tested with `FakeHub`): the bar above a chat, its sheet, Overview's summary.
/// Holds the read of every open row (`summary`, for the bar's count and line and Overview) and the read of the tab on
/// screen (`list`). Every change shows at once, is sent, and is read again; a failure puts the row back and says so.
@Observable @MainActor final class QuestionOutlineModel {
    struct Deps {
        var api: () -> APIClient?
        var toast: (Toast) -> Void
        var marks: QuestionOutlineMarks

        @MainActor static var live: Deps {
            let app = AppModel.shared
            return Deps(api: { app.api?.currentAssistantSettings() }, toast: { app.toast = $0 }, marks: .shared)
        }
    }

    /// A row cleared just now: Undo restores it for `QuestionOutlineModel.undoWindow`.
    struct Undo: Equatable {
        var node: OutlineNode
        let id = UUID()
    }

    static let undoWindow: Duration = .seconds(5)

    /// The scope the page was opened on: a direction ("" the main conversation) or every direction (Overview).
    private(set) var base = OutlineScope.everyDirection
    /// The main conversation's "All" switch: every direction's outline instead of its own.
    var showsAll = false
    var filter: OutlineView = .all
    private(set) var summary: OutlineAnswer?
    private(set) var list: OutlineAnswer?
    private(set) var loading = false
    private(set) var failed: String?
    private(set) var undo: Undo?
    /// Groups the owner folded in the sheet, by id; kept while the page is.
    var folded: Set<String> = []

    @ObservationIgnored private var deps: Deps?
    @ObservationIgnored private var reads = 0
    /// The shared revision this outline last read at (`follow`); its own changes read at once and skip the echo.
    @ObservationIgnored private var seen: Int?
    @ObservationIgnored private var undoExpiry: Task<Void, Never>?

    /// Trivial: pages hold it in `@State` (docs/apple/performance.md, P3); `bind` sets it up in `.task`.
    init() {}

    init(deps: Deps) { self.deps = deps }

    private var resolvedDeps: Deps {
        if let deps { return deps }
        let live = Deps.live
        deps = live
        return live
    }

    var scope: OutlineScope { showsAll ? .everyDirection : base }
    /// Whether the sheet offers This Chat / All: only the main conversation's outline does, as on the web.
    var offersAll: Bool { base.direction == "" }
    var counts: OutlineCounts { list?.counts ?? summary?.counts ?? .init() }
    var unread: Int { summary?.counts.unread ?? 0 }
    var headline: OutlineNode? { OutlineRules.headline(summary) }
    var overviewItems: [OutlineNode] { OutlineRules.overviewItems(summary) }
    var isEmpty: Bool { (summary?.counts.all ?? 0) == 0 }

    /// The groups a row of `direction` can go under (the add form's choice, Move, Merge).
    func groups(direction: String, excluding: String? = nil) -> [OutlineNode] {
        let sections = (list ?? summary)?.sections ?? []
        guard let section = sections.first(where: { $0.key == direction }) ?? (sections.count == 1 ? sections.first : nil) else { return [] }
        return OutlineRules.groups(in: section, excluding: excluding)
    }

    func mergeTargets(for group: OutlineNode) -> [OutlineNode] {
        groups(direction: group.directionID, excluding: group.id)
    }

    /// Points the model at `scope`; a new scope starts empty.
    func bind(_ scope: OutlineScope) {
        guard scope != base else { return }
        base = scope
        showsAll = false
        summary = nil
        list = nil
        failed = nil
        folded = []
        seen = nil
    }

    /// Reads again when another page changed the outline since this one read it (the first call always reads).
    func follow(_ revision: Int, includingList: Bool = false) async {
        guard seen != revision else { return }
        seen = revision
        await refresh(includingList: includingList)
    }

    /// Reads every open row (and the tab on screen when `includingList`).
    func refresh(includingList: Bool = false) async {
        guard let api = resolvedDeps.api() else { return }
        reads += 1
        let read = reads
        let scope = scope
        let filter = filter
        if summary == nil { loading = true }
        defer { if read == reads { loading = false } }
        do {
            let answer = try await api.outline(scope, view: .all)
            let shown: OutlineAnswer? = includingList && filter != .all ? try await api.outline(scope, view: filter) : nil
            guard read == reads else { return }
            summary = answer
            list = includingList ? (shown ?? answer) : list
            failed = nil
            if let direction = scope.direction { resolvedDeps.marks.record(OutlineRules.anchors(answer), direction: direction) }
        } catch {
            guard read == reads, !error.isCancellation else { return }
            failed = error.shown ?? String(localized: "Can't reach the hub")
        }
    }

    func choose(_ view: OutlineView) async {
        guard view != filter else { return }
        filter = view
        await refresh(includingList: true)
    }

    func setShowsAll(_ on: Bool) async {
        guard offersAll, on != showsAll else { return }
        showsAll = on
        list = nil
        await refresh(includingList: true)
    }

    // MARK: Changes

    /// ✓ and the swipe to the right: read ⇄ unread.
    func toggleRead(_ node: OutlineNode) async {
        guard node.kind.isLeaf, let api = resolvedDeps.api() else { return }
        var flipped = node
        flipped.read.toggle()
        show(flipped)
        do {
            let answer = try await api.ackOutlineNode(node.id, read: flipped.read)
            show(answer)
            await changed()
        } catch {
            show(node)
            fail(error)
        }
    }

    /// The swipe to the left: off the outline now, with Undo for five seconds.
    func clear(_ node: OutlineNode) async {
        guard let api = resolvedDeps.api() else { return }
        let before = (summary, list)
        if let summary { self.summary = OutlineRules.removing(node.id, from: summary) }
        if let list, filter != .cleared { self.list = OutlineRules.removing(node.id, from: list) }
        do {
            try await api.clearOutlineNode(node.id, cleared: true)
            offerUndo(node)
            await changed()
        } catch {
            (summary, list) = before
            fail(error)
        }
    }

    func restore(_ node: OutlineNode) async {
        guard let api = resolvedDeps.api() else { return }
        if undo?.node.id == node.id { dismissUndo() }
        do {
            try await api.clearOutlineNode(node.id, cleared: false)
            await changed()
        } catch {
            fail(error)
        }
    }

    func dismissUndo() {
        undoExpiry?.cancel()
        undoExpiry = nil
        undo = nil
    }

    func rename(_ node: OutlineNode, to title: String) async {
        let title = title.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !title.isEmpty, title != node.title, let api = resolvedDeps.api() else { return }
        var renamed = node
        renamed.title = title
        show(renamed)
        do {
            show(try await api.editOutlineNode(node.id, OutlineNodeEditBody(title: title)))
            await changed()
        } catch {
            show(node)
            fail(error)
        }
    }

    /// Moves a row or a group under `group` (nil: the direction's top level).
    func move(_ node: OutlineNode, under group: String?) async {
        guard group != node.id, let api = resolvedDeps.api() else { return }
        let body = group.map { OutlineNodeEditBody(parentID: $0) } ?? OutlineNodeEditBody(moveToRoot: true)
        do {
            _ = try await api.editOutlineNode(node.id, body)
            await changed()
        } catch {
            fail(error)
        }
    }

    /// Moves every child of `source` under `target`, then clears the empty `source`.
    func merge(_ source: OutlineNode, into target: OutlineNode) async {
        guard let api = resolvedDeps.api(), let children = OutlineRules.mergeMoves(source: source.id, target: target.id, in: list ?? summary) else { return }
        do {
            for child in children { _ = try await api.editOutlineNode(child, OutlineNodeEditBody(parentID: target.id)) }
            try await api.clearOutlineNode(source.id, cleared: true)
        } catch {
            fail(error)
        }
        await changed()
    }

    /// "Add to Question Outline" and the sheet's +: true once the manager stored it.
    func add(_ body: OutlineNodeAddBody) async -> Bool {
        guard let api = resolvedDeps.api() else { return false }
        do {
            _ = try await api.addOutlineNode(body)
            if let anchor = body.sourceMessageAnchor { resolvedDeps.marks.added(anchor, direction: body.directionID) }
            resolvedDeps.toast(Toast(String(localized: "Added to the question outline [Question Outline]"), style: .success))
            await changed()
            return true
        } catch {
            fail(error)
            return false
        }
    }

    /// ⋯ › Clear Read Items, for the scope on screen.
    func clearRead() async {
        guard let api = resolvedDeps.api() else { return }
        do {
            try await api.clearReadOutline(OutlineClearReadBody(directionID: scope.direction))
            await changed()
        } catch {
            fail(error)
        }
    }

    // MARK: Summary rules (prompt-config)

    /// The rules' scope for this outline: its direction's own, or the global default ("" the main conversation, and
    /// every direction, use the global one).
    var promptScope: String {
        guard let direction = scope.direction, !direction.isEmpty else { return OutlinePromptConfig.globalScope }
        return direction
    }

    func loadPrompt() async throws -> OutlinePromptConfig {
        guard let api = resolvedDeps.api() else { throw APIError(status: 0, message: String(localized: "Not connected to the hub yet")) }
        return try await api.outlinePromptConfig(scope: promptScope)
    }

    func savePrompt(_ instructions: String, requireExplicitSubject: Bool) async throws -> OutlinePromptConfig {
        guard let api = resolvedDeps.api() else { throw APIError(status: 0, message: String(localized: "Not connected to the hub yet")) }
        return try await api.setOutlinePromptConfig(OutlinePromptConfigBody(
            scope: promptScope, customInstructions: instructions, requireExplicitSubject: requireExplicitSubject))
    }

    func resetPrompt() async throws -> OutlinePromptConfig {
        guard let api = resolvedDeps.api() else { throw APIError(status: 0, message: String(localized: "Not connected to the hub yet")) }
        return try await api.resetOutlinePromptConfig(scope: promptScope)
    }

    // MARK: Private

    /// One node changed where it is drawn, before the read that confirms it.
    private func show(_ node: OutlineNode) {
        if let summary { self.summary = OutlineRules.replacing(node, in: summary) }
        if let list { self.list = OutlineRules.replacing(node, in: list) }
    }

    /// Every outline on screen reads again (this one at once).
    private func changed() async {
        resolvedDeps.marks.changed()
        seen = resolvedDeps.marks.revision
        await refresh(includingList: list != nil)
    }

    private func offerUndo(_ node: OutlineNode) {
        undoExpiry?.cancel()
        let shown = Undo(node: node)
        undo = shown
        undoExpiry = Task { [weak self] in
            try? await Task.sleep(for: Self.undoWindow)
            guard !Task.isCancelled, let self, self.undo == shown else { return }
            self.undo = nil
        }
    }

    private func fail(_ error: Error) {
        guard !error.isCancellation else { return }
        let text = error.shown ?? String(localized: "Can't reach the hub")
        resolvedDeps.toast(Toast(String(localized: "Couldn't update the outline: \(text) [Question Outline]"), style: .error))
    }
}
