package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.domain.sort.AgentBotLine
import persona.core.domain.sort.waitsForYou
import persona.core.rustcore.RustCoreProjections

internal class ShadowAgentBotsAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::agentBots,
) {
    // The core ranks rows, not search results. Keep the reader's membership but restore the input order.
    // Two hubs can publish the same row ID. Do not conflate their pins or use a roster ID instead.
    fun order(input: List<AgentBot>, local: List<AgentBot>) = worker.submit(ProjectionKind.BotOrder, input.size) {
        if (local.size > input.size || input.any { it.id.length > 512 || it.machineId.length > 512 }) {
            return@submit ProjectionRule.Unsupported
        }
        val keys = local.mapTo(HashSet()) { it.machineId to it.id }
        val rows = input.filter { (it.machineId to it.id) in keys }
        if (rows.size != local.size || keys.size != local.size || rows.any { it.id.isBlank() } ||
            rows.mapTo(HashSet()) { it.id }.size != rows.size) return@submit ProjectionRule.Unsupported
        // Native ordering sees only status. A row without a bot ID can still wait on the user.
        if (rows.any { it.waitsForYou != (it.status == AgentBotStatus.NeedsYou) }) return@submit ProjectionRule.Unsupported
        val request = buildJsonObject {
            put("operation", "order")
            put("rows", JsonArray(rows.map { bot -> buildJsonObject {
                put("id", bot.id)
                put("status", bot.status.wire)
                put("rankTimeMs", bot.activeAtMs)
            } }))
            put("pins", JsonArray(rows.filter { it.pinned }.map { JsonPrimitive(it.id) }))
        }
        projectSnapshot(request, project, strict = true) { reply ->
            val result = reply.jsonObject
            check(result.size == 2)
            val order = result.getValue("order").jsonArray.map { it.strictText() }
            val count = result.getValue("needsYou")
            check(count is JsonPrimitive && !count.isString && count.content.toInt() in 0..rows.size)
            when {
                order != local.map { it.id } -> ProjectionRule.BotRank
                count != JsonPrimitive(local.count(AgentBot::waitsForYou)) -> ProjectionRule.BotWaiting
                else -> ProjectionRule.Match
            }
        }
    }

    // The client has the published row, not the node's raw roster, folder or connection. Check only
    // line normalization and selection under the published status. Never infer permission or availability.
    fun line(bot: AgentBot, local: AgentBotLine?) = worker.submit(ProjectionKind.BotLine, { 1 + bot.waiting.size }) {
        val id = bot.botId ?: return@submit ProjectionRule.Unsupported
        // A blocked approval can have zero items. With no item the roster cannot encode an ask,
        // even if an older hub kept its words. A registration title and ID are capped in bytes.
        if (bot.blocked || bot.needsYou < 0 || bot.needsYou == 0 && bot.ask != null && bot.status == AgentBotStatus.NeedsYou ||
            listOf(id, bot.name).any { it.length > 200 || it.isBlank() || it.encodeToByteArray().size > 200 } ||
            bot.machineId.length > 512 || bot.machineId.isBlank() || bot.name.trim() != bot.name ||
            bot.waiting.any { it.id.length > 256 || it.id.isBlank() } || bot.waiting.mapTo(HashSet()) { it.id }.size != bot.waiting.size ||
            listOfNotNull(bot.preview, bot.ask, bot.purpose).any { it.length > 400 || it == "NO_REPLY" ||
                it.codePointCount(0, it.length) > 200 }) return@submit ProjectionRule.Unsupported
        val request = buildJsonObject {
            put("operation", "row")
            // No home or send capability is asserted. The row reader still normalizes all three lines.
            put("computer", buildJsonObject { put("id", bot.machineId); put("reachable", false) })
            put("roster", buildJsonObject {
                put("bot_id", id)
                put("name", bot.name)
                put("last_active_ms", bot.activeAtMs)
                put("needs_you", bot.needsYou)
                put("last_said", bot.preview.orEmpty())
                put("specialty", bot.purpose.orEmpty())
                put("ask", bot.ask.orEmpty())
                put("waiting", JsonArray(bot.waiting.map { q -> buildJsonObject { put("id", q.id) } }))
            })
        }
        projectSnapshot(request, project, strict = true) { reply ->
            val row = reply.jsonObject
            val fields = row.getValue("bot").jsonObject
            check(row.getValue("canSend") == JsonPrimitive(false) && row.getValue("rankTimeMs") == JsonPrimitive(bot.activeAtMs))
            check(fields.getValue("botId").strictText() == id && fields.getValue("machineId").strictText() == bot.machineId &&
                fields.getValue("needsYou") == JsonPrimitive(bot.needsYou))
            val waiting = fields["waiting"]?.jsonArray.orEmpty().map { it.jsonObject.getValue("id").strictText() }
            val words = when (bot.status) {
                AgentBotStatus.Idle -> row["previewText"] ?: fields["purpose"]
                AgentBotStatus.NeedsYou -> if (waiting.isEmpty()) fields["ask"] else null
                else -> null
            }
            val projected = when {
                words != null -> AgentBotLine.Words(words.strictText())
                bot.status != AgentBotStatus.Idle -> AgentBotLine.State(bot.status)
                else -> null
            }
            when {
                waiting != bot.waiting.map { it.id } -> ProjectionRule.BotWaiting
                projected != local || row.getValue("title").strictText() != bot.name -> ProjectionRule.BotWords
                else -> ProjectionRule.Match
            }
        }
    }
}
