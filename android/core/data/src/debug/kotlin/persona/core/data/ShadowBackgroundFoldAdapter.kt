package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.parseTime
import persona.core.domain.lines.ChatLine
import persona.core.domain.tasks.AssistantConversation
import persona.core.domain.tasks.BackgroundFolding
import persona.core.domain.tasks.BackgroundRound
import persona.core.domain.tasks.InternalCardReview
import persona.core.domain.tasks.UnifiedBackgroundGroup
import persona.core.domain.tasks.UnifiedFoldMember
import persona.core.rustcore.RustCoreProjections

/** Observe one settled opening at the inline fold pass, before feed coalescing. The repository's
 * request policy and a server placeholder say nothing about the decision for a raw round. */
internal class ShadowBackgroundFoldAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::backgroundFold,
) {
    fun observe(snapshot: ChatSnapshot, projection: persona.core.domain.lines.ChatSnapshot, folding: BackgroundFolding,
        collaborationRoles: Boolean, local: AssistantConversation) =
        worker.submit(ProjectionKind.BackgroundFold, snapshot.items.size) {
            val active = folding.active
            if (!folding.rounds || !folding.unified || collaborationRoles || folding.leaderFocused ||
                folding.timelinePolicy != null || folding.timelineEntries.isNotEmpty() || snapshot.timelineEntries.isNotEmpty() ||
                !active?.activeToolUseIds.isNullOrEmpty() || !active?.activeInteractionIds.isNullOrEmpty() ||
                !active?.activePlanIds.isNullOrEmpty() || !snapshot.verified || !snapshot.anchored || snapshot.partial ||
                snapshot.loading || snapshot.loadingOlder || snapshot.pageError != null || snapshot.error != null ||
                snapshot.streamingItemIds.isNotEmpty() || snapshot.liveText.isNotEmpty() || snapshot.showingBeforeClear ||
                projection.liveTurnId != null || projection.lines.any { it is ChatLine.Work && it.live }) {
                return@submit ProjectionRule.Unsupported
            }
            val items = snapshot.items
            // AssistantConversation visits the entire page by seq. An out-of-order neighbor could
            // otherwise move across our slice and introduce an owner signal or a different receipt.
            for (i in 1 until items.size) if (items[i].seq < items[i - 1].seq) return@submit ProjectionRule.Unsupported
            val start = items.indexOfLast { it.role == "user" && it.kind == "text" && it.source != null }
            if (start < 0) return@submit ProjectionRule.Unsupported
            val opening = items[start]
            val turn = projection.turns.singleOrNull { it.id == opening.id } ?: return@submit ProjectionRule.Unsupported
            if (turn.users.singleOrNull()?.item?.item != opening || items.count { it.id == opening.id } != 1 ||
                (start > 0 && items[start - 1].kind == "image" && items[start - 1].role == "user")) {
                return@submit ProjectionRule.Unsupported
            }
            var end = start + 1
            while (end < items.size) {
                val next = items[end]
                if (next.role == "user" && next.kind in listOf("text", "image") && next.toolUseId == null) {
                    if (next.queued == true || next.withdrawn || next.wake == true || next.injected != null ||
                        next.kind != "text" || projection.turns.none { it.id == next.id }) return@submit ProjectionRule.Unsupported
                    break
                }
                end++
            }
            val round = items.subList(start, end)
            if (!supported(round, items)) return@submit ProjectionRule.Unsupported
            val folded = decision(local, opening) ?: return@submit ProjectionRule.Unsupported
            val input = buildJsonObject {
                put("items", JsonArray(round.map { item ->
                    // Keep model, usage, source fingerprints and display-only fields out of the replay.
                    val row = Item(id = item.id, seq = item.seq, ts = item.ts, role = item.role, kind = item.kind, text = item.text,
                        toolUseId = item.toolUseId, toolName = item.toolName, toolInput = item.toolInput, isError = item.isError,
                        supervisionUser = item.supervisionUser, narration = item.narration,
                        codexHeartbeatQuiet = item.codexHeartbeatQuiet, source = item.source?.copy(conversationId = null))
                    JsonCodec.encodeToJsonElement(Item.serializer(), row)
                }))
            }
            projectSnapshot(input, project, strict = true) { result ->
                val reply = result as JsonObject
                check(reply.keys.all { it == "folds" || it == "lock" || it == "marked" })
                val folds = reply.getValue("folds")
                check(folds == JsonPrimitive(true) || folds == JsonPrimitive(false))
                // The client has no matching lock-reason or formal-reply mark at this boundary.
                if (folds == JsonPrimitive(folded)) ProjectionRule.Match else ProjectionRule.RoundFold
            }
        }

    // An expanded summary still represents a fold. Look for the actual header/member, not a
    // missing row, and never count an unrelated server range or feed receipt with the same ID.
    private fun decision(local: AssistantConversation, opening: Item): Boolean? {
        val id = BackgroundFolding.lineId(opening.id)
        var visible = false
        for (line in local.foreground) {
            if (line is ChatLine.Row && line.row.item?.item == opening) visible = true
            val summary = when (val extra = (line as? ChatLine.Extra)?.payload) {
                is BackgroundRound -> extra.takeIf { it.id == id }
                is UnifiedBackgroundGroup -> extra.members.filterIsInstance<UnifiedFoldMember.Round>()
                    .firstOrNull { it.id == id }?.round
                else -> null
            } ?: continue
            if (summary.live || summary.timelineClass != null || summary.source.kind != opening.source?.kind) return null
            return true
        }
        return if (visible) false else null
    }

    private fun supported(round: List<Item>, page: List<Item>): Boolean {
        if (round.size !in 2..128) return false
        val first = round.first()
        val source = first.source ?: return false
        if (source.kind !in listOf("patrol", "conversation", "supervision", "followup") || source.reactionId != null ||
            source.ownerVisible || (source.title?.length ?: 0) > 1024 || (source.conversationId?.length ?: 0) > 512 ||
            source.kind == "followup" && (source.title.isNullOrBlank() || '\u0085' in source.title.orEmpty()) ||
            first.ts == null || first.text.orEmpty().length > 16384 || '\u0085' in first.text.orEmpty() ||
            InternalCardReview.of(first) != null || first.text.orEmpty().trimStart().startsWithAnyMarker()) return false
        val ids = HashSet<String>()
        val calls = HashSet<String>()
        val waiting = HashSet<String>()
        var seq = 0
        var budget = 65536
        for (item in round) {
            if (item.id.length !in 1..512 || item.id.isBlank() || '\u0085' in item.id || !ids.add(item.id) ||
                item.seq <= 0 || item.seq < seq || item.ts?.let { !sharedInstant(it) } == true ||
                item.queued == true || item.wake == true || item.withdrawn || item.from != null || item.clientMsgId != null ||
                item.injected != null || item.task != null || item.fold != null || item.stored != null || item.fullSize != null ||
                item.botmux != null || item.modelRefusal != null || item.outcome != null || item.branchGroup != null ||
                item.beforeCompact || item.retiredSegment || item.toolViews.isNotEmpty() || item.image != null ||
                item.visualization != null || item.compact != null || item.modelSwitch != null || item.turnDuration != null ||
                (item !== first && item.source != null)) return false
            seq = item.seq
            budget -= item.text.orEmpty().length
            if (budget < 0) return false
            if (item.kind != "tool_use" && (item.toolInput != null || item.toolName != null)) return false
            if (item.kind !in listOf("tool_use", "tool_result") && item.toolUseId != null) return false
            when (item.kind) {
                // Without a hub mark Kotlin's unified fold does not promote arbitrary final prose.
                "text" -> if (item !== first && (item.role != "assistant" || !(item.narration == true ||
                    item.supervisionUser == true || item.isError == true))) return false
                "thinking" -> if (item.role != "assistant") return false
                "tool_use", "tool_result" -> {
                    val id = item.toolUseId ?: return false
                    if (id.length !in 1..512 || id.isBlank() || '\u0085' in id) return false
                    if (item.kind == "tool_use") {
                        if (item.role != "assistant" || !calls.add(id) || !supportedTool(item)) return false
                        waiting.add(id)
                    } else if (item.role != "user" || !waiting.remove(id)) return false
                }
                else -> return false
            }
        }
        // Kotlin resolves receipts across the page; a duplicated ID elsewhere is not a round-local fact.
        return waiting.isEmpty() && page.count { it.id in ids } == ids.size && page.count { it.toolUseId in calls } == 2 * calls.size
    }

    private fun String.startsWithAnyMarker() = startsWith('<') || startsWith("\u23F0") || startsWith("\uD83D\uDCCB")

    private fun supportedTool(item: Item): Boolean {
        // Never replay a dispatch envelope, arbitrary command arguments, or a local approval policy.
        if (item.toolName !in listOf("Read", "Bash", "Glob", "Grep", "notify_user", "urgent_call")) return false
        val args = item.toolInput ?: return true
        return args is JsonObject && (args.isEmpty() || (item.toolName == "notify_user" && args.size == 1 &&
            args["push_level"] == JsonPrimitive("P1")))
    }
}

private val wireInstant = Regex("""\d{4}-\d\d-\d\dT(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d{1,9})?(?:Z|[+-]\d\d:\d\d)""")
internal fun sharedInstant(raw: String) = raw.length <= 35 && wireInstant.matches(raw) && parseTime(raw) != null
