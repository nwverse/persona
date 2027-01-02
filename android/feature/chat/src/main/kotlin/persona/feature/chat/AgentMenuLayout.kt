package persona.feature.chat

import persona.core.designsystem.JAction
import persona.core.designsystem.JActionSheetEntry
import persona.core.designsystem.icons.PersonaIcons

/**
 * Role of an entry in a single-Agent menu (DESIGN_SYSTEM.md §3.4, #13396).
 *
 * Frequent actions stay on the top level in canonical order (BackToChat, Interrupt, MarkSeen,
 * Rename, Pin), followed by user-pinned placement entries that fit within [AGENT_MENU_TOP_LIMIT],
 * then More (with Share first, followed by the remaining actions in inventory/user order), and
 * finally one destructive action (Close agent, else Delete chat).
 */
enum class AgentMenuRole {
    BackToChat,
    Interrupt,
    MarkSeen,
    Rename,
    Pin,
    Share,
    Close,
    Delete,
    Other,
}

data class AgentMenuEntry(
    val action: JAction,
    val role: AgentMenuRole = AgentMenuRole.Other,
    /** True when the user explicitly pinned this entry in Interface Layout placements. */
    val pinnedByUser: Boolean = false,
    /** True when the user explicitly relegated this entry to More in Interface Layout placements. */
    val movedToMoreByUser: Boolean = false,
)

data class AgentMenuPartition(
    val top: List<JAction>,
    val more: List<JAction>,
    val last: JAction? = null,
) {
    val isEmpty: Boolean get() = top.isEmpty() && more.isEmpty() && last == null

    /** Total rows drawn on the top level, counting More (when non-empty) and the trailing destructive action. */
    val topLevelCount: Int get() = top.size + (if (more.isEmpty()) 0 else 1) + (if (last == null) 0 else 1)

    /** Top-level sheet actions with [moreAction] and a visually separated [last] destructive action appended. */
    fun topSheetActions(moreAction: JAction? = null): List<JAction> = buildList {
        addAll(top)
        if (more.isNotEmpty() && moreAction != null) add(moreAction)
        last?.let { add(if (isNotEmpty()) it.copy(separatorBefore = true) else it) }
    }

    /** Top-level [JActionSheetEntry] list supporting disclosure-styled [moreEntry] rows. */
    fun topSheetEntries(moreEntry: JActionSheetEntry? = null): List<JActionSheetEntry> = buildList {
        addAll(top)
        if (more.isNotEmpty() && moreEntry != null) add(moreEntry)
        last?.let { add(if (isNotEmpty()) it.copy(separatorBefore = true) else it) }
    }

    companion object {
        val Empty = AgentMenuPartition(emptyList(), emptyList(), null)
    }
}

/** Maximum number of items drawn on a single-Agent menu's top level, counting More and the last destructive item. */
const val AGENT_MENU_TOP_LIMIT: Int = 7

private val FREQUENT_TOP_ROLES = setOf(
    AgentMenuRole.BackToChat,
    AgentMenuRole.Interrupt,
    AgentMenuRole.MarkSeen,
    AgentMenuRole.Rename,
    AgentMenuRole.Pin,
)

/**
 * Splits a single-Agent menu's already-filtered inventory into top-level frequent actions, More, and one
 * trailing destructive action (DESIGN_SYSTEM.md §3.4, #13396).
 *
 * Invariants:
 * - Every entry in [entries] appears exactly once across [AgentMenuPartition.top], [AgentMenuPartition.more],
 *   and [AgentMenuPartition.last].
 * - [AgentMenuPartition.topLevelCount] never exceeds [topLimit] (default 7).
 * - Relative ordering from [entries] is preserved within `top` (frequent actions first, then user-pinned spare
 *   slots) and within `more`, so both canonical defaults (Share first in More) and user placement reorders hold.
 */
fun partitionAgentMenu(
    entries: List<AgentMenuEntry>,
    topLimit: Int = AGENT_MENU_TOP_LIMIT,
    preferDelete: Boolean = false,
): AgentMenuPartition {
    if (entries.isEmpty()) return AgentMenuPartition.Empty
    val closeIdx = entries.indexOfFirst { it.role == AgentMenuRole.Close && !it.movedToMoreByUser }
    val deleteIdx = entries.indexOfFirst { it.role == AgentMenuRole.Delete && !it.movedToMoreByUser }
    val lastIdx = when {
        preferDelete && deleteIdx >= 0 -> deleteIdx
        closeIdx >= 0 && (deleteIdx < 0 || entries[closeIdx].action.enabled || !entries[deleteIdx].action.enabled) -> closeIdx
        deleteIdx >= 0 -> deleteIdx
        closeIdx >= 0 -> closeIdx
        else -> -1
    }

    val frequentIndices = entries.indices.filter { idx ->
        idx != lastIdx && entries[idx].role in FREQUENT_TOP_ROLES && !entries[idx].movedToMoreByUser
    }
    val frequentSet = frequentIndices.toSet()
    val pinnedIndices = entries.indices.filter { idx ->
        idx != lastIdx && idx !in frequentSet && entries[idx].pinnedByUser && !entries[idx].movedToMoreByUser
    }

    val hasLast = lastIdx >= 0
    val nonLastCount = entries.size - (if (hasLast) 1 else 0)
    val maxWithoutMore = (topLimit - (if (hasLast) 1 else 0)).coerceAtLeast(0)
    val maxWithMore = (maxWithoutMore - 1).coerceAtLeast(0)

    val allCandidates = frequentIndices + pinnedIndices
    val topIndices = if (allCandidates.size == nonLastCount && allCandidates.size <= maxWithoutMore) {
        allCandidates
    } else {
        allCandidates.take(maxWithMore)
    }
    val topSet = topIndices.toSet()

    val top = topIndices.map { entries[it].action }
    val rawMore = entries.indices
        .filter { idx -> idx != lastIdx && idx !in topSet }
        .map { entries[it].action }
    val more = rawMore.mapIndexed { index, action ->
        if (index > 0 && action.destructive && !rawMore[index - 1].destructive) {
            action.copy(separatorBefore = true)
        } else {
            action
        }
    }
    val last = if (hasLast) entries[lastIdx].action else null
    return AgentMenuPartition(top = top, more = more, last = last)
}

internal data class AgentChatMenuConfig(
    val moreTitle: String,
    val showMoreSheet: Boolean,
    val onExpand: () -> Unit,
    val shareLabel: String,
    val interruptLabel: String,
    val renameLabel: String,
    val closeLabel: String,
    val deleteLabel: String,
    val preferDelete: Boolean = false,
    val pinnedLabels: Set<String> = emptySet(),
) {
    fun resolve(actions: List<JAction>): Pair<List<JAction>, JAction?> {
        val moreAction = JAction(moreTitle, PersonaIcons.moreMenu, onClick = onExpand)
        val partition = partitionAgentChatMenu(actions, this)
        return if (showMoreSheet) partition.more to null else partition.topSheetActions(moreAction) to moreAction
    }
}

internal fun partitionAgentChatMenu(
    actions: List<JAction>,
    config: AgentChatMenuConfig,
): AgentMenuPartition {
    val entries = actions.map { action ->
        val role = when {
            action.destructive && action.label == config.closeLabel -> AgentMenuRole.Close
            action.destructive && action.label == config.deleteLabel -> AgentMenuRole.Delete
            action.label == config.interruptLabel -> AgentMenuRole.Interrupt
            action.label == config.renameLabel -> AgentMenuRole.Rename
            action.label == config.shareLabel -> AgentMenuRole.Share
            else -> AgentMenuRole.Other
        }
        AgentMenuEntry(
            action = action,
            role = role,
            pinnedByUser = role == AgentMenuRole.Other && action.label in config.pinnedLabels,
        )
    }
    return partitionAgentMenu(entries, preferDelete = config.preferDelete)
}
