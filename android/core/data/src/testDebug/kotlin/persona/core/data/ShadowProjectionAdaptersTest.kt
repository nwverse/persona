package persona.core.data

import java.io.File
import java.time.Instant
import java.time.ZoneOffset
import java.util.logging.Handler
import java.util.logging.LogRecord
import java.util.logging.Logger
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.FeedItem
import persona.core.contracts.GroupKeys
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.CountsEvent
import persona.core.contracts.CountsViewFeature
import persona.core.contracts.Hello
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.HubPreferenceSet
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.generated.CountsEpoch
import persona.core.contracts.generated.CountsView
import persona.core.contracts.generated.CountsViewCount
import persona.core.contracts.generated.CountsViewCounts
import persona.core.contracts.generated.OwnerAsk
import persona.core.contracts.generated.TodoLine
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary
import persona.core.contracts.withAgentViews
import persona.core.domain.FixtureReader
import persona.core.domain.inbox.InboxBar
import persona.core.domain.inbox.InboxGroup
import persona.core.domain.inbox.InboxInteraction
import persona.core.domain.inbox.InboxItem
import persona.core.domain.inbox.InboxListSettings
import persona.core.domain.inbox.buildInboxList
import persona.core.domain.sort.AgentSession
import persona.core.domain.tasks.assistantEntries
import persona.core.domain.tasks.triage
import persona.core.inbox.InboxSnapshot
import persona.core.navigation.HubLinks
import persona.core.navigation.shadowLinkDecision
import persona.core.rustcore.RustCoreProjections

class ShadowProjectionAdaptersTest {
    private val now = Instant.parse("2026-02-01T10:00:00Z")
    private val row = Session("machine-private", "key-private", title = "topic-private", cwd = "/path-private",
        state = "needs_you", updatedAt = now.toString(), bot = SessionBot(home = true))
    private val card = Interaction("request-private", row.machineId, row.sessionId, kind = "question",
        createdAt = "2026-02-01T15:30:00+05:30", summary = "body-private")
    private val items = listOf(InboxItem("second-private", tier = "action", updatedAt = now.toString()),
        InboxItem("first-private", title = "topic-private", updatedAt = "2026-02-01T11:00:00+01:00"),
        InboxItem("draft-private", status = "working"), InboxItem("quiet-private", tier = "noise"),
        InboxItem("done-private", doneAt = now.toString()))
    private val snapshot = InboxSnapshot(interactions = listOf(InboxInteraction(card.id, row.machineId, row.sessionId,
        kind = card.kind, createdAt = card.createdAt, title = "request-private")), sessions = listOf(AgentSession(row)))

    private fun ShadowInboxAdapter.project(settings: InboxListSettings = InboxListSettings(),
        chosen: String = "all", days: Int? = null, display: ((List<InboxGroup>) -> List<InboxGroup>)? = null) {
        val list = buildInboxList(items, snapshot.interactions, snapshot.sessions, snapshot.mutes, settings)
        val displayed = display?.invoke(list.groups) ?: list.groups
        observe(items, snapshot.interactions, snapshot.sessions, snapshot.mutes, settings, list, displayed, chosen, days,
            InboxBar.bar(displayed, chosen, settings, days))
    }

    @Test fun realJniComparesAllFourDecisionsInOrderOnOneOtherThread() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        val threads = mutableSetOf<Thread>()
        val caller = Thread.currentThread()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val raw = listOf(row, row.copy(sessionId = "muted", bot = null, quiet = true))
            val cards = listOf(card, card.copy(id = "later", createdAt = now.plusSeconds(1).toString()))
            val viewed = withAgentViews(raw, cards)
            ShadowNeedsYouAdapter(worker) {
                threads.add(Thread.currentThread())
                check(!it.contains("body-private") && !it.contains("topic-private") && !it.contains("path-private"))
                RustCoreProjections.needsYou(it)
            }.observe(raw, cards, HubPreferenceSet(), viewed)
            val remote = row.copy(machineId = GroupKeys.machine("other", "g1234abcd"))
            val search = ShadowSessionSearchAdapter(worker) {
                threads.add(Thread.currentThread())
                check(Json.parseToJsonElement(it).jsonObject.getValue("sessions").jsonArray.size == 1)
                RustCoreProjections.sessionSearch(it)
            }
            val local = viewed.take(1)
            val all = local + listOf(remote, row.copy(archived = true, sessionId = "old"), row.copy(isSubagent = true, sessionId = "child"))
            search.observe("topic-private is:pinned", all, setOf("g1234abcd"), emptyMap(), setOf(row.key.path), now, local, 50)
            search.observe("absent", all, setOf("g1234abcd"), emptyMap(), emptySet(), now, emptyList(), 50)
            val inbox = ShadowInboxAdapter(worker) {
                threads.add(Thread.currentThread())
                RustCoreProjections.inbox(it)
            }
            inbox.project()
            inbox.project(InboxListSettings(query = "TOPIC"), "noise")
            worker.awaitIdle()
            assertEquals(listOf(ProjectionKind.NeedsYou, ProjectionKind.SessionSearch, ProjectionKind.SessionSearch,
                ProjectionKind.InboxList, ProjectionKind.InboxBar, ProjectionKind.InboxList, ProjectionKind.InboxBar), reports.map { it.domain })
            assertTrue(reports.toString(), reports.all { it.rule == ProjectionRule.Match })
            assertEquals(7, reports.last().compared)
            assertEquals(0, reports.last().mismatches)
            assertNotEquals(caller, threads.single())
        }
    }

    @Test fun realSnapshotsExposeBothFrozenAndroidDifferencesWithoutChangingTheOracle() {
        val events = mutableListOf<ProjectionDiagnostic>()
        val cases = FixtureReader.read("needs-you")
        assertEquals(18, cases.size)
        ShadowProjectionWorker { events.add(it) }.use { worker ->
            val observer = ShadowNeedsYouAdapter(worker)
            for (case in cases) {
                val input = case.value.getValue("input").jsonObject
                val quiet = input.getValue("quiet").jsonArray.map { it.jsonPrimitive.content }.toSet()
                val sessions = JsonCodec.decodeFromJsonElement<List<Session>>(input.getValue("sessions"))
                    .map { if (it.key.path in quiet) it.copy(quiet = true) else it }
                val cards = JsonCodec.decodeFromJsonElement<List<Interaction>>(input.getValue("interactions"))
                val muted = JsonCodec.decodeFromJsonElement<HubPreferenceSet>(input.getValue("mutes"))
                val viewed = withAgentViews(sessions, cards) { s ->
                    s.key.path in muted.sessions || (s.key.path !in muted.allowed && "${s.machineId}/${s.spaceName}" in muted.spaces)
                }
                observer.observe(sessions, cards, muted, viewed)
                worker.awaitIdle()
                val differs = case.value["known_differences"]?.jsonObject?.containsKey("android") == true
                assertEquals(case.value.getValue("name").jsonPrimitive.content,
                    if (differs) ProjectionRule.Rows else ProjectionRule.Match, events.last().rule)
            }
            assertEquals(18, events.last().compared)
            assertEquals(2, events.last().mismatches)
        }
    }

    @Test fun realFlowAndDebugEntryPointsObserveWithoutChangingKotlinOrReplacingManagerViews() = runBlocking {
        val before = ProjectionAdapters.enabled
        ProjectionAdapters.enabled = true
        try {
            val raw = listOf(row)
            val cards = listOf(card)
            val viewed = agentViewedSessions(flowOf(raw), flowOf(cards), flowOf(HubPreferenceSet())).first()
            assertEquals(withAgentViews(raw, cards), viewed)
            val worker = ProjectionAdapters.worker
            worker.awaitIdle()
            assertEquals(ProjectionRule.Match, worker.last?.rule)
            assertSame(viewed, agentViewedSessions(flowOf(viewed), flowOf(cards), flowOf(HubPreferenceSet())).first())
            worker.awaitIdle()
            assertEquals(ProjectionRule.Unsupported, worker.last?.rule)
            ProjectionAdapters.search("topic-private", viewed, emptySet(), emptyMap(), emptySet(), now, viewed, 1)
            worker.awaitIdle()
            assertEquals(ProjectionRule.Match, worker.last?.rule)
            val settings = InboxListSettings()
            val list = buildInboxList(items, snapshot.interactions, snapshot.sessions, snapshot.mutes, settings)
            val bar = InboxBar.bar(list.groups, "done", settings, 9)
            ProjectionAdapters.inbox(items, snapshot, settings, list, list.groups, "done", 9, bar)
            worker.awaitIdle()
            assertEquals(ProjectionKind.InboxBar, worker.last?.domain)
            assertEquals(ProjectionRule.Match, worker.last?.rule)
            assertEquals(0, worker.last?.mismatches)
            assertEquals(0, worker.last?.failures)
        } finally { ProjectionAdapters.enabled = before }
    }

    @Test fun driftAndNativeFailuresNeverReportDataOrCountTwice() {
        val events = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { events.add(it); error("sink-private") }.use { worker ->
            val sessions = listOf(row)
            val cards = listOf(card)
            val viewed = withAgentViews(sessions, cards)
            for (field in listOf("rows", "badge_rows", "badge")) {
                ShadowNeedsYouAdapter(worker) { RustCoreProjections.needsYou(it).replace("\"$field\":", "\"wrong\":") }
                    .observe(sessions, cards, HubPreferenceSet(), viewed)
            }
            val first = row.copy(sessionId = "other-private", title = "another topic-private", updatedAt = now.plusSeconds(3).toString())
            // The local fallback is newest first. Native title-prefix scoring favors the older row.
            val newest = listOf(first, row)
            ShadowSessionSearchAdapter(worker).observe("topic-private", newest, emptySet(), emptyMap(), emptySet(), now, newest, 50)
            ShadowInboxAdapter(worker) { "{}" }.project()
            for (response in listOf("", "bad-private", null)) {
                ShadowSessionSearchAdapter(worker) { response ?: error("exception-private") }
                    .observe("query-private", sessions, emptySet(), mapOf(row.machineId to "name-private"), emptySet(), now, emptyList(), 50)
                worker.awaitIdle()
            }
            assertEquals(listOf(ProjectionRule.Rows, ProjectionRule.BadgeRows, ProjectionRule.Badge, ProjectionRule.SearchOrder,
                ProjectionRule.Counts, ProjectionRule.Bar, ProjectionRule.Rejected, ProjectionRule.Failure, ProjectionRule.Failure), events.map { it.rule })
            assertEquals(6, events.last().mismatches)
            assertEquals(3, events.last().failures)
            assertFalse(events.toString().contains("private"))
        }
    }

    @Test fun unsupportedAndPartialInputsAreNotMatches() {
        val events = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { events.add(it) }.use { worker ->
            val never: (String) -> String = { error("must not project") }
            val attention = ShadowNeedsYouAdapter(worker, never)
            attention.observe(emptyList(), listOf(card), HubPreferenceSet(), emptyList())
            attention.observe(listOf(row, row.copy(manager = "other")), emptyList(), HubPreferenceSet(), emptyList())
            ShadowSessionSearchAdapter(worker, never).observe("", listOf(row), setOf(null), emptyMap(), emptySet(), now, emptyList(), 50)
            ShadowSessionSearchAdapter(worker, never).observe("", List(4097) { row }, emptySet(), emptyMap(), emptySet(), now, emptyList(), 50)
            ShadowInboxAdapter(worker, never).project(InboxListSettings(folder = "/"))
            ShadowInboxAdapter(worker).project(display = { it.drop(1) })
            worker.awaitIdle()
            assertEquals(7, events.last().skipped)
            assertEquals(1, events.last().compared)
            assertEquals(0, events.last().failures)
            assertEquals(0, events.last().mismatches)
        }
    }

    private val todo = Todo("task-private", title = "topic-private", notes = "notes-private", origin = "chat-private",
        createdAt = now.minusSeconds(90).toString(), updatedAt = now.minusSeconds(60).toString(),
        agents = listOf(TodoAgent(row.machineId, row.sessionId)))
    private val hubs = listOf(HubLinks.Hub("hub-private", listOf("https://private.example.com")))
    private val link = "https://private.example.com/s/machine-private/key-private?at=message-private&view=term"

    private fun ShadowEntriesAdapter.replay(input: JsonObject) {
        val chat = input.getValue("conversation").jsonPrimitive.content
        val main = input.getValue("main").jsonPrimitive.content
        val todos = JsonCodec.decodeFromJsonElement<List<Todo>>(input.getValue("todos"))
        val sessions = JsonCodec.decodeFromJsonElement<List<Session>>(input.getValue("sessions"))
        val requests = JsonCodec.decodeFromJsonElement<List<Interaction>>(input.getValue("interactions"))
        val plans = JsonCodec.decodeFromJsonElement<Map<String, TaskPlan>>(input.getValue("plans"))
        val feed = JsonCodec.decodeFromJsonElement<List<FeedItem>>(input.getValue("feed"))
        val at = Instant.parse(input.getValue("now").jsonPrimitive.content).toEpochMilli()
        val local = assistantEntries(chat, main, todos, sessions, requests, plans.values, feed, at)
        observe(chat, main, todos, sessions, requests, plans, feed, at, emptyMap(), false, local)
    }

    @Test fun taskReplayKeepsOnlyTheGeneratedDecisionFieldsAndPreservesWaitPresence() {
        for (canWait in listOf(true, false, null)) {
            val expected = TodoSummary(phase = TodoPhase.Waiting, section = TodoListSection.CanWait,
                reason = TodoReason.CanWait, canWait = canWait)
            val view = expected.copy(line = TodoLine(key = "line-private"), rank = 3,
                asks = listOf(OwnerAsk(id = "ask-private", text = "content-private")))
            val encoded = taskRecord(todo.copy(view = view), ZoneOffset.UTC).getValue("view").jsonObject
            assertEquals(expected, JsonCodec.decodeFromJsonElement<TodoSummary>(encoded))
            assertEquals(if (canWait == null) 3 else 4, encoded.size)
            assertFalse(encoded.toString().contains("private"))
        }
    }

    @Test fun entriesCompareTheAndroidSplitAndTrayThroughHostJni() {
        val cases = FixtureReader.read("entries") + FixtureReader.read("entries/tray").filter { it.file == "cases.json" }
        assertEquals(77, cases.size)
        val unsupported = setOf("invalid_conversation_parked", "residual_counts_do_not_override_shelving_or_parking",
            "folded_child_keeps_a_parked_task_in_progress_once", "working_steps_without_a_visible_parent_are_their_own_groups",
            "a_park_state_without_a_hold_suppresses_old_interruptions",
            // Manager-only tray cases: dispatched personal rows, parked-step tie order and a scoped verification.
            "steps_fold_under_their_parent", "steps_fold_through_a_closed_step_to_the_root",
            "a_group_with_nothing_started_does_not_count", "idle_steps_wait_with_their_parked_parent",
            "a_finished_check_supervised_elsewhere_is_to_verify_not_in_progress")
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowEntriesAdapter(worker)
            val unexpected = mutableMapOf<String, ProjectionRule>()
            for (case in cases) {
                val name = case.value.getValue("name").jsonPrimitive.content
                adapter.replay(case.value.getValue("input").jsonObject)
                worker.awaitIdle()
                val rule = checkNotNull(worker.last).rule
                if (rule != if (name in unsupported) ProjectionRule.Unsupported else ProjectionRule.Match) unexpected[name] = rule
            }
            assertTrue(unexpected.toString(), unexpected.isEmpty())
            assertEquals(67, worker.last?.compared)
            assertEquals(10, worker.last?.skipped)
        }
    }

    @Test fun realTriageComparesSectionRuleInstantGroupsCountsAndRelatedKeys() {
        val cases = FixtureReader.read("triage")
        assertEquals(92, cases.size)
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowTriageAdapter(worker)
            val unexpected = mutableMapOf<String, ProjectionRule>()
            for (case in cases) {
                val name = case.value.getValue("name").jsonPrimitive.content
                val input = case.value.getValue("input").jsonObject
                val sessions = input["sessions"]?.let { JsonCodec.decodeFromJsonElement<List<Session>>(it) }.orEmpty()
                val at = input["now"]?.let { Instant.parse(it.jsonPrimitive.content).toEpochMilli() } ?: 0L
                when (case.file) {
                    "triage.json" -> {
                        val task = JsonCodec.decodeFromJsonElement<Todo>(input.getValue("todo"))
                        val restored = input["restored_at"]?.let { Instant.parse(it.jsonPrimitive.content).toEpochMilli() } ?: 0L
                        val local = task.triage(sessions.associateBy { it.key }::get, at, restored)
                        adapter.observe(task, sessions, at, local, restored)
                    }
                    "groups.json" -> adapter.groups(JsonCodec.decodeFromJsonElement(input.getValue("todos")), sessions,
                        emptyList(), at, emptyMap(), input.getValue("include_quiet").jsonPrimitive.boolean)
                    "related.json" -> adapter.related(JsonCodec.decodeFromJsonElement(input.getValue("todo")))
                    else -> error("Unknown operation")
                }
                worker.awaitIdle()
                val rule = checkNotNull(worker.last).rule
                val unsupported = name == "missing_session_is_stopped" || name == "status_fallback_needs_you"
                if (rule != if (unsupported) ProjectionRule.Unsupported else ProjectionRule.Match) unexpected[name] = rule
            }
            assertTrue(unexpected.toString(), unexpected.isEmpty())
            assertEquals(90, worker.last?.compared)
            assertEquals(2, worker.last?.skipped)
        }
    }

    private fun ShadowDeepLinksAdapter.observe(url: String, profiles: List<HubLinks.Hub>, local: HubLinks.Result) {
        val caller = Thread.currentThread()
        observe(url, profiles.size, {
            check(Thread.currentThread() !== caller)
            profiles.map { it.id to it.addresses }
        }, {
            check(Thread.currentThread() !== caller)
            shadowLinkDecision(url, local)
        })
    }

    @Test fun shellParserAndRealJniAgreeOnAllSharedPairingsPagesAndRefusals() {
        val file = File(System.getProperty("persona.repo.root"), "spec/fixtures/deep-links/cases.json")
        val doc = Json.parseToJsonElement(file.readText()).jsonObject
        val profiles = doc.getValue("hubs").jsonObject
        val cases = doc.getValue("parse").jsonArray
        assertEquals(78, cases.size)
        ShadowProjectionWorker {}.use { worker ->
            val adapter = ShadowDeepLinksAdapter(worker)
            for (case in cases.map { it.jsonObject }) {
                val url = case.getValue("url").jsonPrimitive.content
                val paired = case.getValue("hubs").jsonArray.map { alias ->
                    val profile = profiles.getValue(alias.jsonPrimitive.content).jsonObject
                    HubLinks.Hub(profile.getValue("id").jsonPrimitive.content,
                        profile.getValue("addresses").jsonArray.map { it.jsonPrimitive.content })
                }
                adapter.observe(url, paired, HubLinks.parse(url, paired))
                worker.awaitIdle()
                assertEquals(case.getValue("name").jsonPrimitive.content, ProjectionRule.Match, worker.last?.rule)
            }
            assertEquals(78, worker.last?.compared)
        }
    }

    private fun ShadowEntriesAdapter.sample(rows: List<Session> = listOf(row), tasks: List<Todo> = listOf(todo),
        restored: Map<String, Long> = emptyMap()) {
        val local = assistantEntries("chat-private", "chat-private", tasks, rows, emptyList(), emptyList(), emptyList(), now.toEpochMilli())
        observe("chat-private", "chat-private", tasks, rows, emptyList(), emptyMap(), emptyList(), now.toEpochMilli(), restored, false, local)
    }

    @Test fun allNewDebugEntryPointsShareOneWorkerAndOnlyLogClosedDiagnostics() {
        val previous = ProjectionAdapters.enabled
        val caller = Thread.currentThread()
        val reports = mutableListOf<LogRecord>()
        val threads = mutableSetOf<Thread>()
        val logger = Logger.getLogger("PersonaCoreShadow")
        val recorder = object : Handler() {
            override fun publish(record: LogRecord) { reports.add(record); threads.add(Thread.currentThread()) }
            override fun flush() = Unit
            override fun close() = Unit
        }
        val sessions = listOf(row)
        val tasks = listOf(todo)
        val at = now.toEpochMilli()
        val entries = assistantEntries("chat-private", "chat-private", tasks, sessions, emptyList(), emptyList(), emptyList(), at)
        val placed = todo.triage({ row }, at)
        val result = HubLinks.parse(link, hubs)
        logger.addHandler(recorder)
        try {
            ProjectionAdapters.enabled = true
            ProjectionAdapters.entries("chat-private", "chat-private", tasks, sessions, emptyList(), emptyMap(), emptyList(),
                at, emptyMap(), false, entries)
            ProjectionAdapters.triageGroups(tasks, sessions, emptyList(), at, emptyMap())
            ProjectionAdapters.triage(todo, sessions.associateBy { it.key }, at, placed)
            ProjectionAdapters.deepLinks(link, hubs.size, { hubs.map { it.id to it.addresses } }, { shadowLinkDecision(link, result) })
            ProjectionAdapters.worker.awaitIdle()
            assertEquals(5, reports.size)
            assertNotEquals(caller, threads.single())
            val domains = listOf(ProjectionKind.Entries, ProjectionKind.TriageGroups, ProjectionKind.Triage, ProjectionKind.Related, ProjectionKind.DeepLinks)
            for ((i, event) in reports.withIndex()) {
                assertTrue(event.message, event.message.startsWith("ProjectionDiagnostic(domain=${domains[i]}, rule=Match, "))
                assertFalse(event.message.contains("private"))
                assertTrue(event.thrown == null && event.parameters == null)
            }
            assertSame(todo, (entries.needsYou.single() as persona.core.domain.tasks.NeedsYouEntry.Task).todo)
            assertEquals(result, HubLinks.parse(link, hubs))
        } finally {
            logger.removeHandler(recorder)
            ProjectionAdapters.enabled = previous
        }
    }

    @Test fun everyProjectedDecisionFieldDetectsInjectedDrift() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        val sessions = listOf(row)
        val at = now.toEpochMilli()
        val local = todo.triage({ row }, at)
        val cases = FixtureReader.read("entries")
        fun change(raw: String, field: String): String {
            val output = Json.parseToJsonElement(raw).jsonObject
            return JsonObject(output + (field to if (field == "last") JsonPrimitive(now.plusSeconds(1).toString())
                else JsonPrimitive("wrong-private"))).toString()
        }
        ShadowProjectionWorker { reports += it }.use { worker ->
            fun expect(rule: ProjectionRule) {
                worker.awaitIdle()
                assertEquals(rule, reports.last().rule)
                assertEquals(reports.size, reports.last().mismatches)
            }
            for ((field, rule) in mapOf("needs_you" to ProjectionRule.NeedsYou, "running" to ProjectionRule.Running,
                "shelved" to ProjectionRule.Shelved, "supervisor_review" to ProjectionRule.Review, "web_review" to ProjectionRule.Tray,
                "finished" to ProjectionRule.Finished, "finished_new" to ProjectionRule.Fresh, "web_verify" to ProjectionRule.Verify,
                "activity" to ProjectionRule.Activity, "tray" to ProjectionRule.Tray)) {
                val case = cases.first { candidate ->
                    val output = candidate.value.getValue("expected").jsonObject
                    output["android"] == null && output[field]?.let { it !is JsonArray || it.isNotEmpty() } == true &&
                        candidate.value.getValue("input").jsonObject.getValue("todos").jsonArray.none {
                            it.jsonObject["supervision"]?.jsonObject?.get("state") == JsonPrimitive("parked")
                        }
                }
                ShadowEntriesAdapter(worker) {
                    val output = Json.parseToJsonElement(RustCoreProjections.entries(it)).jsonObject
                    val wrong = if (field == "tray" || field == "activity") JsonObject(emptyMap()) else JsonArray(emptyList())
                    JsonObject(output + (field to wrong)).toString()
                }.replay(case.value.getValue("input").jsonObject)
                expect(rule)
            }
            val overridden = cases.first { it.value.getValue("name") == JsonPrimitive("supervisor_review_with_open_pr") }
            for ((field, rule) in mapOf("needs_you" to ProjectionRule.NeedsYou, "running" to ProjectionRule.Running,
                "supervisor_review" to ProjectionRule.Review)) {
                ShadowEntriesAdapter(worker) {
                    val output = Json.parseToJsonElement(RustCoreProjections.entries(it)).jsonObject
                    val lists = output.getValue("android").jsonObject
                    val changed = JsonObject(lists + (field to JsonArray(listOf(JsonPrimitive("wrong-private")))))
                    JsonObject(output + ("android" to changed)).toString()
                }.replay(overridden.value.getValue("input").jsonObject)
                expect(rule)
            }
            for (section in listOf("running", "verify", "parked", "review", "finished")) {
                ShadowEntriesAdapter(worker) {
                    val output = Json.parseToJsonElement(RustCoreProjections.entries(it)).jsonObject
                    val tray = output.getValue("tray").jsonObject
                    val changed = JsonObject(tray.getValue(section).jsonObject + ("n" to JsonPrimitive(-1)))
                    JsonObject(output + ("tray" to JsonObject(tray + (section to changed)))).toString()
                }.sample()
                expect(ProjectionRule.Tray)
            }
            ShadowEntriesAdapter(worker) {
                val output = Json.parseToJsonElement(RustCoreProjections.entries(it)).jsonObject
                JsonObject(output + ("web_parked" to JsonArray(listOf(JsonPrimitive("wrong-private"))))).toString()
            }.sample()
            expect(ProjectionRule.Parked)
            for ((field, rule) in mapOf("section" to ProjectionRule.Section, "rule" to ProjectionRule.Decision, "last" to ProjectionRule.LastActivity)) {
                ShadowTriageAdapter(worker) { change(RustCoreProjections.triage(it), field) }.observe(todo, sessions, at, local)
                expect(rule)
            }
            for (field in listOf("sections", "open", "shelved", "finished", "cancelled")) {
                ShadowTriageAdapter(worker) { change(RustCoreProjections.triage(it), field) }
                    .groups(listOf(todo), sessions, emptyList(), at, emptyMap())
                expect(if (field == "sections") ProjectionRule.Groups else ProjectionRule.Counts)
            }
            ShadowTriageAdapter(worker) { change(RustCoreProjections.triage(it), "keys") }.related(todo)
            expect(ProjectionRule.RelatedKeys)
            for (field in listOf("page", "hub", "machine", "session", "at", "view")) {
                ShadowDeepLinksAdapter(worker) {
                    val output = Json.parseToJsonElement(RustCoreProjections.deepLinks(it)).jsonObject
                    val page = output.getValue("page").jsonObject
                    check(field in page)
                    JsonObject(mapOf("page" to JsonObject(page + (field to JsonPrimitive("wrong-private"))))).toString()
                }.observe(link, hubs, HubLinks.parse(link, hubs))
                expect(ProjectionRule.Page)
            }
            val external = "https://other.example.com/private"
            ShadowDeepLinksAdapter(worker) { change(RustCoreProjections.deepLinks(it), "reason") }
                .observe(external, hubs, HubLinks.parse(external, hubs))
            expect(ProjectionRule.Refusal)
            assertFalse(reports.toString().contains("private"))
        }
    }

    @Test fun newDomainsFailClosedOnRefusalThrownExceptionAndMalformedReply() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports += it }.use { worker ->
            for (response in listOf("", "{private", null)) {
                val project: (String) -> String = { response ?: error("exception-private") }
                ShadowEntriesAdapter(worker, project).sample()
                ShadowTriageAdapter(worker, project).observe(todo, listOf(row), now.toEpochMilli(), todo.triage({ row }, now.toEpochMilli()))
                ShadowTriageAdapter(worker, project).groups(listOf(todo), listOf(row), emptyList(), now.toEpochMilli(), emptyMap())
                ShadowTriageAdapter(worker, project).related(todo)
                ShadowDeepLinksAdapter(worker, project).observe(link, hubs, HubLinks.parse(link, hubs))
                worker.awaitIdle()
                assertEquals(List(5) { if (response == "") ProjectionRule.Rejected else ProjectionRule.Failure }, reports.takeLast(5).map { it.rule })
            }
            assertEquals(15, reports.last().failures)
            assertEquals(0, reports.last().compared)
            assertFalse(reports.toString().contains("private"))
            assertTrue(ProjectionDiagnostic::class.java.declaredFields.all { it.type.isEnum || it.type == Int::class.javaPrimitiveType })
        }
    }

    @Test fun mixedScopesMissingRowsAndByteOrRecordOverflowNeverCallJni() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        val never: (String) -> String = { error("unexpected native call") }
        val at = now.toEpochMilli()
        val big = "€".repeat(1_400_000) // Fewer than four million UTF-16 units, more than 4 MiB on the wire.
        val huge = todo.copy(title = big)
        val local = todo.triage({ row }, at)
        ShadowProjectionWorker { reports += it }.use { worker ->
            val entries = ShadowEntriesAdapter(worker, never)
            val triage = ShadowTriageAdapter(worker, never)
            val links = ShadowDeepLinksAdapter(worker, never)
            for (rows in listOf(emptyList(), listOf(row, row.copy(sessionId = "other", manager = "another")),
                listOf(row.copy(foldedUnder = "missing")), List(4097) { row })) {
                entries.sample(rows)
                triage.observe(todo, rows, at, local)
                triage.groups(listOf(todo), rows, emptyList(), at, emptyMap())
                worker.awaitIdle()
            }
            entries.sample(tasks = listOf(huge))
            entries.sample(restored = mapOf(todo.id to at))
            triage.observe(huge, listOf(row), at, local)
            triage.groups(listOf(huge), listOf(row), emptyList(), at, emptyMap())
            triage.groups(listOf(todo), listOf(row), listOf(card), at, emptyMap())
            triage.related(huge)
            links.observe(link, listOf(HubLinks.Hub("paired", List(4097) { "" })), HubLinks.parse(link, hubs))
            links.observe(link, listOf(HubLinks.Hub("paired", listOf(big))), HubLinks.parse(link, hubs))
            worker.awaitIdle()
            assertEquals(20, reports.last().skipped)
            assertEquals(0, reports.last().dropped)
            assertTrue(reports.all { it.rule == ProjectionRule.Unsupported })
        }
    }

    @Test fun incompleteTaskIdentityAndUntrimmedConversationScopesNeverReachNative() {
        val never: (String) -> String = { error("unexpected JNI call") }
        val at = now.toEpochMilli()
        val sessions = listOf(row)
        val tasks = listOf(todo)
        ShadowProjectionWorker {}.use { worker ->
            val triage = ShadowTriageAdapter(worker, never)
            val entries = ShadowEntriesAdapter(worker, never)
            for (partial in listOf(todo.copy(createdAt = null), todo.copy(updatedAt = null), todo.copy(id = " "))) {
                triage.related(partial)
                triage.observe(partial, sessions, at, partial.triage({ row }, at))
                triage.groups(listOf(partial), sessions, emptyList(), at, emptyMap())
                entries.sample(tasks = listOf(partial))
                worker.awaitIdle()
            }
            for ((chat, main) in listOf(" chat-private" to "chat-private", "chat-private" to "chat-private ")) {
                val local = assistantEntries(chat, main, tasks, sessions, emptyList(), emptyList(), emptyList(), at)
                entries.observe(chat, main, tasks, sessions, emptyList(), emptyMap(), emptyList(), at, emptyMap(), false, local)
            }
            worker.awaitIdle()
            assertEquals(14, worker.last?.skipped)
            assertEquals(0, worker.last?.failures)
        }
    }

    @Test fun androidOnlyRoutesAndDifferentSafetyPoliciesAreUnsupportedNotMatches() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        val urls = listOf("persona://open/overview", "persona://open/inbox?view=history", "persona://open/%252e%252e/todos",
            "persona://open/agents?hub=hub-private&hub=other", "persona://open?session=x", "file:///private",
            "persona://open/todos?mode=day", "persona://open/settings?tab=plugins",
            "persona://open/agents?%ZZ=1", "persona://open/agents?a%=1", "persona://open/agents?%C3=1",
            "persona://open/t/m/space/slot", "persona://open/subscriptions", "persona://open/tasks/id",
            "persona://open/settings?tab=messaging", "persona://open/settings?tab=shortcuts",
            "persona://open/settings?tab=extensions&plugin=item", "persona://open/settings?tab=integrations&integration=ext:item",
            "persona://open/settings/integrations/-sent", "persona://open/settings/connectors/demo",
            "persona://open?route=%2Fsettings%2Fconnectors%40work", "persona://open?route=%2Fsubscriptions",
            "persona://open?machine=m&session=", "persona://open?machine=m&session=..", " persona://open/agents ")
        val owners = File(System.getProperty("persona.repo.root"), "spec/fixtures/deep-links/owner-paths.json")
        val ownerCases = Json.parseToJsonElement(owners.readText()).jsonObject.getValue("parse").jsonArray
        assertEquals(12, ownerCases.size)
        ShadowProjectionWorker { reports += it }.use { worker ->
            val observer = ShadowDeepLinksAdapter(worker)
            for (url in urls + ownerCases.map { it.jsonObject.getValue("url").jsonPrimitive.content }) {
                observer.observe(url, hubs, HubLinks.parse(url, hubs))
                worker.awaitIdle()
            }
            observer.observe(link, hubs + hubs, HubLinks.parse(link, hubs + hubs))
            observer.observe(link, listOf(HubLinks.Hub("", emptyList())), HubLinks.parse(link, emptyList()))
            worker.awaitIdle()
            assertEquals(urls.size + ownerCases.size + 2, reports.last().skipped)
            assertTrue(reports.all { it.rule == ProjectionRule.Unsupported })
        }
    }

    @Test fun liveSideCardAndModelEntryPointsUseTheSameWorkerWithoutReturningNativeValues() {
        val previous = ProjectionAdapters.enabled
        val worker = ProjectionAdapters.worker
        val side = row.copy(sessionId = "side", foldedAs = "side", foldedUnder = row.sessionId, bot = null)
        val parent = row.copy(children = persona.core.contracts.SessionChildren(total = 1, needsYou = 1, sides = 1, sidesNeedsYou = 1))
        val rows = listOf(parent, side).map(::AgentSession)
        val listed = persona.core.domain.sort.foldRows(rows, hierarchy = true)
        val held = persona.core.domain.sort.sideSessions(listOf(side), parent.key)
        val rollup = persona.core.domain.sort.sideRollup(parent, held)
        try {
            ProjectionAdapters.enabled = true
            ProjectionAdapters.sideFold(rows, listed, true)
            ProjectionAdapters.sidePanel(parent, listOf(side), held, rollup)
            ProjectionAdapters.cardRoutes(listOf(card.copy(sessionId = "side", foldedUnder = row.sessionId, foldedAs = "side")), true)
            ProjectionAdapters.cardActions(card.copy(kind = "plan"), false)
            ProjectionAdapters.modelCompact("Example Model")
            ProjectionAdapters.replyModel("example-model", "Example Model")
            worker.awaitIdle()
            val end = checkNotNull(worker.last)
            assertEquals(ProjectionKind.ModelSame, end.domain)
            assertTrue(end.compared >= 7)
            assertEquals(0, end.mismatches + end.failures + end.dropped)
            assertSame(side, held.single())
            assertEquals(parent, listed.single().session)
        } finally { ProjectionAdapters.enabled = previous }
    }

    @Test fun realCountsRepositoryAndChatHooksUseOnePrivateWorkerWithoutChangingKeptViews() = runBlocking {
        val previous = ProjectionAdapters.enabled
        val worker = ProjectionAdapters.worker
        val logger = Logger.getLogger("PersonaCoreShadow")
        val reports = mutableListOf<LogRecord>()
        val threads = mutableSetOf<Thread>()
        val caller = Thread.currentThread()
        val recorder = object : Handler() {
            override fun publish(record: LogRecord) { reports.add(record); threads.add(Thread.currentThread()) }
            override fun flush() = Unit
            override fun close() = Unit
        }
        val first = CountsView(epoch = CountsEpoch("epoch-private"), rev = 5,
            counts = CountsViewCounts(agentsNeedsYou = CountsViewCount(3)))
        val connection = object : HubConnection {
            override val state = MutableStateFlow(ConnectionState.Online)
            override val events = MutableSharedFlow<ServerEvent>()
            override val latestCountsViews = mapOf("manager-private" to first, "other" to first, "old" to first)
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = false
        }
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        worker.awaitIdle()
        logger.addHandler(recorder)
        try {
            ProjectionAdapters.enabled = true
            val repo = CountsViewRepository("hub-private", connection, scope)
            repo.awaitRestored()
            connection.events.emit(CountsEvent("manager-private", null))
            connection.events.emit(CountsEvent("manager-private", first.copy(build = "ignored-private")))
            connection.events.emit(Hello(features = listOf(CountsViewFeature)))
            assertSame(first, repo.views.value["hub-private"]?.get("manager-private"))
            val newer = first.copy(rev = 6)
            connection.events.emit(CountsEvent("manager-private", newer))
            worker.awaitIdle()
            assertEquals(7, reports.size)
            repo.syncRoster(ManagerRoster(listOf(HubManager("manager-private", online = false), HubManager("old", online = true))),
                setOf(CountsViewFeature))
            assertEquals(mapOf("hub-private" to mapOf("manager-private" to newer)), repo.views.value)
            repo.clearHub("hub-private")
            assertTrue(repo.views.value.isEmpty())
            worker.awaitIdle()
            ProjectionAdapters.toolNames("Bash", Json.parseToJsonElement("""{"command":"command-private"}"""))
            ProjectionAdapters.linkRouting("https://example.com/path-private") { ObservedLink.Public }
            ProjectionAdapters.permissionTitle { ObservedTitle("todo_create", "", ObservedTitle.Choice.Create) }
            worker.awaitIdle()
            val domains = List(7) { ProjectionKind.CountsViews } + listOf(ProjectionKind.CountsRoster, ProjectionKind.CountsViews,
                ProjectionKind.ToolHumanize, ProjectionKind.ToolLabel, ProjectionKind.ToolSubject, ProjectionKind.ToolCommand,
                ProjectionKind.ToolArguments, ProjectionKind.LinkRouting, ProjectionKind.PermissionTitle)
            assertEquals(domains.size, reports.size)
            assertNotEquals(caller, threads.single())
            for ((index, record) in reports.withIndex()) {
                assertTrue(record.message, record.message.startsWith("ProjectionDiagnostic(domain=${domains[index]}, rule=Match, "))
                assertFalse(record.message.contains("private"))
                assertTrue(record.thrown == null && record.parameters == null)
            }
            ProjectionAdapters.enabled = false
            connection.events.emit(CountsEvent("manager-private", first))
            worker.awaitIdle()
            assertSame(first, repo.views.value["hub-private"]?.get("manager-private"))
            assertEquals(domains.size, reports.size)
        } finally {
            scope.cancel()
            logger.removeHandler(recorder)
            ProjectionAdapters.enabled = previous
        }
    }

    @Test fun everyAcceptedPrefixIsFifoAndReportsEachDropExactlyOnce() {
        for (capacity in 1..4) for (submitted in 1..6) {
            val release = CountDownLatch(1)
            val events = mutableListOf<ProjectionDiagnostic>()
            val worker = ShadowProjectionWorker(capacity) { events.add(it) }
            worker.use {
                try {
                    repeat(submitted) { index ->
                        worker.submit(ProjectionKind.InboxList, index) {
                            check(release.await(10, TimeUnit.SECONDS))
                            ProjectionRule.Match
                        }
                    }
                } finally { release.countDown() }
                worker.awaitIdle()
                worker.awaitIdle()
                val accepted = minOf(capacity, submitted)
                assertEquals((0 until accepted).toList(), events.map { it.records })
                assertEquals(submitted - accepted, events.last().dropped)
                assertEquals(accepted, events.last().compared)
            }
            worker.submit(ProjectionKind.InboxBar, 0) { error("closed worker must not run") }
            assertEquals(minOf(capacity, submitted), events.size)
        }
    }

    @Test fun blockedNativeCallDoesNotBlockProducerOrTurnQueueLossIntoParity() {
        val started = CountDownLatch(1)
        val release = CountDownLatch(1)
        val events = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker(capacity = 2) { events.add(it) }.use { worker ->
            try {
                worker.submit(ProjectionKind.SessionSearch, 1) {
                    started.countDown()
                    check(release.await(10, TimeUnit.SECONDS))
                    ProjectionRule.Match
                }
                assertTrue(started.await(10, TimeUnit.SECONDS))
                worker.submit(ProjectionKind.InboxBar, 0) { ProjectionRule.Match }
                worker.submit(ProjectionKind.NeedsYou, 0) { error("overflow must not run") }
                assertTrue(events.isEmpty())
            } finally { release.countDown() }
            worker.awaitIdle()
            assertEquals(listOf(ProjectionKind.SessionSearch, ProjectionKind.InboxBar), events.map { it.domain })
            assertEquals(1, events.last().dropped)
            assertEquals(2, events.last().compared)
        }
    }
}
