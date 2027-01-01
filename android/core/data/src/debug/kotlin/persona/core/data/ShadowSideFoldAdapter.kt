package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import persona.core.contracts.AgentState
import persona.core.contracts.FoldedAs
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.domain.sort.AgentSession
import persona.core.domain.sort.SideRollup
import persona.core.domain.sort.isFoldedSide
import persona.core.domain.sort.isSubtask
import persona.core.domain.sort.sideHome
import persona.core.rustcore.RustCoreProjections

/** The hub already placed these rows. Never try to infer a fresh hierarchy from a partial list. */
internal class ShadowSideFoldAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::sideFold,
) {
    fun rows(rows: List<AgentSession>, listed: List<AgentSession>, hierarchy: Boolean) =
        worker.submit(ProjectionKind.SideFold, rows.size) {
            val byKey = rows.associateBy { it.session.key }
            val first = rows.firstOrNull()?.session ?: return@submit ProjectionRule.Unsupported
            if (byKey.size != rows.size || listed.size > MAX_PROJECTION_RECORDS || rows.any {
                val s = it.session
                !valid(s, first) || s.archived || (s.isSubtask && (!s.isSubagent || !(hierarchy || it.hierarchyKnown)))
            }) return@submit ProjectionRule.Unsupported
            // A local Seen mark can replace the hub's counts. The page operation has no held-side override.
            if (listed.any { it.session.children != byKey[it.session.key]?.session?.children }) return@submit ProjectionRule.Unsupported
            val input = buildJsonObject {
                put("paged", true)
                put("sessions", JsonArray(rows.map { session(it.session) }))
                put("interactions", JsonArray(emptyList()))
            }
            projectSnapshot(input, project) { output ->
                val expected = JsonArray(listed.map { row -> buildJsonObject {
                    put("id", row.session.key.path)
                    put("state", row.state.wire)
                } })
                if (output.jsonObject == page(rows = expected)) ProjectionRule.Match else ProjectionRule.Rows
            }
        }

    /** Compare the held side panel, not its client-only recency sort. The child page is flat under one parent. */
    fun panel(parent: Session?, children: List<Session>, sides: List<Session>, rollup: SideRollup) =
        worker.submit(ProjectionKind.SidePanel, children.size + 1) {
            if (parent == null || !valid(parent, parent) || parent.isFoldedSide || parent.archived ||
                children.any { !valid(it, parent) || it.foldedUnderKey != parent.key || it.archived } ||
                children.distinctBy { it.key }.size != children.size || sides.size > children.size) return@submit ProjectionRule.Unsupported
            val held = children.filter { it.foldedAs == FoldedAs.SIDE }
            // A through-child can affect the panel state but is not part of Rust's own-side counts.
            if (held.isEmpty() || held.any { it.assistant != parent.assistant || it.isSubagent } ||
                children.any { !it.foldedSide.isNullOrEmpty() && it.agentState == AgentState.NeedsYou }) {
                return@submit ProjectionRule.Unsupported
            }
            val input = buildJsonObject {
                put("sessions", JsonArray(listOf(session(parent)) + held.map { session(it, parent.sessionId) }))
                put("interactions", JsonArray(emptyList()))
            }
            projectSnapshot(input, project) { result ->
                val fold = result.jsonObject.getValue("fold").jsonObject
                val counts = fold.getValue(parent.key.path).jsonObject.getValue("children").jsonObject
                val members = fold - parent.key.path
                val placement = buildJsonObject { put("folded_under", parent.sessionId); put("folded_as", FoldedAs.SIDE) }
                when {
                    members.size != sides.size || members != sides.associate { it.key.path to placement } -> ProjectionRule.SideMembers
                    counts["sides"] != JsonPrimitive(rollup.count) ||
                        ((counts["sides_needs_you"]?.jsonPrimitive?.int ?: 0) > 0) != rollup.needsYou -> ProjectionRule.SideRollup
                    else -> ProjectionRule.Match
                }
            }
        }

    /** A card can be off-page. Its stamped row home and answering chat are distinct from page visibility. */
    fun routes(cards: List<Interaction>, enabled: Boolean) = worker.submit(ProjectionKind.CardRoutes, cards.size) {
        if (!enabled || cards.distinctBy { it.id }.size != cards.size || cards.any {
            !id(it.id) || !valid(it.machineId, it.sessionId, it.foldedUnderMachineId, it.foldedUnder, it.foldedAs, it.foldedSide)
        }) return@submit ProjectionRule.Unsupported
        val input = buildJsonObject {
            put("paged", true)
            put("sessions", JsonArray(emptyList()))
            put("interactions", JsonArray(cards.map { card -> buildJsonObject {
                put("id", card.id)
                put("machine_id", card.machineId)
                put("session_id", card.sessionId)
                put("folded_under", card.foldedUnder)
                put("folded_as", card.foldedAs)
                put("folded_side", card.foldedSide)
            } }))
        }
        projectSnapshot(input, project) { output ->
            val expected = JsonArray(cards.map { card -> buildJsonObject {
                put("id", card.id)
                put("home", card.homeKey.path)
                put("chat", (card.sideHome ?: card.homeKey).path)
            } })
            if (output.jsonObject == page(cards = expected)) ProjectionRule.Match else ProjectionRule.CardRoutes
        }
    }

    private fun page(rows: JsonArray = JsonArray(emptyList()), cards: JsonArray = JsonArray(emptyList())) = buildJsonObject {
        put("fold", JsonObject(emptyMap()))
        put("rows", rows)
        put("cards", cards)
    }

    private fun id(value: String) = value.length <= 512 && value.isNotBlank() && value.trim() == value

    private fun valid(machine: String, key: String, other: String?, under: String?, kind: String?, side: String?) =
        id(machine) && '/' !in machine && id(key) && (other.isNullOrEmpty() || other == machine) &&
            (kind.isNullOrEmpty() || kind == FoldedAs.WORKER || kind == FoldedAs.SIDE) &&
            (if (under.isNullOrEmpty()) kind.isNullOrEmpty() && side.isNullOrEmpty() else id(under) && under != key) &&
            (side.isNullOrEmpty() || id(side) && kind != FoldedAs.SIDE)

    private fun valid(s: Session, first: Session) = valid(s.machineId, s.sessionId, s.foldedUnderMachineId,
        s.foldedUnder, s.foldedAs, s.foldedSide) && s.manager == first.manager &&
        GroupKeys.namespaceOf(s.machineId) == GroupKeys.namespaceOf(first.machineId) && s.agentState != AgentState.Unknown

    private fun session(s: Session, panelParent: String? = null) = buildJsonObject {
        put("machine_id", s.machineId)
        put("session_id", s.sessionId)
        put("state", s.agentState.wire)
        put("assistant", s.assistant)
        put("awaits_reply", s.awaitsReply)
        put("is_subagent", s.isSubagent)
        if (panelParent != null) put("parent_agent_id", panelParent) else {
            put("folded_under", s.foldedUnder)
            s.children?.let { put("children", JsonCodec.encodeToJsonElement(it)) }
        }
    }
}
