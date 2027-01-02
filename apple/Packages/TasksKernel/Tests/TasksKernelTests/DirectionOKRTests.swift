import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif
import PersonaWire
import TasksKernel
import TaskWorkspace
import Testing

@MainActor
struct DirectionOKRTests {
    private actor MockHub {
        struct Response: Sendable {
            let status: Int
            let json: String
            let delayNanoseconds: UInt64
        }

        private(set) var requests: [URLRequest] = []
        private var responses: [Response] = []
        private var delayNanoseconds: UInt64 = 0

        func enqueue(status: Int = 200, json: String, delayNanoseconds: UInt64 = 0) {
            responses.append(Response(status: status, json: json, delayNanoseconds: delayNanoseconds))
        }

        func setDelay(_ nanoseconds: UInt64) {
            delayNanoseconds = nanoseconds
        }

        func requestCount() -> Int { requests.count }

        func handle(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
            requests.append(request)
            let response = responses.removeFirst()
            let wait = response.delayNanoseconds > 0 ? response.delayNanoseconds : delayNanoseconds
            if wait > 0 {
                try await Task.sleep(nanoseconds: wait)
            }
            let url = request.url ?? URL(string: "https://hub.example")!
            let http = HTTPURLResponse(
                url: url,
                statusCode: response.status,
                httpVersion: nil,
                headerFields: nil
            )!
            return (Data(response.json.utf8), http)
        }

        nonisolated func makeTransport() -> TaskTransport {
            TaskTransport(baseURL: URL(string: "https://hub.example")!) { request in
                try await self.handle(request)
            }
        }
    }

    private let manager = TaskManagerID("assistant")
    private let direction = ConversationID("dir-refactor")

    private func scope(_ directionID: ConversationID? = nil, account: String = "account-1",
                      manager: TaskManagerID? = nil) -> DirectionOKRScope {
        DirectionOKRScope(
            accountID: account,
            manager: manager ?? self.manager,
            directionID: directionID ?? direction
        )
    }

    @Test func snapshotUsesNewEndpointAndDecodesZeroAndNullableFields() async throws {
        let hub = MockHub()
        await hub.enqueue(json: Self.snapshotJSON)
        let client = TaskWorkspaceClient(transport: hub.makeTransport(), manager: manager)

        let snapshot = try await client.directionOKR(directionID: direction)

        #expect(snapshot.directionID == "dir-refactor")
        #expect(snapshot.okr?.enabled == true)
        #expect(snapshot.okr?.keyResults.map(\.id) == ["kr-tests"])
        #expect(snapshot.okr?.keyResults.first?.criteria == ["Tests pass", "Docs updated"])
        #expect(snapshot.okr?.keyResults.first?.linkedTaskIDs == ["todo_demo_working", "missing-task"])
        #expect(snapshot.okr?.guardrails == ["Keep the public API stable"])
        #expect(snapshot.okr?.outOfScope == ["Rewrite the UI"])
        #expect(snapshot.legacyChanged == true)

        #expect(snapshot.notes["kr-tests"]?.items.map(\.id) == ["note-1", "note-2", "note-3"])
        #expect(snapshot.notes["kr-tests"]?.nextCursor == "notes-page-2")

        #expect(snapshot.metrics?.enabled == true)
        #expect(snapshot.metrics?.metrics.first?.baseline == 120)
        #expect(snapshot.metrics?.metrics.first?.target == 80)
        #expect(snapshot.metrics?.table?.columns == ["Phase", "State"])
        #expect(snapshot.points["metric-cycle"]?.items.first?.value == 0)
        #expect(snapshot.points["metric-cycle"]?.nextCursor == "points-page-2")

        let requests = await hub.requests
        #expect(requests.count == 1)
        #expect(requests[0].url?.path == "/api/v1/modules/task-workspace/directions/dir-refactor/okr")
        #expect(requests[0].url?.query == nil)
        #expect(requests[0].value(forHTTPHeaderField: "X-Persona-Manager") == "assistant")
    }

    @Test func notesPageSendsKRCursorAndLimit() async throws {
        let hub = MockHub()
        await hub.enqueue(json: #"{"items":[{"id":"n2","direction_id":"d","kr_id":"kr-tests","text":"New note","at":"2026-12-31T10:00:00Z"}],"next_cursor":""}"#)
        let client = TaskWorkspaceClient(transport: hub.makeTransport(), manager: manager)

        let page = try await client.directionOKRNotes(
            directionID: direction,
            request: DirectionOKRPageRequest(krID: "kr-tests", cursor: "notes-page-2", limit: 50)
        )

        #expect(page.items.map(\.id) == ["n2"])
        #expect(page.nextCursor == nil)
        let request = try #require(await hub.requests.first)
        let url = request.url ?? URL(string: "https://hub.example")!
        let query = try #require(URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems)
        #expect(query == [
            URLQueryItem(name: "kr_id", value: "kr-tests"),
            URLQueryItem(name: "cursor", value: "notes-page-2"),
            URLQueryItem(name: "limit", value: "50")
        ])
    }

    @Test func pointsPageSendsMetricCursorAndPreservesZero() async throws {
        let hub = MockHub()
        await hub.enqueue(json: #"{"items":[{"id":"p-zero","direction_id":"d","metric_id":"metric-cycle","value":0}]}"#)
        let client = TaskWorkspaceClient(transport: hub.makeTransport(), manager: manager)

        let page = try await client.directionOKRPoints(
            directionID: direction,
            request: DirectionOKRPageRequest(metricID: "metric-cycle", cursor: "points-page-2")
        )

        #expect(page.items.first?.value == 0)
        let request = try #require(await hub.requests.first)
        #expect(request.url?.query?.contains("metric_id=metric-cycle") == true)
        #expect(request.url?.query?.contains("cursor=points-page-2") == true)
        #expect(request.url?.query?.contains("kr_id=") == false)
    }

    @Test func overviewUsesOverviewRouteAndDecodesCompactKRs() async throws {
        let hub = MockHub()
        await hub.enqueue(json: Self.overviewJSON)
        let client = TaskWorkspaceClient(transport: hub.makeTransport(), manager: manager)

        let items = try await client.directionOKROverview()

        #expect(items.map(\.directionID) == ["dir-refactor", "dir-japanese"])
        #expect(items.first?.directionName == "Code Refactor")
        #expect(items.first?.keyResults.map(\.id) == ["kr-tests"])
        #expect(items.first?.keyResults.first?.status == .met)
        #expect(items.first?.legacyChanged == true)
        let request = try #require(await hub.requests.first)
        #expect(request.url?.path == "/api/v1/modules/task-workspace/okr/overview")
    }

    @Test func unavailableClassificationCoversMissingDisabledAndStorageFailures() {
        for status in [404, 501, 503] {
            #expect(isDirectionOKRUnavailable(TaskRequestError.http(status: status, code: nil, message: nil)))
        }
        #expect(isDirectionOKRUnavailable(TaskRequestError.http(status: 400, code: "storage_unavailable", message: nil)))
        #expect(isDirectionOKRUnavailable(TaskRequestError.http(status: 404, code: "direction_not_found", message: nil)))
        #expect(isDirectionOKRUnavailable(TaskRequestError.http(status: 503, code: "unavailable", message: nil)))
        #expect(!isDirectionOKRUnavailable(TaskRequestError.http(status: 500, code: "internal", message: nil)))
        #expect(!isDirectionOKRUnavailable(TaskRequestError.invalidResponse))
    }

    @Test func storeLoadsAndMergesNotesAndPointsWithoutDuplicates() async throws {
        let hub = MockHub()
        await hub.enqueue(json: Self.snapshotJSON)
        await hub.enqueue(json: #"{"items":[{"id":"note-4","direction_id":"d","kr_id":"kr-tests","text":"Fourth","at":"2026-12-31T11:00:00Z"},{"id":"note-1","direction_id":"d","kr_id":"kr-tests","text":"Old duplicate","at":"2026-12-31T09:00:00Z"}],"next_cursor":null}"#)
        await hub.enqueue(json: #"{"items":[{"id":"point-4","direction_id":"d","metric_id":"metric-cycle","value":3,"at":"2026-12-31T11:00:00Z"}],"next_cursor":null}"#)
        let client = TaskWorkspaceClient(transport: hub.makeTransport(), manager: manager)
        let store = DirectionOKRStore()
        store.setScope(scope(), client: client)

        await store.load()
        #expect(store.snapshot?.directionID == "dir-refactor")
        #expect(store.notesByKR["kr-tests"]?.items.map(\.id) == ["note-1", "note-2", "note-3"])
        #expect(store.notesByKR["kr-tests"]?.hasMore == true)
        #expect(store.pointsByMetric["metric-cycle"]?.items.first?.value == 0)

        await store.loadMoreNotes(krID: "kr-tests")
        #expect(store.notesByKR["kr-tests"]?.items.map(\.id) == ["note-4", "note-1", "note-2", "note-3"])
        #expect(store.notesByKR["kr-tests"]?.isExhausted == true)

        await store.loadMorePoints(metricID: "metric-cycle")
        #expect(store.pointsByMetric["metric-cycle"]?.items.map(\.id) == ["point-4", "point-1", "point-2", "point-3"])
        #expect(store.pointsByMetric["metric-cycle"]?.isExhausted == true)

        let requests = await hub.requests
        #expect(requests.map { $0.url?.path } == [
            "/api/v1/modules/task-workspace/directions/dir-refactor/okr",
            "/api/v1/modules/task-workspace/directions/dir-refactor/okr",
            "/api/v1/modules/task-workspace/directions/dir-refactor/okr"
        ])
        #expect(requests[1].url?.query?.contains("kr_id=kr-tests") == true)
        #expect(requests[2].url?.query?.contains("metric_id=metric-cycle") == true)
    }

    @Test func pageRequestKeepsDotAndSlashIDsInQueryItems() async throws {
        let hub = MockHub()
        await hub.enqueue(json: #"{"items":[]}"#)
        await hub.enqueue(json: #"{"items":[]}"#)
        let client = TaskWorkspaceClient(transport: hub.makeTransport(), manager: manager)

        let request = DirectionOKRPageRequest(
            krID: "kr/a.b",
            metricID: "metric/c.d",
            cursor: "cursor/.x",
            limit: 10
        )
        _ = try await client.directionOKRNotes(directionID: direction, request: request)

        let url = try #require(await hub.requests.first?.url)
        #expect(url.path == "/api/v1/modules/task-workspace/directions/dir-refactor/okr")
        let query = try #require(URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems)
        #expect(query.contains(URLQueryItem(name: "kr_id", value: "kr/a.b")))
        #expect(query.contains(URLQueryItem(name: "metric_id", value: "metric/c.d")))
        #expect(query.contains(URLQueryItem(name: "cursor", value: "cursor/.x")))
        #expect(query.contains(URLQueryItem(name: "limit", value: "10")))

        let blank = DirectionOKRPageRequest(krID: "   ", metricID: "", cursor: nil)
        _ = try await client.directionOKRNotes(directionID: direction, request: blank)
        let blankURL = try #require(await hub.requests.last?.url)
        #expect(blankURL.query == nil)
    }

    @Test func tablePreservesEmptyHeadersAndCellsWithoutShift() throws {
        let json = #"""
        {"title":"","columns":["","State"],"rows":[["Done",""],[""]]}
        """#
        let table = try JSONDecoder().decode(DirectionOKRMetricTable.self, from: Data(json.utf8))
        #expect(table.columns == ["", "State"])
        #expect(table.rows[0] == ["Done", ""])
        // A short row keeps its leading cell; the view pads the missing trailing column with "".
        #expect(table.rows[1] == [""])
    }

    @Test func refreshFailureWhilePageLoadIsInFlightClearsLoadingAndAllowsRetry() async throws {
        let hub = MockHub()
        await hub.enqueue(json: Self.snapshotJSON)
        // The continuation page is delayed so a refresh starts while it is still in flight.
        await hub.enqueue(
            json: #"{"items":[{"id":"note-late","direction_id":"d","kr_id":"kr-tests","text":"Late","at":"2026-12-31T11:00:00Z"}],"next_cursor":null}"#,
            delayNanoseconds: 200_000_000
        )
        // The overlapping refresh fails with a generic error.
        await hub.enqueue(status: 500, json: #"{"code":"internal"}"#)
        // A retry after the failure succeeds.
        await hub.enqueue(json: #"{"items":[{"id":"note-4","direction_id":"d","kr_id":"kr-tests","text":"Fourth","at":"2026-12-31T11:00:00Z"}],"next_cursor":null}"#)

        let client = TaskWorkspaceClient(transport: hub.makeTransport(), manager: manager)
        let store = DirectionOKRStore()
        store.setScope(scope(), client: client)

        await store.load()
        #expect(store.notesByKR["kr-tests"]?.isLoading == false)
        #expect(store.notesByKR["kr-tests"]?.hasMore == true)

        let pageTask = Task { await store.loadMoreNotes(krID: "kr-tests") }
        while await hub.requestCount() < 2 {
            await Task.yield()
        }
        #expect(store.notesByKR["kr-tests"]?.isLoading == true)

        await store.refresh()
        #expect(store.loadError != nil)
        #expect(store.notesByKR["kr-tests"]?.isLoading == false,
                "a failed refresh must release the pagination loading bit")
        #expect(store.notesByKR["kr-tests"]?.items.map(\.id) == ["note-1", "note-2", "note-3"])
        #expect(store.notesByKR["kr-tests"]?.hasMore == true)

        // The stale continuation reply is fenced by the snapshot generation.
        await pageTask.value
        #expect(store.notesByKR["kr-tests"]?.isLoading == false)
        #expect(store.notesByKR["kr-tests"]?.items.map(\.id) == ["note-1", "note-2", "note-3"])

        // The control must not stay disabled after the failed refresh.
        await store.loadMoreNotes(krID: "kr-tests")
        #expect(store.notesByKR["kr-tests"]?.items.map(\.id) == ["note-4", "note-1", "note-2", "note-3"])
        #expect(store.notesByKR["kr-tests"]?.isExhausted == true)
    }

    @Test func paginationDuringRefreshIsBlockedAndCannotOverwriteNewHomepage() async throws {
        let hub = MockHub()
        await hub.enqueue(json: Self.snapshotJSON)
        await hub.enqueue(
            json: Self.refreshedSnapshotJSON,
            delayNanoseconds: 200_000_000
        )
        let client = TaskWorkspaceClient(transport: hub.makeTransport(), manager: manager)
        let store = DirectionOKRStore()
        store.setScope(scope(), client: client)

        await store.load()
        #expect(store.notesByKR["kr-tests"]?.items.map(\.id) == ["note-1", "note-2", "note-3"])
        #expect(store.pointsByMetric["metric-cycle"]?.items.count == 3)
        let generationAfterLoad = store.snapshotGeneration

        let refreshTask = Task { await store.refresh() }
        while await hub.requestCount() < 2 {
            await Task.yield()
        }
        #expect(store.isLoading)

        // Pagination calls while the refresh is in flight must be rejected before issuing any request.
        await store.loadMoreNotes(krID: "kr-tests")
        await store.loadMorePoints(metricID: "metric-cycle")
        #expect(await hub.requestCount() == 2)
        #expect(store.notesByKR["kr-tests"]?.items.map(\.id) == ["note-1", "note-2", "note-3"])

        await refreshTask.value
        #expect(store.isLoading == false)
        #expect(store.snapshotGeneration > generationAfterLoad)
        #expect(store.notesByKR["kr-tests"]?.items.map(\.id) == ["note-fresh"])
        #expect(store.notesByKR["kr-tests"]?.isExhausted == true)
        #expect(store.pointsByMetric["metric-cycle"]?.items.map(\.id) == ["point-fresh"])
    }

    @Test func linkedTaskDetailIsFetchedOncePerGenerationAndMapped() async throws {
        let hub = MockHub()
        await hub.enqueue(json: Self.snapshotJSON)
        await hub.enqueue(json: Self.taskDetailJSON(id: "todo_demo_working", phase: "done", title: "Finished refactor"))
        let transport = hub.makeTransport()
        let client = TaskWorkspaceClient(transport: transport, manager: manager)
        let taskClient = CoreTasksClient(transport: transport)
        let store = DirectionOKRStore()
        store.setScope(scope(), client: client, taskClient: taskClient)

        await store.load()
        await store.loadLinkedTask(id: "todo_demo_working")

        let linked = try #require(store.linkedTasks["todo_demo_working"])
        #expect(linked.title == "Finished refactor")
        #expect(linked.phase == .done)

        // The same ID is fetched at most once per snapshot generation.
        await store.loadLinkedTask(id: "todo_demo_working")
        let taskRequests = await hub.requests.filter { $0.url?.path == "/api/v1/tasks/todo_demo_working" }
        #expect(taskRequests.count == 1)
        #expect(taskRequests.first?.value(forHTTPHeaderField: "X-Persona-Manager") == "assistant")
    }

    @Test func linkedTaskDetailFailureStaysPlaceholderAndIsNotRetriedInGeneration() async throws {
        let hub = MockHub()
        await hub.enqueue(json: Self.snapshotJSON)
        await hub.enqueue(status: 404, json: #"{"code":"task_not_found"}"#)
        let transport = hub.makeTransport()
        let client = TaskWorkspaceClient(transport: transport, manager: manager)
        let taskClient = CoreTasksClient(transport: transport)
        let store = DirectionOKRStore()
        store.setScope(scope(), client: client, taskClient: taskClient)

        await store.load()
        await store.loadLinkedTask(id: "missing-task")
        #expect(store.linkedTasks["missing-task"] == nil)

        await store.loadLinkedTask(id: "missing-task")
        let taskRequests = await hub.requests.filter { $0.url?.path == "/api/v1/tasks/missing-task" }
        #expect(taskRequests.count == 1)
    }

    @Test func refreshClearsAndDiscardsInFlightLinkedTaskDetail() async throws {
        let hub = MockHub()
        await hub.enqueue(json: Self.snapshotJSON)
        await hub.enqueue(
            json: Self.taskDetailJSON(id: "missing-task", phase: "done", title: "Late detail"),
            delayNanoseconds: 200_000_000
        )
        await hub.enqueue(json: Self.snapshotJSON)
        await hub.enqueue(json: Self.taskDetailJSON(id: "missing-task", phase: "done", title: "Fresh detail"))
        let transport = hub.makeTransport()
        let client = TaskWorkspaceClient(transport: transport, manager: manager)
        let taskClient = CoreTasksClient(transport: transport)
        let store = DirectionOKRStore()
        store.setScope(scope(), client: client, taskClient: taskClient)

        await store.load()
        let detailTask = Task { await store.loadLinkedTask(id: "missing-task") }
        while await hub.requests.filter({ $0.url?.path == "/api/v1/tasks/missing-task" }).count < 1 {
            await Task.yield()
        }

        let refreshTask = Task { await store.refresh() }
        while await hub.requestCount() < 3 {
            await Task.yield()
        }
        // Refresh immediately clears the previous generation's resolved details.
        #expect(store.linkedTasks.isEmpty)
        await refreshTask.value
        await detailTask.value
        // The late reply is fenced by the generation and must not land.
        #expect(store.linkedTasks["missing-task"] == nil)

        // A new generation allows one fresh on-demand fetch.
        await store.loadLinkedTask(id: "missing-task")
        #expect(store.linkedTasks["missing-task"]?.title == "Fresh detail")
        let taskRequests = await hub.requests.filter { $0.url?.path == "/api/v1/tasks/missing-task" }
        #expect(taskRequests.count == 2)
    }

    @Test func cancelledLinkedTaskFetchAllowsReExpansionRetry() async throws {
        let hub = MockHub()
        await hub.enqueue(json: Self.snapshotJSON)
        await hub.enqueue(
            json: Self.taskDetailJSON(id: "missing-task", phase: "done", title: "Late"),
            delayNanoseconds: 300_000_000
        )
        await hub.enqueue(json: Self.taskDetailJSON(id: "missing-task", phase: "done", title: "Retry detail"))
        let transport = hub.makeTransport()
        let client = TaskWorkspaceClient(transport: transport, manager: manager)
        let taskClient = CoreTasksClient(transport: transport)
        let store = DirectionOKRStore()
        store.setScope(scope(), client: client, taskClient: taskClient)
        await store.load()

        let fetchTask = Task { await store.loadLinkedTask(id: "missing-task") }
        while await hub.requests.filter({ $0.url?.path == "/api/v1/tasks/missing-task" }).count < 1 {
            await Task.yield()
        }
        fetchTask.cancel()
        await fetchTask.value

        // The cancelled .task must not leave the generation dedupe marker set.
        await store.loadLinkedTask(id: "missing-task")
        // The second call reaches the hub and consumes the delayed reply; the first reply is cancelled.
        let taskRequests = await hub.requests.filter { $0.url?.path == "/api/v1/tasks/missing-task" }
        #expect(taskRequests.count == 2)
    }

    @Test func metricPresentationIsCachedInModelAfterLoadAndPaging() async throws {
        let hub = MockHub()
        await hub.enqueue(json: Self.snapshotJSON)
        await hub.enqueue(json: #"{"items":[{"id":"point-4","direction_id":"d","metric_id":"metric-cycle","value":3,"at":"2026-12-31T12:00:00Z"}],"next_cursor":null}"#)
        let client = TaskWorkspaceClient(transport: hub.makeTransport(), manager: manager)
        let store = DirectionOKRStore()
        store.setScope(scope(), client: client)

        await store.load()
        let initial = try #require(store.metricPresentations["metric-cycle"])
        #expect(initial.latest?.id == "point-1")
        #expect(initial.chartValues == [101, 92, 0])
        #expect(abs(initial.lowerBound - (-10.1)) < 1e-9)
        #expect(abs(initial.upperBound - 111.1) < 1e-9)

        await store.loadMorePoints(metricID: "metric-cycle")
        let paged = try #require(store.metricPresentations["metric-cycle"])
        #expect(paged.latest?.id == "point-4")
        #expect(paged.chartValues == [101, 92, 0, 3])
        // Bounds are recomputed with the paged history rather than scanned again in the chart body.
        #expect(abs(paged.lowerBound - (-10.1)) < 1e-9)
        #expect(abs(paged.upperBound - 111.1) < 1e-9)
    }

    @Test func scopeSwitchDiscardsInFlightLinkedTaskDetail() async throws {
        let hub = MockHub()
        await hub.enqueue(json: Self.snapshotJSON)
        await hub.enqueue(
            json: Self.taskDetailJSON(id: "missing-task", phase: "done", title: "Old scope detail"),
            delayNanoseconds: 200_000_000
        )
        let transport = hub.makeTransport()
        let client = TaskWorkspaceClient(transport: transport, manager: manager)
        let taskClient = CoreTasksClient(transport: transport)
        let store = DirectionOKRStore()
        store.setScope(scope(), client: client, taskClient: taskClient)

        await store.load()
        let detailTask = Task { await store.loadLinkedTask(id: "missing-task") }
        while await hub.requests.filter({ $0.url?.path == "/api/v1/tasks/missing-task" }).count < 1 {
            await Task.yield()
        }

        store.setScope(scope(ConversationID("dir-japanese"), account: "account-2"),
                       client: client, taskClient: taskClient)
        await detailTask.value
        #expect(store.linkedTasks.isEmpty)
    }

    @Test func tableColumnCountFallsBackToWidestRowWithoutHeader() throws {
        let json = #"""
        {"columns":[],"rows":[["Design","Done","Now"],["Build","Done"]]}
        """#
        let table = try JSONDecoder().decode(DirectionOKRMetricTable.self, from: Data(json.utf8))
        #expect(table.columns.isEmpty)
        #expect(DirectionOKRModel.tableColumnCount(table) == 3)

        let withHeader = try JSONDecoder().decode(
            DirectionOKRMetricTable.self,
            from: Data(#"{"columns":["A","B"],"rows":[["1"]]}"#.utf8)
        )
        #expect(DirectionOKRModel.tableColumnCount(withHeader) == 2)

        let empty = try JSONDecoder().decode(
            DirectionOKRMetricTable.self,
            from: Data(#"{"columns":[],"rows":[]}"#.utf8)
        )
        #expect(DirectionOKRModel.tableColumnCount(empty) == 0)
    }

    @Test func storeSilentlyMarksUnavailableFor404501503() async {
        for status in [404, 501, 503] {
            let hub = MockHub()
            await hub.enqueue(status: status, json: #"{"code":"unavailable"}"#)
            let client = TaskWorkspaceClient(transport: hub.makeTransport(), manager: manager)
            let store = DirectionOKRStore()
            store.setScope(scope(), client: client)

            await store.load()

            #expect(store.isUnavailable)
            #expect(store.snapshot == nil)
            #expect(store.notesByKR.isEmpty)
            #expect(store.pointsByMetric.isEmpty)
        }
    }

    @Test func scopeSwitchClearsStateAndDiscardsInFlightResponse() async throws {
        let hub = MockHub()
        await hub.setDelay(120_000_000)
        await hub.enqueue(json: Self.snapshotJSON)
        let client = TaskWorkspaceClient(transport: hub.makeTransport(), manager: manager)
        let store = DirectionOKRStore()
        let scopeA = scope()
        store.setScope(scopeA, client: client)

        let loadTask = Task { await store.load() }
        while await hub.requestCount() == 0 {
            await Task.yield()
        }

        let scopeB = scope(ConversationID("dir-japanese"), account: "account-2")
        store.setScope(scopeB, client: client)
        #expect(store.scope == scopeB)
        #expect(store.snapshot == nil)
        #expect(store.notesByKR.isEmpty)
        #expect(store.pointsByMetric.isEmpty)
        #expect(store.isUnavailable == false)

        await loadTask.value
        #expect(store.snapshot == nil, "late response from the old direction must not land")
    }

    @Test func overviewStoreResetsOnAccountOrManagerSwitchAndHidesUnavailable() async throws {
        let hub = MockHub()
        await hub.enqueue(json: Self.overviewJSON)
        await hub.enqueue(status: 503, json: #"{"code":"unavailable"}"#)
        let client = TaskWorkspaceClient(transport: hub.makeTransport(), manager: manager)
        let store = DirectionOKROverviewStore()
        let scopeA = DirectionOKROverviewScope(accountID: "account-1", manager: manager)
        store.setScope(scopeA, client: client)
        await store.load()
        #expect(store.items?.count == 2)

        let scopeB = DirectionOKROverviewScope(accountID: "account-2", manager: TaskManagerID("other"))
        store.setScope(scopeB, client: client)
        #expect(store.items == nil)
        #expect(store.isUnavailable == false)

        await store.load()
        #expect(store.isUnavailable)
        #expect(store.items == nil)
    }

    @Test func pureOrderingKeepsTimedPointsBeforeLegacyOrderOnlyAndDeduplicates() {
        let timed = DirectionOKRMetricPoint(
            id: "timed", directionID: "d", metricID: "m", value: 1,
            at: Date(timeIntervalSince1970: 100), order: nil, note: nil
        )
        let olderTimed = DirectionOKRMetricPoint(
            id: "older", directionID: "d", metricID: "m", value: 2,
            at: Date(timeIntervalSince1970: 50), order: nil, note: nil
        )
        let legacy = DirectionOKRMetricPoint(
            id: "legacy", directionID: "d", metricID: "m", value: 3,
            at: nil, order: 10, note: nil
        )
        let ordered = DirectionOKRModel.orderedPoints([legacy, olderTimed, timed])
        #expect(ordered.map(\.id) == ["timed", "older", "legacy"])
        #expect(DirectionOKRModel.chartValues([legacy, olderTimed, timed]) == [3, 2, 1])
        let domain = DirectionOKRModel.chartDomain(for: [3, 2, 1])
        #expect(domain.lower == 0.8)
        #expect(domain.upper == 3.2)
        // Constant series expands by at least the value magnitude; non-finite readings are ignored.
        let flat = DirectionOKRModel.chartDomain(for: [5, 5, .nan])
        #expect(flat.lower == 0)
        #expect(flat.upper == 10)
        let empty = DirectionOKRModel.chartDomain(for: [])
        #expect(empty.lower == -0.1)
        #expect(empty.upper == 1.1)
        #expect(DirectionOKRModel.latestPoint(in: [legacy, olderTimed, timed])?.id == "timed")

        let merged = DirectionOKRModel.mergeByID(
            existing: [timed],
            incoming: [timed, legacy]
        )
        #expect(merged.map(\.id) == ["timed", "legacy"])
        #expect(DirectionOKRModel.shortTaskID("todo_demo_working") == "working")
        #expect(DirectionOKRModel.shortTaskID("deleted-task-4821") == "4821")
        #expect(DirectionOKRModel.shortTaskID("task-123456789") == "23456789")
    }

    @Test func linkedTaskIDsAreDeduplicatedAtDecode() throws {
        let json = #"""
        {"id":"kr-1","title":"Duplicates","criteria":[],"linked_task_ids":["task-1","task-1","task-2"]}
        """#
        let kr = try JSONDecoder().decode(DirectionOKRKeyResult.self, from: Data(json.utf8))
        #expect(kr.linkedTaskIDs == ["task-1", "task-2"])
        #expect(DirectionOKRModel.uniqueIDs(["a", "b", "a", "b", "c"]) == ["a", "b", "c"])
    }

    private static let snapshotJSON = #"""
    {
      "direction_id": "dir-refactor",
      "okr": {
        "direction_id": "dir-refactor",
        "revision": 3,
        "enabled": true,
        "objective": "Make the workspace kernel easier to change safely.",
        "guardrails": ["Keep the public API stable"],
        "out_of_scope": ["Rewrite the UI"],
        "key_results": [
          {
            "id": "kr-tests",
            "title": "Green focused suite",
            "scale": "0–100%",
            "status": "met",
            "criteria": ["Tests pass", "Docs updated"],
            "linked_task_ids": ["todo_demo_working", "missing-task"]
          }
        ],
        "updated_at": "2026-12-31T10:00:00Z"
      },
      "notes": {
        "kr-tests": {
          "items": [
            {"id":"note-1","direction_id":"dir-refactor","kr_id":"kr-tests","text":"First","at":"2026-12-31T10:00:00Z"},
            {"id":"note-2","direction_id":"dir-refactor","kr_id":"kr-tests","text":"Second","at":"2026-12-30T10:00:00Z"},
            {"id":"note-3","direction_id":"dir-refactor","kr_id":"kr-tests","text":"Third","at":"2026-12-29T10:00:00Z"}
          ],
          "next_cursor": "notes-page-2"
        }
      },
      "metrics": {
        "direction_id": "dir-refactor",
        "revision": 1,
        "enabled": true,
        "metrics": [
          {"id":"metric-cycle","title":"Cycle time","unit":"min","baseline":120,"target":80},
          {"id":"metric-errors","title":"New regressions","unit":"count","baseline":4,"target":0}
        ],
        "table": {"title":"Phases","columns":["Phase","State"],"rows":[["Design","Done"],["Build","Done"]]},
        "updated_at":"2026-12-31T10:00:00Z"
      },
      "points": {
        "metric-cycle": {
          "items": [
            {"id":"point-1","direction_id":"dir-refactor","metric_id":"metric-cycle","value":0,"at":"2026-12-31T10:00:00Z"},
            {"id":"point-2","direction_id":"dir-refactor","metric_id":"metric-cycle","value":92,"at":"2026-12-30T10:00:00Z"},
            {"id":"point-3","direction_id":"dir-refactor","metric_id":"metric-cycle","value":101,"at":"2026-12-29T10:00:00Z"}
          ],
          "next_cursor":"points-page-2"
        }
      },
      "legacy_changed": true
    }
    """#

    private static let overviewJSON = #"""
    {"items":[
      {"direction_id":"dir-refactor","direction_name":"Code Refactor","objective":"Safe changes",
       "key_results":[{"id":"kr-tests","title":"Green suite","scale":"100%","status":"met"}],
       "updated_at":"2026-12-31T10:00:00Z","legacy_changed":true},
      {"direction_id":"dir-japanese","direction_name":"Japanese Learning","objective":"Daily practice",
       "key_results":[{"id":"kr-jp","title":"Read one chapter","status":"partial"}],
       "legacy_changed":false}
    ]}
    """#

    private static let refreshedSnapshotJSON = #"""
    {
      "direction_id": "dir-refactor",
      "okr": {
        "direction_id": "dir-refactor",
        "revision": 4,
        "enabled": true,
        "objective": "Refreshed objective",
        "guardrails": [],
        "out_of_scope": [],
        "key_results": [
          {"id": "kr-tests", "title": "Green focused suite", "criteria": [], "linked_task_ids": []}
        ]
      },
      "notes": {
        "kr-tests": {
          "items": [
            {"id":"note-fresh","direction_id":"dir-refactor","kr_id":"kr-tests","text":"Fresh","at":"2026-12-31T12:00:00Z"}
          ]
        }
      },
      "metrics": {
        "direction_id": "dir-refactor",
        "revision": 2,
        "enabled": true,
        "metrics": [
          {"id":"metric-cycle","title":"Cycle time","unit":"min"}
        ]
      },
      "points": {
        "metric-cycle": {
          "items": [
            {"id":"point-fresh","direction_id":"dir-refactor","metric_id":"metric-cycle","value":1}
          ]
        }
      },
      "legacy_changed": false
    }
    """#

    private static func taskDetailJSON(id: String, phase: String, title: String) -> String {
        #"""
        {"task":{"id":"\#(id)","manager":"assistant","title":"\#(title)","phase":"\#(phase)",
        "updated_at":"2026-12-31T10:00:00Z","notes":"","quiet":false,
        "created_at":"2026-12-31T10:00:00Z","agents":[]},
        "criteria":[],"rounds":[],"decisions":[]}
        """#
    }
}
