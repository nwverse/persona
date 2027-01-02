package persona.core.data

import java.time.Instant
import java.time.ZoneId
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import persona.core.contracts.AgentState
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.Todo
import persona.core.domain.tasks.Triage
import persona.core.domain.tasks.TriageResult
import persona.core.domain.tasks.hasOpenPR
import persona.core.domain.tasks.isSupersededFailedStart
import persona.core.domain.tasks.relatedKeys
import persona.core.domain.tasks.triageTodos
import persona.core.rustcore.RustCoreProjections

/** Observe the actual decision before Seen. The list reader and related-key reader run only on the worker. */
internal class ShadowTriageAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::triage,
) {
    fun observe(todo: Todo, sessions: Collection<Session>, now: Long, local: Triage, restoredAt: Long = 0) =
        worker.submit(ProjectionKind.Triage, sessions.size + 1) {
            if (!comparableTasks(listOf(todo), sessions) || unsupported(todo, now) || ambiguousState(sessions)) {
                return@submit ProjectionRule.Unsupported
            }
            val input = buildJsonObject {
                put("todo", taskRecord(todo, ZoneId.systemDefault()))
                put("sessions", JsonArray(sessions.map(::taskSession)))
                put("now", Instant.ofEpochMilli(now).toString())
                if (restoredAt > 0) put("restored_at", Instant.ofEpochMilli(restoredAt).toString())
            }
            projectSnapshot(request("triage", input), project) {
                val actual = it.jsonObject
                when {
                    actual["section"] != wire(local.section) -> ProjectionRule.Section
                    actual["rule"] != wire(local.rule) -> ProjectionRule.Decision
                    Instant.parse(actual.getValue("last").jsonPrimitive.content).toEpochMilli() != local.last -> ProjectionRule.LastActivity
                    else -> ProjectionRule.Match
                }
            }
        }

    fun groups(todos: List<Todo>, sessions: List<Session>, cards: List<Interaction>, now: Long,
        restored: Map<String, Long>, quiet: Boolean = true) = worker.submit(ProjectionKind.TriageGroups, todos.size + sessions.size + cards.size) {
        // There is no pending-card ownership, local restore map or parent roll-up in the shared list operation.
        if (!comparableTasks(todos, sessions, cards) || ambiguousState(sessions) ||
            todos.any { unsupported(it, now) || it.id in restored || !it.partOf.isNullOrBlank() }) {
            return@submit ProjectionRule.Unsupported
        }
        val pending = cards.mapTo(HashSet()) { it.sessionKey } + cards.map { it.homeKey }
        if (todos.any { t -> t.agents.any { it.isCurrent && it.key in pending } }) return@submit ProjectionRule.Unsupported
        val zone = ZoneId.systemDefault()
        val input = buildJsonObject {
            put("todos", JsonArray(todos.map { taskRecord(it, zone) }))
            put("sessions", JsonArray(sessions.map(::taskSession)))
            put("now", Instant.ofEpochMilli(now).toString())
            put("include_quiet", quiet)
        }
        projectSnapshot(request("groups", input), project) {
            val byKey = sessions.associateBy { it.key }
            val local = triageTodos(todos, byKey::get, now, quiet = quiet, zone = zone)
            val actual = it.jsonObject
            when {
                actual["sections"] != sections(local) -> ProjectionRule.Groups
                actual["open"] != JsonPrimitive(local.open) || actual["shelved"] != JsonPrimitive(local.shelved) ||
                    actual["finished"] != JsonPrimitive(local.finished) || actual["cancelled"] != JsonPrimitive(local.cancelled) -> ProjectionRule.Counts
                else -> ProjectionRule.Match
            }
        }
    }

    fun related(todo: Todo) = worker.submit(ProjectionKind.Related, 1) {
        if (!todo.hasTaskIdentity()) return@submit ProjectionRule.Unsupported
        // Identity alone needs no session inventory, manager fallback or clock.
        val input = buildJsonObject { put("todo", buildJsonObject {
            put("id", todo.id)
            put("title", todo.title)
            put("created_at", todo.createdAt)
            put("updated_at", todo.updatedAt)
            put("pr_url", todo.prUrl)
            put("plan_id", todo.planId)
        }) }
        projectSnapshot(request("related", input), project) {
            if (it.jsonObject["keys"] == Json.encodeToJsonElement(todo.relatedKeys())) ProjectionRule.Match else ProjectionRule.RelatedKeys
        }
    }

    // Session decoding fills in absent state from status. Once that happens we cannot tell an explicit
    // idle state from a legacy idle row whose pending count takes precedence only in the Kotlin reader.
    private fun ambiguousState(sessions: Collection<Session>) = sessions.any {
        (it.pendingInteractions > 0 || it.status == "blocked") && it.agentState != AgentState.NeedsYou
    }

    private fun unsupported(t: Todo, now: Long) = t.isSupersededFailedStart() || t.agents.any { it.dismissedAt != null } ||
        (t.view?.steps?.total ?: 0) > 0 || (t.supervision?.state == "parked" && !t.hasOpenPR(now))

    private fun request(operation: String, input: JsonObject) = buildJsonObject {
        put("operation", operation)
        put("input", input)
    }

    private fun wire(value: Enum<*>) = JsonPrimitive(value.name.replace(Regex("([a-z])([A-Z])"), "$1_$2").lowercase())

    private fun sections(local: TriageResult) = buildJsonObject {
        local.sections.forEach { (section, groups) ->
            if (groups.isNotEmpty()) put(wire(section).content, JsonArray(groups.map { group ->
                JsonArray(group.members.map { JsonPrimitive(it.id) })
            }))
        }
    }
}
