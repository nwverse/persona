package persona.core.domain.tasks

import persona.core.contracts.JsonCodec
import persona.core.contracts.PlanOverlapResponse
import persona.core.contracts.PlanOverlapSelection
import persona.core.contracts.TaskPlan
import persona.core.contracts.api.hubCodedFailure
import persona.core.contracts.generated.PlanOverlapCertainty
import persona.core.contracts.generated.PlanTaskOverlap

/** Decisions belong to one displayed plan. Never renumber tasks after removing settled or deferred rows. */
class PlanOverlapReview(
    private val plan: TaskPlan,
    findings: List<PlanTaskOverlap> = plan.start?.overlaps.orEmpty(),
    allowed: Set<Int> = emptySet(),
    private val edited: Set<Int> = emptySet(),
) {
    private val pending = plan.tasks.indices.filter { i ->
        val task = plan.tasks[i]
        (plan.state == "open" || task.permissionDeferred == true) && task.skipped != true && task.coveredBy == null
    }
    val matches = findings.filter { it.taskIndex in pending }.associateBy { it.taskIndex }
    // The wire contract treats unknown certainty values as suspected.
    fun canChoose(index: Int): Boolean = matches[index]?.let {
        it.certainty != PlanOverlapCertainty.Confirmed && it.hardIdentity != true
    } ?: false

    private val allow = pending.filter { it in allowed && canChoose(it) }
    // Recheck a changed task against the hub without treating the edit as owner consent.
    private val skip = pending.filter { it in matches && it !in allow && !(it in edited && canChoose(it)) }
    val selection = PlanOverlapSelection(skip, allow)
    val active = pending - selection.skipIndices.toSet()

    fun setAllowed(index: Int, separate: Boolean): PlanOverlapReview {
        if (!canChoose(index)) return this
        val next = if (separate) allow.toSet() + index else allow.toSet() - index
        return PlanOverlapReview(plan, matches.values.toList(), next, edited - index)
    }

    /** A background scan can change the title or state without changing the task the owner reviewed. */
    fun refreshed(findings: List<PlanTaskOverlap>): PlanOverlapReview {
        val incoming = findings.associateBy { it.taskIndex }
        val unchanged = matches.keys.filterTo(mutableSetOf()) { index ->
            val old = matches.getValue(index)
            val new = incoming[index] ?: return@filterTo false
            old == new || (old.certainty == new.certainty && old.hardIdentity == new.hardIdentity && old.todoId == new.todoId &&
                (!old.todoId?.raw.isNullOrBlank() || (!old.todoUrl.isNullOrBlank() && old.todoUrl == new.todoUrl)))
        }
        return PlanOverlapReview(plan, findings, allow.intersect(unchanged), edited.intersect(unchanged))
    }

    /** A rejected attempt can include unsaved edits. Read only its findings and require fresh consent. */
    fun afterRefusal(error: Throwable): PlanOverlapReview? {
        val failure = hubCodedFailure(error)?.takeIf { it.status == 409 && it.code == "plan_overlap" } ?: return null
        val response = failure.rawBody?.let { runCatching { JsonCodec.decodeFromString<PlanOverlapResponse>(it) }.getOrNull() }
        val refreshed = response?.plan?.takeIf { it.id == plan.id }?.start?.overlaps.orEmpty()
        val conflicts = response?.conflicts.orEmpty()
        val findings = matches.values + conflicts + refreshed + conflicts.filter { it.hardIdentity == true }
        return PlanOverlapReview(plan, findings)
    }
}
