package persona.core.data

import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.api.AgentArchives
import persona.core.contracts.api.SessionLinkLookup
import persona.core.contracts.generated.ExtensionGraphComponent
import persona.core.contracts.generated.ExtensionGraphEdge
import persona.core.contracts.generated.ExtensionGraphNode
import persona.core.contracts.generated.InboxStoredSources
import persona.core.hub.HttpChatActions
import persona.core.hub.HubFailure
import persona.core.rustcore.RustCoreProjections

class GraphSessionSourcesProjectionTest {
    private val target = Session("box-1", "abcd1234")
    private val cases by lazy {
        Json.parseToJsonElement(File(System.getProperty("persona.repo.root"), "spec/fixtures/session-info/cases.json").readText()).jsonObject
    }
    private val graph = ExtensionGraphComponent(
        nodes = listOf(ExtensionGraphNode("a", "private"), ExtensionGraphNode("b", group = "group")),
        edges = listOf(ExtensionGraphEdge("a", "b", "private")), folded = listOf("a"),
    )
    private val layout = ObservedGraphLayout(mapOf("a" to (0.0 to 0.0), "b" to (1.0 to 0.0)), 2.0 to 1.0,
        graph.edges!!, listOf("a", "b"), mapOf("a" to 0, "b" to 1), mapOf("a" to 0), listOf("group" to listOf("b")))

    private fun response(status: Int, body: String) = Response.Builder()
        .request(Request.Builder().url("https://hub.example.com/api/v1/sessions").build())
        .protocol(Protocol.HTTP_1_1).code(status).message("private").body(body.toResponseBody()).build()

    private fun actions(observer: ShadowSessionInfoAdapter, lookup: Boolean = true, get: suspend (String) -> Response) =
        ShadowSessionActions(HttpChatActions(request = { _, _, _ -> error("unexpected delegate call") }), observer,
            { if (lookup) setOf("sessions_lookup", AgentArchives.FEATURE) else emptySet() }, { path, method, body ->
                check(method == "GET" && body == null)
                get(path)
            })

    @Test fun exactReaderKeepsItsResultsAndClassifiesAllInfoReplies() = runBlocking {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val observer = ShadowSessionInfoAdapter(worker)
            for (row in cases.getValue("detail").jsonArray.map { it.jsonObject }) {
                val lookup = row.getValue("lookup").jsonPrimitive.boolean
                val key = Session(row.getValue("machine_id").strictText(), row.getValue("session_id").strictText())
                val requests = mutableListOf<String>()
                val actions = actions(observer, lookup) { path ->
                    requests += path
                    response(200, if (path.endsWith("/info")) row.getValue("body").toString() else """{"sessions":[]}""")
                }
                val found = actions.completeRow(key, true)
                val expected = row.getValue("expected").strictText()
                assertEquals(expected.startsWith("found"), found != null)
                assertEquals(expected == "found_unlisted", found?.unlisted == true)
                assertEquals(expected == "found_archived", found?.isArchivedAgent == true)
                assertEquals(if (lookup) 2 else 1, requests.size)
                if (lookup) assertTrue(requests.first().contains("include_archived=1"))
                worker.awaitIdle()
                assertEquals(row.getValue("name").strictText(), ProjectionRule.Match, reports.last().rule)
            }
            assertEquals(21, reports.size)
            for (row in cases.getValue("errors").jsonArray.map { it.jsonObject }) {
                val status = row.getValue("status").jsonPrimitive.int
                val failure = response(status, row.getValue("body").strictText()).use { HubFailure.from(it) }
                val lookup = actions(observer, false) { path ->
                    if (path.endsWith("/info")) throw failure
                    response(200, """{"sessions":[]}""")
                }
                val actual = runCatching { lookup.lookupLink(target) }
                when (row.getValue("expected").strictText()) {
                    "error", "deleted" -> assertSame(failure, actual.exceptionOrNull())
                    "not_found" -> assertEquals(SessionLinkLookup(confirmedMissing = true), actual.getOrThrow())
                    else -> assertEquals(SessionLinkLookup(), actual.getOrThrow())
                }
                worker.awaitIdle()
                assertEquals(row.getValue("name").strictText(), ProjectionRule.Match, reports.last().rule)
            }
            assertEquals(18, reports.count { it.domain == ProjectionKind.SessionError })
            assertFalse(reports.toString().contains("private"))
        }
    }

    @Test fun interleavedLookupsKeepTheirOwnBodiesAndDoNotReportListHitsAsDetails() = runBlocking {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val observer = ShadowSessionInfoAdapter(worker)
            val entered = CompletableDeferred<Unit>()
            val release = CompletableDeferred<Unit>()
            var count = 0
            val lookup = actions(observer) { path ->
                if (!path.endsWith("/info")) response(404, "{}") else if (++count == 1) {
                    entered.complete(Unit)
                    release.await()
                    response(200, """{"session_id":"abcd1234","archived":true}""")
                } else response(404, """{"code":"session_hidden"}""")
            }
            val first = async { lookup.lookupLink(target) }
            entered.await()
            assertEquals(SessionLinkLookup(), lookup.lookupLink(target))
            release.complete(Unit)
            assertEquals(target.key, first.await().row?.key)
            val listed = actions(observer) { response(200, """{"sessions":[{"session_id":"abcd1234"}]}""") }
            assertEquals(target.key, listed.lookupLink(target).row?.key)
            worker.awaitIdle()
            assertEquals(4, reports.size)
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
            assertEquals(1, reports.count { it.domain == ProjectionKind.SessionDetail })
        }
    }

    @Test fun compareAllLayoutFieldsAndOnlyTheEffectiveFolds() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val adapter = ShadowGraphLayoutAdapter(worker) { raw ->
                check(!raw.contains("private"))
                RustCoreProjections.graphLayout(raw)
            }
            fun sample(expected: ProjectionRule, transform: (String) -> String) {
                ShadowGraphLayoutAdapter(worker) { transform(RustCoreProjections.graphLayout(it)) }.observe(graph, emptySet()) { layout }
                worker.awaitIdle()
                assertEquals(expected, reports.last().rule)
            }
            adapter.observe(graph, emptySet()) { layout }
            adapter.observe(graph, null) { ObservedGraphLayout(mapOf("a" to (0.0 to 0.0)), 1.0 to 1.0,
                emptyList(), listOf("a"), mapOf("a" to 0), mapOf("a" to 1), emptyList()) }
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.Match, ProjectionRule.Match), reports.map { it.rule })
            sample(ProjectionRule.Match) { it.replaceFirst("[0.0,0.0]", "[0.0000000009,0.0]") }
            sample(ProjectionRule.GraphPoints) { it.replaceFirst("[0.0,0.0]", "[0.0000000011,0.0]") }
            sample(ProjectionRule.GraphSize) { it.replace("[2.0,1.0]", "[2.5,1.0]") }
            sample(ProjectionRule.GraphEdges) { it.replace("[[\"a\",\"b\"]]", "[]") }
            sample(ProjectionRule.GraphOrder) { it.replace("\"order\":[\"a\",\"b\"]", "\"order\":[\"b\",\"a\"]") }
            sample(ProjectionRule.GraphDepth) { it.replace("\"b\":1", "\"b\":2") }
            sample(ProjectionRule.GraphFolds) { it.replace("\"folds\":{\"a\":0}", "\"folds\":{\"a\":1}") }
            sample(ProjectionRule.GraphFrames) { it.replace("\"group\":\"group\"", "\"group\":\"other\"") }
            sample(ProjectionRule.Failure) { it.replaceFirst("[0.0,0.0]", "[\"0\",0]") }
        }
    }

    @Test fun presenceIncludesFalseOffersUnknownStorageAndBothRetainedFlags() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val sources = ShadowInboxSourcesAdapter(worker)
            for (flags in 0..4) {
                val stored = if (flags == 4) null else InboxStoredSources(flags and 1 != 0, flags and 2 != 0)
                for (lark in listOf(false, true)) for (mail in listOf(false, true)) {
                    sources.observe(lark, mail, stored, lark || stored?.lark != false, mail || stored?.mail != false)
                }
                worker.awaitIdle()
            }
            assertEquals(20, reports.count { it.rule == ProjectionRule.Match })
            sources.observe(false, false, null, true, false)
            worker.awaitIdle()
            assertEquals(ProjectionRule.SourceVisibility, reports.last().rule)
        }
    }

    private fun batch(worker: ShadowProjectionWorker, wrap: ((String) -> String) -> (String) -> String) {
        ShadowGraphLayoutAdapter(worker, wrap(RustCoreProjections::graphLayout)).observe(graph, emptySet()) { layout }
        ShadowInboxSourcesAdapter(worker, wrap(RustCoreProjections::inboxSources)).observe(true, false, null, true, true)
        val info = ShadowSessionInfoAdapter(worker, wrap(RustCoreProjections::sessionInfo))
        info.detail(target.key, true, """{"status":"deleted"}""".toResponseBody(), SessionLinkLookup())
        val failure = response(404, "{}").use { HubFailure.from(it) }
        info.error(target.key, failure, false, false, false, SessionLinkLookup(confirmedMissing = true))
    }

    @Test fun faultsAndWellFormedDisagreementsNeverCountAsMatches() = runBlocking {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            for (bad in listOf(null, "", "null", "{", "[]", "{}", "\"private\"", """{"lark":"true","mail":true}""",
                """{"lark":true,"mail":false,"mail":true}""", """{"outcome":"deleted","row":{}}""",
                """{"outcome":"not_found","allow_prefix":"true"}""")) {
                batch(worker) { { bad ?: error("private") } }
                worker.awaitIdle()
                assertEquals(List(4) { if (bad == "") ProjectionRule.Rejected else ProjectionRule.Failure }, reports.takeLast(4).map { it.rule })
            }
            assertEquals(44, reports.last().failures)
            val bad = ShadowSessionInfoAdapter(worker) { raw ->
                RustCoreProjections.sessionInfo(raw).replace("\"send\":false", "\"send\":true").replace("\"allow_prefix\":true", "\"allow_prefix\":false")
            }
            val actions = actions(bad) { path ->
                if (path.endsWith("/info")) response(200, cases.getValue("detail").jsonArray.first().jsonObject.getValue("body").toString())
                else response(404, "{}")
            }
            assertTrue(actions.lookupLink(target).row!!.unlisted)
            ShadowSessionInfoAdapter(worker) { """{"outcome":"non_detail"}""" }.detail(target.key, true,
                """{"deleted":true}""".toResponseBody(), SessionLinkLookup())
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.ErrorClassification, ProjectionRule.DetailRights, ProjectionRule.DetailOutcome),
                reports.takeLast(3).map { it.rule })
            assertFalse(reports.toString().contains("private"))
        }
    }

    @Test fun rejectedWorkIsNotMappedOrRunOnTheCaller() {
        val start = CountDownLatch(1)
        val release = CountDownLatch(1)
        val reports = mutableListOf<ProjectionDiagnostic>()
        val threads = mutableSetOf<Thread>()
        ShadowProjectionWorker(4) { reports.add(it) }.use { worker ->
            fun submit() = batch(worker) { project -> { raw ->
                threads.add(Thread.currentThread())
                start.countDown()
                check(release.await(10, TimeUnit.SECONDS))
                project(raw)
            } }
            try {
                submit()
                assertTrue(start.await(5, TimeUnit.SECONDS))
                repeat(100) { submit() }
                var mapped = false
                ShadowGraphLayoutAdapter(worker).observe(graph, null) { mapped = true; layout }
                assertFalse(mapped)
            } finally { release.countDown() }
            worker.awaitIdle()
            assertEquals("PersonaProjectionShadow", threads.single().name)
            assertNotEquals(Thread.currentThread(), threads.single())
            assertEquals(4, reports.size)
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
            assertEquals(401, reports.last().dropped)
            assertTrue(ProjectionDiagnostic::class.java.declaredFields.all { it.type.isEnum || it.type == Int::class.java })
        }
    }
}
