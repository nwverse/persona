package persona.core.data

import java.time.Instant
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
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
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.api.HubPreferenceSet
import persona.core.contracts.withAgentViews
import persona.core.domain.FixtureReader
import persona.core.domain.inbox.InboxBar
import persona.core.domain.inbox.InboxGroup
import persona.core.domain.inbox.InboxInteraction
import persona.core.domain.inbox.InboxItem
import persona.core.domain.inbox.InboxListSettings
import persona.core.domain.inbox.buildInboxList
import persona.core.domain.sort.AgentSession
import persona.core.inbox.InboxSnapshot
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
