package persona.core.data

import java.time.ZoneId
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.put
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoPRStatus
import persona.core.contracts.Workflow
import persona.core.contracts.generated.TodoSummary

// Even the related-keys operation requires a complete task identity and both timestamps.
internal fun Todo.hasTaskIdentity() = id.isNotBlank() && !createdAt.isNullOrBlank() && !updatedAt.isNullOrBlank()

/** Only the worker walks the published lists. Never reconstruct a missing active run as a stopped one. */
internal fun comparableTasks(todos: List<Todo>, sessions: Collection<Session>, cards: List<Interaction> = emptyList(),
    plans: Collection<TaskPlan> = emptyList(), feedSize: Int = 0): Boolean {
    var records = todos.size.toLong() + sessions.size + cards.size + plans.size + feedSize
    val manager = if (sessions.isEmpty()) todos.firstOrNull()?.manager.orEmpty() else sessions.first().manager.orEmpty()
    val namespace = sessions.firstOrNull()?.let { GroupKeys.namespaceOf(it.machineId) }
    val keys = sessions.mapTo(HashSet()) { it.key }
    if (keys.size != sessions.size) return false
    for (s in sessions) {
        records += s.subagents.orEmpty().size.toLong() + s.background.orEmpty().size + s.workflows.orEmpty().size
        if (records > MAX_PROJECTION_RECORDS || s.manager.orEmpty() != manager || GroupKeys.namespaceOf(s.machineId) != namespace ||
            s.updatedAt == null || s.foldedUnderKey?.let { it !in keys } == true) return false
    }
    for (t in todos) {
        records += t.agents.size.toLong() + t.after.size + t.supervision?.reviews.orEmpty().size + t.otherPrs.orEmpty().size
        if (records > MAX_PROJECTION_RECORDS || t.manager.orEmpty() != manager || !t.hasTaskIdentity() ||
            t.agents.any { it.releasedAt == null && it.startError.isNullOrEmpty() && it.key !in keys }) return false
    }
    for (p in plans) {
        records += p.tasks.size
        if (records > MAX_PROJECTION_RECORDS || p.createdAt == null) return false
    }
    return cards.none { (it.manager ?: manager) != manager || it.sessionKey !in keys || it.homeKey !in keys || it.createdAt == null }
}

// Both readers accept additive record fields. Keep only their inputs, not transcript, arguments, notes or images.
internal fun taskRecord(t: Todo, zone: ZoneId) = buildJsonObject {
    put("id", t.id)
    put("title", t.title) // Related-work identity uses the title, including issue references.
    put("created_at", t.createdAt)
    put("updated_at", t.updatedAt)
    put("restored_at", t.restoredAt)
    put("reopened_at", t.reopenedAt)
    put("seen_at", t.seenAt)
    put("done_at", t.doneAt)
    put("done_by", t.doneBy)
    put("cancelled_at", t.cancelledAt)
    put("someday_until", t.somedayUntil)
    // Resolve a day-only due date in Kotlin's zone rather than silently interpreting it in UTC.
    put("due_at", t.dueAt ?: t.dueBy(zone)?.toString())
    put("origin", t.origin)
    put("direction_id", t.directionId)
    put("effective_direction_id", t.effectiveDirectionId)
    put("plan_id", t.planId)
    put("part_of", t.partOf)
    put("after", Json.encodeToJsonElement(t.after))
    put("kind", t.kind)
    put("item_type", t.itemType)
    put("phase", t.phase?.raw)
    put("quiet", t.quiet)
    if (!t.startError.isNullOrEmpty()) put("start_error", "present")
    put("failed_start_superseded", t.failedStartSuperseded)
    put("agents", JsonArray(t.agents.map { a -> buildJsonObject {
        put("machine_id", a.machineId)
        put("session_id", a.sessionId)
        put("released_at", a.releasedAt)
        put("dismissed_at", a.dismissedAt)
        if (!a.startError.isNullOrEmpty()) put("start_error", "present")
    } }))
    t.view?.let { view ->
        // Use the generated wire names without copying display lines or owner questions into the replay.
        put("view", JsonCodec.encodeToJsonElement(TodoSummary(
            phase = view.phase, section = view.section, reason = view.reason, canWait = view.canWait,
        )))
    }
    t.wait?.let { put("wait", buildJsonObject { put("kind", it.kind.raw) }) }
    t.ask?.let { ask -> put("ask", buildJsonObject {
        put("outcome", ask.outcome)
        put("verdict", ask.verdict)
        put("asked_at", ask.askedAt.ifEmpty { null })
        put("for_briefing", ask.forBriefing)
        if (!ask.question.isNullOrEmpty()) put("question", "present")
        if (!ask.options.isNullOrEmpty()) put("options", JsonArray(listOf(JsonPrimitive(true))))
    }) }
    t.decisionReview?.let { review -> put("decision_review", buildJsonObject { put("dismissal_id", review.dismissalId) }) }
    if (t.decisionLater != null) put("decision_later", buildJsonObject {})
    t.supervision?.let { sup -> put("supervision", buildJsonObject {
        put("supervisor", sup.supervisor)
        put("state", sup.state)
        put("updated_at", sup.updatedAt)
        put("pending_since", sup.pendingSince)
        sup.progress?.at?.let { put("progress", buildJsonObject { put("at", it) }) }
        put("reviews", JsonArray(sup.reviews.map { review -> buildJsonObject {
            put("at", review.at)
            put("verdict", review.verdict)
        } }))
    }) }
    t.delivery?.let { put("delivery", JsonCodec.encodeToJsonElement(it)) }
    put("pr_url", t.prUrl)
    t.prStatus?.let { put("pr_status", pr(it)) }
    t.otherPrs?.let { put("other_prs", JsonArray(it.map(::pr))) }
}

private fun pr(status: TodoPRStatus) = buildJsonObject {
    put("url", status.url)
    put("state", status.state)
    put("draft", status.draft)
    put("checked_at", status.checkedAt)
}

private fun workflow(run: Workflow) = buildJsonObject {
    put("running", run.running)
    put("phase", run.phase)
    put("started_at", run.startedAt)
    put("agents_started", run.agentsStarted)
    put("agents_done", run.agentsDone)
}

internal fun taskSession(s: Session) = buildJsonObject {
    put("machine_id", s.machineId)
    put("session_id", s.sessionId)
    put("updated_at", s.updatedAt)
    put("state_since", s.stateSince)
    put("state", if (s.view == null) s.state else s.agentState.wire)
    put("status", s.status)
    s.view?.let { put("view", JsonCodec.encodeToJsonElement(it)) }
    put("assistant", s.assistant)
    put("starting", s.starting)
    put("is_subagent", s.isSubagent)
    put("awaits_reply", s.awaitsReply)
    put("folded_under", s.foldedUnder)
    put("folded_under_machine_id", s.foldedUnderMachineId)
    put("pending_interactions", s.pendingInteractions)
    s.todo?.let { put("todo", buildJsonObject { put("id", it.id) }) }
    if (!s.startError.isNullOrEmpty()) put("start_error", "present")
    put("turn_error", s.turnError) // Both readers check the legacy text for a permanent failure.
    put("turn_error_kind", s.turnErrorKind)
    put("turn_error_code", s.turnErrorCode)
    put("turn_error_resets_at", s.turnErrorResetsAt)
    s.work?.let { work -> put("work", buildJsonObject {
        put("phase", work.phase)
        put("on", work.on)
        put("deferred", work.deferred)
        put("resets_at", work.resetsAt)
        put("wake_at", work.wakeAt)
        if (!work.wait.isNullOrEmpty()) put("wait", "present")
        if (work.closeout != null) put("closeout", buildJsonObject {})
    }) }
    put("waiting", s.waiting)
    put("background_working", s.backgroundWorking)
    put("background_waiting", s.backgroundWaiting)
    put("background_tasks_count", s.backgroundTasksCount)
    put("background_count", s.backgroundCountHint)
    put("running_subagents", s.runningSubagents)
    put("running_workflows", s.runningWorkflowsCount)
    s.workflowProgress?.let { put("workflow_progress", workflow(it)) }
    s.workflows?.let { put("workflows", JsonArray(it.map(::workflow))) }
    s.children?.let { put("children", JsonCodec.encodeToJsonElement(it)) }
    s.subagents?.let { put("subagents", JsonArray(it.map { a -> buildJsonObject { put("running", a.running) } })) }
    s.background?.let { put("background", JsonArray(it.map { b -> buildJsonObject {
        put("kind", b.kind)
        put("daemon", b.daemon)
    } })) }
}
