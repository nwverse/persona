package persona.core.data

import java.time.Instant
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.JsonCodec
import persona.core.contracts.Todo
import persona.core.contracts.api.PersonalTodoItem
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoListSnapshot
import persona.core.contracts.generated.TodoBoardDue
import persona.core.contracts.generated.TodoBoardDueKey
import persona.core.domain.tasks.TodoDueSection
import persona.core.domain.tasks.consumeBoardDue
import persona.core.domain.tasks.dueBoundaryDelayMs
import persona.core.domain.tasks.parseDueBoundary
import persona.core.rustcore.RustCoreProjections

/** Observe the single published response after hub merging, not the store's independently updated flows. */
internal class ShadowDueTasks(private val delegate: TasksApi, private val observer: ShadowDueGroupsAdapter) : TasksApi by delegate {
    override suspend fun todoList(): TodoListSnapshot {
        val snapshot = delegate.todoList()
        snapshot.board?.due?.let { observer.board(it, snapshot.todos, Instant.now()) }
        return snapshot
    }
}

internal class ShadowDueGroupsAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::dueGroups,
) {
    // The shared timer has no production subscriber. Sample its first step at the actual read instant;
    // do not start a timer, repeat the network request or change the store's refresh cadence.
    fun board(due: TodoBoardDue, todos: List<Todo>, now: Instant) {
        waitStep(due.nextBoundary, now, 0)
        worker.submit(ProjectionKind.DueBoard, { records(due, todos.size) }) {
            if (todos.any { it.id.isBlank() || it.id.length > 512 }) return@submit ProjectionRule.Unsupported
            val byId = todos.associateBy { it.id }
            val local = consumeBoardDue(due, byId)
            // The board displays the supplied total verbatim; the core clamps it to the drawn count.
            if (local.any { it.count < it.items.size }) return@submit ProjectionRule.Unsupported
            val items = byId.values.map { row ->
                meta(row.id, row.dueAt != null || row.dueDate != null, row.doneAt != null,
                    !row.startError.isNullOrBlank(), !row.somedayUntil.isNullOrBlank())
            }
            compare(due, items, false, local, Todo::id)
        }
    }

    fun waitStep(raw: String?, now: Instant, tried: Int) = worker.submit(ProjectionKind.DueWait, 1) {
        val boundary = parseDueBoundary(raw)
        val local = boundary?.let { dueBoundaryDelayMs(it, now, tried) }
        val request = buildJsonObject {
            put("operation", "wait")
            put("boundary_ms", boundary?.toEpochMilli())
            put("now_ms", now.toEpochMilli())
            put("tried", tried)
        }
        projectSnapshot(request, project, strict = true) { reply ->
            check(reply == JsonNull || reply is JsonPrimitive && !reply.isString && reply.content.toLong() >= 0)
            if (reply == (local?.let(::JsonPrimitive) ?: JsonNull)) ProjectionRule.Match else ProjectionRule.DueDelay
        }
    }

    fun personal(due: TodoBoardDue, shown: List<PersonalTodoItem>, narrowed: Boolean,
        read: () -> List<TodoDueSection<PersonalTodoItem>>) = worker.submit(ProjectionKind.DuePersonal, { records(due, shown.size) }) {
        if (shown.any { it.id.raw.isBlank() || it.id.raw.length > 512 }) return@submit ProjectionRule.Unsupported
        val sections = read()
        // The personal reader keeps visible future keys and repeated items; the board join drops
        // them. They are outside the common contract. Never change the screen's rows to force parity.
        val drawn = HashSet<String>()
        if (sections.any { section -> section.key !in TodoBoardDueKey.ALL || section.items.any { !drawn.add(it.id.raw) } }) {
            return@submit ProjectionRule.Unsupported
        }
        val items = shown.map { row ->
            meta(row.id.raw, row.dueAt != null || row.dueDate != null, row.doneAt != null, false, !row.somedayUntil.isNullOrBlank())
        }
        compare(due, items, narrowed, sections) { it.id.raw }
    }

    private fun records(due: TodoBoardDue, shown: Int): Int {
        var count = shown.toLong() + due.groups.size
        for (group in due.groups) {
            count += group.todoIds.size
            if (count > MAX_PROJECTION_RECORDS || group.key.raw.length > 128 || group.todoIds.any { it.raw.length > 512 }) return -1
        }
        return count.toInt()
    }

    private fun meta(id: String, hasDue: Boolean, done: Boolean, failed: Boolean, someday: Boolean) = buildJsonObject {
        put("id", id)
        put("hasDue", hasDue)
        put("done", done)
        put("failedStart", failed)
        put("someday", someday)
    }

    // Unlike the network codec, the replay needs todo_ids even on empty groups.
    private val codec = Json(JsonCodec) { encodeDefaults = true }

    private fun <T> compare(due: TodoBoardDue, items: List<JsonObject>, narrowed: Boolean,
        local: List<TodoDueSection<T>>, id: (T) -> String): ProjectionRule {
        val request = buildJsonObject {
            put("operation", "join")
            put("groups", codec.encodeToJsonElement(due.groups))
            put("items", JsonArray(items))
            put("narrowed", narrowed)
        }
        return projectSnapshot(request, project, strict = true) { reply ->
            val result = reply.jsonObject
            val buckets = result.getValue("buckets").jsonArray
            check(result.size == 5 && result.getValue("usedServerBuckets") == JsonPrimitive(true))
            val all = result.getValue("bucketedIds").jsonArray.map { it.strictText() }
            val undated = result.getValue("undatedIds").jsonArray.map { it.strictText() }
            check(result.getValue("undatedCount") == JsonPrimitive(undated.size))
            val expected = local.map { section -> buildJsonObject {
                put("key", section.key.raw)
                put("titleKey", "todo_due_group_${section.key.raw}")
                put("displayCount", section.count)
                put("ids", JsonArray(section.items.map { JsonPrimitive(id(it)) }))
            } }
            val metadata = items.associateBy { it.getValue("id").strictText() }
            val expectedUndated = all.filter { key ->
                val row = metadata[key] ?: return@projectSnapshot ProjectionRule.DueSections
                row["hasDue"] == JsonPrimitive(false) && row["someday"] == JsonPrimitive(false) &&
                    (row["done"] == JsonPrimitive(false) || row["failedStart"] == JsonPrimitive(true))
            }
            if (buckets == JsonArray(expected) && all == local.flatMap { it.items }.map(id) && undated == expectedUndated) {
                ProjectionRule.Match
            } else ProjectionRule.DueSections
        }
    }
}
