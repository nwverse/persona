package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.domain.tasks.NeedsYouEntry
import persona.core.domain.tasks.PassedUpFrom
import persona.core.domain.tasks.isPassedUpFrom
import persona.core.domain.tasks.otherConversations
import persona.core.rustcore.RustCoreProjections

internal class ShadowPassedUpCardsAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::passedUpCards,
) {
    // The task host holds the same pending snapshot as trayRequests, before ownership filtering, in
    // its hub's raw keys. Only the default manager and a fully represented leader set are replayable.
    fun observe(main: String?, conversation: String, manager: String?, choice: AssistantManagerChoice.Choice,
        sessions: List<Session>, pending: List<Interaction>, from: PassedUpFrom, own: List<Interaction>,
        asking: List<NeedsYouEntry> = emptyList()) =
        worker.submit(ProjectionKind.PassedUpCards, { sessions.size + pending.size + from.silenced.size + asking.size }) {
            val owner = manager ?: choice.shown
            if (main.isNullOrBlank() || conversation.isBlank() || owner != choice.defaultId || owner.isBlank() ||
                main.length > 512 || conversation.length > 512 || owner.length > 512 ||
                from.conversations.size > MAX_PROJECTION_RECORDS || own.size > MAX_PROJECTION_RECORDS ||
                from.silenced.any { it.length > 1024 || GroupKeys.pathNamespace(it) != null } ||
                sessions.any { it.machineId.length > 512 || it.sessionId.length > 512 || (it.manager?.length ?: 0) > 512 } ||
                pending.any { !bounded(it) || it.sessionId == conversation && it.machineId != "hub" } ||
                own.any { GroupKeys.namespaceOf(it.machineId) != null } ||
                !validKeys(sessions, pending, owner) || !comparableRows(asking, pending, from) ||
                main == conversation && from.conversations != otherConversations(sessions, main, owner, choice.defaultId)) {
                return@submit ProjectionRule.Unsupported
            }
            val input = buildJsonObject {
                put("main", main)
                put("lead", conversation)
                put("manager", owner)
                put("sessions", JsonArray(sessions.map { row -> buildJsonObject {
                    put("machine_id", row.machineId)
                    put("session_id", row.sessionId)
                    put("manager", row.manager)
                    put("assistant", row.assistant)
                    put("hidden_by_directory", row.hiddenByDirectory)
                    put("session_hidden", row.sessionHidden)
                } }))
                // The resolved mute set includes individual asker reads and space exceptions.
                put("mutes", buildJsonObject { put("sessions", JsonArray(from.silenced.map(::JsonPrimitive))) })
                put("interactions", JsonArray(pending.map(::card)))
            }
            val rawInput = input.toString()
            if (rawInput.length > 512 * 1024 || rawInput.encodeToByteArray().size > 512 * 1024) return@submit ProjectionRule.Unsupported
            projectRawSnapshot(rawInput, project, strict = true) { raw ->
                val result = raw.jsonObject
                check(result.size == 2)
                val listed = result.getValue("main").jsonArray.map { it.strictText() }
                val lead = result.getValue("lead").jsonArray.map { it.strictText() }
                val ids = own.map { it.id }
                if (lead != ids || main == conversation && listed != ids) ProjectionRule.CardOwnership else ProjectionRule.Match
            }
        }

    private fun validKeys(sessions: List<Session>, cards: List<Interaction>, owner: String): Boolean {
        fun valid(key: SessionKey) = key.machineId.isNotBlank() && '/' !in key.machineId && key.sessionId.isNotBlank()
        val rows = HashSet<SessionKey>()
        if (sessions.any { !valid(it.key) || !rows.add(it.key) }) return false
        val seen = HashSet<Pair<String, String>>()
        return cards.all { it.id.isNotBlank() && it.kind.isNotBlank() && seen.add((it.manager ?: owner) to it.id) &&
            (it.sessionId.isEmpty() || valid(it.sessionKey)) }
    }

    // The native projection knows conversation ownership but not tasks. If the tray already
    // assigned a passed-up card to a task or Agent, comparing own alone would count it twice.
    private fun comparableRows(asking: List<NeedsYouEntry>, cards: List<Interaction>, from: PassedUpFrom): Boolean {
        if (asking.isEmpty() || from.conversations.isEmpty()) return true
        val ids = HashSet<String>()
        var remaining = MAX_PROJECTION_RECORDS
        for (row in asking) {
            val asks = when (row) {
                is NeedsYouEntry.Task -> row.asks
                is NeedsYouEntry.Agent -> row.asks
                else -> return false
            }
            remaining -= asks.size
            if (remaining < 0) return false
            asks.mapTo(ids) { it.id }
        }
        return cards.none { it.id in ids && it.isPassedUpFrom(from) }
    }

    private fun bounded(c: Interaction): Boolean {
        val d = c.delegate
        return listOf(c.id, c.machineId, c.sessionId, c.manager, c.kind, c.foldedUnder, c.mirrorOf, c.answerDelivery)
            .all { (it?.length ?: 0) <= 512 } && (d == null ||
            listOf(d.what, d.whyNow, d.recommend, d.cost, d.reason, d.deadline).all { (it?.length ?: 0) <= 4096 })
    }

    private fun card(c: Interaction) = buildJsonObject {
        put("id", c.id)
        put("machine_id", c.machineId)
        put("session_id", c.sessionId)
        put("kind", c.kind)
        put("manager", c.manager)
        put("folded_under", c.foldedUnder)
        put("mirror_of", c.mirrorOf)
        put("answer_delivery", c.answerDelivery)
        put("delegating", c.delegating)
        // Only whitespace matters. Keep it verbatim so that different blankness rules remain observable.
        c.delegate?.let { words -> put("delegate", buildJsonObject {
            fun presence(text: String?) = text?.let { value ->
                if (value.all { it.isWhitespace() || it == '\u0085' }) value else "present"
            }
            put("what", presence(words.what))
            put("why_now", presence(words.whyNow))
            put("recommend", presence(words.recommend))
            put("cost", presence(words.cost))
            put("reason", presence(words.reason))
            put("deadline", presence(words.deadline))
        }) }
    }
}
