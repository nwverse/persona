package persona.core.hub

import java.time.Instant
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.DecisionReview
import persona.core.contracts.JsonCodec
import persona.core.contracts.Supervision
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDecisionLater
import persona.core.contracts.generated.CoreTaskIdle
import persona.core.contracts.generated.CoreTaskIdleReason
import persona.core.contracts.generated.CoreTaskNeeds
import persona.core.contracts.generated.CoreTaskNeedsKind
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.CoreTaskPriority
import persona.core.contracts.generated.OwnerAsk
import persona.core.contracts.generated.RolePipelineAttentionState
import persona.core.contracts.generated.RolePipelineEffectiveState
import persona.core.contracts.generated.TodoBoardDue
import persona.core.contracts.generated.TodoBoardDueGroup
import persona.core.contracts.generated.TodoBoardDueKey
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoLine
import persona.core.contracts.generated.TodoLineKey
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary
import persona.core.contracts.generated.TodoID
import persona.core.domain.tasks.assistantEntries
import persona.core.domain.tasks.blockedDecisionChoice
import persona.core.domain.tasks.blockedViewAsk
import persona.core.domain.tasks.isBlockedDecision
import persona.core.domain.tasks.recheckDecision
import persona.core.domain.tasks.requiresDecisionDetailReview
import persona.core.domain.tasks.trayNeedsYou

class TaskDomainSupportTest {
    private fun raw(json: String) = JsonCodec.parseToJsonElement(json).jsonObject

    private fun richRow(id: String = "t1") = Todo(
        id = id,
        title = "old title",
        notes = "keep notes",
        doneAt = "2026-12-01T00:00:00Z",
        doneBy = "cancelled",
        doneReason = "old cancellation",
        cancelledReason = "old cancellation",
        dueAt = "2026-12-03T00:00:00Z",
        project = "old-project",
        priority = "high",
        quiet = true,
        directionId = "dir-old",
        effectiveDirectionId = "dir-effective-old",
        somedayUntil = "2026-12-30T00:00:00Z",
        agents = listOf(TodoAgent(machineId = "m1", sessionId = "s1", title = "Agent")),
        ask = TodoAsk(askedAt = "2026-12-02T00:00:00Z", question = "Continue?"),
        view = TodoSummary(
            phase = TodoPhase.NeedsYou,
            section = TodoListSection.NeedsYou,
            rank = 17,
            asks = listOf(OwnerAsk(id = "ask-1", kind = "decision", home = "todo")),
        ),
        after = listOf("t0"),
    )

    @Test fun summaryFoldsScalarsWithoutErasingRichFields() {
        val previous = richRow()
        val wire = CoreTaskRowWire(
            id = "t1",
            manager = "work",
            title = "new title",
            phase = CoreTaskPhase.NeedsYou,
            doneAt = null,
            dueAt = null,
            project = null,
            priority = CoreTaskPriority.Normal,
            quiet = false,
            effectiveDirectionId = null,
        )

        val merged = wire.mergeInto(previous, "work")

        assertEquals("new title", merged.title)
        assertEquals("work", merged.manager)
        assertEquals("task", merged.itemType)
        assertNull(merged.doneAt)
        assertNull(merged.doneBy)
        assertNull(merged.doneReason)
        assertNull(merged.cancelledReason)
        assertNull(merged.dueAt)
        assertNull(merged.project)
        assertNull(merged.priority)
        assertNull(merged.effectiveDirectionId)
        assertEquals("dir-old", merged.directionId)
        assertEquals(previous.agents, merged.agents)
        assertSame(previous.ask, merged.ask)
        assertEquals(17, merged.view?.rank)
        assertEquals("ask-1", merged.view?.asks?.single()?.id)
        assertEquals(listOf("t0"), merged.after)
    }

    @Test fun summaryAskPendingFalseClearsOnlyTheOpenAsk() {
        val previous = richRow()
        val merged = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.Working, askPending = false)
            .mergeInto(previous, null)

        assertNull(merged.ask)
        assertNull(merged.view?.asks)
        assertEquals(TodoListSection.Working, merged.view?.section)
    }

    @Test fun needsWireDecodesKindAndSince() {
        val wire = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw("""{"id":"t1","phase":"needs_you","ask_pending":true,"needs":{"kind":"decision","since":"2026-12-26T07:35:22Z"}}"""),
        )

        assertEquals("decision", wire.needs?.kind)
        assertEquals("2026-12-26T07:35:22Z", wire.needs?.since)
    }

    private fun waitingDetail(
        askedAt: String,
        phase: TodoPhase = TodoPhase.NeedsYou,
    ) = Todo(
        id = "t1",
        updatedAt = "2026-12-26T01:00:00Z",
        ask = TodoAsk(askedAt = askedAt, verdict = "needs_user"),
        view = TodoSummary(
            phase = phase,
            section = if (phase == TodoPhase.NeedsYou) TodoListSection.NeedsYou else TodoListSection.Working,
            since = askedAt,
            asks = listOf(OwnerAsk(id = "ask-1", kind = "decision", home = "todo")),
        ),
    )

    private fun waitingWire(
        since: String,
        phase: CoreTaskPhase = CoreTaskPhase.NeedsYou,
        askPending: Boolean? = true,
    ) = CoreTaskRowWire(
        id = "t1",
        phase = phase,
        updatedAt = "2026-12-26T01:00:00Z",
        askPending = askPending,
        needs = CoreTaskNeedsWire(kind = "decision", since = since),
    )

    @Test fun secondDecisionRoundRefetchesDetailWhenSinceAdvancesWithFrozenUpdatedAt() {
        val previous = waitingDetail("2026-12-26T07:35:22Z")
        val wire = waitingWire("2026-12-26T07:40:00Z")

        assertTrue(wire.needsBoundedDetail(previous, detailed = true))
    }

    @Test fun phaseAdvanceIntoWaitingRefetchesWithFrozenUpdatedAtEvenWithKnownAsk() {
        val previous = waitingDetail("2026-12-26T07:35:22Z", phase = TodoPhase.Working)
        val wire = waitingWire("2026-12-26T07:40:00Z")

        assertTrue(wire.needsBoundedDetail(previous, detailed = true))
    }

    @Test fun clearedAskPendingRefetchesStaleAskWithFrozenUpdatedAt() {
        val previous = waitingDetail("2026-12-26T07:35:22Z")
        val wire = waitingWire("2026-12-26T07:35:22Z", phase = CoreTaskPhase.Working, askPending = false)

        assertTrue(wire.needsBoundedDetail(previous, detailed = true))
    }

    @Test fun unchangedWaitingStateWithFrozenUpdatedAtKeepsDetailDedup() {
        val previous = waitingDetail("2026-12-26T07:35:22Z")
        val wire = waitingWire("2026-12-26T07:35:22Z")

        assertFalse(wire.needsBoundedDetail(previous, detailed = true))
    }

    @Test fun unchangedWaitingStateWithEquivalentTimestampFormatKeepsDetailDedup() {
        val previous = waitingDetail("2026-12-26T07:35:22.000Z")
        val wire = waitingWire("2026-12-26T07:35:22Z")

        assertFalse(wire.needsBoundedDetail(previous, detailed = true))
    }

    @Test fun firstPendingAskWithoutKnownAskStillRefetchesDetail() {
        val previous = Todo(
            id = "t1",
            updatedAt = "2026-12-26T01:00:00Z",
            view = TodoSummary(phase = TodoPhase.Working, section = TodoListSection.Working),
        )
        val wire = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = "2026-12-26T01:00:00Z",
            askPending = true,
            needs = CoreTaskNeedsWire(kind = "decision", since = "2026-12-26T07:35:22Z"),
        )

        assertTrue(wire.needsBoundedDetail(previous))
    }

    @Test fun freshnessWireDecodesCurrentAndRecheck() {
        val recheck = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw(
                """{"id":"t1","phase":"needs_you","ask_pending":true,"freshness":"recheck","needs":{"kind":"decision","since":"2026-12-26T07:35:22Z"}}""",
            ),
        )
        assertEquals("recheck", recheck.freshness)
        assertEquals("decision", recheck.needs?.kind)

        val current = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw("""{"id":"t1","phase":"needs_you","freshness":"current"}"""),
        )
        assertEquals("current", current.freshness)
    }

    private val decisionUpdatedAt = "2026-12-26T01:00:00Z"
    private val decisionSince = "2026-12-26T07:35:22Z"
    private val decisionNow = Instant.parse("2026-12-26T08:00:00Z").toEpochMilli()

    private fun decisionTodo(
        id: String = "t1",
        freshness: String? = "current",
        askPending: Boolean? = true,
        needs: CoreTaskNeeds? = CoreTaskNeeds(CoreTaskNeedsKind.Decision, decisionSince),
    ) = Todo(
        id = id,
        title = "Decision",
        origin = "main",
        directionId = "main",
        effectiveDirectionId = "main",
        createdAt = decisionUpdatedAt,
        updatedAt = decisionUpdatedAt,
        phase = CoreTaskPhase.NeedsYou,
        freshness = freshness,
        askPending = askPending,
        needs = needs,
        ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = decisionSince, question = "Continue?"),
        supervision = Supervision(supervisor = "main", state = "needs_user"),
        view = TodoSummary(
            phase = TodoPhase.NeedsYou,
            section = TodoListSection.NeedsYou,
            reason = TodoReason.OwnerDecides,
            since = decisionSince,
            rank = 0,
            asks = listOf(OwnerAsk(id = "ask-1", kind = "decision", home = "todo")),
        ),
    )

    @Test fun mergeIntoCarriesFreshnessNeedsAskPendingAndPhase() {
        val narrow = CoreTaskRowWire(
            id = "t_narrow",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            askPending = true,
            freshness = "recheck",
            needs = CoreTaskNeedsWire(kind = "decision", since = decisionSince),
            origin = "main",
            effectiveDirectionId = "main",
        ).mergeInto(null, "assistant")
        assertEquals("recheck", narrow.freshness)
        assertEquals(true, narrow.askPending)
        assertEquals(CoreTaskPhase.NeedsYou, narrow.phase)
        assertEquals(CoreTaskNeeds(CoreTaskNeedsKind.Decision, decisionSince), narrow.needs)
        assertTrue(narrow.view?.reason is TodoReason.Unknown)

        val previous = decisionTodo()
        val detailed = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            askPending = true,
            freshness = "recheck",
            needs = CoreTaskNeedsWire(kind = "decision", since = decisionSince),
        ).mergeInto(previous, "assistant")
        assertEquals("recheck", detailed.freshness)
        assertEquals(true, detailed.askPending)
        assertEquals(CoreTaskPhase.NeedsYou, detailed.phase)
        assertEquals(CoreTaskNeeds(CoreTaskNeedsKind.Decision, decisionSince), detailed.needs)
        assertEquals(TodoReason.OwnerDecides, detailed.view?.reason)
        assertSame(previous.ask, detailed.ask)
        assertSame(previous.supervision, detailed.supervision)

        // A Core row omits ask_pending=false, needs and freshness after they are withdrawn; on a cached Core
        // projection row that absence is authoritative, not an older hub.
        val omitted = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.NeedsYou).mergeInto(detailed, null)
        assertNull(omitted.freshness)
        assertEquals(false, omitted.askPending)
        assertNull(omitted.needs)
        assertNull(omitted.ask)
        assertNull(omitted.view?.asks)
        assertFalse(omitted.recheckDecision())

        val working = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.Working).mergeInto(detailed, null)
        assertEquals(CoreTaskPhase.Working, working.phase)
        assertNull(working.freshness)
        assertNull(working.needs)

        val clearedSummary = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.NeedsYou, askPending = false)
            .mergeInto(detailed, null)
        assertEquals(false, clearedSummary.askPending)
        assertNull(clearedSummary.freshness)
        assertNull(clearedSummary.ask)
        assertNull(clearedSummary.needs)

        val cleared = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            freshness = "recheck",
            needs = CoreTaskNeedsWire(kind = "decision"),
        ).mergeInto(detailed, null)
        assertEquals("recheck", cleared.freshness)
        assertEquals(false, cleared.askPending)
        assertNull(cleared.ask)
        assertNull(cleared.needs)
    }

    @Test fun omittedFreshnessClearsOnCoreProjectionNeedsYouAndOtherPhases() {
        val previous = decisionTodo(freshness = "recheck")

        val active = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.NeedsYou).mergeInto(previous, null)
        assertNull(active.freshness)
        assertNull(active.needs)
        assertEquals(false, active.askPending)
        assertNull(active.ask)

        val notNeedsYou = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.Working).mergeInto(previous, null)
        assertNull(notNeedsYou.freshness)

        val clearedAsk = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.NeedsYou, askPending = false)
            .mergeInto(previous, null)
        assertNull(clearedAsk.freshness)

        val explicit = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.NeedsYou, freshness = "current")
            .mergeInto(previous, null)
        assertEquals("current", explicit.freshness)
    }

    @Test fun agedDecisionFreshnessRecheckRefreshesDetailAndSuppressesCounting() {
        val previous = decisionTodo()
        val wire = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            askPending = true,
            freshness = "recheck",
            needs = CoreTaskNeedsWire(kind = "decision", since = decisionSince),
        )

        assertTrue(wire.needsBoundedDetail(previous, detailed = true))
        val merged = wire.mergeInto(previous, "assistant")
        assertEquals("recheck", merged.freshness)
        assertTrue(merged.recheckDecision())
        val entries = assistantEntries("main", "main", listOf(merged), emptyList(), emptyList(), emptyList(), emptyList(), decisionNow)
        assertTrue(entries.needsYou.none { it.key == "task:t1" })
        assertEquals(0, trayNeedsYou("main", entries, emptyList(), emptyList(), groupByOrigin = false).count)

        // Recovery to current refreshes again and restores counting.
        val recoveredWire = wire.copy(freshness = "current")
        assertTrue(recoveredWire.needsBoundedDetail(merged, detailed = true))
        val recovered = recoveredWire.mergeInto(merged, "assistant")
        assertEquals("current", recovered.freshness)
        assertFalse(recovered.recheckDecision())
        val recoveredEntries = assistantEntries(
            "main", "main", listOf(recovered), emptyList(), emptyList(), emptyList(), emptyList(), decisionNow,
        )
        assertEquals(1, trayNeedsYou("main", recoveredEntries, emptyList(), emptyList(), groupByOrigin = false).count)
    }

    @Test fun agedDecisionBecomingNoAskNeedsYouInterruptionClearsStaleStateAndRefetchesOnce() {
        val previous = decisionTodo(freshness = "recheck")
        val interruption = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
        )

        assertTrue(interruption.needsBoundedDetail(previous, detailed = true))
        val merged = interruption.mergeInto(previous, "assistant")
        assertNull(merged.needs)
        assertNull(merged.freshness)
        assertEquals(false, merged.askPending)
        assertNull(merged.ask)
        assertNull(merged.view?.asks)
        assertFalse(merged.recheckDecision())

        val entries = assistantEntries(
            "main", "main", listOf(merged), emptyList(), emptyList(), emptyList(), emptyList(), decisionNow,
        )
        assertTrue(entries.needsYou.any { it.key == "task:t1" })
        assertEquals(1, trayNeedsYou("main", entries, emptyList(), emptyList(), groupByOrigin = false).count)

        // Once the withdrawal cleared the cached row, the identical poll dedups instead of refetching.
        assertFalse(interruption.needsBoundedDetail(merged, detailed = true))
    }

    @Test fun noAskNeedsYouInterruptionClearsScalarsOnBoundedDetailRead() {
        val previous = decisionTodo(freshness = "recheck")
        val wire = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
        )
        val detail = raw(
            """
            {
              "id": "t1", "title": "Decision", "phase": "needs_you", "updated_at": "$decisionUpdatedAt",
              "origin": "main", "direction_id": "main", "effective_direction_id": "main", "agents": []
            }
            """.trimIndent(),
        )

        val merged = requireNotNull(mergeCoreTaskDetail(previous, detail, "assistant"))

        assertNull(merged.ask)
        assertEquals(false, merged.askPending)
        assertNull(merged.needs)
        assertNull(merged.freshness)
        assertNull(merged.view?.asks)
        assertFalse(merged.recheckDecision())
        assertFalse(wire.needsBoundedDetail(merged, detailed = true))
    }

    @Test fun agedDecisionToNonDecisionAskOmittingFreshnessClearsRecheck() {
        val previous = decisionTodo(freshness = "recheck")
        val nonDecision = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            askPending = true,
            needs = CoreTaskNeedsWire(kind = "verify", since = decisionSince),
        )

        assertTrue(nonDecision.needsBoundedDetail(previous, detailed = true))
        val merged = nonDecision.mergeInto(previous, "assistant")
        assertEquals(CoreTaskNeedsKind.Verify, merged.needs?.kind)
        assertNull(merged.freshness)
        assertEquals(true, merged.askPending)
        assertNull(merged.ask)
        assertNull(merged.view?.asks)
        assertFalse(merged.recheckDecision())
        // The stale decide ask is evicted while ask_pending stays true, so the next poll hydrates the new verify ask.
        assertTrue(nonDecision.needsBoundedDetail(merged, detailed = true))

        // A non-decision pending ask whose needs kind is unknown/omitted also clears the stale decision needs.
        val omittedNeeds = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            askPending = true,
        ).mergeInto(previous, "assistant")
        assertNull(omittedNeeds.needs)
        assertNull(omittedNeeds.freshness)
        assertEquals(true, omittedNeeds.askPending)
        assertFalse(omittedNeeds.recheckDecision())

        val detail = raw(
            """
            {
              "id": "t1", "title": "Decision", "phase": "needs_you", "updated_at": "$decisionUpdatedAt",
              "ask_pending": true, "needs": {"kind": "verify", "since": "$decisionSince"},
              "ask": {"outcome": "verify", "asked_at": "$decisionSince", "question": "Check?"},
              "origin": "main", "direction_id": "main", "effective_direction_id": "main", "agents": []
            }
            """.trimIndent(),
        )
        val detailMerged = requireNotNull(mergeCoreTaskDetail(previous, detail, "assistant"))
        assertEquals(CoreTaskNeedsKind.Verify, detailMerged.needs?.kind)
        assertNull(detailMerged.freshness)
        assertEquals("verify", detailMerged.ask?.outcome)
        assertFalse(detailMerged.recheckDecision())
        assertFalse(nonDecision.needsBoundedDetail(detailMerged, detailed = true))
    }

    @Test fun boundedDetailReadDoesNotSeedOmittedAskFromCachedRow() {
        val previous = decisionTodo(freshness = "recheck")
        val detail = raw(
            """
            {
              "id": "t1", "title": "Decision", "phase": "needs_you", "updated_at": "$decisionUpdatedAt",
              "ask_pending": true, "needs": {"kind": "verify", "since": "$decisionSince"},
              "origin": "main", "direction_id": "main", "effective_direction_id": "main", "agents": []
            }
            """.trimIndent(),
        )

        val merged = requireNotNull(mergeCoreTaskDetail(previous, detail, "assistant"))

        assertNull(merged.ask)
        assertEquals(true, merged.askPending)
        assertEquals(CoreTaskNeedsKind.Verify, merged.needs?.kind)
        assertNull(merged.freshness)
        assertFalse(merged.recheckDecision())
    }

    @Test fun pendingAskFlagWithoutCachedAskRefetchesOnceWhenClearedWithFrozenUpdatedAt() {
        val previous = Todo(
            id = "t1",
            updatedAt = decisionUpdatedAt,
            phase = CoreTaskPhase.NeedsYou,
            itemType = "task",
            askPending = true,
            view = TodoSummary(phase = TodoPhase.NeedsYou, section = TodoListSection.NeedsYou),
        )
        val cleared = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
        )

        assertTrue(cleared.needsBoundedDetail(previous, detailed = true))
        val merged = cleared.mergeInto(previous, null)
        assertEquals(false, merged.askPending)
        assertNull(merged.ask)
        assertFalse(cleared.needsBoundedDetail(merged, detailed = true))
    }

    @Test fun olderHubRowsWithoutFreshnessAndNeedsKeepDetailDedup() {
        val previous = Todo(
            id = "t1",
            updatedAt = decisionUpdatedAt,
            phase = CoreTaskPhase.NeedsYou,
            itemType = "task",
            view = TodoSummary(phase = TodoPhase.NeedsYou, section = TodoListSection.NeedsYou),
        )
        val wire = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
        )

        assertFalse(wire.needsBoundedDetail(previous, detailed = true))
        val merged = wire.mergeInto(previous, null)
        assertNull(merged.freshness)
        assertNull(merged.needs)
        assertEquals(false, merged.askPending)
        assertNull(merged.ask)
        assertFalse(wire.needsBoundedDetail(merged, detailed = true))

        val withAsk = waitingDetail("2026-12-26T07:35:22Z").copy(freshness = null, askPending = null)
        val olderWire = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = "2026-12-26T01:00:00Z",
        )
        assertFalse(olderWire.needsBoundedDetail(withAsk, detailed = true))
    }

    @Test fun narrowSummaryFreshnessRecheckUsesNeedsFallback() {
        val decision = CoreTaskRowWire(
            id = "t_narrow_decision",
            phase = CoreTaskPhase.NeedsYou,
            origin = "main",
            effectiveDirectionId = "main",
            askPending = true,
            freshness = "recheck",
            needs = CoreTaskNeedsWire(kind = "decision", since = decisionSince),
        ).mergeInto(null, "assistant")
        assertTrue(decision.view?.reason is TodoReason.Unknown)
        assertEquals(CoreTaskNeedsKind.Decision, decision.needs?.kind)
        assertTrue(decision.recheckDecision())
        val entries = assistantEntries(
            "main", "main", listOf(decision), emptyList(), emptyList(), emptyList(), emptyList(), decisionNow,
        )
        assertTrue(entries.needsYou.none { it.key == "task:t_narrow_decision" })
        assertEquals(0, trayNeedsYou("main", entries, emptyList(), emptyList(), groupByOrigin = false).count)

        val nonDecision = CoreTaskRowWire(
            id = "t_narrow_retry",
            phase = CoreTaskPhase.NeedsYou,
            origin = "main",
            effectiveDirectionId = "main",
            freshness = "recheck",
            needs = CoreTaskNeedsWire(kind = "failed_start", since = decisionSince),
        ).mergeInto(null, "assistant")
        assertEquals(CoreTaskNeedsKind.Unknown("failed_start"), nonDecision.needs?.kind)
        assertFalse(nonDecision.recheckDecision())
    }

    @Test fun pendingReviewIsJustFinishedAndSomedaySurvivesASummaryRefresh() {
        val review = CoreTaskRowWire(id = "review", phase = CoreTaskPhase.PendingReview)
            .mergeInto(null, null)
        assertEquals(TodoPhase.Ready, review.view?.phase)
        assertEquals(TodoListSection.JustFinished, review.view?.section)

        val somedayPrevious = Todo(
            id = "later",
            somedayUntil = "2026-12-30T00:00:00Z",
            view = TodoSummary(phase = TodoPhase.Todo, section = TodoListSection.Todo),
        )
        val someday = CoreTaskRowWire(id = "later", phase = CoreTaskPhase.Idle)
            .mergeInto(somedayPrevious, null)
        assertEquals(TodoListSection.Someday, someday.view?.section)
    }

    @Test fun unknownCorePhaseAndPriorityRemainVisible() {
        val wire = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw("""{"id":"future","phase":"future_phase","priority":"urgent"}"""),
        )

        val merged = wire.mergeInto(null, null)

        assertEquals(TodoPhase.Unknown("future_phase"), merged.view?.phase)
        assertEquals("urgent", merged.priority)
    }

    @Test fun writeReceiptPreservesRichStateAndClearsAuthoritativeScalars() {
        val previous = richRow()
        val receipt = raw("""{"id":"t1","title":"written","notes":"written notes","quiet":false}""")

        val merged = mergeTodoWrite(previous, receipt, "t1", "work")

        assertEquals("written", merged.title)
        assertEquals("written notes", merged.notes)
        assertEquals("work", merged.manager)
        assertEquals(previous.agents, merged.agents)
        assertEquals(previous.ask, merged.ask)
        assertEquals(17, merged.view?.rank)
        assertEquals("ask-1", merged.view?.asks?.single()?.id)
        assertNull(merged.doneAt)
        assertNull(merged.doneBy)
        assertNull(merged.doneReason)
        assertNull(merged.cancelledReason)
        assertNull(merged.cancelledAt)
        assertNull(merged.dueAt)
        assertNull(merged.project)
        assertNull(merged.priority)
    }

    @Test fun detailFoldKeepsUnsentViewAndDirectionState() {
        val previous = richRow()
        val detail = raw("""{
            "id":"t1","title":"detail","notes":"detail notes","phase":"working",
            "updated_at":"2026-12-22T00:00:00Z"
        }""")

        val merged = requireNotNull(mergeCoreTaskDetail(previous, detail, "work"))

        assertEquals("detail notes", merged.notes)
        assertEquals(17, merged.view?.rank)
        assertEquals("ask-1", merged.view?.asks?.single()?.id)
        assertEquals("dir-old", merged.directionId)
        assertEquals("dir-effective-old", merged.effectiveDirectionId)
        assertEquals("2026-12-30T00:00:00Z", merged.somedayUntil)
        assertEquals(listOf("t0"), merged.after)
    }

    @Test fun narrowSummaryMapsOriginSupervisorAndPipelineAttribution() {
        val payload = raw(
            """
            {
              "id": "t_narrow", "manager": "assistant", "title": "Fix the export button", "phase": "working",
              "updated_at": "2026-12-23T08:00:00Z", "effective_direction_id": "dir-eff",
              "origin": "conv-explore", "supervisor": "conv-sup", "working": {"reason": "running"},
              "role_pipeline": {
                "state": "running", "effective_state": "running", "revision": 5, "current": 0, "total": 2,
                "rework_rounds": 0, "max_rework_rounds": 2,
                "stages": [
                  {"id": "s1", "kind": "implement", "role": "dev", "current": true},
                  {"id": "s2", "kind": "review", "role": "reviewer"}
                ],
                "updated_at": "2026-12-23T08:00:00Z", "visible_in_dock": true,
                "attention_state": "auto_processing", "owner_action_required": false,
                "handler": {"kind": "stage_agent", "role": "dev", "retry_count": 1, "max_retries": 2},
                "human_reason": "Stage 1 (dev) is working on the task.",
                "suggested_actions": ["nudge_receipt", "retry_stage"],
                "technical_detail": "state=running stage=1/2"
              }
            }
            """.trimIndent(),
        )
        val wire = JsonCodec.decodeFromJsonElement(CoreTaskRowWire.serializer(), payload)
        val item = wire.mergeInto(null, "assistant")
        assertEquals("conv-explore", item.origin)
        assertEquals("dir-eff", item.effectiveDirectionId)
        assertEquals("conv-sup", item.supervision?.supervisor)
        assertEquals(RolePipelineEffectiveState.Running, item.rolePipeline?.effectiveState)
        assertEquals(true, item.rolePipeline?.visibleInDock)
        assertEquals(RolePipelineAttentionState.AutoProcessing, item.rolePipeline?.attentionState)
        assertEquals(false, item.rolePipeline?.ownerActionRequired)
        assertEquals(1, item.rolePipeline?.handler?.retryCount)
        assertEquals("Stage 1 (dev) is working on the task.", item.rolePipeline?.humanReason)
        assertEquals(listOf("nudge_receipt", "retry_stage"), item.rolePipeline?.suggestedActions?.map { it.raw })
        assertEquals("state=running stage=1/2", item.rolePipeline?.technicalDetail)

        // Older Hub without origin/supervisor keeps the resolved direction as the legacy home.
        val old = CoreTaskRowWire(
            id = "t_old", phase = CoreTaskPhase.Working, updatedAt = "2026-12-23T08:00:00Z",
            effectiveDirectionId = "dir-legacy",
        ).mergeInto(null, "assistant")
        assertEquals("dir-legacy", old.origin)
        assertEquals("dir-legacy", old.effectiveDirectionId)
        assertNull(old.supervision)

        // A pending_review row without a detail read keeps the conservative user_check classification floor.
        val review = CoreTaskRowWire(
            id = "t_review", phase = CoreTaskPhase.PendingReview, supervisor = "conv-sup",
        ).mergeInto(null, "assistant")
        assertEquals("conv-sup", review.supervision?.supervisor)
        assertEquals("user_check", review.supervision?.state)

        // A working reviewing row reads as the supervisor's pending review.
        val reviewing = CoreTaskRowWire(
            id = "t_reviewing", phase = CoreTaskPhase.Working, supervisor = "conv-sup",
            working = persona.core.contracts.generated.CoreTaskWorking(persona.core.contracts.generated.CoreTaskWorkingReason.Reviewing),
        ).mergeInto(null, "assistant")
        assertEquals("conv-sup", reviewing.supervision?.supervisor)
        assertEquals("pending_review", reviewing.supervision?.state)

        // A working row with an ordinary supervisor keeps the supervisor without forging a review state.
        val working = CoreTaskRowWire(
            id = "t_working", phase = CoreTaskPhase.Working, supervisor = "conv-sup",
            working = persona.core.contracts.generated.CoreTaskWorking(persona.core.contracts.generated.CoreTaskWorkingReason.Running),
        ).mergeInto(null, "assistant")
        assertEquals("conv-sup", working.supervision?.supervisor)
        assertEquals("", working.supervision?.state)
    }

    @Test fun mergedCountsCoverBothDomainsQuietCanWaitSomedayAndCarriedSteps() {
        val rows = listOf(
            Todo(id = "parent", view = view(TodoListSection.Working)),
            Todo(id = "child", partOf = "parent", view = view(TodoListSection.Todo)),
            Todo(id = "needs", view = view(TodoListSection.NeedsYou)),
            Todo(id = "quiet-needs", quiet = true, view = view(TodoListSection.NeedsYou)),
            Todo(id = "can-wait", view = view(TodoListSection.CanWait)),
            Todo(
                id = "someday",
                somedayUntil = "2026-12-30T00:00:00Z",
                view = view(TodoListSection.Todo),
            ),
            Todo(id = "working", view = view(TodoListSection.Working)),
            Todo(id = "waiting", view = view(TodoListSection.Waiting)),
            Todo(
                id = "just-finished",
                doneAt = "2026-12-21T00:00:00Z",
                view = view(TodoListSection.JustFinished, TodoPhase.Ready),
            ),
            Todo(
                id = "cancelled",
                cancelledAt = "2026-12-21T00:00:00Z",
                view = view(TodoListSection.Done, TodoPhase.Done),
            ),
            Todo(id = "todo", view = view(TodoListSection.Todo)),
        )

        val counts = rows.dualDomainCounts()

        assertEquals(7, counts.open)
        assertEquals(1, counts.needsYou)
        assertEquals(3, counts.inProgress)
        assertEquals(2, counts.sections.needsYou)
        assertEquals(1, counts.sections.canWait)
        assertEquals(2, counts.sections.working)
        assertEquals(1, counts.sections.waiting)
        assertEquals(1, counts.sections.todo)
        assertEquals(1, counts.sections.someday)
        assertEquals(1, counts.sections.justFinished)
        assertEquals(1, counts.sections.done)
    }

    @Test fun dueMergeAddsCountsDeduplicatesIdsAndKeepsEarliestBoundary() {
        val overdue = TodoBoardDueKey.of("overdue")
        val first = TodoBoardDue(
            groups = listOf(TodoBoardDueGroup(overdue, 2, 2, ids("a", "shared"))),
            nextBoundary = "2026-12-23T00:00:00Z",
            zone = "Asia/Tokyo",
        )
        val second = TodoBoardDue(
            groups = listOf(TodoBoardDueGroup(overdue, 1, 1, ids("shared", "b"))),
            nextBoundary = "2026-12-22T00:00:00Z",
            zone = "UTC",
        )

        val merged = requireNotNull(mergeTodoDue(first, second))

        assertEquals(3, merged.groups.single().totalCount)
        assertEquals(3, merged.groups.single().visibleCount)
        assertEquals(ids("a", "shared", "b"), merged.groups.single().todoIds)
        assertEquals("2026-12-22T00:00:00Z", merged.nextBoundary)
        assertEquals("Asia/Tokyo", merged.zone)
    }

    @Test fun personalScheduleOnlyRowsAreSkipped() {
        val item = raw("""{"id":"p1","title":"Schedule","schedule_only":true}""")
        assertNull(personalTodoFromJson(item, null))

        val normal = personalTodoFromJson(raw("""{"id":"p2","title":"Milk"}"""), "work")
        assertEquals("work", normal?.manager)
        assertEquals("personal", normal?.itemType)
        assertTrue(normal?.view?.section == TodoListSection.Todo)
    }

    @Test fun staleFailedStartClearedWhenTaskRestartsClosesCancelsOrIsSuperseded() {
        val failedAt = "2026-12-29T08:00:00Z"
        val doneAt = "2026-12-29T10:00:00Z"
        val cachedFailed = Todo(
            id = "t_prod",
            title = "Deploy release",
            origin = "main",
            doneAt = failedAt,
            updatedAt = failedAt,
            startError = "Codex paused on Hooks need review",
            failedStartSuperseded = false,
            phase = CoreTaskPhase.NeedsYou,
            needs = CoreTaskNeeds(kind = CoreTaskNeedsKind.Retry, since = failedAt),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.FailedStart,
                line = TodoLine(key = TodoLineKey.FailedStart.raw),
                asks = listOf(OwnerAsk(id = "todo:retry@$failedAt", kind = "retry", home = "todo")),
            ),
        )

        // 1. Summary refresh after task succeeded and was accepted (`phase: "done"`, `done_reason: "accepted"`).
        val doneSummary = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw("""{"id":"t_prod","title":"Deploy release","phase":"done","done_at":"$doneAt","updated_at":"$doneAt","done_by":"review","done_reason":"accepted"}"""),
        )
        val mergedDone = doneSummary.mergeInto(cachedFailed, "assistant")
        assertNull(mergedDone.startError)
        assertNull(mergedDone.failedStartSuperseded)
        assertEquals(CoreTaskPhase.Done, mergedDone.phase)
        assertNull(mergedDone.needs)
        assertEquals("review", mergedDone.doneBy)
        assertEquals("accepted", mergedDone.doneReason)
        assertEquals(TodoPhase.Done, mergedDone.view?.phase)
        assertEquals(TodoReason.Completed, mergedDone.view?.reason)
        assertNull(mergedDone.view?.line)
        assertNull(mergedDone.view?.asks)

        // 2. Detail fetch after completion omits `start_error` and `failed_start_superseded` (omitempty/omitzero).
        val doneDetail = raw("""{"id":"t_prod","title":"Deploy release","phase":"done","done_at":"$doneAt","updated_at":"$doneAt","done_by":"review","done_reason":"accepted"}""")
        val mergedDetail = requireNotNull(mergeCoreTaskDetail(cachedFailed, doneDetail, "assistant"))
        assertNull(mergedDetail.startError)
        assertNull(mergedDetail.failedStartSuperseded)
        assertEquals(TodoReason.Completed, mergedDetail.view?.reason)
        assertNull(mergedDetail.view?.line)
        assertNull(mergedDetail.view?.asks)

        // 3. Summary refresh after task restarted and is working.
        val workingSummary = CoreTaskRowWire(
            id = "t_prod",
            title = "Deploy release",
            phase = CoreTaskPhase.Working,
            updatedAt = "2026-12-29T08:10:00Z",
        )
        val mergedWorking = workingSummary.mergeInto(cachedFailed, "assistant")
        assertNull(mergedWorking.startError)
        assertNull(mergedWorking.failedStartSuperseded)
        assertEquals(CoreTaskPhase.Working, mergedWorking.phase)
        assertNull(mergedWorking.needs)
        assertEquals(TodoReason.Unknown(""), mergedWorking.view?.reason)
        assertNull(mergedWorking.view?.line)
        assertNull(mergedWorking.view?.asks)

        // 4. Summary refresh after cancellation or supersession by another completed task.
        val cancelledSummary = CoreTaskRowWire(
            id = "t_prod",
            title = "Deploy release",
            phase = CoreTaskPhase.Cancelled,
            doneAt = doneAt,
            cancelledAt = doneAt,
            updatedAt = doneAt,
        )
        val mergedCancelled = cancelledSummary.mergeInto(cachedFailed, "assistant")
        assertNull(mergedCancelled.startError)
        assertNull(mergedCancelled.failedStartSuperseded)
        assertEquals(TodoReason.Canceled, mergedCancelled.view?.reason)
        assertNull(mergedCancelled.view?.asks)

        val supersededSummary = CoreTaskRowWire(
            id = "t_prod",
            title = "Deploy release",
            phase = CoreTaskPhase.Done,
            doneAt = failedAt,
            updatedAt = doneAt,
            failedStartSuperseded = true,
        )
        val mergedSuperseded = supersededSummary.mergeInto(cachedFailed, "assistant")
        assertEquals(true, mergedSuperseded.failedStartSuperseded)
        assertEquals(TodoListSection.Done, mergedSuperseded.view?.section)
        assertEquals(TodoReason.Superseded, mergedSuperseded.view?.reason)
        assertNull(mergedSuperseded.view?.asks)

        // 5. Write receipt closing or reopening the failed-start row clears stale failure scalars.
        val closedWrite = mergeTodoWrite(cachedFailed, raw("""{"id":"t_prod","title":"Deploy release","done_at":"$doneAt"}"""), "t_prod", "assistant")
        assertNull(closedWrite.startError)
        assertNull(closedWrite.failedStartSuperseded)
        assertEquals(TodoPhase.Done, closedWrite.view?.phase)
        assertEquals(TodoReason.Completed, closedWrite.view?.reason)
        assertNull(closedWrite.view?.asks)

        val reopenedWrite = mergeTodoWrite(cachedFailed, raw("""{"id":"t_prod","title":"Deploy release"}"""), "t_prod", "assistant")
        assertNull(reopenedWrite.startError)
        assertNull(reopenedWrite.failedStartSuperseded)
        assertEquals(TodoReason.Unknown(""), reopenedWrite.view?.reason)
        assertNull(reopenedWrite.view?.asks)

        // 6. Idle refresh with a non-start_failed idle reason also clears stale failure scalars.
        val finishedIdle = CoreTaskRowWire(
            id = "t_prod",
            title = "Deploy release",
            phase = CoreTaskPhase.Idle,
            idle = CoreTaskIdle(reason = CoreTaskIdleReason.Finished),
            updatedAt = doneAt,
        ).mergeInto(cachedFailed, "assistant")
        assertNull(finishedIdle.startError)
        assertNull(finishedIdle.failedStartSuperseded)
        assertEquals(TodoReason.Unknown(""), finishedIdle.view?.reason)
    }

    @Test fun staleNeedsUserDecisionClearedAcrossAnswerWorkingAndUserCheckTransitions() {
        val createdAt = "2026-12-29T05:00:00Z"
        val askedAt = "2026-12-29T05:08:00Z"
        val userCheckAt = "2026-12-29T05:48:00Z"
        val checkNow = Instant.parse("2026-12-29T06:07:00Z").toEpochMilli()
        val cachedNeedsUser = Todo(
            id = "todo_48833",
            title = "Sync remote host config",
            origin = "conv_dir",
            directionId = "conv_dir",
            effectiveDirectionId = "conv_dir",
            createdAt = createdAt,
            updatedAt = createdAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = true,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, askedAt),
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Which remote alias should be used?",
                askedAt = askedAt,
                question = "Provide the target alias or continue with fallback.",
                options = listOf(
                    TodoDecisionOption(label = "Use fallback path", leadsTo = "Continue with fallback"),
                    TodoDecisionOption(label = "Provide host alias", leadsTo = "Use custom remote host"),
                ),
            ),
            supervision = Supervision(supervisor = "conv_dir", state = "needs_user"),
            decisionReview = DecisionReview(reviewAt = askedAt, dismissalId = "dism-1"),
            decisionLater = TodoDecisionLater(roundAt = askedAt, laterUntil = "2026-12-29T09:00:00Z", receipt = "later-1"),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = askedAt,
                asks = listOf(
                    OwnerAsk(
                        id = "todo:decision@$askedAt",
                        kind = "decision",
                        home = "todo",
                        round = askedAt,
                    ),
                ),
            ),
        )

        // 1. Answered -> working summary omits ask_pending (server omitempty) and keeps updated_at frozen.
        val workingSummary = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw("""{"id":"todo_48833","title":"Sync remote host config","phase":"working","updated_at":"$createdAt","supervisor":"conv_dir","effective_direction_id":"conv_dir"}"""),
        )
        assertTrue(workingSummary.needsBoundedDetail(cachedNeedsUser, detailed = true))
        val mergedWorking = workingSummary.mergeInto(cachedNeedsUser, "assistant")
        assertNull(mergedWorking.ask)
        assertEquals(false, mergedWorking.askPending)
        assertEquals("", mergedWorking.supervision?.state)
        assertEquals("conv_dir", mergedWorking.supervision?.supervisor)
        assertEquals(TodoReason.Unknown(""), mergedWorking.view?.reason)
        assertNull(mergedWorking.view?.asks)
        val workingEntries = assistantEntries(
            "conv_dir", "conv_main", listOf(mergedWorking), emptyList(), emptyList(), emptyList(), emptyList(), checkNow,
        )
        assertTrue(workingEntries.needsYou.none { it.key == "task:todo_48833" })

        // 2. Detail read after answer omits ask, ask_pending, decision_review, and decision_later: all must clear.
        val workingDetailRaw = raw(
            """{"id":"todo_48833","title":"Sync remote host config","notes":"sync","phase":"working","updated_at":"$createdAt","supervision":{"supervisor":"conv_dir","state":""}}""",
        )
        val mergedWorkingDetail = requireNotNull(mergeCoreTaskDetail(cachedNeedsUser, workingDetailRaw, "assistant"))
        assertNull(mergedWorkingDetail.ask)
        assertNull(mergedWorkingDetail.decisionReview)
        assertNull(mergedWorkingDetail.decisionLater)
        assertEquals(false, mergedWorkingDetail.askPending)
        assertEquals("", mergedWorkingDetail.supervision?.state)
        assertNull(mergedWorkingDetail.view?.asks)

        // 3. Direct summary transition needs_user -> pending_review (user_check) with ask_pending=true and frozen updated_at:
        //    must evict the stale outcome="decide" ask immediately and still request bounded detail for the new user_check ask.
        val userCheckSummary = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw("""{"id":"todo_48833","title":"Sync remote host config","phase":"pending_review","ask_pending":true,"updated_at":"$createdAt","supervisor":"conv_dir","effective_direction_id":"conv_dir"}"""),
        )
        assertTrue(userCheckSummary.needsBoundedDetail(cachedNeedsUser, detailed = true))
        val mergedUserCheckSummary = userCheckSummary.mergeInto(cachedNeedsUser, "assistant")
        assertNull(mergedUserCheckSummary.ask)
        assertEquals(true, mergedUserCheckSummary.askPending)
        assertEquals("user_check", mergedUserCheckSummary.supervision?.state)
        assertEquals(TodoPhase.Ready, mergedUserCheckSummary.view?.phase)
        assertEquals(TodoReason.Unknown(""), mergedUserCheckSummary.view?.reason)
        assertNull(mergedUserCheckSummary.view?.asks)
        // Because ask was evicted while ask_pending=true, a subsequent poll retries detail hydration automatically.
        assertTrue(userCheckSummary.needsBoundedDetail(mergedUserCheckSummary, detailed = true))

        // 4. Authoritative user_check detail installs the new verification ask and clears stale decision metadata;
        //    unchanged subsequent polls dedup cleanly.
        val userCheckDetailRaw = raw(
            """{"id":"todo_48833","title":"Sync remote host config","notes":"sync","phase":"pending_review","ask_pending":true,"updated_at":"$createdAt","supervision":{"supervisor":"conv_dir","state":"user_check"},"ask":{"verdict":"✅ 做完了：请验收结果","asked_at":"$userCheckAt","summary":"Fallback workspace verified"}}""",
        )
        val mergedUserCheckDetail = requireNotNull(mergeCoreTaskDetail(cachedNeedsUser, userCheckDetailRaw, "assistant"))
        assertEquals("✅ 做完了：请验收结果", mergedUserCheckDetail.ask?.verdict)
        assertNull(mergedUserCheckDetail.ask?.outcome)
        assertEquals(userCheckAt, mergedUserCheckDetail.ask?.askedAt)
        assertEquals("user_check", mergedUserCheckDetail.supervision?.state)
        assertNull(mergedUserCheckDetail.decisionReview)
        assertNull(mergedUserCheckDetail.decisionLater)
        assertFalse(mergedUserCheckDetail.isBlockedDecision)
        assertFalse(userCheckSummary.needsBoundedDetail(mergedUserCheckDetail, detailed = true))

        // 5. Blocked decision ask on both todo.ask and todo.view.asks is also cleared on PendingReview (user_check).
        val cachedBlocked = cachedNeedsUser.copy(
            ask = cachedNeedsUser.ask!!.copy(delivery = "blocked", chosen = "Use fallback path"),
            view = cachedNeedsUser.view!!.copy(
                asks = listOf(
                    OwnerAsk(
                        id = "todo:decision@$askedAt",
                        kind = "decision",
                        home = "todo",
                        round = askedAt,
                        delivery = "blocked",
                        chosen = "Use fallback path",
                    ),
                ),
            ),
        )
        assertTrue(cachedBlocked.isBlockedDecision)
        val blockedToUserCheck = userCheckSummary.mergeInto(cachedBlocked, "assistant")
        assertNull(blockedToUserCheck.ask)
        assertNull(blockedToUserCheck.view?.asks)
        assertFalse(blockedToUserCheck.isBlockedDecision)

        // 6. A newer needs_user decision round evicts the older round's ask on summary merge.
        val nextRoundSummary = CoreTaskRowWire(
            id = "todo_48833",
            title = "Sync remote host config",
            phase = CoreTaskPhase.NeedsYou,
            askPending = true,
            updatedAt = createdAt,
            needs = CoreTaskNeedsWire(kind = "decision", since = "2026-12-29T05:30:00Z"),
        )
        assertTrue(nextRoundSummary.needsBoundedDetail(cachedNeedsUser, detailed = true))
        val mergedNextRound = nextRoundSummary.mergeInto(cachedNeedsUser, "assistant")
        assertNull(mergedNextRound.ask)
        assertTrue(nextRoundSummary.needsBoundedDetail(mergedNextRound, detailed = true))
    }

    @Test fun failedStartCoreRowStaleViewAsksAndOmissionRulesHarmonize() {
        val failedAt = "2026-12-29T08:00:00Z"
        val retryAsk = OwnerAsk(id = "todo:retry@$failedAt", kind = "retry", home = "todo")
        val nonRetryAsk = OwnerAsk(id = "ask-decision", kind = "decision", home = "todo")
        val cachedFailed = Todo(
            id = "t_prod",
            title = "Deploy release",
            origin = "main",
            doneAt = failedAt,
            updatedAt = failedAt,
            startError = "Codex paused on Hooks need review",
            failedStartSuperseded = false,
            phase = CoreTaskPhase.NeedsYou,
            askPending = true,
            needs = CoreTaskNeeds(kind = CoreTaskNeedsKind.Retry, since = failedAt),
            ask = TodoAsk(verdict = "Retry", askedAt = failedAt, question = "Retry?"),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.FailedStart,
                line = TodoLine(key = TodoLineKey.FailedStart.raw),
                asks = listOf(retryAsk, nonRetryAsk),
            ),
        )

        // A still-failed Core summary with frozen updated_at keeps retry state and does not refetch.
        val retryWire = CoreTaskRowWire(
            id = "t_prod",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = failedAt,
            askPending = true,
            needs = CoreTaskNeedsWire(kind = "retry", since = failedAt),
        )
        assertFalse(retryWire.needsBoundedDetail(cachedFailed, detailed = true))
        val stillFailed = retryWire.mergeInto(cachedFailed, "assistant")
        assertEquals("Codex paused on Hooks need review", stillFailed.startError)
        assertEquals(TodoReason.FailedStart, stillFailed.view?.reason)
        assertEquals(listOf(retryAsk, nonRetryAsk), stillFailed.view?.asks)
        assertEquals(CoreTaskNeedsKind.Retry, stillFailed.needs?.kind)
        assertEquals(true, stillFailed.askPending)

        // A Core needs_you row that withdraws the retry ask (omits needs/ask_pending) clears stale failed-start state
        // and stale view asks; the first withdrawal refetches once, then the identical poll dedups.
        val noAskWire = CoreTaskRowWire(
            id = "t_prod",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = failedAt,
        )
        assertTrue(noAskWire.needsBoundedDetail(cachedFailed, detailed = true))
        val noAsk = noAskWire.mergeInto(cachedFailed, "assistant")
        assertNull(noAsk.startError)
        assertNull(noAsk.failedStartSuperseded)
        assertEquals(TodoReason.Unknown(""), noAsk.view?.reason)
        assertNull(noAsk.view?.line)
        assertNull(noAsk.view?.asks)
        assertEquals(false, noAsk.askPending)
        assertNull(noAsk.ask)
        assertNull(noAsk.needs)
        assertNull(noAsk.freshness)
        assertFalse(noAskWire.needsBoundedDetail(noAsk, detailed = true))

        // A live non-retry summary need on a Core needs_you row clears failed-start while keeping live needs/freshness.
        val verifyWire = CoreTaskRowWire(
            id = "t_prod",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = failedAt,
            askPending = true,
            freshness = "current",
            needs = CoreTaskNeedsWire(kind = "verify", since = failedAt),
        )
        assertTrue(verifyWire.needsBoundedDetail(cachedFailed, detailed = true))
        val verified = verifyWire.mergeInto(cachedFailed, "assistant")
        assertNull(verified.startError)
        assertNull(verified.failedStartSuperseded)
        assertEquals(TodoReason.Unknown(""), verified.view?.reason)
        assertNull(verified.view?.line)
        assertNull(verified.view?.asks)
        assertEquals(CoreTaskNeedsKind.Verify, verified.needs?.kind)
        assertEquals("current", verified.freshness)
        assertEquals(true, verified.askPending)

        // Cached start_failed Core rows (needs=Retry, no freshness/askPending) keep only the non-retry view asks when
        // they move out of NeedsYou: the cleared Retry need must not be mistaken for a decision withdrawal.
        val cachedFailedCore = cachedFailed.copy(ask = null, askPending = null, freshness = null)
        for ((phase, idle) in listOf(
            CoreTaskPhase.Working to null,
            CoreTaskPhase.Waiting to null,
            CoreTaskPhase.PendingReview to null,
            CoreTaskPhase.Idle to CoreTaskIdle(reason = CoreTaskIdleReason.Finished),
        )) {
            val transitioned = CoreTaskRowWire(
                id = "t_prod",
                title = "Deploy release",
                phase = phase,
                idle = idle,
                updatedAt = "2026-12-29T08:10:00Z",
            ).mergeInto(cachedFailedCore, "assistant")
            assertNull(transitioned.startError)
            assertNull(transitioned.failedStartSuperseded)
            assertEquals(TodoReason.Unknown(""), transitioned.view?.reason)
            assertNull(transitioned.view?.line)
            assertEquals(listOf(nonRetryAsk), transitioned.view?.asks)
            assertNull(transitioned.ask)
            assertEquals(false, transitioned.askPending)
            assertNull(transitioned.needs)
        }

        // A retry-only start_failed cached row returns no view asks after the retry ask is filtered out.
        val retryOnly = cachedFailedCore.copy(view = cachedFailedCore.view?.copy(asks = listOf(retryAsk)))
        val workingRetryOnly = CoreTaskRowWire(
            id = "t_prod",
            title = "Deploy release",
            phase = CoreTaskPhase.Working,
            updatedAt = "2026-12-29T08:10:00Z",
        ).mergeInto(retryOnly, "assistant")
        assertNull(workingRetryOnly.startError)
        assertEquals(TodoReason.Unknown(""), workingRetryOnly.view?.reason)
        assertNull(workingRetryOnly.view?.asks)

        // A Core decision row moving to Working still clears view asks (decision needs are a real withdrawal).
        val decisionWorking = CoreTaskRowWire(
            id = "t1",
            title = "Decision",
            phase = CoreTaskPhase.Working,
            updatedAt = decisionUpdatedAt,
        ).mergeInto(decisionTodo(freshness = null, askPending = null), "assistant")
        assertNull(decisionWorking.needs)
        assertNull(decisionWorking.freshness)
        assertNull(decisionWorking.ask)
        assertEquals(false, decisionWorking.askPending)
        assertNull(decisionWorking.view?.asks)

        val decisionWorkingRecheck = CoreTaskRowWire(
            id = "t1",
            title = "Decision",
            phase = CoreTaskPhase.Working,
            updatedAt = decisionUpdatedAt,
        ).mergeInto(decisionTodo(freshness = "recheck", askPending = null), "assistant")
        assertNull(decisionWorkingRecheck.needs)
        assertNull(decisionWorkingRecheck.freshness)
        assertNull(decisionWorkingRecheck.view?.asks)

        // An aged decision Core row closed by Core clears decision state and stale view asks.
        val decision = decisionTodo(freshness = "recheck")
        val closed = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw("""{"id":"t1","title":"Decision","phase":"done","done_at":"$failedAt","updated_at":"$failedAt"}"""),
        ).mergeInto(decision, "assistant")
        assertNull(closed.freshness)
        assertNull(closed.needs)
        assertNull(closed.ask)
        assertEquals(false, closed.askPending)
        assertNull(closed.view?.asks)
        assertFalse(closed.recheckDecision())

        // A bounded detail read strips both PRs' omitted authoritative scalars and stale view asks before overlaying.
        val decisionDetail = raw(
            """
            {
              "id": "t1", "title": "Decision", "phase": "needs_you", "updated_at": "$decisionUpdatedAt",
              "origin": "main", "direction_id": "main", "effective_direction_id": "main", "agents": []
            }
            """.trimIndent(),
        )
        val detailMerged = requireNotNull(mergeCoreTaskDetail(decision, decisionDetail, "assistant"))
        assertNull(detailMerged.startError)
        assertNull(detailMerged.failedStartSuperseded)
        assertNull(detailMerged.ask)
        assertEquals(false, detailMerged.askPending)
        assertNull(detailMerged.needs)
        assertNull(detailMerged.freshness)
        assertNull(detailMerged.view?.asks)
        assertFalse(detailMerged.recheckDecision())

        val failedDetail = raw(
            """
            {
              "id": "t_prod", "title": "Deploy release", "phase": "needs_you", "updated_at": "$failedAt",
              "origin": "main", "direction_id": "main", "effective_direction_id": "main", "agents": []
            }
            """.trimIndent(),
        )
        val detailCleared = requireNotNull(mergeCoreTaskDetail(cachedFailed, failedDetail, "assistant"))
        assertNull(detailCleared.startError)
        assertNull(detailCleared.failedStartSuperseded)
        assertNull(detailCleared.ask)
        assertEquals(false, detailCleared.askPending)
        assertNull(detailCleared.needs)
        assertNull(detailCleared.freshness)
        assertNull(detailCleared.view?.asks)

        // Even when the narrow summary decode falls back, every stripped authoritative scalar stays cleared.
        val fallbackPrevious = cachedFailed.copy(
            doneBy = "review",
            doneReason = "accepted",
            seenAt = "2026-12-29T09:00:00Z",
            cancelledReason = "old cancellation",
            dueAt = "2026-12-30T00:00:00Z",
            project = "old-project",
            priority = "high",
            freshness = "recheck",
            askPending = true,
            ask = TodoAsk(verdict = "Retry", askedAt = failedAt, question = "Retry?"),
            needs = CoreTaskNeeds(kind = CoreTaskNeedsKind.Decision, since = decisionSince),
        )
        val fallbackDetail = raw(
            """
            {
              "title": "Deploy release", "phase": "needs_you", "updated_at": "$failedAt",
              "origin": "main", "direction_id": "main", "effective_direction_id": "main", "agents": []
            }
            """.trimIndent(),
        )
        val fallback = requireNotNull(mergeCoreTaskDetail(fallbackPrevious, fallbackDetail, "assistant"))
        assertNull(fallback.doneAt)
        assertNull(fallback.doneBy)
        assertNull(fallback.doneReason)
        assertNull(fallback.seenAt)
        assertNull(fallback.cancelledAt)
        assertNull(fallback.cancelledReason)
        assertNull(fallback.dueAt)
        assertNull(fallback.project)
        assertNull(fallback.priority)
        assertNull(fallback.startError)
        assertNull(fallback.failedStartSuperseded)
        assertNull(fallback.ask)
        assertNull(fallback.askPending)
        assertNull(fallback.needs)
        assertNull(fallback.freshness)
        assertNull(fallback.view?.asks)
    }

    @Test fun failedStartRetryHarmonizesCoreOmissionDecisionEvictionAndUserCheck() {
        val failedAt = "2026-12-29T08:00:00Z"
        val userCheckAt = "2026-12-29T05:48:00Z"
        val retryAsk = OwnerAsk(id = "todo:retry@$failedAt", kind = "retry", home = "todo")
        val decisionAsk = OwnerAsk(
            id = "todo:decision@$failedAt",
            kind = "decision",
            home = "todo",
            round = failedAt,
        )
        val blockedAsk = OwnerAsk(
            id = "ask-blocked",
            kind = "decision",
            home = "todo",
            delivery = "blocked",
            chosen = "Use fallback path",
        )
        val agentAsk = OwnerAsk(id = "ask-agent", kind = "permission", home = "agent")
        val unroundedAsk = OwnerAsk(id = "ask-decision", kind = "decision", home = "todo")
        val cachedRetry = Todo(
            id = "t_combo",
            title = "Deploy release",
            origin = "main",
            directionId = "main",
            effectiveDirectionId = "main",
            createdAt = failedAt,
            updatedAt = failedAt,
            doneAt = failedAt,
            startError = "Codex paused on Hooks need review",
            failedStartSuperseded = false,
            phase = CoreTaskPhase.NeedsYou,
            needs = CoreTaskNeeds(kind = CoreTaskNeedsKind.Retry, since = failedAt),
            supervision = Supervision(supervisor = "main", state = "needs_user"),
            decisionReview = DecisionReview(reviewAt = failedAt, dismissalId = "dism-1"),
            decisionLater = TodoDecisionLater(
                roundAt = failedAt,
                laterUntil = "2026-12-29T09:00:00Z",
                receipt = "later-1",
            ),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.FailedStart,
                line = TodoLine(key = TodoLineKey.FailedStart.raw),
                since = failedAt,
                asks = listOf(retryAsk, decisionAsk, agentAsk, unroundedAsk),
            ),
        )

        // Frozen updated_at summary to working omits ask_pending, needs and freshness.
        val workingSummary = CoreTaskRowWire(
            id = "t_combo",
            title = "Deploy release",
            phase = CoreTaskPhase.Working,
            updatedAt = failedAt,
            supervisor = "main",
        )
        assertTrue(workingSummary.needsBoundedDetail(cachedRetry, detailed = true))
        val mergedWorking = workingSummary.mergeInto(cachedRetry, "assistant")
        assertNull(mergedWorking.startError)
        assertNull(mergedWorking.failedStartSuperseded)
        assertEquals(TodoReason.Unknown(""), mergedWorking.view?.reason)
        assertNull(mergedWorking.view?.line)
        assertEquals(false, mergedWorking.askPending)
        assertNull(mergedWorking.ask)
        assertNull(mergedWorking.needs)
        assertNull(mergedWorking.freshness)
        assertEquals("", mergedWorking.supervision?.state)
        assertEquals(listOf(agentAsk, unroundedAsk), mergedWorking.view?.asks)
        assertFalse(workingSummary.needsBoundedDetail(mergedWorking, detailed = true))

        // Detail read drops omitted authoritative scalars and stale decision metadata.
        val workingDetail = raw(
            """
            {
              "id": "t_combo", "title": "Deploy release", "phase": "working", "updated_at": "$failedAt",
              "supervision": {"supervisor": "main", "state": ""}, "origin": "main", "agents": []
            }
            """.trimIndent(),
        )
        val mergedWorkingDetail = requireNotNull(mergeCoreTaskDetail(cachedRetry, workingDetail, "assistant"))
        assertNull(mergedWorkingDetail.startError)
        assertNull(mergedWorkingDetail.failedStartSuperseded)
        assertNull(mergedWorkingDetail.ask)
        assertEquals(false, mergedWorkingDetail.askPending)
        assertNull(mergedWorkingDetail.decisionReview)
        assertNull(mergedWorkingDetail.decisionLater)
        assertNull(mergedWorkingDetail.needs)
        assertNull(mergedWorkingDetail.freshness)
        assertNull(mergedWorkingDetail.view?.asks)
        assertFalse(workingSummary.needsBoundedDetail(mergedWorkingDetail, detailed = true))

        // A stale outcome=decide ask on the retry row transitions to pending_review user_check.
        val cachedDecision = cachedRetry.copy(
            ask = TodoAsk(outcome = "decide", verdict = "Which?", askedAt = failedAt, question = "Continue?"),
            askPending = true,
            view = cachedRetry.view?.copy(
                reason = TodoReason.OwnerDecides,
                asks = listOf(retryAsk, decisionAsk, blockedAsk, agentAsk, unroundedAsk),
            ),
        )
        val userCheckSummary = CoreTaskRowWire(
            id = "t_combo",
            title = "Deploy release",
            phase = CoreTaskPhase.PendingReview,
            askPending = true,
            updatedAt = failedAt,
            supervisor = "main",
        )
        assertTrue(userCheckSummary.needsBoundedDetail(cachedDecision, detailed = true))
        val mergedUserCheck = userCheckSummary.mergeInto(cachedDecision, "assistant")
        assertNull(mergedUserCheck.startError)
        assertNull(mergedUserCheck.failedStartSuperseded)
        assertNull(mergedUserCheck.ask)
        assertEquals(true, mergedUserCheck.askPending)
        assertEquals("user_check", mergedUserCheck.supervision?.state)
        assertEquals(TodoReason.Unknown(""), mergedUserCheck.view?.reason)
        assertNull(mergedUserCheck.needs)
        assertNull(mergedUserCheck.freshness)
        assertEquals(listOf(agentAsk, unroundedAsk), mergedUserCheck.view?.asks)
        assertTrue(userCheckSummary.needsBoundedDetail(mergedUserCheck, detailed = true))

        val userCheckDetail = raw(
            """
            {
              "id": "t_combo", "title": "Deploy release", "phase": "pending_review", "ask_pending": true,
              "updated_at": "$failedAt", "supervision": {"supervisor": "main", "state": "user_check"},
              "ask": {"verdict": "Verification needed", "asked_at": "$userCheckAt", "summary": "Ready"}
            }
            """.trimIndent(),
        )
        val mergedUserCheckDetail = requireNotNull(mergeCoreTaskDetail(cachedDecision, userCheckDetail, "assistant"))
        assertEquals("Verification needed", mergedUserCheckDetail.ask?.verdict)
        assertNull(mergedUserCheckDetail.ask?.outcome)
        assertNull(mergedUserCheckDetail.startError)
        assertNull(mergedUserCheckDetail.failedStartSuperseded)
        assertNull(mergedUserCheckDetail.decisionReview)
        assertNull(mergedUserCheckDetail.decisionLater)
        assertNull(mergedUserCheckDetail.needs)
        assertNull(mergedUserCheckDetail.freshness)
        assertNull(mergedUserCheckDetail.view?.asks)
        assertEquals("user_check", mergedUserCheckDetail.supervision?.state)
        assertFalse(mergedUserCheckDetail.isBlockedDecision)
        assertFalse(userCheckSummary.needsBoundedDetail(mergedUserCheckDetail, detailed = true))
    }

    @Test fun olderHubDetailPreservesActiveAskNeedsAndViewAsksAcrossOmittedAskPendingPoll() {
        val askedAt = "2026-12-29T05:08:00Z"
        val riskAsk = OwnerAsk(
            id = "todo:decision@$askedAt",
            kind = "decision",
            home = "todo",
            round = askedAt,
            risk = "open",
        )
        val olderRow = Todo(
            id = "old_hub",
            title = "Older hub task",
            origin = "dir-old",
            directionId = "dir-old",
            effectiveDirectionId = "dir-old",
            createdAt = askedAt,
            updatedAt = askedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = null,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, askedAt),
            ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = askedAt, question = "Proceed?"),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = askedAt,
                asks = listOf(riskAsk),
            ),
        )
        val detailRaw = raw(
            """
            {
              "id": "old_hub", "title": "Older hub task", "phase": "needs_you", "updated_at": "$askedAt",
              "ask": {"outcome": "decide", "verdict": "Choose", "asked_at": "$askedAt", "question": "Proceed?"},
              "needs": {"kind": "decision", "since": "$askedAt"}, "origin": "dir-old", "agents": []
            }
            """.trimIndent(),
        )

        val detailed = requireNotNull(mergeCoreTaskDetail(olderRow, detailRaw, "assistant"))

        // An older hub never sent ask_pending; the detail fold must not invent true from the present ask.
        assertNull(detailed.askPending)
        assertEquals("decide", detailed.ask?.outcome)
        assertEquals(CoreTaskNeedsKind.Decision, detailed.needs?.kind)
        assertEquals(listOf(riskAsk), detailed.view?.asks)

        val narrow = CoreTaskRowWire(
            id = "old_hub",
            title = "Older hub task",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = askedAt,
            origin = "dir-old",
        ).mergeInto(detailed, "assistant")

        assertNull(narrow.askPending)
        assertEquals("decide", narrow.ask?.outcome)
        assertEquals(CoreTaskNeedsKind.Decision, narrow.needs?.kind)
        assertEquals(listOf(riskAsk), narrow.view?.asks)
        assertEquals("open", narrow.view?.asks?.single()?.risk)
        assertTrue(requiresDecisionDetailReview(narrow))

        // A newer hub that delivered ask_pending=true and then omits it still withdraws stale state.
        val newerRow = decisionTodo(freshness = "current").copy(
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = decisionSince,
                asks = listOf(
                    OwnerAsk(
                        id = "todo:decision@$decisionSince",
                        kind = "decision",
                        home = "todo",
                        round = decisionSince,
                        risk = "open",
                    ),
                ),
            ),
        )
        val withdrawn = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
        ).mergeInto(newerRow, "assistant")
        assertEquals(false, withdrawn.askPending)
        assertNull(withdrawn.ask)
        assertNull(withdrawn.needs)
        assertNull(withdrawn.view?.asks)
    }

    @Test fun runAskNeedsAndViewAsksSurviveOmittedOrFalseAskPendingUntilNeedsClears() {
        val runSince = "2026-12-29T06:00:00Z"
        val runAsk = OwnerAsk(
            id = "run:m1/s1@$runSince",
            kind = "plan",
            home = "run",
            text = "Approve this plan?",
        )
        val previous = Todo(
            id = "run_task",
            title = "Approve plan",
            origin = "dir-run",
            directionId = "dir-run",
            effectiveDirectionId = "dir-run",
            updatedAt = decisionUpdatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Plan, runSince),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.AgentAsks,
                since = runSince,
                asks = listOf(runAsk),
            ),
        )
        val summary = CoreTaskRowWire(
            id = "run_task",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            needs = CoreTaskNeedsWire(kind = "plan", since = runSince),
        )

        val omitted = summary.mergeInto(previous, "assistant")
        assertEquals(CoreTaskNeedsKind.Plan, omitted.needs?.kind)
        assertEquals(listOf(runAsk), omitted.view?.asks)
        val repeated = summary.mergeInto(omitted, "assistant")
        assertEquals(CoreTaskNeedsKind.Plan, repeated.needs?.kind)
        assertEquals(listOf(runAsk), repeated.view?.asks)
        assertFalse(summary.needsBoundedDetail(repeated, detailed = true))

        val explicitFalse = summary.copy(askPending = false).mergeInto(previous, "assistant")
        assertEquals(CoreTaskNeedsKind.Plan, explicitFalse.needs?.kind)
        assertEquals(listOf(runAsk), explicitFalse.view?.asks)

        // The run ask's needs disappearing from a newer Core summary clears both needs and its run asks.
        val resolvedNeeds = CoreTaskRowWire(
            id = "run_task",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
        ).mergeInto(omitted, "assistant")
        assertNull(resolvedNeeds.needs)
        assertNull(resolvedNeeds.view?.asks)

        // Leaving Needs you also clears the run-level needs and asks.
        val working = CoreTaskRowWire(
            id = "run_task",
            phase = CoreTaskPhase.Working,
            updatedAt = decisionUpdatedAt,
        ).mergeInto(omitted, "assistant")
        assertNull(working.needs)
        assertNull(working.view?.asks)
    }

    @Test fun coreDetailAndNeedsKindSwitchKeepSameRoundDecisionRiskAndClearStaleAsks() {
        val riskAsk = OwnerAsk(
            id = "todo:decision@$decisionSince",
            kind = "decision",
            home = "todo",
            round = decisionSince,
            risk = "open",
        )
        val previous = Todo(
            id = "risk_task",
            title = "Drop legacy table",
            origin = "main",
            directionId = "main",
            effectiveDirectionId = "main",
            createdAt = decisionUpdatedAt,
            updatedAt = decisionUpdatedAt,
            phase = CoreTaskPhase.NeedsYou,
            freshness = "current",
            askPending = true,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, decisionSince),
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Choose",
                askedAt = decisionSince,
                question = "Drop it?",
                options = listOf(TodoDecisionOption(label = "Drop")),
            ),
            supervision = Supervision(supervisor = "main", state = "needs_user"),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = decisionSince,
                asks = listOf(riskAsk),
            ),
        )
        assertTrue(requiresDecisionDetailReview(previous))

        val detailRaw = raw(
            """
            {
              "id": "risk_task", "title": "Drop legacy table", "phase": "needs_you",
              "updated_at": "$decisionUpdatedAt", "ask_pending": true,
              "needs": {"kind": "decision", "since": "$decisionSince"},
              "ask": {"outcome": "decide", "verdict": "Choose", "asked_at": "$decisionSince",
                      "question": "Drop it?", "options": [{"label": "Drop"}]},
              "supervision": {"supervisor": "main", "state": "needs_user"},
              "origin": "main", "agents": []
            }
            """.trimIndent(),
        )
        val detailed = requireNotNull(mergeCoreTaskDetail(previous, detailRaw, "assistant"))
        assertEquals(listOf(riskAsk), detailed.view?.asks)
        assertEquals("open", detailed.view?.asks?.single()?.risk)
        assertTrue(requiresDecisionDetailReview(detailed))

        // A run ask becoming the summary's top need switches needs.kind while the same decision round stays open.
        val switched = CoreTaskRowWire(
            id = "risk_task",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            askPending = true,
            needs = CoreTaskNeedsWire(kind = "plan", since = "2026-12-29T06:00:00Z"),
        ).mergeInto(detailed, "assistant")
        assertEquals(CoreTaskNeedsKind.Plan, switched.needs?.kind)
        assertEquals("decide", switched.ask?.outcome)
        assertEquals(listOf(riskAsk), switched.view?.asks)
        assertEquals("open", switched.view?.asks?.single()?.risk)
        assertTrue(requiresDecisionDetailReview(switched))

        val switchedDetailRaw = raw(
            """
            {
              "id": "risk_task", "title": "Drop legacy table", "phase": "needs_you",
              "updated_at": "$decisionUpdatedAt", "ask_pending": true,
              "needs": {"kind": "plan", "since": "2026-12-29T06:00:00Z"},
              "ask": {"outcome": "decide", "verdict": "Choose", "asked_at": "$decisionSince",
                      "question": "Drop it?", "options": [{"label": "Drop"}]},
              "supervision": {"supervisor": "main", "state": "needs_user"},
              "origin": "main", "agents": []
            }
            """.trimIndent(),
        )
        val switchedDetail = requireNotNull(mergeCoreTaskDetail(detailed, switchedDetailRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Plan, switchedDetail.needs?.kind)
        assertEquals(listOf(riskAsk), switchedDetail.view?.asks)
        assertTrue(requiresDecisionDetailReview(switchedDetail))

        // A new decision round or a closed task still clears the stale risk ask.
        val nextRound = CoreTaskRowWire(
            id = "risk_task",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            askPending = true,
            needs = CoreTaskNeedsWire(kind = "decision", since = "2026-12-29T06:00:00Z"),
        ).mergeInto(detailed, "assistant")
        assertNull(nextRound.ask)
        assertNull(nextRound.view?.asks)

        val closed = CoreTaskRowWire(
            id = "risk_task",
            phase = CoreTaskPhase.Done,
            doneAt = decisionUpdatedAt,
            updatedAt = decisionUpdatedAt,
        ).mergeInto(detailed, "assistant")
        assertNull(closed.view?.asks)
        assertNull(closed.ask)
    }

    @Test fun coreDetailOmittingAskPendingPreservesSameRoundRiskAndLaterWithdrawsClears() {
        val riskAsk = OwnerAsk(
            id = "todo:decision@$decisionSince",
            kind = "decision",
            home = "todo",
            round = decisionSince,
            risk = "open",
        )
        fun decisionRow() = Todo(
            id = "risk_task",
            title = "Drop legacy table",
            origin = "main",
            directionId = "main",
            effectiveDirectionId = "main",
            createdAt = decisionUpdatedAt,
            updatedAt = decisionUpdatedAt,
            phase = CoreTaskPhase.NeedsYou,
            freshness = "current",
            askPending = true,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, decisionSince),
            ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = decisionSince, question = "Drop it?"),
            supervision = Supervision(supervisor = "main", state = "needs_user"),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = decisionSince,
                asks = listOf(riskAsk),
            ),
        )
        val detailRaw = raw(
            """
            {
              "id": "risk_task", "title": "Drop legacy table", "phase": "needs_you",
              "updated_at": "$decisionUpdatedAt",
              "needs": {"kind": "decision", "since": "$decisionSince"},
              "ask": {"outcome": "decide", "verdict": "Choose", "asked_at": "$decisionSince", "question": "Drop it?"},
              "origin": "main", "agents": []
            }
            """.trimIndent(),
        )
        val detailed = requireNotNull(mergeCoreTaskDetail(decisionRow(), detailRaw, "assistant"))
        assertEquals(true, detailed.askPending)
        assertEquals("decide", detailed.ask?.outcome)
        assertEquals(CoreTaskNeedsKind.Decision, detailed.needs?.kind)
        assertEquals(listOf(riskAsk), detailed.view?.asks)
        assertEquals("open", detailed.view?.asks?.single()?.risk)
        assertTrue(requiresDecisionDetailReview(detailed))

        val askOnlyRaw = raw(
            """
            {
              "id": "risk_task", "title": "Drop legacy table", "phase": "needs_you",
              "updated_at": "$decisionUpdatedAt",
              "ask": {"outcome": "decide", "verdict": "Choose", "asked_at": "$decisionSince", "question": "Drop it?"},
              "origin": "main", "agents": []
            }
            """.trimIndent(),
        )
        val askOnly = requireNotNull(mergeCoreTaskDetail(decisionRow(), askOnlyRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Decision, askOnly.needs?.kind)
        assertEquals(listOf(riskAsk), askOnly.view?.asks)
        assertTrue(requiresDecisionDetailReview(askOnly))

        val endedRaw = raw(
            """
            {
              "id": "risk_task", "title": "Drop legacy table", "phase": "needs_you",
              "updated_at": "$decisionUpdatedAt", "origin": "main", "agents": []
            }
            """.trimIndent(),
        )
        val ended = requireNotNull(mergeCoreTaskDetail(detailed, endedRaw, "assistant"))
        assertNull(ended.ask)
        assertEquals(false, ended.askPending)
        assertNull(ended.needs)
        assertNull(ended.view?.asks)

        val withdrawn = CoreTaskRowWire(
            id = "risk_task",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
        ).mergeInto(detailed, "assistant")
        assertEquals(false, withdrawn.askPending)
        assertNull(withdrawn.ask)
        assertNull(withdrawn.needs)
        assertNull(withdrawn.view?.asks)
    }

    @Test fun needsKindShiftKeepsRiskAskAndDedupesDetailRechecks() {
        val riskAsk = OwnerAsk(
            id = "todo:decision@$decisionSince",
            kind = "decision",
            home = "todo",
            round = decisionSince,
            risk = "open",
        )
        val previous = Todo(
            id = "risk_task",
            title = "Drop legacy table",
            origin = "main",
            directionId = "main",
            effectiveDirectionId = "main",
            createdAt = decisionUpdatedAt,
            updatedAt = decisionUpdatedAt,
            phase = CoreTaskPhase.NeedsYou,
            freshness = "current",
            askPending = true,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, decisionSince),
            ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = decisionSince, question = "Drop it?"),
            supervision = Supervision(supervisor = "main", state = "needs_user"),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = decisionSince,
                asks = listOf(riskAsk),
            ),
        )
        val detailRaw = raw(
            """
            {
              "id": "risk_task", "title": "Drop legacy table", "phase": "needs_you",
              "updated_at": "$decisionUpdatedAt", "ask_pending": true,
              "needs": {"kind": "decision", "since": "$decisionSince"},
              "ask": {"outcome": "decide", "verdict": "Choose", "asked_at": "$decisionSince", "question": "Drop it?"},
              "supervision": {"supervisor": "main", "state": "needs_user"},
              "origin": "main", "agents": []
            }
            """.trimIndent(),
        )
        val detailed = requireNotNull(mergeCoreTaskDetail(previous, detailRaw, "assistant"))
        val runSince = "2026-12-29T06:00:00Z"
        val switchedWire = CoreTaskRowWire(
            id = "risk_task",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            askPending = true,
            needs = CoreTaskNeedsWire(kind = "plan", since = runSince),
        )
        val switched = switchedWire.mergeInto(detailed, "assistant")
        assertEquals(CoreTaskNeedsKind.Plan, switched.needs?.kind)
        assertEquals("decide", switched.ask?.outcome)
        assertEquals(listOf(riskAsk), switched.view?.asks)
        assertEquals("open", switched.view?.asks?.single()?.risk)
        assertTrue(requiresDecisionDetailReview(switched))
        // The plan round has not been detailed yet, so the narrow poll still retries its detail read.
        assertTrue(switchedWire.needsBoundedDetail(switched, detailed = true))

        val repeated = switchedWire.mergeInto(switched, "assistant")
        assertEquals(CoreTaskNeedsKind.Plan, repeated.needs?.kind)
        assertEquals(listOf(riskAsk), repeated.view?.asks)
        assertTrue(switchedWire.needsBoundedDetail(repeated, detailed = true))

        val switchedDetailRaw = raw(
            """
            {
              "id": "risk_task", "title": "Drop legacy table", "phase": "needs_you",
              "updated_at": "$decisionUpdatedAt", "ask_pending": true,
              "needs": {"kind": "plan", "since": "$runSince"},
              "ask": {"outcome": "decide", "verdict": "Choose", "asked_at": "$decisionSince", "question": "Drop it?"},
              "supervision": {"supervisor": "main", "state": "needs_user"},
              "origin": "main", "agents": []
            }
            """.trimIndent(),
        )
        val switchedDetail = requireNotNull(mergeCoreTaskDetail(switched, switchedDetailRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Plan, switchedDetail.needs?.kind)
        assertEquals(listOf(riskAsk), switchedDetail.view?.asks)
        assertTrue(requiresDecisionDetailReview(switchedDetail))
        // The leading plan need carries `needs.since` for the run ask, so the summary cannot prove which round the
        // secondary decision ask is on; the bounded detail read keeps confirming it while ask_pending stays true.
        assertTrue(switchedWire.needsBoundedDetail(switchedDetail, detailed = true))

        val omittedWire = switchedWire.copy(askPending = null)
        val omitted = omittedWire.mergeInto(switched, "assistant")
        assertEquals(CoreTaskNeedsKind.Plan, omitted.needs?.kind)
        assertNull(omitted.ask)
        assertNull(omitted.view?.asks)
    }

    @Test fun coreDetailReconcilesRunAndStepAsksByNeedsKindAndRound() {
        val runSince = "2026-12-29T05:00:00Z"
        val runAsk = OwnerAsk(id = "run:m1/s1@$runSince", kind = "plan", home = "run", text = "Approve?")
        val previous = Todo(
            id = "run_task",
            title = "Approve plan",
            origin = "dir-run",
            directionId = "dir-run",
            effectiveDirectionId = "dir-run",
            updatedAt = decisionUpdatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Plan, runSince),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.AgentAsks,
                since = runSince,
                asks = listOf(runAsk),
            ),
        )
        val detailRaw = raw(
            """
            {
              "id": "run_task", "title": "Approve plan", "phase": "needs_you",
              "updated_at": "$decisionUpdatedAt", "needs": {"kind": "plan", "since": "$runSince"},
              "origin": "dir-run", "agents": []
            }
            """.trimIndent(),
        )
        val detailed = requireNotNull(mergeCoreTaskDetail(previous, detailRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Plan, detailed.needs?.kind)
        assertEquals(listOf(runAsk), detailed.view?.asks)
        val planWire = CoreTaskRowWire(
            id = "run_task",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            needs = CoreTaskNeedsWire(kind = "plan", since = runSince),
        )
        assertFalse(planWire.needsBoundedDetail(detailed, detailed = true))

        val questionSince = "2026-12-29T06:00:00Z"
        val changedRaw = raw(
            """
            {
              "id": "run_task", "title": "Approve plan", "phase": "needs_you",
              "updated_at": "$decisionUpdatedAt", "needs": {"kind": "question", "since": "$questionSince"},
              "origin": "dir-run", "agents": []
            }
            """.trimIndent(),
        )
        val changed = requireNotNull(mergeCoreTaskDetail(detailed, changedRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Question, changed.needs?.kind)
        assertNull(changed.view?.asks)
        assertFalse(
            CoreTaskRowWire(
                id = "run_task",
                phase = CoreTaskPhase.NeedsYou,
                updatedAt = decisionUpdatedAt,
                needs = CoreTaskNeedsWire(kind = "question", since = questionSince),
            ).needsBoundedDetail(changed, detailed = true),
        )

        val nextPlanSince = "2026-12-29T06:30:00Z"
        val advancedRaw = raw(
            """
            {
              "id": "run_task", "title": "Approve plan", "phase": "needs_you",
              "updated_at": "$decisionUpdatedAt", "needs": {"kind": "plan", "since": "$nextPlanSince"},
              "origin": "dir-run", "agents": []
            }
            """.trimIndent(),
        )
        val advanced = requireNotNull(mergeCoreTaskDetail(detailed, advancedRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Plan, advanced.needs?.kind)
        assertEquals(nextPlanSince, advanced.needs?.since)
        assertNull(advanced.view?.asks)

        val refreshedAsk = runAsk.copy(id = "run:m1/s1@$nextPlanSince")
        val refreshed = requireNotNull(
            mergeCoreTaskDetail(
                detailed.copy(view = detailed.view?.copy(asks = listOf(refreshedAsk))),
                advancedRaw,
                "assistant",
            ),
        )
        assertEquals(listOf(refreshedAsk), refreshed.view?.asks)

        val stepSince = "2026-12-29T05:30:00Z"
        val stepRunAsk = OwnerAsk(
            id = "step:todo_sb2/run:m1/s-guide@$stepSince",
            kind = "question",
            home = "run",
            text = "Which guide?",
        )
        val stepRunPrevious = Todo(
            id = "step_run_task",
            title = "Pick guide",
            origin = "dir-run",
            updatedAt = decisionUpdatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Question, stepSince),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.AgentAsks,
                since = stepSince,
                asks = listOf(stepRunAsk),
            ),
        )
        val stepRunDetailRaw = raw(
            """
            {
              "id": "step_run_task", "title": "Pick guide", "phase": "needs_you",
              "updated_at": "$decisionUpdatedAt", "needs": {"kind": "question", "since": "$stepSince"},
              "origin": "dir-run", "agents": []
            }
            """.trimIndent(),
        )
        val stepRunDetailed = requireNotNull(mergeCoreTaskDetail(stepRunPrevious, stepRunDetailRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Question, stepRunDetailed.needs?.kind)
        assertEquals(listOf(stepRunAsk), stepRunDetailed.view?.asks)
    }

    @Test fun stepDecisionAskSurvivesOmittedOrFalseAskPendingAcrossLegacyNarrowAndDetail() {
        val stepAskedAt = "2026-12-29T05:08:00Z"
        val stepAsk = OwnerAsk(
            id = "step:todo_ad2/todo:decision@$stepAskedAt",
            kind = "decision",
            home = "todo",
            round = stepAskedAt,
            risk = "open",
        )
        fun legacyRow() = Todo(
            id = "todo_ad1",
            title = "Plan the Kyoto stay",
            origin = "conv_main",
            directionId = "conv_main",
            effectiveDirectionId = "conv_main",
            updatedAt = decisionUpdatedAt,
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = stepAskedAt,
                asks = listOf(stepAsk),
            ),
        )
        val narrow = CoreTaskRowWire(
            id = "todo_ad1",
            title = "Plan the Kyoto stay",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            needs = CoreTaskNeedsWire(kind = "decision", since = stepAskedAt),
            origin = "conv_main",
        )
        val merged = narrow.mergeInto(legacyRow(), "assistant")
        assertEquals(CoreTaskNeedsKind.Decision, merged.needs?.kind)
        assertEquals(listOf(stepAsk), merged.view?.asks)
        assertEquals("open", merged.view?.asks?.single()?.risk)
        assertFalse(narrow.needsBoundedDetail(merged, detailed = true))

        val repeated = narrow.mergeInto(merged, "assistant")
        assertEquals(CoreTaskNeedsKind.Decision, repeated.needs?.kind)
        assertEquals(listOf(stepAsk), repeated.view?.asks)
        assertFalse(narrow.needsBoundedDetail(repeated, detailed = true))

        val explicitFalse = narrow.copy(askPending = false).mergeInto(legacyRow(), "assistant")
        assertEquals(CoreTaskNeedsKind.Decision, explicitFalse.needs?.kind)
        assertEquals(listOf(stepAsk), explicitFalse.view?.asks)

        val detailRaw = raw(
            """
            {
              "id": "todo_ad1", "title": "Plan the Kyoto stay", "phase": "needs_you",
              "updated_at": "$decisionUpdatedAt", "needs": {"kind": "decision", "since": "$stepAskedAt"},
              "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )
        val detailed = requireNotNull(mergeCoreTaskDetail(merged, detailRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Decision, detailed.needs?.kind)
        assertEquals(listOf(stepAsk), detailed.view?.asks)
        assertEquals("open", detailed.view?.asks?.single()?.risk)
        assertFalse(narrow.needsBoundedDetail(detailed, detailed = true))

        val ended = CoreTaskRowWire(
            id = "todo_ad1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
        ).mergeInto(detailed, "assistant")
        assertNull(ended.needs)
        // An omitted `needs` may be needsOf leaving out an unknown leading ask kind, so the step ask stays until its
        // own step authority or a phase exit withdraws it.
        assertEquals(listOf(stepAsk), ended.view?.asks)

        val working = CoreTaskRowWire(
            id = "todo_ad1",
            phase = CoreTaskPhase.Working,
            updatedAt = decisionUpdatedAt,
        ).mergeInto(detailed, "assistant")
        assertNull(working.needs)
        assertNull(working.view?.asks)
    }

    @Test fun blockedStepDecisionAskSurvivesLeadingNeedKindShiftAcrossNarrowPollAndDetail() {
        val updatedAt = "2026-12-29T04:00:00Z"
        val stepRound = "2026-12-29T05:08:00Z"
        val planSince = "2026-12-29T06:00:00Z"
        val questionSince = "2026-12-29T06:30:00Z"
        val nextDecisionRound = "2026-12-29T07:00:00Z"
        val blockedStepAsk = OwnerAsk(
            id = "step:s1/todo:decision@$stepRound",
            kind = "decision",
            home = "todo",
            round = stepRound,
            delivery = "blocked",
            chosen = "Use fallback path",
            risk = "open",
        )
        fun stepRow(
            needs: CoreTaskNeeds = CoreTaskNeeds(CoreTaskNeedsKind.Decision, stepRound),
            viewSince: String = stepRound,
        ) = Todo(
            id = "todo_blocked_step",
            title = "Plan the Kyoto stay",
            origin = "conv_main",
            directionId = "conv_main",
            effectiveDirectionId = "conv_main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            needs = needs,
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = viewSince,
                asks = listOf(blockedStepAsk),
            ),
        )
        fun narrowWire(kind: String, since: String) = CoreTaskRowWire(
            id = "todo_blocked_step",
            title = "Plan the Kyoto stay",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            needs = CoreTaskNeedsWire(kind = kind, since = since),
            origin = "conv_main",
        )
        fun detailRaw(kind: String, since: String) = raw(
            """
            {
              "id": "todo_blocked_step", "title": "Plan the Kyoto stay", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": {"kind": "$kind", "since": "$since"},
              "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )

        // The step decision ask is the lead before a parent run ask arrives; its round has not been detailed yet.
        val initial = stepRow()
        val planWire = narrowWire("plan", planSince)
        assertTrue(planWire.needsBoundedDetail(initial, detailed = true))
        val planNarrow = planWire.mergeInto(initial, "assistant")
        assertEquals(CoreTaskNeedsKind.Plan, planNarrow.needs?.kind)
        assertEquals(listOf(blockedStepAsk), planNarrow.view?.asks)
        assertEquals(blockedStepAsk, planNarrow.blockedViewAsk())
        assertEquals("Use fallback path", planNarrow.blockedDecisionChoice())
        assertTrue(planNarrow.isBlockedDecision)
        // The unrefreshed plan round still retries its detail read instead of spinning on stale asks.
        assertTrue(planWire.needsBoundedDetail(planNarrow, detailed = true))
        val planRepeated = planWire.mergeInto(planNarrow, "assistant")
        assertEquals(listOf(blockedStepAsk), planRepeated.view?.asks)
        assertEquals(blockedStepAsk, planRepeated.blockedViewAsk())
        assertEquals("Use fallback path", planRepeated.blockedDecisionChoice())

        val planDetailed = requireNotNull(mergeCoreTaskDetail(planRepeated, detailRaw("plan", planSince), "assistant"))
        assertEquals(CoreTaskNeedsKind.Plan, planDetailed.needs?.kind)
        assertEquals(listOf(blockedStepAsk), planDetailed.view?.asks)
        assertEquals(blockedStepAsk, planDetailed.blockedViewAsk())
        assertEquals("Use fallback path", planDetailed.blockedDecisionChoice())
        assertEquals("open", planDetailed.blockedViewAsk()?.risk)
        assertEquals(planSince, planDetailed.view?.since)
        assertFalse(planWire.needsBoundedDetail(planDetailed, detailed = true))

        // A question lead keeps the secondary blocked step decision ask too.
        val questionWire = narrowWire("question", questionSince)
        assertTrue(questionWire.needsBoundedDetail(planDetailed, detailed = true))
        val questionNarrow = questionWire.mergeInto(planDetailed, "assistant")
        assertEquals(CoreTaskNeedsKind.Question, questionNarrow.needs?.kind)
        assertEquals(listOf(blockedStepAsk), questionNarrow.view?.asks)
        assertEquals("Use fallback path", questionNarrow.blockedDecisionChoice())
        val questionDetailed = requireNotNull(
            mergeCoreTaskDetail(questionNarrow, detailRaw("question", questionSince), "assistant"),
        )
        assertEquals(listOf(blockedStepAsk), questionDetailed.view?.asks)
        assertEquals(blockedStepAsk, questionDetailed.blockedViewAsk())
        assertEquals("Use fallback path", questionDetailed.blockedDecisionChoice())
        assertEquals(questionSince, questionDetailed.view?.since)
        assertFalse(questionWire.needsBoundedDetail(questionDetailed, detailed = true))

        // A newer same-kind decision lead still preserves the older secondary step ask: withSteps can place a newer
        // parent or leading step ahead of an older still-open step ask, so needs.since alone never proves it gone.
        val nextDecisionWire = narrowWire("decision", nextDecisionRound)
        assertTrue(nextDecisionWire.needsBoundedDetail(questionDetailed, detailed = true))
        val nextDecisionNarrow = nextDecisionWire.mergeInto(questionDetailed, "assistant")
        assertEquals(CoreTaskNeedsKind.Decision, nextDecisionNarrow.needs?.kind)
        assertEquals(nextDecisionRound, nextDecisionNarrow.needs?.since)
        assertEquals(listOf(blockedStepAsk), nextDecisionNarrow.view?.asks)
        assertEquals(blockedStepAsk, nextDecisionNarrow.blockedViewAsk())
        assertEquals("Use fallback path", nextDecisionNarrow.blockedDecisionChoice())
        assertTrue(nextDecisionWire.needsBoundedDetail(nextDecisionNarrow, detailed = true))
        val nextDecisionDetailed = requireNotNull(
            mergeCoreTaskDetail(nextDecisionNarrow, detailRaw("decision", nextDecisionRound), "assistant"),
        )
        assertEquals(listOf(blockedStepAsk), nextDecisionDetailed.view?.asks)
        assertEquals(blockedStepAsk, nextDecisionDetailed.blockedViewAsk())
        assertEquals("Use fallback path", nextDecisionDetailed.blockedDecisionChoice())
        assertEquals(nextDecisionRound, nextDecisionDetailed.view?.since)
        assertFalse(nextDecisionWire.needsBoundedDetail(nextDecisionDetailed, detailed = true))

        // Withdrawing the needs also clears the secondary step ask.
        val withdrawn = CoreTaskRowWire(
            id = "todo_blocked_step",
            title = "Plan the Kyoto stay",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            askPending = false,
            origin = "conv_main",
        ).mergeInto(nextDecisionDetailed, "assistant")
        assertNull(withdrawn.needs)
        assertNull(withdrawn.view?.asks)
    }

    @Test fun secondaryRunAndStepAsksSurviveLeadingNeedShiftWhileStaleRunAskDrops() {
        val updatedAt = "2026-12-29T04:00:00Z"
        val t1 = "2026-12-29T05:00:00Z"
        val t2 = "2026-12-29T06:00:00Z"
        val t3 = "2026-12-29T07:00:00Z"
        val stalePlanRun = OwnerAsk(id = "run:m1/s1@$t1", kind = "plan", home = "run", text = "Approve old plan?")
        val newerPlanRun = OwnerAsk(id = "run:m1/s2@$t3", kind = "plan", home = "run", text = "Approve newer plan?")
        val newerQuestionRun = OwnerAsk(id = "run:m1/s3@$t3", kind = "question", home = "run", text = "Which option?")
        val stepDecision = OwnerAsk(
            id = "step:s1/todo:decision@$t1",
            kind = "decision",
            home = "todo",
            round = t1,
            risk = "open",
        )
        val staleStepPlan = OwnerAsk(id = "step:s2/run:m1/s4@$t1", kind = "plan", home = "run")
        val newerStepPlan = OwnerAsk(id = "step:s3/run:m1/s5@$t3", kind = "plan", home = "run")
        val staleStepQuestion = OwnerAsk(id = "step:s4/run:m1/s6@$t1", kind = "question", home = "run")
        fun row(needsKind: CoreTaskNeedsKind, since: String, asks: List<OwnerAsk>) = Todo(
            id = "run_task",
            title = "Approve plan",
            origin = "dir-run",
            directionId = "dir-run",
            effectiveDirectionId = "dir-run",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            needs = CoreTaskNeeds(needsKind, since),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.AgentAsks,
                since = since,
                asks = asks,
            ),
        )
        fun wire(kind: String, since: String) = CoreTaskRowWire(
            id = "run_task",
            title = "Approve plan",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            needs = CoreTaskNeedsWire(kind = kind, since = since),
            origin = "dir-run",
        )
        fun detail(kind: String, since: String) = raw(
            """
            {
              "id": "run_task", "title": "Approve plan", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": {"kind": "$kind", "since": "$since"},
              "origin": "dir-run", "agents": []
            }
            """.trimIndent(),
        )

        // plan(T1) -> plan(T2): the stale T1 parent run plan ask drops (parent run asks sort oldest first), while the
        // newer concurrent run ask and every secondary step ask (including the older step plan ask) stay open.
        val planRow = row(
            CoreTaskNeedsKind.Plan,
            t1,
            listOf(stalePlanRun, newerPlanRun, stepDecision, staleStepPlan, newerStepPlan),
        )
        val planT2Wire = wire("plan", t2)
        assertTrue(planT2Wire.needsBoundedDetail(planRow, detailed = true))
        val planT2 = planT2Wire.mergeInto(planRow, "assistant")
        assertEquals(CoreTaskNeedsKind.Plan, planT2.needs?.kind)
        assertEquals(t2, planT2.needs?.since)
        assertEquals(listOf(newerPlanRun, stepDecision, staleStepPlan, newerStepPlan), planT2.view?.asks)
        val planT2Detailed = requireNotNull(mergeCoreTaskDetail(planT2, detail("plan", t2), "assistant"))
        assertEquals(listOf(newerPlanRun, stepDecision, staleStepPlan, newerStepPlan), planT2Detailed.view?.asks)
        assertEquals(t2, planT2Detailed.view?.since)
        assertFalse(planT2Wire.needsBoundedDetail(planT2Detailed, detailed = true))
        // The detail fold applies the same targeted eviction directly to the stale cached asks.
        val planT2Direct = requireNotNull(mergeCoreTaskDetail(planRow, detail("plan", t2), "assistant"))
        assertEquals(listOf(newerPlanRun, stepDecision, staleStepPlan, newerStepPlan), planT2Direct.view?.asks)

        // plan(T1) -> question(T2): the stale plan run ask drops; the newer question run ask and the secondary step
        // decision and step question asks survive.
        val questionRow = row(
            CoreTaskNeedsKind.Plan,
            t1,
            listOf(stalePlanRun, newerQuestionRun, stepDecision, staleStepQuestion),
        )
        val questionWire = wire("question", t2)
        val questionNarrow = questionWire.mergeInto(questionRow, "assistant")
        assertEquals(CoreTaskNeedsKind.Question, questionNarrow.needs?.kind)
        assertEquals(listOf(newerQuestionRun, stepDecision, staleStepQuestion), questionNarrow.view?.asks)
        val questionDetailed = requireNotNull(mergeCoreTaskDetail(questionRow, detail("question", t2), "assistant"))
        assertEquals(listOf(newerQuestionRun, stepDecision, staleStepQuestion), questionDetailed.view?.asks)
        assertEquals(t2, questionDetailed.view?.since)
        assertFalse(questionWire.needsBoundedDetail(questionDetailed, detailed = true))

        // A decision lead evicts cached parent run asks while a same-round step decision ask stays.
        val decisionRow = row(
            CoreTaskNeedsKind.Question,
            t2,
            listOf(newerQuestionRun, stepDecision),
        )
        val decisionNarrow = wire("decision", t1).mergeInto(decisionRow, "assistant")
        assertEquals(listOf(stepDecision), decisionNarrow.view?.asks)
    }

    @Test fun unrefreshedRunAskRoundRetriesDetailUntilDetailSucceeds() {
        val updatedAt = "2026-12-29T04:00:00Z"
        val t1 = "2026-12-29T05:00:00Z"
        val t2 = "2026-12-29T06:00:00Z"
        val runAskT1 = OwnerAsk(id = "run:m1/s1@$t1", kind = "plan", home = "run", text = "Approve?")
        val runAskT2 = OwnerAsk(id = "run:m1/s1@$t2", kind = "plan", home = "run", text = "Approve?")
        val previous = Todo(
            id = "run_retry",
            title = "Approve plan",
            origin = "dir-run",
            directionId = "dir-run",
            effectiveDirectionId = "dir-run",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Plan, t1),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.AgentAsks,
                since = t1,
                asks = listOf(runAskT1),
            ),
        )
        val wireT2 = CoreTaskRowWire(
            id = "run_retry",
            title = "Approve plan",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            needs = CoreTaskNeedsWire(kind = "plan", since = t2),
            origin = "dir-run",
        )
        val detailT2 = raw(
            """
            {
              "id": "run_retry", "title": "Approve plan", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": {"kind": "plan", "since": "$t2"},
              "origin": "dir-run", "agents": []
            }
            """.trimIndent(),
        )

        // The summary moved to T2 while updated_at stayed frozen: the detail must be read again.
        assertTrue(wireT2.needsBoundedDetail(previous, detailed = true))
        // A failed or skipped detail read only merges the narrow row; T2 is copied into needs, not into the view.
        val detailFailed = wireT2.mergeInto(previous, "assistant")
        assertEquals(CoreTaskNeedsKind.Plan, detailFailed.needs?.kind)
        assertEquals(t2, detailFailed.needs?.since)
        assertEquals(t1, detailFailed.view?.since)
        assertNull(detailFailed.view?.asks)
        assertTrue(wireT2.needsBoundedDetail(detailFailed, detailed = true))
        val detailStillFailed = wireT2.mergeInto(detailFailed, "assistant")
        assertTrue(wireT2.needsBoundedDetail(detailStillFailed, detailed = true))

        // Once the detail read succeeds, the reconciled view timestamp advances and the next poll dedupes.
        val detailed = requireNotNull(mergeCoreTaskDetail(detailStillFailed, detailT2, "assistant"))
        assertEquals(CoreTaskNeedsKind.Plan, detailed.needs?.kind)
        assertEquals(t2, detailed.needs?.since)
        assertEquals(t2, detailed.view?.since)
        assertFalse(wireT2.needsBoundedDetail(detailed, detailed = true))

        // A refreshed T2 run ask in the cached view survives the detail fold and still dedupes.
        val withRefreshedAsk = detailStillFailed.copy(view = detailStillFailed.view?.copy(asks = listOf(runAskT2)))
        val refreshed = requireNotNull(mergeCoreTaskDetail(withRefreshedAsk, detailT2, "assistant"))
        assertEquals(listOf(runAskT2), refreshed.view?.asks)
        assertEquals(t2, refreshed.view?.since)
        assertFalse(wireT2.needsBoundedDetail(refreshed, detailed = true))

        // Withdrawing the needs before the detail succeeds clears the stale state and stops retrying.
        val withdrawnWire = CoreTaskRowWire(
            id = "run_retry",
            title = "Approve plan",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            origin = "dir-run",
        )
        assertTrue(withdrawnWire.needsBoundedDetail(detailStillFailed, detailed = true))
        val withdrawn = withdrawnWire.mergeInto(detailStillFailed, "assistant")
        assertNull(withdrawn.needs)
        assertNull(withdrawn.view?.asks)
        assertFalse(withdrawnWire.needsBoundedDetail(withdrawn, detailed = true))
    }

    @Test fun unrefreshedStepAskRoundRetriesDetailUntilDetailSucceeds() {
        val updatedAt = "2026-12-29T04:00:00Z"
        val t1 = "2026-12-29T05:00:00Z"
        val t2 = "2026-12-29T06:00:00Z"
        val stepAskT1 = OwnerAsk(id = "step:s1/run:m1/s1@$t1", kind = "question", home = "run", text = "Which guide?")
        val stepAskT2 = OwnerAsk(id = "step:s1/run:m1/s1@$t2", kind = "question", home = "run", text = "Which guide?")
        val previous = Todo(
            id = "step_retry",
            title = "Pick guide",
            origin = "dir-run",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Question, t1),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.AgentAsks,
                since = t1,
                asks = listOf(stepAskT1),
            ),
        )
        val wireT2 = CoreTaskRowWire(
            id = "step_retry",
            title = "Pick guide",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            needs = CoreTaskNeedsWire(kind = "question", since = t2),
            origin = "dir-run",
        )
        val detailT2 = raw(
            """
            {
              "id": "step_retry", "title": "Pick guide", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": {"kind": "question", "since": "$t2"},
              "origin": "dir-run", "agents": []
            }
            """.trimIndent(),
        )

        assertTrue(wireT2.needsBoundedDetail(previous, detailed = true))
        val detailFailed = wireT2.mergeInto(previous, "assistant")
        assertEquals(t2, detailFailed.needs?.since)
        assertEquals(t1, detailFailed.view?.since)
        assertEquals(listOf(stepAskT1), detailFailed.view?.asks)
        assertTrue(wireT2.needsBoundedDetail(detailFailed, detailed = true))
        val detailed = requireNotNull(mergeCoreTaskDetail(detailFailed, detailT2, "assistant"))
        assertEquals(listOf(stepAskT1), detailed.view?.asks)
        assertEquals(t2, detailed.view?.since)
        assertFalse(wireT2.needsBoundedDetail(detailed, detailed = true))
        val withRefreshedAsk = detailFailed.copy(view = detailFailed.view?.copy(asks = listOf(stepAskT2)))
        val refreshed = requireNotNull(mergeCoreTaskDetail(withRefreshedAsk, detailT2, "assistant"))
        assertEquals(listOf(stepAskT2), refreshed.view?.asks)
        assertFalse(wireT2.needsBoundedDetail(refreshed, detailed = true))
    }

    @Test fun retryAskSurvivesFalseOrOmittedAskPendingAndCoreDetailUntilFailedStartClears() {
        val updatedAt = "2026-12-29T04:00:00Z"
        val failedAt = "2026-12-29T08:00:00Z"
        val retryAsk = OwnerAsk(id = "todo:retry@$failedAt", kind = "retry", home = "todo", risk = "safe")
        fun retryRow() = Todo(
            id = "t_retry",
            title = "Deploy release",
            origin = "main",
            directionId = "main",
            effectiveDirectionId = "main",
            doneAt = failedAt,
            updatedAt = updatedAt,
            startError = "Codex paused on Hooks need review",
            failedStartSuperseded = false,
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Retry, failedAt),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.FailedStart,
                line = TodoLine(key = TodoLineKey.FailedStart.raw),
                since = failedAt,
                asks = listOf(retryAsk),
            ),
        )
        val retryWire = CoreTaskRowWire(
            id = "t_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            needs = CoreTaskNeedsWire(kind = "retry", since = failedAt),
            origin = "main",
        )
        val detailRaw = raw(
            """
            {
              "id": "t_retry", "title": "Deploy release", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": {"kind": "retry", "since": "$failedAt"},
              "origin": "main", "agents": []
            }
            """.trimIndent(),
        )

        // The server omits ask_pending for a failed-start retry ask; repeated narrow polls keep its id and risk.
        assertFalse(retryWire.needsBoundedDetail(retryRow(), detailed = true))
        val omitted = retryWire.mergeInto(retryRow(), "assistant")
        assertEquals(CoreTaskNeedsKind.Retry, omitted.needs?.kind)
        assertEquals(false, omitted.askPending)
        assertEquals(listOf(retryAsk), omitted.view?.asks)
        assertEquals("todo:retry@$failedAt", omitted.view?.asks?.single()?.id)
        assertNull(omitted.view?.asks?.single()?.round)
        assertEquals("safe", omitted.view?.asks?.single()?.risk)
        assertFalse(retryWire.needsBoundedDetail(omitted, detailed = true))
        val repeated = retryWire.mergeInto(omitted, "assistant")
        assertEquals(listOf(retryAsk), repeated.view?.asks)
        assertEquals("safe", repeated.view?.asks?.single()?.risk)
        assertFalse(retryWire.needsBoundedDetail(repeated, detailed = true))

        // An explicit ask_pending=false or an authoritative omission still keeps the retry ask while needs=retry.
        val explicitFalse = retryWire.copy(askPending = false).mergeInto(retryRow(), "assistant")
        assertEquals(CoreTaskNeedsKind.Retry, explicitFalse.needs?.kind)
        assertEquals(listOf(retryAsk), explicitFalse.view?.asks)
        val omittedAfterFalse = retryWire.mergeInto(explicitFalse, "assistant")
        assertEquals(listOf(retryAsk), omittedAfterFalse.view?.asks)
        assertEquals("safe", omittedAfterFalse.view?.asks?.single()?.risk)
        assertFalse(retryWire.needsBoundedDetail(omittedAfterFalse, detailed = true))

        // A Core detail fold without the legacy view keeps the retry ask while needs=retry remains.
        val detailed = requireNotNull(mergeCoreTaskDetail(omitted, detailRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Retry, detailed.needs?.kind)
        assertEquals(listOf(retryAsk), detailed.view?.asks)
        assertEquals("todo:retry@$failedAt", detailed.view?.asks?.single()?.id)
        assertEquals("safe", detailed.view?.asks?.single()?.risk)
        assertFalse(retryWire.needsBoundedDetail(detailed, detailed = true))

        // Real withdrawals and exits clear the retry ask.
        val withdrawnNeeds = CoreTaskRowWire(
            id = "t_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            askPending = false,
            origin = "main",
        ).mergeInto(detailed, "assistant")
        assertNull(withdrawnNeeds.needs)
        assertNull(withdrawnNeeds.view?.asks)

        val verifyNeeds = CoreTaskRowWire(
            id = "t_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            askPending = true,
            needs = CoreTaskNeedsWire(kind = "verify", since = updatedAt),
            origin = "main",
        ).mergeInto(detailed, "assistant")
        assertEquals(CoreTaskNeedsKind.Verify, verifyNeeds.needs?.kind)
        assertNull(verifyNeeds.view?.asks)

        val working = CoreTaskRowWire(
            id = "t_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.Working,
            updatedAt = updatedAt,
            origin = "main",
        ).mergeInto(detailed, "assistant")
        assertNull(working.needs)
        assertNull(working.view?.asks)

        val closed = CoreTaskRowWire(
            id = "t_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.Done,
            doneAt = failedAt,
            updatedAt = updatedAt,
            origin = "main",
        ).mergeInto(detailed, "assistant")
        assertNull(closed.view?.asks)

        val superseded = CoreTaskRowWire(
            id = "t_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.Done,
            doneAt = failedAt,
            updatedAt = updatedAt,
            failedStartSuperseded = true,
            origin = "main",
        ).mergeInto(detailed, "assistant")
        assertNull(superseded.view?.asks)
    }

    @Test fun mixedParentDecisionAndOlderBlockedStepDecisionSurviveNarrowPollAndDetail() {
        val updatedAt = "2026-12-29T04:00:00Z"
        val stepRound = "2026-12-29T07:00:00Z"
        val parentRound = "2026-12-29T08:00:00Z"
        val parentAsk = OwnerAsk(
            id = "todo:decision@$parentRound",
            kind = "decision",
            home = "todo",
            round = parentRound,
            risk = "open",
        )
        val blockedStepAsk = OwnerAsk(
            id = "step:s2/todo:decision@$stepRound",
            kind = "decision",
            home = "todo",
            round = stepRound,
            delivery = "blocked",
            chosen = "Use fallback path",
            risk = "open",
        )
        fun row() = Todo(
            id = "todo_mixed_decision",
            title = "Plan the Kyoto stay",
            origin = "conv_main",
            directionId = "conv_main",
            effectiveDirectionId = "conv_main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = true,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, parentRound),
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Choose",
                askedAt = parentRound,
                question = "Continue?",
            ),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = parentRound,
                asks = listOf(parentAsk, blockedStepAsk),
            ),
        )
        val wire = CoreTaskRowWire(
            id = "todo_mixed_decision",
            title = "Plan the Kyoto stay",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            askPending = true,
            needs = CoreTaskNeedsWire(kind = "decision", since = parentRound),
            origin = "conv_main",
        )
        val detailRaw = raw(
            """
            {
              "id": "todo_mixed_decision", "title": "Plan the Kyoto stay", "phase": "needs_you",
              "updated_at": "$updatedAt", "ask_pending": true,
              "needs": {"kind": "decision", "since": "$parentRound"},
              "ask": {"outcome": "decide", "verdict": "Choose", "asked_at": "$parentRound", "question": "Continue?"},
              "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )

        // The newer parent decision leads while the older blocked step decision is still open as a secondary ask.
        val narrow = wire.mergeInto(row(), "assistant")
        assertEquals(CoreTaskNeedsKind.Decision, narrow.needs?.kind)
        assertEquals(parentRound, narrow.needs?.since)
        assertEquals(listOf(parentAsk, blockedStepAsk), narrow.view?.asks)
        assertEquals(blockedStepAsk, narrow.blockedViewAsk())
        assertEquals("Use fallback path", narrow.blockedDecisionChoice())
        assertEquals("open", narrow.blockedViewAsk()?.risk)
        assertFalse(wire.needsBoundedDetail(narrow, detailed = true))
        val repeated = wire.mergeInto(narrow, "assistant")
        assertEquals(listOf(parentAsk, blockedStepAsk), repeated.view?.asks)
        assertEquals(blockedStepAsk, repeated.blockedViewAsk())
        assertEquals("Use fallback path", repeated.blockedDecisionChoice())

        val detailed = requireNotNull(mergeCoreTaskDetail(repeated, detailRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Decision, detailed.needs?.kind)
        assertEquals(listOf(parentAsk, blockedStepAsk), detailed.view?.asks)
        assertEquals(blockedStepAsk, detailed.blockedViewAsk())
        assertEquals("Use fallback path", detailed.blockedDecisionChoice())
        assertEquals("open", detailed.blockedViewAsk()?.risk)
        assertEquals(parentRound, detailed.view?.since)
        assertFalse(wire.needsBoundedDetail(detailed, detailed = true))
    }

    @Test fun mixedParentRetryAndOlderStepRetrySurviveNarrowPollAndDetail() {
        val updatedAt = "2026-12-29T04:00:00Z"
        val stepFailedAt = "2026-12-29T07:00:00Z"
        val parentFailedAt = "2026-12-29T08:00:00Z"
        val parentRetryAsk = OwnerAsk(id = "todo:retry@$parentFailedAt", kind = "retry", home = "todo", risk = "safe")
        val stepRetryAsk = OwnerAsk(
            id = "step:s1/todo:retry@$stepFailedAt",
            kind = "retry",
            home = "todo",
            risk = "open",
        )
        fun row() = Todo(
            id = "todo_mixed_retry",
            title = "Deploy release",
            origin = "main",
            directionId = "main",
            effectiveDirectionId = "main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Retry, parentFailedAt),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.FailedStart,
                line = TodoLine(key = TodoLineKey.FailedStart.raw),
                since = parentFailedAt,
                asks = listOf(parentRetryAsk, stepRetryAsk),
            ),
        )
        val omittedWire = CoreTaskRowWire(
            id = "todo_mixed_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            needs = CoreTaskNeedsWire(kind = "retry", since = parentFailedAt),
            origin = "main",
        )
        val explicitFalseWire = omittedWire.copy(askPending = false)
        val detailRaw = raw(
            """
            {
              "id": "todo_mixed_retry", "title": "Deploy release", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": {"kind": "retry", "since": "$parentFailedAt"},
              "origin": "main", "agents": []
            }
            """.trimIndent(),
        )

        // The newer parent retry leads while the older step retry is still open as a secondary ask.
        val omitted = omittedWire.mergeInto(row(), "assistant")
        assertEquals(CoreTaskNeedsKind.Retry, omitted.needs?.kind)
        assertEquals(false, omitted.askPending)
        assertEquals(listOf(parentRetryAsk, stepRetryAsk), omitted.view?.asks)
        assertEquals("open", omitted.view?.asks?.last()?.risk)
        assertFalse(omittedWire.needsBoundedDetail(omitted, detailed = true))
        val omittedRepeated = omittedWire.mergeInto(omitted, "assistant")
        assertEquals(listOf(parentRetryAsk, stepRetryAsk), omittedRepeated.view?.asks)
        assertEquals("open", omittedRepeated.view?.asks?.last()?.risk)

        val explicitFalse = explicitFalseWire.mergeInto(row(), "assistant")
        assertEquals(CoreTaskNeedsKind.Retry, explicitFalse.needs?.kind)
        assertEquals(listOf(parentRetryAsk, stepRetryAsk), explicitFalse.view?.asks)
        assertEquals("open", explicitFalse.view?.asks?.last()?.risk)
        assertFalse(explicitFalseWire.needsBoundedDetail(explicitFalse, detailed = true))

        val detailed = requireNotNull(mergeCoreTaskDetail(omittedRepeated, detailRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Retry, detailed.needs?.kind)
        assertEquals(listOf(parentRetryAsk, stepRetryAsk), detailed.view?.asks)
        assertEquals("step:s1/todo:retry@$stepFailedAt", detailed.view?.asks?.last()?.id)
        assertEquals("open", detailed.view?.asks?.last()?.risk)
        assertFalse(omittedWire.needsBoundedDetail(detailed, detailed = true))
        val detailedFromExplicitFalse = requireNotNull(mergeCoreTaskDetail(explicitFalse, detailRaw, "assistant"))
        assertEquals(listOf(parentRetryAsk, stepRetryAsk), detailedFromExplicitFalse.view?.asks)

        // Leaving Needs you clears both retry asks.
        val working = CoreTaskRowWire(
            id = "todo_mixed_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.Working,
            updatedAt = updatedAt,
            origin = "main",
        ).mergeInto(detailed, "assistant")
        assertNull(working.needs)
        assertNull(working.view?.asks)

        // Withdrawing the needs clears both retry asks.
        val withdrawn = CoreTaskRowWire(
            id = "todo_mixed_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            askPending = false,
            origin = "main",
        ).mergeInto(detailed, "assistant")
        assertNull(withdrawn.needs)
        assertNull(withdrawn.view?.asks)

        // Closing, cancelling or superseding clears both retry asks.
        val closed = CoreTaskRowWire(
            id = "todo_mixed_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.Done,
            doneAt = parentFailedAt,
            updatedAt = updatedAt,
            origin = "main",
        ).mergeInto(detailed, "assistant")
        assertNull(closed.view?.asks)
        val cancelled = CoreTaskRowWire(
            id = "todo_mixed_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.Cancelled,
            cancelledAt = parentFailedAt,
            updatedAt = updatedAt,
            origin = "main",
        ).mergeInto(detailed, "assistant")
        assertNull(cancelled.view?.asks)
        val superseded = CoreTaskRowWire(
            id = "todo_mixed_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.Done,
            doneAt = parentFailedAt,
            updatedAt = updatedAt,
            failedStartSuperseded = true,
            origin = "main",
        ).mergeInto(detailed, "assistant")
        assertNull(superseded.view?.asks)
    }

    @Test fun twoOpenSameKindStepDecisionsSurviveNarrowPollAndDetail() {
        val updatedAt = "2026-12-29T04:00:00Z"
        val olderStepRound = "2026-12-29T07:00:00Z"
        val leadingStepRound = "2026-12-29T08:00:00Z"
        val leadingStepAsk = OwnerAsk(
            id = "step:s1/todo:decision@$leadingStepRound",
            kind = "decision",
            home = "todo",
            round = leadingStepRound,
            risk = "open",
        )
        val blockedOlderStepAsk = OwnerAsk(
            id = "step:s2/todo:decision@$olderStepRound",
            kind = "decision",
            home = "todo",
            round = olderStepRound,
            delivery = "blocked",
            chosen = "Use fallback path",
            risk = "open",
        )
        fun row() = Todo(
            id = "todo_two_steps",
            title = "Plan the Kyoto stay",
            origin = "conv_main",
            directionId = "conv_main",
            effectiveDirectionId = "conv_main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, leadingStepRound),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = leadingStepRound,
                asks = listOf(leadingStepAsk, blockedOlderStepAsk),
            ),
        )
        val wire = CoreTaskRowWire(
            id = "todo_two_steps",
            title = "Plan the Kyoto stay",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            needs = CoreTaskNeedsWire(kind = "decision", since = leadingStepRound),
            origin = "conv_main",
        )
        val detailRaw = raw(
            """
            {
              "id": "todo_two_steps", "title": "Plan the Kyoto stay", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": {"kind": "decision", "since": "$leadingStepRound"},
              "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )

        // Two open steps of the same kind coexist: the leading step is listed first and the older blocked step after.
        val narrow = wire.mergeInto(row(), "assistant")
        assertEquals(CoreTaskNeedsKind.Decision, narrow.needs?.kind)
        assertEquals(leadingStepRound, narrow.needs?.since)
        assertEquals(listOf(leadingStepAsk, blockedOlderStepAsk), narrow.view?.asks)
        assertEquals(blockedOlderStepAsk, narrow.blockedViewAsk())
        assertEquals("Use fallback path", narrow.blockedDecisionChoice())
        assertFalse(wire.needsBoundedDetail(narrow, detailed = true))
        val repeated = wire.mergeInto(narrow, "assistant")
        assertEquals(listOf(leadingStepAsk, blockedOlderStepAsk), repeated.view?.asks)

        val detailed = requireNotNull(mergeCoreTaskDetail(repeated, detailRaw, "assistant"))
        assertEquals(listOf(leadingStepAsk, blockedOlderStepAsk), detailed.view?.asks)
        assertEquals(blockedOlderStepAsk, detailed.blockedViewAsk())
        assertEquals("Use fallback path", detailed.blockedDecisionChoice())
        assertFalse(wire.needsBoundedDetail(detailed, detailed = true))
    }

    @Test fun idOnlyRetryAsksSurviveWhileNeedsRetryRemains() {
        val updatedAt = "2026-12-29T04:00:00Z"
        val stepFailedAt = "2026-12-29T07:00:00Z"
        val parentFailedAt = "2026-12-29T08:00:00Z"
        val parentRetryAsk = OwnerAsk(id = "todo:retry@$parentFailedAt", kind = "", home = "todo", risk = "safe")
        val stepRetryAsk = OwnerAsk(id = "step:s1/todo:retry@$stepFailedAt", kind = "", home = "todo", risk = "open")
        fun row() = Todo(
            id = "todo_id_only_retry",
            title = "Deploy release",
            origin = "main",
            directionId = "main",
            effectiveDirectionId = "main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Retry, parentFailedAt),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.FailedStart,
                line = TodoLine(key = TodoLineKey.FailedStart.raw),
                since = parentFailedAt,
                asks = listOf(parentRetryAsk, stepRetryAsk),
            ),
        )
        val omittedWire = CoreTaskRowWire(
            id = "todo_id_only_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            needs = CoreTaskNeedsWire(kind = "retry", since = parentFailedAt),
            origin = "main",
        )
        val explicitFalseWire = omittedWire.copy(askPending = false)
        val detailRaw = raw(
            """
            {
              "id": "todo_id_only_retry", "title": "Deploy release", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": {"kind": "retry", "since": "$parentFailedAt"},
              "origin": "main", "agents": []
            }
            """.trimIndent(),
        )

        // Retry asks whose kind is absent are still recognized by their id, both at the parent and on a step.
        val omitted = omittedWire.mergeInto(row(), "assistant")
        assertEquals(listOf(parentRetryAsk, stepRetryAsk), omitted.view?.asks)
        assertEquals("todo:retry@$parentFailedAt", omitted.view?.asks?.first()?.id)
        assertEquals("safe", omitted.view?.asks?.first()?.risk)
        assertEquals("open", omitted.view?.asks?.last()?.risk)
        assertFalse(omittedWire.needsBoundedDetail(omitted, detailed = true))
        val repeated = omittedWire.mergeInto(omitted, "assistant")
        assertEquals(listOf(parentRetryAsk, stepRetryAsk), repeated.view?.asks)

        val explicitFalse = explicitFalseWire.mergeInto(row(), "assistant")
        assertEquals(listOf(parentRetryAsk, stepRetryAsk), explicitFalse.view?.asks)
        assertEquals("open", explicitFalse.view?.asks?.last()?.risk)
        assertFalse(explicitFalseWire.needsBoundedDetail(explicitFalse, detailed = true))

        val detailed = requireNotNull(mergeCoreTaskDetail(repeated, detailRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Retry, detailed.needs?.kind)
        assertEquals(listOf(parentRetryAsk, stepRetryAsk), detailed.view?.asks)
        assertEquals("open", detailed.view?.asks?.last()?.risk)
        assertFalse(omittedWire.needsBoundedDetail(detailed, detailed = true))

        // A non-retry lead keeps the still-open step retry ask while clearing the parent failed-start retry ask.
        val verifyWire = CoreTaskRowWire(
            id = "todo_id_only_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            needs = CoreTaskNeedsWire(kind = "verify", since = updatedAt),
            origin = "main",
        )
        val verifyNarrow = verifyWire.mergeInto(detailed, "assistant")
        assertEquals(CoreTaskNeedsKind.Verify, verifyNarrow.needs?.kind)
        assertEquals(listOf(stepRetryAsk), verifyNarrow.view?.asks)
        val verifyDetail = raw(
            """
            {
              "id": "todo_id_only_retry", "title": "Deploy release", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": {"kind": "verify", "since": "$updatedAt"},
              "origin": "main", "agents": []
            }
            """.trimIndent(),
        )
        val verifyDetailed = requireNotNull(mergeCoreTaskDetail(detailed, verifyDetail, "assistant"))
        assertEquals(listOf(stepRetryAsk), verifyDetailed.view?.asks)
        assertFalse(verifyWire.needsBoundedDetail(verifyDetailed, detailed = true))

        // Leaving Needs you clears the remaining step retry ask.
        val working = CoreTaskRowWire(
            id = "todo_id_only_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.Working,
            updatedAt = updatedAt,
            origin = "main",
        ).mergeInto(detailed, "assistant")
        assertNull(working.needs)
        assertNull(working.view?.asks)
    }

    @Test fun olderHubDetailOmittingAskClearsStaleNeedsAndStaysDeduped() {
        val askedAt = "2026-12-29T05:08:00Z"
        val riskAsk = OwnerAsk(
            id = "todo:decision@$askedAt",
            kind = "decision",
            home = "todo",
            round = askedAt,
            risk = "open",
        )
        val olderRow = Todo(
            id = "old_hub",
            title = "Older hub task",
            origin = "dir-old",
            directionId = "dir-old",
            effectiveDirectionId = "dir-old",
            createdAt = askedAt,
            updatedAt = askedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = null,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, askedAt),
            ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = askedAt, question = "Proceed?"),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = askedAt,
                asks = listOf(riskAsk),
            ),
        )
        val activeAskOnlyRaw = raw(
            """
            {
              "id": "old_hub", "title": "Older hub task", "phase": "needs_you", "updated_at": "$askedAt",
              "ask": {"outcome": "decide", "verdict": "Choose", "asked_at": "$askedAt", "question": "Proceed?"},
              "origin": "dir-old", "agents": []
            }
            """.trimIndent(),
        )
        val active = requireNotNull(mergeCoreTaskDetail(olderRow, activeAskOnlyRaw, "assistant"))
        assertNull(active.askPending)
        assertEquals("decide", active.ask?.outcome)
        assertEquals(CoreTaskNeedsKind.Decision, active.needs?.kind)
        assertEquals(listOf(riskAsk), active.view?.asks)
        assertTrue(requiresDecisionDetailReview(active))

        val endedRaw = raw(
            """
            {
              "id": "old_hub", "title": "Older hub task", "phase": "needs_you", "updated_at": "$askedAt",
              "origin": "dir-old", "agents": []
            }
            """.trimIndent(),
        )
        val ended = requireNotNull(mergeCoreTaskDetail(olderRow, endedRaw, "assistant"))
        assertNull(ended.ask)
        assertEquals(false, ended.askPending)
        assertNull(ended.needs)
        assertNull(ended.view?.asks)

        val olderWire = CoreTaskRowWire(
            id = "old_hub",
            title = "Older hub task",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = askedAt,
            origin = "dir-old",
        )
        val polled = olderWire.mergeInto(ended, "assistant")
        assertNull(polled.ask)
        assertNull(polled.needs)
        assertNull(polled.view?.asks)
        assertFalse(olderWire.needsBoundedDetail(ended, detailed = true))
        assertFalse(olderWire.needsBoundedDetail(polled, detailed = true))
        assertFalse(olderWire.needsBoundedDetail(active, detailed = true))
    }

    @Test fun legacyPreNeedsStepAskSurvivesAmbiguousOmissionAndClearsOnAuthoritativeWithdrawal() {
        val updatedAt = "2026-12-29T04:00:00Z"
        val stepRound = "2026-12-29T05:00:00Z"
        val stepAsk = OwnerAsk(
            id = "step:s1/todo:decision@$stepRound",
            kind = "decision",
            home = "todo",
            round = stepRound,
            risk = "open",
        )
        fun legacyRow() = Todo(
            id = "todo_legacy_step",
            title = "Plan the Kyoto stay",
            origin = "conv_main",
            directionId = "conv_main",
            effectiveDirectionId = "conv_main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = null,
            needs = null,
            ask = null,
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = stepRound,
                asks = listOf(stepAsk),
            ),
        )
        val narrow = CoreTaskRowWire(
            id = "todo_legacy_step",
            title = "Plan the Kyoto stay",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            origin = "conv_main",
        )
        val detailRaw = raw(
            """
            {
              "id": "todo_legacy_step", "title": "Plan the Kyoto stay", "phase": "needs_you",
              "updated_at": "$updatedAt", "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )

        // An older hub omits needs and ask_pending; the legacy cached step ask must stay open on both folds.
        val merged = narrow.mergeInto(legacyRow(), "assistant")
        assertEquals(listOf(stepAsk), merged.view?.asks)
        assertEquals("open", merged.view?.asks?.single()?.risk)
        assertNull(merged.ask)
        assertNull(merged.askPending)
        assertNull(merged.needs)
        assertFalse(narrow.needsBoundedDetail(merged, detailed = true))
        val repeated = narrow.mergeInto(merged, "assistant")
        assertEquals(listOf(stepAsk), repeated.view?.asks)
        assertEquals(stepRound, repeated.view?.since)

        val detailed = requireNotNull(mergeCoreTaskDetail(merged, detailRaw, "assistant"))
        assertEquals(listOf(stepAsk), detailed.view?.asks)
        assertEquals("open", detailed.view?.asks?.single()?.risk)
        assertNull(detailed.needs)
        assertNull(detailed.askPending)
        assertNull(detailed.ask)
        assertFalse(narrow.needsBoundedDetail(detailed, detailed = true))
        val detailRepeated = requireNotNull(mergeCoreTaskDetail(detailed, detailRaw, "assistant"))
        assertEquals(listOf(stepAsk), detailRepeated.view?.asks)

        // Explicit ask_pending on the summary or detail, an authoritative view, or leaving Needs you withdraws it.
        val explicitFalse = narrow.copy(askPending = false).mergeInto(detailed, "assistant")
        assertNull(explicitFalse.view?.asks)
        assertNull(explicitFalse.needs)
        assertEquals(false, explicitFalse.askPending)

        val detailFalseRaw = raw(
            """
            {
              "id": "todo_legacy_step", "title": "Plan the Kyoto stay", "phase": "needs_you",
              "updated_at": "$updatedAt", "ask_pending": false, "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )
        val detailFalse = requireNotNull(mergeCoreTaskDetail(detailed, detailFalseRaw, "assistant"))
        assertNull(detailFalse.view?.asks)

        val detailNeedsNullRaw = raw(
            """
            {
              "id": "todo_legacy_step", "title": "Plan the Kyoto stay", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": null, "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )
        val detailNeedsNull = requireNotNull(mergeCoreTaskDetail(detailed, detailNeedsNullRaw, "assistant"))
        assertNull(detailNeedsNull.view?.asks)

        val viewRaw = raw(
            """
            {
              "id": "todo_legacy_step", "title": "Plan the Kyoto stay", "phase": "needs_you",
              "updated_at": "$updatedAt", "origin": "conv_main", "agents": [],
              "view": {"phase": "needs_you", "section": "needs_you", "asks": []}
            }
            """.trimIndent(),
        )
        val viewReplaced = requireNotNull(mergeCoreTaskDetail(detailed, viewRaw, "assistant"))
        assertNull(viewReplaced.view?.asks)

        val working = CoreTaskRowWire(
            id = "todo_legacy_step",
            title = "Plan the Kyoto stay",
            phase = CoreTaskPhase.Working,
            updatedAt = updatedAt,
            origin = "conv_main",
        ).mergeInto(detailed, "assistant")
        assertNull(working.view?.asks)
        assertNull(working.needs)
        assertNull(working.ask)
    }

    @Test fun legacyPreNeedsRetryAsksSurviveAmbiguousOmissionAndClearOnAuthoritativeWithdrawal() {
        val updatedAt = "2026-12-29T04:00:00Z"
        val failedAt = "2026-12-29T08:00:00Z"
        val stepFailedAt = "2026-12-29T07:00:00Z"
        val parentRetryAsk = OwnerAsk(id = "todo:retry@$failedAt", kind = "retry", home = "todo", risk = "safe")
        val stepRetryAsk = OwnerAsk(id = "step:s1/todo:retry@$stepFailedAt", kind = "retry", home = "todo", risk = "open")
        fun legacyRow() = Todo(
            id = "todo_legacy_retry",
            title = "Deploy release",
            origin = "main",
            directionId = "main",
            effectiveDirectionId = "main",
            doneAt = failedAt,
            updatedAt = updatedAt,
            startError = "Codex paused on Hooks need review",
            failedStartSuperseded = false,
            phase = CoreTaskPhase.NeedsYou,
            askPending = null,
            needs = null,
            ask = null,
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.FailedStart,
                line = TodoLine(key = TodoLineKey.FailedStart.raw),
                since = failedAt,
                asks = listOf(parentRetryAsk, stepRetryAsk),
            ),
        )
        val narrow = CoreTaskRowWire(
            id = "todo_legacy_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            origin = "main",
        )
        val detailRaw = raw(
            """
            {
              "id": "todo_legacy_retry", "title": "Deploy release", "phase": "needs_you",
              "updated_at": "$updatedAt", "origin": "main", "agents": []
            }
            """.trimIndent(),
        )

        val merged = narrow.mergeInto(legacyRow(), "assistant")
        assertEquals(listOf(parentRetryAsk, stepRetryAsk), merged.view?.asks)
        assertEquals("safe", merged.view?.asks?.first()?.risk)
        assertEquals("open", merged.view?.asks?.last()?.risk)
        assertEquals("Codex paused on Hooks need review", merged.startError)
        assertEquals(false, merged.failedStartSuperseded)
        assertEquals(TodoReason.FailedStart, merged.view?.reason)
        assertEquals(TodoLineKey.FailedStart.raw, merged.view?.line?.key)
        assertNull(merged.needs)
        assertNull(merged.askPending)
        assertFalse(narrow.needsBoundedDetail(merged, detailed = true))
        val repeated = narrow.mergeInto(merged, "assistant")
        assertEquals(listOf(parentRetryAsk, stepRetryAsk), repeated.view?.asks)

        val detailed = requireNotNull(mergeCoreTaskDetail(merged, detailRaw, "assistant"))
        assertEquals(listOf(parentRetryAsk, stepRetryAsk), detailed.view?.asks)
        assertEquals("safe", detailed.view?.asks?.first()?.risk)
        assertEquals("open", detailed.view?.asks?.last()?.risk)
        assertEquals(TodoReason.FailedStart, detailed.view?.reason)
        assertEquals(TodoLineKey.FailedStart.raw, detailed.view?.line?.key)
        assertNull(detailed.needs)
        assertNull(detailed.askPending)
        assertFalse(narrow.needsBoundedDetail(detailed, detailed = true))
        val detailRepeated = requireNotNull(mergeCoreTaskDetail(detailed, detailRaw, "assistant"))
        assertEquals(listOf(parentRetryAsk, stepRetryAsk), detailRepeated.view?.asks)

        // A leading verify need drops the parent retry ask but keeps the still-open step retry ask.
        val verifyDetailRaw = raw(
            """
            {
              "id": "todo_legacy_retry", "title": "Deploy release", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": {"kind": "verify", "since": "$updatedAt"},
              "origin": "main", "agents": []
            }
            """.trimIndent(),
        )
        val verified = requireNotNull(mergeCoreTaskDetail(detailed, verifyDetailRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Verify, verified.needs?.kind)
        assertEquals(listOf(stepRetryAsk), verified.view?.asks)

        // Explicit ask_pending=false withdraws both retry asks and clears the failed-start state.
        val withdrawn = narrow.copy(askPending = false).mergeInto(detailed, "assistant")
        assertNull(withdrawn.view?.asks)
        assertNull(withdrawn.needs)
        assertNull(withdrawn.startError)
        assertEquals(TodoReason.Unknown(""), withdrawn.view?.reason)
        assertNull(withdrawn.view?.line)

        val working = CoreTaskRowWire(
            id = "todo_legacy_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.Working,
            updatedAt = updatedAt,
            origin = "main",
        ).mergeInto(detailed, "assistant")
        assertNull(working.view?.asks)
        assertNull(working.needs)
    }

    @Test fun legacyPreNeedsMixedAsksSurviveAmbiguousOmissionAndObeyAuthoritativeTransitions() {
        val updatedAt = "2026-12-29T04:00:00Z"
        val runSince = "2026-12-29T05:00:00Z"
        val stepRound = "2026-12-29T05:30:00Z"
        val stepFailedAt = "2026-12-29T06:00:00Z"
        val failedAt = "2026-12-29T07:00:00Z"
        val runAsk = OwnerAsk(id = "run:m1/s1@$runSince", kind = "plan", home = "run", text = "Approve plan?")
        val stepDecision = OwnerAsk(
            id = "step:s1/todo:decision@$stepRound",
            kind = "decision",
            home = "todo",
            round = stepRound,
            risk = "open",
        )
        val blockedStep = OwnerAsk(
            id = "step:s2/todo:decision@$stepRound",
            kind = "decision",
            home = "todo",
            round = stepRound,
            delivery = "blocked",
            chosen = "Use fallback path",
            risk = "open",
        )
        val parentRetryAsk = OwnerAsk(id = "todo:retry@$failedAt", kind = "retry", home = "todo", risk = "safe")
        val stepRetryAsk = OwnerAsk(id = "step:s3/todo:retry@$stepFailedAt", kind = "retry", home = "todo", risk = "open")
        val allAsks = listOf(runAsk, stepDecision, blockedStep, parentRetryAsk, stepRetryAsk)
        fun legacyRow() = Todo(
            id = "todo_legacy_mixed",
            title = "Plan the Kyoto stay",
            origin = "conv_main",
            directionId = "conv_main",
            effectiveDirectionId = "conv_main",
            updatedAt = updatedAt,
            itemType = "task",
            askPending = null,
            needs = null,
            ask = null,
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.AgentAsks,
                since = runSince,
                asks = allAsks,
            ),
        )
        val narrow = CoreTaskRowWire(
            id = "todo_legacy_mixed",
            title = "Plan the Kyoto stay",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            origin = "conv_main",
        )
        val detailRaw = raw(
            """
            {
              "id": "todo_legacy_mixed", "title": "Plan the Kyoto stay", "phase": "needs_you",
              "updated_at": "$updatedAt", "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )

        // The row is a Core projection only through item_type; omitted needs and ask_pending keep every ask open.
        val merged = narrow.mergeInto(legacyRow(), "assistant")
        assertEquals(allAsks, merged.view?.asks)
        assertEquals(CoreTaskPhase.NeedsYou, merged.phase)
        assertNull(merged.askPending)
        assertNull(merged.needs)
        assertFalse(narrow.needsBoundedDetail(merged, detailed = true))
        val repeated = narrow.mergeInto(merged, "assistant")
        assertEquals(allAsks, repeated.view?.asks)
        assertEquals("open", repeated.view?.asks?.get(2)?.risk)
        assertEquals("safe", repeated.view?.asks?.get(3)?.risk)
        assertEquals("Use fallback path", repeated.blockedDecisionChoice())

        val detailed = requireNotNull(mergeCoreTaskDetail(merged, detailRaw, "assistant"))
        assertEquals(allAsks, detailed.view?.asks)
        assertEquals("Use fallback path", detailed.blockedDecisionChoice())
        assertNull(detailed.needs)
        assertNull(detailed.askPending)
        assertFalse(narrow.needsBoundedDetail(detailed, detailed = true))
        val detailRepeated = requireNotNull(mergeCoreTaskDetail(detailed, detailRaw, "assistant"))
        assertEquals(allAsks, detailRepeated.view?.asks)

        // An authoritative leading need switch keeps step asks and their risk while dropping the stale run and
        // parent retry asks once a non-retry need leads.
        val verifyWire = CoreTaskRowWire(
            id = "todo_legacy_mixed",
            title = "Plan the Kyoto stay",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            askPending = true,
            needs = CoreTaskNeedsWire(kind = "verify", since = "2026-12-29T08:00:00Z"),
            origin = "conv_main",
        )
        val verified = verifyWire.mergeInto(detailed, "assistant")
        assertEquals(CoreTaskNeedsKind.Verify, verified.needs?.kind)
        assertEquals(listOf(stepDecision, blockedStep, stepRetryAsk), verified.view?.asks)
        assertEquals("Use fallback path", verified.blockedDecisionChoice())
        assertEquals("open", verified.view?.asks?.last()?.risk)

        val verifyDetailRaw = raw(
            """
            {
              "id": "todo_legacy_mixed", "title": "Plan the Kyoto stay", "phase": "needs_you",
              "updated_at": "$updatedAt", "ask_pending": true,
              "needs": {"kind": "verify", "since": "2026-12-29T08:00:00Z"},
              "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )
        val verifiedDetail = requireNotNull(mergeCoreTaskDetail(detailed, verifyDetailRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Verify, verifiedDetail.needs?.kind)
        assertEquals(listOf(stepDecision, blockedStep, stepRetryAsk), verifiedDetail.view?.asks)

        // Explicit ask_pending=false withdraws every remaining ask.
        val withdrawn = narrow.copy(askPending = false).mergeInto(detailed, "assistant")
        assertNull(withdrawn.view?.asks)
        assertNull(withdrawn.needs)

        // An authoritative detail with no leading need and explicit ask_pending withdraws them too.
        val detailFalseRaw = raw(
            """
            {
              "id": "todo_legacy_mixed", "title": "Plan the Kyoto stay", "phase": "needs_you",
              "updated_at": "$updatedAt", "ask_pending": false, "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )
        val detailFalse = requireNotNull(mergeCoreTaskDetail(detailed, detailFalseRaw, "assistant"))
        assertNull(detailFalse.view?.asks)

        // A full authoritative view replaces the cached asks.
        val viewRaw = raw(
            """
            {
              "id": "todo_legacy_mixed", "title": "Plan the Kyoto stay", "phase": "needs_you",
              "updated_at": "$updatedAt", "origin": "conv_main", "agents": [],
              "view": {"phase": "needs_you", "section": "needs_you", "asks": []}
            }
            """.trimIndent(),
        )
        val viewReplaced = requireNotNull(mergeCoreTaskDetail(detailed, viewRaw, "assistant"))
        assertNull(viewReplaced.view?.asks)

        // Leaving Needs you withdraws the cached asks on a narrow poll.
        for (phase in listOf(
            CoreTaskPhase.Working,
            CoreTaskPhase.Waiting,
            CoreTaskPhase.PendingReview,
            CoreTaskPhase.Idle,
            CoreTaskPhase.Done,
            CoreTaskPhase.Cancelled,
        )) {
            val left = CoreTaskRowWire(
                id = "todo_legacy_mixed",
                title = "Plan the Kyoto stay",
                phase = phase,
                idle = if (phase == CoreTaskPhase.Idle) CoreTaskIdle(reason = CoreTaskIdleReason.Finished) else null,
                updatedAt = updatedAt,
                doneAt = if (phase == CoreTaskPhase.Done || phase == CoreTaskPhase.Cancelled) failedAt else null,
                cancelledAt = if (phase == CoreTaskPhase.Cancelled) failedAt else null,
                origin = "conv_main",
            ).mergeInto(detailed, "assistant")
            assertNull(left.view?.asks)
            assertNull(left.needs)
        }

        val superseded = CoreTaskRowWire(
            id = "todo_legacy_mixed",
            title = "Plan the Kyoto stay",
            phase = CoreTaskPhase.Done,
            updatedAt = updatedAt,
            doneAt = failedAt,
            failedStartSuperseded = true,
            origin = "conv_main",
        ).mergeInto(detailed, "assistant")
        assertNull(superseded.view?.asks)
        assertNull(superseded.needs)
    }

    private fun modernRetryRow(updatedAt: String, t0: String): Pair<Todo, List<OwnerAsk>> {
        val asks = listOf(
            OwnerAsk(id = "todo:retry@$t0", kind = "retry", home = "todo", risk = "safe"),
            OwnerAsk(id = "step:s1/todo:retry@$t0", kind = "retry", home = "todo", risk = "open"),
        )
        return Todo(
            id = "todo_modern_retry",
            title = "Deploy release",
            origin = "main",
            directionId = "main",
            effectiveDirectionId = "main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Retry, t0),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.FailedStart,
                line = TodoLine(key = TodoLineKey.FailedStart.raw),
                since = t0,
                asks = asks,
            ),
        ) to asks
    }

    private fun modernRetryWire(updatedAt: String, t0: String) = CoreTaskRowWire(
        id = "todo_modern_retry",
        title = "Deploy release",
        phase = CoreTaskPhase.NeedsYou,
        updatedAt = updatedAt,
        needs = CoreTaskNeedsWire(kind = "retry", since = t0),
        origin = "main",
    )

    private fun modernRetryViewDetailRaw(updatedAt: String, t0: String) = raw(
        """
        {
          "id": "todo_modern_retry", "title": "Deploy release", "phase": "needs_you",
          "updated_at": "$updatedAt", "needs": {"kind": "retry", "since": "$t0"},
          "origin": "main", "agents": [],
          "view": {
            "phase": "needs_you", "section": "needs_you", "since": "$t0",
            "asks": [
              {"id": "todo:retry@$t0", "kind": "retry", "home": "todo", "risk": "safe"},
              {"id": "step:s1/todo:retry@$t0", "kind": "retry", "home": "todo", "risk": "open"}
            ]
          }
        }
        """.trimIndent(),
    )

    @Test fun modernRetryRowRecoversAfterLegacyOmissionWithViewDetailAndDedupes() {
        val updatedAt = "2026-12-30T04:00:00Z"
        val t0 = "2026-12-30T08:00:00Z"
        val (row, asks) = modernRetryRow(updatedAt, t0)
        val omitWire = CoreTaskRowWire(
            id = "todo_modern_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            origin = "main",
        )

        // An older hub omits needs and ask_pending; the modern row keeps its cached step retry ask (needsOf leaves
        // `needs` out for an unknown leading ask kind) and withdraws the confirmed timestamp for one bounded detail
        // recovery read, while the cleared failed start drops the parent retry ask.
        val withdrawn = omitWire.mergeInto(row, "assistant")
        assertEquals(listOf(asks[1]), withdrawn.view?.asks)
        assertNull(withdrawn.needs)
        assertNull(withdrawn.view?.since)
        assertEquals(false, withdrawn.askPending)

        // The modern node returns with the same updated_at and the same Retry round: one bounded detail read.
        val modern = modernRetryWire(updatedAt, t0)
        assertTrue(modern.needsBoundedDetail(withdrawn, detailed = true))
        val recovered = requireNotNull(
            mergeCoreTaskDetail(withdrawn, modernRetryViewDetailRaw(updatedAt, t0), "assistant"),
        )
        assertEquals(asks, recovered.view?.asks)
        assertEquals(t0, recovered.view?.since)
        assertEquals(CoreTaskNeedsKind.Retry, recovered.needs?.kind)
        assertFalse(modern.needsBoundedDetail(recovered, detailed = true))
        val repeated = modern.mergeInto(recovered, "assistant")
        assertEquals(asks, repeated.view?.asks)
        assertEquals(t0, repeated.view?.since)
        assertFalse(modern.needsBoundedDetail(repeated, detailed = true))
    }

    @Test fun modernRetryRowRecoversAfterLegacyDetailOmissionAndDedupes() {
        val updatedAt = "2026-12-30T04:00:00Z"
        val t0 = "2026-12-30T08:00:00Z"
        val (row, asks) = modernRetryRow(updatedAt, t0)
        val legacyDetailRaw = raw(
            """
            {
              "id": "todo_modern_retry", "title": "Deploy release", "phase": "needs_you",
              "updated_at": "$updatedAt", "origin": "main", "agents": []
            }
            """.trimIndent(),
        )

        // An older-hub detail omitting needs, ask_pending and view keeps the step retry ask, clears the parent retry
        // ask with the failed start, and drops the confirmed timestamp for one bounded recovery read.
        val withdrawn = requireNotNull(mergeCoreTaskDetail(row, legacyDetailRaw, "assistant"))
        assertEquals(listOf(asks[1]), withdrawn.view?.asks)
        assertNull(withdrawn.needs)
        assertNull(withdrawn.view?.since)

        val modern = modernRetryWire(updatedAt, t0)
        assertTrue(modern.needsBoundedDetail(withdrawn, detailed = true))
        val recovered = requireNotNull(
            mergeCoreTaskDetail(withdrawn, modernRetryViewDetailRaw(updatedAt, t0), "assistant"),
        )
        assertEquals(asks, recovered.view?.asks)
        assertEquals(t0, recovered.view?.since)
        assertEquals(CoreTaskNeedsKind.Retry, recovered.needs?.kind)
        assertFalse(modern.needsBoundedDetail(recovered, detailed = true))
    }

    @Test fun modernNeedsWithoutSinceRecoversOnceAndDedupes() {
        val updatedAt = "2026-12-30T04:00:00Z"
        val t0 = "2026-12-30T08:00:00Z"
        val (row, asks) = modernRetryRow(updatedAt, t0)
        val withdrawn = CoreTaskRowWire(
            id = "todo_modern_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            origin = "main",
        ).mergeInto(row, "assistant")
        assertEquals(listOf(asks[1]), withdrawn.view?.asks)
        assertNull(withdrawn.view?.since)

        // A modern return whose leading need has no since still triggers exactly one bounded detail read.
        val noSince = CoreTaskRowWire(
            id = "todo_modern_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            needs = CoreTaskNeedsWire(kind = "verify"),
            origin = "main",
        )
        assertTrue(noSince.needsBoundedDetail(withdrawn, detailed = true))
        val merged = noSince.mergeInto(withdrawn, "assistant")
        assertEquals(CoreTaskNeedsKind.Verify, merged.needs?.kind)
        assertNull(merged.needs?.since)
        assertFalse(noSince.needsBoundedDetail(merged, detailed = true))
        val repeated = noSince.mergeInto(merged, "assistant")
        assertEquals(CoreTaskNeedsKind.Verify, repeated.needs?.kind)
        assertFalse(noSince.needsBoundedDetail(repeated, detailed = true))

        // A Core detail with no since confirms the kind without a timestamp and still dedupes.
        val detailRaw = raw(
            """
            {
              "id": "todo_modern_retry", "title": "Deploy release", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": {"kind": "verify"},
              "origin": "main", "agents": []
            }
            """.trimIndent(),
        )
        val detailed = requireNotNull(mergeCoreTaskDetail(withdrawn, detailRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Verify, detailed.needs?.kind)
        assertNull(detailed.needs?.since)
        assertFalse(noSince.needsBoundedDetail(detailed, detailed = true))
    }

    @Test fun modernCoreOnlyDetailConfirmsSinceAndDedupesWithoutView() {
        val updatedAt = "2026-12-30T04:00:00Z"
        val t0 = "2026-12-30T08:00:00Z"
        val (row, asks) = modernRetryRow(updatedAt, t0)
        val withdrawn = CoreTaskRowWire(
            id = "todo_modern_retry",
            title = "Deploy release",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            origin = "main",
        ).mergeInto(row, "assistant")
        assertNull(withdrawn.view?.since)

        // A Core-only detail without view confirms the Retry round's timestamp through detailViewSince while the
        // cached step retry ask stays across the omitted needs.
        val detailRaw = raw(
            """
            {
              "id": "todo_modern_retry", "title": "Deploy release", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": {"kind": "retry", "since": "$t0"},
              "origin": "main", "agents": []
            }
            """.trimIndent(),
        )
        val detailed = requireNotNull(mergeCoreTaskDetail(withdrawn, detailRaw, "assistant"))
        assertEquals(CoreTaskNeedsKind.Retry, detailed.needs?.kind)
        assertEquals(t0, detailed.view?.since)
        assertEquals(listOf(asks[1]), detailed.view?.asks)
        val modern = modernRetryWire(updatedAt, t0)
        assertFalse(modern.needsBoundedDetail(detailed, detailed = true))
        val repeated = modern.mergeInto(detailed, "assistant")
        assertFalse(modern.needsBoundedDetail(repeated, detailed = true))
    }

    @Test fun twoOpenStepAsksOneResolvedElsewhereReconcilesCoreDetailByStepAndRound() {
        val updatedAt = "2026-12-31T04:00:00Z"
        val parent = "todo_parent"
        val step1 = "todo_step1"
        val step2 = "todo_step2"
        val r1 = "2026-12-31T05:00:00Z"
        val r2 = "2026-12-31T05:10:00Z"
        val resolvedStepAsk = OwnerAsk(
            id = "step:$step1/todo:decision@$r1",
            kind = "decision",
            home = "todo",
            round = r1,
            delivery = "blocked",
            chosen = "Use fallback path",
            risk = "open",
        )
        val openStepAsk = OwnerAsk(
            id = "step:$step2/todo:decision@$r2",
            kind = "decision",
            home = "todo",
            round = r2,
            risk = "open",
        )
        fun previousRow(needs: CoreTaskNeeds? = null) = Todo(
            id = parent,
            title = "Redo the garden",
            origin = "conv_main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = null,
            needs = needs,
            itemType = "task",
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = r1,
                asks = listOf(resolvedStepAsk, openStepAsk),
            ),
        )
        // The step task's own Core rows are authoritative: step1's ask was answered on another client (its row has
        // no needs/ask_pending any more, though it was observed modern before), while step2 still asks at r2.
        val stepStates = mapOf(
            step1 to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.NeedsYou,
                modernObserved = true,
            ),
            step2 to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.NeedsYou,
                needsKind = "decision",
                needsSince = r2,
                askPending = true,
                modernObserved = true,
            ),
        )
        // Live Core detail for a parent whose own phase is needs_you carries no legacy view and no step list.
        val detailRaw = raw(
            """
            {
              "id": "$parent", "title": "Redo the garden", "phase": "needs_you",
              "updated_at": "$updatedAt", "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )

        val detailed = requireNotNull(mergeCoreTaskDetail(previousRow(), detailRaw, "assistant", stepStates))
        assertEquals(listOf(openStepAsk), detailed.view?.asks)
        assertNull(detailed.blockedViewAsk())
        assertNull(detailed.blockedDecisionChoice())
        assertEquals("open", detailed.view?.asks?.single()?.risk)
        // Repeated detail reconciliation is idempotent and never resurrects the resolved round.
        val repeated = requireNotNull(mergeCoreTaskDetail(detailed, detailRaw, "assistant", stepStates))
        assertEquals(listOf(openStepAsk), repeated.view?.asks)

        // Narrow Core list polls apply the same step/round reconciliation.
        val narrowWire = CoreTaskRowWire(
            id = parent,
            title = "Redo the garden",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            origin = "conv_main",
        )
        val narrow = narrowWire.mergeInto(previousRow(), "assistant", stepStates = stepStates)
        assertEquals(listOf(openStepAsk), narrow.view?.asks)
        assertNull(narrow.blockedViewAsk())
        val narrowRepeated = narrowWire.mergeInto(narrow, "assistant", stepStates = stepStates)
        assertEquals(listOf(openStepAsk), narrowRepeated.view?.asks)

        // When the parent previously cached its own leading need, an omitted `needs` still preserves cached step
        // asks; step authority then evicts the resolved round and keeps the open secondary step, and never resurrects
        // an ask an explicit withdrawal removed.
        val withParentNeeds = previousRow(CoreTaskNeeds(CoreTaskNeedsKind.Decision, r1))
        assertEquals(
            listOf(openStepAsk),
            requireNotNull(mergeCoreTaskDetail(withParentNeeds, detailRaw, "assistant", stepStates)).view?.asks,
        )
        // Without step authority the omitted-needs fold keeps both cached step asks for later reconciliation.
        assertEquals(
            listOf(resolvedStepAsk, openStepAsk),
            requireNotNull(mergeCoreTaskDetail(withParentNeeds, detailRaw, "assistant")).view?.asks,
        )
    }

    @Test fun stepRoundAdvanceAndClosureFenceOutOldRoundsButKeepOpenSecondarySteps() {
        val updatedAt = "2026-12-31T04:00:00Z"
        val parent = "todo_parent"
        val step1 = "todo_step1"
        val step2 = "todo_step2"
        val r1 = "2026-12-31T05:00:00Z"
        val r2 = "2026-12-31T05:10:00Z"
        val r3 = "2026-12-31T05:20:00Z"
        val oldRoundAsk = OwnerAsk(
            id = "step:$step1/todo:decision@$r1",
            kind = "decision",
            home = "todo",
            round = r1,
            risk = "open",
        )
        val newRoundAsk = OwnerAsk(
            id = "step:$step1/todo:decision@$r2",
            kind = "decision",
            home = "todo",
            round = r2,
            risk = "open",
        )
        val oldRunAsk = OwnerAsk(id = "step:$step2/run:m1/s1@$r1", kind = "question", home = "run")
        val leadingRunAsk = OwnerAsk(id = "step:$step2/run:m1/s1@$r2", kind = "question", home = "run")
        val newerRunAsk = OwnerAsk(id = "step:$step2/run:m1/s2@$r3", kind = "question", home = "run")
        val row = Todo(
            id = parent,
            title = "Redo the garden",
            origin = "conv_main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            itemType = "task",
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = r1,
                asks = listOf(oldRoundAsk, newRoundAsk, oldRunAsk, leadingRunAsk, newerRunAsk),
            ),
        )
        val detailRaw = raw(
            """
            {
              "id": "$parent", "title": "Redo the garden", "phase": "needs_you",
              "updated_at": "$updatedAt", "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )
        val advanced = mapOf(
            step1 to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.NeedsYou,
                needsKind = "decision",
                needsSince = r2,
                askPending = true,
                modernObserved = true,
            ),
            step2 to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.NeedsYou,
                needsKind = "question",
                needsSince = r2,
                modernObserved = true,
            ),
        )
        val merged = requireNotNull(mergeCoreTaskDetail(row, detailRaw, "assistant", advanced))
        // The advanced decision round drops r1 and keeps r2; the run round drops r1 (older than the leading asking
        // run r2) while keeping r2 and the newer concurrent run ask r3.
        assertEquals(listOf(newRoundAsk, leadingRunAsk, newerRunAsk), merged.view?.asks)

        // A closed step withdraws every ask of that step even when a stale cached row still names its round.
        val closed = advanced + (step2 to CoreStepAskAuthority(
            parentId = parent,
            phase = CoreTaskPhase.Done,
            doneAt = r3,
            modernObserved = true,
        ))
        val closedMerged = requireNotNull(mergeCoreTaskDetail(row, detailRaw, "assistant", closed))
        assertEquals(listOf(newRoundAsk), closedMerged.view?.asks)

        // A step detail round (ask.asked_at) fences an acceptance ask even when a run need leads the step row.
        val leadingRun = mapOf(
            step1 to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.NeedsYou,
                needsKind = "question",
                needsSince = r1,
                askPending = true,
                askedAt = r2,
                modernObserved = true,
            ),
        )
        val leadingRunMerged = requireNotNull(mergeCoreTaskDetail(row, detailRaw, "assistant", leadingRun))
        assertEquals(listOf(newRoundAsk), leadingRunMerged.view?.asks?.filter { it.id.startsWith("step:$step1/") })
    }

    @Test fun legacyHubStepOmissionKeepsPossiblyOpenStepAsks() {
        val updatedAt = "2026-12-31T04:00:00Z"
        val parent = "todo_parent"
        val step1 = "todo_step1"
        val step2 = "todo_step2"
        val r1 = "2026-12-31T05:00:00Z"
        val r2 = "2026-12-31T05:10:00Z"
        val step1Ask = OwnerAsk(
            id = "step:$step1/todo:decision@$r1",
            kind = "decision",
            home = "todo",
            round = r1,
            risk = "open",
        )
        val step2Ask = OwnerAsk(
            id = "step:$step2/todo:decision@$r2",
            kind = "decision",
            home = "todo",
            round = r2,
            risk = "open",
        )
        val row = Todo(
            id = parent,
            title = "Redo the garden",
            origin = "conv_main",
            updatedAt = updatedAt,
            itemType = "task",
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = r1,
                asks = listOf(step1Ask, step2Ask),
            ),
        )
        // Older hubs omit needs/ask_pending on the step rows too; that omission is unknown, not a withdrawal.
        val legacySteps = mapOf(
            step1 to CoreStepAskAuthority(parentId = parent, phase = CoreTaskPhase.NeedsYou),
            step2 to CoreStepAskAuthority(parentId = parent, phase = CoreTaskPhase.NeedsYou),
        )
        val detailRaw = raw(
            """
            {
              "id": "$parent", "title": "Redo the garden", "phase": "needs_you",
              "updated_at": "$updatedAt", "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )
        val detailed = requireNotNull(mergeCoreTaskDetail(row, detailRaw, "assistant", legacySteps))
        assertEquals(listOf(step1Ask, step2Ask), detailed.view?.asks)

        // An explicit parent withdrawal (ask_pending=false) removes every cached ask; step authority must not
        // resurrect a step ask the parent's own fold already removed, even for an older-hub step row.
        val withdrawnWire = CoreTaskRowWire(
            id = parent,
            title = "Redo the garden",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            askPending = false,
            origin = "conv_main",
        )
        assertNull(withdrawnWire.mergeInto(row, "assistant", stepStates = legacySteps).view?.asks)
        // Without step rows the previous hub-compat withdrawal behavior is preserved.
        assertNull(withdrawnWire.mergeInto(row, "assistant").view?.asks)
    }

    @Test fun parentWithdrawalDropsAllAsksAndLeadingNeedSwitchKeepsOpenStepAsk() {
        val updatedAt = "2026-12-31T04:00:00Z"
        val parent = "todo_parent"
        val step1 = "todo_step1"
        val r1 = "2026-12-31T05:00:00Z"
        val parentAsk = OwnerAsk(
            id = "todo:decision@$r1",
            kind = "decision",
            home = "todo",
            round = r1,
            risk = "open",
        )
        val stepAsk = OwnerAsk(
            id = "step:$step1/todo:decision@$r1",
            kind = "decision",
            home = "todo",
            round = r1,
            risk = "open",
        )
        val row = Todo(
            id = parent,
            title = "Redo the garden",
            origin = "conv_main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = true,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, r1),
            itemType = "task",
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = r1,
                asks = listOf(parentAsk, stepAsk),
            ),
        )
        val stepStates = mapOf(
            step1 to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.NeedsYou,
                needsKind = "decision",
                needsSince = r1,
                askPending = true,
                modernObserved = true,
            ),
        )
        val withdrawnWire = CoreTaskRowWire(
            id = parent,
            title = "Redo the garden",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            askPending = false,
            origin = "conv_main",
        )
        // Parent withdrawal (baseAsks == null) removes every ask; step authority never resurrects one.
        val merged = withdrawnWire.mergeInto(row, "assistant", stepStates = stepStates)
        assertNull(merged.view?.asks)
        assertNull(merged.needs)
        assertEquals(false, merged.askPending)

        // When the parent stays in Needs you with a leading need, the open step ask survives the parent ask dropping.
        val switchedWire = CoreTaskRowWire(
            id = parent,
            title = "Redo the garden",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            needs = CoreTaskNeedsWire(kind = "verify", since = "2026-12-31T05:10:00Z"),
            origin = "conv_main",
        )
        val switched = switchedWire.mergeInto(row, "assistant", stepStates = stepStates)
        assertEquals(listOf(stepAsk), switched.view?.asks)
    }

    @Test fun selectStepAskStatesPrefersNewerKnownStepRowAndCoversKnownOnlySteps() {
        val parent = "todo_parent"
        val r1 = "2026-12-31T05:00:00Z"
        val r2 = "2026-12-31T05:10:00Z"
        val r3 = "2026-12-31T05:20:00Z"
        val cached = mapOf(
            "s1" to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.NeedsYou,
                needsKind = "decision",
                needsSince = r1,
                askPending = true,
                modernObserved = true,
            ),
            "s2" to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.NeedsYou,
                needsKind = "decision",
                needsSince = r1,
                askPending = true,
                modernObserved = true,
            ),
            "s4" to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.Idle,
                idleReason = CoreTaskIdleReason.StartFailed,
                idleSince = r1,
                modernObserved = true,
            ),
        )
        val cachedVersions = mapOf("s1" to 3L, "s2" to 5L, "s4" to 2L)
        fun stepTodo(
            id: String,
            phase: CoreTaskPhase,
            needs: CoreTaskNeeds? = null,
            askPending: Boolean? = null,
            updatedAt: String = r2,
        ) = Todo(
            id = id,
            title = id,
            origin = "conv_main",
            updatedAt = updatedAt,
            phase = phase,
            needs = needs,
            askPending = askPending,
            itemType = "task",
            partOf = parent,
        )
        val known = listOf(
            // Newer knownTodos row (version 7 > cached 3) overrides the cached round r1 with r2.
            stepTodo("s1", CoreTaskPhase.NeedsYou, CoreTaskNeeds(CoreTaskNeedsKind.Decision, r2), askPending = true),
            // Same version keeps the cached state.
            stepTodo("s2", CoreTaskPhase.NeedsYou, CoreTaskNeeds(CoreTaskNeedsKind.Decision, r2), askPending = true),
            // A step row only present in knownTodos is covered.
            stepTodo("s3", CoreTaskPhase.NeedsYou, CoreTaskNeeds(CoreTaskNeedsKind.Question, r3), askPending = null),
            // The known row moved past the cached version but omits idle details; the cached idle reason is preserved.
            stepTodo("s4", CoreTaskPhase.Idle),
            // A non-step row is ignored.
            Todo(id = "plain", title = "plain", updatedAt = r2, phase = CoreTaskPhase.NeedsYou, itemType = "task"),
        )
        val knownVersions = mapOf("s1" to 7L, "s2" to 5L, "s3" to 4L, "s4" to 6L, "plain" to 9L)
        val selected = selectStepAskStates(
            cached = cached,
            cachedVersions = cachedVersions,
            known = known,
            knownVersions = knownVersions,
            modernObserved = { it == "s1" || it == "s2" || it == "s4" },
        )
        assertEquals(r2, selected.getValue("s1").needsSince)
        assertEquals(r1, selected.getValue("s2").needsSince)
        assertEquals(r3, selected.getValue("s3").needsSince)
        assertEquals(CoreTaskIdleReason.StartFailed, selected.getValue("s4").idleReason)
        assertNull(selected["plain"])
    }

    @Test fun resolveStepAskAuthorityKeepsNewerKnownStepRowOverOlderListRow() {
        val parent = "todo_parent"
        val r1 = "2026-12-31T05:00:00Z"
        val olderRow = CoreTaskRowWire(
            id = "s1",
            partOf = parent,
            title = "Step one",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = "2026-12-31T04:00:00Z",
            needs = CoreTaskNeedsWire(kind = "decision", since = r1),
            askPending = true,
        )
        val newerKnown = Todo(
            id = "s1",
            title = "Step one",
            updatedAt = "2026-12-31T05:00:00Z",
            phase = CoreTaskPhase.Working,
            itemType = "task",
            partOf = parent,
        )
        val fromKnown = requireNotNull(
            resolveStepAskAuthority(
                row = olderRow,
                known = newerKnown,
                prior = null,
                fresh = true,
                movedSinceSnapshot = false,
                version = 4L,
                priorVersion = -1L,
                modernObserved = true,
            ),
        )
        assertEquals(CoreTaskPhase.Working, fromKnown.authority.phase)
        assertNull(fromKnown.authority.needsKind)
        assertEquals(4L, fromKnown.version)

        // A detail committed since the previous snapshot keeps its prior authority over an older list row.
        val prior = CoreStepAskAuthority(
            parentId = parent,
            phase = CoreTaskPhase.Working,
            modernObserved = true,
        )
        assertNull(
            resolveStepAskAuthority(
                row = olderRow,
                known = newerKnown,
                prior = prior,
                fresh = false,
                movedSinceSnapshot = true,
                version = 4L,
                priorVersion = 4L,
                modernObserved = true,
            ),
        )
        // A fresh list row newer than the known row still builds the authority from the row.
        val freshRow = olderRow.copy(updatedAt = "2026-12-31T06:00:00Z")
        val fromRow = requireNotNull(
            resolveStepAskAuthority(
                row = freshRow,
                known = newerKnown,
                prior = null,
                fresh = true,
                movedSinceSnapshot = false,
                version = 4L,
                priorVersion = -1L,
                modernObserved = true,
            ),
        )
        assertEquals("decision", fromRow.authority.needsKind)
        assertEquals(r1, fromRow.authority.needsSince)
    }

    @Test fun activeFailedStartStepKeepsMatchingRetryAskDespiteDoneAtAndEvictsWrongRoundOrSuperseded() {
        val updatedAt = "2026-12-31T04:00:00Z"
        val parent = "todo_parent"
        val step = "todo_step1"
        val r1 = "2026-12-31T05:00:00Z"
        val r0 = "2026-12-31T04:50:00Z"
        val retryAsk = OwnerAsk(id = "step:$step/todo:retry@$r1", kind = "retry", home = "todo", round = r1, risk = "open")
        val staleRetryAsk = OwnerAsk(id = "step:$step/todo:retry@$r0", kind = "retry", home = "todo", round = r0, risk = "open")
        val runAsk = OwnerAsk(id = "step:$step/run:m1/s1@$r1", kind = "question", home = "run")
        val otherStepAsk = OwnerAsk(id = "step:todo_other/todo:decision@$r1", kind = "decision", home = "todo", round = r1, risk = "open")
        val row = Todo(
            id = parent,
            title = "Parent",
            origin = "conv_main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            itemType = "task",
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = r1,
                asks = listOf(retryAsk, staleRetryAsk, runAsk, otherStepAsk),
            ),
        )
        val otherAuthority = CoreStepAskAuthority(
            parentId = parent,
            phase = CoreTaskPhase.NeedsYou,
            needsKind = "decision",
            needsSince = r1,
            askPending = true,
            modernObserved = true,
        )
        val detailRaw = raw(
            """{"id":"$parent","title":"Parent","phase":"needs_you","updated_at":"$updatedAt","origin":"conv_main"}""",
        )
        val narrowWire = CoreTaskRowWire(
            id = parent,
            title = "Parent",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            origin = "conv_main",
        )
        // An initial failed start stays open while carrying done_at, with failed_start_superseded=false.
        val needsYouActive = mapOf(
            step to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.NeedsYou,
                needsKind = "retry",
                needsSince = r1,
                askPending = false,
                doneAt = r1,
                failedStartSuperseded = false,
                modernObserved = true,
            ),
            "todo_other" to otherAuthority,
        )
        assertEquals(listOf(retryAsk, otherStepAsk), narrowWire.mergeInto(row, "assistant", stepStates = needsYouActive).view?.asks)
        assertEquals(
            listOf(retryAsk, otherStepAsk),
            requireNotNull(mergeCoreTaskDetail(row, detailRaw, "assistant", needsYouActive)).view?.asks,
        )

        // Idle start_failed carries the same done_at and failed_start_superseded=false: keep only the matching round.
        val idleActive = mapOf(
            step to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.Idle,
                idleReason = CoreTaskIdleReason.StartFailed,
                idleSince = r1,
                doneAt = r1,
                failedStartSuperseded = false,
                modernObserved = true,
            ),
            "todo_other" to otherAuthority,
        )
        assertEquals(listOf(retryAsk, otherStepAsk), narrowWire.mergeInto(row, "assistant", stepStates = idleActive).view?.asks)
        assertEquals(
            listOf(retryAsk, otherStepAsk),
            requireNotNull(mergeCoreTaskDetail(row, detailRaw, "assistant", idleActive)).view?.asks,
        )
        val idleWrongRound = idleActive + (step to CoreStepAskAuthority(
            parentId = parent,
            phase = CoreTaskPhase.Idle,
            idleReason = CoreTaskIdleReason.StartFailed,
            idleSince = "2026-12-31T05:30:00Z",
            doneAt = "2026-12-31T05:30:00Z",
            failedStartSuperseded = false,
            modernObserved = true,
        ))
        assertEquals(listOf(otherStepAsk), narrowWire.mergeInto(row, "assistant", stepStates = idleWrongRound).view?.asks)
        assertEquals(
            listOf(otherStepAsk),
            requireNotNull(mergeCoreTaskDetail(row, detailRaw, "assistant", idleWrongRound)).view?.asks,
        )

        // Superseded, cancelled or closed failed starts withdraw every step ask.
        val superseded = mapOf(
            step to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.Done,
                doneAt = r1,
                failedStartSuperseded = true,
                modernObserved = true,
            ),
            "todo_other" to otherAuthority,
        )
        assertEquals(listOf(otherStepAsk), narrowWire.mergeInto(row, "assistant", stepStates = superseded).view?.asks)
        assertEquals(
            listOf(otherStepAsk),
            requireNotNull(mergeCoreTaskDetail(row, detailRaw, "assistant", superseded)).view?.asks,
        )
        val cancelled = mapOf(
            step to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.NeedsYou,
                needsKind = "retry",
                needsSince = r1,
                doneAt = r1,
                cancelledAt = r1,
                failedStartSuperseded = false,
                modernObserved = true,
            ),
            "todo_other" to otherAuthority,
        )
        assertEquals(listOf(otherStepAsk), narrowWire.mergeInto(row, "assistant", stepStates = cancelled).view?.asks)
        assertEquals(
            listOf(otherStepAsk),
            requireNotNull(mergeCoreTaskDetail(row, detailRaw, "assistant", cancelled)).view?.asks,
        )

        // An older hub omitting needs/failed_start_superseded keeps Needs-you step asks under the legacy omission rule.
        val legacyDoneAt = mapOf(
            step to CoreStepAskAuthority(parentId = parent, phase = CoreTaskPhase.NeedsYou, doneAt = r1),
            "todo_other" to otherAuthority,
        )
        assertEquals(
            listOf(retryAsk, staleRetryAsk, runAsk, otherStepAsk),
            narrowWire.mergeInto(row, "assistant", stepStates = legacyDoneAt).view?.asks,
        )

        // The detail fold without a decodable narrow summary must not treat an active failed-start parent as terminal.
        val fallbackRaw = raw(
            """
            {
              "id": "$parent", "title": "Parent", "phase": "needs_you", "updated_at": "$updatedAt",
              "origin": "conv_main", "done_at": "$r1", "failed_start_superseded": false,
              "needs": {"kind": "retry", "since": "$r1"}, "ask_pending": false, "idle": "not-an-object"
            }
            """.trimIndent(),
        )
        val legacyParent = Todo(
            id = parent,
            title = "Parent",
            origin = "conv_main",
            updatedAt = updatedAt,
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = r1,
                asks = listOf(retryAsk, staleRetryAsk, otherStepAsk),
            ),
        )
        assertEquals(
            listOf(retryAsk, otherStepAsk),
            requireNotNull(mergeCoreTaskDetail(legacyParent, fallbackRaw, "assistant", needsYouActive)).view?.asks,
        )
    }

    @Test fun reparentedPromotedOrDeletedStepEvictsFormerParentAskAndClearsStalePartOf() {
        val updatedAt = "2026-12-31T04:00:00Z"
        val parentA = "todo_parent_a"
        val parentB = "todo_parent_b"
        val moved = "todo_step_moved"
        val promoted = "todo_step_promoted"
        val deleted = "todo_step_deleted"
        val r1 = "2026-12-31T05:00:00Z"
        val movedAsk = OwnerAsk(id = "step:$moved/todo:decision@$r1", kind = "decision", home = "todo", round = r1, risk = "open")
        val promotedAsk = OwnerAsk(id = "step:$promoted/todo:decision@$r1", kind = "decision", home = "todo", round = r1, risk = "open")
        val deletedAsk = OwnerAsk(id = "step:$deleted/todo:retry@$r1", kind = "retry", home = "todo", round = r1, risk = "open")
        val openAsk = OwnerAsk(id = "step:todo_step_open/todo:decision@$r1", kind = "decision", home = "todo", round = r1, risk = "open")
        val row = Todo(
            id = parentA,
            title = "Parent A",
            origin = "conv_main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            itemType = "task",
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = r1,
                asks = listOf(movedAsk, promotedAsk, deletedAsk, openAsk),
            ),
        )
        val stepStates = mapOf(
            moved to CoreStepAskAuthority(
                parentId = parentB,
                phase = CoreTaskPhase.NeedsYou,
                needsKind = "decision",
                needsSince = r1,
                askPending = true,
                modernObserved = true,
            ),
            promoted to CoreStepAskAuthority(
                parentId = null,
                phase = CoreTaskPhase.NeedsYou,
                needsKind = "decision",
                needsSince = r1,
                askPending = true,
                modernObserved = true,
            ),
            deleted to CoreStepAskAuthority(parentId = null, phase = CoreTaskPhase.Cancelled, modernObserved = true),
            "todo_step_open" to CoreStepAskAuthority(
                parentId = parentA,
                phase = CoreTaskPhase.NeedsYou,
                needsKind = "decision",
                needsSince = r1,
                askPending = true,
                modernObserved = true,
            ),
        )
        val detailRaw = raw(
            """{"id":"$parentA","title":"Parent A","phase":"needs_you","updated_at":"$updatedAt","origin":"conv_main"}""",
        )
        val narrowWire = CoreTaskRowWire(
            id = parentA,
            title = "Parent A",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            origin = "conv_main",
        )
        assertEquals(listOf(openAsk), narrowWire.mergeInto(row, "assistant", stepStates = stepStates).view?.asks)
        assertEquals(
            listOf(openAsk),
            requireNotNull(mergeCoreTaskDetail(row, detailRaw, "assistant", stepStates)).view?.asks,
        )

        // The promoted step's own Core row omits part_of: list and detail folds clear the stale parent.
        val previousStep = Todo(
            id = promoted,
            title = "Promoted step",
            origin = "conv_main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            itemType = "task",
            partOf = parentA,
        )
        val promotedRow = CoreTaskRowWire(
            id = promoted,
            title = "Promoted step",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
        )
        assertNull(promotedRow.mergeInto(previousStep, "assistant").partOf)
        val promotedDetailRaw = raw(
            """{"id":"$promoted","title":"Promoted step","phase":"needs_you","updated_at":"$updatedAt"}""",
        )
        assertNull(requireNotNull(mergeCoreTaskDetail(previousStep, promotedDetailRaw, "assistant")).partOf)
        val update = requireNotNull(
            resolveStepAskAuthority(
                row = promotedRow,
                known = previousStep,
                prior = CoreStepAskAuthority(parentId = parentA, phase = CoreTaskPhase.NeedsYou, modernObserved = true),
                fresh = true,
                movedSinceSnapshot = false,
                version = 7L,
                priorVersion = 3L,
                modernObserved = true,
            ),
        )
        assertNull(update.authority.parentId)
        assertEquals(true, update.authority.partOfAuthoritative)

        // Rolling-upgrade contract (#39005): an older manager/hub omits `part_of` on every row, so an empty
        // `part_of` there is unknown, not a promotion. The known parent is retained in list and detail folds, the
        // step authority records parentId=null with partOfAuthoritative=false, and a live matching ask stays open.
        assertEquals(parentA, promotedRow.mergeInto(previousStep, "assistant", partOfAuthoritative = false).partOf)
        assertEquals(
            parentA,
            requireNotNull(mergeCoreTaskDetail(previousStep, promotedDetailRaw, "assistant", partOfAuthoritative = false)).partOf,
        )
        val livePromotedRow = promotedRow.copy(
            needs = CoreTaskNeedsWire(kind = "decision", since = r1),
            askPending = true,
        )
        val legacyUpdate = requireNotNull(
            resolveStepAskAuthority(
                row = livePromotedRow,
                known = null,
                prior = null,
                fresh = true,
                movedSinceSnapshot = false,
                version = 7L,
                priorVersion = -1L,
                modernObserved = true,
                stepReferenced = true,
                partOfAuthoritative = false,
            ),
        )
        assertNull(legacyUpdate.authority.parentId)
        assertEquals(false, legacyUpdate.authority.partOfAuthoritative)
        assertEquals(
            true,
            promotedAsk.keptByStepAuthority(mapOf(promoted to legacyUpdate.authority), parentA),
        )
        // Once a channel attests `part_of`, the promoted step authority (parentId=null) evicts the former parent ask.
        assertEquals(
            false,
            promotedAsk.keptByStepAuthority(mapOf(promoted to update.authority), parentA),
        )
        val legacySelected = selectStepAskStates(
            cached = emptyMap(),
            cachedVersions = emptyMap(),
            known = listOf(
                Todo(
                    id = "todo_ref",
                    title = "Ref",
                    updatedAt = updatedAt,
                    phase = CoreTaskPhase.NeedsYou,
                    itemType = "task",
                    view = TodoSummary(asks = listOf(promotedAsk)),
                ),
                Todo(
                    id = promoted,
                    title = "Promoted",
                    updatedAt = "2026-12-31T06:00:00Z",
                    phase = CoreTaskPhase.NeedsYou,
                    itemType = "task",
                ),
            ),
            knownVersions = mapOf("todo_ref" to 1L, promoted to 7L),
            modernObserved = { true },
            partOfAuthoritative = { false },
        )
        assertNull(legacySelected.getValue(promoted).parentId)
        assertEquals(false, legacySelected.getValue(promoted).partOfAuthoritative)
        val selected = selectStepAskStates(
            cached = mapOf(
                promoted to CoreStepAskAuthority(parentId = parentA, phase = CoreTaskPhase.NeedsYou, modernObserved = true),
            ),
            cachedVersions = mapOf(promoted to 3L),
            known = listOf(previousStep.copy(partOf = null, updatedAt = "2026-12-31T06:00:00Z")),
            knownVersions = mapOf(promoted to 7L),
            modernObserved = { true },
        )
        assertNull(selected.getValue(promoted).parentId)
        // A promoted row never tracked before but referenced by a cached parent ask is still selected.
        val referencedOnly = selectStepAskStates(
            cached = emptyMap(),
            cachedVersions = emptyMap(),
            known = listOf(
                Todo(
                    id = "todo_ref",
                    title = "Ref",
                    updatedAt = updatedAt,
                    phase = CoreTaskPhase.NeedsYou,
                    itemType = "task",
                    view = TodoSummary(asks = listOf(promotedAsk)),
                ),
                Todo(id = promoted, title = "Promoted", updatedAt = updatedAt, phase = CoreTaskPhase.NeedsYou, itemType = "task"),
            ),
            knownVersions = mapOf("todo_ref" to 1L, promoted to 2L),
            modernObserved = { true },
        )
        assertNull(referencedOnly.getValue(promoted).parentId)
    }

    @Test fun unknownLeadingKindOmittedNeedsPreservesStepAndRetryAsksAcrossSummaryAndDetail() {
        val updatedAt = "2026-12-31T04:00:00Z"
        val r1 = "2026-12-31T05:00:00Z"
        val failedAt = "2026-12-31T08:00:00Z"
        val parent = "todo_unknown_kind"
        val stepDecision = OwnerAsk(
            id = "step:todo_step1/todo:decision@$r1",
            kind = "decision",
            home = "todo",
            round = r1,
            risk = "open",
        )
        val stepRetry = OwnerAsk(
            id = "step:todo_step2/todo:retry@$r1",
            kind = "retry",
            home = "todo",
            round = r1,
            risk = "open",
        )
        val parentRetry = OwnerAsk(id = "todo:retry@$failedAt", kind = "retry", home = "todo", risk = "safe")
        fun row(
            askPending: Boolean? = null,
            needs: CoreTaskNeeds? = null,
            asks: List<OwnerAsk> = listOf(stepDecision, stepRetry),
            failedStartSuperseded: Boolean? = null,
            startError: String? = null,
            reason: TodoReason = TodoReason.OwnerDecides,
            line: TodoLine? = null,
        ) = Todo(
            id = parent,
            title = "Unknown leading ask kind",
            origin = "conv_main",
            directionId = "conv_main",
            effectiveDirectionId = "conv_main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = askPending,
            needs = needs,
            itemType = "task",
            startError = startError,
            failedStartSuperseded = failedStartSuperseded,
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = reason,
                line = line,
                since = r1,
                asks = asks,
            ),
        )
        // A modern manager omits `needs` when needsOf sees an unknown leading ask kind (summary.go:257), even while
        // `ask_pending` is true; cached step and retry asks stay open through the omission.
        val askPendingPresent = CoreTaskRowWire(
            id = parent,
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            askPending = true,
        ).mergeInto(row(), "assistant")
        assertEquals(listOf(stepDecision, stepRetry), askPendingPresent.view?.asks)
        assertNull(askPendingPresent.needs)
        assertEquals(true, askPendingPresent.askPending)

        // A previously modern row whose next poll omits both needs and ask_pending keeps its cached step asks.
        val previouslyModern = row(
            askPending = false,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, r1),
        )
        val modernOmission = CoreTaskRowWire(
            id = parent,
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
        ).mergeInto(previouslyModern, "assistant")
        assertEquals(listOf(stepDecision, stepRetry), modernOmission.view?.asks)
        assertNull(modernOmission.needs)
        assertEquals(false, modernOmission.askPending)

        // An active failed start attested by `failed_start_superseded: false` keeps the parent retry ask through the
        // omitted-needs poll on both the summary and detail paths.
        val activeFailed = row(
            askPending = false,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Retry, failedAt),
            asks = listOf(parentRetry, stepRetry),
            failedStartSuperseded = false,
            startError = "Codex paused on Hooks need review",
            reason = TodoReason.FailedStart,
            line = TodoLine(key = TodoLineKey.FailedStart.raw),
        )
        val activeSummary = CoreTaskRowWire(
            id = parent,
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            failedStartSuperseded = false,
        ).mergeInto(activeFailed, "assistant")
        assertEquals(listOf(parentRetry, stepRetry), activeSummary.view?.asks)
        assertEquals(false, activeSummary.failedStartSuperseded)
        assertEquals("Codex paused on Hooks need review", activeSummary.startError)
        assertEquals(TodoReason.FailedStart, activeSummary.view?.reason)
        assertNull(activeSummary.needs)

        // The Core detail fold keeps cached step and retry asks when `needs` is omitted and `ask_pending` is present
        // (unknown leading ask kind), or when the retry ask belongs to an attested active failed start.
        val askPendingDetail = raw(
            """
            {
              "id": "$parent", "title": "Unknown leading ask kind", "phase": "needs_you",
              "updated_at": "$updatedAt", "ask_pending": true, "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )
        val detailMerged = requireNotNull(
            mergeCoreTaskDetail(
                row(askPending = false, needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, r1)),
                askPendingDetail,
                "assistant",
            ),
        )
        assertEquals(listOf(stepDecision, stepRetry), detailMerged.view?.asks)
        assertNull(detailMerged.needs)
        assertEquals(true, detailMerged.askPending)

        val activeDetailRaw = raw(
            """
            {
              "id": "$parent", "title": "Unknown leading ask kind", "phase": "needs_you",
              "updated_at": "$updatedAt", "failed_start_superseded": false,
              "start_error": "Codex paused on Hooks need review", "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )
        val activeDetail = requireNotNull(mergeCoreTaskDetail(activeFailed, activeDetailRaw, "assistant"))
        assertEquals(listOf(parentRetry, stepRetry), activeDetail.view?.asks)
        assertEquals(false, activeDetail.failedStartSuperseded)
        assertEquals("Codex paused on Hooks need review", activeDetail.startError)
        assertNull(activeDetail.needs)

        // An explicit `ask_pending: false` or `needs: null` detail stays an authoritative withdrawal of every ask.
        val explicitFalseDetail = raw(
            """
            {
              "id": "$parent", "title": "Unknown leading ask kind", "phase": "needs_you",
              "updated_at": "$updatedAt", "ask_pending": false, "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )
        assertNull(
            requireNotNull(
                mergeCoreTaskDetail(
                    row(askPending = true, needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, r1)),
                    explicitFalseDetail,
                    "assistant",
                ),
            ).view?.asks,
        )
        val explicitNullNeedsDetail = raw(
            """
            {
              "id": "$parent", "title": "Unknown leading ask kind", "phase": "needs_you",
              "updated_at": "$updatedAt", "needs": null, "ask_pending": true, "origin": "conv_main", "agents": []
            }
            """.trimIndent(),
        )
        assertNull(
            requireNotNull(
                mergeCoreTaskDetail(
                    row(askPending = true, needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, r1)),
                    explicitNullNeedsDetail,
                    "assistant",
                ),
            ).view?.asks,
        )

        // Step authority still evicts a resolved step ask, keeps the open step ask, and leaving Needs you clears all
        // cached asks even when `needs` was omitted.
        val stepStates = mapOf(
            "todo_step1" to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.NeedsYou,
                needsKind = "decision",
                needsSince = r1,
                askPending = true,
                modernObserved = true,
            ),
            "todo_step2" to CoreStepAskAuthority(
                parentId = parent,
                phase = CoreTaskPhase.Done,
                modernObserved = true,
            ),
        )
        val withAuthority = CoreTaskRowWire(
            id = parent,
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            askPending = true,
        ).mergeInto(row(), "assistant", stepStates = stepStates)
        assertEquals(listOf(stepDecision), withAuthority.view?.asks)

        val left = CoreTaskRowWire(
            id = parent,
            phase = CoreTaskPhase.Working,
            updatedAt = updatedAt,
        ).mergeInto(askPendingPresent, "assistant")
        assertNull(left.view?.asks)
        assertNull(left.needs)
    }

    @Test fun leadingNonDecisionAskRefreshesSecondaryDecisionRoundWithFrozenUpdatedAt() {
        val updatedAt = "2026-12-31T04:00:00Z"
        val runSince = "2026-12-31T04:30:00Z"
        val decisionRound = "2026-12-31T04:50:00Z"
        val nextDecisionRound = "2026-12-31T05:00:00Z"
        val runAsk = OwnerAsk(
            id = "run:m1/s1@$runSince",
            kind = "question",
            home = "run",
            round = runSince,
            text = "Which option?",
        )
        val decisionAsk = OwnerAsk(
            id = "todo:decision@$decisionRound",
            kind = "decision",
            home = "todo",
            round = decisionRound,
            risk = "open",
        )
        fun cached(kind: String, since: String) = Todo(
            id = "secondary_decision",
            title = "Secondary decision",
            origin = "main",
            directionId = "main",
            effectiveDirectionId = "main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = true,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.of(kind), since),
            ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = decisionRound, question = "Continue?"),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = since,
                asks = listOf(runAsk, decisionAsk),
            ),
        )
        for (kind in listOf("question", "plan", "tool", "secret", "form", "terminal", "future_ask")) {
            val previous = cached(kind, runSince)
            val wire = CoreTaskRowWire(
                id = "secondary_decision",
                phase = CoreTaskPhase.NeedsYou,
                updatedAt = updatedAt,
                askPending = true,
                needs = CoreTaskNeedsWire(kind = kind, since = runSince),
            )
            assertTrue(kind, wire.needsBoundedDetail(previous, detailed = true))
            // A transient or skipped detail read keeps the narrow summary's cached decision ask and keeps retrying.
            val narrow = wire.mergeInto(previous, "assistant")
            assertEquals(decisionRound, narrow.ask?.askedAt)
            assertEquals(listOf(runAsk, decisionAsk), narrow.view?.asks)
            assertTrue(kind, wire.needsBoundedDetail(narrow, detailed = true))
            val detailT2 = raw(
                """
                {
                  "id": "secondary_decision", "title": "Secondary decision", "phase": "needs_you",
                  "updated_at": "$updatedAt", "ask_pending": true,
                  "needs": {"kind": "$kind", "since": "$runSince"},
                  "ask": {"outcome": "decide", "verdict": "Choose", "asked_at": "$nextDecisionRound", "question": "Continue?"},
                  "origin": "main", "agents": []
                }
                """.trimIndent(),
            )
            val detailed = requireNotNull(mergeCoreTaskDetail(narrow, detailT2, "assistant"))
            assertEquals(nextDecisionRound, detailed.ask?.askedAt)
            assertEquals(listOf(runAsk), detailed.view?.asks)
            assertEquals(kind, detailed.needs?.kind?.raw)
            // The leading non-decision need still cannot prove the secondary round, so confirmation continues.
            assertTrue(kind, wire.needsBoundedDetail(detailed, detailed = true))
        }
        // Decision-leading same-round polls keep their detail dedup.
        val decisionPrevious = Todo(
            id = "secondary_decision",
            title = "Decision",
            origin = "main",
            directionId = "main",
            effectiveDirectionId = "main",
            updatedAt = updatedAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = true,
            freshness = "current",
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, decisionRound),
            ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = decisionRound, question = "Continue?"),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = decisionRound,
                asks = listOf(decisionAsk),
            ),
        )
        val decisionWire = CoreTaskRowWire(
            id = "secondary_decision",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
            askPending = true,
            freshness = "current",
            needs = CoreTaskNeedsWire(kind = "decision", since = decisionRound),
        )
        assertFalse(decisionWire.needsBoundedDetail(decisionPrevious, detailed = true))
        // Old-hub rows omitting `needs` keep their dedup for a secondary decision ask too.
        val legacyPrevious = cached("question", runSince).copy(
            needs = null,
            askPending = null,
            freshness = null,
            view = cached("question", runSince).view?.copy(since = decisionRound),
        )
        val legacyWire = CoreTaskRowWire(
            id = "secondary_decision",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = updatedAt,
        )
        assertFalse(legacyWire.needsBoundedDetail(legacyPrevious, detailed = true))
    }

    @Test fun stepRunAskUsesExhaustiveNeedsKindAndKeepsUnknownFutureKind() {
        val parentId = "todo_parent"
        val runRound = "2026-12-31T05:00:00Z"
        val earlier = "2026-12-31T04:50:00Z"
        val later = "2026-12-31T05:10:00Z"
        val runAsk = OwnerAsk(
            id = "step:s1/run:m1/s1@$runRound",
            kind = "question",
            home = "run",
            text = "Which guide?",
        )
        fun authority(kind: String, since: String?) = CoreStepAskAuthority(
            parentId = parentId,
            phase = CoreTaskPhase.NeedsYou,
            needsKind = kind,
            needsSince = since,
            modernObserved = true,
            partOfAuthoritative = true,
        )
        fun kept(kind: String, since: String?): Boolean? =
            runAsk.keptByStepAuthority(mapOf("s1" to authority(kind, since)), parentId)
        for (kind in listOf("decision", "verify", "retry", "signin", "steps_proposed", "duplicate")) {
            assertEquals(kind, false, kept(kind, runRound))
            assertEquals(kind, false, kept(kind, earlier))
            assertEquals(kind, false, kept(kind, later))
            assertEquals(kind, false, kept(kind, null))
        }
        for (kind in listOf("question", "plan", "tool", "secret", "form", "terminal")) {
            assertEquals(kind, true, kept(kind, runRound))
            assertEquals(kind, true, kept(kind, earlier))
            assertEquals(kind, false, kept(kind, later))
            assertEquals(kind, true, kept(kind, null))
        }
        // Unknown future kinds decode to CoreTaskNeedsKind.Unknown and conservatively keep the cached run ask
        // whether needs.since is earlier or later than the ask round.
        for (since in listOf(earlier, runRound, later, null)) {
            assertEquals(true, kept("future_ask", since))
            assertEquals(true, kept("permission", since))
        }
        val wireUnknown = CoreTaskRowWire(
            id = "s1",
            partOf = parentId,
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = "2026-12-31T04:00:00Z",
            askPending = true,
            needs = CoreTaskNeedsWire(kind = "future_ask", since = later),
        )
        val unknownAuthority = wireUnknown.stepAskAuthority(modernObserved = true, partOfAuthoritative = true)
        assertEquals(CoreTaskNeedsKind.Unknown("future_ask"), CoreTaskNeedsKind.of(unknownAuthority.needsKind!!))
        assertEquals(true, runAsk.keptByStepAuthority(mapOf("s1" to unknownAuthority), parentId))
    }

    @Test fun stepRunAndRetryAsksWithdrawOmittedNeedsAndKeepUnknownLeadingKindRunAsk() {
        val parentId = "todo_parent"
        val r1 = "2026-12-31T05:00:00Z"
        val r2 = "2026-12-31T05:10:00Z"
        val runAsk = OwnerAsk(
            id = "step:s1/run:m1/s1@$r1",
            kind = "question",
            home = "run",
            text = "Which guide?",
        )
        val retryAsk = OwnerAsk(
            id = "step:s1/todo:retry@$r1",
            kind = "retry",
            home = "todo",
            round = r1,
            risk = "open",
        )
        fun authority(
            phase: CoreTaskPhase = CoreTaskPhase.NeedsYou,
            needsKind: String? = null,
            needsSince: String? = null,
            askPending: Boolean? = null,
            modernObserved: Boolean = true,
            doneAt: String? = null,
            failedStartSuperseded: Boolean? = null,
        ) = CoreStepAskAuthority(
            parentId = parentId,
            phase = phase,
            needsKind = needsKind,
            needsSince = needsSince,
            askPending = askPending,
            doneAt = doneAt,
            failedStartSuperseded = failedStartSuperseded,
            modernObserved = modernObserved,
            partOfAuthoritative = true,
        )
        fun kept(ask: OwnerAsk, value: CoreStepAskAuthority): Boolean? =
            ask.keptByStepAuthority(mapOf("s1" to value), parentId)

        // A modern Needs-you row that omits `needs` (including the wire omitting `ask_pending:false` together with
        // `needs`) withdraws stale run and retry asks whether `ask_pending` is omitted, true or explicitly false.
        for (ask in listOf(runAsk, retryAsk)) {
            for (askPending in listOf<Boolean?>(null, false, true)) {
                assertEquals("${ask.id}/$askPending", false, kept(ask, authority(askPending = askPending)))
            }
        }
        // An explicit non-empty unknown `needs.kind` decodes to CoreTaskNeedsKind.Unknown and keeps the live run ask
        // conservatively under both an omitted and an explicit false `ask_pending`; a retry ask still requires the
        // leading kind to be retry.
        for (kind in listOf("future_ask", "permission")) {
            for (askPending in listOf<Boolean?>(null, false)) {
                assertEquals("$kind/$askPending", true, kept(runAsk, authority(needsKind = kind, needsSince = r1, askPending = askPending)))
                assertEquals("$kind/$askPending/retry", false, kept(retryAsk, authority(needsKind = kind, needsSince = r1, askPending = askPending)))
            }
        }
        // A legacy Needs-you row that never carried modern fields keeps the pre-needs omission compatibility.
        for (ask in listOf(runAsk, retryAsk)) {
            assertEquals(true, kept(ask, authority(modernObserved = false, askPending = null)))
        }
        // Known leading kinds keep the existing semantics: run kinds depend on the round, non-run kinds withdraw.
        assertEquals(true, kept(runAsk, authority(needsKind = "question", needsSince = r1)))
        assertEquals(false, kept(runAsk, authority(needsKind = "question", needsSince = r2)))
        assertEquals(false, kept(retryAsk, authority(needsKind = "question", needsSince = r1, askPending = true)))
        assertEquals(false, kept(runAsk, authority(needsKind = "decision", needsSince = r1, askPending = true)))
        assertEquals(false, kept(retryAsk, authority(needsKind = "decision", needsSince = r1, askPending = true)))
        assertEquals(true, kept(retryAsk, authority(needsKind = "retry", needsSince = r1, askPending = false)))
        // Leaving Needs you still withdraws run and retry asks even when `needs` is omitted.
        for (phase in listOf(
            CoreTaskPhase.Working,
            CoreTaskPhase.Waiting,
            CoreTaskPhase.PendingReview,
            CoreTaskPhase.Idle,
            CoreTaskPhase.Done,
            CoreTaskPhase.Cancelled,
        )) {
            for (ask in listOf(runAsk, retryAsk)) {
                assertEquals("$phase/${ask.id}", false, kept(ask, authority(phase = phase, askPending = true)))
            }
        }
        // Active failed-start retries keep the matching round and withdraw wrong, superseded or omitted-kind rounds.
        val activeRetry = authority(
            needsKind = "retry",
            needsSince = r1,
            askPending = false,
            doneAt = r1,
            failedStartSuperseded = false,
        )
        assertEquals(true, kept(retryAsk, activeRetry))
        assertEquals(false, kept(retryAsk, activeRetry.copy(needsSince = r2)))
        assertEquals(false, kept(retryAsk, activeRetry.copy(failedStartSuperseded = true)))
        assertEquals(
            false,
            kept(retryAsk, authority(needsKind = null, askPending = null, doneAt = r1, failedStartSuperseded = false)),
        )
    }

    private fun view(
        section: TodoListSection,
        phase: TodoPhase = when (section) {
            TodoListSection.Done -> TodoPhase.Done
            TodoListSection.JustFinished -> TodoPhase.Ready
            TodoListSection.Someday -> TodoPhase.Someday
            else -> TodoPhase.Todo
        },
    ) = TodoSummary(phase = phase, section = section)

    private fun ids(vararg values: String) = values.map { TodoID(it) }
}
