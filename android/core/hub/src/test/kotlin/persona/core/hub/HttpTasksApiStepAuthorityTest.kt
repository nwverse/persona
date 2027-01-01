package persona.core.hub

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.contracts.generated.CoreTaskNeedsKind
import java.util.Collections

class HttpTasksApiStepAuthorityTest {
    private data class Seen(val method: String, val path: String)

    private val parent = "todo_parent"
    private val parentB = "todo_parent_b"
    private val step = "todo_step1"
    private val step2 = "todo_step2"
    private val r0 = "2026-12-31T04:50:00Z"
    private val r1 = "2026-12-31T05:00:00Z"
    private val r2 = "2026-12-31T05:20:00Z"
    private val updatedAt = "2026-12-31T04:00:00Z"

    @Before fun resetManagers() {
        AssistantManagerChoice.reset()
        AssistantManagerChoice.forgetItems()
    }

    @After fun clearManagers() = resetManagers()

    private fun apiFor(server: MockWebServer, features: MutableStateFlow<Set<String>>): HttpTasksApi {
        val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
        return HttpTasksApi({ path, method, body, options ->
            val requestBody = body?.toString()?.toRequestBody("application/json".toMediaType())
            val request = Request.Builder().url(server.url(path)).method(method, requestBody).apply {
                options.headers.forEach { (key, value) -> header(key, value) }
            }.build()
            http.newCall(request).execute()
        }, features)
    }

    private fun apiFor(server: MockWebServer, features: Set<String> = emptySet()): HttpTasksApi =
        apiFor(server, MutableStateFlow(features))

    private fun testServer(respond: (RecordedRequest) -> MockResponse): Pair<MockWebServer, MutableList<Seen>> {
        val seen = Collections.synchronizedList(mutableListOf<Seen>())
        val server = MockWebServer()
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                seen += Seen(request.method.orEmpty(), request.path.orEmpty())
                return respond(request)
            }
        }
        return server to seen
    }

    private fun json(body: String, status: Int = 200, ownerRows: Boolean = false) =
        MockResponse().setResponseCode(status).setBody(body).apply {
            if (ownerRows) setHeader(TASKS_OWNER_ROWS_HEADER, "1")
        }

    private fun error(status: Int, code: String, message: String) =
        json("""{"error":"$message","code":"$code"}""", status)

    private fun route(request: RecordedRequest) = request.path?.substringBefore('?').orEmpty()

    private fun isClosed(request: RecordedRequest) = request.requestUrl?.queryParameter("filter") == "closed"

    private fun ownerAskJson(id: String, kind: String, round: String, home: String = "todo") =
        """{"id":"$id","kind":"$kind","home":"$home","round":"$round","risk":"open"}"""

    private fun parentViewDetail(
        asks: List<String>,
        id: String = parent,
        manager: String? = null,
    ): String {
        val managerField = if (manager != null) "\"manager\":\"$manager\"," else ""
        return """
        {
          "task": {
            "id": "$id", $managerField"title": "Parent", "phase": "needs_you", "updated_at": "$updatedAt",
            "origin": "conv_main", "ask_pending": false, "needs": {"kind": "decision", "since": "$r1"},
            "view": {
              "phase": "needs_you", "section": "needs_you", "reason": "owner_decides", "since": "$r1",
              "asks": [${asks.joinToString(",")}]
            }
          }
        }
        """.trimIndent()
    }

    private fun parentCoreDetail(id: String = parent, manager: String? = null): String {
        val managerField = if (manager != null) "\"manager\":\"$manager\"," else ""
        return """{"task":{"id":"$id",$managerField"title":"Parent","phase":"needs_you","updated_at":"$updatedAt","origin":"conv_main","ask_pending":false,"needs":{"kind":"decision","since":"$r1"}}}"""
    }

    private fun parentRow(
        seenAt: String? = null,
        id: String = parent,
        manager: String? = null,
    ): String {
        val seen = if (seenAt != null) ",\"seen_at\":\"$seenAt\"" else ""
        val managerField = if (manager != null) ",\"manager\":\"$manager\"" else ""
        return "{\"id\":\"$id\",\"title\":\"Parent\",\"phase\":\"needs_you\",\"updated_at\":\"$updatedAt\"," +
            "\"origin\":\"conv_main\",\"ask_pending\":false,\"needs\":{\"kind\":\"decision\",\"since\":\"$r1\"}$seen$managerField}"
    }

    private fun stepRow(
        id: String = step,
        partOf: String? = parent,
        phase: String = "needs_you",
        needs: String? = """{"kind":"decision","since":"$r1"}""",
        askPending: Boolean? = false,
        idle: String? = null,
        doneAt: String? = null,
        failedStartSuperseded: Boolean? = null,
        updatedAt: String = "2026-12-31T04:10:00Z",
        seenAt: String? = null,
        manager: String? = null,
    ): String {
        val fields = mutableListOf(
            "\"id\":\"$id\"",
            "\"title\":\"Step\"",
            "\"phase\":\"$phase\"",
            "\"updated_at\":\"$updatedAt\"",
        )
        if (partOf != null) fields += "\"part_of\":\"$partOf\""
        if (askPending != null) fields += "\"ask_pending\":$askPending"
        if (needs != null) fields += "\"needs\":$needs"
        if (idle != null) fields += "\"idle\":$idle"
        if (doneAt != null) fields += "\"done_at\":\"$doneAt\""
        if (failedStartSuperseded != null) fields += "\"failed_start_superseded\":$failedStartSuperseded"
        if (seenAt != null) fields += "\"seen_at\":\"$seenAt\""
        if (manager != null) fields += "\"manager\":\"$manager\""
        return "{${fields.joinToString(",")}}"
    }

    private fun closedRows(count: Int = 50): List<String> = (0 until count).map { index ->
        """{"id":"closed_$index","title":"Closed $index","phase":"done","done_at":"2026-12-30T00:00:00Z","updated_at":"2026-12-30T00:00:00Z"}"""
    }

    @Test fun activeFailedStartRetryAsksSurviveDoneAtInListAndEvictWrongRoundOrSuperseded() = runBlocking {
        val matchS1 = ownerAskJson("step:$step/todo:retry@$r1", "retry", r1)
        val staleS1 = ownerAskJson("step:$step/todo:retry@$r0", "retry", r0)
        val matchS2 = ownerAskJson("step:$step2/todo:retry@$r1", "retry", r1)
        val staleS2 = ownerAskJson("step:$step2/todo:retry@$r0", "retry", r0)
        var parentWithView = true
        var poll = 0
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(matchS1, staleS1, matchS2, staleS2)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    poll++
                    val rows = if (poll == 1) {
                        listOf(
                            parentRow(),
                            stepRow(
                                id = step,
                                needs = """{"kind":"retry","since":"$r1"}""",
                                doneAt = "2026-12-31T04:55:00Z",
                                failedStartSuperseded = false,
                            ),
                            stepRow(
                                id = step2,
                                phase = "idle",
                                needs = null,
                                idle = """{"reason":"start_failed","since":"$r1"}""",
                                doneAt = r1,
                                failedStartSuperseded = false,
                            ),
                        )
                    } else {
                        listOf(
                            parentRow(),
                            stepRow(
                                id = step,
                                phase = "done",
                                needs = null,
                                doneAt = r2,
                                failedStartSuperseded = true,
                                updatedAt = r2,
                            ),
                            stepRow(
                                id = step2,
                                phase = "idle",
                                needs = null,
                                idle = """{"reason":"not_started","since":"$r1"}""",
                                updatedAt = r2,
                            ),
                        )
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(
                listOf("step:$step/todo:retry@$r1", "step:$step/todo:retry@$r0", "step:$step2/todo:retry@$r1", "step:$step2/todo:retry@$r0"),
                api.todo(parent)?.view?.asks?.map { ask -> ask.id },
            )
            parentWithView = false
            val first = api.todoList().todos.first { row -> row.id == parent }
            assertEquals(
                listOf("step:$step/todo:retry@$r1", "step:$step2/todo:retry@$r1"),
                first.view?.asks?.map { ask -> ask.id },
            )
            val second = api.todoList().todos.first { row -> row.id == parent }
            // Superseded and idle not_started steps withdraw their retry asks even though done_at/failed_start_superseded
            // shaped the first poll as an active failed start.
            assertNull(second.view?.asks)
        }
    }

    @Test fun activeFailedStartDetailFetchesStepAuthorityAndKeepsMatchingRetryAsks() = runBlocking {
        val matchS1 = ownerAskJson("step:$step/todo:retry@$r1", "retry", r1)
        val staleS1 = ownerAskJson("step:$step/todo:retry@$r0", "retry", r0)
        val matchS2 = ownerAskJson("step:$step2/todo:retry@$r1", "retry", r1)
        val staleS2 = ownerAskJson("step:$step2/todo:retry@$r0", "retry", r0)
        var parentWithView = true
        val s1Task = stepRow(
            id = step,
            needs = """{"kind":"retry","since":"$r1"}""",
            doneAt = "2026-12-31T04:55:00Z",
            failedStartSuperseded = false,
            updatedAt = r2,
        )
        val s2Task = stepRow(
            id = step2,
            phase = "idle",
            needs = null,
            idle = """{"reason":"start_failed","since":"$r1"}""",
            doneAt = r1,
            failedStartSuperseded = false,
            updatedAt = r2,
        )
        val (server, seen) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(matchS1, staleS1, matchS2, staleS2)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks/$step" -> json("""{"task":$s1Task}""")
                route(request) == "/api/v1/tasks/$step2" -> json("""{"task":$s2Task}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(4, api.todo(parent)?.view?.asks?.size)
            parentWithView = false
            val detailed = api.todo(parent)
            assertEquals(
                listOf("step:$step/todo:retry@$r1", "step:$step2/todo:retry@$r1"),
                detailed?.view?.asks?.map { ask -> ask.id },
            )
            assertEquals(1, seen.count { call -> call.method == "GET" && call.path == "/api/v1/tasks/$step" })
            assertEquals(1, seen.count { call -> call.method == "GET" && call.path == "/api/v1/tasks/$step2" })
        }
    }

    @Test fun reparentedStepEvictsFormerParentAskInListAndDetail() = runBlocking {
        val ask = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        var parentWithView = true
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(ask)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    val rows = listOf(
                        parentRow(),
                        stepRow(id = step, partOf = parentB, updatedAt = "2026-12-31T04:10:00Z"),
                    )
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            parentWithView = false
            val snapshot = api.todoList()
            assertNull(snapshot.todos.first { row -> row.id == parent }.view?.asks)
            assertEquals(parentB, snapshot.todos.first { row -> row.id == step }.partOf)
        }

        // A Core parent detail resolves the moved step with a bounded detail read and evicts the old ask too.
        var detailParentWithView = true
        val (detailServer, detailSeen) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (detailParentWithView) {
                    json(parentViewDetail(listOf(ask)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    """{"task":${stepRow(id = step, partOf = parentB, updatedAt = r2)}}""",
                )
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        detailServer.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            detailParentWithView = false
            val detailed = api.todo(parent)
            assertNull(detailed?.view?.asks)
            assertEquals(1, detailSeen.count { call -> call.path == "/api/v1/tasks/$step" })
            assertEquals(parentB, api.todo(step)?.partOf)
        }
    }

    @Test fun promotedStepEvictsFormerParentAskAndClearsPartOfInListAndDetail() = runBlocking {
        val ask = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        val ask2 = ownerAskJson("step:$step2/todo:decision@$r1", "decision", r1)
        var parentWithView = true
        var poll = 0
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(ask, ask2), manager = "m1"))
                } else {
                    json(parentCoreDetail(manager = "m1"))
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    """{"task":{"id":"$step","manager":"m1","title":"Step","phase":"needs_you","updated_at":"$r2","ask_pending":false,"needs":{"kind":"decision","since":"$r1"}}}""",
                )
                route(request) == "/api/v1/tasks/$step2" -> json(
                    """{"task":{"id":"$step2","manager":"m1","title":"Step","phase":"needs_you","updated_at":"$r2","ask_pending":false,"needs":{"kind":"decision","since":"$r1"}}}""",
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    poll++
                    val rows = if (poll == 1) {
                        // Modern server list: m1 carries part_of and Core list seen_at (#39005).
                        listOf(
                            parentRow(seenAt = "2026-12-31T04:05:00Z", manager = "m1"),
                            stepRow(id = step, partOf = parent, updatedAt = "2026-12-31T04:10:00Z", manager = "m1"),
                            stepRow(id = step2, partOf = parent, updatedAt = "2026-12-31T04:10:00Z", manager = "m1"),
                        )
                    } else {
                        // Promoted steps omit part_of on the same manager's response, which still carries its own
                        // seen_at evidence: the list clears the stale parent and evicts the ask.
                        listOf(
                            parentRow(seenAt = "2026-12-31T04:05:00Z", manager = "m1"),
                            stepRow(id = step, partOf = null, updatedAt = "2026-12-31T04:20:00Z", manager = "m1"),
                            stepRow(id = step2, partOf = null, updatedAt = "2026-12-31T04:20:00Z", manager = "m1"),
                        )
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(2, api.todo(parent)?.view?.asks?.size)
            parentWithView = false
            // First modern list poll caches each step with its old part_of and keeps the live asks.
            val first = api.todoList()
            assertEquals(
                setOf("step:$step/todo:decision@$r1", "step:$step2/todo:decision@$r1"),
                first.todos.first { row -> row.id == parent }.view?.asks?.map { a -> a.id }?.toSet(),
            )
            assertEquals(parent, first.todos.first { row -> row.id == step }.partOf)
            assertEquals(parent, first.todos.first { row -> row.id == step2 }.partOf)
            // The detail without part_of clears the stale parent on the promoted step itself (detail channel is
            // authoritative because the same manager's Core list observed #39005).
            assertNull(api.todo(step2)?.partOf)
            val second = api.todoList()
            // The promoted step row omits part_of: the stale cached parent is cleared (not retained) and the ask
            // is evicted from the former parent.
            assertNull(second.todos.first { row -> row.id == step }.partOf)
            assertNull(second.todos.first { row -> row.id == parent }.view?.asks)
            assertNull(api.todo(step)?.partOf)
        }
    }

    @Test fun listSeenAtObservationPromotesCachedStepAndClearsStaleParent() = runBlocking {
        val ask = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        var parentWithView = true
        var poll = 0
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(ask)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    """{"task":${stepRow(id = step, partOf = parent, updatedAt = "2026-12-31T04:10:00Z")}}""",
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    poll++
                    val rows = if (poll == 1) {
                        // Old-channel list: no part_of and no seen_at, so the cached parent is untouched.
                        listOf(
                            parentRow(),
                            stepRow(id = step, partOf = null, updatedAt = "2026-12-31T04:15:00Z"),
                        )
                    } else {
                        // No row carries part_of, but Core list seen_at (#39005) proves the channel emits the field
                        // set, so the omitted part_of on the step row is an authoritative promotion.
                        listOf(
                            parentRow(seenAt = "2026-12-31T04:05:00Z"),
                            stepRow(id = step, partOf = null, updatedAt = "2026-12-31T04:20:00Z"),
                        )
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            // Single-manager detail passes part_of through, caching the old parent on the step row.
            assertEquals(parent, api.todo(step)?.partOf)
            parentWithView = false
            val first = api.todoList()
            assertEquals(parent, first.todos.first { row -> row.id == step }.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                first.todos.first { row -> row.id == parent }.view?.asks?.map { a -> a.id },
            )
            val second = api.todoList()
            assertNull(second.todos.first { row -> row.id == step }.partOf)
            assertNull(second.todos.first { row -> row.id == parent }.view?.asks)
        }
    }

    @Test fun legacyHubOmittingPartOfKeepsLiveStepAskAndKnownParent() = runBlocking {
        val retryAsk = ownerAskJson("step:$step/todo:retry@$r1", "retry", r1)
        val decisionAsk = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        // The step still has a live retry ask, but this old hub/manager omits `part_of` and `seen_at` on every row.
        val legacyStepRow = stepRow(
            id = step,
            partOf = null,
            needs = """{"kind":"retry","since":"$r1"}""",
            updatedAt = "2026-12-31T04:20:00Z",
        )
        val stepDetailRow = stepRow(
            id = step,
            partOf = parent,
            needs = """{"kind":"retry","since":"$r1"}""",
            updatedAt = "2026-12-31T04:10:00Z",
        )
        var parentWithView = true
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(retryAsk, decisionAsk)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks/$step" -> json("""{"task":$stepDetailRow}""")
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> json(
                    """{"tasks":[${listOf(parentRow(), legacyStepRow).joinToString(",")}]}""",
                    ownerRows = true,
                )
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(2, api.todo(parent)?.view?.asks?.size)
            parentWithView = false
            // A previous single-manager detail cached part_of=parent on the step row.
            assertEquals(parent, api.todo(step)?.partOf)
            val snapshot = api.todoList()
            val parentRow = snapshot.todos.first { row -> row.id == parent }
            // The old list response omits part_of: it proves nothing, so the live retry ask stays and the known
            // step parent is not cleared.
            assertEquals(listOf("step:$step/todo:retry@$r1"), parentRow.view?.asks?.map { a -> a.id })
            assertEquals(parent, snapshot.todos.first { row -> row.id == step }.partOf)
        }

        // Cold start on an old hub/list without any prior step detail: a NeedsYou step row whose part_of is omitted
        // keeps its live step ask because the omission is not a promotion.
        val coldAsk = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        var coldParentWithView = true
        val (coldServer, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (coldParentWithView) {
                    json(parentViewDetail(listOf(coldAsk)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    val rows = listOf(
                        parentRow(),
                        stepRow(id = step, partOf = null, updatedAt = "2026-12-31T04:10:00Z"),
                    )
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        coldServer.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            coldParentWithView = false
            val snapshot = api.todoList()
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                snapshot.todos.first { row -> row.id == parent }.view?.asks?.map { a -> a.id },
            )
        }
    }

    @Test fun closedStepBeyondWindowEvictsStaleNeedsYouAskThroughBoundedDetailRead() = runBlocking {
        val ask = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        var parentWithView = true
        var poll = 0
        var stepDone = false
        val (server, seen) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(ask)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks/$step" -> if (stepDone) {
                    json("""{"task":${stepRow(id = step, phase = "done", needs = null, doneAt = r2, updatedAt = r2)}}""")
                } else {
                    json("""{"task":${stepRow(id = step, updatedAt = "2026-12-31T04:10:00Z")}}""")
                }
                route(request) == "/api/v1/tasks" && isClosed(request) -> json(
                    """{"tasks":[${closedRows().joinToString(",")}]}""",
                    ownerRows = true,
                )
                route(request) == "/api/v1/tasks" -> {
                    poll++
                    val rows = if (poll == 1) {
                        listOf(parentRow(), stepRow(id = step, updatedAt = "2026-12-31T04:10:00Z"))
                    } else {
                        listOf(parentRow())
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            parentWithView = false
            val first = api.todoList().todos.first { row -> row.id == parent }
            assertEquals(1, first.view?.asks?.size)
            val before = seen.count { call -> call.path == "/api/v1/tasks/$step" }
            stepDone = true
            val second = api.todoList().todos.first { row -> row.id == parent }
            assertNull(second.view?.asks)
            assertEquals(1, seen.count { call -> call.path == "/api/v1/tasks/$step" } - before)
        }

        // The detail fold performs the same bounded check when the cached step authority is still NeedsYou.
        var detailParentWithView = true
        var detailPoll = 0
        var detailStepDone = false
        val (detailServer, detailSeen) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (detailParentWithView) {
                    json(parentViewDetail(listOf(ask)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks/$step" -> if (detailStepDone) {
                    json("""{"task":${stepRow(id = step, phase = "done", needs = null, doneAt = r2, updatedAt = r2)}}""")
                } else {
                    json("""{"task":${stepRow(id = step, updatedAt = "2026-12-31T04:10:00Z")}}""")
                }
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    detailPoll++
                    val rows = listOf(parentRow(), stepRow(id = step, updatedAt = "2026-12-31T04:10:00Z"))
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        detailServer.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            detailParentWithView = false
            assertEquals(1, api.todoList().todos.first { row -> row.id == parent }.view?.asks?.size)
            val before = detailSeen.count { call -> call.path == "/api/v1/tasks/$step" }
            detailStepDone = true
            val detailed = api.todo(parent)
            assertNull(detailed?.view?.asks)
            assertEquals(1, detailSeen.count { call -> call.path == "/api/v1/tasks/$step" } - before)
            // Once the ask is gone no further step detail read is issued.
            assertNull(api.todo(parent)?.view?.asks)
            assertEquals(1, detailSeen.count { call -> call.path == "/api/v1/tasks/$step" } - before)
        }
    }

    @Test fun missingStep404EvictsAskAnd503KeepsItForNextPoll() = runBlocking {
        val ask = ownerAskJson("step:$step/todo:retry@$r1", "retry", r1)
        var parentWithView = true
        var poll = 0
        var stepStatus = 200
        val (server, seen) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(ask)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks/$step" -> when (stepStatus) {
                    503 -> error(503, "unavailable", "try later")
                    404 -> error(404, "not_found", "Not Found")
                    else -> json(
                        """{"task":${stepRow(
                            id = step,
                            needs = """{"kind":"retry","since":"$r1"}""",
                            doneAt = r1,
                            failedStartSuperseded = false,
                            updatedAt = "2026-12-31T04:10:00Z",
                        )}}""",
                    )
                }
                route(request) == "/api/v1/tasks" && isClosed(request) -> json(
                    """{"tasks":[${closedRows().joinToString(",")}]}""",
                    ownerRows = true,
                )
                route(request) == "/api/v1/tasks" -> {
                    poll++
                    val rows = if (poll == 1) {
                        listOf(
                            parentRow(),
                            stepRow(
                                id = step,
                                needs = """{"kind":"retry","since":"$r1"}""",
                                doneAt = r1,
                                failedStartSuperseded = false,
                                updatedAt = "2026-12-31T04:10:00Z",
                            ),
                        )
                    } else {
                        listOf(parentRow())
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            parentWithView = false
            assertEquals(1, api.todoList().todos.first { row -> row.id == parent }.view?.asks?.size)
            val before = seen.count { call -> call.path == "/api/v1/tasks/$step" }
            stepStatus = 503
            val degraded = api.todoList().todos.first { row -> row.id == parent }
            assertEquals(listOf("step:$step/todo:retry@$r1"), degraded.view?.asks?.map { ask -> ask.id })
            assertEquals(1, seen.count { call -> call.path == "/api/v1/tasks/$step" } - before)
            stepStatus = 404
            val deleted = api.todoList().todos.first { row -> row.id == parent }
            assertNull(deleted.view?.asks)
            assertEquals(2, seen.count { call -> call.path == "/api/v1/tasks/$step" } - before)
        }

        // The detail fold treats 503 as transient and 404 as the terminal deletion authority too.
        var detailParentWithView = true
        var detailStatus = 503
        val (detailServer, detailSeen) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (detailParentWithView) {
                    json(parentViewDetail(listOf(ask)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks/$step" -> if (detailStatus == 503) {
                    error(503, "unavailable", "try later")
                } else {
                    error(404, "not_found", "Not Found")
                }
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        detailServer.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            detailParentWithView = false
            val degraded = api.todo(parent)
            assertEquals(listOf("step:$step/todo:retry@$r1"), degraded?.view?.asks?.map { ask -> ask.id })
            detailStatus = 404
            assertNull(api.todo(parent)?.view?.asks)
            assertEquals(2, detailSeen.count { call -> call.path == "/api/v1/tasks/$step" })
        }
    }

    @Test fun reusedActivePageOn304KeepsStepAuthorityWithoutMissingStepFetch() = runBlocking {
        val ask = ownerAskJson("step:$step/todo:retry@$r1", "retry", r1)
        var parentWithView = true
        var listCall = 0
        val (server, seen) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(ask)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    """{"task":${stepRow(
                        id = step,
                        needs = """{"kind":"retry","since":"$r1"}""",
                        doneAt = r1,
                        failedStartSuperseded = false,
                        updatedAt = "2026-12-31T04:10:00Z",
                    )}}""",
                )
                route(request) == "/api/v1/tasks/revision" -> json("""{"revision":"r2"}""")
                route(request) == "/api/v1/tasks" && isClosed(request) -> json(
                    """{"tasks":[${closedRows().joinToString(",")}]}""",
                    ownerRows = true,
                )
                route(request) == "/api/v1/tasks" -> {
                    listCall++
                    if (listCall == 1) {
                        val rows = listOf(
                            parentRow(),
                            stepRow(
                                id = step,
                                needs = """{"kind":"retry","since":"$r1"}""",
                                doneAt = r1,
                                failedStartSuperseded = false,
                                updatedAt = "2026-12-31T04:10:00Z",
                            ),
                        )
                        json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                            .setHeader("ETag", "\"active\"")
                            .setHeader(TASKS_REVISION_HEADER, "r1")
                    } else {
                        json("", 304, ownerRows = true).setHeader(TASKS_REVISION_HEADER, "r2")
                    }
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            parentWithView = false
            val first = api.todoList().todos.first { row -> row.id == parent }
            assertEquals(1, first.view?.asks?.size)
            // Hydrate the step row's view.since so only the 304-reuse path (no missing step) is under test.
            assertEquals("$r1", api.todo(step)?.view?.since)
            val stepReads = seen.count { call -> call.path == "/api/v1/tasks/$step" }
            val second = api.todoList().todos.first { row -> row.id == parent }
            assertEquals(listOf("step:$step/todo:retry@$r1"), second.view?.asks?.map { ask -> ask.id })
            assertEquals(stepReads, seen.count { call -> call.path == "/api/v1/tasks/$step" })
        }
    }

    @Test fun missingStepPairingExpiredPropagatesFromBoundedDetailRead() = runBlocking {
        val ask = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        var parentWithView = true
        var poll = 0
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(ask)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks/$step" -> error(401, "unauthorized", "unauthorized")
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    poll++
                    val rows = if (poll == 1) {
                        listOf(parentRow(), stepRow(id = step, updatedAt = "2026-12-31T04:10:00Z"))
                    } else {
                        listOf(parentRow())
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            parentWithView = false
            assertEquals(1, api.todoList().todos.first { row -> row.id == parent }.view?.asks?.size)
            val failure = runCatching { api.todoList() }.exceptionOrNull()
            assertTrue("expected PairingExpired, got $failure", failure is HubFailure && failure.kind == HubError.PairingExpired)
        }
    }

    @Test fun directListPartOfEvidenceDoesNotAuthorizeLaterFederatedOmission() = runBlocking {
        val ask = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        var parentWithView = true
        var poll = 0
        val other = """{"id":"todo_other","title":"Other","phase":"working","updated_at":"$updatedAt","manager":"m2"}"""
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(ask), manager = "m1"))
                } else {
                    json(parentCoreDetail(manager = "m1"))
                }
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    poll++
                    val rows = when (poll) {
                        1 -> listOf(
                            parentRow(manager = "m1"),
                            stepRow(id = step, partOf = parent, updatedAt = "2026-12-31T04:10:00Z", manager = "m1"),
                        )
                        2 -> listOf(
                            parentRow(manager = "m1"),
                            stepRow(id = step, partOf = null, updatedAt = "2026-12-31T05:00:00Z", manager = "m1"),
                            other,
                        )
                        else -> listOf(
                            parentRow(manager = "m1"),
                            stepRow(id = step, partOf = null, updatedAt = "2026-12-31T05:20:00Z", manager = "m1"),
                        )
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            parentWithView = false
            // A single manager's list passes part_of through; that evidence is response-local to m1's pass-through.
            val direct = api.todoList()
            assertEquals(parent, direct.todos.first { row -> row.id == step }.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                direct.todos.first { row -> row.id == parent }.view?.asks?.map { a -> a.id },
            )
            // Once the hub federates for a second manager, the merged list strips part_of/seen_at from every row,
            // even when only m1 rows remain. The earlier pass-through evidence proves nothing for this response.
            val federated = api.todoList()
            assertEquals(parent, federated.todos.first { row -> row.id == step }.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                federated.todos.first { row -> row.id == parent }.view?.asks?.map { a -> a.id },
            )
            val federatedOnlyM1 = api.todoList()
            assertEquals(parent, federatedOnlyM1.todos.first { row -> row.id == step }.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                federatedOnlyM1.todos.first { row -> row.id == parent }.view?.asks?.map { a -> a.id },
            )
        }
    }

    @Test fun federatedListModernManagerEvidenceDoesNotPolluteLegacyManager() = runBlocking {
        val newAsk = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        val oldAsk = ownerAskJson("step:$step2/todo:decision@$r1", "decision", r1)
        var parentWithView = true
        var parentOldWithView = true
        var poll = 0
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(newAsk), manager = "m_new"))
                } else {
                    json(parentCoreDetail(manager = "m_new"))
                }
                route(request) == "/api/v1/tasks/$parentB" -> if (parentOldWithView) {
                    json(parentViewDetail(listOf(oldAsk), id = parentB, manager = "m_old"))
                } else {
                    json(parentCoreDetail(id = parentB, manager = "m_old"))
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    """{"task":${stepRow(id = step, partOf = parent, updatedAt = "2026-12-31T04:10:00Z", manager = "m_new")}}""",
                )
                route(request) == "/api/v1/tasks/$step2" -> json(
                    """{"task":${stepRow(id = step2, partOf = parentB, updatedAt = "2026-12-31T04:10:00Z", manager = "m_old")}}""",
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    poll++
                    val rows = if (poll == 1) {
                        listOf(
                            parentRow(seenAt = "2026-12-31T04:05:00Z", manager = "m_new"),
                            stepRow(id = step, partOf = parent, updatedAt = "2026-12-31T04:10:00Z", manager = "m_new"),
                            parentRow(id = parentB, manager = "m_old"),
                            stepRow(id = step2, partOf = null, updatedAt = "2026-12-31T04:10:00Z", manager = "m_old"),
                        )
                    } else {
                        listOf(
                            parentRow(seenAt = "2026-12-31T04:05:00Z", manager = "m_new"),
                            stepRow(id = step, partOf = null, updatedAt = "2026-12-31T05:00:00Z", manager = "m_new"),
                            parentRow(id = parentB, manager = "m_old"),
                            stepRow(id = step2, partOf = null, updatedAt = "2026-12-31T05:00:00Z", manager = "m_old"),
                        )
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            assertEquals(1, api.todo(parentB)?.view?.asks?.size)
            parentWithView = false
            parentOldWithView = false
            // Both steps are cached with their parent; m_old's detail part_of never authorizes m_old's list channel.
            assertEquals(parent, api.todo(step)?.partOf)
            assertEquals(parentB, api.todo(step2)?.partOf)
            val first = api.todoList()
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                first.todos.first { row -> row.id == parent }.view?.asks?.map { a -> a.id },
            )
            assertEquals(
                listOf("step:$step2/todo:decision@$r1"),
                first.todos.first { row -> row.id == parentB }.view?.asks?.map { a -> a.id },
            )
            assertEquals(parent, first.todos.first { row -> row.id == step }.partOf)
            assertEquals(parentB, first.todos.first { row -> row.id == step2 }.partOf)
            // In the federated response, m_new's rows carry #39005 evidence so m_new's promoted step is authoritative
            // and evicts its former parent's ask. m_old's rows omit both fields and carried none in this response, so
            // m_new's evidence must not authorize m_old's omission: its known parent and live ask stay.
            val second = api.todoList()
            assertNull(second.todos.first { row -> row.id == parent }.view?.asks)
            assertNull(second.todos.first { row -> row.id == step }.partOf)
            assertEquals(
                listOf("step:$step2/todo:decision@$r1"),
                second.todos.first { row -> row.id == parentB }.view?.asks?.map { a -> a.id },
            )
            assertEquals(parentB, second.todos.first { row -> row.id == step2 }.partOf)
        }
    }

    @Test fun detailSeenAtWithoutPartOfDoesNotAuthorizeParentEviction() = runBlocking {
        val ask = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        var parentWithView = true
        var stepCoreCalls = 0
        val coreStepDetail =
            """{"task":{"id":"$step","title":"Step","phase":"needs_you","updated_at":"2026-12-31T04:20:00Z","ask_pending":false,"needs":{"kind":"decision","since":"$r1"},"seen_at":"2026-12-31T04:05:00Z"}}"""
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(ask)))
                } else {
                    json(parentCoreDetail())
                }
                route(request) == "/api/v1/tasks/$step" -> {
                    stepCoreCalls++
                    if (stepCoreCalls == 1) {
                        MockResponse().setResponseCode(404).setBody("404 page not found")
                    } else {
                        json(coreStepDetail)
                    }
                }
                route(request) == "/api/v1/todos/$step" -> json(
                    """{"todo":{"id":"$step","title":"Step","updated_at":"2026-12-31T04:10:00Z","part_of":"$parent"}}""",
                )
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it, setOf("tasks_contracts_v1"))
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            parentWithView = false
            // A legacy /todos detail seeds the step's known parent without observing any #39005 field.
            assertEquals(parent, api.todo(step)?.partOf)
            // The Core detail carries only the historical detail seen_at (which predates #39005), never part_of.
            // It must neither clear the known parent nor treat the omitted part_of as an authoritative promotion.
            assertEquals(parent, api.todo(step)?.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todo(parent)?.view?.asks?.map { a -> a.id },
            )
        }
    }

    /**
     * Reproduces the R10 adversarial probe ordering: the parent caches a live step ask, a single-manager list returns
     * a sibling carrying `part_of`, then an older hub's federation merged list drops `part_of`/`seen_at` from every
     * row and cold-starts the step with `part_of = null`. The narrow Core parent detail must not let the sibling's
     * manager evidence authorize the cached step row's omitted `part_of`; it keeps the ask and issues one bounded
     * direct `GET /tasks/{step}`.
     */
    private suspend fun withFederatedColdStepScenario(
        parentStepResponse: (call: Int) -> MockResponse,
        afterFederatedList: suspend (HttpTasksApi) -> Unit = {},
        check: suspend (asks: List<String>?, parentStepReads: Int, seen: List<Seen>) -> Unit,
    ) {
        val ask = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        val sibling = stepRow(
            id = "todo_sibling",
            partOf = "todo_other_parent",
            phase = "working",
            needs = null,
            updatedAt = "2026-12-31T04:05:00Z",
            manager = "m1",
        )
        var parentWithView = true
        var poll = 0
        var parentDetailPhase = false
        var parentStepReads = 0
        val (server, seen) = testServer { request ->
            when {
                request.method == "PATCH" && route(request) == "/api/v1/tasks/$step" -> json(
                    """{"task":{"id":"$step","manager":"m1","updated_at":"2026-12-31T05:10:00Z"}}""",
                )
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(ask), manager = "m1"))
                } else {
                    json(parentCoreDetail(manager = "m1"))
                }
                route(request) == "/api/v1/tasks/$step" -> {
                    if (!parentDetailPhase) {
                        // List #1 omits the active step: its bounded missing-step lookup is transient.
                        error(503, "unavailable", "try later")
                    } else {
                        parentStepReads++
                        parentStepResponse(parentStepReads)
                    }
                }
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    poll++
                    val rows = if (poll == 1) {
                        listOf(parentRow(manager = "m1"), sibling)
                    } else {
                        listOf(
                            parentRow(manager = "m1"),
                            stepRow(id = step, partOf = null, updatedAt = "2026-12-31T04:20:00Z", manager = "m1"),
                        )
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            parentWithView = false
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todoList().todos.first { row -> row.id == parent }.view?.asks?.map { a -> a.id },
            )
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todoList().todos.first { row -> row.id == parent }.view?.asks?.map { a -> a.id },
            )
            afterFederatedList(api)
            parentDetailPhase = true
            val detailed = api.todo(parent)
            check(detailed?.view?.asks?.map { a -> a.id }, parentStepReads, seen)
        }
    }

    @Test fun federatedColdStepDirectDetailWithParentKeepsAsk() = runBlocking {
        withFederatedColdStepScenario(
            parentStepResponse = {
                json("""{"task":${stepRow(id = step, partOf = parent, updatedAt = r2, manager = "m1")}}""")
            },
        ) { asks, parentStepReads, _ ->
            assertEquals(listOf("step:$step/todo:decision@$r1"), asks)
            assertEquals(1, parentStepReads)
        }
    }

    @Test fun federatedColdStepDirectDetail503KeepsAsk() = runBlocking {
        withFederatedColdStepScenario(
            parentStepResponse = { error(503, "unavailable", "try later") },
        ) { asks, parentStepReads, _ ->
            assertEquals(listOf("step:$step/todo:decision@$r1"), asks)
            assertEquals(1, parentStepReads)
        }
    }

    @Test fun federatedColdStepDirectDetailPromotionEvictsAsk() = runBlocking {
        withFederatedColdStepScenario(
            parentStepResponse = {
                // Modern m1 direct detail passes through and authoritatively omits `part_of`: promoted.
                json("""{"task":${stepRow(id = step, partOf = null, updatedAt = r2, manager = "m1")}}""")
            },
        ) { asks, parentStepReads, _ ->
            assertNull(asks)
            assertEquals(1, parentStepReads)
        }
    }

    @Test fun federatedColdStepAfterVersionAdvanceStillRequiresDirectStepDetail() = runBlocking {
        withFederatedColdStepScenario(
            parentStepResponse = {
                json("""{"task":${stepRow(id = step, partOf = parent, updatedAt = r2, manager = "m1")}}""")
            },
            afterFederatedList = { api ->
                // A Core write receipt advances the cached step row latest without refreshing its step authority;
                // the parent detail fold must still treat the omitted `part_of` as non-authoritative.
                assertEquals(step, api.patchTodo(step, title = null, notes = "progress", done = null).id)
            },
        ) { asks, parentStepReads, _ ->
            assertEquals(listOf("step:$step/todo:decision@$r1"), asks)
            assertEquals(1, parentStepReads)
        }
    }

    @Test fun modernListSiblingEvidenceAndPromotedStepEvictsWithoutStepFetch() = runBlocking {
        val ask = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        val sibling = stepRow(
            id = "todo_sibling",
            partOf = "todo_other_parent",
            phase = "working",
            needs = null,
            updatedAt = "2026-12-31T04:05:00Z",
            manager = "m1",
        )
        var parentWithView = true
        var stepReads = 0
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (parentWithView) {
                    json(parentViewDetail(listOf(ask), manager = "m1"))
                } else {
                    json(parentCoreDetail(manager = "m1"))
                }
                route(request) == "/api/v1/tasks/$step" -> {
                    stepReads++
                    error(404, "unexpected_step_detail", "step detail must not be fetched")
                }
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    val rows = listOf(
                        parentRow(manager = "m1"),
                        sibling,
                        stepRow(id = step, partOf = null, updatedAt = "2026-12-31T04:20:00Z", manager = "m1"),
                    )
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            parentWithView = false
            // The same modern response proves #39005 for m1 via the sibling and omits `part_of` on the promoted step.
            val snapshot = api.todoList()
            assertNull(snapshot.todos.first { row -> row.id == parent }.view?.asks)
            assertNull(api.todo(parent)?.view?.asks)
            assertEquals(0, stepReads)
        }
    }

    @Test fun leadingRunAskRefreshesSecondaryDecisionRoundOnFrozenUpdatedAt() = runBlocking {
        val runSince = "2026-12-31T04:30:00Z"
        val decisionT1 = "2026-12-31T04:50:00Z"
        val decisionT2 = "2026-12-31T05:00:00Z"
        val runAsk = """{"id":"run:m1/s1@$runSince","kind":"question","home":"run","round":"$runSince","text":"Which option?","risk":"open"}"""
        val decisionAskT1 = ownerAskJson("todo:decision@$decisionT1", "decision", decisionT1)
        val seedDetail = """
        {
          "task": {
            "id": "$parent", "title": "Parent", "phase": "needs_you", "updated_at": "$updatedAt",
            "origin": "conv_main", "ask_pending": true, "needs": {"kind": "question", "since": "$runSince"},
            "ask": {"outcome": "decide", "verdict": "Choose", "asked_at": "$decisionT1", "question": "Continue?"},
            "view": {
              "phase": "needs_you", "section": "needs_you", "reason": "owner_decides", "since": "$runSince",
              "asks": [$runAsk,$decisionAskT1]
            }
          }
        }
        """.trimIndent()
        val detailT2 =
            """{"task":{"id":"$parent","title":"Parent","phase":"needs_you","updated_at":"$updatedAt","origin":"conv_main","ask_pending":true,"needs":{"kind":"question","since":"$runSince"},"ask":{"outcome":"decide","verdict":"Choose","asked_at":"$decisionT2","question":"Continue?"}}}"""
        val parentRow =
            """{"id":"$parent","title":"Parent","phase":"needs_you","updated_at":"$updatedAt","origin":"conv_main","ask_pending":true,"needs":{"kind":"question","since":"$runSince"}}"""
        var detailCalls = 0
        val (server, seen) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" && request.method == "GET" -> {
                    detailCalls++
                    if (detailCalls == 1) json(seedDetail) else json(detailT2)
                }
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> json("""{"tasks":[$parentRow]}""", ownerRows = true)
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            val seeded = api.todo(parent)
            assertEquals(decisionT1, seeded?.ask?.askedAt)
            assertEquals(
                listOf("run:m1/s1@$runSince", "todo:decision@$decisionT1"),
                seeded?.view?.asks?.map { ask -> ask.id },
            )
            assertEquals(1, seen.count { call -> call.path == "/api/v1/tasks/$parent" })
            val polled = api.todoList().todos.first { row -> row.id == parent }
            assertEquals(decisionT2, polled.ask?.askedAt)
            assertEquals(listOf("run:m1/s1@$runSince"), polled.view?.asks?.map { ask -> ask.id })
            assertEquals(CoreTaskNeedsKind.Question, polled.needs?.kind)
            assertEquals(2, seen.count { call -> call.path == "/api/v1/tasks/$parent" })
            // The leading run ask still cannot prove the secondary decision round, so the next poll confirms it again.
            val repeated = api.todoList().todos.first { row -> row.id == parent }
            assertEquals(decisionT2, repeated.ask?.askedAt)
            assertEquals(listOf("run:m1/s1@$runSince"), repeated.view?.asks?.map { ask -> ask.id })
            assertEquals(3, seen.count { call -> call.path == "/api/v1/tasks/$parent" })
        }
    }

    @Test fun modernSeenAtUndoKeepsPartOfAuthorityAndPromotedStepClearsStaleParentAndAsk() = runBlocking {
        val stepAsk = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        val modernSeenParent = "2026-12-31T04:05:00Z"
        val modernSeenStep = "2026-12-31T04:06:00Z"
        var phase = "seed"
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" && request.method == "GET" -> {
                    if (phase == "seed") {
                        json(parentViewDetail(listOf(stepAsk), manager = "m1"))
                    } else {
                        json(parentCoreDetail(manager = "m1"))
                    }
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    """{"task":${stepRow(
                        id = step,
                        partOf = if (phase == "modern") parent else null,
                        updatedAt = if (phase == "modern") "2026-12-31T04:10:00Z" else "2026-12-31T04:20:00Z",
                        manager = "m1",
                    )}}""",
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    val rows = when (phase) {
                        "modern" -> listOf(
                            parentRow(seenAt = modernSeenParent, manager = "m1"),
                            stepRow(
                                id = step,
                                partOf = parent,
                                updatedAt = "2026-12-31T04:10:00Z",
                                seenAt = modernSeenStep,
                                manager = "m1",
                            ),
                        )
                        else -> listOf(
                            // Got it / Undo legitimately clears `seen_at` on a current manager, and the promoted step
                            // omits `part_of`; this page carries no #39005 evidence of its own.
                            parentRow(manager = "m1"),
                            stepRow(id = step, partOf = null, updatedAt = "2026-12-31T04:20:00Z", manager = "m1"),
                        )
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            phase = "modern"
            val modern = api.todoList()
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                modern.todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            assertEquals(parent, modern.todos.first { row -> row.id == step }.partOf)
            // Undo clears seen_at on every m1 row so the page has no other #39005 evidence. The list still keeps the
            // known parent (an unevidenced omission proves nothing), and the manager keeps its detail part_of
            // authority because an unread transition is not rollback proof.
            phase = "undo"
            val undoTodos = api.todoList()
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                undoTodos.todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            // Undo cleared seen_at, so the bounded detail read confirming the mark keeps m1's part_of authority and
            // clears the promoted step's stale parent instead of treating its omission as an old-hub row.
            assertNull(undoTodos.todos.first { row -> row.id == step }.partOf)
            assertNull(api.todo(step)?.partOf)
            assertNull(api.todo(parent)?.view?.asks)
        }
    }

    @Test fun mixedModernListSeenAtUndoKeepsPartOfAuthorityAndPromotionClearsParentAndAsk() = runBlocking {
        val stepAsk = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        val modernSeenParent = "2026-12-31T04:05:00Z"
        val modernSeenStep = "2026-12-31T04:06:00Z"
        var phase = "seed"
        val pre38669Sibling =
            """{"id":"todo_sibling","title":"Sibling","phase":"needs_you","updated_at":"$updatedAt","origin":"conv_main","manager":"m1"}"""
        val otherModern =
            """{"id":"todo_other","title":"Other","phase":"working","updated_at":"$updatedAt","manager":"m2","seen_at":"$modernSeenParent"}"""
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" && request.method == "GET" -> {
                    if (phase == "seed") {
                        json(parentViewDetail(listOf(stepAsk), manager = "m1"))
                    } else {
                        json(parentCoreDetail(manager = "m1"))
                    }
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    """{"task":${stepRow(
                        id = step,
                        partOf = if (phase == "modern") parent else null,
                        updatedAt = if (phase == "modern") "2026-12-31T04:10:00Z" else "2026-12-31T04:20:00Z",
                        seenAt = modernSeenStep,
                        manager = "m1",
                    )}}""",
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    val rows = when (phase) {
                        "modern" -> listOf(
                            parentRow(seenAt = modernSeenParent, manager = "m1"),
                            stepRow(
                                id = step,
                                partOf = parent,
                                updatedAt = "2026-12-31T04:10:00Z",
                                seenAt = modernSeenStep,
                                manager = "m1",
                            ),
                        )
                        else -> listOf(
                            // m1's rows lost seen_at (Undo) while m2's row still carries evidence; m1's page-local
                            // evidence is empty so the list keeps the known parent without revoking detail authority.
                            parentRow(manager = "m1"),
                            stepRow(id = step, partOf = null, updatedAt = "2026-12-31T04:20:00Z", manager = "m1"),
                            pre38669Sibling,
                            otherModern,
                        )
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            phase = "modern"
            val modern = api.todoList()
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                modern.todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            assertEquals(parent, modern.todos.first { row -> row.id == step }.partOf)
            phase = "mixed"
            val mixed = api.todoList()
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                mixed.todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            // m2's evidence never authorizes m1's omitted part_of, and m1's seen_at Undo never revokes m1's detail
            // authority: the bounded detail confirming Undo treats the promoted step's omitted part_of as
            // authoritative and clears the stale parent, then the former parent's ask is evicted.
            assertNull(mixed.todos.first { row -> row.id == step }.partOf)
            assertNull(api.todo(step)?.partOf)
            assertNull(api.todo(parent)?.view?.asks)
        }
    }

    @Test fun pre38669DetailRevokesManagerPartOfAuthorityAndRollbackKeepsKnownParentUntilReProved() = runBlocking {
        val stepAsk = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        val modernSeen = "2026-12-31T04:05:00Z"
        var phase = "seed"
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" && request.method == "GET" -> {
                    if (phase == "seed") {
                        json(parentViewDetail(listOf(stepAsk), manager = "m1"))
                    } else {
                        json(parentCoreDetail(manager = "m1"))
                    }
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    """{"task":${stepRow(
                        id = step,
                        partOf = if (phase == "modern") parent else null,
                        updatedAt = when (phase) {
                            "modern" -> "2026-12-31T04:10:00Z"
                            "rollback" -> "2026-12-31T04:20:00Z"
                            else -> "2026-12-31T04:50:00Z"
                        },
                        seenAt = modernSeen,
                        manager = "m1",
                    )}}""",
                )
                route(request) == "/api/v1/tasks/todo_pre38669" -> json(
                    """{"task":{"id":"todo_pre38669","title":"Old","phase":"needs_you","updated_at":"$updatedAt","manager":"m1","ask":{"outcome":"decide","verdict":"Choose","asked_at":"$r1","question":"Continue?"}}}""",
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    val rows = when (phase) {
                        "modern" -> listOf(
                            parentRow(seenAt = modernSeen, manager = "m1"),
                            stepRow(
                                id = step,
                                partOf = parent,
                                updatedAt = "2026-12-31T04:10:00Z",
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                        )
                        "reproved" -> listOf(
                            parentRow(id = parent, seenAt = modernSeen, manager = "m1"),
                            stepRow(
                                id = step,
                                partOf = parent,
                                updatedAt = "2026-12-31T04:30:00Z",
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                        )
                        else -> listOf(
                            parentRow(manager = "m1"),
                            stepRow(id = step, partOf = null, updatedAt = "2026-12-31T04:20:00Z", manager = "m1"),
                        )
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            phase = "modern"
            val modern = api.todoList()
            assertEquals(parent, modern.todos.first { row -> row.id == step }.partOf)
            // A positive pre-#38669 old-channel signal (an explicit ask object omitting ask_pending and needs)
            // revokes m1's detail part_of authority.
            assertEquals("todo_pre38669", api.todo("todo_pre38669")?.id)
            phase = "rollback"
            val rolledBack = api.todoList()
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                rolledBack.todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            assertEquals(parent, rolledBack.todos.first { row -> row.id == step }.partOf)
            // While authority is revoked, an omitted part_of on the direct detail proves nothing: the known parent
            // and the live former-parent ask stay.
            assertEquals(parent, api.todo(step)?.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todo(parent)?.view?.asks?.map { ask -> ask.id },
            )
            // A current #39005 list re-proves m1's authority; the bounded detail for the promoted step then treats
            // its omitted part_of as authoritative, clearing the stale parent and its ask.
            phase = "reproved"
            assertNull(api.todoList().todos.first { row -> row.id == step }.partOf)
            assertNull(api.todo(step)?.partOf)
            assertNull(api.todo(parent)?.view?.asks)
        }
    }

    @Test fun legacyFallbackAndLegacyHistoryRevokeManagerPartOfAuthority() = runBlocking {
        val stepAsk = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        val modernSeen = "2026-12-31T04:05:00Z"
        var phase = "seed"
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" && request.method == "GET" -> {
                    if (phase == "seed") {
                        json(parentViewDetail(listOf(stepAsk), manager = "m1"))
                    } else {
                        json(parentCoreDetail(manager = "m1"))
                    }
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    """{"task":${stepRow(id = step, partOf = if (phase == "legacy") null else parent, updatedAt = r2, manager = "m1")}}""",
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> if (phase == "legacy") {
                    json("""{"tasks":[]}""")
                } else {
                    json("""{"tasks":[]}""", ownerRows = true)
                }
                route(request) == "/api/v1/tasks" -> if (phase == "legacy") {
                    // No owner-rows header: the N-1 manager ignores owner_rows and the client falls back to /todos.
                    json("""{"tasks":[]}""")
                } else {
                    val rows = listOf(
                        parentRow(seenAt = modernSeen, manager = "m1"),
                        stepRow(
                            id = step,
                            partOf = parent,
                            updatedAt = "2026-12-31T04:10:00Z",
                            seenAt = modernSeen,
                            manager = "m1",
                        ),
                    )
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/todos" -> json("""{"todos":[]}""")
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            phase = "modern"
            val modern = api.todoList()
            assertEquals(parent, modern.todos.first { row -> row.id == step }.partOf)
            // UseLegacy clears manager #39005 evidence: a direct step detail omitting part_of keeps the known parent.
            phase = "legacy"
            api.todoList()
            assertEquals(parent, api.todo(step)?.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todo(parent)?.view?.asks?.map { ask -> ask.id },
            )
            // Re-prove #39005, then a manager-scoped legacy history cursor revokes that manager's authority.
            phase = "modern"
            assertEquals(parent, api.todoList().todos.first { row -> row.id == step }.partOf)
            phase = "legacy"
            api.todoHistory(TodoHistoryCursor(manager = "m1", cursor = "c1"))
            assertEquals(parent, api.todo(step)?.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todo(parent)?.view?.asks?.map { ask -> ask.id },
            )
        }
    }

    @Test fun featureShrinkAndRosterChangesRevokeManagerPartOfAuthority() = runBlocking {
        val stepAsk = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        val modernSeen = "2026-12-31T04:05:00Z"
        var phase = "seed"
        AssistantManagerChoice.noteRoster(
            ManagerRoster(
                managers = listOf(HubManager(id = "m1", moduleFeatures = setOf("personal_todos"))),
                defaultId = "m1",
            ),
        )
        val features = MutableStateFlow(setOf("tasks_contracts_v1"))
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" && request.method == "GET" -> {
                    if (phase == "seed") {
                        json(parentViewDetail(listOf(stepAsk), manager = "m1"))
                    } else {
                        json(parentCoreDetail(manager = "m1"))
                    }
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    """{"task":${stepRow(id = step, partOf = if (phase == "modern") parent else null, updatedAt = r2, manager = "m1")}}""",
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    val rows = listOf(
                        parentRow(seenAt = modernSeen, manager = "m1"),
                        stepRow(
                            id = step,
                            partOf = parent,
                            updatedAt = "2026-12-31T04:10:00Z",
                            seenAt = modernSeen,
                            manager = "m1",
                        ),
                    )
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it, features)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            phase = "modern"
            assertEquals(parent, api.todoList().todos.first { row -> row.id == step }.partOf)
            // Shrinking hello features (tasks_contracts_v1 disappears) clears manager #39005 evidence.
            features.value = emptySet()
            phase = "revoked"
            assertEquals(parent, api.todo(step)?.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todo(parent)?.view?.asks?.map { ask -> ask.id },
            )
            // Restoring the feature and re-proving #39005, then changing m1's roster module_features revokes m1.
            features.value = setOf("tasks_contracts_v1")
            phase = "modern"
            assertEquals(parent, api.todoList().todos.first { row -> row.id == step }.partOf)
            AssistantManagerChoice.noteRoster(
                ManagerRoster(
                    managers = listOf(HubManager(id = "m1", moduleFeatures = setOf("other_modules"))),
                    defaultId = "m1",
                ),
            )
            phase = "revoked"
            assertEquals(parent, api.todo(step)?.partOf)
            // Re-prove #39005, then removing m1 from the roster revokes m1 as well.
            phase = "modern"
            assertEquals(parent, api.todoList().todos.first { row -> row.id == step }.partOf)
            AssistantManagerChoice.noteRoster(ManagerRoster(managers = emptyList(), defaultId = "m1"))
            phase = "revoked"
            assertEquals(parent, api.todo(step)?.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todo(parent)?.view?.asks?.map { ask -> ask.id },
            )
        }
    }

    @Test fun asklessNeedsYouInterruptionsDoNotRevokePartOfAuthorityAndPromotionStillClearsParent() = runBlocking {
        val stepAsk = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        var phase = "seed"
        val asklessRow =
            """{"id":"todo_askless","title":"Askless","phase":"needs_you","updated_at":"$updatedAt","origin":"conv_main","manager":"m1"}"""
        val stepPartDetail =
            """{"id":"$step","manager":"m1","title":"Step","phase":"needs_you","updated_at":"2026-12-31T04:10:00Z","part_of":"$parent"}"""
        val promotedDetail =
            """{"id":"$step","manager":"m1","title":"Step","phase":"needs_you","updated_at":"2026-12-31T04:20:00Z","ask_pending":false,"needs":{"kind":"decision","since":"$r1"}}"""
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" && request.method == "GET" -> {
                    if (phase == "seed") {
                        json(parentViewDetail(listOf(stepAsk), manager = "m1"))
                    } else {
                        json(parentCoreDetail(manager = "m1"))
                    }
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    """{"task":${if (phase == "promoted") promotedDetail else stepPartDetail}}""",
                )
                route(request) == "/api/v1/tasks/todo_askless" -> json("""{"task":$asklessRow}""")
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    val rows = listOf(
                        parentRow(manager = "m1"),
                        stepRow(
                            id = step,
                            partOf = parent,
                            needs = null,
                            updatedAt = "2026-12-31T04:10:00Z",
                            manager = "m1",
                        ),
                        asklessRow,
                    )
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            // A modern no-ask Needs-you detail with a non-empty part_of proves m1's #39005 detail authority.
            phase = "askless"
            assertEquals(parent, api.todo(step)?.partOf)
            // A modern no-ask Needs-you list row and detail row without ask fields or part_of must not revoke m1.
            val listed = api.todoList()
            assertEquals(parent, listed.todos.first { row -> row.id == step }.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                listed.todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            assertEquals("todo_askless", api.todo("todo_askless")?.id)
            // Because m1 retains authority, a promoted step omitting part_of still clears the stale parent and
            // withdraws the former parent's live step ask.
            phase = "promoted"
            assertNull(api.todo(step)?.partOf)
            assertNull(api.todo(parent)?.view?.asks)
        }
    }

    @Test fun laterCursorPageSeenAtUndoDoesNotRevokePartOfAuthorityOrLeakEvidence() = runBlocking {
        val stepAsk = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        val modernSeenParent = "2026-12-31T04:05:00Z"
        val modernSeenStep = "2026-12-31T04:06:00Z"
        var phase = "seed"
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" && request.method == "GET" -> {
                    if (phase == "seed") {
                        json(parentViewDetail(listOf(stepAsk), manager = "m1"))
                    } else {
                        json(parentCoreDetail(manager = "m1"))
                    }
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    """{"task":${stepRow(
                        id = step,
                        partOf = null,
                        updatedAt = "2026-12-31T04:30:00Z",
                        seenAt = modernSeenStep,
                        manager = "m1",
                    )}}""",
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> when (request.requestUrl?.queryParameter("cursor")) {
                    null -> {
                        val rows = listOf(
                            parentRow(seenAt = modernSeenParent, manager = "m1"),
                            stepRow(
                                id = step,
                                partOf = parent,
                                updatedAt = "2026-12-31T04:10:00Z",
                                seenAt = modernSeenStep,
                                manager = "m1",
                            ),
                        )
                        json(
                            """{"tasks":[${rows.joinToString(",")}],"next_cursor":"page2"}""",
                            ownerRows = true,
                        )
                    }
                    "page2" -> {
                        // Got it / Undo on the later cursor page clears seen_at; this page has no #39005 evidence.
                        val rows = listOf(
                            parentRow(manager = "m1"),
                            stepRow(
                                id = step,
                                partOf = null,
                                updatedAt = "2026-12-31T04:20:00Z",
                                manager = "m1",
                            ),
                        )
                        json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                    }
                    else -> error(404, "unexpected_cursor", request.path.orEmpty())
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            phase = "undo"
            val listed = api.todoList()
            // Page 1's evidence is response-local and must not authorize page 2's omitted part_of, so the list keeps
            // the known parent and live step ask. Page 2's cleared seen_at is not rollback proof either, so m1 keeps
            // its detail part_of authority and the later promoted step detail clears the parent and evicts the ask.
            assertEquals(parent, listed.todos.first { row -> row.id == step }.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                listed.todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            assertNull(api.todo(step)?.partOf)
            assertNull(api.todo(parent)?.view?.asks)
        }
    }

    @Test fun activePageEvidenceDoesNotLeakToClosedPageRollbackOmission() = runBlocking {
        val modernSeen = "2026-12-31T04:05:00Z"
        val closedChild = "todo_closed_child"
        var poll = 0
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks" && isClosed(request) -> {
                    val rows = if (poll == 1) {
                        listOf(
                            """{"id":"$closedChild","title":"Closed child","phase":"done","done_at":"2026-12-31T04:05:00Z","updated_at":"2026-12-31T04:10:00Z","manager":"m1","part_of":"$parent"}""",
                        )
                    } else {
                        listOf(
                            """{"id":"$closedChild","title":"Closed child","phase":"done","done_at":"2026-12-31T04:05:00Z","updated_at":"2026-12-31T04:30:00Z","manager":"m1"}""",
                        )
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/tasks" -> {
                    poll++
                    val rows = if (poll == 1) {
                        listOf(
                            stepRow(
                                id = step,
                                partOf = parent,
                                updatedAt = "2026-12-31T04:10:00Z",
                                manager = "m1",
                            ),
                        )
                    } else {
                        listOf(
                            stepRow(
                                id = step,
                                partOf = parent,
                                updatedAt = "2026-12-31T04:20:00Z",
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                        )
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            val seeded = api.todoList()
            assertEquals(parent, seeded.todos.first { row -> row.id == closedChild }.partOf)
            // The active page carries m1 seen_at/part_of evidence while the closed page drops both fields and its
            // child omits part_of. Active-page evidence must not authorize the closed page's omission.
            val rolledBack = api.todoList()
            assertEquals(parent, rolledBack.todos.first { row -> row.id == step }.partOf)
            assertEquals(parent, rolledBack.todos.first { row -> row.id == closedChild }.partOf)
        }
    }

    @Test fun reusedActivePageOn304DoesNotRestoreRolledBackManagerPartOfAuthority() = runBlocking {
        val stepAsk = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        val modernSeen = "2026-12-31T04:05:00Z"
        var phase = "seed"
        var listCalls = 0
        val waitDetail =
            """{"id":"$step","manager":"m1","title":"Step","phase":"needs_you","updated_at":"2026-12-31T04:20:00Z","ask_pending":false,"needs":{"kind":"decision","since":"$r1"}}"""
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/revision" -> json("""{"revision":"r2"}""")
                route(request) == "/api/v1/tasks/$parent" && request.method == "GET" -> {
                    if (phase == "seed") {
                        json(parentViewDetail(listOf(stepAsk), manager = "m1"))
                    } else {
                        json(parentCoreDetail(manager = "m1"))
                    }
                }
                route(request) == "/api/v1/tasks/$step" -> json("""{"task":$waitDetail}""")
                route(request) == "/api/v1/tasks/todo_pre38669" -> json(
                    """{"task":{"id":"todo_pre38669","title":"Old","phase":"needs_you","updated_at":"$updatedAt","manager":"m1","ask":{"outcome":"decide","verdict":"Choose","asked_at":"$r1","question":"Continue?"}}}""",
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    listCalls++
                    if (listCalls == 1) {
                        val rows = listOf(
                            parentRow(seenAt = modernSeen, manager = "m1"),
                            stepRow(
                                id = step,
                                partOf = parent,
                                updatedAt = "2026-12-31T04:10:00Z",
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                        )
                        json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                            .setHeader("ETag", "\"active\"")
                            .setHeader(TASKS_REVISION_HEADER, "r1")
                    } else {
                        json("", 304, ownerRows = true).setHeader(TASKS_REVISION_HEADER, "r2")
                    }
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            phase = "modern"
            val modern = api.todoList()
            assertEquals(parent, modern.todos.first { row -> row.id == step }.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                modern.todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            // An explicit pre-#38669 ask detail revokes m1's detail authority before the 304-reused page.
            assertEquals("todo_pre38669", api.todo("todo_pre38669")?.id)
            val reused = api.todoList()
            assertEquals(parent, reused.todos.first { row -> row.id == step }.partOf)
            // The 304-reused page still carries m1 evidence, but old cache rows must not re-grant detail authority;
            // an omitted part_of on a later detail keeps the known parent and live step ask.
            assertEquals(parent, api.todo(step)?.partOf)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todo(parent)?.view?.asks?.map { ask -> ask.id },
            )
        }
    }

    @Test fun pre38669AskDetailRevokesAskFieldObservationAndKeepsStepAsksUntilModernReturn() = runBlocking {
        val stepAsk = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        val runStep = "todo_step_run"
        val retryStep = "todo_step_retry"
        val runAsk = ownerAskJson("step:$runStep/run:m1/$runStep@$r1", "question", r1, home = "run")
        val retryAsk = ownerAskJson("step:$retryStep/todo:retry@$r1", "retry", r1)
        val askIds = listOf(
            "step:$step/todo:decision@$r1",
            "step:$runStep/run:m1/$runStep@$r1",
            "step:$retryStep/todo:retry@$r1",
        )
        val modernSeen = "2026-12-31T04:05:00Z"
        val rollbackAt = "2026-12-31T05:30:00Z"
        val runNeeds = """{"kind":"question","since":"$r1"}"""
        val retryNeeds = """{"kind":"retry","since":"$r1"}"""
        var phase = "seed"
        fun oldParentRow() =
            """{"id":"$parent","title":"Parent","phase":"needs_you","updated_at":"$updatedAt","origin":"conv_main","manager":"m1"}"""
        fun oldStepDetail(id: String) =
            """{"task":{"id":"$id","manager":"m1","title":"Step","phase":"needs_you","updated_at":"$rollbackAt","ask":{"outcome":"decide","verdict":"Choose","asked_at":"$r1","question":"Continue?"}}}"""
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> {
                    if (phase == "seed") {
                        json(parentViewDetail(listOf(stepAsk, runAsk, retryAsk), manager = "m1"))
                    } else {
                        json(parentCoreDetail(manager = "m1"))
                    }
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    when (phase) {
                        "rollback" -> oldStepDetail(step)
                        "recovered" -> """{"task":{"id":"$step","manager":"m1","title":"Step","phase":"done","updated_at":"2027-01-01T00:00:00Z","part_of":"$parent","done_at":"$r2","needs":null,"ask_pending":false}}"""
                        else -> """{"task":${stepRow(id = step, partOf = parent, updatedAt = "2026-12-31T04:20:00Z", manager = "m1")}}"""
                    },
                )
                route(request) == "/api/v1/tasks/$runStep" -> json(
                    when (phase) {
                        "rollback" -> oldStepDetail(runStep)
                        "recovered" -> """{"task":{"id":"$runStep","manager":"m1","title":"Step","phase":"needs_you","updated_at":"2027-01-01T00:00:00Z","part_of":"$parent","ask_pending":false,"needs":{"kind":"decision","since":"$r1"}}}"""
                        else -> """{"task":${stepRow(id = runStep, partOf = parent, needs = runNeeds, askPending = null, updatedAt = "2026-12-31T04:20:00Z", manager = "m1")}}"""
                    },
                )
                route(request) == "/api/v1/tasks/$retryStep" -> json(
                    when (phase) {
                        "rollback" -> oldStepDetail(retryStep)
                        "recovered" -> """{"task":{"id":"$retryStep","manager":"m1","title":"Step","phase":"needs_you","updated_at":"2027-01-01T00:00:00Z","part_of":"$parent","ask_pending":true,"needs":{"kind":"verify","since":"$r1"}}}"""
                        else -> """{"task":${stepRow(id = retryStep, partOf = parent, needs = retryNeeds, askPending = null, updatedAt = "2026-12-31T04:20:00Z", manager = "m1")}}"""
                    },
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    val rows = when (phase) {
                        "modern" -> listOf(
                            parentRow(seenAt = modernSeen, manager = "m1"),
                            stepRow(id = step, partOf = parent, updatedAt = "2026-12-31T04:10:00Z", seenAt = modernSeen, manager = "m1"),
                            stepRow(
                                id = runStep,
                                partOf = parent,
                                needs = runNeeds,
                                askPending = null,
                                updatedAt = "2026-12-31T04:10:00Z",
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                            stepRow(
                                id = retryStep,
                                partOf = parent,
                                needs = retryNeeds,
                                askPending = null,
                                updatedAt = "2026-12-31T04:10:00Z",
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                        )
                        "rollback" -> listOf(
                            oldParentRow(),
                            stepRow(id = step, partOf = null, needs = null, askPending = null, updatedAt = rollbackAt, manager = "m1"),
                            stepRow(id = runStep, partOf = null, needs = null, askPending = null, updatedAt = rollbackAt, manager = "m1"),
                            stepRow(id = retryStep, partOf = null, needs = null, askPending = null, updatedAt = rollbackAt, manager = "m1"),
                        )
                        "resolved" -> listOf(
                            parentRow(seenAt = modernSeen, manager = "m1"),
                            stepRow(
                                id = step,
                                partOf = parent,
                                phase = "done",
                                needs = null,
                                askPending = null,
                                doneAt = r2,
                                updatedAt = "2027-01-01T00:00:00Z",
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                            stepRow(
                                id = runStep,
                                partOf = parent,
                                needs = """{"kind":"decision","since":"$r1"}""",
                                askPending = false,
                                updatedAt = "2027-01-01T00:00:00Z",
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                            stepRow(
                                id = retryStep,
                                partOf = parent,
                                needs = """{"kind":"decision","since":"$r1"}""",
                                askPending = false,
                                updatedAt = "2027-01-01T00:00:00Z",
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                        )
                        else -> emptyList()
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(3, api.todo(parent)?.view?.asks?.size)
            phase = "modern"
            val modern = api.todoList()
            assertEquals(askIds, modern.todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id })
            phase = "rollback"
            assertEquals(step, api.todo(step)?.id)
            assertEquals(runStep, api.todo(runStep)?.id)
            assertEquals(retryStep, api.todo(retryStep)?.id)
            val rolledBack = api.todoList()
            assertEquals(askIds, rolledBack.todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id })
            assertEquals(askIds, api.todo(parent)?.view?.asks?.map { ask -> ask.id })
            phase = "recovered"
            assertEquals(step, api.todo(step)?.id)
            assertEquals(runStep, api.todo(runStep)?.id)
            assertEquals(retryStep, api.todo(retryStep)?.id)
            assertNull(api.todo(parent)?.view?.asks)
        }
    }

    @Test fun managerRollbackSignalsRevokeAskFieldObservationForLaterOldStepDetail() = runBlocking {
        val stepAsk = ownerAskJson("step:$step/todo:decision@$r1", "decision", r1)
        val modernSeen = "2026-12-31T04:05:00Z"
        AssistantManagerChoice.noteRoster(
            ManagerRoster(
                managers = listOf(HubManager(id = "m1", moduleFeatures = setOf("personal_todos"))),
                defaultId = "m1",
            ),
        )
        val features = MutableStateFlow(setOf("tasks_contracts_v1"))
        var phase = "seed"
        var listStamp = "2026-12-31T04:10:00Z"
        var detailStamp = "2026-12-31T05:00:00Z"
        var legacy = false
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> {
                    if (phase == "seed") {
                        json(parentViewDetail(listOf(stepAsk), manager = "m1"))
                    } else {
                        json(parentCoreDetail(manager = "m1"))
                    }
                }
                route(request) == "/api/v1/tasks/$step" -> json(
                    if (phase == "old") {
                        """{"task":{"id":"$step","manager":"m1","title":"Step","phase":"needs_you","updated_at":"$detailStamp"}}"""
                    } else {
                        """{"task":${stepRow(id = step, partOf = parent, updatedAt = listStamp, manager = "m1")}}"""
                    },
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> if (legacy) {
                    json("""{"tasks":[]}""")
                } else {
                    json("""{"tasks":[]}""", ownerRows = true)
                }
                route(request) == "/api/v1/tasks" -> if (legacy) {
                    json("""{"tasks":[]}""")
                } else {
                    val rows = listOf(
                        parentRow(seenAt = modernSeen, manager = "m1"),
                        stepRow(
                            id = step,
                            partOf = parent,
                            updatedAt = listStamp,
                            seenAt = modernSeen,
                            manager = "m1",
                        ),
                    )
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/todos" -> json("""{"todos":[]}""")
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it, features)
            assertEquals(1, api.todo(parent)?.view?.asks?.size)
            phase = "modern"
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todoList().todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            // Feature shrink clears m1's ask-field observation; an older askless step detail then stays non-modern.
            features.value = emptySet()
            phase = "old"
            detailStamp = "2026-12-31T05:00:00Z"
            assertEquals(step, api.todo(step)?.id)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todo(parent)?.view?.asks?.map { ask -> ask.id },
            )
            features.value = setOf("tasks_contracts_v1")
            phase = "modern"
            listStamp = "2026-12-31T05:10:00Z"
            api.todoList()
            // Roster module_features change forgets m1's ask-field observation too.
            AssistantManagerChoice.noteRoster(
                ManagerRoster(
                    managers = listOf(HubManager(id = "m1", moduleFeatures = setOf("other_modules"))),
                    defaultId = "m1",
                ),
            )
            phase = "old"
            detailStamp = "2026-12-31T06:00:00Z"
            assertEquals(step, api.todo(step)?.id)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todo(parent)?.view?.asks?.map { ask -> ask.id },
            )
            phase = "modern"
            listStamp = "2026-12-31T06:10:00Z"
            api.todoList()
            // Legacy fallback clears the manager ask-field observation as well.
            legacy = true
            phase = "legacy"
            api.todoList()
            phase = "old"
            detailStamp = "2026-12-31T07:00:00Z"
            assertEquals(step, api.todo(step)?.id)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todo(parent)?.view?.asks?.map { ask -> ask.id },
            )
            // Removing m1 from the roster forgets its ask-field observation as well.
            legacy = false
            AssistantManagerChoice.noteRoster(
                ManagerRoster(
                    managers = listOf(HubManager(id = "m1", moduleFeatures = setOf("personal_todos"))),
                    defaultId = "m1",
                ),
            )
            phase = "modern"
            listStamp = "2026-12-31T07:10:00Z"
            api.todoList()
            AssistantManagerChoice.noteRoster(
                ManagerRoster(
                    managers = listOf(HubManager(id = "m2", moduleFeatures = setOf("personal_todos"))),
                    defaultId = "m2",
                ),
            )
            phase = "old"
            detailStamp = "2026-12-31T08:00:00Z"
            assertEquals(step, api.todo(step)?.id)
            assertEquals(
                listOf("step:$step/todo:decision@$r1"),
                api.todo(parent)?.view?.asks?.map { ask -> ask.id },
            )
        }
    }

    @Test fun omittedNeedsWithdrawsStepAsksAndUnknownLeadingKindKeepsRunAsk() = runBlocking {
        val runStep = step
        val retryStep = step2
        val runAsk = ownerAskJson("step:$runStep/run:m1/$runStep@$r1", "question", r1, home = "run")
        val retryAsk = ownerAskJson("step:$retryStep/todo:retry@$r1", "retry", r1)
        val askIds = listOf(
            "step:$runStep/run:m1/$runStep@$r1",
            "step:$retryStep/todo:retry@$r1",
        )
        val modernSeen = "2026-12-31T04:05:00Z"
        var phase = "seed"
        var stamp = "2026-12-31T05:10:00Z"
        fun nextStamp(index: Int): String = "2026-12-31T${(5 + index / 60)}:${(index % 60).toString().padStart(2, '0')}:00Z"
        var stepTick = 10
        fun bumpStep(): String {
            stepTick++
            return nextStamp(stepTick)
        }
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> {
                    if (phase == "seed") {
                        json(parentViewDetail(listOf(runAsk, retryAsk), manager = "m1"))
                    } else {
                        json(parentCoreDetail(manager = "m1"))
                    }
                }
                route(request) == "/api/v1/tasks/$runStep" || route(request) == "/api/v1/tasks/$retryStep" -> {
                    val id = if (route(request) == "/api/v1/tasks/$runStep") runStep else retryStep
                    val detail = when (phase) {
                        "detailOmittedNull" -> """{"task":{"id":"$id","manager":"m1","title":"Step","phase":"needs_you","updated_at":"$stamp","part_of":"$parent"}}"""
                        "detailOmittedFalse" -> """{"task":{"id":"$id","manager":"m1","title":"Step","phase":"needs_you","updated_at":"$stamp","part_of":"$parent","ask_pending":false}}"""
                        "detailUnknownNull" -> """{"task":{"id":"$id","manager":"m1","title":"Step","phase":"needs_you","updated_at":"$stamp","part_of":"$parent","needs":{"kind":"future_ask","since":"$r1"}}}"""
                        "detailUnknownFalse" -> """{"task":{"id":"$id","manager":"m1","title":"Step","phase":"needs_you","updated_at":"$stamp","part_of":"$parent","ask_pending":false,"needs":{"kind":"future_ask","since":"$r1"}}}"""
                        else -> """{"task":${stepRow(
                            id = id,
                            partOf = parent,
                            needs = """{"kind":"${if (id == runStep) "question" else "retry"}","since":"$r1"}""",
                            askPending = null,
                            updatedAt = stamp,
                            manager = "m1",
                        )}}"""
                    }
                    json(detail)
                }
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    val rows = when (phase) {
                        "modern" -> listOf(
                            parentRow(seenAt = modernSeen, manager = "m1"),
                            stepRow(
                                id = runStep,
                                partOf = parent,
                                needs = """{"kind":"question","since":"$r1"}""",
                                askPending = null,
                                updatedAt = stamp,
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                            stepRow(
                                id = retryStep,
                                partOf = parent,
                                needs = """{"kind":"retry","since":"$r1"}""",
                                askPending = null,
                                updatedAt = stamp,
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                        )
                        // The wire omits `ask_pending:false` along with `needs` on a modern Needs-you row.
                        "omittedNull" -> listOf(
                            parentRow(seenAt = modernSeen, manager = "m1"),
                            stepRow(
                                id = runStep,
                                partOf = parent,
                                needs = null,
                                askPending = null,
                                updatedAt = stamp,
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                            stepRow(
                                id = retryStep,
                                partOf = parent,
                                needs = null,
                                askPending = null,
                                updatedAt = stamp,
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                        )
                        "omittedFalse" -> listOf(
                            parentRow(seenAt = modernSeen, manager = "m1"),
                            stepRow(
                                id = runStep,
                                partOf = parent,
                                needs = null,
                                askPending = false,
                                updatedAt = stamp,
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                            stepRow(
                                id = retryStep,
                                partOf = parent,
                                needs = null,
                                askPending = false,
                                updatedAt = stamp,
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                        )
                        "unknownNull" -> listOf(
                            parentRow(seenAt = modernSeen, manager = "m1"),
                            stepRow(
                                id = runStep,
                                partOf = parent,
                                needs = """{"kind":"future_ask","since":"$r1"}""",
                                askPending = null,
                                updatedAt = stamp,
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                            stepRow(
                                id = retryStep,
                                partOf = parent,
                                needs = """{"kind":"future_ask","since":"$r1"}""",
                                askPending = null,
                                updatedAt = stamp,
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                        )
                        "unknownFalse" -> listOf(
                            parentRow(seenAt = modernSeen, manager = "m1"),
                            stepRow(
                                id = runStep,
                                partOf = parent,
                                needs = """{"kind":"future_ask","since":"$r1"}""",
                                askPending = false,
                                updatedAt = stamp,
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                            stepRow(
                                id = retryStep,
                                partOf = parent,
                                needs = """{"kind":"future_ask","since":"$r1"}""",
                                askPending = false,
                                updatedAt = stamp,
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                        )
                        else -> emptyList()
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            suspend fun restoreViewAndModern() {
                phase = "seed"
                assertEquals(2, api.todo(parent)?.view?.asks?.size)
                phase = "modern"
                stamp = bumpStep()
                assertEquals(askIds, api.todoList().todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id })
            }
            restoreViewAndModern()
            // (a) Modern Needs-you rows omitting `needs` and `ask_pending` (wire omits `ask_pending:false` as well)
            // or carrying `ask_pending:false` withdraw stale run and retry asks immediately.
            phase = "omittedNull"
            stamp = bumpStep()
            assertNull(api.todoList().todos.first { row -> row.id == parent }.view?.asks)
            restoreViewAndModern()
            phase = "omittedFalse"
            stamp = bumpStep()
            assertNull(api.todoList().todos.first { row -> row.id == parent }.view?.asks)
            restoreViewAndModern()
            // (b) An explicit unknown leading need kind keeps the live run ask under both omitted and false
            // `ask_pending`, while the retry ask still requires a leading retry.
            phase = "unknownNull"
            stamp = bumpStep()
            assertEquals(
                listOf("step:$runStep/run:m1/$runStep@$r1"),
                api.todoList().todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            restoreViewAndModern()
            phase = "unknownFalse"
            stamp = bumpStep()
            assertEquals(
                listOf("step:$runStep/run:m1/$runStep@$r1"),
                api.todoList().todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            restoreViewAndModern()
            // Detail reads apply the same contract: omitted `needs` and `ask_pending` withdraw both asks;
            // an explicit unknown kind keeps only the run ask under both omitted and false `ask_pending`.
            phase = "detailUnknownNull"
            stamp = bumpStep()
            assertEquals(runStep, api.todo(runStep)?.id)
            assertEquals(retryStep, api.todo(retryStep)?.id)
            assertEquals(
                listOf("step:$runStep/run:m1/$runStep@$r1"),
                api.todo(parent)?.view?.asks?.map { ask -> ask.id },
            )
            restoreViewAndModern()
            phase = "detailUnknownFalse"
            stamp = bumpStep()
            assertEquals(runStep, api.todo(runStep)?.id)
            assertEquals(retryStep, api.todo(retryStep)?.id)
            assertEquals(
                listOf("step:$runStep/run:m1/$runStep@$r1"),
                api.todo(parent)?.view?.asks?.map { ask -> ask.id },
            )
            restoreViewAndModern()
            phase = "detailOmittedNull"
            stamp = bumpStep()
            assertEquals(runStep, api.todo(runStep)?.id)
            assertEquals(retryStep, api.todo(retryStep)?.id)
            assertNull(api.todo(parent)?.view?.asks)
            restoreViewAndModern()
            phase = "detailOmittedFalse"
            stamp = bumpStep()
            assertEquals(runStep, api.todo(runStep)?.id)
            assertEquals(retryStep, api.todo(retryStep)?.id)
            assertNull(api.todo(parent)?.view?.asks)
        }
    }

    @Test fun pre38669MissingStepDetailClearsSameManagerLocalStepStatesButNotOtherManagers() = runBlocking {
        val stepA = "todo_step_a"
        val stepB = "todo_step_b"
        val stepC = "todo_step_c"
        val askAId = "step:$stepA/todo:decision@$r1"
        val askBId = "step:$stepB/todo:decision@$r1"
        val askCId = "step:$stepC/todo:decision@$r1"
        val askA = ownerAskJson(askAId, "decision", r1)
        val askB = ownerAskJson(askBId, "decision", r1)
        val askC = ownerAskJson(askCId, "decision", r1)
        val listStamp = "2026-12-31T05:40:00Z"
        fun oldParent(id: String, manager: String) =
            """{"id":"$id","title":"Parent","phase":"needs_you","updated_at":"$listStamp","origin":"conv_main","manager":"$manager"}"""
        fun retryStepDetail(id: String, manager: String, parentId: String) =
            """{"task":{"id":"$id","manager":"$manager","title":"Step","phase":"needs_you","updated_at":"2026-12-31T05:10:00Z","part_of":"$parentId","needs":{"kind":"retry","since":"$r1"},"ask_pending":false}}"""
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> json(parentViewDetail(listOf(askA, askB), manager = "m1"))
                route(request) == "/api/v1/tasks/$parentB" ->
                    json(parentViewDetail(listOf(askC), id = parentB, manager = "m2"))
                route(request) == "/api/v1/tasks/$stepA" -> json(
                    """{"task":{"id":"$stepA","manager":"m1","title":"Step","phase":"needs_you","updated_at":"2026-12-31T05:30:00Z","ask":{"outcome":"decide","verdict":"Choose","asked_at":"$r1","question":"Continue?"}}}""",
                )
                route(request) == "/api/v1/tasks/$stepB" -> json(retryStepDetail(stepB, "m1", parent))
                route(request) == "/api/v1/tasks/$stepC" -> json(retryStepDetail(stepC, "m2", parentB))
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> json(
                    """{"tasks":[${oldParent(parent, "m1")},${oldParent(parentB, "m2")}]}""",
                    ownerRows = true,
                )
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(2, api.todo(parent)?.view?.asks?.size)
            assertEquals(1, api.todo(parentB)?.view?.asks?.size)
            assertEquals(stepB, api.todo(stepB)?.id)
            assertEquals(stepC, api.todo(stepC)?.id)
            val rows = api.todoList().todos
            val parentAsks = rows.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id }
            assertEquals(listOf(askAId, askBId), parentAsks)
            // The same pre-#38669 revocation must not clear another manager's local step state.
            assertNull(rows.first { row -> row.id == parentB }.view?.asks)
        }
    }

    @Test fun freshModernManagerEvidenceReArmsOmittedStepAskFieldsAfterRollback() = runBlocking {
        val stepAskId = "step:$step/todo:decision@$r1"
        val stepAsk = ownerAskJson(stepAskId, "decision", r1)
        val modernSeen = "2026-12-31T04:05:00Z"
        var phase = "seed"
        fun oldParentRow(stamp: String) =
            """{"id":"$parent","title":"Parent","phase":"needs_you","updated_at":"$stamp","origin":"conv_main","manager":"m1"}"""
        val recoveredParent =
            """{"id":"$parent","title":"Parent","phase":"needs_you","updated_at":"2026-12-31T06:20:00Z","origin":"conv_main","seen_at":"$modernSeen","manager":"m1"}"""
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> json(
                    if (phase == "seed") {
                        parentViewDetail(listOf(stepAsk), manager = "m1")
                    } else {
                        parentCoreDetail(manager = "m1")
                    },
                )
                route(request) == "/api/v1/tasks/todo_pre38669" -> json(
                    """{"task":{"id":"todo_pre38669","manager":"m1","title":"Old","phase":"needs_you","updated_at":"$updatedAt","ask":{"outcome":"decide","verdict":"Choose","asked_at":"$r1","question":"Continue?"}}}""",
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    val rows = when (phase) {
                        "modern" -> listOf(
                            parentRow(seenAt = modernSeen, manager = "m1"),
                            stepRow(
                                id = step,
                                partOf = parent,
                                needs = """{"kind":"decision","since":"$r1"}""",
                                askPending = false,
                                updatedAt = "2026-12-31T04:10:00Z",
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                        )
                        "rollback" -> listOf(
                            oldParentRow("2026-12-31T05:40:00Z"),
                            stepRow(
                                id = step,
                                partOf = null,
                                needs = null,
                                askPending = null,
                                updatedAt = "2026-12-31T05:40:00Z",
                                manager = "m1",
                            ),
                        )
                        "oldFresh" -> listOf(
                            oldParentRow("2026-12-31T06:00:00Z"),
                            stepRow(
                                id = step,
                                partOf = null,
                                needs = null,
                                askPending = null,
                                updatedAt = "2026-12-31T06:00:00Z",
                                manager = "m1",
                            ),
                        )
                        "recovered" -> listOf(
                            recoveredParent,
                            stepRow(
                                id = step,
                                partOf = parent,
                                needs = null,
                                askPending = null,
                                updatedAt = "2026-12-31T06:20:00Z",
                                seenAt = modernSeen,
                                manager = "m1",
                            ),
                        )
                        else -> emptyList()
                    }
                    json("""{"tasks":[${rows.joinToString(",")}]}""", ownerRows = true)
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(listOf(stepAskId), api.todo(parent)?.view?.asks?.map { ask -> ask.id })
            phase = "modern"
            assertEquals(
                listOf(stepAskId),
                api.todoList().todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            phase = "rollback"
            assertEquals("todo_pre38669", api.todo("todo_pre38669")?.id)
            assertEquals(
                listOf(stepAskId),
                api.todoList().todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            // A fresh pre-#38669 response omits every modern field and must not re-arm modern observation.
            phase = "oldFresh"
            assertEquals(
                listOf(stepAskId),
                api.todoList().todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
            // Fresh #39005 evidence from the same manager proves modern semantics and withdraws the stale step ask.
            phase = "recovered"
            assertNull(api.todoList().todos.first { row -> row.id == parent }.view?.asks)
        }
    }

    @Test fun reusedModernEvidencePageAfterRollbackDoesNotReArmOmittedStepAskFields() = runBlocking {
        val stepAskId = "step:$step/todo:decision@$r1"
        val stepAsk = ownerAskJson(stepAskId, "decision", r1)
        var detailUnavailable = false
        var activeCalls = 0
        val cachedParent =
            """{"id":"$parent","title":"Parent","phase":"needs_you","updated_at":"$updatedAt","origin":"conv_main","ask_pending":true,"needs":{"kind":"decision","since":"$r1"},"manager":"m1"}"""
        val cachedStep = stepRow(
            id = step,
            partOf = null,
            needs = null,
            askPending = null,
            updatedAt = "2026-12-31T04:10:00Z",
            manager = "m1",
        )
        val (server, _) = testServer { request ->
            when {
                route(request) == "/api/v1/tasks/$parent" -> if (detailUnavailable) {
                    error(503, "unavailable", "try again")
                } else {
                    json(parentViewDetail(listOf(stepAsk), manager = "m1"))
                }
                route(request) == "/api/v1/tasks/todo_pre38669" -> json(
                    """{"task":{"id":"todo_pre38669","manager":"m1","title":"Old","phase":"needs_you","updated_at":"$updatedAt","ask":{"outcome":"decide","verdict":"Choose","asked_at":"$r1","question":"Continue?"}}}""",
                )
                route(request) == "/api/v1/tasks" && isClosed(request) -> json("""{"tasks":[]}""", ownerRows = true)
                route(request) == "/api/v1/tasks" -> {
                    activeCalls++
                    if (activeCalls == 1) {
                        json("""{"tasks":[$cachedParent,$cachedStep]}""", ownerRows = true)
                            .setHeader("ETag", "\"active\"")
                            .setHeader(TASKS_REVISION_HEADER, "r1")
                    } else {
                        json("", 304, ownerRows = true).setHeader(TASKS_REVISION_HEADER, "r2")
                    }
                }
                route(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(parent, api.todoList().todos.first { row -> row.id == parent }.id)
            assertEquals(listOf(stepAskId), api.todo(parent)?.view?.asks?.map { ask -> ask.id })
            assertEquals("todo_pre38669", api.todo("todo_pre38669")?.id)
            detailUnavailable = true
            // The 304-reused page still carries m1 evidence, but cached rows must not re-arm modern ask observation.
            assertEquals(
                listOf(stepAskId),
                api.todoList().todos.first { row -> row.id == parent }.view?.asks?.map { ask -> ask.id },
            )
        }
    }
}
