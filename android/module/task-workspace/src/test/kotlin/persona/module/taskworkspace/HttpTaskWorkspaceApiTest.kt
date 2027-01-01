package persona.module.taskworkspace

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.test.runTest
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import java.util.concurrent.atomic.AtomicInteger
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import persona.core.contracts.generated.TodoBoardSectionKey
import persona.core.contracts.generated.TodoDecisionCauseKind

class HttpTaskWorkspaceApiTest {
    private lateinit var server: MockWebServer
    private lateinit var api: HttpTaskWorkspaceApi

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        // The shared build host can be saturated by other builds; give the real-thread OkHttp
        // client a generous timeout so scheduling starvation never becomes a spurious failure.
        val client = OkHttpClient.Builder()
            .connectTimeout(60, java.util.concurrent.TimeUnit.SECONDS)
            .readTimeout(60, java.util.concurrent.TimeUnit.SECONDS)
            .writeTimeout(60, java.util.concurrent.TimeUnit.SECONDS)
            .callTimeout(60, java.util.concurrent.TimeUnit.SECONDS)
            .build()
        api = HttpTaskWorkspaceApi(
            baseUrl = server.url("/").toString(),
            token = "tok_test",
            client = client,
        )
    }

    @After
    fun tearDown() {
        server.shutdown()
    }

    @Test
    fun getBoardEncodesQueryParamsAndManagerHeader() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "status_groups": [
                    {
                      "key": "needs_you",
                      "total_count": 1,
                      "visible_count": 1,
                      "entries": [{"todo_id": "t1", "parent_title": "Parent", "part_of": "p1"}]
                    },
                    {
                      "key": "future_bucket",
                      "total_count": 1,
                      "visible_count": 1,
                      "entries": [{"todo_id": "t2"}]
                    }
                  ],
                  "direction_groups": [
                    {
                      "direction_id": "dir_1",
                      "label": "Release",
                      "counts": {"needs_you": 1, "in_progress": 0, "pending_review": 0, "waiting": 0, "done": 2, "total": 3},
                      "todo_ids": ["t1"]
                    }
                  ],
                  "counts": {"needs_you": 1, "open_total": 2, "done": 2}
                }
                """.trimIndent(),
            ),
        )

        val board = api.getBoard(
            query = WorkspaceBoardQuery(
                direction = "dir_1",
                repositories = listOf("repo_a", "repo_b", "repo_a"),
                includeOpenChildren = true,
                stale = true,
                staleHours = 48.0,
            ),
            manager = "work",
        )

        val req = server.takeRequest()
        assertEquals("GET", req.method)
        assertEquals("Bearer tok_test", req.getHeader("Authorization"))
        assertEquals("work", req.getHeader("X-Persona-Manager"))
        val url = requireNotNull(req.requestUrl)
        assertEquals("/api/v1/modules/task-workspace/board", url.encodedPath)
        assertEquals("dir_1", url.queryParameter("direction"))
        assertEquals(listOf("repo_a", "repo_b"), url.queryParameterValues("repository"))
        assertEquals("true", url.queryParameter("include_open_children"))
        assertEquals("true", url.queryParameter("stale"))
        assertEquals("48", url.queryParameter("stale_hours"))

        assertEquals(2, board.statusGroups.size)
        assertEquals(TodoBoardSectionKey.NeedsYou, board.statusGroups[0].key)
        assertEquals(TodoBoardSectionKey.Unknown("future_bucket"), board.statusGroups[1].key)
        assertEquals("dir_1", board.directionGroups[0].directionId.raw)
        assertEquals(2, board.counts.openTotal)
    }

    @Test
    fun getHistoryAndConfigEndpointsDecodeCleanly() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "items": [
                    {
                      "id": "t_done",
                      "title": "Ship release",
                      "phase": "cancelled",
                      "updated_at": "2026-12-15T08:00:00Z",
                      "direction_id": "dir_1",
                      "direction_label": "Release",
                      "part_of": "",
                      "parent_title": ""
                    }
                  ],
                  "total_count": 5,
                  "next_cursor": "cur_2"
                }
                """.trimIndent(),
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """{"manager":"assistant","directions":[{"id":"dir_1","name":"Release","project":"persona"}]}""",
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """{"manager":"assistant","workspace_rules":{"base_directory":"/work"},"effective_workspace_rules":{},"system_defaults":{},"workspace_naming_version":"v1","task_workspace_preference":"isolated"}""",
            ),
        )

        val page = api.getHistory(
            WorkspaceHistoryQuery(
                status = WorkspaceHistoryStatus.Cancelled,
                direction = "dir_1",
                repositories = listOf("repo_a"),
                search = "release",
                limit = 10,
                cursor = "cur_1",
            ),
            manager = null,
        )
        val historyReq = server.takeRequest()
        val historyUrl = requireNotNull(historyReq.requestUrl)
        assertEquals("/api/v1/modules/task-workspace/history", historyUrl.encodedPath)
        assertEquals("cancelled", historyUrl.queryParameter("status"))
        assertEquals("dir_1", historyUrl.queryParameter("direction"))
        assertEquals(listOf("repo_a"), historyUrl.queryParameterValues("repository"))
        assertEquals("release", historyUrl.queryParameter("q"))
        assertEquals("10", historyUrl.queryParameter("limit"))
        assertEquals("cur_1", historyUrl.queryParameter("cursor"))
        assertNull(historyReq.getHeader("X-Persona-Manager"))
        assertEquals(WorkspaceHistoryStatus.Cancelled, page.items.single().phase)
        assertEquals("cur_2", page.nextCursor)

        val dirs = api.getDirections("mgr_2")
        val dirReq = server.takeRequest()
        assertEquals("/api/v1/modules/task-workspace/directions", dirReq.requestUrl?.encodedPath)
        assertEquals("mgr_2", dirReq.getHeader("X-Persona-Manager"))
        assertEquals("Release", dirs.directions.single().displayName)

        val profile = api.getWorkspaceProfile("mgr_2")
        val profileReq = server.takeRequest()
        assertEquals("/api/v1/modules/task-workspace/workspace-profiles", profileReq.requestUrl?.encodedPath)
        assertEquals("isolated", profile.preference)
    }

    @Test
    fun reorganizeEncodesClearDirectionAndOmitsNullPartOf() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """{"updated":[{"id":"t1","title":"Task 1","part_of":"","direction_id":""}],"transferred_ids":[]}""",
            ),
        )

        val res = api.reorganize(
            WorkspaceReorganizeRequest(
                ids = listOf("t1"),
                partOf = null,
                directionId = "",
                includeChildren = true,
            ),
            manager = "work",
        )

        val req = server.takeRequest()
        assertEquals("POST", req.method)
        assertEquals("/api/v1/modules/task-workspace/reorganize", req.requestUrl?.encodedPath)
        val body = req.body.readUtf8()
        assertTrue("Clearing direction must send explicit empty string: $body", "\"direction_id\":\"\"" in body)
        assertFalse("Omitted part_of must not be serialized: $body", "part_of" in body)
        assertTrue("\"include_children\":true" in body)
        assertEquals("t1", res.updated.single().id)
    }

    @Test
    fun hierarchySplitMergeEndpointsMatchServerContract() = runTest {
        server.enqueue(MockResponse().setBody("""{"task_id":"t1","part_of":"p1","children":["c1"]}"""))
        server.enqueue(MockResponse().setBody("""{"task_id":"t1","part_of":"p2"}"""))
        server.enqueue(MockResponse().setBody("""{"task_id":"t1","part_of":""}"""))
        server.enqueue(MockResponse().setBody("""{"source_id":"t1","children":[{"id":"s1","title":"Step 1"}],"moved_blockers":1}"""))
        server.enqueue(MockResponse().setBody("""{"target_id":"t1","source_id":"t2","reparented_children":["c2"],"transferred_blockers":1,"transferred_links":2}"""))

        val h = api.getHierarchy("t1", "work")
        assertEquals("p1", h.partOf)
        assertEquals(listOf("c1"), h.children)
        assertEquals("GET", server.takeRequest().method)

        val linked = api.setParent("t1", "p2", "work")
        val putReq = server.takeRequest()
        assertEquals("PUT", putReq.method)
        assertEquals("/api/v1/modules/task-workspace/hierarchy/t1", putReq.requestUrl?.encodedPath)
        assertEquals("""{"part_of":"p2"}""", putReq.body.readUtf8())
        assertEquals("p2", linked.partOf)

        val detached = api.detachParent("t1", "work")
        val delReq = server.takeRequest()
        assertEquals("DELETE", delReq.method)
        assertEquals("/api/v1/modules/task-workspace/hierarchy/t1", delReq.requestUrl?.encodedPath)
        assertEquals("", detached.partOf)

        val split = api.splitTask(
            "t1",
            WorkspaceSplitRequest(listOf(WorkspaceSplitChild(title = "Step 1", priority = "high", copyRepoLinks = true))),
            "work",
        )
        val splitReq = server.takeRequest()
        assertEquals("POST", splitReq.method)
        assertEquals("/api/v1/modules/task-workspace/tasks/t1/split", splitReq.requestUrl?.encodedPath)
        assertEquals(1, split.children.size)

        val merged = api.mergeTasks("t1", WorkspaceMergeRequest(sourceId = "t2", forceWithActiveAgent = true), "work")
        val mergeReq = server.takeRequest()
        assertEquals("POST", mergeReq.method)
        assertEquals("/api/v1/modules/task-workspace/tasks/t1/merge", mergeReq.requestUrl?.encodedPath)
        assertEquals(2, merged.transferredLinks)
    }

    @Test
    fun decisionsWriteConflictsAndMergeTrainDecodeIncludingUnknownEnums() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "groups": [
                    {
                      "key": "g1",
                      "cause_kind": "shared_pr",
                      "label": "PR #42",
                      "count": 1,
                      "items": [
                        {
                          "task_id": "t1",
                          "ask_id": "ask_1",
                          "asked_at": "2026-12-15T07:00:00Z",
                          "ask": {"verdict": "approve", "headline": "Ship PR #42?", "asked_at": "2026-12-15T07:00:00Z", "options": [{"label": "Approve"}]}
                        }
                      ]
                    }
                  ],
                  "total_pending": 1
                }
                """.trimIndent(),
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "results": [
                    {"task_id": "t1", "ok": false, "error": {"status": 409, "code": "ask_stale", "message": "Ask updated"}}
                  ],
                  "succeeded": 0,
                  "failed": 1
                }
                """.trimIndent(),
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "conflicts": [
                    {
                      "task_a": "t1",
                      "task_b": "t2",
                      "repo_key": "org/repo",
                      "layer": "future_layer",
                      "action": "serialize",
                      "static_overlaps": ["src/a.kt"],
                      "runtime_files": ["src/b.kt"]
                    }
                  ]
                }
                """.trimIndent(),
            ),
        )
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "repos": [
                    {
                      "repo_key": "org/repo",
                      "head": {"todo_id": "t1", "pr_number": 42, "state": "active", "policy": "human_review_required", "approved": true, "position": 1, "conflicts": false},
                      "queue": [{"todo_id": "t2", "pr_number": 43, "state": "future_state", "policy": "auto_merge", "approved": false, "position": 2, "conflicts": true}]
                    }
                  ],
                  "by_todo": {"t1": {"repo_key": "org/repo", "position": 1, "state": "active"}}
                }
                """.trimIndent(),
            ),
        )

        val groups = api.getDecisionGroups("work")
        assertEquals(TodoDecisionCauseKind.SharedPr, groups.groups.single().causeKind)
        assertEquals("/api/v1/modules/task-workspace/decisions/groups", server.takeRequest().requestUrl?.encodedPath)

        val receipt = api.submitDecisionBatch(
            WorkspaceDecisionBatch(
                listOf(WorkspaceDecisionAnswer("t1", "ask_1", "2026-12-15T07:00:00Z", option = "Approve")),
            ),
            "work",
        )
        assertEquals(1, receipt.failed)
        assertEquals(WorkspaceDecisionErrorCode.AskStale, receipt.results.single().error?.code)
        assertEquals("/api/v1/modules/task-workspace/decisions/batch", server.takeRequest().requestUrl?.encodedPath)

        val conflicts = api.getWriteConflicts(taskId = "t1", manager = "work")
        val conflictReq = server.takeRequest()
        assertEquals("/api/v1/modules/task-workspace/write-conflicts", conflictReq.requestUrl?.encodedPath)
        assertEquals("t1", conflictReq.requestUrl?.queryParameter("task_id"))
        assertEquals(WorkspaceConflictLayer.Unknown, conflicts.conflicts.single().layer)
        assertEquals(WorkspaceConflictAction.Serialize, conflicts.conflicts.single().action)

        val train = api.getMergeTrain("work")
        assertEquals("/api/v1/modules/task-workspace/mergetrain", server.takeRequest().requestUrl?.encodedPath)
        assertEquals(WorkspaceMergeTrainState.Active, train.repos.single().head?.state)
        assertEquals(WorkspaceMergeTrainState.Unknown, train.repos.single().queue.single().state)
        assertEquals(WorkspaceMergeTrainReviewPolicy.AutoMerge, train.repos.single().queue.single().policy)
    }

    @Test
    fun errorStatusMappingSeparatesUnavailableOfflineConflictAndFailed() = runTest {
        server.enqueue(MockResponse().setResponseCode(404).setBody("""{"error":"not found"}"""))
        val unavailable404 = runWorkspaceCall { api.getBoard() }
        assertTrue(unavailable404 is TaskWorkspaceOutcome.Unavailable)

        server.enqueue(MockResponse().setResponseCode(501).setBody("""{"error":"not implemented"}"""))
        val unavailable501 = runWorkspaceCall { api.getBoard() }
        assertTrue(unavailable501 is TaskWorkspaceOutcome.Unavailable)

        server.enqueue(MockResponse().setResponseCode(503).setBody("""{"code":"unavailable","error":"module off"}"""))
        val unavailable503 = runWorkspaceCall { api.getBoard() }
        assertTrue(unavailable503 is TaskWorkspaceOutcome.Unavailable)

        server.enqueue(MockResponse().setResponseCode(503).setBody("""{"code":"assistant_offline","error":"assistant offline"}"""))
        val offline503 = runWorkspaceCall { api.getBoard() }
        assertTrue(offline503 is TaskWorkspaceOutcome.Offline)

        server.enqueue(MockResponse().setResponseCode(409).setBody("""{"code":"conflict","error":"stale revision"}"""))
        val conflict409 = runWorkspaceCall {
            api.reorganize(WorkspaceReorganizeRequest(ids = listOf("t1"), directionId = "dir_1"))
        }
        assertTrue(conflict409 is TaskWorkspaceOutcome.Conflict)

        server.enqueue(MockResponse().setResponseCode(500).setBody("""{"error":"internal error"}"""))
        val failed500 = runWorkspaceCall { api.getBoard() }
        assertTrue(failed500 is TaskWorkspaceOutcome.Failed)
    }

    @Test
    fun pairingChangeFenceThrowsCancellationException() = runTest {
        var current = false
        val scopedApi = HttpTaskWorkspaceApi(
            baseUrl = server.url("/").toString(),
            token = "tok_test",
            client = OkHttpClient(),
            isCurrent = { current },
        )
        var cancelled = false
        try {
            runWorkspaceCall { scopedApi.getBoard() }
        } catch (_: CancellationException) {
            cancelled = true
        }
        assertTrue("CancellationException must never be swallowed", cancelled)
    }

    @Test
    fun getDirectionOkrUsesNewPathAndPreservesZeroValuesAndUnknownFields() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "direction_id": "dir_1",
                  "legacy_changed": true,
                  "unknown_top_level": {"ignored": true},
                  "okr": {
                    "direction_id": "dir_1",
                    "revision": 7,
                    "enabled": true,
                    "objective": "Cut cold start",
                    "guardrails": ["No jank"],
                    "out_of_scope": ["Desktop"],
                    "key_results": [
                      {
                        "id": "kr_1",
                        "title": "P95 under 400ms",
                        "scale": "0-100%",
                        "status": "met",
                        "criteria": ["Benchmark passes"],
                        "linked_task_ids": ["task_a", "task_b"],
                        "future_kr_field": "ignored"
                      },
                      {"id": "kr_2", "title": "Second result", "status": "future_status"}
                    ],
                    "updated_at": "2027-01-01T08:00:00Z"
                  },
                  "notes": {
                    "kr_1": {"items": [
                      {"id": "n_1", "direction_id": "dir_1", "kr_id": "kr_1", "text": "Started", "at": "2026-12-30T10:00:00Z"}
                    ], "next_cursor": "cursor_notes"}
                  },
                  "metrics": {
                    "direction_id": "dir_1",
                    "revision": 3,
                    "enabled": true,
                    "metrics": [
                      {"id": "m_1", "title": "Cold start P95", "unit": "ms", "baseline": 0, "target": 0, "future": 1}
                    ],
                    "table": {"title": "By day", "columns": ["Day", "P95"], "rows": [["Mon", "0"]]},
                    "updated_at": "2026-12-31T08:00:00Z"
                  },
                  "points": {
                    "m_1": {"items": [
                      {"id": "p_1", "direction_id": "dir_1", "metric_id": "m_1", "value": 0, "at": "2026-12-31T09:00:00Z"}
                    ]}
                  }
                }
                """.trimIndent(),
            ),
        )

        val snapshot = api.getDirectionOkr(directionId = "dir_1", manager = "work")
        val request = server.takeRequest()
        assertEquals("GET", request.method)
        assertEquals("work", request.getHeader("X-Persona-Manager"))
        assertEquals(
            "/api/v1/modules/task-workspace/directions/dir_1/okr",
            requireNotNull(request.requestUrl).encodedPath,
        )
        assertNull(requireNotNull(request.requestUrl).queryParameter("kr_id"))
        assertNull(requireNotNull(request.requestUrl).queryParameter("metric_id"))

        assertEquals("dir_1", snapshot.directionId)
        assertTrue(snapshot.legacyChanged)
        val okr = requireNotNull(snapshot.okr)
        assertTrue(okr.enabled)
        assertEquals(7L, okr.revision)
        assertEquals("Cut cold start", okr.objective)
        assertEquals(listOf("No jank"), okr.guardrails)
        assertEquals(listOf("Desktop"), okr.outOfScope)
        assertEquals(2, okr.keyResults.size)
        val kr1 = okr.keyResults.first()
        assertEquals("kr_1", kr1.id)
        assertEquals("P95 under 400ms", kr1.title)
        assertEquals("0-100%", kr1.scale)
        assertEquals("met", kr1.status)
        assertEquals(listOf("Benchmark passes"), kr1.criteria)
        assertEquals(listOf("task_a", "task_b"), kr1.linkedTaskIds)
        // Unknown enum values are preserved as raw strings for the domain mapper to ignore.
        assertEquals("future_status", okr.keyResults[1].status)

        assertEquals(listOf("n_1"), snapshot.notes["kr_1"]?.items?.map { it.id })
        assertEquals("cursor_notes", snapshot.notes["kr_1"]?.nextCursor)

        val metrics = requireNotNull(snapshot.metrics)
        assertTrue(metrics.enabled)
        val metric = metrics.metrics.single()
        // Explicit zero values must survive decoding and must not become null/missing.
        assertEquals(0.0, metric.baseline ?: Double.NaN, 0.0)
        assertEquals(0.0, metric.target ?: Double.NaN, 0.0)
        assertEquals("m_1", metric.id)
        assertEquals(0.0, snapshot.points["m_1"]?.items?.single()?.value ?: Double.NaN, 0.0)
        assertEquals(listOf("Day", "P95"), requireNotNull(metrics.table).columns)
        assertEquals(listOf(listOf("Mon", "0")), metrics.table.rows)
    }

    @Test
    fun getOkrNotesPageForwardsKrIdCursorAndLimit() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """{"items":[{"id":"n_2","direction_id":"dir_1","kr_id":"kr_1","text":"more"}],"next_cursor":"c2"}""",
            ),
        )
        val page = api.getOkrNotesPage(
            directionId = "dir_1",
            krId = "kr_1",
            cursor = "cursor_notes",
            limit = 20,
            manager = "mgr_2",
        )
        val url = requireNotNull(server.takeRequest().requestUrl)
        assertEquals(
            "/api/v1/modules/task-workspace/directions/dir_1/okr",
            url.encodedPath,
        )
        assertEquals("kr_1", url.queryParameter("kr_id"))
        assertNull(url.queryParameter("metric_id"))
        assertEquals("cursor_notes", url.queryParameter("cursor"))
        assertEquals("20", url.queryParameter("limit"))
        assertEquals(listOf("n_2"), page.items.map { it.id })
        assertEquals("c2", page.nextCursor)
    }

    @Test
    fun getOkrPointsPageForwardsMetricIdCursorAndLimit() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """{"items":[{"id":"p_2","direction_id":"dir_1","metric_id":"m_1","value":12.5}],"next_cursor":null}""",
            ),
        )
        val page = api.getOkrPointsPage(
            directionId = "dir_1",
            metricId = "m_1",
            cursor = "cursor_points",
            limit = 30,
        )
        val url = requireNotNull(server.takeRequest().requestUrl)
        assertEquals("m_1", url.queryParameter("metric_id"))
        assertNull(url.queryParameter("kr_id"))
        assertEquals("cursor_points", url.queryParameter("cursor"))
        assertEquals("30", url.queryParameter("limit"))
        assertEquals(12.5, page.items.single().value, 0.0)
        assertNull(page.nextCursor)
    }

    @Test
    fun getOkrPageIdsAllowDotsAndSlashesAsQueryValues() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """{"items":[{"id":"n_9","direction_id":"dir_1","kr_id":"kr/review.1","text":"ok"}],"next_cursor":null}""",
            ),
        )
        val notes = api.getOkrNotesPage(
            directionId = "dir_1",
            krId = "kr/review.1",
            cursor = null,
            limit = null,
        )
        val notesUrl = requireNotNull(server.takeRequest().requestUrl)
        assertEquals("kr/review.1", notesUrl.queryParameter("kr_id"))
        assertEquals(listOf("n_9"), notes.items.map { it.id })

        server.enqueue(
            MockResponse().setBody(
                """{"items":[{"id":"p_9","direction_id":"dir_1","metric_id":"m.rollout/2","value":0}],"next_cursor":null}""",
            ),
        )
        val points = api.getOkrPointsPage(
            directionId = "dir_1",
            metricId = "m.rollout/2",
        )
        val pointsUrl = requireNotNull(server.takeRequest().requestUrl)
        assertEquals("m.rollout/2", pointsUrl.queryParameter("metric_id"))
        assertEquals(0.0, points.items.single().value, 0.0)
    }

    @Test
    fun getTaskDetailUsesCoreTasksPathAndDecodesSummary() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "task": {
                    "id": "t_closed",
                    "manager": "assistant",
                    "title": "Closed after release",
                    "phase": "done",
                    "updated_at": "2026-12-28T09:00:00Z",
                    "notes": "",
                    "created_at": "2026-12-01T00:00:00Z",
                    "quiet": false
                  },
                  "criteria": [],
                  "rounds": [],
                  "decisions": []
                }
                """.trimIndent(),
            ),
        )

        val detail = api.getTaskDetail("t_closed", manager = "work")
        val request = server.takeRequest()
        assertEquals("GET", request.method)
        assertEquals("/api/v1/tasks/t_closed", requireNotNull(request.requestUrl).encodedPath)
        assertEquals("work", request.getHeader("X-Persona-Manager"))
        assertEquals("Closed after release", detail.task.summary.title.raw)
    }

    @Test
    fun getTaskDetailEncodesSlashInOpaqueIdAsOnePathSegment() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "task": {
                    "id": "kr/review.1",
                    "manager": "assistant",
                    "title": "Opaque id task",
                    "phase": "done",
                    "updated_at": "2026-12-28T09:00:00Z",
                    "notes": "",
                    "created_at": "2026-12-01T00:00:00Z",
                    "quiet": false
                  },
                  "criteria": [],
                  "rounds": [],
                  "decisions": []
                }
                """.trimIndent(),
            ),
        )

        val detail = api.getTaskDetail("kr/review.1")
        val url = requireNotNull(server.takeRequest().requestUrl)
        // addPathSegment percent-encodes the slash so it remains a single path segment.
        assertEquals(listOf("api", "v1", "tasks", "kr/review.1"), url.pathSegments)
        assertEquals("Opaque id task", detail.task.summary.title.raw)
    }

    @Test
    fun getOkrOverviewUsesOverviewPathAndDecodesItems() = runTest {
        server.enqueue(
            MockResponse().setBody(
                """
                {
                  "items": [
                    {
                      "direction_id": "dir_a",
                      "direction_name": "Mobile",
                      "objective": "Fast apps",
                      "key_results": [
                        {"id": "kr_a", "title": "Startup", "scale": "0-100%", "status": "partial"}
                      ],
                      "updated_at": "2026-12-31T00:00:00Z",
                      "legacy_changed": true
                    }
                  ],
                  "unknown": 42
                }
                """.trimIndent(),
            ),
        )
        val overview = api.getOkrOverview(manager = "work")
        val request = server.takeRequest()
        assertEquals(
            "/api/v1/modules/task-workspace/okr/overview",
            requireNotNull(request.requestUrl).encodedPath,
        )
        assertEquals("work", request.getHeader("X-Persona-Manager"))
        assertEquals(1, overview.items.size)
        val item = overview.items.single()
        assertEquals("dir_a", item.directionId)
        assertEquals("Mobile", item.directionName)
        assertEquals("Fast apps", item.objective)
        assertTrue(item.legacyChanged)
        val kr = item.keyResults.single()
        assertEquals("kr_a", kr.id)
        assertEquals("Startup", kr.title)
        assertEquals("0-100%", kr.scale)
        assertEquals("partial", kr.status)
    }

    @Test
    fun getOkrEndpointsMapLegacyHubStatusesToUnavailable() = runTest {
        // A path-aware dispatcher keeps each endpoint's status sequence independent of request
        // ordering across the real OkHttp threads used by the client.
        val directionCalls = AtomicInteger(0)
        val overviewCalls = AtomicInteger(0)
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty()
                val query = request.requestUrl?.queryParameterNames.orEmpty()
                return when {
                    path.endsWith("/okr/overview") -> {
                        val status = listOf(404, 501, 503)[overviewCalls.getAndIncrement()]
                        MockResponse().setResponseCode(status).setBody("""{"error":"unavailable"}""")
                    }
                    "kr_id" in query || "metric_id" in query ->
                        MockResponse().setResponseCode(400).setBody("""{"code":"invalid_argument"}""")
                    path.endsWith("/okr") -> when (directionCalls.getAndIncrement()) {
                        0 -> MockResponse().setResponseCode(404).setBody("""{"error":"not found"}""")
                        1 -> MockResponse().setResponseCode(501).setBody("""{"error":"not implemented"}""")
                        2 -> MockResponse().setResponseCode(503).setBody("""{"code":"unavailable"}""")
                        else -> MockResponse()
                            .setResponseCode(503)
                            .setBody("""{"code":"assistant_offline","error":"offline"}""")
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }

        for (status in listOf(404, 501, 503)) {
            assertTrue(
                "snapshot $status",
                runWorkspaceCall { api.getDirectionOkr("dir_1") } is TaskWorkspaceOutcome.Unavailable,
            )
            assertTrue(
                "overview $status",
                runWorkspaceCall { api.getOkrOverview() } is TaskWorkspaceOutcome.Unavailable,
            )
        }

        assertTrue(
            runWorkspaceCall { api.getDirectionOkr("dir_1") } is TaskWorkspaceOutcome.Offline,
        )

        val badRequest = runWorkspaceCall { api.getOkrNotesPage("dir_1", "kr_1") }
        assertTrue("expected Failed for 400 but was $badRequest", badRequest is TaskWorkspaceOutcome.Failed)
    }
}
