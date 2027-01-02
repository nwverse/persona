package persona.core.domain.tasks

import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Injected
import persona.core.contracts.Item
import persona.core.contracts.MessageSource
import persona.core.contracts.ModelRefusal
import persona.core.contracts.generated.TimelineAnchor
import persona.core.contracts.generated.TimelineEligibility
import persona.core.contracts.generated.TimelineEntryClass
import persona.core.contracts.generated.TimelineEntryID
import persona.core.contracts.generated.TimelineEntryMeta
import persona.core.contracts.generated.TimelineSourceKind
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementTimelineGrouping
import persona.core.domain.isOwnMessage
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.LineItem
import persona.core.domain.lines.LineOptions
import persona.core.domain.lines.WorkItem
import persona.core.domain.lines.chatLines
import kotlin.random.Random

/**
 * Executable model-based and bounded seeded property verification for the Android U3 owner-visible refusal
 * and background-round folding state machine ([AssistantConversation.project], REVIEW.md New-FSM anti-rot).
 *
 * Drives deterministic seeded action traces through an independent reference state machine and asserts
 * invariants across default quiet mode, legacy folding, unified collapsed/expanded folding, and live tails:
 * - Inv-1 (U3 refusal visibility): every `Injected("system", "refused")` stays visible exactly once in
 *   foreground across every mode/expansion state, never enters background or folded round records, and is
 *   never classified as an owner message bubble.
 * - Inv-2 (hidden hints): non-`supervise`, non-`refused` system hints stay hidden in every mode.
 * - Inv-3 (round continuity): a mid-round refusal never detaches subsequent tool work, narration, silent
 *   finishes, live tails, or background replies from their existing quiet/folded round and never splits a
 *   folded round or coalesced unified group.
 * - Inv-4 (owner exchange preservation): owner exchanges (including those with an absorbed supervision round
 *   containing a refusal) retain their final answer in foreground without false EmptyResponse rows.
 * - Inv-5 (model refusal and user-level supervision preservation): model refusals remain visible and
 *   `supervise(level="user")` rounds stay promoted.
 * - Inv-6 (non-vacuity): asserts that the seeded corpus exercises every critical transition.
 */
class AssistantConversationFoldingStateMachineTest {
    private sealed interface Event {
        data class OwnerMessage(val queued: Boolean) : Event
        data class SupervisionStart(val level: String, val queued: Boolean) : Event
        data class BackgroundStart(val kind: String) : Event
        data class ToolStep(val kind: ToolKind) : Event
        data object Narration : Event
        data object AssistantReply : Event
        data class RefusedSystemNotice(val queued: Boolean) : Event
        data class HiddenSystemHint(val state: String) : Event
        data object ModelRefusalNotice : Event
    }

    private enum class ToolKind { READ, SILENT_FINISH, NOTIFY_USER }

    private data class RefRound(
        val id: String,
        val kind: RefRoundKind,
        val source: MessageSource?,
        val absorbed: Boolean,
        val items: MutableList<Item> = mutableListOf(),
        val results: MutableMap<String, Item> = mutableMapOf(),
        var sawRefused: Boolean = false,
        var workAfterRefused: Boolean = false,
        var refusedCount: Int = 0,
    )

    private enum class RefRoundKind { OWNER, SUPERVISION_TRIAGE, SUPERVISION_USER, PATROL, CONVERSATION }

    private data class Coverage(
        var refusedInOwnerRound: Int = 0,
        var refusedMidQuietRoundWithFollowingWork: Int = 0,
        var refusedMidFoldedRoundWithFollowingWork: Int = 0,
        var refusedInAbsorbedSupervisionRound: Int = 0,
        var multipleRefusedInSingleBackgroundRound: Int = 0,
        var refusedFollowedByLiveTail: Int = 0,
        var refusedAdjacentToCoalescedUnifiedGroup: Int = 0,
        var hiddenSystemHints: Int = 0,
        var modelRefusals: Int = 0,
        var userLevelSupervisionRounds: Int = 0,
    )

    private class ReferenceModel {
        val items = mutableListOf<Item>()
        val rounds = mutableListOf<RefRound>()
        val refusedIds = mutableSetOf<String>()
        val hiddenHintIds = mutableSetOf<String>()
        val modelRefusalIds = mutableSetOf<String>()
        val answeredAbsorbedRoundIds = mutableSetOf<String>()
        val answeredOwnerReplyIds = mutableSetOf<String>()
        val ownerRoundOpeningIds = mutableSetOf<String>()

        private var seq = 1
        private var currentRound: RefRound? = null
        private var ownerAwaitingReply = false
        private var ownerReplyCandidate = false
        private var inOwnerExchange = false
        private var absorbedRoundId: String? = null

        private fun nextTs(s: Int): String {
            val mm = (s / 60).toString().padStart(2, '0')
            val ss = (s % 60).toString().padStart(2, '0')
            return "2026-12-21T10:$mm:${ss}Z"
        }

        private fun closeOwnerIfNeeded() {
            if (ownerReplyCandidate) ownerAwaitingReply = false
            ownerReplyCandidate = false
            inOwnerExchange = false
            absorbedRoundId = null
        }

        fun apply(event: Event) {
            when (event) {
                is Event.OwnerMessage -> {
                    val s = seq++
                    val item = Item("u$s", s, ts = nextTs(s), role = "user", kind = "text",
                        text = "Owner request $s", queued = event.queued.takeIf { it })
                    items += item
                    ownerAwaitingReply = true
                    ownerReplyCandidate = false
                    inOwnerExchange = true
                    absorbedRoundId = null
                    val r = RefRound(item.id, RefRoundKind.OWNER, null, absorbed = false)
                    r.items += item
                    rounds += r
                    ownerRoundOpeningIds += item.id
                    currentRound = r
                }

                is Event.SupervisionStart -> {
                    val s = seq++
                    val src = MessageSource("supervision")
                    val item = Item("u$s", s, ts = nextTs(s), role = "user", kind = "text",
                        text = "Supervision check $s", source = src,
                        injected = Injected("system", "supervise", line = "Supervision", level = event.level),
                        queued = event.queued.takeIf { it })
                    items += item
                    closeOwnerIfNeeded()
                    val absorbed = ownerAwaitingReply
                    if (absorbed) {
                        inOwnerExchange = true
                        absorbedRoundId = item.id
                    }
                    val kind = if (event.level == "user") RefRoundKind.SUPERVISION_USER else RefRoundKind.SUPERVISION_TRIAGE
                    val r = RefRound(item.id, kind, src, absorbed = absorbed)
                    r.items += item
                    rounds += r
                    currentRound = r
                }

                is Event.BackgroundStart -> {
                    val s = seq++
                    val (src, inj, kind) = when (event.kind) {
                        "patrol" -> Triple(
                            MessageSource("patrol", title = "Routine $s"),
                            Injected("followup", "daily", title = "Routine $s", line = "Routine $s"),
                            RefRoundKind.PATROL,
                        )
                        else -> Triple(
                            MessageSource("conversation", "c$s", "Thread $s"),
                            null,
                            RefRoundKind.CONVERSATION,
                        )
                    }
                    val item = Item("u$s", s, ts = nextTs(s), role = "user", kind = "text",
                        text = "Background input $s", source = src, injected = inj)
                    items += item
                    closeOwnerIfNeeded()
                    val r = RefRound(item.id, kind, src, absorbed = false)
                    r.items += item
                    rounds += r
                    currentRound = r
                }

                is Event.ToolStep -> {
                    val useSeq = seq++
                    val callId = "call$useSeq"
                    val (toolName, toolInput, resText) = when (event.kind) {
                        ToolKind.READ -> Triple("Read", buildJsonObject { put("path", "file$useSeq.kt") }, "ok")
                        ToolKind.SILENT_FINISH -> Triple(
                            "mcp__persona__supervision_finish",
                            buildJsonObject { put("visibility", "silent"); put("summary", "Quiet finish $useSeq") },
                            """{"visibility":"silent"}""",
                        )
                        ToolKind.NOTIFY_USER -> Triple(
                            "mcp__persona__notify_user",
                            buildJsonObject { put("message", "Owner alert $useSeq") },
                            """{"sent":true}""",
                        )
                    }
                    val use = Item("use$useSeq", useSeq, ts = nextTs(useSeq), role = "assistant",
                        kind = "tool_use", toolUseId = callId, toolName = toolName, toolInput = toolInput)
                    val resSeq = seq++
                    val res = Item("res$resSeq", resSeq, ts = nextTs(resSeq), role = "user",
                        kind = "tool_result", toolUseId = callId, text = resText)
                    items += use
                    items += res
                    currentRound?.let { r ->
                        r.items += use
                        r.items += res
                        r.results[callId] = res
                        if (r.sawRefused) r.workAfterRefused = true
                    }
                    if (ownerAwaitingReply && inOwnerExchange) {
                        ownerReplyCandidate = false
                        absorbedRoundId?.let { answeredAbsorbedRoundIds -= it }
                    }
                }

                Event.Narration -> {
                    val s = seq++
                    val item = Item("a$s", s, ts = nextTs(s), role = "assistant", kind = "text",
                        text = "Narration $s", narration = true)
                    items += item
                    currentRound?.let { r ->
                        r.items += item
                        if (r.sawRefused) r.workAfterRefused = true
                    }
                    if (ownerAwaitingReply && inOwnerExchange) {
                        ownerReplyCandidate = false
                        absorbedRoundId?.let { answeredAbsorbedRoundIds -= it }
                    }
                }

                Event.AssistantReply -> {
                    val s = seq++
                    val item = Item("a$s", s, ts = nextTs(s), role = "assistant", kind = "text",
                        text = "Reply $s")
                    items += item
                    currentRound?.let { r ->
                        r.items += item
                        if (r.sawRefused) r.workAfterRefused = true
                    }
                    if (ownerAwaitingReply && inOwnerExchange) {
                        ownerReplyCandidate = true
                        absorbedRoundId?.let { answeredAbsorbedRoundIds += it }
                    }
                }

                is Event.RefusedSystemNotice -> {
                    val s = seq++
                    val text = "Persona stopped action $s. Nothing ran."
                    val item = Item("r$s", s, ts = nextTs(s), role = "user", kind = "text", text = text,
                        injected = Injected("system", "refused", line = text),
                        queued = event.queued.takeIf { it })
                    items += item
                    refusedIds += item.id
                    // Critical U3 state-machine invariant: refused notice does NOT change currentRound or owner state.
                    currentRound?.let { r ->
                        r.sawRefused = true
                        r.refusedCount++
                    }
                }

                is Event.HiddenSystemHint -> {
                    val s = seq++
                    val item = Item("h$s", s, ts = nextTs(s), role = "user", kind = "text",
                        text = "Hint ${event.state} $s",
                        injected = Injected("system", event.state, line = "Hint ${event.state} $s"))
                    items += item
                    hiddenHintIds += item.id
                }

                Event.ModelRefusalNotice -> {
                    val s = seq++
                    val item = Item("mr$s", s, ts = nextTs(s), role = "system", kind = "notice",
                        text = "Model refused $s",
                        modelRefusal = ModelRefusal("model_refusal_fallback", "primary", "fallback", text = "Model refused $s"))
                    items += item
                    modelRefusalIds += item.id
                    currentRound?.let { r ->
                        r.items += item
                        if (r.sawRefused) r.workAfterRefused = true
                    }
                }
            }
        }

        fun finalizeOwnerReplies() {
            // Identify owner/absorbed rounds whose final assistant text answers the owner exchange.
            for (r in rounds) {
                if (r.kind == RefRoundKind.OWNER || r.id in answeredAbsorbedRoundIds) {
                    val lastReply = r.items.lastOrNull {
                        it.role == "assistant" && it.kind == "text" && it.narration != true && !it.text.isNullOrBlank()
                    }
                    // Only guaranteed final reply if no later tool_use/narration displaced it in that round.
                    if (lastReply != null) {
                        val idx = r.items.indexOf(lastReply)
                        val displaced = r.items.drop(idx + 1).any {
                            it.kind == "tool_use" || (it.role == "assistant" && it.narration == true)
                        }
                        if (!displaced) answeredOwnerReplyIds += lastReply.id
                    }
                }
            }
        }

        fun isQuietRoundInDefaultMode(r: RefRound): Boolean =
            r.kind == RefRoundKind.SUPERVISION_TRIAGE || r.kind == RefRoundKind.SUPERVISION_USER || r.kind == RefRoundKind.PATROL

        fun isFoldedInUnifiedMode(r: RefRound): Boolean {
            if (r.kind == RefRoundKind.OWNER) return false
            if (r.id in answeredAbsorbedRoundIds) return false
            return unifiedRoundCategory(r.items, r.results, r.source, active = null, leaderFocused = false) != null
        }

        fun isQuietHiddenInDefaultMode(r: RefRound, live: Boolean): Boolean {
            if (!isQuietRoundInDefaultMode(r)) return false
            if (r.id in answeredAbsorbedRoundIds) return false
            return !supervisionVisible(r.items, r.results, live)
        }
    }

    private fun generateTrace(rng: Random, length: Int): List<Event> {
        val events = mutableListOf<Event>()
        val hiddenStates = listOf("lost_tasks", "inbox", "restart_continued")
        var sawTerminalInTurn = false
        repeat(length) { step ->
            val roll = rng.nextInt(100)
            val ev = when {
                step == 0 -> when (rng.nextInt(3)) {
                    0 -> Event.OwnerMessage(queued = false)
                    1 -> Event.SupervisionStart("triage", queued = false)
                    else -> Event.BackgroundStart(if (rng.nextBoolean()) "patrol" else "conversation")
                }
                roll < 14 -> Event.OwnerMessage(queued = !sawTerminalInTurn && rng.nextInt(4) == 0)
                roll < 28 -> Event.SupervisionStart(
                    level = if (rng.nextInt(5) == 0) "user" else "triage",
                    queued = !sawTerminalInTurn && rng.nextBoolean(),
                )
                roll < 40 -> Event.BackgroundStart(if (rng.nextBoolean()) "patrol" else "conversation")
                roll < 56 -> Event.ToolStep(
                    when (rng.nextInt(6)) {
                        0 -> ToolKind.SILENT_FINISH
                        1 -> ToolKind.NOTIFY_USER
                        else -> ToolKind.READ
                    },
                )
                roll < 68 -> Event.Narration
                roll < 79 -> Event.AssistantReply
                roll < 92 -> Event.RefusedSystemNotice(queued = rng.nextInt(5) != 0)
                roll < 97 -> Event.HiddenSystemHint(hiddenStates[rng.nextInt(hiddenStates.size)])
                else -> Event.ModelRefusalNotice
            }
            when (ev) {
                is Event.ModelRefusalNotice -> sawTerminalInTurn = true
                is Event.OwnerMessage, is Event.SupervisionStart, is Event.BackgroundStart -> {
                    val queued = (ev as? Event.OwnerMessage)?.queued == true || (ev as? Event.SupervisionStart)?.queued == true
                    if (!queued) sawTerminalInTurn = false
                }
                else -> Unit
            }
            events += ev
        }
        return events
    }

    private fun allForegroundItemIds(lines: List<ChatLine>): Set<String> {
        val ids = mutableSetOf<String>()
        for (line in lines) {
            when (line) {
                is ChatLine.Row -> line.row.item?.id?.let(ids::add)
                is ChatLine.Work -> {
                    for (step in line.steps) {
                        when (step) {
                            is WorkItem.Tool -> ids += step.call.use.id
                            is WorkItem.Thought -> ids += step.item.id
                            is WorkItem.Folded -> ids += step.item.id
                            is WorkItem.Narration -> ids += step.item.id
                        }
                    }
                }
                else -> Unit
            }
        }
        return ids
    }

    private fun allBackgroundRounds(lines: List<ChatLine>): List<BackgroundRound> = buildList {
        for (line in lines) {
            when (val payload = (line as? ChatLine.Extra)?.payload) {
                is BackgroundRound -> add(payload)
                is UnifiedBackgroundGroup -> {
                    for (member in payload.members) {
                        if (member is UnifiedFoldMember.Round) add(member.round)
                    }
                }
            }
        }
    }

    private fun verifyTrace(label: String, events: List<Event>, coverage: Coverage) {
        val ref = ReferenceModel()
        events.forEach(ref::apply)
        ref.finalizeOwnerReplies()
        val items = ref.items
        val lines = chatLines(items.map(::LineItem)).lines

        // Record transition coverage for Inv-6 (non-vacuity).
        coverage.hiddenSystemHints += ref.hiddenHintIds.size
        coverage.modelRefusals += ref.modelRefusalIds.size
        for (r in ref.rounds) {
            if (r.kind == RefRoundKind.SUPERVISION_USER) coverage.userLevelSupervisionRounds++
            if (r.kind == RefRoundKind.OWNER && r.sawRefused) coverage.refusedInOwnerRound++
            if (r.kind != RefRoundKind.OWNER && r.sawRefused && r.workAfterRefused) {
                if (ref.isQuietHiddenInDefaultMode(r, live = false)) coverage.refusedMidQuietRoundWithFollowingWork++
                if (ref.isFoldedInUnifiedMode(r)) coverage.refusedMidFoldedRoundWithFollowingWork++
            }
            if (r.absorbed && r.sawRefused) coverage.refusedInAbsorbedSupervisionRound++
            if (r.kind != RefRoundKind.OWNER && r.refusedCount >= 2) coverage.multipleRefusedInSingleBackgroundRound++
        }

        // Inv-1b: Refused system notices are never classified as own user bubbles.
        for (id in ref.refusedIds) {
            val item = items.single { it.id == id }
            assertFalse("$label: refused item $id must never be classified as owner message", isOwnMessage(item))
        }

        // --- Mode 1: Default quiet projection (folding = null) ---
        val quiet = AssistantConversation.project(lines, items)
        assertCommonInvariants("$label [defaultQuiet]", ref, quiet, checkAllModelRefusalsVisible = false)
        val quietVisibleIds = allForegroundItemIds(quiet.foreground)
        val quietHiddenRoundIds = ref.rounds.filter { ref.isQuietHiddenInDefaultMode(it, live = false) }.map { it.id }.toSet()
        for (mrId in ref.modelRefusalIds) {
            val ownerRound = ref.rounds.firstOrNull { r -> r.items.any { it.id == mrId } }
            if (ownerRound == null || ownerRound.id !in quietHiddenRoundIds) {
                assertTrue("$label [defaultQuiet]: model refusal $mrId outside quiet-hidden rounds must stay visible",
                    mrId in quietVisibleIds)
            }
        }
        for (r in ref.rounds) {
            if (ref.isQuietHiddenInDefaultMode(r, live = false)) {
                for (it in r.items) {
                    if (it.kind != "tool_result") {
                        assertFalse(
                            "$label [defaultQuiet]: quiet round ${r.id} item ${it.id} (sawRefused=${r.sawRefused}) leaked into foreground",
                            it.id in quietVisibleIds,
                        )
                    }
                }
            }
        }

        // --- Mode 2: Legacy non-unified folding ---
        val legacy = AssistantConversation.project(
            lines, items,
            folding = BackgroundFolding(rounds = true, unified = false),
            inline = true, supervisingConversation = true,
        )
        assertCommonInvariants("$label [legacyFolded]", ref, legacy, checkAllModelRefusalsVisible = false)

        // --- Mode 3: Unified folding collapsed ---
        val unified = AssistantConversation.project(
            lines, items,
            folding = BackgroundFolding(rounds = true, unified = true),
            inline = true, supervisingConversation = true,
        )
        assertCommonInvariants("$label [unifiedCollapsed]", ref, unified)
        val unifiedVisibleIds = allForegroundItemIds(unified.foreground)
        val foldedRoundsById = allBackgroundRounds(unified.foreground).groupBy { it.id }
        val unifiedGroups = unified.foreground.mapNotNull { (it as? ChatLine.Extra)?.payload as? UnifiedBackgroundGroup }
        if (unifiedGroups.any { g ->
                g.count >= 2 && g.members.any { m ->
                    m is UnifiedFoldMember.Round && ref.rounds.any { r -> "bg-${r.id}" == m.round.id && r.sawRefused }
                }
            }
        ) {
            coverage.refusedAdjacentToCoalescedUnifiedGroup++
        }

        for (r in ref.rounds) {
            val expectedBgId = "bg-${r.id}"
            if (ref.isFoldedInUnifiedMode(r)) {
                // Must stay folded as ONE single BackgroundRound (never split, never leaked).
                val matches = foldedRoundsById[expectedBgId].orEmpty()
                assertEquals("$label [unifiedCollapsed]: folded round $expectedBgId must exist exactly once", 1, matches.size)
                val roundLineIds = allForegroundItemIds(matches.single().lines)
                for (it in r.items) {
                    if (it.kind != "tool_result") {
                        assertFalse(
                            "$label [unifiedCollapsed]: folded round ${r.id} item ${it.id} (sawRefused=${r.sawRefused}) leaked into foreground",
                            it.id in unifiedVisibleIds,
                        )
                        assertTrue(
                            "$label [unifiedCollapsed]: folded round ${r.id} record missing item ${it.id}",
                            it.id in roundLineIds,
                        )
                    }
                }
            } else if (r.kind == RefRoundKind.SUPERVISION_USER) {
                assertTrue("$label [unifiedCollapsed]: user-level supervision ${r.id} must stay promoted",
                    foldedRoundsById[expectedBgId].isNullOrEmpty())
            }
        }

        // --- Mode 4: Unified folding fully opened (every group + round expanded) ---
        val allOpenIds = buildSet {
            unifiedGroups.mapTo(this) { it.id }
            allBackgroundRounds(unified.foreground).mapTo(this) { it.id }
        }
        val unifiedOpen = AssistantConversation.project(
            lines, items,
            folding = BackgroundFolding(rounds = true, unified = true, open = allOpenIds),
            inline = true, supervisingConversation = true,
        )
        assertCommonInvariants("$label [unifiedOpened]", ref, unifiedOpen)

        // --- Mode 5: Adopted timeline read-policy mode ---
        val timelinePolicy = TimelineReadPolicy(
            scope = UIPlacementScope("android:compact"),
            insideClasses = setOf(
                TimelineEntryClass.Supervision,
                TimelineEntryClass.PatrolFollowup,
                TimelineEntryClass.ConversationRelay,
            ),
            grouping = UIPlacementTimelineGrouping.Adjacent,
        )
        val timelineEntries = ref.rounds.mapNotNull { r ->
            val cls = when (r.kind) {
                RefRoundKind.SUPERVISION_TRIAGE, RefRoundKind.SUPERVISION_USER -> TimelineEntryClass.Supervision
                RefRoundKind.PATROL -> TimelineEntryClass.PatrolFollowup
                RefRoundKind.CONVERSATION -> TimelineEntryClass.ConversationRelay
                RefRoundKind.OWNER -> return@mapNotNull null
            }
            val opening = r.items.first()
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:${opening.id}"),
                classId = cls,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(
                    sourceKind = TimelineSourceKind.Transcript,
                    seq = opening.seq.toLong(),
                    throughSeq = r.items.last().seq.toLong(),
                ),
            )
        }
        val timelineProjected = AssistantConversation.project(
            lines, items,
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                timelinePolicy = timelinePolicy,
                timelineEntries = timelineEntries,
            ),
            inline = true,
            supervisingConversation = true,
        )
        assertCommonInvariants("$label [timelinePolicy]", ref, timelineProjected)

        // --- Mode 6: Live tail check when trace ends on a refusal inside a foldable background round ---
        val lastRound = ref.rounds.lastOrNull()
        if (lastRound != null && lastRound.kind != RefRoundKind.OWNER && items.lastOrNull()?.id in ref.refusedIds) {
            coverage.refusedFollowedByLiveTail++
            val liveLines = chatLines(items.map(::LineItem), LineOptions(live = true)).lines
            val liveUnified = AssistantConversation.project(
                liveLines, items,
                folding = BackgroundFolding(rounds = true, unified = true),
                inline = true, supervisingConversation = true,
            )
            assertCommonInvariants("$label [unifiedLiveTail]", ref, liveUnified)
            if (ref.isFoldedInUnifiedMode(lastRound)) {
                val bgRound = allBackgroundRounds(liveUnified.foreground).single { it.id == "bg-${lastRound.id}" }
                assertTrue("$label [unifiedLiveTail]: bg-${lastRound.id} must retain live flag across refusal", bgRound.live)
                assertTrue("$label [unifiedLiveTail]: live spinner after mid-round refusal must not leak out of bg-${lastRound.id}",
                    liveUnified.foreground.none { it is ChatLine.Work && it.live && it.id == "w-${items.last().id}" })
            }
        }
    }

    private fun assertCommonInvariants(
        label: String,
        ref: ReferenceModel,
        projected: AssistantConversation,
        checkAllModelRefusalsVisible: Boolean = true,
    ) {
        val rounds = allBackgroundRounds(projected.foreground)
        // Inv-1: Every refused system notice appears EXACTLY ONCE in foreground, never in background or folded record.
        for (id in ref.refusedIds) {
            assertEquals("$label: refused $id must appear exactly once in foreground",
                1, projected.foreground.count { it.id == id })
            assertTrue("$label: refused $id must never move to background",
                projected.background.none { it.id == id })
            assertTrue("$label: refused $id must stay outside BackgroundRound.lines",
                rounds.none { r -> r.lines.any { it.id == id } })
        }
        // Inv-2: Hidden system hints never appear in foreground or folded round records.
        for (id in ref.hiddenHintIds) {
            assertTrue("$label: hidden hint $id must stay out of foreground",
                projected.foreground.none { it.id == id })
            assertTrue("$label: hidden hint $id must stay out of BackgroundRound.lines",
                rounds.none { r -> r.lines.any { it.id == id } })
        }
        // Inv-4: Answered owner exchange replies stay visible in foreground.
        val visibleIds = allForegroundItemIds(projected.foreground)
        for (replyId in ref.answeredOwnerReplyIds) {
            assertTrue("$label: owner exchange reply $replyId must remain visible in foreground",
                replyId in visibleIds)
            assertTrue("$label: owner exchange reply $replyId must never move to background",
                projected.background.none { it.id == replyId })
        }
        // Inv-5: Model refusals remain visible in foreground under unified folding (roundSignal promotes them).
        if (checkAllModelRefusalsVisible) {
            for (mrId in ref.modelRefusalIds) {
                assertTrue("$label: model refusal $mrId must stay visible in foreground",
                    mrId in visibleIds)
            }
        }
    }

    @Test fun boundedSeededStateMachineTracesPreserveAllU3AndFoldingInvariants() {
        val seeds = listOf(45548L, 10001L, 20270102L, 314159L, 999983L)
        val coverage = Coverage()
        var traceCount = 0
        for (seed in seeds) {
            val rng = Random(seed)
            repeat(40) { idx ->
                val length = 6 + rng.nextInt(13) // 6..18 events
                val events = generateTrace(rng, length)
                verifyTrace("seed=$seed trace=$idx events=$events", events, coverage)
                traceCount++
            }
        }
        assertEquals(200, traceCount)
        // Inv-6: Non-vacuity gate proving every critical transition was exercised across the seeded corpus.
        assertTrue("expected refusedInOwnerRound > 0", coverage.refusedInOwnerRound > 0)
        assertTrue("expected refusedMidQuietRoundWithFollowingWork > 0", coverage.refusedMidQuietRoundWithFollowingWork > 0)
        assertTrue("expected refusedMidFoldedRoundWithFollowingWork > 0", coverage.refusedMidFoldedRoundWithFollowingWork > 0)
        assertTrue("expected refusedInAbsorbedSupervisionRound > 0", coverage.refusedInAbsorbedSupervisionRound > 0)
        assertTrue("expected multipleRefusedInSingleBackgroundRound > 0", coverage.multipleRefusedInSingleBackgroundRound > 0)
        assertTrue("expected refusedFollowedByLiveTail > 0", coverage.refusedFollowedByLiveTail > 0)
        assertTrue("expected refusedAdjacentToCoalescedUnifiedGroup > 0", coverage.refusedAdjacentToCoalescedUnifiedGroup > 0)
        assertTrue("expected hiddenSystemHints > 0", coverage.hiddenSystemHints > 0)
        assertTrue("expected modelRefusals > 0", coverage.modelRefusals > 0)
        assertTrue("expected userLevelSupervisionRounds > 0", coverage.userLevelSupervisionRounds > 0)
    }

    @Test fun targetedBoundaryTransitionsPreserveRoundContinuityAndCoalescing() {
        val coverage = Coverage()
        val scenarios: List<Pair<String, List<Event>>> = listOf(
            "multiple-refusals-in-one-quiet-supervision-round" to listOf(
                Event.SupervisionStart("triage", queued = false),
                Event.Narration,
                Event.RefusedSystemNotice(queued = true),
                Event.ToolStep(ToolKind.READ),
                Event.RefusedSystemNotice(queued = true),
                Event.ToolStep(ToolKind.SILENT_FINISH),
                Event.AssistantReply,
            ),
            "refusal-mid-patrol-adjacent-to-conversation-relay" to listOf(
                Event.OwnerMessage(queued = false),
                Event.AssistantReply,
                Event.BackgroundStart("patrol"),
                Event.ToolStep(ToolKind.READ),
                Event.RefusedSystemNotice(queued = true),
                Event.ToolStep(ToolKind.READ),
                Event.AssistantReply,
                Event.BackgroundStart("conversation"),
                Event.AssistantReply,
                Event.OwnerMessage(queued = false),
                Event.AssistantReply,
            ),
            "refusal-inside-absorbed-supervision-followed-by-owner-reply" to listOf(
                Event.OwnerMessage(queued = false),
                Event.ToolStep(ToolKind.READ),
                Event.SupervisionStart("triage", queued = true),
                Event.RefusedSystemNotice(queued = true),
                Event.ToolStep(ToolKind.READ),
                Event.AssistantReply,
            ),
            "refusal-at-live-tail-of-supervision-round" to listOf(
                Event.SupervisionStart("triage", queued = false),
                Event.Narration,
                Event.RefusedSystemNotice(queued = true),
            ),
            "leading-refusal-before-any-round" to listOf(
                Event.RefusedSystemNotice(queued = true),
                Event.HiddenSystemHint("lost_tasks"),
                Event.SupervisionStart("triage", queued = false),
                Event.Narration,
            ),
        )
        for ((name, events) in scenarios) {
            verifyTrace("targeted:$name", events, coverage)
        }
    }
}
