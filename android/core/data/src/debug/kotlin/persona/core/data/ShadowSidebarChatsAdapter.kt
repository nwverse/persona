package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.put
import persona.core.contracts.AgentState
import persona.core.contracts.GroupKeys
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.CONVERSATION_GROUPS_MAX
import persona.core.contracts.api.CONVERSATION_GROUP_TAGS_MAX
import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.generated.AgentReason
import persona.core.contracts.generated.MachineID
import persona.core.contracts.generated.ReasonAsks
import persona.core.contracts.generated.ReasonUnseen
import persona.core.contracts.generated.SessionID
import persona.core.domain.ConversationGroupSection
import persona.core.rustcore.RustCoreProjections

/** Both views consume one published snapshot. Neither the search text nor a direction title is needed. */
internal class ShadowSidebarChatsAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::sidebarChats,
) {
    fun observe(snapshot: AssistantSnapshot, filtered: Boolean, orthogonal: Boolean, main: Session?,
        directions: List<Session>, pinned: List<Session>, others: List<Session>,
        groups: List<ConversationGroupSection<Session>>, recent: List<Session>, limit: Int) =
        worker.submit(ProjectionKind.SidebarChats, snapshot.conversations.size) {
            val key = snapshot.mainSession ?: return@submit ProjectionRule.Unsupported
            if (filtered || orthogonal != snapshot.conversationPinsOrthogonal || limit <= 0 ||
                snapshot.leaders.size > MAX_PROJECTION_RECORDS || snapshot.conversationPins.size > MAX_PROJECTION_RECORDS) {
                return@submit ProjectionRule.Unsupported
            }
            // Directions, pins and main never reach either attention reader.
            val fixed = snapshot.conversationPins.mapTo(mutableSetOf()) { it.conversationId }
            if (!orthogonal) fixed.addAll(snapshot.leaders)
            fixed.remove(snapshot.backgroundSupervisor)
            fixed.add(key.sessionId)
            if (!supported(snapshot, fixed)) return@submit ProjectionRule.Unsupported
            // Rust excludes main rather than returning it. Check the local choice against the original
            // routing key; never infer the native main from whichever row Kotlin happened to show.
            val primary = snapshot.conversations.firstOrNull { it.key == key && !it.archived && it.origin != "aside" }
            if (main?.key != primary?.key) return@submit ProjectionRule.SidebarMain
            val rows = JsonArray(snapshot.conversations.map { row(it, it.sessionId in fixed) })
            val sections = JsonArray(groups.map { section -> buildJsonObject {
                put("tag", section.group.tag)
                put("color", section.group.color)
                put("chats", ids(section.items))
            } })
            fun compare(all: Boolean): ProjectionRule {
                val expected = buildJsonObject {
                    put("directions", ids(directions))
                    put("pinned", ids(pinned))
                    put("groups", if (all) JsonArray(emptyList()) else sections)
                    put("waiting", JsonArray(emptyList()))
                    put("recent", ids(if (all) others else recent))
                }
                val input = buildJsonObject {
                    put("assistant", assistant(snapshot, all))
                    put("conversations", rows)
                    put("recent_limit", if (all) 0 else limit)
                }
                return projectSnapshot(input, project, strict = true) { output ->
                    when {
                        output == expected -> ProjectionRule.Match
                        all -> ProjectionRule.SidebarOthers
                        else -> ProjectionRule.SidebarSections
                    }
                }
            }
            val drawer = compare(false)
            // All chats is flat and unlimited, including scheduled chats. Project that view from the
            // same input (not the already partitioned result) to compare every row past the cutoff.
            if (drawer == ProjectionRule.Match) compare(true) else drawer
        }

    private fun supported(s: AssistantSnapshot, fixed: Set<String>): Boolean {
        val main = s.mainSession ?: return false
        val order = s.conversationOrder.orEmpty()
        val groups = s.conversationGroups.entries
        val filters = s.conversationTagFilters.entries.orEmpty()
        if (!id(main.machineId) || !id(main.sessionId) || s.backgroundSupervisor?.let { !id(it) } == true ||
            order.size > MAX_PROJECTION_RECORDS || s.leaders.any { !id(it) } || order.any { !id(it) } ||
            s.conversationPins.any { !id(it.conversationId) || it.machineId.length > 512 } ||
            s.leaders.distinct().size != s.leaders.size || s.externalDirections.isNotEmpty()) return false
        // Legacy Android caps filters and coalesces duplicate groups. Rust can retain extra or empty sections.
        if (groups != null && groups.size > CONVERSATION_GROUPS_MAX) return false
        val tags = groups?.map { it.tag } ?: filters
        if (tags.size > CONVERSATION_GROUPS_MAX || tags.distinct().size != tags.size || tags.any { !id(it) } ||
            groups.orEmpty().any { it.color.length > 64 }) return false
        val tree = s.directionTree
        if (tree != null && (tree.directions.size > MAX_PROJECTION_RECORDS || tree.conversationHomes ||
            tree.conversations.isNotEmpty() || tree.directions.any { d ->
                d.external != null || d.sessions.any { it.assistant } ||
                    (s.conversationPinsOrthogonal && !d.secretary && (d.running || d.counts.needsYou > 0))
            })) return false
        val seen = HashSet<SessionID>()
        val times = HashMap<Long?, Session>()
        for (chat in s.conversations) {
            val sid = chat.sessionId
            if (!id(sid) || !id(chat.machineId) || !seen.add(SessionID(sid)) ||
                GroupKeys.namespaceOf(chat.machineId) != GroupKeys.namespaceOf(main.machineId) ||
                (!chat.manager.isNullOrEmpty() && chat.manager != s.managerId) || !chat.assistant || chat.unlisted || chat.isSpace ||
                chat.isAgentIntroduced || chat.tags.orEmpty().size > CONVERSATION_GROUP_TAGS_MAX ||
                chat.tags.orEmpty().any { it.length > 512 } || chat.origin.orEmpty().let { it.length > 128 || it.trim() != it || '\u0085' in it } ||
                (sid == main.sessionId && (chat.key != main || chat.deleted)) ||
                (sid == s.backgroundSupervisor && !s.conversationPinsOrthogonal && sid in s.leaders && s.recentTaskChats == true)) return false
            val updated = chat.updated
            if (chat.updatedAt != null && (updated == null || !timestamp.matches(chat.updatedAt.orEmpty()))) return false
            if (chat.archived || chat.deleted || chat.origin == "aside" || sid in fixed) continue
            // Recent breaks ties by ID; All chats uses machine/ID. Both use nanoseconds, unlike
            // the shared millisecond order. Reject ambiguous inputs before looking at the result.
            val previous = times.put(updated?.toEpochMilli(), chat)
            if (previous != null && (previous.machineId != chat.machineId || previous.updated != updated)) return false
            // Android has no independent Waiting bucket here. Working and unread rows also spend
            // a place locally but not in the shared result. Do not reconstruct lost legacy card state.
            val view = chat.view
            if (view != null) {
                if (view.phase is AgentPhase.Unknown || view.reason is AgentReason.Unknown || view.phase == AgentPhase.NeedsYou ||
                    view.phase == AgentPhase.Working || view.reason is ReasonAsks || view.reason is ReasonUnseen) return false
            } else if (chat.pendingInteractions != 0 || chat.awaitsReply || chat.state !in ordinary) return false
        }
        return true
    }

    private fun assistant(s: AssistantSnapshot, all: Boolean): JsonObject = buildJsonObject {
        val key = checkNotNull(s.mainSession)
        put("machine_id", JsonCodec.encodeToJsonElement(MachineID(key.machineId)))
        put("main", JsonCodec.encodeToJsonElement(SessionID(key.sessionId)))
        put("background_supervisor", s.backgroundSupervisor)
        put("leaders", JsonCodec.encodeToJsonElement(s.leaders))
        put("pinned_conversations", JsonCodec.encodeToJsonElement(s.conversationPins))
        put("conversation_pins_orthogonal", s.conversationPinsOrthogonal)
        put("conversation_order", JsonCodec.encodeToJsonElement(s.conversationOrder))
        put("recent_task_chats", all || s.recentTaskChats == true)
        if (!all) {
            s.conversationGroups.entries?.let { groups -> put("conversation_groups", JsonArray(groups.map { group ->
                buildJsonObject { put("tag", group.tag); put("color", group.color) }
            })) } ?: put("conversation_tag_filters", JsonCodec.encodeToJsonElement(s.conversationTagFilters.entries))
            put("conversation_groups_conditional", s.conversationGroupsConditional)
        }
    }

    private fun row(chat: Session, fixed: Boolean) = buildJsonObject {
        put("machine_id", chat.machineId)
        put("session_id", chat.sessionId)
        put("updated_at", chat.updatedAt)
        put("archived", chat.archived)
        put("deleted", chat.deleted)
        put("assistant", chat.assistant)
        put("origin", chat.origin)
        put("tags", JsonCodec.encodeToJsonElement(chat.tags))
        // No attention or owner question from a row that never reaches the attention reader.
        if (fixed || chat.archived || chat.deleted || chat.origin == "aside") return@buildJsonObject
        val view = chat.view
        if (view != null) put("view", JsonCodec.encodeToJsonElement(view)) else {
            put("state", chat.state)
            put("status", chat.status)
        }
    }

    private fun ids(rows: List<Session>) = JsonArray(rows.map { JsonPrimitive(it.sessionId) })
    private fun id(value: String) = value.length in 1..512 && value.trim() == value && '\u0085' !in value &&
        value.none { it.isSurrogate() }

    private companion object {
        val ordinary = setOf(AgentState.Idle.wire, AgentState.Offline.wire, AgentState.Unknown.wire)
        val timestamp = Regex("""\d{4}-\d\d-\d\dT(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d{1,9})?(?:Z|[+-]\d\d:\d\d)""")
    }
}
