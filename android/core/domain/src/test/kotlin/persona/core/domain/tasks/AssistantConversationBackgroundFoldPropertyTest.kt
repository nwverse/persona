package persona.core.domain.tasks

import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Fold
import persona.core.contracts.FoldCategoryCount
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
import persona.core.domain.lines.ChatLinesMemo
import persona.core.domain.lines.FoldCategory
import persona.core.domain.lines.LineItem
import persona.core.domain.lines.LineOptions
import persona.core.domain.lines.WorkItem
import persona.core.domain.lines.chatLines
import kotlin.random.Random

/**
 * Bounded deterministic multi-seed state-machine property tests for [AssistantConversation.project] + [chatLines] +
 * [ChatLinesMemo] covering server `scope="background"` folds, scheduled/notice/extension/relay/supervision rounds,
 * mid-owner-turn insertions, `ownerAwaitingReply` clearing, `live`, `ApiError`, pending `ask_user`, `refused`,
 * `limit_fallback`, and adopted vs. default layout policies (REVIEW.md New-FSM anti-rot).
 */
class AssistantConversationBackgroundFoldPropertyTest {
    private data class Coverage(
        var hitServerFoldAfterOwnerWork: Int = 0,
        var hitServerFoldAfterPromotedRound: Int = 0,
        var hitMidOwnerTurnInsertedNotice: Int = 0,
        var hitQuietRoundFoldedAfterMidTurnOwnerReply: Int = 0,
        var hitDefaultLiveLegacyRoundStayedVisible: Int = 0,
        var hitFailedOrRefusedOrErrorRoundStayedVisible: Int = 0,
        var hitPendingAskUserRoundStayedVisible: Int = 0,
        var hitLimitFallbackFollowupStayedVisible: Int = 0,
        var hitAdoptedAllInsideGroup: Int = 0,
        var hitAdoptedSameClassSplit: Int = 0,
        var hitAdoptedAllOutsideUnfolded: Int = 0,
        var hitNonUnifiedServerFoldOpened: Int = 0,
    )

    private data class GeneratedScenario(
        val items: List<Item>,
        val meta: List<TimelineEntryMeta>,
        val active: ActivePendingSignals,
        val ownerInputIds: Set<String>,
        val protectedRoundInputIds: Set<String>,
        val midTurnInsertedIds: Set<String>,
        val quietScheduledAfterMidTurnReplyIds: Set<String>,
        val serverFoldIds: Set<String>,
        val lastRoundIsLegacyAutomated: Boolean,
        val lastRoundInputId: String?,
        val hasServerFoldAfterOwnerWork: Boolean,
        val hasServerFoldAfterPromotedRound: Boolean,
        val hasLimitFallback: Boolean,
        val hasPendingAskUser: Boolean,
        val hasFailedOrRefusedOrError: Boolean,
    )

    @Test
    fun boundedSeededProjectionAndFoldingStateMachineInvariantsHoldAcrossAllModes() {
        val coverage = Coverage()
        val allInsideAdjacent = policy(allMovableClasses, UIPlacementTimelineGrouping.Adjacent)
        val allInsideSameClass = policy(allMovableClasses, UIPlacementTimelineGrouping.SameClass)
        val allInsideSingle = policy(allMovableClasses, UIPlacementTimelineGrouping.Single)
        val mixedPolicy = policy(setOf(TimelineEntryClass.ScheduledTask), UIPlacementTimelineGrouping.Adjacent)
        val allOutside = policy(emptySet(), UIPlacementTimelineGrouping.Adjacent)

        for (seed in 1..160) {
            val scenario = generateScenario(Random(seed * 9_973 + 29))
            val lineItems = scenario.items.map(::toLineItem)
            val memo = ChatLinesMemo()

            for (live in listOf(false, true)) {
                val opts = LineOptions(live = live)
                val snap = chatLines(lineItems, opts)
                // Memo equivalence on every generated transcript.
                assertEquals("seed=$seed live=$live ChatLinesMemo must match chatLines", snap, memo.lines(lineItems, opts))

                // Invariant 1: Server background fold placeholders are NEVER mixed into a turn's Work line with other steps.
                for (work in snap.lines.filterIsInstance<ChatLine.Work>()) {
                    val bgSteps = work.steps.filter { step ->
                        (step as? WorkItem.Folded)?.item?.isBackgroundFold == true
                    }
                    if (bgSteps.isNotEmpty()) {
                        assertEquals(
                            "seed=$seed live=$live server bg fold mixed into turn work ${work.id}",
                            work.steps.size,
                            bgSteps.size,
                        )
                    }
                }

                // Non-unified openWork check on first server fold (when present and !live).
                if (!live && scenario.serverFoldIds.isNotEmpty()) {
                    val sfId = scenario.serverFoldIds.first()
                    val openSnap = chatLines(lineItems, LineOptions(openWork = setOf("w-$sfId")))
                    val sfWork = openSnap.lines.filterIsInstance<ChatLine.Work>().firstOrNull { it.id == "w-$sfId" }
                    if (sfWork != null) {
                        assertTrue("seed=$seed w-$sfId must honor openWork", sfWork.open)
                        coverage.hitNonUnifiedServerFoldOpened++
                    }
                }

                val modes = listOf(
                    "defaultUnified" to BackgroundFolding(rounds = true, unified = true, active = scenario.active, timelinePolicy = null),
                    "nonUnified" to BackgroundFolding(rounds = true, unified = false, active = scenario.active, timelinePolicy = null),
                    "adoptedAllInsideAdjacent" to BackgroundFolding(rounds = true, unified = true, active = scenario.active, timelinePolicy = allInsideAdjacent, timelineEntries = scenario.meta),
                    "adoptedAllInsideSameClass" to BackgroundFolding(rounds = true, unified = true, active = scenario.active, timelinePolicy = allInsideSameClass, timelineEntries = scenario.meta),
                    "adoptedAllInsideSingle" to BackgroundFolding(rounds = true, unified = true, active = scenario.active, timelinePolicy = allInsideSingle, timelineEntries = scenario.meta),
                    "adoptedMixed" to BackgroundFolding(rounds = true, unified = true, active = scenario.active, timelinePolicy = mixedPolicy, timelineEntries = scenario.meta),
                    "adoptedAllOutside" to BackgroundFolding(rounds = true, unified = true, active = scenario.active, timelinePolicy = allOutside, timelineEntries = scenario.meta),
                )

                for ((modeName, folding) in modes) {
                    val projected = AssistantConversation.project(
                        lines = snap.lines,
                        items = scenario.items,
                        folding = folding,
                        inline = true,
                        supervisingConversation = true,
                    ).foreground
                    val at = "seed=$seed live=$live mode=$modeName"

                    val foldedRoundIds = collectFoldedRoundInputIds(projected)
                    val visibleRowIds = projected.filterIsInstance<ChatLine.Row>().mapTo(HashSet()) { it.id }

                    // Invariant 2: Real owner user messages NEVER fold in any mode.
                    for (ownerId in scenario.ownerInputIds) {
                        assertTrue("$at owner input $ownerId must not fold", ownerId !in foldedRoundIds)
                        assertTrue("$at owner input $ownerId must stay visible", ownerId in visibleRowIds)
                    }

                    // Invariant 3: Safety-protected rounds (refused, limit_fallback, modelRefusal, interrupt, ApiError,
                    // active ask_user, supervisionUser, ownerVisible) NEVER fold in ANY mode.
                    for (protectedId in scenario.protectedRoundInputIds) {
                        assertTrue("$at protected round $protectedId must never fold", protectedId !in foldedRoundIds)
                    }

                    // Invariant 4: In unified mode, every server background fold appears as ServerFold or inside a group,
                    // never left as raw ChatLine.Work.
                    if (folding.unified) {
                        val rawBgWorks = projected.filterIsInstance<ChatLine.Work>().filter { work ->
                            work.steps.any { (it as? WorkItem.Folded)?.item?.isBackgroundFold == true }
                        }
                        assertTrue("$at raw server bg work leaked: ${rawBgWorks.map { it.id }}", rawBgWorks.isEmpty())
                        val projectedServerFoldIds = collectServerFoldIds(projected)
                        assertEquals("$at all server bg folds must project cleanly", scenario.serverFoldIds, projectedServerFoldIds)
                    }

                    // Invariant 5: Default unadopted unified mode rules (P1 + P2-3).
                    if (modeName == "defaultUnified") {
                        for (midId in scenario.midTurnInsertedIds) {
                            assertTrue("$at mid-owner-turn $midId must never open a fold round", midId !in foldedRoundIds)
                            assertTrue("$at mid-owner-turn $midId must remain visible", midId in visibleRowIds)
                            coverage.hitMidOwnerTurnInsertedNotice++
                        }
                        if (live && scenario.lastRoundIsLegacyAutomated && scenario.lastRoundInputId != null) {
                            assertTrue(
                                "$at live legacy-unified round ${scenario.lastRoundInputId} must not fold",
                                scenario.lastRoundInputId !in foldedRoundIds,
                            )
                            coverage.hitDefaultLiveLegacyRoundStayedVisible++
                        }
                        if (!live) {
                            for (quietAfterId in scenario.quietScheduledAfterMidTurnReplyIds) {
                                assertTrue(
                                    "$at quiet scheduled round $quietAfterId after mid-turn owner reply must fold",
                                    quietAfterId in foldedRoundIds,
                                )
                                coverage.hitQuietRoundFoldedAfterMidTurnOwnerReply++
                            }
                        }
                    }

                    // Invariant 6: Adopted all-outside leaves every client round unfolded.
                    if (modeName == "adoptedAllOutside") {
                        assertTrue("$at all-outside must emit no BackgroundRound", foldedRoundIds.isEmpty())
                        if (scenario.items.any { it.source?.kind in setOf("scheduled_task", "conversation") }) {
                            coverage.hitAdoptedAllOutsideUnfolded++
                        }
                    }

                    // Invariant 7: Grouping invariants for Single and SameClass.
                    val groups = projected.mapNotNull { (it as? ChatLine.Extra)?.payload as? UnifiedBackgroundGroup }
                    if (modeName == "adoptedAllInsideSingle") {
                        assertTrue("$at Single grouping must emit zero UnifiedBackgroundGroup", groups.isEmpty())
                    }
                    if (modeName == "adoptedAllInsideSameClass") {
                        for (g in groups) {
                            val classes = g.members.map { it.timelineClass }.toSet()
                            assertEquals("$at SameClass group must share one non-null class: $classes", 1, classes.size)
                            assertTrue("$at SameClass group class must be non-null", classes.single() != null)
                        }
                        val standaloneCount = projected.count {
                            val p = (it as? ChatLine.Extra)?.payload
                            p is UnifiedFoldMember.ServerFold || p is BackgroundRound
                        }
                        if (groups.isNotEmpty() && standaloneCount > 0) coverage.hitAdoptedSameClassSplit++
                    }
                    if (modeName == "adoptedAllInsideAdjacent" && groups.isNotEmpty()) {
                        coverage.hitAdoptedAllInsideGroup++
                        if (scenario.hasServerFoldAfterOwnerWork) coverage.hitServerFoldAfterOwnerWork++
                        if (scenario.hasServerFoldAfterPromotedRound) coverage.hitServerFoldAfterPromotedRound++
                    }
                    if (scenario.hasFailedOrRefusedOrError) coverage.hitFailedOrRefusedOrErrorRoundStayedVisible++
                    if (scenario.hasPendingAskUser) coverage.hitPendingAskUserRoundStayedVisible++
                    if (scenario.hasLimitFallback) coverage.hitLimitFallbackFollowupStayedVisible++
                }
            }
        }

        // Anti-vacuity transition coverage gates.
        assertTrue("Expected hitServerFoldAfterOwnerWork > 0", coverage.hitServerFoldAfterOwnerWork > 0)
        assertTrue("Expected hitServerFoldAfterPromotedRound > 0", coverage.hitServerFoldAfterPromotedRound > 0)
        assertTrue("Expected hitMidOwnerTurnInsertedNotice > 0", coverage.hitMidOwnerTurnInsertedNotice > 0)
        assertTrue("Expected hitQuietRoundFoldedAfterMidTurnOwnerReply > 0", coverage.hitQuietRoundFoldedAfterMidTurnOwnerReply > 0)
        assertTrue("Expected hitDefaultLiveLegacyRoundStayedVisible > 0", coverage.hitDefaultLiveLegacyRoundStayedVisible > 0)
        assertTrue("Expected hitFailedOrRefusedOrErrorRoundStayedVisible > 0", coverage.hitFailedOrRefusedOrErrorRoundStayedVisible > 0)
        assertTrue("Expected hitPendingAskUserRoundStayedVisible > 0", coverage.hitPendingAskUserRoundStayedVisible > 0)
        assertTrue("Expected hitLimitFallbackFollowupStayedVisible > 0", coverage.hitLimitFallbackFollowupStayedVisible > 0)
        assertTrue("Expected hitAdoptedAllInsideGroup > 0", coverage.hitAdoptedAllInsideGroup > 0)
        assertTrue("Expected hitAdoptedSameClassSplit > 0", coverage.hitAdoptedSameClassSplit > 0)
        assertTrue("Expected hitAdoptedAllOutsideUnfolded > 0", coverage.hitAdoptedAllOutsideUnfolded > 0)
        assertTrue("Expected hitNonUnifiedServerFoldOpened > 0", coverage.hitNonUnifiedServerFoldOpened > 0)
    }

    private fun generateScenario(rng: Random): GeneratedScenario {
        val items = mutableListOf<Item>()
        val meta = mutableListOf<TimelineEntryMeta>()
        val activeToolIds = mutableSetOf<String>()
        val ownerInputIds = mutableSetOf<String>()
        val protectedRoundInputIds = mutableSetOf<String>()
        val midTurnInsertedIds = mutableSetOf<String>()
        val quietScheduledAfterMidTurnReplyIds = mutableSetOf<String>()
        val serverFoldIds = mutableSetOf<String>()
        var seq = 1
        fun ts(s: Int) = "2026-12-20T10:${(s / 60).toString().padStart(2, '0')}:${(s % 60).toString().padStart(2, '0')}Z"

        var prevWasOwnerWithWork = false
        var prevWasPromoted = false
        var hasServerFoldAfterOwnerWork = false
        var hasServerFoldAfterPromotedRound = false
        var hasLimitFallback = false
        var hasPendingAskUser = false
        var hasFailedOrRefusedOrError = false
        var lastRoundIsLegacyAutomated = false
        var lastRoundInputId: String? = null

        val segmentCount = rng.nextInt(4, 9)
        repeat(segmentCount) { segIdx ->
            val kind = rng.nextInt(12)
            when (kind) {
                // 0-1: Owner exchange (optionally with tools, optionally with mid-turn inserted notice + formal reply + follow-on quiet scheduled round)
                0, 1 -> {
                    val uId = "u$seq"
                    items += Item(uId, seq, ts = ts(seq), role = "user", kind = "text", text = "Owner question $seq")
                    ownerInputIds += uId
                    seq++
                    val withWork = rng.nextBoolean()
                    if (withWork) {
                        val tu = "tu$seq"
                        items += Item("t$seq", seq, ts = ts(seq), role = "assistant", kind = "tool_use", toolUseId = tu, toolName = "Read")
                        seq++
                        items += Item("r$seq", seq, ts = ts(seq), role = "user", kind = "tool_result", toolUseId = tu, text = "ok")
                        seq++
                    }
                    val insertMidTurn = rng.nextInt(3) == 0
                    if (insertMidTurn) {
                        val midId = "mid$seq"
                        val midItem = when (rng.nextInt(4)) {
                            0 -> Item(midId, seq, ts = ts(seq), role = "user", kind = "text", text = "Task done", injected = Injected("task_notice", "done", "Build"))
                            1 -> Item(midId, seq, ts = ts(seq), role = "user", kind = "text", text = "Digest", source = MessageSource("scheduled_task", title = "Digest"))
                            2 -> Item(midId, seq, ts = ts(seq), role = "user", kind = "text", text = "Notice", source = MessageSource("notice", title = "Notice"))
                            else -> Item(midId, seq, ts = ts(seq), role = "user", kind = "text", text = "Ext", injected = Injected("extension_event", "info", "CI"))
                        }
                        items += midItem
                        midTurnInsertedIds += midId
                        seq++
                    }
                    items += Item("a$seq", seq, ts = ts(seq), role = "assistant", kind = "text", text = "Owner answer $seq")
                    seq++
                    prevWasOwnerWithWork = withWork && !insertMidTurn
                    prevWasPromoted = false
                    lastRoundIsLegacyAutomated = false
                    lastRoundInputId = null

                    if (insertMidTurn && rng.nextBoolean() && segIdx < segmentCount - 1) {
                        // Add a quiet scheduled task right after the owner's formal reply to exercise ownerAwaitingReply clearing (P2-3).
                        val qId = "q$seq"
                        val qStart = seq
                        items += Item(qId, seq, ts = ts(seq), role = "user", kind = "text", text = "Quiet digest", source = MessageSource("scheduled_task", title = "Digest"))
                        seq++
                        val tu = "qtu$seq"
                        items += Item("qt$seq", seq, ts = ts(seq), role = "assistant", kind = "tool_use", toolUseId = tu, toolName = "mcp__persona__schedule_run_quiet")
                        seq++
                        items += Item("qr$seq", seq, ts = ts(seq), role = "user", kind = "tool_result", toolUseId = tu, text = """{"quiet":true}""")
                        val qEnd = seq
                        seq++
                        meta += TimelineEntryMeta(
                            id = TimelineEntryID("transcript:round:$qId"),
                            classId = TimelineEntryClass.ScheduledTask,
                            eligibility = TimelineEligibility.Movable,
                            anchor = TimelineAnchor(TimelineSourceKind.Transcript, qStart.toLong(), qEnd.toLong()),
                        )
                        quietScheduledAfterMidTurnReplyIds += qId
                        prevWasOwnerWithWork = false
                        prevWasPromoted = false
                        lastRoundIsLegacyAutomated = true
                        lastRoundInputId = qId
                    }
                }
                // 2-3: Server scope="background" fold placeholder
                2, 3 -> {
                    val startSeq = seq
                    val endSeq = seq + 2
                    val fId = "fold:bg$startSeq"
                    val isConv = rng.nextBoolean()
                    items += Item(
                        fId, startSeq, ts = ts(startSeq), role = "assistant", kind = "fold",
                        fold = Fold(
                            items = 3, tools = 1, thoughts = 0, throughSeq = endSeq, throughId = "$fId-end",
                            scope = "background", rounds = 1,
                            categories = listOf(FoldCategoryCount(if (isConv) BackgroundFoldCategories.CONVERSATION else BackgroundFoldCategories.SCHEDULED_TASK, 1)),
                        ),
                    )
                    meta += TimelineEntryMeta(
                        id = TimelineEntryID("transcript:round:bg$startSeq"),
                        classId = if (isConv) TimelineEntryClass.ConversationRelay else TimelineEntryClass.ScheduledTask,
                        eligibility = TimelineEligibility.Movable,
                        anchor = TimelineAnchor(TimelineSourceKind.Transcript, startSeq.toLong(), endSeq.toLong()),
                    )
                    serverFoldIds += fId
                    if (prevWasOwnerWithWork) hasServerFoldAfterOwnerWork = true
                    if (prevWasPromoted) hasServerFoldAfterPromotedRound = true
                    seq = endSeq + 1
                    prevWasOwnerWithWork = false
                    prevWasPromoted = false
                    lastRoundIsLegacyAutomated = false
                    lastRoundInputId = null
                }
                // 4-5: Quiet scheduled task round (with schedule_run_quiet)
                4, 5 -> {
                    val sId = "s$seq"
                    val startSeq = seq
                    items += Item(sId, seq, ts = ts(seq), role = "user", kind = "text", text = "Run digest $seq", source = MessageSource("scheduled_task", title = "Digest"))
                    seq++
                    val tu = "stu$seq"
                    items += Item("st$seq", seq, ts = ts(seq), role = "assistant", kind = "tool_use", toolUseId = tu, toolName = "mcp__persona__schedule_run_quiet")
                    seq++
                    items += Item("sr$seq", seq, ts = ts(seq), role = "user", kind = "tool_result", toolUseId = tu, text = """{"quiet":true}""")
                    val endSeq = seq
                    seq++
                    meta += TimelineEntryMeta(
                        id = TimelineEntryID("transcript:round:$sId"),
                        classId = TimelineEntryClass.ScheduledTask,
                        eligibility = TimelineEligibility.Movable,
                        anchor = TimelineAnchor(TimelineSourceKind.Transcript, startSeq.toLong(), endSeq.toLong()),
                    )
                    prevWasOwnerWithWork = false
                    prevWasPromoted = false
                    lastRoundIsLegacyAutomated = true
                    lastRoundInputId = sId
                }
                // 6: Quiet conversation relay round
                6 -> {
                    val cId = "c$seq"
                    val startSeq = seq
                    items += Item(cId, seq, ts = ts(seq), role = "user", kind = "text", text = "Relay $seq", source = MessageSource("conversation", "c2", "Release"))
                    seq++
                    val tu = "ctu$seq"
                    items += Item(
                        "ct$seq", seq, ts = ts(seq), role = "assistant", kind = "tool_use",
                        toolUseId = tu, toolName = "mcp__persona__supervision_finish",
                        toolInput = buildJsonObject { put("visibility", "silent") },
                    )
                    seq++
                    items += Item("cr$seq", seq, ts = ts(seq), role = "user", kind = "tool_result", toolUseId = tu, text = """{"visibility":"silent"}""")
                    val endSeq = seq
                    seq++
                    meta += TimelineEntryMeta(
                        id = TimelineEntryID("transcript:round:$cId"),
                        classId = TimelineEntryClass.ConversationRelay,
                        eligibility = TimelineEligibility.Movable,
                        anchor = TimelineAnchor(TimelineSourceKind.Transcript, startSeq.toLong(), endSeq.toLong()),
                    )
                    prevWasOwnerWithWork = false
                    prevWasPromoted = false
                    lastRoundIsLegacyAutomated = false
                    lastRoundInputId = cId
                }
                // 7: Quiet task_notice(done) or extension_event(info)
                7 -> {
                    val nId = "n$seq"
                    val startSeq = seq
                    val isExt = rng.nextBoolean()
                    items += if (isExt) {
                        Item(nId, seq, ts = ts(seq), role = "user", kind = "text", text = "Ext info", injected = Injected("extension_event", "info", "CI"))
                    } else {
                        Item(nId, seq, ts = ts(seq), role = "user", kind = "text", text = "Task done", injected = Injected("task_notice", "done", "Build"))
                    }
                    seq++
                    items += Item("nt$seq", seq, ts = ts(seq), role = "assistant", kind = "thinking", text = "noted")
                    val endSeq = seq
                    seq++
                    meta += TimelineEntryMeta(
                        id = TimelineEntryID("transcript:round:$nId"),
                        classId = if (isExt) TimelineEntryClass.ExtensionInfo else TimelineEntryClass.TaskDoneNotice,
                        eligibility = TimelineEligibility.Movable,
                        anchor = TimelineAnchor(TimelineSourceKind.Transcript, startSeq.toLong(), endSeq.toLong()),
                    )
                    prevWasOwnerWithWork = false
                    prevWasPromoted = false
                    lastRoundIsLegacyAutomated = true
                    lastRoundInputId = nId
                }
                // 8: Protected failure / refusal / ApiError / refused task_notice
                8 -> {
                    val pId = "p$seq"
                    val startSeq = seq
                    when (rng.nextInt(4)) {
                        0 -> {
                            items += Item(pId, seq, ts = ts(seq), role = "user", kind = "text", text = "Refused task", injected = Injected("task_notice", "refused", "Deploy"))
                            seq++
                            items += Item("pa$seq", seq, ts = ts(seq), role = "assistant", kind = "text", text = "Refusal noted", supervisionUser = true)
                        }
                        1 -> {
                            items += Item(pId, seq, ts = ts(seq), role = "user", kind = "text", text = "Run digest", source = MessageSource("scheduled_task", title = "Digest"))
                            seq++
                            items += Item("pa$seq", seq, ts = ts(seq), role = "assistant", kind = "text", text = "API Error: 500 Internal Server Error")
                        }
                        2 -> {
                            items += Item(pId, seq, ts = ts(seq), role = "user", kind = "text", text = "Run digest", source = MessageSource("scheduled_task", title = "Digest"))
                            seq++
                            items += Item(
                                "pa$seq", seq, ts = ts(seq), role = "assistant", kind = "text", text = "Cannot comply",
                                modelRefusal = ModelRefusal(subtype = "policy", category = "safety", explanation = "blocked"),
                            )
                        }
                        else -> {
                            items += Item(pId, seq, ts = ts(seq), role = "user", kind = "text", text = "Run digest", source = MessageSource("scheduled_task", title = "Digest"))
                            seq++
                            items += Item("pa$seq", seq, ts = ts(seq), role = "assistant", kind = "text", text = "Important update", supervisionUser = true)
                        }
                    }
                    val endSeq = seq
                    seq++
                    meta += TimelineEntryMeta(
                        id = TimelineEntryID("transcript:round:$pId"),
                        classId = TimelineEntryClass.ScheduledTask,
                        eligibility = TimelineEligibility.LockedOutside,
                        anchor = TimelineAnchor(TimelineSourceKind.Transcript, startSeq.toLong(), endSeq.toLong()),
                    )
                    protectedRoundInputIds += pId
                    hasFailedOrRefusedOrError = true
                    prevWasOwnerWithWork = false
                    prevWasPromoted = true
                    lastRoundIsLegacyAutomated = false
                    lastRoundInputId = pId
                }
                // 9: Pending ask_user round (must NEVER fold)
                9 -> {
                    val aId = "ask$seq"
                    val startSeq = seq
                    items += Item(aId, seq, ts = ts(seq), role = "user", kind = "text", text = "Need decision", source = MessageSource("scheduled_task", title = "Deploy"))
                    seq++
                    val tu = "asktu$seq"
                    items += Item("at$seq", seq, ts = ts(seq), role = "assistant", kind = "tool_use", toolUseId = tu, toolName = "mcp__persona__ask_user")
                    val endSeq = seq
                    seq++
                    activeToolIds += tu
                    meta += TimelineEntryMeta(
                        id = TimelineEntryID("transcript:round:$aId"),
                        classId = TimelineEntryClass.ScheduledTask,
                        eligibility = TimelineEligibility.Movable,
                        anchor = TimelineAnchor(TimelineSourceKind.Transcript, startSeq.toLong(), endSeq.toLong()),
                    )
                    protectedRoundInputIds += aId
                    hasPendingAskUser = true
                    prevWasOwnerWithWork = false
                    prevWasPromoted = true
                    lastRoundIsLegacyAutomated = false
                    lastRoundInputId = aId
                }
                // 10: limit_fallback followup (must NEVER fold)
                10 -> {
                    val lfId = "lf$seq"
                    items += Item(
                        lfId, seq, ts = ts(seq), role = "user", kind = "text", text = "Continue on fallback",
                        source = MessageSource("followup", title = "Fallback"),
                        injected = Injected("followup", "limit_fallback", "Fallback"),
                    )
                    seq++
                    items += Item("lfa$seq", seq, ts = ts(seq), role = "assistant", kind = "text", text = "Continued reply")
                    seq++
                    protectedRoundInputIds += lfId
                    hasLimitFallback = true
                    prevWasOwnerWithWork = false
                    prevWasPromoted = true
                    lastRoundIsLegacyAutomated = false
                    lastRoundInputId = lfId
                }
                // 11: Streaming scheduled task round at tail (exercises live protection when last)
                else -> {
                    val sId = "live$seq"
                    val startSeq = seq
                    items += Item(sId, seq, ts = ts(seq), role = "user", kind = "text", text = "Digest live", source = MessageSource("scheduled_task", title = "Digest"))
                    seq++
                    items += Item("la$seq", seq, ts = ts(seq), role = "assistant", kind = "text", text = "Streaming summary...")
                    val endSeq = seq
                    seq++
                    meta += TimelineEntryMeta(
                        id = TimelineEntryID("transcript:round:$sId"),
                        classId = TimelineEntryClass.ScheduledTask,
                        eligibility = TimelineEligibility.Movable,
                        anchor = TimelineAnchor(TimelineSourceKind.Transcript, startSeq.toLong(), endSeq.toLong()),
                    )
                    prevWasOwnerWithWork = false
                    prevWasPromoted = false
                    lastRoundIsLegacyAutomated = true
                    lastRoundInputId = sId
                }
            }
        }

        // Sanity: every id in ownerInputIds is actually an own message.
        for (id in ownerInputIds) {
            assertTrue(isOwnMessage(items.first { it.id == id }))
        }
        return GeneratedScenario(
            items = items,
            meta = meta,
            active = ActivePendingSignals(activeToolUseIds = activeToolIds),
            ownerInputIds = ownerInputIds,
            protectedRoundInputIds = protectedRoundInputIds,
            midTurnInsertedIds = midTurnInsertedIds,
            quietScheduledAfterMidTurnReplyIds = quietScheduledAfterMidTurnReplyIds,
            serverFoldIds = serverFoldIds,
            lastRoundIsLegacyAutomated = lastRoundIsLegacyAutomated,
            lastRoundInputId = lastRoundInputId,
            hasServerFoldAfterOwnerWork = hasServerFoldAfterOwnerWork,
            hasServerFoldAfterPromotedRound = hasServerFoldAfterPromotedRound,
            hasLimitFallback = hasLimitFallback,
            hasPendingAskUser = hasPendingAskUser,
            hasFailedOrRefusedOrError = hasFailedOrRefusedOrError,
        )
    }

    private val allMovableClasses = setOf(
        TimelineEntryClass.Supervision,
        TimelineEntryClass.ConversationRelay,
        TimelineEntryClass.PatrolFollowup,
        TimelineEntryClass.ScheduledTask,
        TimelineEntryClass.SettledDispatch,
        TimelineEntryClass.SettledApproval,
        TimelineEntryClass.InboxAutoForward,
        TimelineEntryClass.ExtensionInfo,
        TimelineEntryClass.TaskDoneNotice,
    )

    private fun policy(
        inside: Set<TimelineEntryClass>,
        grouping: UIPlacementTimelineGrouping,
    ): TimelineReadPolicy = TimelineReadPolicy(UIPlacementScope("android:compact"), inside, valid = true, grouping = grouping)

    private fun collectFoldedRoundInputIds(lines: List<ChatLine>): Set<String> {
        val ids = mutableSetOf<String>()
        for (line in lines) {
            val payload = (line as? ChatLine.Extra)?.payload ?: continue
            when (payload) {
                is BackgroundRound -> ids += payload.id.removePrefix("bg-")
                is UnifiedBackgroundGroup -> {
                    for (m in payload.members) {
                        if (m is UnifiedFoldMember.Round) ids += m.round.id.removePrefix("bg-")
                    }
                }
            }
        }
        return ids
    }

    private fun collectServerFoldIds(lines: List<ChatLine>): Set<String> {
        val ids = mutableSetOf<String>()
        for (line in lines) {
            val payload = (line as? ChatLine.Extra)?.payload ?: continue
            when (payload) {
                is UnifiedFoldMember.ServerFold -> ids += payload.id
                is UnifiedBackgroundGroup -> {
                    for (m in payload.members) {
                        if (m is UnifiedFoldMember.ServerFold) ids += m.id
                    }
                }
            }
        }
        return ids
    }

    private fun toLineItem(item: Item): LineItem = LineItem(
        item = item,
        fold = item.fold?.let {
            persona.core.domain.lines.Fold(
                items = it.items,
                tools = it.tools,
                thoughts = it.thoughts,
                throughSeq = it.throughSeq,
                throughId = it.throughId,
                scope = it.scope,
                rounds = it.rounds,
                categories = it.categories.map { c -> FoldCategory(c.kind, c.count) },
            )
        },
    )
}
