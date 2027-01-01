package persona.core.data

import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.long
import kotlinx.serialization.json.longOrNull
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Item
import persona.core.domain.StarPromptEvent
import persona.core.domain.StarPromptState
import persona.core.domain.StarPromptStep
import persona.core.domain.injectedOf
import persona.core.domain.starPromptAfter
import persona.core.rustcore.RustCoreProjections

class NoticePromptNameProjectionTest {
    private fun fixture(path: String) = Json.parseToJsonElement(File(System.getProperty("persona.repo.root"), path).readText()).jsonObject
    private fun JsonObject.field(name: String) = getValue(name).jsonPrimitive
    private val before = StarPromptState(launches = 19)
    private val launch = StarPromptEvent.Launch
    private val now = 1_798_761_600_000L
    private val after = starPromptAfter(before, launch, now)

    @Test fun comparesTheCompleteParsedNoticeIncludingTheFrozenRestartLineAndOrdinaryNulls() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val notices = ShadowInjectedAdapter(worker)
            val cases = fixture("spec/fixtures/injected/cases.json").getValue("cases").jsonArray
            for (row in cases) {
                val text = row.jsonObject.getValue("input").jsonObject.field("text").content
                val item = Item("message", role = "user", kind = "text", text = text)
                val local = injectedOf(item)
                notices.observe(text, local)
                worker.awaitIdle()
                val frozen = row.jsonObject.field("name").content == "system_lost_tasks"
                assertEquals(if (frozen) ProjectionRule.NoticeLine else ProjectionRule.Match, reports.last().rule)
            }
            assertEquals(18, reports.last().compared)
            assertEquals(1, reports.last().mismatches)
            val text = cases.first().jsonObject.getValue("input").jsonObject.field("text").content
            val notice = checkNotNull(injectedOf(Item("n", role = "user", kind = "text", text = text)))
            notices.observe(text, null)
            notices.observe(text, notice.copy(title = "private"))
            notices.observe("ordinary", notice)
            notices.observe(text, notice.copy(kind = "extension_event"))
            notices.observe(text, notice.copy(kind = "system", state = "supervise"))
            notices.observe("<persona-context kind=\"message-source\">invalid</persona-context>\n$text", null)
            notices.observe("🦀".repeat(16_385), null)
            notices.observe("\ud800", null)
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.NoticeRecognition, ProjectionRule.NoticeFields, ProjectionRule.NoticeRecognition) +
                List(5) { ProjectionRule.Unsupported }, reports.drop(18).map { it.rule })
            assertFalse(reports.toString().contains("private"))
        }
    }

    @Test fun onlyAnEmptyWakeTitleIsAbsentOnTheSharedWire() {
        val empty = "⏰（Persona 叫醒你，第 1 次）你上一轮停下时说在等「」"
        val space = empty.replace("「」", "「 」")
        val parsed = checkNotNull(injectedOf(Item("wake", role = "user", kind = "text", text = empty)))
        val spaced = checkNotNull(injectedOf(Item("wake", role = "user", kind = "text", text = space)))
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val notices = ShadowInjectedAdapter(worker)
            notices.observe(empty, parsed)
            notices.observe(space, spaced)
            notices.observe(empty, spaced)
            notices.observe(space, parsed)
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.Match, ProjectionRule.Match, ProjectionRule.NoticeFields, ProjectionRule.NoticeFields),
                reports.map { it.rule })
            assertEquals("", parsed.title)
            assertEquals(" ", spaced.title)
        }
    }

    @Test fun promptReplaysTheOriginalStateEventAndInstantEvenAtTheCooldownBoundary() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            var sent: JsonObject? = null
            val prompts = ShadowStarPromptAdapter(worker) { raw ->
                sent = Json.parseToJsonElement(raw).jsonObject
                RustCoreProjections.starPrompt(raw)
            }
            for (element in fixture("spec/fixtures/star-prompt/cases.json").getValue("cases").jsonArray) {
                val row = element.jsonObject
                val s = row.getValue("state").jsonObject
                val state = StarPromptState(s.field("launches").int, s.field("threshold").int, s.field("snoozedUntil").longOrNull,
                    s.field("done").boolean, s.field("pillHidden").boolean, s.field("welcomed").boolean)
                val instant = row.field("now").long
                val event = StarPromptEvent.entries.singleOrNull { JsonPrimitive(it.key) == row.getValue("event") }
                prompts.observe(state, event, instant, event?.let { starPromptAfter(state, it, instant) } ?: StarPromptStep(state))
                worker.awaitIdle()
                assertEquals(row.filterKeys { it in setOf("state", "event", "now") }, sent)
                assertEquals(ProjectionRule.Match, reports.last().rule)
            }
            assertEquals(13, reports.size)
            for (instant in listOf(now - 1, now, now + 1, Long.MAX_VALUE - 259_200_000L)) {
                for (event in StarPromptEvent.entries) for (count in listOf(0, 19, 20, 40, Int.MAX_VALUE - 1)) {
                    val state = StarPromptState(launches = count, snoozedUntil = now)
                    prompts.observe(state, event, instant, starPromptAfter(state, event, instant))
                    worker.awaitIdle()
                }
            }
            assertEquals(113, reports.last().compared)
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
            prompts.observe(before, launch, now, after.copy(state = before))
            prompts.observe(before, launch, now, after.copy(toast = true))
            ShadowStarPromptAdapter(worker) { RustCoreProjections.starPrompt(it).replace("\"card\":true", "\"card\":false") }
                .observe(before, launch, now, after)
            prompts.observe(before, launch, -1, after)
            prompts.observe(before.copy(launches = -1), launch, now, after)
            prompts.observe(before, StarPromptEvent.Later, Long.MAX_VALUE, starPromptAfter(before, StarPromptEvent.Later, Long.MAX_VALUE))
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.PromptState, ProjectionRule.PromptToast, ProjectionRule.PromptVisibility) +
                List(3) { ProjectionRule.Unsupported }, reports.drop(113).map { it.rule })
        }
    }

    @Test fun bothNameReadersUseSessionAliasesButKeepTheirActualSpellingAndLabels() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            var tick = 0L
            val names = ShadowAgentNamesAdapter(worker, { tick })
            val catalog = fixture("spec/fixtures/agent-names/names.json").getValue("names").jsonObject
            for ((kind, name) in catalog) {
                names.observe(ProjectionKind.ExecutionName, kind, null, name.strictText())
                worker.awaitIdle()
            }
            assertEquals(10, reports.size)
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
            repeat(1_000) {
                names.observe(ProjectionKind.ExecutionName, "pi_web", null, "Pi")
                names.observe(ProjectionKind.SessionName, "pi_web", null, "pi")
            }
            names.observe(ProjectionKind.SessionName, "pi_web", null, "private")
            names.observe(ProjectionKind.ExecutionName, "other", "private", "private")
            names.observe(ProjectionKind.ExecutionName, "other", "other-label", "private")
            names.observe(ProjectionKind.SessionName, "", null, "Claude Code")
            tick += 1_000_000_000L
            names.observe(ProjectionKind.ExecutionName, "pi_web", null, "Pi")
            names.observe(ProjectionKind.ExecutionName, "\ud800", null, "invalid")
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.AgentSpelling, ProjectionRule.Match, ProjectionRule.AgentName, ProjectionRule.Match,
                ProjectionRule.AgentName, ProjectionRule.Match, ProjectionRule.AgentSpelling, ProjectionRule.Unsupported),
                reports.drop(10).map { it.rule })
            assertFalse(reports.toString().contains("private"))
        }
    }

    @Test fun malformedRepliesAreFailuresNotSuccessfulComparisons() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        val prompt = """{"state":{"launches":20,"threshold":20,"snoozedUntil":null,"done":false,"pillHidden":false,"welcomed":false},"pill":true,"card":true,"toast":false}"""
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val invalid = listOf(null, "", "{", "{}", "[]", "true", "1", "\"\"", "\"\ud800\"",
                """{"kind":"system","state":"once","line":"private"}""",
                """{"kind":"system","state":"lost_tasks","line":"private","detail":"invalid"}""",
                """{"kind":"system","state":"lost_tasks","line":"a","line":"b"}""",
                prompt.replace(":20,", ":\"20\","), prompt.replace("null", "-1"), prompt.replace(":true", ":\"true\""),
                prompt.replace("\"toast\"", "\"unknown\""))
            for (bad in invalid) {
                val project = { _: String -> bad ?: error("private") }
                ShadowInjectedAdapter(worker, project).observe("private", null)
                ShadowStarPromptAdapter(worker, project).observe(before, launch, now, after)
                ShadowAgentNamesAdapter(worker, project = project).observe(ProjectionKind.SessionName, "private", null, "private")
                worker.awaitIdle()
                assertEquals(List(3) { if (bad == "") ProjectionRule.Rejected else ProjectionRule.Failure }, reports.takeLast(3).map { it.rule })
            }
            ShadowStarPromptAdapter(worker) { JsonNull.toString() }.observe(before, launch, now, after)
            ShadowAgentNamesAdapter(worker) { JsonNull.toString() }.observe(ProjectionKind.ExecutionName, "a", null, "a")
            worker.awaitIdle()
            assertEquals(50, reports.last().failures)
            assertEquals(0, reports.last().compared + reports.last().skipped + reports.last().dropped)
            assertFalse(reports.toString().contains("private"))
        }
    }

    @Test fun oneBlockedWorkerDropsAllReadersWithoutRunningJniOnTheCaller() {
        val entered = CountDownLatch(1)
        val release = CountDownLatch(1)
        val caller = Thread.currentThread()
        val threads = mutableSetOf<Thread>()
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker(4) { threads.add(Thread.currentThread()); reports.add(it) }.use { worker ->
            var calls = 0
            fun track(project: (String) -> String): (String) -> String = { request ->
                threads.add(Thread.currentThread())
                calls++
                entered.countDown()
                check(release.await(10, TimeUnit.SECONDS))
                project(request)
            }
            val notices = ShadowInjectedAdapter(worker, track(RustCoreProjections::injected))
            val prompts = ShadowStarPromptAdapter(worker, track(RustCoreProjections::starPrompt))
            val names = ShadowAgentNamesAdapter(worker, project = track(RustCoreProjections::agentNames))
            fun batch(n: Int) {
                notices.observe("https://example.com/private", null)
                prompts.observe(before, launch, now, after)
                names.observe(ProjectionKind.ExecutionName, "private-$n", null, "private-$n")
                names.observe(ProjectionKind.SessionName, "private-$n", null, "private-$n")
            }
            try {
                batch(0)
                assertTrue(entered.await(5, TimeUnit.SECONDS))
                repeat(100) { batch(it + 1) }
                assertEquals(1, calls)
            } finally { release.countDown() }
            worker.awaitIdle()
            assertEquals(4, calls)
            assertEquals(listOf(ProjectionKind.Injected, ProjectionKind.StarPrompt, ProjectionKind.ExecutionName, ProjectionKind.SessionName),
                reports.map { it.domain })
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
            assertEquals(400, reports.last().dropped)
            assertNotEquals(caller, threads.single())
            assertEquals("PersonaProjectionShadow", threads.single().name)
            assertTrue(ProjectionDiagnostic::class.java.declaredFields.all { it.type.isEnum || it.type == Int::class.java })
            assertFalse(reports.toString().contains("private"))
        }
    }
}
