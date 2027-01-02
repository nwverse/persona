package persona.core.data

import java.io.File
import java.time.Instant
import java.time.ZoneId
import java.time.ZoneOffset
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.ConversationBranch
import persona.core.contracts.FeedItem
import persona.core.contracts.HeldAgentMessage
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.MessageSource
import persona.core.contracts.Session
import persona.core.contracts.SessionCompaction
import persona.core.contracts.TailBranch
import persona.core.contracts.UndeliveredReason
import persona.core.domain.rewind.BranchView
import persona.core.domain.rewind.Rewind
import persona.core.domain.rewind.SelectedBranch
import persona.core.rustcore.RustCoreProjections

class RewindForwardTimeProjectionTest {
    private val now = Instant.parse("2026-12-05T12:00:00.123456789Z")
    private val session = Session(sessionId = "s", state = "idle", title = "private")
    private val item = Item("u", role = "user", kind = "text", text = "private")
    private val block = ObservedForwardBlock("forward", "private", "persona://session/m/s", "i", mapOf("custom" to "&"),
        "private", ObservedForwardOrigin("m", "s", "i"))
    private val xml = """<persona-context kind="forward" title="private" url="persona://session/m/s" msg="i" custom="&amp;">
private
</persona-context>"""
    private val parsed = ObservedForwardRead(listOf(block), listOf(listOf(0)), "")
    private fun fixture(path: String) = Json.parseToJsonElement(File(System.getProperty("persona.repo.root"), path).readText())
        .jsonObject.getValue("cases").jsonArray.map { it.jsonObject.getValue("input").jsonObject }
    private fun JsonObject.flag(key: String) = getValue(key).jsonPrimitive.boolean

    @Test fun liveEditFlagsAndTheActualSelectedBranchGoThroughJniWithoutBodies() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val rewind = ShadowRewindAdapter(worker) { input ->
                check("private" !in input && "\"text\":" !in input && "\"body\":" !in input && "preview" !in input)
                RustCoreProjections.rewindEdit(input)
            }
            for (input in fixture("spec/fixtures/rewind-edit/eligibility.json")) {
                val s = input.getValue("session").jsonObject
                val row = input.getValue("item").jsonObject
                val live = JsonCodec.decodeFromJsonElement<Session>(s)
                val source = row.getValue("source_kind").strictText()
                val message = Item(row.getValue("id").strictText(), role = row.getValue("role").strictText(),
                    kind = row.getValue("kind").strictText(), text = row.getValue("text").strictText(),
                    queued = row.flag("queued"), wake = row.flag("wake"), from = row.getValue("from").strictText(),
                    source = if (source.isEmpty()) null else MessageSource(source), beforeCompact = row.flag("before_compact"),
                    retiredSegment = row.flag("retired_segment"))
                val readOnly = s.flag("read_only") || input.getValue("viewer_role").strictText() != "full"
                val sending = s.flag("local_sending")
                val queued = s.flag("has_queued_messages") || s.flag("has_pending_input")
                val images = row.flag("has_images")
                val only = row.flag("image_only")
                val local = Rewind.eligibility(live, message, readOnly = readOnly, localSending = sending, localQueued = queued,
                    hasImages = images, imageOnly = only, assistant = s.flag("assistant"))
                rewind.edit(live, message, readOnly, sending, queued, s.flag("assistant"), images, only, local)
                worker.awaitIdle()
                assertEquals(ProjectionRule.Match, reports.last().rule)
            }
            val held = HeldAgentMessage("h", text = "private")
            for (live in listOf(session.copy(compaction = SessionCompaction("running")), session.copy(pendingInput = true),
                session.copy(undelivered = listOf(held)), session.copy(undelivered = listOf(held.copy(reason = UndeliveredReason.SWITCH_PENDING))),
                session.copy(queued = listOf("private"), queuedRelayed = 1), session.copy(queued = listOf("private")))) {
                rewind.edit(live, item, false, false, false, false, false, false, Rewind.eligibility(live, item))
            }
            worker.awaitIdle()
            assertEquals(42, reports.size)
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
            val guest = session.copy(guest = true)
            val picture = item.copy(kind = "image", text = null)
            rewind.edit(guest, picture, false, false, false, false, false, false, Rewind.eligibility(guest, picture))
            worker.awaitIdle()
            assertEquals(ProjectionRule.EditAction, reports.last().rule)
            for (input in fixture("spec/fixtures/rewind-edit/branch_view.json")) {
                val items = JsonCodec.decodeFromJsonElement<List<Item>>(input.getValue("active_items"))
                val feed = JsonCodec.decodeFromJsonElement<List<FeedItem>>(input.getValue("active_feed"))
                val tails = JsonCodec.decodeFromJsonElement<List<TailBranch>>(input.getValue("tail_branches"))
                val payloads = JsonCodec.decodeFromJsonElement<Map<String, ConversationBranch>>(input.getValue("branch_payloads"))
                val selection = input["selected_branch"]?.takeUnless { it === JsonNull }?.jsonObject?.let {
                    SelectedBranch(it.getValue("group_id").strictText(), it.getValue("branch_id").strictText())
                }
                val local = BranchView.resolve(items, feed, tails, payloads, selection)
                rewind.view(items, feed, tails, selection, payloads[selection?.branchId], local)
                worker.awaitIdle()
                // ConversationBranch lacks the optional totals. Never synthesize them from the local banner.
                assertEquals(if (local.viewingHistory && tails.isNotEmpty()) ProjectionRule.BranchControls else ProjectionRule.Match,
                    reports.last().rule)
            }
            assertEquals(51, reports.size)
            val active = BranchView.resolve(listOf(item))
            rewind.view(listOf(item), emptyList(), emptyList(), null, null, active.copy(visibleItems = emptyList()))
            rewind.view(listOf(item), emptyList(), emptyList(), null, null, active.copy(composerReadOnly = true))
            rewind.view(List(4097) { item }, emptyList(), emptyList(), null, null, active)
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.BranchRows, ProjectionRule.BranchSelection, ProjectionRule.Unsupported),
                reports.takeLast(3).map { it.rule })
        }
    }

    @Test fun forwardChecksXmlAttributesOriginsGroupsAndRemainderSeparately() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val forward = ShadowForwardAdapter(worker)
            forward.write(xml) { block }
            forward.write(xml + "!") { block }
            forward.read(xml, 1) { parsed }
            forward.read(xml, 1) { ObservedForwardRead(listOf(block), emptyList(), "") }
            forward.read(xml + "\n\nnote", 1) { parsed }
            forward.read(xml.replace("private", "changed"), 1) { parsed }
            forward.read(xml, 1) { ObservedForwardRead(listOf(ObservedForwardBlock("forward", block.title, block.url,
                block.msg, block.attributes, block.text)), parsed.groups, "") }
            forward.read("\ud800", 1) { parsed }
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.Match, ProjectionRule.ForwardXml, ProjectionRule.Match, ProjectionRule.ForwardGroups,
                ProjectionRule.ForwardRest, ProjectionRule.ForwardBlocks, ProjectionRule.ForwardOrigin, ProjectionRule.Unsupported),
                reports.map { it.rule })
            assertFalse(reports.toString().contains("private"))
        }
    }

    @Test fun compareTheSelectedTimeFormWithoutRoundingOrResamplingTheInstants() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            val times = ShadowTimeRuleAdapter(worker) { raw ->
                check(Json.parseToJsonElement(raw).jsonObject.getValue("now").strictText() == now.toString())
                RustCoreProjections.timeRule(raw)
            }
            for (kind in listOf(ProjectionKind.ChatTime, ProjectionKind.AgentTime)) {
                fun sample(ms: Long, unit: TimeUnit?, count: Long, zone: ZoneId = ZoneOffset.UTC) =
                    times.observe(kind, now.minusMillis(ms), now, zone, unit, count)
                sample(44_999, TimeUnit.SECONDS, 0)
                sample(45_000, TimeUnit.SECONDS, 0)
                sample(60_000, TimeUnit.MINUTES, 1)
                sample(90_000, TimeUnit.MINUTES, 1)
                sample(3_600_000, TimeUnit.HOURS, 1)
                sample(60_000, TimeUnit.MINUTES, 1, ZoneOffset.ofHours(12))
                sample(86_400_000, TimeUnit.DAYS, 1)
                sample(-1, TimeUnit.SECONDS, 0)
                worker.awaitIdle()
                assertEquals(listOf(ProjectionRule.Match, ProjectionRule.TimeForm, ProjectionRule.Match, ProjectionRule.TimeCount,
                    ProjectionRule.Match, ProjectionRule.TimeForm, ProjectionRule.TimeForm, ProjectionRule.Match), reports.takeLast(8).map { it.rule })
            }
            times.observe(ProjectionKind.ChatTime, now.minusSeconds(172800), now, ZoneOffset.UTC, null, 0)
            times.observe(ProjectionKind.ChatTime, now.minusSeconds(365 * 86400), now, ZoneOffset.UTC, null, 0)
            times.observe(ProjectionKind.ChatTime, Instant.MIN, now, ZoneOffset.UTC, null, 0)
            worker.awaitIdle()
            assertEquals(listOf(ProjectionRule.Match, ProjectionRule.TimeCalendar, ProjectionRule.Unsupported), reports.takeLast(3).map { it.rule })
        }
    }

    private fun batch(worker: ShadowProjectionWorker, wrap: ((String) -> String) -> (String) -> String) {
        val rewind = ShadowRewindAdapter(worker, wrap(RustCoreProjections::rewindEdit))
        val forward = ShadowForwardAdapter(worker, wrap(RustCoreProjections::forward))
        val times = ShadowTimeRuleAdapter(worker, wrap(RustCoreProjections::timeRule))
        rewind.edit(session, item, false, false, false, false, false, false, Rewind.eligibility(session, item))
        rewind.view(listOf(item), emptyList(), emptyList(), null, null, BranchView.resolve(listOf(item)))
        forward.write(xml) { block }
        forward.read(xml, 1) { parsed }
        times.observe(ProjectionKind.ChatTime, now, now, ZoneOffset.UTC, TimeUnit.SECONDS, 0)
        times.observe(ProjectionKind.AgentTime, now, now, ZoneOffset.UTC, TimeUnit.SECONDS, 0)
    }

    @Test fun faultsDoNotBecomeMatchesOrExposeInput() {
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker { reports.add(it) }.use { worker ->
            for (bad in listOf(null, "", "null", "{", "{}", "[]", "false", "\"private\"", """{"form":"hours","count":"2"}""",
                """{"form":"minutes","count":2,"count":1}""", """{"blocks":[],"groups":[[0]],"rest":""}""")) {
                batch(worker) { { bad ?: error("private") } }
                worker.awaitIdle()
                assertEquals(List(6) { if (bad == "") ProjectionRule.Rejected else ProjectionRule.Failure }, reports.takeLast(6).map { it.rule })
            }
            assertEquals(66, reports.last().failures)
            assertFalse(reports.toString().contains("private"))
        }
    }

    @Test fun theSixReadersShareOneBoundedWorkerWithNoCallerRuns() {
        val caller = Thread.currentThread()
        val entered = CountDownLatch(1)
        val release = CountDownLatch(1)
        val threads = mutableSetOf<Thread>()
        val reports = mutableListOf<ProjectionDiagnostic>()
        ShadowProjectionWorker(6) { threads.add(Thread.currentThread()); reports.add(it) }.use { worker ->
            var calls = 0
            fun submit() = batch(worker) { project -> { raw ->
                threads.add(Thread.currentThread())
                calls++
                entered.countDown()
                check(release.await(10, TimeUnit.SECONDS))
                project(raw)
            } }
            try {
                submit()
                assertTrue(entered.await(5, TimeUnit.SECONDS))
                repeat(100) { submit() }
                assertEquals(1, calls)
            } finally { release.countDown() }
            worker.awaitIdle()
            assertNotEquals(caller, threads.single())
            assertEquals("PersonaProjectionShadow", threads.single().name)
            assertEquals(6, reports.map { it.domain }.distinct().size)
            assertEquals(6, calls)
            assertTrue(reports.all { it.rule == ProjectionRule.Match })
            assertEquals(600, reports.last().dropped)
            assertTrue(ProjectionDiagnostic::class.java.declaredFields.all { it.type.isEnum || it.type == Int::class.java })
            assertFalse(reports.toString().contains("private"))
        }
    }
}
