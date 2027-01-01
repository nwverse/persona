package persona.core.data

import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.CountsViewFeature
import persona.core.contracts.CountsWireJson
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.generated.CountsEpoch
import persona.core.contracts.generated.CountsView
import persona.core.contracts.generated.CountsViewCount
import persona.core.contracts.generated.CountsViewCounts
import persona.core.contracts.generated.CountsViewTotals
import persona.core.contracts.parseCountsView
import persona.core.domain.counts.CountsViewEvent
import persona.core.domain.counts.KeptCountsViews
import persona.core.domain.counts.reduceCountsViews
import persona.core.rustcore.RustCoreProjections

class CountsToolLinkProjectionTest {
    private val view = CountsView(epoch = CountsEpoch("epoch-private"), rev = 1, build = "build-private",
        counts = CountsViewCounts(agentsNeedsYou = CountsViewCount(0), todosNeedsYou = CountsViewCount(2)),
        totals = CountsViewTotals(agentsNeedsYou = 9))
    private val kept = mapOf("hub-private" to mapOf("manager-private" to view))
    private val restart = CountsViewEvent.Restarted("hub-private")
    private val title = ObservedTitle("todo_create", "", ObservedTitle.Choice.Create)
    private val input = buildJsonObject { put("command", "run-private"); put("description", "note-private") }
    private val url = "https://example.com/path-private"

    private fun cases(file: String) = Json.parseToJsonElement(File(System.getProperty("persona.repo.root"), file).readText())
        .jsonObject.getValue("cases").jsonArray.map { it.jsonObject }
    private fun JsonObject.text(key: String) = getValue(key).jsonPrimitive.content

    @Test fun allEightEventShapesReplayTheActualBeforeAndAfterViews() {
        val cases = cases("spec/fixtures/counts/views.json")
        assertEquals(14, cases.size)
        ShadowProjectionWorker {}.use { worker ->
            for (case in cases) {
                val given = case.getValue("given").jsonObject
                val before = mutableMapOf<String, MutableMap<String, CountsView>>()
                for (entry in given.getValue("kept").jsonArray.map { it.jsonObject }) {
                    before.getOrPut(entry.text("hub")) { mutableMapOf() }[entry.text("manager")] = checkNotNull(parseCountsView(entry["view"]))
                }
                val change = case.getValue("when").jsonObject
                val hub = change.text("hub")
                fun manager() = change.text("manager")
                val event = when (change.text("event")) {
                    "arrived" -> CountsViewEvent.Arrived(hub, manager(), checkNotNull(parseCountsView(change["view"])))
                    "arrivedEmpty" -> CountsViewEvent.ArrivedEmpty(hub, manager())
                    "wentOffline" -> CountsViewEvent.WentOffline(hub, manager())
                    "leftRoster" -> CountsViewEvent.LeftRoster(hub, manager())
                    "unavailable" -> CountsViewEvent.Unavailable(hub, manager())
                    "restarted" -> CountsViewEvent.Restarted(hub)
                    "signedOut" -> CountsViewEvent.SignedOut(hub)
                    "unsupported" -> CountsViewEvent.Unsupported(hub)
                    else -> error("unexpected event")
                }
                // A no-op can agree by accident if the observer substituted a different event.
                var sent: JsonObject? = null
                var result: JsonElement? = null
                ShadowCountsViewAdapter(worker) { raw ->
                    sent = Json.parseToJsonElement(raw).jsonObject
                    RustCoreProjections.countsViews(raw).also { result = Json.parseToJsonElement(it) }
                }.observe(before, event, reduceCountsViews(before, event))
                worker.awaitIdle()
                assertEquals(case.text("name"), ProjectionRule.Match, worker.last?.rule)
                assertEquals(change, sent?.get("when"))
                assertEquals(case.getValue("then"), result)
            }
            assertEquals(14, worker.last?.compared)
        }
    }

    @Test fun boundedEpochRevisionAndSourceProductsIncludeEqualRevisionsAndZeros() {
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowCountsViewAdapter(worker)
            for (mask in 0..15) {
                val slots = listOf("b" to "b", "b" to "a", "a" to "b", "a" to "a")
                val before: KeptCountsViews = slots.filterIndexed { i, _ -> mask and (1 shl i) != 0 }
                    .groupBy({ it.first }, { it.second }).mapValues { (_, ids) -> ids.associateWith { view } }
                val changes = buildList {
                    for ((hub, id) in slots) {
                        for (epoch in listOf(view.epoch, CountsEpoch("other"))) for (rev in 0..2) {
                            add(CountsViewEvent.Arrived(hub, id, view.copy(epoch = epoch, rev = rev, build = "new")))
                        }
                        add(CountsViewEvent.ArrivedEmpty(hub, id)); add(CountsViewEvent.WentOffline(hub, id))
                        add(CountsViewEvent.LeftRoster(hub, id)); add(CountsViewEvent.Unavailable(hub, id))
                    }
                    for (hub in listOf("a", "b")) {
                        add(CountsViewEvent.Restarted(hub)); add(CountsViewEvent.SignedOut(hub)); add(CountsViewEvent.Unsupported(hub))
                    }
                }
                for (event in changes) {
                    adapter.observe(before, event, reduceCountsViews(before, event))
                    worker.awaitIdle()
                    assertEquals(ProjectionRule.Match, worker.last?.rule)
                }
            }
            assertEquals(736, worker.last?.compared)
        }
    }

    @Test fun compareFiveToolOperationsAgainstKotlinAndRealJniIncludingJsonNullAndEmptyStrings() {
        val cases = cases("spec/fixtures/tool-names/cases.json")
        val observed = mutableListOf<ProjectionKind>()
        ShadowProjectionWorker { observed += it.domain }.use { worker ->
            val adapter = ShadowToolNamesAdapter(worker)
            for (case in cases) {
                val raw = case.getValue("input")
                when (case.text("check")) {
                    "humanize" -> adapter.humanize(raw.jsonPrimitive.content)
                    "mcp_label" -> adapter.label(raw.jsonPrimitive.content)
                    "tool_subject" -> adapter.subject(case.text("tool"), raw)
                    "command_line" -> adapter.command(case.text("tool"), raw)
                    "arguments" -> adapter.arguments(raw, case["skipping"]?.jsonArray.orEmpty().map { it.jsonPrimitive.content }.toSet())
                    else -> continue
                }
                worker.awaitIdle()
                assertEquals(case.text("name"), ProjectionRule.Match, worker.last?.rule)
            }
            assertEquals(mapOf(ProjectionKind.ToolHumanize to 12, ProjectionKind.ToolLabel to 7, ProjectionKind.ToolSubject to 31,
                ProjectionKind.ToolCommand to 6, ProjectionKind.ToolArguments to 7), observed.groupingBy { it }.eachCount())
            assertEquals(63, worker.last?.compared)
        }
    }

    @Test fun historicalDifferencesRemainCountedAndClassifiedNotNormalizedAway() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker(16) { reports += it }.use { worker ->
            val tools = ShadowToolNamesAdapter(worker)
            tools.humanize("get\u4e00Thing")
            tools.subject("mcp__persona__Bash", input)
            tools.subject("PowerShell", buildJsonObject { put("command", " run-private\r\nnext") })
            tools.subject("WebFetch", buildJsonObject { put("url", "https://example.com:8888/path-private") })
            tools.subject("Workflow", buildJsonObject { put("script", "meta.name: 'private'"); put("scriptPath", "miss.js") })
            tools.arguments(buildJsonObject { put("title", "a".repeat(299) + "e\u0301!") })
            tools.arguments(Json.parseToJsonElement("""{"a":{"n":-0.0}}"""))
            tools.arguments(buildJsonObject { put("e\u0301", "private") }, setOf("é"))
            val paths = ShadowToolNamesAdapter(worker) { "\"changed\"" }
            paths.subject("NotebookRead", input)
            paths.subject("mcp_persona_agent_read", input)
            val presentation = ShadowLinkPermissionAdapter(worker)
            presentation.link(url) { ObservedLink.Private }
            presentation.title { ObservedTitle("todo_complete", "", ObservedTitle.Choice.Edit) }
            presentation.title { ObservedTitle("Bash", "sample-private", ObservedTitle.Choice.Fallback, "Bash") }
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.ToolWords, ProjectionRule.ToolRowPrefix, ProjectionRule.ToolRowWhitespace,
                ProjectionRule.ToolRowPath, ProjectionRule.ToolRowWorkflow, ProjectionRule.ArgumentClip, ProjectionRule.ArgumentNested,
                ProjectionRule.ArgumentKeys, ProjectionRule.ToolRowPath, ProjectionRule.ToolRowPrefix,
                ProjectionRule.LinkClass, ProjectionRule.PermissionKey, ProjectionRule.PermissionFallback),
                reports.map { it.rule })
            assertEquals(reports.size, reports.last().mismatches)
            assertFalse(reports.toString().contains("private"))
        }
    }

    @Test fun corruptedRecordsFailClosedWhileValidDriftCountsExactlyOnce() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker(16) { reports += it }.use { worker ->
            fun bad(response: String?) = { _: String -> response ?: error("exception-private") }
            for (reply in listOf(null, "", "not-json", "{}", "true", "42", "[{}]", "{private")) {
                val project = bad(reply)
                ShadowCountsViewAdapter(worker, project).observe(kept, restart, kept)
                ShadowToolNamesAdapter(worker, project).observe("Bash", input)
                ShadowLinkPermissionAdapter(worker, project, project).apply { link(url) { ObservedLink.Public }; title { title } }
                worker.awaitIdle()
                assertEquals(List(8) { if (reply == "") ProjectionRule.Rejected else ProjectionRule.Failure }, reports.takeLast(8).map { it.rule })
            }
            val valid = CountsWireJson.encodeToString(CountsView.serializer(), view)
            val row = """{"hub":"hub-private","manager":"manager-private","view":$valid}"""
            for (reply in listOf("null", "[]", """{"kept":[],"totals":null}""", """{"kept":null,"totals":{}}""",
                """{"kept":[{}],"totals":{}}""", """{"kept":[],"totals":{},"extra":1}""", """{"kept":[1],"kept":[],"totals":{}}""",
                """{"kept":[$row,$row],"totals":{}}""", """{"kept":[${row.replace(valid, "{}")}],"totals":{}}""",
                """{"kept":[$row],"totals":{"unknown":2}}""")) {
                ShadowCountsViewAdapter(worker, bad(reply)).observe(kept, restart, kept)
            }
            worker.awaitIdle()
            for (reply in listOf("null", "[]", """{"key":1}""", """{"key":"unknown"}""", """{"key":"permission_run_fallback"}""",
                """{"key":"permission_run_fallback","values":{"what":null}}""", """{"key":"permission_todo_create","values":{}}""")) {
                ShadowLinkPermissionAdapter(worker, projectTitle = bad(reply)).title { title }
            }
            for (reply in listOf("null", "[]", "\"unknown\"", "public")) {
                ShadowLinkPermissionAdapter(worker, projectLink = bad(reply)).link(url) { ObservedLink.Public }
            }
            ShadowToolNamesAdapter(worker, bad("null")).subject("Bash", input)
            ShadowToolNamesAdapter(worker, bad("[]")).label("Bash")
            ShadowToolNamesAdapter(worker, bad("""[{"id":"a","label":"A","value":"1","code":"true","lines":2}]""")).arguments(input)
            worker.awaitIdle()
            assertEquals(88, reports.size)
            assertEquals(88, reports.last().failures)
            assertEquals(0, reports.last().compared + reports.last().skipped + reports.last().dropped)
            ShadowCountsViewAdapter(worker) { RustCoreProjections.countsViews(it).replace("build-private", "different") }.observe(kept, restart, kept)
            ShadowCountsViewAdapter(worker, bad("""{"kept":[$row],"totals":{}}""")).observe(kept, restart, kept)
            ShadowToolNamesAdapter(worker, bad("null")).command("Bash", input)
            ShadowToolNamesAdapter(worker, bad("[]")).arguments(input)
            ShadowToolNamesAdapter(worker, bad("\"other\"")).label("Bash")
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.KeptViews, ProjectionRule.CountTotals, ProjectionRule.CommandLine,
                ProjectionRule.ArgumentKeys, ProjectionRule.ToolLabel), reports.takeLast(5).map { it.rule })
            assertEquals(5, reports.last().mismatches)
            assertFalse(reports.toString().contains("private"))
        }
    }

    @Test fun onlyRealRosterRemovalsReplayAndEverySupportedBatchChecksThePublishedMap() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        val events = mutableListOf<String>()
        val capabilities = mutableSetOf(CountsViewFeature)
        val managers = mutableListOf(HubManager("ok", online = true, countsView = true), HubManager("offline"),
            HubManager("incapable", online = true))
        val roster = ManagerRoster(managers)
        val after = mapOf("h" to mapOf("ok" to view, "offline" to view))
        val before = mapOf("h" to (after.getValue("h") + mapOf("gone" to view, "incapable" to view)))
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val counts = ShadowCountsViewAdapter(worker) { raw ->
                events.add(Json.parseToJsonElement(raw).jsonObject.getValue("when").jsonObject.text("event"))
                RustCoreProjections.countsViews(raw)
            }
            counts.roster(after, "h", capabilities, roster, after)
            val steady = mapOf("h" to mapOf("ok" to view))
            counts.roster(steady, "h", capabilities, roster, steady)
            worker.awaitIdle()
            assertTrue(reports.isEmpty())
            val release = CountDownLatch(1)
            worker.submit(ProjectionKind.CountsViews, 0) { check(release.await(10, TimeUnit.SECONDS)); ProjectionRule.Match }
            try {
                counts.roster(before, "h", capabilities, roster, after)
                counts.roster(before, "h", capabilities, roster, emptyMap())
                counts.roster(mapOf("h" to (1..17).associate { it.toString() to view }), "h", capabilities, roster, after)
                capabilities.clear()
                managers.clear()
            } finally { release.countDown() }
            worker.awaitIdle()
            assertEquals(listOf("leftRoster", "unavailable", "leftRoster", "unavailable"), events)
            assertEquals(listOf(ProjectionRule.Match, ProjectionRule.KeptViews, ProjectionRule.Unsupported), reports.drop(1).map { it.rule })
            assertEquals(4, reports[1].records)
            counts.observe(before, CountsViewEvent.Restarted("h"), before)
            worker.awaitIdle()
            assertEquals(5, reports.last().records)
        }
    }

    @Test fun unrepresentableTotalsUtf16AndToolNumbersNeverReachTheNativeBridge() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        val never: (String) -> String = { error("unexpected JNI call") }
        ShadowProjectionWorker(16) { reports += it }.use { worker ->
            val counts = ShadowCountsViewAdapter(worker, never)
            val large = view.copy(counts = CountsViewCounts(todosNeedsYou = CountsViewCount(Int.MAX_VALUE)))
            val overflow = mapOf("h" to mapOf("one" to view, "two" to large))
            counts.observe(overflow, restart, overflow)
            val tools = ShadowToolNamesAdapter(worker, never)
            for (literal in listOf("1e309", "1e-400")) tools.arguments(Json.parseToJsonElement("""{"n":$literal}"""))
            for (invalid in listOf("\ud800", "\udfff")) {
                counts.observe(kept, CountsViewEvent.Arrived("h", "m", view.copy(build = invalid)), kept)
                tools.subject("Read", JsonPrimitive(invalid))
                tools.humanize(invalid)
                val links = ShadowLinkPermissionAdapter(worker, never, never)
                links.link(url + invalid) { ObservedLink.Public }
                links.title { ObservedTitle("Bash", invalid, ObservedTitle.Choice.Fallback) }
            }
            worker.awaitIdle()
            assertEquals(13, reports.size)
            assertTrue(reports.toString(), reports.all { it.rule == ProjectionRule.Unsupported })
            ShadowToolNamesAdapter(worker).arguments(Json.parseToJsonElement("""{"n":0e-400,"a":"🦀"}"""))
            worker.awaitIdle()
            assertEquals(ProjectionRule.Match, reports.last().rule)
        }
    }

    @Test fun metadataIsNeitherARefusalNorAPrivateHostMatch() {
        val probes = cases("spec/fixtures/link-routing/url-classification.json").filter { it.text("expected") == "metadata" }
        assertEquals(5, probes.size)
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports += it }.use { worker ->
            val observer = ShadowLinkPermissionAdapter(worker)
            for (case in probes) observer.link(case.text("url")) { ObservedLink.Private }
            worker.awaitIdle()
            assertEquals(List(5) { ProjectionRule.LinkMetadata }, reports.map { it.rule })
            assertEquals(5, reports.last().mismatches)
            for (case in probes) assertFalse(reports.toString().contains(case.text("url")))
        }
    }

    @Test fun boundedWorkAndIncomparableDecisionsDoNotCallNative() {
        val never: (String) -> String = { error("unexpected JNI call") }
        ShadowProjectionWorker(16) {}.use { worker ->
            val counts = ShadowCountsViewAdapter(worker, never)
            counts.observe(kept, CountsViewEvent.Arrived("hub", "m", view.copy(rev = -1)), kept)
            counts.observe(kept, CountsViewEvent.LeftRoster("hub", " "), kept)
            counts.observe(kept, CountsViewEvent.Arrived("hub", "m", view.copy(build = "€".repeat(6000))), kept)
            counts.observe(mapOf("h" to (0..128).associate { it.toString() to view }), restart, kept)
            val tools = ShadowToolNamesAdapter(worker, never)
            tools.arguments((1..33).fold(JsonNull as JsonElement) { inner, _ -> JsonArray(listOf(inner)) })
            tools.subject("Read", JsonPrimitive("a".repeat(65537)))
            tools.command("Bash", JsonArray(List(4096) { JsonNull }))
            tools.label("x".repeat(513))
            val presentation = ShadowLinkPermissionAdapter(worker, never, never)
            presentation.link("x".repeat(8193)) { error("unexpected mapping") }
            presentation.link("€".repeat(2800)) { error("unexpected mapping") }
            presentation.title { null }
            presentation.title { ObservedTitle("Bash", "x".repeat(4097), ObservedTitle.Choice.Fallback) }
            worker.awaitIdle()
            assertEquals(12, worker.last?.skipped)
            assertEquals(0, worker.last?.failures)
        }
    }

    @Test fun aBlockedCountsReplayBackpressuresAllObserversWithoutRunningAnyWorkOnTheProducer() {
        val started = CountDownLatch(1)
        val release = CountDownLatch(1)
        val caller = Thread.currentThread()
        val threads = mutableSetOf<Thread>()
        val reports = mutableListOf<ProjectionDiagnostic>()
        // A single tool item takes one slot for all five decisions, leaving room for both other inputs.
        ShadowProjectionWorker(4) { reports += it }.use { worker ->
            val counts = ShadowCountsViewAdapter(worker) {
                threads += Thread.currentThread()
                started.countDown()
                check(release.await(10, TimeUnit.SECONDS))
                RustCoreProjections.countsViews(it)
            }
            val tools = ShadowToolNamesAdapter(worker) { threads += Thread.currentThread(); RustCoreProjections.toolNames(it) }
            val presentation = ShadowLinkPermissionAdapter(worker)
            try {
                counts.observe(kept, restart, kept)
                assertTrue(started.await(10, TimeUnit.SECONDS))
                tools.observe("Bash", input)
                presentation.link(url) { threads += Thread.currentThread(); ObservedLink.Public }
                presentation.title { threads += Thread.currentThread(); title }
                repeat(100) {
                    counts.observe(kept, restart, kept)
                    tools.observe("Bash", input)
                    presentation.link(url) { error("dropped conversion") }
                    presentation.title { error("dropped conversion") }
                }
                assertTrue(reports.isEmpty())
            } finally { release.countDown() }
            worker.awaitIdle()
            assertNotEquals(caller, threads.single())
            assertEquals(8, reports.size)
            assertEquals(8, reports.last().compared)
            assertEquals(400, reports.last().dropped)
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
        }
    }
}
