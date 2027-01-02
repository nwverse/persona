import Foundation
import Observation
import PersonaWire
import TasksKernel

/// Strict identity fence for a direction's lightweight OKR read.
/// Any account, Hub/manager or direction change clears cached state and invalidates in-flight replies.
public struct DirectionOKRScope: Equatable, Hashable, Sendable {
    public let accountID: String
    public let manager: TaskManagerID
    public let directionID: ConversationID

    public init(accountID: String, manager: TaskManagerID, directionID: ConversationID) {
        self.accountID = accountID
        self.manager = manager
        self.directionID = directionID
    }
}

/// A KR's notes or one metric's points after the first embedded page and optional continuation pages.
public struct DirectionOKRPageState<Item: Identifiable & Sendable>: Sendable where Item.ID == String {
    public var items: [Item]
    public var cursor: String?
    public var isLoading: Bool
    public var isExhausted: Bool

    public init(items: [Item] = [], cursor: String? = nil, isLoading: Bool = false) {
        self.items = items
        self.cursor = cursor
        self.isLoading = isLoading
        self.isExhausted = cursor == nil
    }

    public var hasMore: Bool { !isExhausted }
}

/// A linked task resolved on demand through `CoreTasksClient.detail`.
/// The title and phase come from the live task record; the app formats the phase label.
public struct DirectionOKRLinkedTask: Identifiable, Sendable {
    public let id: String
    public let title: String
    public let phase: CoreTaskPhase

    public init(id: String, title: String, phase: CoreTaskPhase) {
        self.id = id
        self.title = title
        self.phase = phase
    }
}

/// Precomputed metric presentation derived once whenever a points page changes (P4: body only arranges views).
public struct DirectionOKRMetricPresentation: Sendable {
    public let latest: DirectionOKRMetricPoint?
    public let chartValues: [Double]
    /// Padded y-axis bounds for `chartValues`, so the chart performs no filtering or min/max scans in body.
    public let lowerBound: Double
    public let upperBound: Double

    public init(
        latest: DirectionOKRMetricPoint?,
        chartValues: [Double],
        lowerBound: Double,
        upperBound: Double
    ) {
        self.latest = latest
        self.chartValues = chartValues
        self.lowerBound = lowerBound
        self.upperBound = upperBound
    }

    public init(latest: DirectionOKRMetricPoint?, chartValues: [Double]) {
        let domain = DirectionOKRModel.chartDomain(for: chartValues)
        self.init(
            latest: latest,
            chartValues: chartValues,
            lowerBound: domain.lower,
            upperBound: domain.upper
        )
    }
}

/// Read-only state for one direction's OKR and independent metrics.
///
/// P3 compliance: the stored property initializers and `init()` are trivial and perform no work.
@MainActor
@Observable
public final class DirectionOKRStore {
    public private(set) var scope: DirectionOKRScope?
    public private(set) var snapshot: DirectionOKRSnapshot?
    public private(set) var isLoading = false
    public private(set) var loadError: (any Error)?
    public private(set) var isUnavailable = false
    public private(set) var notesByKR: [String: DirectionOKRPageState<DirectionOKRNote>] = [:]
    public private(set) var pointsByMetric: [String: DirectionOKRPageState<DirectionOKRMetricPoint>] = [:]
    public private(set) var linkedTasks: [String: DirectionOKRLinkedTask] = [:]
    public private(set) var metricPresentations: [String: DirectionOKRMetricPresentation] = [:]
    public private(set) var legacyDismissed = false

    @ObservationIgnored private var client: TaskWorkspaceClient?
    @ObservationIgnored private var taskClient: CoreTasksClient?
    /// Monotonic snapshot generation. Every snapshot load, scope reset and unavailable transition advances it;
    /// page replies and on-demand task details are bound to the generation they started under and are dropped when a
    /// refresh supersedes them. Observed so expanded rows can re-run their on-demand fetch after a refresh.
    public private(set) var snapshotGeneration = 0
    /// Globally monotonic pagination token. It is never reset, including on refresh, and stays unique across keys.
    @ObservationIgnored private var pageGeneration = 0
    @ObservationIgnored private var notesTokens: [String: Int] = [:]
    @ObservationIgnored private var pointsTokens: [String: Int] = [:]
    /// Task detail tokens bound to the request generation.
    @ObservationIgnored private var taskTokens: [String: Int] = [:]
    /// Generation in which each task ID was last requested. The map is keyed by generation, so a request that started
    /// during a refresh never blocks the same ID from being fetched again in the post-refresh generation.
    @ObservationIgnored private var requestedTaskGenerations: [String: Int] = [:]

    public init() {}

    /// Binds the store to a new scope/clients. A changed scope synchronously clears all content and fences late replies.
    @discardableResult
    public func setScope(
        _ nextScope: DirectionOKRScope?,
        client nextClient: TaskWorkspaceClient?,
        taskClient nextTaskClient: CoreTasksClient? = nil
    ) -> Bool {
        guard nextScope != scope else {
            if let nextClient {
                client = nextClient
            }
            if let nextTaskClient {
                taskClient = nextTaskClient
            }
            return false
        }
        reset()
        scope = nextScope
        client = nextClient
        taskClient = nextTaskClient
        return true
    }

    /// Loads the complete snapshot, including the first embedded notes and points pages.
    public func load() async {
        guard let currentScope = scope, let currentClient = client else { return }
        snapshotGeneration &+= 1
        let requestGeneration = snapshotGeneration
        isLoading = true
        loadError = nil
        // Linked task details are bound to the snapshot generation and are re-fetched on demand after a refresh.
        clearLinkedTasks()

        do {
            let fetched = try await currentClient.directionOKR(directionID: currentScope.directionID)
            guard requestGeneration == snapshotGeneration, scope == currentScope else { return }
            apply(fetched)
            isLoading = false
            loadError = nil
        } catch {
            guard requestGeneration == snapshotGeneration, scope == currentScope else { return }
            if Task.isCancelled || error is CancellationError { return }
            if isDirectionOKRUnavailable(error) {
                markUnavailable()
                return
            }
            isLoading = false
            loadError = error
            // A refresh can overlap an in-flight page load. The stale page reply is fenced by the generation above,
            // so release every per-key loading bit here or that key's "load more" stays disabled forever.
            clearPageLoading()
        }
    }

    /// Manual refresh. The embedded first pages replace continuation state.
    public func refresh() async {
        await load()
    }

    public func retry() async {
        await load()
    }

    public func dismissLegacyNotice() {
        legacyDismissed = true
    }

    /// Loads and merges the next notes page for one KR.
    public func loadMoreNotes(krID: String) async {
        guard let currentScope = scope, let currentClient = client else { return }
        // A refresh replaces the embedded pages and their cursors; never bind a continuation to the old snapshot.
        guard !isLoading else { return }
        guard let state = notesByKR[krID], !state.isLoading, !state.isExhausted else { return }

        let boundSnapshotGeneration = snapshotGeneration
        pageGeneration &+= 1
        let token = pageGeneration
        notesTokens[krID] = token
        notesByKR[krID]?.isLoading = true

        do {
            let page = try await currentClient.directionOKRNotes(
                directionID: currentScope.directionID,
                request: DirectionOKRPageRequest(krID: krID, cursor: state.cursor)
            )
            guard notesTokens[krID] == token,
                  snapshotGeneration == boundSnapshotGeneration,
                  scope == currentScope else { return }
            let merged = DirectionOKRModel.mergeByID(existing: state.items, incoming: page.items)
            let sorted = DirectionOKRModel.sortedNotes(merged)
            notesByKR[krID] = DirectionOKRPageState(
                items: sorted,
                cursor: page.nextCursor,
                isLoading: false
            )
        } catch {
            guard notesTokens[krID] == token,
                  snapshotGeneration == boundSnapshotGeneration,
                  scope == currentScope else { return }
            if Task.isCancelled || error is CancellationError { return }
            if isDirectionOKRUnavailable(error) {
                markUnavailable()
                return
            }
            notesByKR[krID]?.isLoading = false
        }
    }

    /// Loads and merges the next metric readings page.
    public func loadMorePoints(metricID: String) async {
        guard let currentScope = scope, let currentClient = client else { return }
        // A refresh replaces the embedded pages and their cursors; never bind a continuation to the old snapshot.
        guard !isLoading else { return }
        guard let state = pointsByMetric[metricID], !state.isLoading, !state.isExhausted else { return }

        let boundSnapshotGeneration = snapshotGeneration
        pageGeneration &+= 1
        let token = pageGeneration
        pointsTokens[metricID] = token
        pointsByMetric[metricID]?.isLoading = true

        do {
            let page = try await currentClient.directionOKRPoints(
                directionID: currentScope.directionID,
                request: DirectionOKRPageRequest(metricID: metricID, cursor: state.cursor)
            )
            guard pointsTokens[metricID] == token,
                  snapshotGeneration == boundSnapshotGeneration,
                  scope == currentScope else { return }
            let merged = DirectionOKRModel.mergeByID(existing: state.items, incoming: page.items)
            let ordered = DirectionOKRModel.orderedPoints(merged)
            pointsByMetric[metricID] = DirectionOKRPageState(
                items: ordered,
                cursor: page.nextCursor,
                isLoading: false
            )
            metricPresentations[metricID] = DirectionOKRMetricPresentation(
                latest: ordered.first,
                chartValues: ordered.reversed().map(\.value)
            )
        } catch {
            guard pointsTokens[metricID] == token,
                  snapshotGeneration == boundSnapshotGeneration,
                  scope == currentScope else { return }
            if Task.isCancelled || error is CancellationError { return }
            if isDirectionOKRUnavailable(error) {
                markUnavailable()
                return
            }
            pointsByMetric[metricID]?.isLoading = false
        }
    }

    /// On-demand read-only detail for a linked task missing from the current workspace mapping.
    /// At most one request per ID per snapshot generation; failures and late replies stay inert.
    public func loadLinkedTask(id rawID: String) async {
        guard let currentScope = scope, let currentTaskClient = taskClient else { return }
        let id = rawID.trimmingCharacters(in: .whitespacesAndNewlines)
        let generation = snapshotGeneration
        guard !id.isEmpty, requestedTaskGenerations[id] != generation else { return }
        requestedTaskGenerations[id] = generation

        let boundGeneration = generation
        pageGeneration &+= 1
        let token = pageGeneration
        taskTokens[id] = token

        let address = TaskAddress(manager: currentScope.manager, id: TaskID(rawValue: id))
        do {
            let detail = try await currentTaskClient.detail(address)
            guard taskTokens[id] == token,
                  snapshotGeneration == boundGeneration,
                  scope == currentScope else { return }
            let summary = detail.task.summary
            linkedTasks[id] = DirectionOKRLinkedTask(
                id: summary.id.rawValue,
                title: summary.title.rawValue,
                phase: summary.phase
            )
        } catch {
            // Keep the short-ID placeholder. The generation-keyed dedupe prevents a broken task from firing a
            // request on every row render; the next refresh/scope change starts a fresh generation and allows a retry.
            guard taskTokens[id] == token,
                  snapshotGeneration == boundGeneration,
                  scope == currentScope else { return }
            if Task.isCancelled || error is CancellationError {
                // Collapsing the KR cancels the row's .task: release the marker so re-expansion retries.
                requestedTaskGenerations[id] = nil
                taskTokens[id] = nil
            }
        }
    }

    /// Releases every per-page loading bit without touching the loaded items or cursors.
    private func clearPageLoading() {
        for krID in notesByKR.keys {
            notesByKR[krID]?.isLoading = false
        }
        for metricID in pointsByMetric.keys {
            pointsByMetric[metricID]?.isLoading = false
        }
    }

    /// Synchronously clears content and fences every in-flight request.
    public func reset() {
        snapshotGeneration &+= 1
        notesTokens.removeAll()
        pointsTokens.removeAll()
        clearLinkedTasks()
        snapshot = nil
        isLoading = false
        loadError = nil
        isUnavailable = false
        notesByKR = [:]
        pointsByMetric = [:]
        metricPresentations = [:]
        legacyDismissed = false
    }

    /// Drops on-demand task details and every token/dedupe bit bound to the current generation.
    private func clearLinkedTasks() {
        linkedTasks = [:]
        taskTokens.removeAll()
        requestedTaskGenerations.removeAll()
    }

    private func apply(_ fetched: DirectionOKRSnapshot) {
        // Advance the generation after the fresh pages land: continuation requests started under the previous
        // generation (including one that slipped past the loading guard) can never overwrite the new embedded pages.
        snapshotGeneration &+= 1
        snapshot = fetched
        isUnavailable = false
        loadError = nil

        var nextNotes: [String: DirectionOKRPageState<DirectionOKRNote>] = [:]
        for kr in fetched.okr?.keyResults ?? [] {
            let page = fetched.notes[kr.id]
            let items = DirectionOKRModel.sortedNotes(page?.items ?? [])
            nextNotes[kr.id] = DirectionOKRPageState(items: items, cursor: page?.nextCursor)
        }
        notesByKR = nextNotes

        var nextPoints: [String: DirectionOKRPageState<DirectionOKRMetricPoint>] = [:]
        var nextPresentations: [String: DirectionOKRMetricPresentation] = [:]
        for metric in fetched.metrics?.metrics ?? [] {
            let page = fetched.points[metric.id]
            let items = DirectionOKRModel.orderedPoints(page?.items ?? [])
            nextPoints[metric.id] = DirectionOKRPageState(items: items, cursor: page?.nextCursor)
            nextPresentations[metric.id] = DirectionOKRMetricPresentation(
                latest: items.first,
                chartValues: items.reversed().map(\.value)
            )
        }
        pointsByMetric = nextPoints
        metricPresentations = nextPresentations
    }

    private func markUnavailable() {
        snapshotGeneration &+= 1
        notesTokens.removeAll()
        pointsTokens.removeAll()
        clearLinkedTasks()
        snapshot = nil
        isLoading = false
        loadError = nil
        isUnavailable = true
        notesByKR = [:]
        pointsByMetric = [:]
        metricPresentations = [:]
        legacyDismissed = false
    }
}

/// Identity fence for the all-directions overview. Manager and account changes reset the list.
public struct DirectionOKROverviewScope: Equatable, Hashable, Sendable {
    public let accountID: String
    public let manager: TaskManagerID

    public init(accountID: String, manager: TaskManagerID) {
        self.accountID = accountID
        self.manager = manager
    }
}

/// Read-only state for the cross-direction OKR overview shown when no direction is selected.
@MainActor
@Observable
public final class DirectionOKROverviewStore {
    public private(set) var scope: DirectionOKROverviewScope?
    public private(set) var items: [DirectionOKROverviewItem]?
    public private(set) var isLoading = false
    public private(set) var loadError: (any Error)?
    public private(set) var isUnavailable = false

    @ObservationIgnored private var client: TaskWorkspaceClient?
    @ObservationIgnored private var generation = 0

    public init() {}

    @discardableResult
    public func setScope(_ nextScope: DirectionOKROverviewScope?, client nextClient: TaskWorkspaceClient?) -> Bool {
        guard nextScope != scope else {
            if let nextClient { client = nextClient }
            return false
        }
        reset()
        scope = nextScope
        client = nextClient
        return true
    }

    public func load() async {
        guard let currentScope = scope, let currentClient = client else { return }
        generation &+= 1
        let requestGeneration = generation
        isLoading = true
        loadError = nil

        do {
            let fetched = try await currentClient.directionOKROverview()
            guard requestGeneration == generation, scope == currentScope else { return }
            items = fetched
            isLoading = false
            isUnavailable = false
        } catch {
            guard requestGeneration == generation, scope == currentScope else { return }
            if Task.isCancelled || error is CancellationError { return }
            if isDirectionOKRUnavailable(error) {
                markUnavailable()
                return
            }
            isLoading = false
            loadError = error
        }
    }

    public func retry() async {
        await load()
    }

    public func reset() {
        generation &+= 1
        items = nil
        isLoading = false
        loadError = nil
        isUnavailable = false
    }

    private func markUnavailable() {
        generation &+= 1
        items = nil
        isLoading = false
        loadError = nil
        isUnavailable = true
    }
}
