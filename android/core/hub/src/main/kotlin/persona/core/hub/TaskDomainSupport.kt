package persona.core.hub

import java.time.Instant
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.booleanOrNull
import persona.core.contracts.JsonCodec
import persona.core.contracts.Supervision
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.parseTime
import persona.core.contracts.generated.CoreTaskIdle
import persona.core.contracts.generated.CoreTaskIdleReason
import persona.core.contracts.generated.CoreTaskNeeds
import persona.core.contracts.generated.CoreTaskNeedsKind
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.CoreTaskPriority
import persona.core.contracts.generated.CoreTaskWorking
import persona.core.contracts.generated.CoreTaskWorkingReason
import persona.core.contracts.generated.OwnerAsk
import persona.core.contracts.generated.RolePipelineSummary
import persona.core.contracts.generated.TodoBoardDue
import persona.core.contracts.generated.TodoBoardDueGroup
import persona.core.contracts.generated.TodoBoardDueKey
import persona.core.contracts.generated.TodoCounts
import persona.core.contracts.generated.TodoCountsSections
import persona.core.contracts.generated.TodoLineKey
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary
import persona.core.contracts.generated.TodoID

/** A page from `GET /api/v1/tasks`; only the scalar fields the shared Android row can safely consume. */
@Serializable
internal data class CoreTaskPageWire(
    val tasks: List<CoreTaskRowWire> = emptyList(),
    val counts: CoreTaskCountsWire? = null,
    @SerialName("next_cursor") val nextCursor: String? = null,
)

/** Core detail and Personal item envelopes kept as objects until their domain-specific decode/merge. */
@Serializable
internal data class DomainItemEnvelope(
    val task: JsonObject? = null,
    val item: JsonObject? = null,
    val todo: JsonObject? = null,
)

@Serializable
internal data class CoreTaskCountsWire(
    val open: Int = 0,
    val closed: Int = 0,
    @SerialName("needs_you") val needsYou: Int = 0,
)

/** What a needs_you summary says the owner must decide: the most urgent ask's kind and when it began (#38669). */
@Serializable
internal data class CoreTaskNeedsWire(
    val kind: String? = null,
    val since: String? = null,
)

/**
 * The deliberately narrow Core TaskSummary projection. Nested task state is not decoded here: a list response must
 * never replace the rich agents, supervision, asks or checks already known for the same row.
 */
@Serializable
internal data class CoreTaskRowWire(
    val id: String,
    /** Parent task id on a subtask; a step task's row names the parent whose view lists its `step:` asks. */
    @SerialName("part_of") val partOf: String? = null,
    val manager: String? = null,
    val title: String = "",
    val phase: CoreTaskPhase = CoreTaskPhase.Idle,
    @SerialName("created_at") val createdAt: String? = null,
    @SerialName("updated_at") val updatedAt: String? = null,
    @SerialName("done_at") val doneAt: String? = null,
    @SerialName("done_by") val doneBy: String? = null,
    @SerialName("done_reason") val doneReason: String? = null,
    @SerialName("seen_at") val seenAt: String? = null,
    @SerialName("cancelled_at") val cancelledAt: String? = null,
    @SerialName("cancelled_reason") val cancelledReason: String? = null,
    @SerialName("due_at") val dueAt: String? = null,
    val project: String? = null,
    val quiet: Boolean = false,
    @SerialName("ask_pending") val askPending: Boolean? = null,
    val priority: CoreTaskPriority? = null,
    @SerialName("direction_id") val directionId: String? = null,
    @SerialName("effective_direction_id") val effectiveDirectionId: String? = null,
    val idle: CoreTaskIdle? = null,
    val needs: CoreTaskNeedsWire? = null,
    /** Server-owned decision freshness group (`current` or `recheck`); absent from older hubs. */
    val freshness: String? = null,
    /** Authoritative superseded state for an uncancelled failed-start row; absent when not start-failed. */
    @SerialName("failed_start_superseded") val failedStartSuperseded: Boolean? = null,
    /** The conversation that started the task, when it has one; absent from older managers. */
    val origin: String? = null,
    /** The conversation supervising the task, when one is set; absent from older managers. */
    val supervisor: String? = null,
    /** Why a working task is working; needed to fold a supervisor's review round without a detail read. */
    val working: CoreTaskWorking? = null,
    /** Compact role-orchestration pipeline summary (`role_pipeline`); null when absent or from older hubs. */
    @SerialName("role_pipeline") val rolePipeline: RolePipelineSummary? = null,
)

internal fun CoreTaskRowWire.phaseValue(): TodoPhase = when (phase) {
    CoreTaskPhase.NeedsYou -> TodoPhase.NeedsYou
    CoreTaskPhase.Working -> TodoPhase.Working
    CoreTaskPhase.Waiting -> TodoPhase.Waiting
    CoreTaskPhase.PendingReview -> TodoPhase.Ready
    CoreTaskPhase.Done, CoreTaskPhase.Cancelled -> TodoPhase.Done
    CoreTaskPhase.Idle -> TodoPhase.Todo
    is CoreTaskPhase.Unknown -> TodoPhase.Unknown(phase.raw)
}

internal fun CoreTaskRowWire.sectionValue(previous: Todo?): TodoListSection {
    val phase = phaseValue()
    val wasClosed = previous?.let { it.isDone || it.isCancelled || it.view?.phase == TodoPhase.Done }
    val canWait = previous?.view?.section == TodoListSection.CanWait || previous?.ask?.forBriefing == true
    return when (phase) {
        TodoPhase.NeedsYou -> if (canWait) TodoListSection.CanWait else TodoListSection.NeedsYou
        TodoPhase.Working -> TodoListSection.Working
        TodoPhase.Waiting -> TodoListSection.Waiting
        TodoPhase.Ready -> TodoListSection.JustFinished
        TodoPhase.Done -> when {
            this.phase == CoreTaskPhase.Cancelled || cancelledAt != null || failedStartSuperseded == true ||
                previous?.isCancelled == true && wasClosed == true ->
                TodoListSection.Done
            wasClosed == false -> TodoListSection.JustFinished
            previous?.view?.section == TodoListSection.JustFinished -> TodoListSection.JustFinished
            else -> TodoListSection.Done
        }
        else -> if (previous?.somedayUntil.isNullOrBlank()) TodoListSection.Todo else TodoListSection.Someday
    }
}

/** Whether this summary row waits on the owner and should be prioritized for bounded detail enrichment. */
internal fun CoreTaskRowWire.isOwnerWaiting(): Boolean =
    phase == CoreTaskPhase.NeedsYou || phase == CoreTaskPhase.PendingReview || askPending == true

/** [detailed]: the detail of [previous] has been read before, at any revision. */
internal fun CoreTaskRowWire.needsBoundedDetail(previous: Todo?, detailed: Boolean = false): Boolean {
    if (askPending == true && previous?.ask == null) return true
    if (askPending == true && previous?.ask?.isStaleDecisionFor(phase, needs, previous.view?.asks) == true) return true
    // A leading non-decision ask (for example an Agent's run question) keeps the summary's `needs.since` on that ask,
    // so it cannot prove which round a secondary decision ask is on: the cached decision only validates itself against
    // its own cached view asks. Keep confirming that round through the bounded detail read while `ask_pending` stays
    // true, decoupled from the narrow-summary stale-decision check that may keep the cached ask during a 503.
    if (phase == CoreTaskPhase.NeedsYou && askPending == true &&
        previous?.ask?.isDecisionOrBlocked() == true &&
        needs?.kind != null && needs.kind != "decision"
    ) return true
    if (phase == CoreTaskPhase.PendingReview && previous?.ask?.isDecisionOrBlocked() == true) return true
    // Undo leaves updated_at alone. Older summaries also omit seen_at, so confirm a disappearing mark
    // against the detail before clearing it, within the existing limit on detail reads.
    if (seenAt == null && previous?.seenAt != null) return true
    if (previous == null) return false
    if (previous.updatedAt == updatedAt) {
        // Supervision reviews and later decision rounds replace the open ask without bumping todos.updated_at
        // (#42750), so an equal timestamp must still refresh when the waiting state moved. An unchanged waiting
        // state keeps the cached detail and its dedup.
        return waitingStateAdvanced(previous)
    }
    // A changed rich row can have changed dependencies, images, plan fields or delivery state that TaskSummary does
    // not carry. Refresh a small bounded number below instead of replacing those fields with empty defaults.
    // A working task that changed while its row is still narrow is one an Agent is bound to and nobody has read yet.
    return detailed || phase == CoreTaskPhase.Working || !previous.startError.isNullOrBlank() ||
        previous.agents.isNotEmpty() || previous.supervision != null ||
        previous.delivery != null || previous.check != null || previous.after.isNotEmpty() || previous.images.isNotEmpty()
}

/**
 * Whether the summary's waiting state is a new round the cached [previous] detail does not hold yet. The server keeps
 * `updated_at` frozen across a supervision review and subsequent asks, but moves `phase`, `ask_pending` and
 * `needs.since`; the latter is the open ask's `asked_at` (#42750).
 */
private fun CoreTaskRowWire.waitingStateAdvanced(previous: Todo): Boolean {
    val needsSince = needs?.since
    val heldDecisionRound = needs?.kind == "decision" &&
        previous.ask?.isDecisionOrBlocked() == true &&
        previous.view?.asks.hasSameRoundDecision(previous.ask) &&
        (needsSince == null || previous.ask?.askedAt?.let { sameIsoInstant(needsSince, it) } == true)
    // A decision freshness group can move between current and recheck while updated_at, phase and needs.since stay
    // frozen (a clock boundary, not a task edit), so confirm the change with a bounded detail read.
    if (freshness != null && freshness != previous.freshness) return true
    // Go omits ask_pending=false, needs=nil and freshness="" from a Core summary. When the cached Core row carried
    // any of them, their absence is the server withdrawing them (for example an aged decision becoming a no-ask
    // needs_you interruption), so read one bounded detail to clear the stale rich ask state. Rows that never
    // carried them keep the dedup.
    if (previous.freshness != null && freshness == null) return true
    if (previous.needs != null && needs == null &&
        (previous.askPending != null || previous.freshness != null)
    ) return true
    if (previous.askPending == true && askPending != true && !heldDecisionRound) return true
    if (previous.ask != null && askPending != true && !heldDecisionRound &&
        (previous.askPending != null || previous.freshness != null)
    ) return true
    // `ask_pending` is omitempty on the server wire: outside NeedsYou, omission means no open ask while updated_at
    // stayed frozen (NeedsYou preserves omission for pre-ask_pending hubs).
    val effectiveAskPending = askPending ?: if (phase == CoreTaskPhase.NeedsYou) previous.askPending else false
    if (effectiveAskPending == false && previous.ask != null && !heldDecisionRound) return true
    if (previous.phase != null && previous.phase != this.phase) return true
    val previousPhase = previous.view?.phase
    if (previousPhase != null && previousPhase != phaseValue()) return true
    if (this.phase == CoreTaskPhase.PendingReview && previous.supervision?.state != "user_check") return true

    val needs = needs ?: return false
    // A modern hub returning after an older-hub withdrawal (cached asks and view.since cleared) or a modern no-ask
    // interruption must read one bounded detail even when the leading need carries no timestamp. The merged row then
    // records needs, so the identical poll dedupes.
    if (previous.needs == null && previous.ask == null && previous.view?.asks.isNullOrEmpty()) return true
    val since = needs.since?.let(::parseTime)
    if (since != null) {
        // Only confirmed timestamps count: a needs.since copied by a narrow poll before its detail read succeeded is
        // not evidence that the cached asks belong to that round.
        val knownSince = listOfNotNull(
            previous.ask?.askedAt?.let(::parseTime),
            previous.view?.since?.let(::parseTime),
        )
        if (knownSince.isEmpty() || since.isAfter(knownSince.max())) return true
    }
    val previousKind = previous.needs?.kind?.raw ?: previous.view?.asks?.firstOrNull()?.kind
    if (needs.kind != null && previousKind != null && needs.kind != previousKind) return true
    return false
}

private fun TodoAsk.isBlockedDelivery(): Boolean =
    delivery == "blocked" && !chosen.isNullOrBlank()

private fun TodoAsk.isDecisionOrBlocked(): Boolean =
    outcome == "decide" || isBlockedDelivery()

private fun OwnerAsk.isStepAsk(): Boolean = id.startsWith("step:")

private fun OwnerAsk.isRetryAsk(): Boolean =
    kind == "retry" || id.startsWith("todo:retry@") || id.contains("/todo:retry@")

private fun OwnerAsk.isTaskDecisionLike(): Boolean =
    !isStepAsk() && (
        (delivery == "blocked" && !chosen.isNullOrBlank()) ||
            id.startsWith("todo:decision@") ||
            (home == "todo" && kind == "decision")
        )

private fun OwnerAsk.isViewLevelAsk(): Boolean = isStepAsk() || isRetryAsk() || home != "todo"

private fun OwnerAsk.isParentTaskAsk(): Boolean =
    !isStepAsk() && !isRetryAsk() && (home == "todo" || isTaskDecisionLike())

private fun OwnerAsk.isParentRunAsk(): Boolean = isViewLevelAsk() && !isStepAsk() && !isRetryAsk()

/** The round or run timestamp an ask carries: its round when present, else the `@<time>` suffix of its id. */
private fun OwnerAsk.askTimestamp(): Instant? =
    (round?.takeIf(String::isNotBlank) ?: id.substringAfterLast('@', "").takeIf(String::isNotBlank))
        ?.let(::parseTime)

/**
 * The current Core projection of one step task: a task whose `part_of` names the parent whose cached `view.asks`
 * carries `step:<stepId>/...` entries. The parent's Core detail has no step list (`server/internal/assistant/
 * task_read_detail.go` embeds only `TaskSummary` plus the parent's own ask), while `GET /api/v1/tasks` returns every
 * step as its own summary row with `part_of`, `phase`, `needs` and `ask_pending`; so a step ask is reconciled by step
 * id and round against that step task's own authoritative state instead of being kept for the whole Needs-you phase.
 *
 * [modernObserved] is true once this step task has carried the additive `needs` or `ask_pending` fields (now or on an
 * earlier read). Older hubs omit both even while an ask is open, so until then an omission is unknown, not a
 * withdrawal, and cached step asks stay (rolling-upgrade contract).
 */
internal data class CoreStepAskAuthority(
    val parentId: String? = null,
    val phase: CoreTaskPhase,
    val needsKind: String? = null,
    val needsSince: String? = null,
    val askPending: Boolean? = null,
    val askedAt: String? = null,
    val idleReason: CoreTaskIdleReason? = null,
    val idleSince: String? = null,
    val doneAt: String? = null,
    val cancelledAt: String? = null,
    val failedStartSuperseded: Boolean? = null,
    val modernObserved: Boolean = false,
    /**
     * Whether the channel that produced this authority can attest an omitted `part_of` (#39005). A non-empty
     * `part_of` is always authoritative. An omitted `part_of` proves no parent only once the current Core list
     * response from that manager carried `part_of` or Core list `seen_at`, or the manager's direct detail route
     * carried a non-empty `part_of`; older managers never send either and an older hub's federation merged list drops
     * them from every row, so a missing `part_of` there proves nothing
     * (`docs/protocol/rolling-upgrade-compatibility.md`, "When the owner last looked and whose subtask a task is
     * (#39005)").
     */
    val partOfAuthoritative: Boolean = true,
) {
    val modern: Boolean get() = modernObserved || needsKind != null || askPending != null

    /**
     * Whether the step task is an active initial failed start. The server keeps the stored `done_at` on the Core wire
     * for active failed starts (`server/internal/assistant/task/projection/summary.go:141-153`) and marks them
     * `failed_start_superseded:false`, so a non-null [doneAt] alone is not terminal. An older hub omits `needs` and
     * `failed_start_superseded`; a `NeedsYou` row carrying `done_at` from such a hub is still an active failed start
     * (a closed row carries the `Done`/`Cancelled` phase instead).
     */
    fun isActiveFailedStart(): Boolean =
        phase != CoreTaskPhase.Done && phase != CoreTaskPhase.Cancelled && cancelledAt == null &&
            failedStartSuperseded != true && (
                failedStartSuperseded == false ||
                    (phase == CoreTaskPhase.Idle && idleReason == CoreTaskIdleReason.StartFailed) ||
                    (phase == CoreTaskPhase.NeedsYou && needsKind == "retry") ||
                    (phase == CoreTaskPhase.NeedsYou && !modern && doneAt != null)
                )
}

private data class StepOwnership(val parentId: String?, val authoritative: Boolean)

/**
 * Resolves a step authority's parent fields from the row's `part_of`, whether the current channel can attest an
 * omitted `part_of` (#39005), and the previously known parent. A missing `part_of` on a channel that never observed
 * #39005 keeps the known/previous parent instead of treating the omission as a promotion or top-level task.
 */
private fun resolveStepOwnership(
    rowPartOf: String?,
    channelPartOfAuthoritative: Boolean,
    prior: CoreStepAskAuthority?,
    known: Todo?,
): StepOwnership {
    if (rowPartOf != null) return StepOwnership(rowPartOf, authoritative = true)
    if (channelPartOfAuthoritative) return StepOwnership(null, authoritative = true)
    if (prior != null && prior.parentId != null) return StepOwnership(prior.parentId, prior.partOfAuthoritative)
    if (prior != null && prior.partOfAuthoritative) return StepOwnership(null, authoritative = true)
    val knownParent = known?.partOf?.trim()?.takeIf { it.isNotEmpty() }
    if (knownParent != null) return StepOwnership(knownParent, authoritative = true)
    return StepOwnership(null, authoritative = false)
}

/** Builds the step authority from a Core summary row of the step task and its previously merged state. */
internal fun CoreTaskRowWire.stepAskAuthority(
    previous: Todo? = null,
    askedAt: String? = null,
    modernObserved: Boolean = false,
    partOfAuthoritative: Boolean = true,
    prior: CoreStepAskAuthority? = null,
): CoreStepAskAuthority {
    val ownership = resolveStepOwnership(
        rowPartOf = partOf?.trim()?.takeIf { it.isNotEmpty() },
        channelPartOfAuthoritative = partOfAuthoritative,
        prior = prior,
        known = previous,
    )
    return CoreStepAskAuthority(
        parentId = ownership.parentId,
        phase = phase,
        needsKind = needs?.kind?.takeIf { it.isNotBlank() },
        needsSince = needs?.since,
        askPending = askPending,
        askedAt = askedAt,
        idleReason = idle?.reason,
        idleSince = idle?.since,
        doneAt = doneAt,
        cancelledAt = cancelledAt,
        failedStartSuperseded = failedStartSuperseded,
        modernObserved = modernObserved || previous?.needs != null || previous?.askPending == true,
        partOfAuthoritative = ownership.authoritative,
    )
}

/** Builds the step authority from a step task's merged Core row (for detail folds outside the list snapshot). */
internal fun Todo.stepAskAuthority(
    askedAt: String? = null,
    idleReason: CoreTaskIdleReason? = null,
    idleSince: String? = null,
    modernObserved: Boolean = false,
    partOfAuthoritative: Boolean = true,
    prior: CoreStepAskAuthority? = null,
): CoreStepAskAuthority? {
    val corePhase = phase ?: return null
    val ownership = resolveStepOwnership(
        rowPartOf = partOf?.trim()?.takeIf { it.isNotEmpty() },
        channelPartOfAuthoritative = partOfAuthoritative,
        prior = prior,
        known = this,
    )
    return CoreStepAskAuthority(
        parentId = ownership.parentId,
        phase = corePhase,
        needsKind = needs?.kind?.raw?.takeIf { it.isNotBlank() },
        needsSince = needs?.since,
        askPending = askPending,
        askedAt = askedAt ?: ask?.askedAt,
        idleReason = idleReason,
        idleSince = idleSince,
        doneAt = doneAt,
        cancelledAt = cancelledAt,
        failedStartSuperseded = failedStartSuperseded,
        modernObserved = modernObserved || needs != null || askPending == true,
        partOfAuthoritative = ownership.authoritative,
    )
}

/** Whether this merged Core row is an active failed start (see [CoreStepAskAuthority.isActiveFailedStart]). */
internal fun Todo.isActiveFailedStartRow(): Boolean {
    val corePhase = phase ?: return false
    return CoreStepAskAuthority(
        parentId = partOf?.trim()?.takeIf { it.isNotEmpty() },
        phase = corePhase,
        needsKind = needs?.kind?.raw?.takeIf { it.isNotBlank() },
        askPending = askPending,
        doneAt = doneAt,
        cancelledAt = cancelledAt,
        failedStartSuperseded = failedStartSuperseded,
        modernObserved = needs != null || askPending != null,
    ).isActiveFailedStart()
}

/** Whether [candidate] is an older revision than [current], matching `HttpTasksApi.isOlderTodoRevision`. */
internal fun isOlderTodoTimestamp(candidate: String?, current: String?): Boolean {
    val cur = current?.trim().orEmpty()
    if (cur.isEmpty()) return false
    val cand = candidate?.trim().orEmpty()
    if (cand.isEmpty()) return true
    if (cand == cur) return false
    val candInstant = parseTime(cand)
    val curInstant = parseTime(cur)
    return if (candInstant != null && curInstant != null) {
        candInstant.isBefore(curInstant)
    } else {
        cand < cur
    }
}

private fun sameRoundInstant(a: String?, b: String?): Boolean {
    if (a.isNullOrBlank() || b.isNullOrBlank()) return false
    if (a == b) return true
    val left = parseTime(a) ?: return false
    val right = parseTime(b) ?: return false
    return left == right
}

/** Carries a step detail's asked_at only while the list row still describes the same ask round. */
internal fun carriedStepAskedAt(row: CoreTaskRowWire, prior: CoreStepAskAuthority?): String? {
    val askedAt = prior?.askedAt?.takeIf { it.isNotBlank() } ?: return null
    val needsSince = row.needs?.since?.takeIf { it.isNotBlank() }
    if (needsSince != null) return askedAt.takeIf { sameRoundInstant(it, needsSince) }
    if (row.phase == CoreTaskPhase.PendingReview && row.askPending != false &&
        prior?.phase == CoreTaskPhase.PendingReview
    ) {
        return askedAt
    }
    return null
}

internal data class StepAskAuthorityUpdate(
    val authority: CoreStepAskAuthority,
    val version: Long,
)

/**
 * Resolves the step authority a Core list row contributes to the step-state cache. A cached [known] step row strictly
 * newer than the list [row], or a prior authority committed by a detail read since the previous snapshot
 * ([movedSinceSnapshot] with [priorVersion] >= [version]), wins so an older snapshot never overwrites newer step
 * state. A 304-reused active page ([fresh] false) keeps an existing authority. Null means the cache entry stays.
 */
internal fun resolveStepAskAuthority(
    row: CoreTaskRowWire,
    known: Todo?,
    prior: CoreStepAskAuthority?,
    fresh: Boolean,
    movedSinceSnapshot: Boolean,
    version: Long,
    priorVersion: Long,
    modernObserved: Boolean,
    stepReferenced: Boolean = false,
    partOfAuthoritative: Boolean = true,
): StepAskAuthorityUpdate? {
    val tracked = prior != null || known?.partOf?.isNotBlank() == true
    if (row.partOf.isNullOrBlank() && !tracked && !stepReferenced) return null
    if (prior != null && movedSinceSnapshot && priorVersion >= version) return null
    val rowPartOf = row.partOf?.trim()?.takeIf { it.isNotEmpty() }
    val channelAuthoritative = partOfAuthoritative || rowPartOf != null
    if (known != null && isOlderTodoTimestamp(row.updatedAt, known.updatedAt)) {
        if (prior != null && priorVersion >= version) return null
        val fromKnown = known.stepAskAuthority(
            modernObserved = modernObserved || prior?.modernObserved == true,
            partOfAuthoritative = channelAuthoritative,
            prior = prior,
        ) ?: return null
        return StepAskAuthorityUpdate(
            fromKnown.copy(
                idleReason = fromKnown.idleReason ?: prior?.idleReason,
                idleSince = fromKnown.idleSince ?: prior?.idleSince,
            ),
            version,
        )
    }
    if (!fresh && prior != null) return null
    if (version < priorVersion) return null
    return StepAskAuthorityUpdate(
        row.stepAskAuthority(
            previous = known,
            askedAt = carriedStepAskedAt(row, prior),
            modernObserved = modernObserved || prior?.modernObserved == true,
            partOfAuthoritative = channelAuthoritative,
            prior = prior,
        ),
        version,
    )
}

/**
 * Selects the step authorities for a Core detail fold from the cached states and the latest [known] rows (for example
 * when opening a parent task before or after a list read). A cached state stays unless the known row's version moved
 * past the authority version, so a newer step row overrides an older cached snapshot, rows present only in [known]
 * are covered, and cached idle details survive a row that omits them.
 */
internal fun selectStepAskStates(
    cached: Map<String, CoreStepAskAuthority>,
    cachedVersions: Map<String, Long>,
    known: Collection<Todo>,
    knownVersions: Map<String, Long>,
    modernObserved: (String) -> Boolean,
    partOfAuthoritative: (String) -> Boolean = { true },
): Map<String, CoreStepAskAuthority> {
    // A promoted step row omits `part_of`; keep updating rows that were tracked as steps or are still referenced by a
    // cached `step:<id>/...` ask so their authority moves to `parentId = null` and the stale parent ask is evicted.
    val referenced = HashSet<String>(cached.keys)
    for (row in known) {
        for (ask in row.view?.asks.orEmpty()) ask.stepAskStepId()?.let { referenced.add(it) }
    }
    val out = HashMap(cached)
    for (row in known) {
        if (row.partOf.isNullOrBlank() && row.id !in referenced) continue
        val prior = out[row.id]
        val priorVersion = cachedVersions[row.id] ?: -1L
        val rowVersion = knownVersions[row.id] ?: 0L
        if (prior != null && priorVersion >= rowVersion) continue
        val authority = row.stepAskAuthority(
            modernObserved = modernObserved(row.id) || prior?.modernObserved == true,
            partOfAuthoritative = partOfAuthoritative(row.id),
            prior = prior,
        ) ?: continue
        out[row.id] = authority.copy(
            idleReason = authority.idleReason ?: prior?.idleReason,
            idleSince = authority.idleSince ?: prior?.idleSince,
        )
    }
    return out
}

private data class StepAskRef(val stepId: String, val innerId: String)

private fun OwnerAsk.stepAskRef(): StepAskRef? {
    if (!isStepAsk()) return null
    val rest = id.removePrefix("step:")
    val slash = rest.indexOf('/')
    val stepId = (if (slash >= 0) rest.substring(0, slash) else rest).trim()
    if (stepId.isEmpty()) return null
    return StepAskRef(stepId, if (slash >= 0) rest.substring(slash + 1) else "")
}

/** The step task id a cached `step:<stepId>/...` ask refers to, or null for a non-step ask. */
internal fun OwnerAsk.stepAskStepId(): String? = stepAskRef()?.stepId

/**
 * Whether the cached [ask] is still open according to the step task's current authoritative [step].
 *
 * `phase` is a required Core v1 field, so a step outside Needs you is authoritative even when an older hub omitted
 * `needs`/`ask_pending` (the client may be cold-starting after the step was answered elsewhere):
 * - Done, Cancelled, done_at, cancelled_at or a superseded failed start withdraw every step ask.
 * - Working and Waiting withdraw every step ask.
 * - Idle keeps only a retry ask of a start-failed step (`idle.reason == start_failed` or
 *   `failed_start_superseded == false`), at the idle/failure round when both parse.
 * - PendingReview withdraws run, retry and decision asks (matching `isStaleDecisionFor`); only a user_check
 *   verification ask stays while `ask_pending != false` and its round still matches the step's asked_at.
 * - Only Needs you applies the older-hub omission compatibility: a step row that never carried `needs`/`ask_pending`
 *   proves nothing by omitting them, so cached step asks stay.
 * - In Needs you on a modern step row, a retry ask lives while the step leads with `retry` at that round; a run ask
 *   lives while the step's leading need is that round or an older concurrent run ask (`needs.since` is the oldest
 *   asking run's time) and is withdrawn when a known non-run leading need leads or no leading need remains
 *   (ask_pending only describes the step's own acceptance ask, not a run ask); an acceptance ask lives while the
 *   step's leading need is that round and kind, or while `ask_pending` is true and (when visible) the round still
 *   matches.
 * - A modern manager omits `needs` while the leading To-dos ask kind is unknown to the Core contract
 *   (`docs/protocol/rolling-upgrade-compatibility.md`, #38669). On a modern Needs-you step whose `needs` is omitted
 *   while `ask_pending != false`, keep cached run and retry asks conservatively; `ask_pending == false` or a known
 *   non-run/non-retry leading need withdraws them.
 */
private fun stepAskOpen(ask: OwnerAsk, ref: StepAskRef, step: CoreStepAskAuthority): Boolean {
    if (step.phase == CoreTaskPhase.Done || step.phase == CoreTaskPhase.Cancelled ||
        step.cancelledAt != null || step.failedStartSuperseded == true ||
        (step.doneAt != null && !step.isActiveFailedStart())
    ) {
        return false
    }
    val inner = ref.innerId
    val round = ask.askTimestamp()
    val retry = inner.startsWith("todo:retry@") || ask.kind == "retry"
    val run = inner.startsWith("run:") || (ask.home == "run" && !inner.startsWith("todo:"))
    val decision = !retry && !run && (
        inner.startsWith("todo:decision@") || ask.kind == "decision" ||
            (ask.delivery == "blocked" && !ask.chosen.isNullOrBlank())
        )
    when (step.phase) {
        CoreTaskPhase.Working, CoreTaskPhase.Waiting -> return false
        CoreTaskPhase.Idle -> {
            if (!retry) return false
            val startFailed = step.idleReason == CoreTaskIdleReason.StartFailed || step.failedStartSuperseded == false
            if (!startFailed) return false
            val idleSince = step.idleSince?.takeIf { it.isNotBlank() }
            return if (idleSince != null && round != null) parseTime(idleSince) == round else true
        }
        CoreTaskPhase.PendingReview -> {
            if (run || retry || decision) return false
            if (step.askPending == false) return false
            val detailRound = step.askedAt?.takeIf { it.isNotBlank() }
            return if (detailRound != null && round != null) parseTime(detailRound) == round else true
        }
        else -> Unit
    }
    if (step.phase == CoreTaskPhase.NeedsYou && !step.modern) return true
    val needsKind = step.needsKind?.takeIf { it.isNotBlank() }
    val needsSince = step.needsSince?.takeIf { it.isNotBlank() }
    val sameRound = round != null && parseTime(needsSince) == round
    // A modern manager omits `needs` when the leading To-dos ask kind is unknown to this build's
    // CoreTaskNeedsKind list; that omission is ambiguous rather than proof that a known non-run need leads.
    // `ask_pending == false` is an explicit withdrawal; otherwise keep cached run and retry asks.
    val omittedLeadingKindAmbiguous = needsKind == null && step.askPending != false
    if (retry) {
        if (omittedLeadingKindAmbiguous) return true
        if (needsKind != "retry") return false
        return if (round == null || needsSince == null) true else sameRound
    }
    if (run) {
        if (omittedLeadingKindAmbiguous) return true
        val kind = needsKind?.let(CoreTaskNeedsKind::of) ?: return false
        return when (kind) {
            CoreTaskNeedsKind.Question, CoreTaskNeedsKind.Plan, CoreTaskNeedsKind.Tool,
            CoreTaskNeedsKind.Secret, CoreTaskNeedsKind.Form, CoreTaskNeedsKind.Terminal -> {
                if (round == null || needsSince == null || sameRound) return true
                val needAt = parseTime(needsSince) ?: return true
                val askAt = round ?: return true
                !needAt.isAfter(askAt)
            }
            // A kind this build does not know yet is not proof that the leading run ask withdrew; keep the cached
            // run ask conservatively until a known non-run need or a later round resolves it.
            is CoreTaskNeedsKind.Unknown -> true
            CoreTaskNeedsKind.Decision, CoreTaskNeedsKind.Verify, CoreTaskNeedsKind.Retry,
            CoreTaskNeedsKind.Signin, CoreTaskNeedsKind.StepsProposed, CoreTaskNeedsKind.Duplicate -> false
        }
    }
    val askKind = ask.kind.takeIf { it.isNotBlank() } ?: if (inner.startsWith("todo:decision@")) "decision" else null
    if (needsKind != null && askKind != null && needsKind == askKind) {
        if (sameRound) return true
        if (needsSince != null && round != null) return false
    }
    if (step.askPending == true) {
        val detailRound = step.askedAt?.takeIf { it.isNotBlank() }
        if (detailRound != null && round != null) return parseTime(detailRound) == round
        return true
    }
    return false
}

/**
 * Whether the cached step ask survives the current authoritative step state. Null when no step authority applies
 * (not a step ask or unknown step), so callers keep their existing rules. A step owned by another parent (moved)
 * or by no parent (promoted) withdraws the ask of the parent that still caches it.
 */
internal fun OwnerAsk.keptByStepAuthority(
    stepStates: Map<String, CoreStepAskAuthority>,
    taskId: String?,
): Boolean? {
    val ref = stepAskRef() ?: return null
    val step = stepStates[ref.stepId] ?: return null
    if (taskId != null) {
        // A step owned by another parent withdraws this parent's ask. An omitted `part_of` withdraws it only when
        // the producing channel can attest `part_of` (#39005); an older hub/manager omission proves nothing, so the
        // step's own open/closed projection decides (rolling-upgrade contract).
        if (step.parentId != null && step.parentId != taskId) return false
        if (step.parentId == null && step.partOfAuthoritative) return false
    }
    return stepAskOpen(this, ref, step)
}

/**
 * Strictly filters [baseAsks] for step asks whose authoritative step row has withdrawn them while the parent stays in
 * Needs you. It never resurrects an ask the parent's own fold already removed: when the parent withdrew every ask
 * ([baseAsks] is null or empty) the step asks stay withdrawn too, even if the step row was never observed modern.
 * Non-step asks keep the caller's decision, step asks with authority follow it (fencing resolved rounds out and
 * keeping open secondary steps), and step asks without authority keep [baseAsks]'s decision. Order is preserved and
 * the fold is idempotent.
 */
private fun reconcileStepAsks(
    taskId: String,
    needsYou: Boolean,
    terminal: Boolean,
    baseAsks: List<OwnerAsk>?,
    stepStates: Map<String, CoreStepAskAuthority>,
): List<OwnerAsk>? {
    if (terminal || !needsYou || stepStates.isEmpty() || baseAsks.isNullOrEmpty()) return baseAsks
    return baseAsks.filter { ask ->
        if (!ask.isStepAsk()) true else ask.keptByStepAuthority(stepStates, taskId) ?: true
    }.takeIf { it.isNotEmpty() }
}

/**
 * Whether this cached ask is provably superseded by the new leading [needs] on a narrow Core summary poll. A parent
 * own ask follows the cached decision round; a retry ask follows the failed-start state; a step ask is never evicted
 * here because `withSteps` can place a newer parent or leading step ahead of an older still-open step ask (it clears
 * only on genuine withdrawal: leaving Needs you, closing, cancelling, superseding, or `needs == null`); and a parent
 * run ask drops only when a decision leads or the new round is provably past it.
 */
private fun OwnerAsk.isSupersededByNeeds(
    needs: CoreTaskNeeds,
    oldKind: String?,
    clearedFailedStart: Boolean,
    keepSameRoundDecision: Boolean,
    activeAsk: TodoAsk?,
): Boolean {
    val newKind = needs.kind.raw
    val newSince = needs.since?.let(::parseTime)
    val timestamp = askTimestamp()
    return when {
        isStepAsk() -> false
        isRetryAsk() -> clearedFailedStart
        isParentTaskAsk() -> when {
            activeAsk?.isDecisionOrBlocked() == true -> !(keepSameRoundDecision && isSameDecisionRound(activeAsk))
            oldKind != null && newKind != oldKind -> true
            else -> false
        }
        isParentRunAsk() -> when {
            newKind == "decision" -> true
            timestamp != null && newSince != null && timestamp.isBefore(newSince) -> true
            oldKind != null && newKind != oldKind && kind == oldKind &&
                (newSince == null || timestamp == null || !timestamp.isAfter(newSince)) -> true
            else -> false
        }
        else -> false
    }
}

/**
 * Whether this cached ask survives a Core detail fold whose leading need is [detailNeedsKind] since
 * [detailNeedsSince]. The detail's own ask ([activeAsk]) governs parent asks, retry asks survive only while the failed
 * start remains the leading need, step asks survive because `withSteps` may list them behind a newer parent or leading
 * step (they clear only when the detail leaves Needs you or has no leading need), and parent run asks drop only when a
 * lower tier leads or the detail's round superseded them. When an older hub omits `needs` and never signalled
 * `ask_pending` ([detailNeedsAuthoritative] false), the omission is unknown rather than a withdrawal: cached view-level
 * asks stay until a detail or summary proves them gone. An omitted `needs` on a modern detail can also mean the leading
 * ask kind is unknown to the Core contract (needsOf leaves `needs` out), so cached step and retry asks stay until their
 * own authority or an explicit `needs: null` / `ask_pending: false` withdrawal resolves them.
 */
private fun OwnerAsk.keptByDetailNeeds(
    detailPhase: CoreTaskPhase?,
    detailNeedsKind: String?,
    detailNeedsSince: String?,
    previousNeedsKind: String?,
    activeAsk: TodoAsk?,
    detailNeedsAuthoritative: Boolean,
    detailNeedsOmitted: Boolean,
    detailAskWithdrawn: Boolean,
): Boolean {
    if (detailPhase != CoreTaskPhase.NeedsYou) {
        return isSameDecisionRound(activeAsk)
    }
    if (detailNeedsKind == null) {
        // An explicit `needs: null` (the key is present) or `ask_pending: false` withdraws every cached ask.
        if (!detailNeedsOmitted || detailAskWithdrawn) return isSameDecisionRound(activeAsk)
        // `needs` omitted: the manager may be leaving it out for an unknown leading ask kind, not proving no ask
        // remains. Keep cached step and retry asks; parent asks still follow the detail's own ask.
        if (!detailNeedsAuthoritative) {
            return isStepAsk() || isRetryAsk() || isParentRunAsk() || isSameDecisionRound(activeAsk)
        }
        return isStepAsk() || isRetryAsk() || isSameDecisionRound(activeAsk)
    }
    val newSince = parseTime(detailNeedsSince)
    val timestamp = askTimestamp()
    return when {
        isStepAsk() -> true
        isRetryAsk() -> detailNeedsKind == "retry"
        isParentTaskAsk() -> isSameDecisionRound(activeAsk)
        isParentRunAsk() -> when {
            detailNeedsKind == "decision" -> false
            timestamp != null && newSince != null && timestamp.isBefore(newSince) -> false
            previousNeedsKind != null && detailNeedsKind != previousNeedsKind && kind == previousNeedsKind &&
                (newSince == null || timestamp == null || !timestamp.isAfter(newSince)) -> false
            else -> true
        }
        else -> isSameDecisionRound(activeAsk)
    }
}

private fun sameIsoInstant(a: String?, b: String?): Boolean {
    if (a.isNullOrBlank() || b.isNullOrBlank()) return false
    if (a == b) return true
    val left = parseTime(a) ?: return false
    val right = parseTime(b) ?: return false
    return left == right
}

private fun OwnerAsk.isSameDecisionRound(ask: TodoAsk?): Boolean {
    if (ask == null || !ask.isDecisionOrBlocked() || !isTaskDecisionLike()) return false
    val askedAt = ask.askedAt.takeIf(String::isNotBlank) ?: return false
    if (!round.isNullOrBlank()) return sameIsoInstant(round, askedAt)
    return id == "todo:decision@$askedAt"
}

private fun List<OwnerAsk>?.hasSameRoundDecision(ask: TodoAsk?): Boolean =
    this?.any { it.isSameDecisionRound(ask) } == true

private fun TodoAsk.isStaleDecisionFor(
    phase: CoreTaskPhase,
    needs: CoreTaskNeedsWire?,
    viewAsks: List<OwnerAsk>? = null,
): Boolean {
    if (!isDecisionOrBlocked()) return false
    if (phase == CoreTaskPhase.PendingReview) return true
    if (phase != CoreTaskPhase.NeedsYou) return false
    val sameRoundDecision = viewAsks.hasSameRoundDecision(this)
    if (needs?.kind != null && needs.kind != "decision") return !sameRoundDecision
    val nextSince = needs?.since?.let(::parseTime)
    val currentAskedAt = askedAt.takeIf(String::isNotBlank)?.let(::parseTime)
    return nextSince != null && currentAskedAt != null && nextSince.isAfter(currentAskedAt)
}

private fun List<OwnerAsk>?.withoutParentRetryAsks(): List<OwnerAsk>? =
    this?.filterNot { it.isRetryAsk() && !it.isStepAsk() }?.takeIf { it.isNotEmpty() }

private fun List<OwnerAsk>?.withoutDecisionAsks(includeSynthetic: Boolean = false): List<OwnerAsk>? =
    this?.filterNot {
        !it.isStepAsk() && (
            (it.delivery == "blocked" && !it.chosen.isNullOrBlank()) ||
                it.id.startsWith("todo:decision@") ||
                (it.home == "todo" && it.kind == "decision" && (includeSynthetic || !it.round.isNullOrBlank()))
            )
    }?.takeIf { it.isNotEmpty() }

/**
 * Whether a cached row already carries fields only the Core task projection sets. On these rows Go's `omitempty`
 * on `ask_pending`, `needs` and `freshness` means absence is authoritative withdrawal rather than an older hub.
 */
private fun Todo.isCoreProjectionRow(): Boolean =
    phase != null || needs != null || freshness != null || askPending != null || itemType == "task"

/** Folds a narrow summary into the richest row already known, retaining every field the summary does not return. */
internal fun CoreTaskRowWire.mergeInto(
    previous: Todo?,
    owner: String?,
    detailAuthoritative: Boolean = false,
    askPendingObserved: Boolean = previous?.askPending != null,
    stepStates: Map<String, CoreStepAskAuthority> = emptyMap(),
    partOfAuthoritative: Boolean = true,
): Todo {
    val phase = phaseValue()
    val direction = effectiveDirectionId?.trim()?.takeIf { it.isNotEmpty() }
    val summaryOrigin = origin?.trim()?.takeIf { it.isNotEmpty() }
    val summarySupervisor = supervisor?.trim()?.takeIf { it.isNotEmpty() }
    val base = previous ?: Todo(id = id)
    val rowPartOf = partOf?.trim()?.takeIf { it.isNotEmpty() }
    val coreProjection = previous != null && base.isCoreProjectionRow()
    val section = sectionValue(previous)
    val oldView = previous?.view
    val canWait = section == TodoListSection.CanWait
    val closed = phase == TodoPhase.Done
    val cancelled = this.phase == CoreTaskPhase.Cancelled || cancelledAt != null
    val superseded = failedStartSuperseded == true
    val needsYouPhase = this.phase == CoreTaskPhase.NeedsYou
    val summaryNeeds = needs?.kind?.takeIf { it.isNotBlank() }?.let { kind ->
        CoreTaskNeeds(CoreTaskNeedsKind.of(kind), needs.since)
    }
    val askPendingAuthoritative = askPending != null || askPendingObserved
    val cachedAskState = base.ask != null || oldView?.asks != null || base.needs != null
    val detailActiveDecision = detailAuthoritative && needsYouPhase && askPending == null &&
        base.ask?.isDecisionOrBlocked() == true && oldView?.asks.hasSameRoundDecision(base.ask)
    val needsDecisionSameRound = needsYouPhase && askPending == null &&
        summaryNeeds?.kind == CoreTaskNeedsKind.Decision &&
        base.ask?.isDecisionOrBlocked() == true && oldView?.asks.hasSameRoundDecision(base.ask) &&
        run {
            val needsSince = needs?.since
            needsSince == null || base.ask?.askedAt?.let { sameIsoInstant(needsSince, it) } == true
        }
    // An older hub omits both `needs` and `ask_pending`; on a row that never carried either (and still caches asks),
    // absence is unknown rather than an authoritative withdrawal, so legacy step, retry and run asks stay open.
    // A modern hub can also omit `needs` while asks are still open: needsOf leaves `needs` out when the leading ask
    // kind is unknown to the Core contract (summary.go:257). Keep cached step and retry asks through that omission even
    // when `ask_pending` is present or the row was previously modern; only an explicit `ask_pending: false`, a terminal
    // state or a phase exit withdraws them, and step authority still evicts resolved steps.
    val unknownHubOmission = needsYouPhase && !closed && !cancelled && !superseded &&
        askPending == null && !askPendingAuthoritative && summaryNeeds == null &&
        previous?.askPending == null &&
        (base.ask != null || (previous?.needs == null && !oldView?.asks.isNullOrEmpty()))
    val omittedNeedsInNeedsYou = needsYouPhase && !closed && !cancelled && !superseded &&
        summaryNeeds == null && askPending != false
    val clearedFailedStart = closed || cancelled || superseded || when (this.phase) {
        CoreTaskPhase.Working, CoreTaskPhase.Waiting, CoreTaskPhase.PendingReview -> true
        CoreTaskPhase.Idle -> idle != null && idle.reason != CoreTaskIdleReason.StartFailed
        CoreTaskPhase.NeedsYou ->
            (needs != null && needs.kind != "retry") ||
                (needs == null && coreProjection && !unknownHubOmission && failedStartSuperseded != false)
        else -> false
    }
    val nextAskPending = when {
        closed || cancelled -> false
        askPending != null -> askPending
        detailActiveDecision && askPendingObserved -> true
        needsDecisionSameRound -> base.askPending
        askPendingAuthoritative -> false
        !needsYouPhase -> false
        !cachedAskState -> false
        summaryNeeds != null && base.ask == null -> false
        else -> base.askPending
    }
    val sameRoundDecisionActive = needsYouPhase &&
        base.ask?.isDecisionOrBlocked() == true && oldView?.asks.hasSameRoundDecision(base.ask) &&
        (nextAskPending != false || needsDecisionSameRound)
    val clearedAsk = when {
        closed || cancelled || askPending == false -> true
        detailAuthoritative -> false
        nextAskPending == false && !sameRoundDecisionActive -> true
        base.ask?.isStaleDecisionFor(this.phase, needs, oldView?.asks) == true -> true
        else -> false
    }
    val clearedDecision = this.phase != CoreTaskPhase.NeedsYou || clearedAsk ||
        (detailAuthoritative && base.ask?.isDecisionOrBlocked() != true && !unknownHubOmission &&
            summaryNeeds?.kind != CoreTaskNeedsKind.Decision)
    val nextReason = when {
        cancelled -> TodoReason.Canceled
        superseded -> TodoReason.Superseded
        closed && (oldView?.reason == TodoReason.FailedStart || oldView?.reason == TodoReason.Superseded ||
            oldView?.reason == TodoReason.OwnerDecides || oldView?.reason == TodoReason.CanWait) ->
            TodoReason.Completed
        clearedFailedStart && oldView?.reason == TodoReason.FailedStart -> TodoReason.Unknown("")
        clearedDecision && (oldView?.reason == TodoReason.OwnerDecides || oldView?.reason == TodoReason.CanWait) ->
            TodoReason.Unknown("")
        else -> oldView?.reason ?: TodoReason.Unknown("")
    }
    val nextLine = if (clearedFailedStart && oldView?.line?.key == TodoLineKey.FailedStart.raw) null else oldView?.line
    val retryNeedsCleared = clearedFailedStart &&
        previous?.needs?.kind == CoreTaskNeedsKind.Retry &&
        this.phase != CoreTaskPhase.NeedsYou
    val oldNeeds = previous?.needs
    val oldTopKind = oldNeeds?.kind?.raw
    val taskAskWithdrawn = !(detailActiveDecision || needsDecisionSameRound) && (
        closed || cancelled || superseded || askPending == false ||
            (askPending == null && askPendingAuthoritative)
        )
    val hasStepDecisionAsk = oldView?.asks?.any { it.isStepAsk() && it.kind == "decision" } == true
    val effectiveSummaryNeeds = summaryNeeds?.takeIf {
        !(nextAskPending == false && it.kind == CoreTaskNeedsKind.Decision && it.since == null && !hasStepDecisionAsk)
    }
    val preserveViewNeeds = needsYouPhase && effectiveSummaryNeeds != null
    val baseAsks = when {
        closed || cancelled || superseded -> null
        taskAskWithdrawn && !preserveViewNeeds -> {
            // `needs == null` in Needs you does not prove that no ask remains: needsOf leaves `needs` out when the
            // leading ask kind is unknown to the Core contract. Keep cached step and retry asks through that
            // omission; step authority still evicts resolved steps and a cleared failed start drops the parent
            // retry ask. An explicit `ask_pending: false` is a real withdrawal and clears every ask.
            if (!omittedNeedsInNeedsYou) {
                null
            } else {
                var asks = oldView?.asks?.filter { it.isStepAsk() || it.isRetryAsk() }?.takeIf { it.isNotEmpty() }
                if (clearedFailedStart) asks = asks.withoutParentRetryAsks()
                asks
            }
        }
        else -> {
            var asks = oldView?.asks
            if (clearedFailedStart) asks = asks.withoutParentRetryAsks()
            if (clearedDecision) {
                asks = asks.withoutDecisionAsks(
                    includeSynthetic = this.phase == CoreTaskPhase.PendingReview && !retryNeedsCleared,
                )
            }
            if (needsYouPhase) {
                val keepSameRoundDecision = sameRoundDecisionActive && base.ask?.isDecisionOrBlocked() == true
                if (effectiveSummaryNeeds != null) {
                    asks = asks?.filterNot { ask ->
                        ask.isSupersededByNeeds(
                            needs = effectiveSummaryNeeds,
                            oldKind = oldTopKind,
                            clearedFailedStart = clearedFailedStart,
                            keepSameRoundDecision = keepSameRoundDecision,
                            activeAsk = base.ask,
                        )
                    }?.takeIf { it.isNotEmpty() }
                } else if (summaryNeeds != null) {
                    asks = asks?.filterNot { it.isStepAsk() || it.isRetryAsk() }?.takeIf { it.isNotEmpty() }
                }
            }
            if (!needsYouPhase) {
                asks = asks?.filterNot { it.isStepAsk() }?.takeIf { it.isNotEmpty() }
            }
            // Leaving Needs you withdraws every cached ask; only a cleared Retry need keeps its non-retry asks, and a
            // detail fold without a view keeps legacy non-Core view state it did not send.
            if (!needsYouPhase && !detailAuthoritative &&
                (oldNeeds == null || oldNeeds.kind != CoreTaskNeedsKind.Retry)
            ) {
                asks = null
            }
            if (taskAskWithdrawn && preserveViewNeeds) {
                asks = asks?.filterNot { it.isParentTaskAsk() }?.takeIf { it.isNotEmpty() }
            }
            asks
        }
    }
    val nextAsks = reconcileStepAsks(
        taskId = id,
        needsYou = needsYouPhase,
        terminal = closed || cancelled || superseded,
        baseAsks = baseAsks,
        stepStates = stepStates,
    )
    val nextAsk = if (clearedAsk) null else base.ask
    // Withdrawing any cached asks without a new leading need also drops the timestamp they confirmed, so a modern hub
    // returning after an omitted-needs omission triggers one bounded detail recovery read instead of spinning on a stale
    // round. A new leading need keeps the confirmed timestamp so its unrefreshed round still retries its detail read.
    val oldAsks = oldView?.asks
    val withdrawnViewAsks = needsYouPhase && summaryNeeds == null && nextAsk == null &&
        !oldAsks.isNullOrEmpty() && (nextAsks == null || nextAsks.size < oldAsks.size)
    val view = if (oldView == null) {
        TodoSummary(phase = phase, section = section, reason = nextReason, canWait = if (canWait) true else null)
    } else {
        oldView.copy(
            phase = phase,
            section = section,
            reason = nextReason,
            line = nextLine,
            canWait = if (canWait) true else null,
            asks = nextAsks,
            since = if (withdrawnViewAsks) null else oldView.since,
        )
    }
    val staleCancellation = !cancelled && base.doneBy == "cancelled"
    val nextStartError = when {
        closed && !superseded || cancelled -> null
        clearedFailedStart && !detailAuthoritative -> null
        else -> base.startError
    }
    val nextFailedStartSuperseded = when {
        cancelled || (closed && !superseded) -> null
        superseded -> true
        clearedFailedStart -> null
        failedStartSuperseded != null -> failedStartSuperseded
        else -> base.failedStartSuperseded
    }
    val detailNeedsFallback = detailActiveDecision && summaryNeeds == null
    val hubNeedsKnown = askPending != null || previous?.askPending != null || askPendingObserved
    val nextNeeds = when {
        !needsYouPhase -> null
        effectiveSummaryNeeds != null -> effectiveSummaryNeeds
        detailNeedsFallback && base.needs != null -> base.needs
        hubNeedsKnown -> null
        else -> base.needs
    }
    val nextFreshness = when {
        freshness != null -> freshness
        unknownHubOmission -> base.freshness.takeIf { nextNeeds != null }
        sameRoundDecisionActive -> base.freshness
        coreProjection -> null
        else -> base.freshness.takeIf { nextNeeds != null || nextAskPending != false }
    }
    return base.copy(
        id = id,
        title = title,
        createdAt = createdAt ?: base.createdAt,
        updatedAt = updatedAt ?: base.updatedAt,
        doneAt = doneAt,
        seenAt = seenAt ?: base.seenAt,
        cancelledAt = cancelledAt,
        doneBy = if (!closed || staleCancellation) null else doneBy ?: base.doneBy,
        doneReason = if (!closed || staleCancellation) null else doneReason ?: base.doneReason,
        cancelledReason = if (cancelled) cancelledReason ?: base.cancelledReason else null,
        startError = nextStartError,
        failedStartSuperseded = nextFailedStartSuperseded,
        dueAt = dueAt,
        project = project,
        quiet = quiet,
        priority = priority?.raw?.takeUnless { it.isEmpty() || it == "normal" },
        directionId = base.directionId,
        effectiveDirectionId = effectiveDirectionId,
        origin = summaryOrigin ?: base.origin ?: direction,
        supervision = narrowSupervision(base, summarySupervisor, direction),
        rolePipeline = rolePipeline ?: base.rolePipeline,
        manager = owner ?: base.manager,
        itemType = "task",
        // Core `part_of` is omitted when the task has no parent (`summary.go:40`), but an older manager/hub omits the
        // field altogether (#39005). Absence clears a stale parent only once this channel can attest `part_of`;
        // otherwise the previously known parent is retained (rolling-upgrade contract).
        partOf = if (rowPartOf != null || partOfAuthoritative) rowPartOf else base.partOf,
        ask = nextAsk,
        askPending = nextAskPending,
        phase = this.phase,
        freshness = nextFreshness,
        needs = nextNeeds,
        view = view,
    )
}

/**
 * Maps the narrow Core summary's conversation attribution onto the wide row, mirroring Web `taskSummaryToTodo`:
 * the server supervisor wins, a working review round marks the supervisor's review, a pending_review task waits on the
 * owner's verification, and an older Hub keeps the resolved direction as the legacy home. Rich fields already known
 * for the row are preserved, except stale `needs_user` / `user_check` states that the current phase disproves.
 */
private fun CoreTaskRowWire.narrowSupervision(
    base: Todo,
    summarySupervisor: String?,
    direction: String?,
): Supervision? {
    val existing = base.supervision
    val fallbackSupervisor = existing?.supervisor?.trim()?.takeIf { it.isNotEmpty() }
        ?: summarySupervisor
        ?: direction
        ?: ""
    val reviewing = phase == CoreTaskPhase.Working && working?.reason == CoreTaskWorkingReason.Reviewing
    if (phase == CoreTaskPhase.PendingReview) {
        val sup = existing?.copy(
            supervisor = existing.supervisor.ifBlank { fallbackSupervisor },
            state = "user_check",
        ) ?: Supervision(supervisor = fallbackSupervisor, state = "user_check")
        return sup
    }
    if (reviewing) {
        return existing?.copy(
            supervisor = existing.supervisor.ifBlank { fallbackSupervisor },
            state = "pending_review",
        ) ?: Supervision(supervisor = fallbackSupervisor, state = "pending_review")
    }
    val clearedState = when {
        existing == null -> null
        existing.state == "needs_user" && phase != CoreTaskPhase.NeedsYou -> ""
        existing.state == "user_check" && phase != CoreTaskPhase.PendingReview &&
            phase != CoreTaskPhase.Done && phase != CoreTaskPhase.Cancelled -> ""
        else -> null
    }
    if (summarySupervisor != null) {
        return if (existing == null) {
            Supervision(supervisor = summarySupervisor)
        } else if (existing.supervisor.isBlank() || clearedState != null) {
            existing.copy(
                supervisor = existing.supervisor.ifBlank { summarySupervisor },
                state = clearedState ?: existing.state,
            )
        } else {
            existing
        }
    }
    return if (existing != null && clearedState != null) existing.copy(state = clearedState) else existing
}

/** Decodes one Personal To-do item without applying Core-only nested projections to it. */
internal fun personalTodoFromJson(element: JsonElement, manager: String?): Todo? {
    val obj = element as? JsonObject ?: throw IllegalArgumentException("Personal item is not an object")
    if ((obj["schedule_only"] as? JsonPrimitive)?.booleanOrNull == true) return null
    val decoded = JsonCodec.decodeFromJsonElement(Todo.serializer(), obj)
    val closed = decoded.isDone || decoded.isCancelled
    val someday = !closed && (!decoded.somedayUntil.isNullOrBlank() ||
        decoded.view?.section == TodoListSection.Someday || decoded.view?.phase == TodoPhase.Someday)
    val phase = when {
        closed -> TodoPhase.Done
        someday -> TodoPhase.Someday
        else -> TodoPhase.Todo
    }
    val section = when (phase) {
        TodoPhase.Done -> TodoListSection.Done
        TodoPhase.Someday -> TodoListSection.Someday
        else -> TodoListSection.Todo
    }
    return decoded.copy(
        manager = manager ?: decoded.manager,
        itemType = "personal",
        view = (decoded.view ?: TodoSummary()).copy(phase = phase, section = section),
    )
}

/**
 * Folds the rich Core detail `task` member into a summary row. The detail route omits prerequisite topology, which
 * the list/write layer already knows, so that field is explicitly retained.
 */
internal fun mergeCoreTaskDetail(
    previous: Todo?,
    raw: JsonObject,
    owner: String?,
    stepStates: Map<String, CoreStepAskAuthority> = emptyMap(),
    partOfAuthoritative: Boolean = true,
): Todo? {
    val previousCoreProjection = previous != null && previous.isCoreProjectionRow()
    val fields = if (previous == null) {
        raw.toMutableMap()
    } else {
        JsonCodec.encodeToJsonElement(Todo.serializer(), previous).jsonObject.toMutableMap().apply {
            // Core detail uses a different wait projection, and its omitted lifecycle/v2/ask scalars are authoritative.
            remove("wait")
            for (key in listOf(
                "done_at", "done_by", "done_reason", "seen_at", "cancelled_at", "cancelled_reason",
                "due_at", "project", "priority", "start_error", "failed_start_superseded", "ask",
                "ask_pending", "needs", "freshness", "decision_review", "decision_later",
            )) remove(key)
            // An older manager/hub omits `part_of` altogether (#39005), so only a channel that can attest it may
            // clear the previously known parent from the detail.
            if (partOfAuthoritative) remove("part_of")
        }
    }
    fields.remove("idle")
    for ((key, value) in raw) {
        if (key == "wait" || key == "idle") continue
        fields[key] = value
    }
    val observedAskPending = raw.containsKey("ask_pending") ||
        previous?.askPending == true ||
        (previous?.askPending == false && previous.needs != null)
    val decoded = try {
        JsonCodec.decodeFromJsonElement(Todo.serializer(), JsonObject(fields))
    } catch (_: Exception) {
        return null
    }.let { todo ->
        var out = todo
        if (todo.ask != null) {
            if (!raw.containsKey("needs") && previous?.needs != null) out = out.copy(needs = previous.needs)
            if (!observedAskPending && !raw.containsKey("freshness") && previous?.freshness != null) {
                out = out.copy(freshness = previous.freshness)
            }
        }
        out
    }
    val summary = try {
        JsonCodec.decodeFromJsonElement(CoreTaskRowWire.serializer(), raw)
    } catch (_: Exception) {
        null
    }
    val previousNeedsKind = previous?.needs?.kind?.raw
    val detailNeedsKind = summary?.needs?.kind?.takeIf { it.isNotBlank() }
        ?: decoded.needs?.kind?.raw?.takeIf { it.isNotBlank() }
    val detailNeedsSince = summary?.needs?.since ?: decoded.needs?.since
    // Same rolling-upgrade contract for details: an older hub omitting `needs` and `ask_pending` from a row that never
    // carried them is unknown, while an explicit key or a modern cached row makes the omission authoritative. A modern
    // detail can also omit `needs` for an unknown leading ask kind (needsOf), so an omitted key preserves cached step
    // and retry asks unless an explicit `needs: null` or `ask_pending: false` withdraws them.
    val detailNeedsAuthoritative = raw.containsKey("needs") || raw.containsKey("ask_pending") ||
        observedAskPending || previousNeedsKind != null
    val detailNeedsOmitted = !raw.containsKey("needs")
    val detailAskWithdrawn = raw.containsKey("ask_pending") && decoded.askPending == false
    val detailNeedsKindChanged = previousNeedsKind != null && detailNeedsKind != null &&
        detailNeedsKind != previousNeedsKind
    val detailViewSince = if (!raw.containsKey("view")) {
        detailNeedsSince?.takeIf { next ->
            val previousSince = previous?.view?.since
            previousSince == null || detailNeedsKindChanged ||
                parseTime(next)?.let { nextAt ->
                    parseTime(previousSince)?.let { previousAt -> nextAt.isAfter(previousAt) } ?: true
                } == true
        }
    } else {
        null
    }
    val reconciled = if (previousCoreProjection && !raw.containsKey("view")) {
        // A Core detail row does not carry the legacy view. Reconcile cached asks by round, kind and needs timestamp
        // instead of dropping the whole list: keep the active decision's same-round ask (with its risk), secondary
        // step asks, and any run ask the detail's leading need has not superseded. Step asks are reconciled by step id
        // and round against each step task's own authoritative Core state when the snapshot carries it.
        val detailPhase = summary?.phase ?: decoded.phase
        val activeAsk = decoded.ask
        val rowId = summary?.id ?: decoded.id
        val kept = decoded.view?.asks?.filter { ask ->
            val parentKept = ask.keptByDetailNeeds(
                detailPhase = detailPhase,
                detailNeedsKind = detailNeedsKind,
                detailNeedsSince = detailNeedsSince,
                previousNeedsKind = previousNeedsKind,
                activeAsk = activeAsk,
                detailNeedsAuthoritative = detailNeedsAuthoritative,
                detailNeedsOmitted = detailNeedsOmitted,
                detailAskWithdrawn = detailAskWithdrawn,
            )
            if (!parentKept) return@filter false
            // Step authority only filters what the parent's own detail fold kept; it never resurrects a step ask
            // the parent's authoritative withdrawal already removed.
            if (ask.isStepAsk() && detailPhase == CoreTaskPhase.NeedsYou) {
                ask.keptByStepAuthority(stepStates, rowId) ?: true
            } else {
                true
            }
        }?.takeIf { it.isNotEmpty() }
        decoded.copy(view = decoded.view?.copy(asks = kept))
    } else {
        decoded
    }
    val merged = summary?.mergeInto(
        reconciled,
        owner,
        detailAuthoritative = true,
        askPendingObserved = observedAskPending,
        stepStates = if (raw.containsKey("view")) emptyMap() else stepStates,
        partOfAuthoritative = partOfAuthoritative,
    ) ?: reconciled.let { row ->
        // The narrow summary decode failed, so mirror the parent fold's omitted-needs rule: an explicit
        // `failed_start_superseded: false` or a legacy ambiguous omission keeps the parent retry ask; a modern
        // omission clears the failed start and drops the non-step retry ask while keeping step asks.
        val failedStartAttested = (raw["failed_start_superseded"] as? JsonPrimitive)?.booleanOrNull == false
        val legacyOmission = previous?.askPending == null && previous?.needs == null &&
            previous?.ask == null && !previous?.view?.asks.isNullOrEmpty()
        val baseAsks = if (row.phase == CoreTaskPhase.NeedsYou && !raw.containsKey("needs") &&
            !failedStartAttested && !legacyOmission
        ) {
            row.view?.asks?.withoutParentRetryAsks()
        } else {
            row.view?.asks
        }
        val asks = reconcileStepAsks(
            taskId = row.id,
            needsYou = row.phase == CoreTaskPhase.NeedsYou,
            terminal = row.phase == CoreTaskPhase.Done || row.phase == CoreTaskPhase.Cancelled ||
                (row.doneAt != null && !row.isActiveFailedStartRow()) ||
                row.cancelledAt != null || row.failedStartSuperseded == true,
            baseAsks = baseAsks,
            stepStates = if (raw.containsKey("view")) emptyMap() else stepStates,
        )
        row.copy(
            manager = owner ?: row.manager ?: previous?.manager,
            itemType = "task",
            view = row.view?.copy(asks = asks),
        )
    }
    // A detail that withdraws cached asks without a new leading need also drops the withdrawn asks' timestamp, so a
    // modern hub returning afterwards recovers through one bounded detail read and then dedupes.
    val previousAsks = previous?.view?.asks
    val mergedAsks = merged.view?.asks
    val withdrawnViewAsks = !raw.containsKey("view") && detailViewSince == null && detailNeedsKind == null &&
        merged.phase == CoreTaskPhase.NeedsYou && merged.ask == null &&
        !previousAsks.isNullOrEmpty() && (mergedAsks == null || mergedAsks.size < previousAsks.size)
    return merged.copy(
        wait = previous?.wait ?: merged.wait,
        after = if (raw.containsKey("after")) decoded.after else previous?.after ?: decoded.after,
        prerequisites = if (raw.containsKey("prerequisites")) decoded.prerequisites
            else previous?.prerequisites ?: decoded.prerequisites,
        // Unlike the list summary, an omitted direction on a detail response means that detail did not carry it.
        effectiveDirectionId = if (raw.containsKey("effective_direction_id")) merged.effectiveDirectionId
            else previous?.effectiveDirectionId ?: decoded.effectiveDirectionId,
        // Only a successful detail read confirms the ask round's timestamp, so later narrow polls dedupe it.
        view = when {
            detailViewSince != null -> merged.view?.copy(since = detailViewSince)
            withdrawnViewAsks -> merged.view?.copy(since = null)
            else -> merged.view
        },
    )
}

/**
 * Folds a narrow Core write receipt over the old rich row. The receipt intentionally omits agents, asks, delivery,
 * checks, images, topology and views; decoding it as a fresh Todo would erase state the UI already holds.
 */
internal fun mergeTodoWrite(previous: Todo?, raw: JsonObject, id: String, owner: String?): Todo {
    val base = previous ?: Todo(id = id)
    val fields = JsonCodec.encodeToJsonElement(Todo.serializer(), base).jsonObject.toMutableMap()
    fields.remove("wait")
    fields.remove("idle")
    for (key in listOf("done_at", "seen_at", "cancelled_at", "due_at", "project", "priority")) {
        // TaskWritten uses omitzero/omitempty for these authoritative scalars: absence means cleared, not "keep".
        fields.remove(key)
    }
    for ((key, value) in raw) {
        // Core's closed priority vocabulary uses "normal"; the legacy Todo representation uses null/"" for normal.
        if (key == "priority" && (value as? JsonPrimitive)?.content in setOf("", "normal")) {
            fields.remove(key)
            continue
        }
        // Core wait uses its own closed projection and must not be decoded as the legacy wait shape.
        if (key == "wait" || key == "idle") continue
        fields[key] = value
    }
    val decoded = JsonCodec.decodeFromJsonElement(Todo.serializer(), JsonObject(fields))
    val closed = decoded.doneAt != null || decoded.cancelledAt != null
    val cancelled = decoded.cancelledAt != null
    val staleCancellation = !cancelled && decoded.doneBy == "cancelled"
    val lifecycleChanged = decoded.doneAt != previous?.doneAt || decoded.cancelledAt != previous?.cancelledAt
    val clearedStartError = lifecycleChanged && !raw.containsKey("start_error")
    val nextView = if (!clearedStartError && !closed) {
        decoded.view
    } else {
        decoded.view?.let { v ->
            val dropFailed = clearedStartError || closed
            v.copy(
                phase = if (closed) TodoPhase.Done else v.phase,
                section = if (closed) TodoListSection.Done else v.section,
                reason = when {
                    cancelled -> TodoReason.Canceled
                    closed && v.reason == TodoReason.FailedStart -> TodoReason.Completed
                    dropFailed && v.reason == TodoReason.FailedStart -> TodoReason.Unknown("")
                    else -> v.reason
                },
                line = if (dropFailed && v.line?.key == TodoLineKey.FailedStart.raw) null else v.line,
                asks = if (closed) null else if (dropFailed) v.asks.withoutParentRetryAsks() else v.asks,
            )
        }
    }
    return decoded.copy(
        id = id,
        manager = owner ?: decoded.manager ?: previous?.manager,
        itemType = previous?.itemType ?: "task",
        doneBy = if (!closed || staleCancellation) null else decoded.doneBy,
        doneReason = if (!closed || staleCancellation) null else decoded.doneReason,
        cancelledReason = if (cancelled) decoded.cancelledReason else null,
        startError = if (clearedStartError) null else decoded.startError,
        failedStartSuperseded = if (clearedStartError) null else decoded.failedStartSuperseded,
        phase = when {
            cancelled -> CoreTaskPhase.Cancelled
            closed -> CoreTaskPhase.Done
            clearedStartError && decoded.phase == CoreTaskPhase.NeedsYou && decoded.needs?.kind == CoreTaskNeedsKind.Retry ->
                CoreTaskPhase.Idle
            else -> decoded.phase
        },
        needs = if (closed || (clearedStartError && decoded.needs?.kind == CoreTaskNeedsKind.Retry)) null else decoded.needs,
        view = nextView,
    )
}

@Serializable
internal data class WorkspaceDecisionErrorWire(
    val status: Int? = null,
    val code: String? = null,
    val message: String? = null,
)

@Serializable
internal data class WorkspaceDecisionResultWire(
    @SerialName("task_id") val taskId: String = "",
    val ok: Boolean = false,
    val status: Int? = null,
    val error: WorkspaceDecisionErrorWire? = null,
)

@Serializable
internal data class WorkspaceDecisionBatchWire(
    val results: List<WorkspaceDecisionResultWire> = emptyList(),
    val succeeded: Int = 0,
    val failed: Int = 0,
)

@Serializable
internal data class WorkspaceDecisionItemWire(
    @SerialName("task_id") val taskId: String,
)

@Serializable
internal data class WorkspaceDecisionGroupWire(
    val key: String = "",
    @SerialName("cause_kind") val causeKind: persona.core.contracts.generated.TodoDecisionCauseKind =
        persona.core.contracts.generated.TodoDecisionCauseKind.Unknown(""),
    val label: String = "",
    val url: String? = null,
    val items: List<WorkspaceDecisionItemWire> = emptyList(),
    val count: Int = 0,
)

@Serializable
internal data class WorkspaceDecisionGroupsWire(
    val groups: List<WorkspaceDecisionGroupWire> = emptyList(),
    @SerialName("total_pending") val totalPending: Int = 0,
)

internal fun WorkspaceDecisionGroupsWire.toLegacyGroups() =
    persona.core.contracts.generated.TodoDecisionGroupsResponse(
        groups = groups.map { group ->
            persona.core.contracts.generated.TodoDecisionGroup(
                key = group.key,
                causeKind = group.causeKind,
                label = group.label,
                url = group.url,
                todoIds = group.items.map { TodoID(it.taskId) },
                count = group.count,
            )
        },
        totalPending = totalPending,
    )

/** Counts the rows actually returned by both domains; Core-only counts omit Personal and mishandle Can wait/quiet. */
internal fun List<Todo>.dualDomainCounts(): TodoCounts {
    val byId = associateBy { it.id }
    var needsYou = 0
    var needsYouRows = 0
    var working = 0
    var waiting = 0
    var todo = 0
    var justFinished = 0
    var someday = 0
    var done = 0
    var canWait = 0
    var open = 0
    for (row in this) {
        val parent = row.partOf?.takeIf { it.isNotBlank() && it != row.id }?.let(byId::get)
        val parentOpen = parent != null && !parent.isDone && !parent.isCancelled &&
            parent.view?.phase != TodoPhase.Done
        if (parentOpen && !row.id.startsWith("todo_od_")) continue
        val closed = row.isDone || row.isCancelled || row.view?.phase == TodoPhase.Done
        val section = if (closed && row.view?.section != TodoListSection.JustFinished) {
            TodoListSection.Done
        } else if (!closed && !row.somedayUntil.isNullOrBlank()) {
            TodoListSection.Someday
        } else {
            row.view?.section ?: if (closed) TodoListSection.Done else TodoListSection.Todo
        }
        if (!closed && section != TodoListSection.Someday) open++
        if (section == TodoListSection.NeedsYou) {
            needsYouRows++
            if (!row.quiet) needsYou++
        }
        if (section == TodoListSection.Working || section == TodoListSection.Waiting) {
            if (section == TodoListSection.Working) working++ else waiting++
        }
        when (section) {
            TodoListSection.NeedsYou -> Unit
            TodoListSection.CanWait -> canWait++
            TodoListSection.Working -> Unit
            TodoListSection.Waiting -> Unit
            TodoListSection.Todo -> todo++
            TodoListSection.JustFinished -> justFinished++
            TodoListSection.Someday -> someday++
            TodoListSection.Done -> done++
            is TodoListSection.Unknown -> Unit
        }
    }
    return TodoCounts(
        open = open,
        needsYou = needsYou,
        inProgress = working + waiting,
        sections = TodoCountsSections(
            needsYou = needsYouRows,
            canWait = canWait,
            working = working,
            waiting = waiting,
            todo = todo,
            justFinished = justFinished,
            someday = someday,
            done = done,
        ),
    )
}

/** Adds due buckets from several managers without letting the last manager replace the others. */
internal fun mergeTodoDue(first: TodoBoardDue?, second: TodoBoardDue?): TodoBoardDue? {
    if (first == null) return second
    if (second == null) return first
    val byKey = LinkedHashMap<String, TodoBoardDueGroup>()
    for (group in first.groups + second.groups) {
        val key = group.key.raw
        val old = byKey[key]
        byKey[key] = if (old == null) {
            group
        } else {
            old.copy(
                totalCount = old.totalCount + group.totalCount,
                visibleCount = old.visibleCount + group.visibleCount,
                todoIds = (old.todoIds + group.todoIds).distinctBy { it.raw },
            )
        }
    }
    val firstBoundary = first.nextBoundary?.takeIf(String::isNotBlank)
    val secondBoundary = second.nextBoundary?.takeIf(String::isNotBlank)
    val knownOrder = TodoBoardDueKey.ALL.map { it.raw }.toSet()
    val orderedKeys = TodoBoardDueKey.ALL.map { it.raw }.filter { it in byKey } +
        byKey.keys.filter { it !in knownOrder }
    val nextBoundary = when {
        firstBoundary == null -> secondBoundary
        secondBoundary == null -> firstBoundary
        else -> {
            val firstInstant = runCatching { java.time.Instant.parse(firstBoundary) }.getOrNull()
            val secondInstant = runCatching { java.time.Instant.parse(secondBoundary) }.getOrNull()
            when {
                firstInstant != null && secondInstant != null ->
                    if (firstInstant <= secondInstant) firstBoundary else secondBoundary
                firstInstant != null -> firstBoundary
                secondInstant != null -> secondBoundary
                else -> minOf(firstBoundary, secondBoundary)
            }
        }
    }
    return TodoBoardDue(
        groups = orderedKeys.map { key -> byKey.getValue(key) },
        nextBoundary = nextBoundary,
        zone = first.zone ?: second.zone,
    )
}
