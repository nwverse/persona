package persona.core.data

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.CoreText
import persona.core.domain.inbox.InboxBar
import persona.core.domain.inbox.InboxGroup
import persona.core.domain.inbox.InboxInteraction
import persona.core.domain.inbox.InboxItem
import persona.core.domain.inbox.InboxListResult
import persona.core.domain.inbox.InboxListSettings
import persona.core.domain.inbox.InboxRow
import persona.core.domain.inbox.InboxRowType
import persona.core.domain.inbox.InboxTier
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.sort.AgentSession
import persona.core.rustcore.RustCoreProjections

/** Compare the domain list and the page's actual bar, never the unread badge or unloaded-section placeholders. */
internal class ShadowInboxAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::inbox,
) {
    fun observe(items: List<InboxItem>, interactions: List<InboxInteraction>, sessions: List<AgentSession>,
        mutes: AgentPreferences, settings: InboxListSettings, list: InboxListResult, displayed: List<InboxGroup>,
        chosen: String, doneDays: Int?, bar: InboxBar.Bar) {
        val records = items.size + interactions.size + sessions.size
        // The FIFO is the only reader. Encode shared fields once, even when the two jobs straddle overflow.
        val snapshot by lazy(LazyThreadSafetyMode.NONE) {
            if (unsupported(items, interactions, settings)) null else buildJsonObject {
                put("items", JsonArray(items.map { item(it, settings.query.isNotEmpty()) }))
                put("interactions", JsonArray(interactions.map { card(it, settings.query.isNotEmpty()) }))
                put("sessions", JsonArray(sessions.map { row -> buildJsonObject {
                    put("machine_id", row.session.machineId)
                    put("session_id", row.session.sessionId)
                    put("space_name", row.session.spaceName)
                } }))
                put("mutes", preferenceKeys(mutes.sessions, mutes.spaces, mutes.allowed))
            }
        }
        worker.submit(ProjectionKind.InboxList, records) {
            val input = snapshot ?: return@submit ProjectionRule.Unsupported
            val request = buildJsonObject {
                put("operation", "inbox_list")
                put("input", JsonObject(input + ("settings" to filters(settings, null))))
                put("section_titles", buildJsonObject {
                    for (tier in InboxTier.entries) put(tier.wire, CoreText.words(tier.title))
                    put(InboxBar.WORKING, CoreText.words(CoreText.of(CoreText.Key.InboxWorking)))
                    put(InboxBar.DONE, CoreText.words(CoreText.of(CoreText.Key.InboxDone)))
                })
            }
            projectSnapshot(request, project) { result ->
                val actual = result.jsonObject
                when {
                    actual["action_count"] != JsonPrimitive(list.actionCount) ||
                        actual["filter_counts"] != Json.encodeToJsonElement(list.filterCounts) -> ProjectionRule.Counts
                    actual["groups"] != JsonArray(list.groups.map(::group)) -> ProjectionRule.Groups
                    else -> ProjectionRule.Match
                }
            }
        }
        worker.submit(ProjectionKind.InboxBar, records) {
            val input = snapshot ?: return@submit ProjectionRule.Unsupported
            // The page can move older hubs' AI-drafted rows after list projection. Rust cannot see that local marker.
            if (chosen !in InboxBar.CHOICES || (doneDays ?: 0) < 0 ||
                list.groups.map { it.id to it.count } != displayed.map { it.id to it.count }) return@submit ProjectionRule.Unsupported
            val request = buildJsonObject {
                put("operation", "inbox_bar")
                put("input", buildJsonObject {
                    input.forEach { (key, value) -> put(key, value) }
                    put("settings", filters(settings, chosen))
                    put("done_days_total", doneDays)
                })
            }
            projectSnapshot(request, project) {
                if (it == expectedBar(bar)) ProjectionRule.Match else ProjectionRule.Bar
            }
        }
    }

    private fun unsupported(items: List<InboxItem>, cards: List<InboxInteraction>, settings: InboxListSettings) =
        settings.folder.isNotEmpty() || settings.kind !in setOf("", "group", "agent", "mention", "dm", "mail") ||
            settings.expanded.any { it !in InboxBar.CHOICES || it == InboxBar.ALL } ||
            cards.any { it.sessionId.isBlank() || it.kind.isBlank() } || items.any {
                (settings.query.isNotEmpty() && !it.where.isNullOrEmpty()) ||
                    (settings.kind == "mention" && it.kind == "moment" && it.notice?.startsWith("atIn") == true) ||
                    (settings.kind == "agent" && it.kind == "agent")
            }

    private fun filters(settings: InboxListSettings, chosen: String?) = buildJsonObject {
        put("source", settings.source)
        put("kind", settings.kind)
        put("query", settings.query)
        if (chosen == null) put("expanded", Json.encodeToJsonElement(settings.expanded)) else put("chosen", chosen)
    }

    private fun item(item: InboxItem, searching: Boolean) = buildJsonObject {
        put("id", item.id)
        put("kind", item.kind)
        put("account", item.account)
        put("title", if (searching) item.title else "")
        put("preview", if (searching) item.preview else "")
        if (searching) { put("sender", item.sender); put("summary", item.summary) }
        put("status", item.status)
        put("tier", item.tier)
        put("updated_at", item.updatedAt)
        put("done_at", item.doneAt)
    }

    private fun card(card: InboxInteraction, searching: Boolean) = buildJsonObject {
        put("id", card.id)
        put("machine_id", card.machineId)
        put("session_id", card.sessionId)
        put("kind", card.kind)
        put("created_at", card.createdAt)
        put("title", if (searching) card.title else "")
        if (searching) { put("session_title", card.sessionTitle); put("summary", card.summary) }
    }

    private fun rows(rows: List<InboxRow>) = JsonArray(rows.map { row -> buildJsonObject {
        put("type", if (row.type == InboxRowType.Item) "item" else "interaction")
        put("id", row.id)
    } })

    private fun group(group: InboxGroup) = buildJsonObject {
        put("id", group.id)
        put("title", CoreText.words(group.title))
        put("count", group.count)
        put("rows", rows(group.rows))
        put("visible_rows", rows(group.visibleRows))
        put("folded", group.folded)
    }

    private fun expectedBar(bar: InboxBar.Bar) = buildJsonObject {
        put("bar", JsonArray(bar.choices.map { choice -> buildJsonObject {
            put("id", choice.id)
            put("count", choice.count)
            put("tone", choice.tone?.name?.lowercase())
        } }))
        put("shown_sections", Json.encodeToJsonElement(bar.shown))
        put("empty", when (bar.empty) {
            InboxBar.Empty.CaughtUp -> "caught_up"
            InboxBar.Empty.Section -> "section"
            InboxBar.Empty.Filtered -> "filtered"
            InboxBar.Empty.NoMatch -> "no_match"
            null -> null
        })
    }
}
