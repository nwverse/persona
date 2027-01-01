package persona.core.data

import java.time.Instant
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import persona.core.contracts.GroupKeys
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.rustcore.RustCoreProjections

/** Compare membership and rank before the hub's archived hits are merged. Android has no local numeric score. */
internal class ShadowSessionSearchAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::sessionSearch,
) {
    fun observe(query: String, sessions: List<Session>, covered: Set<String?>, machines: Map<String, String>,
        pins: Set<String>, now: Instant, local: List<Session>, limit: Int) =
        worker.submit(ProjectionKind.SessionSearch, sessions.size) {
            // A hub answer covers an entire namespace. Do not feed ranked or archived server hits back to Rust.
            val candidates = sessions.distinctBy { it.key }.filter {
                !it.assistant && !it.isSubagent && !it.archived && GroupKeys.namespaceOf(it.machineId) !in covered
            }
            if (candidates.isEmpty() && covered.isNotEmpty()) return@submit ProjectionRule.Unsupported
            val machineIds = candidates.mapTo(linkedSetOf()) { it.machineId }
            val input = buildJsonObject {
                put("query", query)
                put("now", now.toString())
                put("sessions", JsonArray(candidates.map(::session)))
                put("machines", JsonArray(machineIds.map { id ->
                    buildJsonObject { put("id", id); put("name", machines[id].orEmpty()) }
                }))
                put("pins", buildJsonObject { put("sessions", JsonArray(pins.map { JsonPrimitive(it) })) })
                // The local fallback has no independent card inventory; the published views carry pending state.
                put("interactions", JsonArray(emptyList()))
            }
            projectSnapshot(input, project) { output ->
                val actual = output.jsonArray.map { value ->
                    val hit = value.jsonObject
                    check(hit.getValue("score").jsonPrimitive.int in 1..105)
                    SessionKey(hit.getValue("machine_id").jsonPrimitive.content, hit.getValue("session_id").jsonPrimitive.content)
                }.take(limit)
                val expected = local.map { it.key }
                when {
                    actual == expected -> ProjectionRule.Match
                    actual.size != expected.size || actual.toSet() != expected.toSet() -> ProjectionRule.SearchMembership
                    else -> ProjectionRule.SearchOrder
                }
            }
        }

    private fun session(s: Session) = buildJsonObject {
        put("machine_id", s.machineId)
        put("session_id", s.sessionId)
        put("updated_at", s.updatedAt)
        put("state_since", s.stateSince)
        put("state", s.state)
        put("status", s.status)
        s.view?.let { put("view", JsonCodec.encodeToJsonElement(it)) }
        put("hidden_by_directory", s.hiddenByDirectory)
        put("session_hidden", s.sessionHidden)
        put("hidden_in_agents", s.hiddenInAgents)
        put("title", s.title)
        if (s.bot?.untitled == true) put("bot", buildJsonObject { put("untitled", true) })
        put("cwd", s.cwd)
        put("repo_root", s.repoRoot.orEmpty())
        put("workspace_cwd", s.workspaceCwd.orEmpty())
        put("space_name", s.spaceName.orEmpty())
        put("space_kind", s.spaceKind)
        put("slot_id", s.slotId)
        put("tab_id", s.tabId)
        put("slot_name", s.slotName)
        put("branch", s.branch.orEmpty())
        put("agent", s.agent.orEmpty())
        put("agent_name", s.agentName.orEmpty())
        put("agent_label", s.agentLabelHint.orEmpty())
        put("source_kind", s.sourceKind.orEmpty())
        put("launcher", s.launcher.orEmpty())
        put("model", s.model.orEmpty())
        put("activity", s.activity.orEmpty())
        put("pending_interactions", s.pendingInteractions)
        put("start_error", s.startError)
        put("start_error_code", s.startErrorCode)
        put("turn_error", s.turnError)
        put("turn_error_kind", s.turnErrorKind)
        put("attention_reason", s.attentionReason.orEmpty())
        put("failure_reason", s.failureReason.orEmpty())
        put("asks", s.asks.orEmpty())
        put("last_text", s.lastText.orEmpty())
        s.goal?.let { goal -> put("goal", buildJsonObject { put("objective", goal.objective) }) }
        s.todo?.let { todo -> put("todo", buildJsonObject { put("title", todo.title) }) }
        s.work?.let { work -> put("work", buildJsonObject {
            put("phase", work.phase)
            put("line", work.line.orEmpty())
            work.closeout?.let { close -> put("closeout", buildJsonObject {
                put("status", close.status)
                put("waiting", close.waiting.orEmpty())
                put("missing", close.missing.orEmpty())
            }) }
        }) }
    }
}
