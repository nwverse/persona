package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.api.HubPreferenceSet
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.sort.NeedsYouRow
import persona.core.domain.sort.needsYouBadgeRows
import persona.core.domain.sort.needsYouCards
import persona.core.domain.sort.needsYouRows
import persona.core.domain.sort.needsYouWaiting
import persona.core.rustcore.RustCoreProjections

/** Replay the same old-hub inventory that produced [viewed], not a roster with manager views stripped. */
internal class ShadowNeedsYouAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::needsYou,
) {
    fun observe(raw: List<Session>, cards: List<Interaction>, muted: HubPreferenceSet, viewed: List<Session>) =
        worker.submit(ProjectionKind.NeedsYou, raw.size + cards.size) {
            val manager = raw.firstOrNull()?.manager.orEmpty()
            val byKey = viewed.associateBy { it.key }
            // One pairing and manager only. A paged-out asker or ancestor cannot be reconstructed from its card.
            if (raw.any { it.view != null || it.manager.orEmpty() != manager || it.foldedUnderKey?.let { key -> key !in byKey } == true } ||
                cards.any { (it.manager ?: manager) != manager || (it.sessionId.isNotEmpty() && it.sessionKey !in byKey) }) {
                return@submit ProjectionRule.Unsupported
            }
            val mutes = AgentPreferences(muted.spaces, muted.sessions, muted.allowed)
            val rows = needsYouRows(needsYouCards(cards, byKey), needsYouWaiting(viewed))
            val badge = needsYouBadgeRows(rows, byKey, mutes)
            val homes = badge.count { byKey[it.key]?.bot?.home == true }
            val input = buildJsonObject {
                put("sessions", JsonArray(raw.map(::session)))
                put("interactions", JsonArray(cards.map(::card)))
                put("mutes", preferenceKeys(muted.sessions, muted.spaces, muted.allowed))
                put("quiet", JsonArray(emptyList())) // Android carries quiet on the session itself.
            }
            projectSnapshot(input, project) { output ->
                val actual = output.jsonObject
                when {
                    actual["rows"] != ordered(rows) -> ProjectionRule.Rows
                    actual["badge_rows"] != ordered(badge) -> ProjectionRule.BadgeRows
                    actual["badge"] != JsonPrimitive(badge.size) || actual["header"] != JsonPrimitive(badge.size) ||
                        (actual["bot_homes"] ?: JsonPrimitive(0)) != JsonPrimitive(homes) -> ProjectionRule.Badge
                    else -> ProjectionRule.Match
                }
            }
        }

    private fun ordered(rows: List<NeedsYouRow>) = JsonArray(rows.map { row ->
        buildJsonObject {
            put("id", row.id)
            put("cards", JsonArray(row.cards.map { JsonPrimitive(it.id) }))
        }
    })

    private fun session(s: Session) = buildJsonObject {
        put("machine_id", s.machineId)
        put("session_id", s.sessionId)
        put("state", s.state)
        put("status", s.status)
        put("state_since", s.stateSince)
        put("updated_at", s.updatedAt)
        put("space_name", s.spaceName)
        put("folded_under", s.foldedUnder)
        put("folded_under_machine_id", s.foldedUnderMachineId)
        put("assistant", s.assistant)
        put("hidden_by_directory", s.hiddenByDirectory)
        put("session_hidden", s.sessionHidden)
        put("hidden_in_agents", s.hiddenInAgents)
        put("quiet", s.quiet)
        put("archived", s.archived)
        if (s.bot?.home == true) put("bot", buildJsonObject { put("home", true) })
    }

    private fun card(c: Interaction) = buildJsonObject {
        put("id", c.id)
        put("machine_id", c.machineId)
        put("session_id", c.sessionId)
        put("kind", c.kind)
        put("created_at", c.createdAt)
        put("mirror_of", c.mirrorOf)
        put("delegating", c.delegating)
        put("answer_delivery", c.answerDelivery)
    }
}
