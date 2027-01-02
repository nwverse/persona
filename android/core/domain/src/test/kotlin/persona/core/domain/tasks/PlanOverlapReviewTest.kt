package persona.core.domain.tasks

import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.PlanOverlapSelection
import persona.core.contracts.PlanTask
import persona.core.contracts.TaskPlan
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.generated.PlanOverlapCertainty
import persona.core.contracts.generated.PlanTaskCoveredBy
import persona.core.contracts.generated.PlanTaskOverlap

class PlanOverlapReviewTest {
    private val plan = JsonCodec.decodeFromString<TaskPlan>("""
        {"id":"plan","state":"open","tasks":[{},{}],"start":{"reason":"owner_step","overlaps":[
          {"task_index":0,"certainty":"suspected","todo_id":"research"},
          {"task_index":1,"certainty":"suspected","todo_id":"research"}
        ]}}
    """.trimIndent())

    @Test fun independentDecisionsRetainOriginalIndices() {
        val initial = PlanOverlapReview(plan)
        assertTrue(initial.active.isEmpty())
        assertEquals(listOf(0, 1), initial.selection.skipIndices)
        val mixed = initial.setAllowed(1, true)
        assertEquals(PlanOverlapSelection(listOf(0), listOf(1)), mixed.selection)
        assertEquals(listOf(1), mixed.active)
        val all = mixed.setAllowed(0, true)
        assertEquals(PlanOverlapSelection(allowOverlapIndices = listOf(0, 1)), all.selection)
        assertEquals(initial.selection, all.setAllowed(1, false).setAllowed(0, false).selection)
    }

    @Test fun unknownCertaintyRequiresAChoiceOnBothPreviewAndRefusal() {
        val initial = PlanOverlapReview(JsonCodec.decodeFromString<TaskPlan>("""
            {"id":"plan","state":"open","tasks":[{}],"start":{"overlaps":[{"task_index":0,"certainty":"future"}]}}
        """.trimIndent()))
        assertTrue(initial.active.isEmpty())
        assertTrue(initial.canChoose(0))
        val allowed = initial.setAllowed(0, true)
        assertEquals(listOf(0), allowed.selection.allowOverlapIndices)
        val refusal = object : Exception(), HubCodedFailure {
            override val status = 409
            override val code = "plan_overlap"
            override val rawBody = """{"conflicts":[{"task_index":0,"certainty":"newer"}]}"""
        }
        val refreshed = requireNotNull(allowed.afterRefusal(refusal))
        assertTrue(refreshed.matches[0]?.certainty is PlanOverlapCertainty.Unknown)
        assertEquals(PlanOverlapSelection(skipIndices = listOf(0)), refreshed.selection)
        assertTrue(refreshed.canChoose(0))
    }

    @Test fun hardIdentityIsNotOverridableByConsentOrEdits() {
        val findings = requireNotNull(plan.start?.overlaps)
        val hard = findings[0].copy(hardIdentity = true)
        val review = PlanOverlapReview(plan, listOf(hard, findings[1]), allowed = setOf(0, 1), edited = setOf(0))
        assertEquals(PlanOverlapSelection(listOf(0), listOf(1)), review.selection)
        assertFalse(review.canChoose(0))
        assertSame(review, review.setAllowed(0, true))
        val refusal = object : Exception(), HubCodedFailure {
            override val status = 409
            override val code = "plan_overlap"
            override val rawBody = """{"conflicts":[{"task_index":0,"certainty":"suspected","hard_identity":true}]}"""
        }
        val fresh = requireNotNull(PlanOverlapReview(plan).setAllowed(0, true).afterRefusal(refusal))
        assertFalse(fresh.canChoose(0))
        assertTrue(fresh.selection.allowOverlapIndices.isEmpty())
    }

    @Test fun confirmedSettledAndAlreadyStartedRowsCannotBeOverridden() {
        val partial = plan.copy(state = "started", tasks = listOf(
            PlanTask(todoId = "existing"), PlanTask(permissionDeferred = true),
            PlanTask(skipped = true), PlanTask(coveredBy = PlanTaskCoveredBy()), PlanTask(permissionDeferred = true),
        ))
        val findings = (-1..5).map { PlanTaskOverlap(it, if (it == 1) PlanOverlapCertainty.Confirmed else PlanOverlapCertainty.Suspected) }
        val review = PlanOverlapReview(partial, findings, (-1..5).toSet())
        assertEquals(listOf(4), review.active)
        assertEquals(PlanOverlapSelection(listOf(1), listOf(4)), review.selection)
        assertSame(review, review.setAllowed(1, true))
    }

    @Test fun refusalUsesFreshFindingsWithoutCommittingAttemptedEditsOrReplayingConsent() {
        val attempted = PlanOverlapReview(plan).setAllowed(0, true).setAllowed(1, true)
        val refusal = object : Exception(), HubCodedFailure {
            override val status = 409
            override val code = "plan_overlap"
            override val rawBody = """
                {"conflicts":[{"task_index":0,"certainty":"suspected","todo_id":"new"}],
                 "plan":{"id":"plan","tasks":[{"skipped":true},{}],"start":{"reason":"owner_step",
                         "overlaps":[{"task_index":1,"certainty":"confirmed"}]}}}
            """.trimIndent()
        }
        val fresh = requireNotNull(attempted.afterRefusal(refusal))
        assertEquals("new", fresh.matches[0]?.todoId?.raw)
        assertTrue(fresh.canChoose(0))
        assertFalse(fresh.canChoose(1))
        assertEquals(PlanOverlapSelection(skipIndices = listOf(0, 1)), fresh.selection)
        assertNull(attempted.afterRefusal(IllegalStateException()))
    }
}
