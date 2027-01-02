package persona.feature.agents

import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.key
import androidx.compose.runtime.remember
import androidx.compose.ui.res.stringResource
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import persona.core.contracts.generated.UIPlacementResolvedSource
import persona.core.designsystem.JAction
import persona.core.designsystem.JActionSheet
import persona.core.designsystem.JActionSheetEntry
import persona.core.designsystem.R as DesignR
import persona.core.designsystem.icons.PersonaIcons
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.SecondaryAction.AgentArchive
import persona.core.moduleapi.SecondaryAction.AgentAttach
import persona.core.moduleapi.SecondaryAction.AgentClose
import persona.core.moduleapi.SecondaryAction.AgentCopyFolder
import persona.core.moduleapi.SecondaryAction.AgentCopyResume
import persona.core.moduleapi.SecondaryAction.AgentDelete
import persona.core.moduleapi.SecondaryAction.AgentFork
import persona.core.moduleapi.SecondaryAction.AgentHandOff
import persona.core.moduleapi.SecondaryAction.AgentLinkTodo
import persona.core.moduleapi.SecondaryAction.AgentMute
import persona.core.moduleapi.SecondaryAction.AgentPin
import persona.core.moduleapi.SecondaryAction.AgentRename
import persona.core.moduleapi.SecondaryAction.AgentSeen
import persona.core.moduleapi.SecondaryAction.AgentShare
import persona.core.moduleapi.SecondaryAction.AgentUnlinkTodo
import persona.core.moduleapi.SecondaryPlacement
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.core.moduleapi.project
import persona.core.moduleapi.secondaryPlacementForm
import persona.core.moduleapi.secondaryPlacementSnapshot
import persona.feature.chat.AgentMenuEntry
import persona.feature.chat.AgentMenuPartition
import persona.feature.chat.AgentMenuRole
import persona.feature.chat.partitionAgentMenu

internal data class AgentRowMenuLabels(
    val interrupt: String,
    val markSeen: String,
    val rename: String,
    val pin: String,
    val unpin: String,
    val share: String,
    val close: String,
    val delete: String,
    val pinnedLabels: Set<String>,
    val movedToMoreLabels: Set<String> = emptySet(),
)

@Composable
internal fun rememberAgentRowMenuLabels(placement: SecondaryPlacement): AgentRowMenuLabels {
    val interrupt = stringResource(R.string.agents_action_interrupt)
    val markSeen = stringResource(R.string.agents_action_mark_read)
    val rename = stringResource(R.string.agents_action_rename)
    val pin = stringResource(R.string.agents_action_pin)
    val unpin = stringResource(R.string.agents_action_unpin)
    val share = stringResource(persona.feature.chat.R.string.chat_agent_share_title)
    val close = stringResource(R.string.agents_action_close_agent)
    val delete = stringResource(R.string.agents_action_delete_chat)
    val placementSource = LocalUIPlacementState.current
    val placementState = key(placementSource) { placementSource?.collectAsStateWithLifecycle()?.value }
    val snapshot = placementState?.secondaryPlacementSnapshot()
    val form = secondaryPlacementForm()
    val rowProjection = remember(snapshot, form) {
        snapshot?.project(SecondaryPlacementRegion.AgentRow.region, form)
    }
    fun movedToMore(action: SecondaryAction): Boolean =
        rowProjection?.sourceOf(action.id) == UIPlacementResolvedSource.Override && placement.more(action)
    val pinnedLabels = buildSet {
        if (placement.pinned(AgentShare)) add(share)
        if (placement.pinned(AgentPin)) {
            add(pin)
            add(unpin)
        }
        if (placement.pinned(AgentMute)) {
            add(stringResource(R.string.agents_action_mute))
            add(stringResource(R.string.agents_action_unmute))
        }
        if (placement.pinned(AgentLinkTodo)) {
            add(stringResource(R.string.agents_action_link_todo))
            add(stringResource(R.string.agents_action_move_todo))
        }
        if (placement.pinned(AgentUnlinkTodo)) add(stringResource(R.string.agents_action_unlink_todo))
        if (placement.pinned(AgentAttach)) add(stringResource(R.string.agents_action_attach))
        if (placement.pinned(AgentFork)) add(stringResource(persona.feature.chat.R.string.chat_menu_fork))
        if (placement.pinned(AgentRename)) add(rename)
        if (placement.pinned(AgentHandOff)) add(stringResource(R.string.agents_action_handoff))
        if (placement.pinned(AgentSeen)) add(markSeen)
        if (placement.pinned(AgentCopyResume)) add(stringResource(R.string.agents_action_copy_resume))
        if (placement.pinned(AgentCopyFolder)) add(stringResource(R.string.agents_action_copy_directory))
        if (placement.pinned(AgentArchive)) add(stringResource(R.string.agents_action_archive))
    }
    val movedToMoreLabels = buildSet {
        if (movedToMore(AgentSeen)) add(markSeen)
        if (movedToMore(AgentRename)) add(rename)
        if (movedToMore(AgentPin)) {
            add(pin)
            add(unpin)
        }
        if (movedToMore(AgentClose)) add(close)
        if (movedToMore(AgentDelete)) add(delete)
    }
    return AgentRowMenuLabels(
        interrupt = interrupt,
        markSeen = markSeen,
        rename = rename,
        pin = pin,
        unpin = unpin,
        share = share,
        close = close,
        delete = delete,
        pinnedLabels = pinnedLabels,
        movedToMoreLabels = movedToMoreLabels,
    )
}

internal fun partitionAgentRowMenu(
    actions: List<JAction>,
    labels: AgentRowMenuLabels,
): AgentMenuPartition {
    val entries = actions.map { action ->
        val role = when {
            action.destructive && action.label == labels.close -> AgentMenuRole.Close
            action.destructive && action.label == labels.delete -> AgentMenuRole.Delete
            action.label == labels.interrupt -> AgentMenuRole.Interrupt
            action.label == labels.markSeen -> AgentMenuRole.MarkSeen
            action.label == labels.rename -> AgentMenuRole.Rename
            action.label == labels.pin || action.label == labels.unpin -> AgentMenuRole.Pin
            action.label == labels.share -> AgentMenuRole.Share
            else -> AgentMenuRole.Other
        }
        AgentMenuEntry(
            action = action,
            role = role,
            pinnedByUser = action.label in labels.pinnedLabels,
            movedToMoreByUser = action.label in labels.movedToMoreLabels,
        )
    }
    return partitionAgentMenu(entries)
}

/**
 * Two-level bottom sheet for single-Agent row menus (DESIGN_SYSTEM.md §3.4, #13396):
 * top level keeps at most 7 items (frequent actions, More, and one trailing destructive action),
 * and tapping More opens the secondary sheet with Share first followed by every remaining action.
 */
@Composable
internal fun AgentSessionMenuSheet(
    layout: AgentMenuPartition,
    showingMore: Boolean,
    title: String,
    onExpand: () -> Unit,
    onDismiss: () -> Unit,
) {
    val sheetEmpty = layout.isEmpty || (showingMore && layout.more.isEmpty())
    LaunchedEffect(sheetEmpty) {
        if (sheetEmpty) onDismiss()
    }
    if (sheetEmpty) return
    val moreTitle = stringResource(DesignR.string.designsystem_more)
    val entries: List<JActionSheetEntry> = if (showingMore) {
        layout.more
    } else {
        val moreEntry = JActionSheetEntry.Detail(
            label = moreTitle,
            subtitle = null,
            icon = PersonaIcons.moreMenu,
            onClick = onExpand,
        )
        layout.topSheetEntries(moreEntry)
    }
    if (entries.isEmpty()) return
    key(showingMore) {
        JActionSheet(
            actions = entries,
            onDismiss = onDismiss,
            title = if (showingMore) moreTitle else title,
        )
    }
}
