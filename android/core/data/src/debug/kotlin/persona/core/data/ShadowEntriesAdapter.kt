package persona.core.data

import java.time.Instant
import java.time.ZoneId
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.FeedItem
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.domain.sort.WorkflowTimeline
import persona.core.domain.sort.isFoldedSide
import persona.core.domain.sort.isSubtask
import persona.core.domain.tasks.AssistantEntries
import persona.core.domain.tasks.RunningEntry
import persona.core.domain.tasks.groupParkedTasks
import persona.core.domain.tasks.isNotStartedPersonalTask
import persona.core.domain.tasks.userCheckEscalates
import persona.core.rustcore.RustCoreProjections

/** Compare the local split, before the manager's tray, Later overlays, cleared completions and presentation folds. */
internal class ShadowEntriesAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::entries,
) {
    fun observe(conversation: String, main: String?, todos: List<Todo>, sessions: List<Session>, cards: List<Interaction>,
        plans: Map<String, TaskPlan>, feed: List<FeedItem>, now: Long, restored: Map<String, Long>, hierarchy: Boolean,
        local: AssistantEntries) = worker.submit(ProjectionKind.Entries, todos.size + sessions.size + cards.size + plans.size + feed.size) {
        // Android rolls side sessions into the parent. It does not retain the manager's supervision.parked record.
        if (main.isNullOrBlank() || conversation.isBlank() || main.trim() != main || conversation.trim() != conversation ||
            !comparableTasks(todos, sessions, cards, plans.values, feed.size) ||
            sessions.any { it.isFoldedSide || !it.foldedSide.isNullOrBlank() || (!hierarchy && it.isSubtask) } ||
            cards.any { !it.foldedSide.isNullOrBlank() || it.foldedAs == "side" } ||
            todos.any { it.id in restored || it.rolePipeline != null || it.supervision?.state == "parked" ||
                it.decisionLater != null || it.decisionReview?.dismissalId != null ||
                // The local reader treats an origin as dispatched, and can escalate a manager's calm check.
                (it.itemType == "personal" && !it.origin.isNullOrBlank()) ||
                (it.supervision?.state == "user_check" && it.view != null && it.userCheckEscalates()) } ||
            // The manager walks idle siblings in reverse slot order, Kotlin keeps their input order on ties.
            local.parked.filterIsInstance<RunningEntry.Task>().filter { !it.todo.partOf.isNullOrBlank() }
                .groupingBy { it.todo.partOf to it.todo.createdAt }.eachCount().any { it.value > 1 } ||
            feed.any { it.conversation != conversation || it.kind == "message" && it.ref.isNullOrEmpty() }) {
            return@submit ProjectionRule.Unsupported
        }
        val zone = ZoneId.systemDefault()
        val input = buildJsonObject {
            put("conversation", conversation)
            put("main", main)
            put("now", Instant.ofEpochMilli(now).toString())
            put("todos", JsonArray(todos.map { taskRecord(it, zone) }))
            put("sessions", JsonArray(sessions.map(::taskSession)))
            put("interactions", JsonArray(cards.map(::card)))
            put("plans", JsonObject(plans.mapValues { plan(it.value) }))
            put("feed", JsonArray(feed.map(::item)))
        }
        projectSnapshot(input, project) { compare(it.jsonObject, local, todos, plans.values, now) }
    }

    private fun card(c: Interaction) = buildJsonObject {
        put("id", c.id)
        put("kind", c.kind)
        put("machine_id", c.machineId)
        put("session_id", c.sessionId)
        put("folded_under", c.foldedUnder)
        put("folded_under_machine_id", c.foldedUnderMachineId)
        put("mirror_of", c.mirrorOf)
        put("delegating", c.delegating)
        put("answer_delivery", c.answerDelivery)
        put("created_at", c.createdAt)
    }

    private fun plan(plan: TaskPlan) = buildJsonObject {
        put("id", plan.id)
        put("conversation", plan.conversation)
        put("state", plan.state)
        put("created_at", plan.createdAt)
        put("space", plan.space)
        put("tasks", JsonArray(plan.tasks.map { task -> buildJsonObject {
            put("todo_id", task.todoId)
            put("permission_deferred", task.permissionDeferred)
            if (!task.error.isNullOrEmpty()) put("error", "present")
        } }))
    }

    private fun item(item: FeedItem) = buildJsonObject {
        put("id", item.id)
        put("kind", item.kind)
        put("conversation", item.conversation)
        put("ref", item.ref)
        if (item.kind == "message") put("body", buildJsonObject {
            for (key in listOf("sent_at", "filed_at", "dismissed_at")) put(key, item.field(key))
        })
    }

    private fun compare(actual: JsonObject, local: AssistantEntries, todos: List<Todo>, plans: Collection<TaskPlan>, now: Long): ProjectionRule {
        // A platform override replaces the entire set, including absent supervisor reviews. Verify and Parked
        // are removed from the shared lists on Android, not ranked independently by the screen.
        val lists = actual["android"]?.jsonObject ?: actual
        val parked = local.parked.map { JsonPrimitive(it.key) }
        val verify = local.verify.map { JsonPrimitive(it.key) }
        val reviews = local.running.filterIsInstance<RunningEntry.Task>().filter { it.supervisorReview }
        val fresh = local.finished.filter { it.fresh }
        val reviewOrder = actual["web_review"]?.jsonArray.orEmpty()
        val needs = lists["needs_you"]?.jsonArray
        val running = lists["running"]?.jsonArray
        return when {
            actual["web_verify"]?.jsonArray.orEmpty() != verify -> ProjectionRule.Verify
            actual["web_parked"]?.jsonArray.orEmpty() != parked -> ProjectionRule.Parked
            needs == null || needs.filterNot { it in verify } != local.needsYou.map { JsonPrimitive(it.key) } ||
                needs.size != local.needsYou.size + verify.size || !needs.containsAll(verify) -> ProjectionRule.NeedsYou
            running == null || running.filterNot { it in parked } != local.running.map { JsonPrimitive(it.key) } ||
                running.size != local.running.size + parked.size || !running.containsAll(parked) -> ProjectionRule.Running
            lists["supervisor_review"]?.jsonArray.orEmpty() != reviews.map { JsonPrimitive(it.key) } -> ProjectionRule.Review
            actual["shelved"] != JsonArray(local.shelved.map { JsonPrimitive(it.key) }) -> ProjectionRule.Shelved
            actual["finished"]?.jsonArray.orEmpty() != local.finished.map { JsonPrimitive(it.key) } -> ProjectionRule.Finished
            actual["finished_new"]?.jsonArray.orEmpty() != fresh.map { JsonPrimitive(it.key) } -> ProjectionRule.Fresh
            actual["activity"]?.jsonObject.orEmpty() != activity(local.running) -> ProjectionRule.Activity
            // Android shows reviews inline: check their order above and membership in the separate review tray.
            reviewOrder.size != reviews.size || reviewOrder.toSet() != reviews.mapTo(HashSet()) { JsonPrimitive(it.key) } -> ProjectionRule.Tray
            actual["tray"] != tray(local, todos, plans, now, reviewOrder) -> ProjectionRule.Tray
            else -> ProjectionRule.Match
        }
    }

    private fun activity(rows: List<RunningEntry>) = buildJsonObject {
        for (row in rows) {
            val work = when (row) {
                is RunningEntry.Task -> row.activity
                is RunningEntry.Agent -> row.activity
            }
            if (work == null) {
                if (row is RunningEntry.Task && row.waiting) put(row.key, JsonNull)
                continue
            }
            put(row.key, buildJsonObject {
                put("tasks", work.tasks)
                put("subagents", work.subagents)
                put("workflows", work.workflows)
                work.workflow?.takeUnless { it.phase.isNullOrEmpty() }?.let {
                    put("phase", it.phase)
                    put("progress", WorkflowTimeline.counts(it))
                }
            })
        }
    }

    private fun tray(local: AssistantEntries, todos: List<Todo>, plans: Collection<TaskPlan>, now: Long,
        reviewOrder: List<JsonElement>): JsonObject {
        val byId = todos.associateBy { it.id }
        val running = local.running.filterNot { it is RunningEntry.Task && it.supervisorReview }
        val hidden = running.filterIsInstance<RunningEntry.Task>().filter { isNotStartedPersonalTask(it, byId, plans) }.mapTo(HashSet()) { it.key }
        val counted = running.filterNot { it.key in hidden }.mapTo(HashSet()) { root(it, local.runningRoots) ?: it.key }
        val parkedRoots = buildMap {
            for (group in groupParkedTasks(local.parked, todos, now)) {
                for (child in group.subtasks) put(child.key, group.item.key)
            }
        }
        return buildJsonObject {
            put("running", entry(counted.size, running.map { row(it.key, root(it, local.runningRoots), it.key in hidden) },
                local.shelved.map { row(it.key, root(it, local.runningRoots)) }))
            put("review", entry(reviewOrder.size, reviewOrder.map { buildJsonObject { put("key", it) } }))
            put("verify", entry(local.verify.size, local.verify.map { row(it.key) }))
            put("parked", entry(local.parkedCount, local.parked.map { row(it.key, parkedRoots[it.key]) }))
            put("finished", entry(local.finished.count { it.fresh }, local.finished.map { row(it.key, fresh = it.fresh) }))
        }
    }

    private fun root(row: RunningEntry, roots: Map<String, String>): String? {
        if (row !is RunningEntry.Task) return null
        return roots[row.todo.id]?.takeIf { it != row.todo.id }?.let { "task:$it" }
    }

    private fun row(key: String, root: String? = null, uncounted: Boolean = false, fresh: Boolean = false) = buildJsonObject {
        put("key", key)
        if (root != null) put("root", root)
        if (uncounted) put("uncounted", true)
        if (fresh) put("fresh", true)
    }

    private fun entry(count: Int, rows: List<JsonObject>, shelved: List<JsonObject> = emptyList()) = buildJsonObject {
        put("n", count)
        if (rows.isNotEmpty()) put("rows", JsonArray(rows))
        if (shelved.isNotEmpty()) put("shelved", JsonArray(shelved))
    }
}
