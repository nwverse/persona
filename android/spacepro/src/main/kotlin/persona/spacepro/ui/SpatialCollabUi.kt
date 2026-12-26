package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.style.TextOverflow
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.Text
import persona.core.contracts.generated.GroupID
import persona.core.contracts.generated.GroupRunID
import persona.core.contracts.generated.GroupRunStatus
import persona.spacepro.R
import persona.spacepro.state.SpatialCollabPolicy
import persona.spacepro.state.SpatialCollabState

/**
 * Default-collapsed standalone Cloud Crystal Multi-Agent Collab & Roundtable Monitor.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun SpatialCollabSection(
    state: SpatialCollabState,
    onRefresh: () -> Unit,
    onOpenGroup: (GroupID) -> Unit,
    onStopRun: (GroupID, GroupRunID) -> Unit,
    onDismissError: () -> Unit,
    modifier: Modifier = Modifier,
    initiallyExpanded: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    var expanded by remember { mutableStateOf(initiallyExpanded) }
    val stateDesc = stringResource(
        if (expanded) R.string.spacepro_collab_collapse else R.string.spacepro_collab_expand,
    )

    Column(
        modifier = modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.GapCozy),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .spatialCompactHitTarget()
                .semantics { stateDescription = stateDesc }
                .clickable(role = Role.Button, onClickLabel = stateDesc) { expanded = !expanded },
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
                Text(
                    text = stringResource(R.string.spacepro_collab_title),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = stringResource(R.string.spacepro_collab_count, state.conversations.size),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            Text(text = stateDesc, style = spatialMetaStyle(), color = palette.primaryInk)
        }

        if (expanded) {
            Button(enabled = !state.loading, onClick = onRefresh) {
                Text(stringResource(R.string.spacepro_collab_refresh))
            }

            state.errorKey?.let { key ->
                val msg = when (key) {
                    SpatialCollabPolicy.ERROR_HUB_UNAVAILABLE -> stringResource(R.string.spacepro_collab_error_unavailable)
                    SpatialCollabPolicy.ERROR_UNSUPPORTED -> stringResource(R.string.spacepro_collab_unsupported)
                    SpatialCollabPolicy.ERROR_READ_ONLY -> stringResource(R.string.spacepro_collab_error_read_only)
                    SpatialCollabPolicy.ERROR_INVALID_TOPIC -> stringResource(R.string.spacepro_collab_error_invalid_topic)
                    else -> stringResource(R.string.spacepro_collab_error_failed, state.errorDetail ?: "").trimEnd(':', '：', ' ')
                }
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .border(SpatialTokens.Hairline, palette.dangerAccent, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.GapCozy),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    Text(text = msg, style = spatialMetaStyle(), color = palette.dangerAccent, modifier = Modifier.weight(1f))
                    Button(onClick = onDismissError) {
                        Text(stringResource(R.string.spacepro_collab_dismiss))
                    }
                }
            }

            if (!state.loaded) {
                Text(text = stringResource(R.string.spacepro_collab_unloaded), style = spatialMetaStyle(), color = palette.secondaryInk)
            } else if (!state.supported) {
                Text(text = stringResource(R.string.spacepro_collab_unsupported), style = spatialMetaStyle(), color = palette.secondaryInk)
            } else if (!state.isEnabled) {
                Text(text = stringResource(R.string.spacepro_collab_disabled), style = spatialMetaStyle(), color = palette.secondaryInk)
            } else if (state.conversations.isEmpty()) {
                Text(text = stringResource(R.string.spacepro_collab_empty), style = spatialMetaStyle(), color = palette.secondaryInk)
            } else {
                state.conversations.forEach { conv ->
                    key(conv.id) {
                        val gid = GroupID(conv.id)
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.cardSurface)
                                .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.GapCozy),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        ) {
                            Text(
                                text = conv.name.ifBlank { conv.id },
                                style = spatialSubtitleStyle(),
                                color = palette.primaryInk,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                                modifier = Modifier.weight(1f),
                            )
                            Button(onClick = { onOpenGroup(gid) }) {
                                Text(stringResource(R.string.spacepro_collab_open))
                            }
                        }
                    }
                }

                state.activeDetail?.let { detail ->
                    val run = detail.activeRun
                    var confirmStopRunId by remember(detail.group.id, run?.id) { mutableStateOf<GroupRunID?>(null) }
                    val groupBusy = SpatialCollabPolicy.busyGroup(detail.group.id) in state.busyKeys
                    val canStop = state.settings?.writable != false && SpatialCollabPolicy.canStopRun(detail)
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                            .background(palette.selectedSurface)
                            .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                            .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.GapCozy),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    ) {
                        Text(
                            text = detail.group.name.ifBlank { detail.group.id.raw },
                            style = spatialSubtitleStyle(),
                            color = palette.primaryInk,
                        )
                        Text(
                            text = stringResource(R.string.spacepro_collab_members_count, detail.members.size),
                            style = spatialMetaStyle(),
                            color = palette.secondaryInk,
                        )
                        if (run != null) {
                            FlowRow(
                                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                            ) {
                                Text(
                                    text = stringResource(
                                        R.string.spacepro_collab_run_status,
                                        stringResource(runStatusRes(run.status)),
                                        run.currentRound,
                                    ),
                                    style = spatialMetaStyle(),
                                    color = palette.primaryInk,
                                )
                                if (canStop && confirmStopRunId != run.id) {
                                    Button(
                                        enabled = !groupBusy,
                                        onClick = { confirmStopRunId = run.id },
                                    ) {
                                        Text(stringResource(R.string.spacepro_collab_stop_run))
                                    }
                                }
                            }
                            if (canStop && confirmStopRunId == run.id) {
                                FlowRow(
                                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                                ) {
                                    Button(
                                        enabled = !groupBusy,
                                        onClick = {
                                            confirmStopRunId = null
                                            onStopRun(detail.group.id, run.id)
                                        },
                                    ) {
                                        Text(stringResource(R.string.spacepro_collab_stop_confirm))
                                    }
                                    Button(
                                        enabled = !groupBusy,
                                        onClick = { confirmStopRunId = null },
                                    ) {
                                        Text(stringResource(R.string.spacepro_collab_cancel))
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}

private fun runStatusRes(status: GroupRunStatus): Int = when (status) {
    GroupRunStatus.Queued -> R.string.spacepro_collab_status_queued
    GroupRunStatus.Running -> R.string.spacepro_collab_status_running
    GroupRunStatus.Paused -> R.string.spacepro_collab_status_paused
    GroupRunStatus.WaitingDecision -> R.string.spacepro_collab_status_waiting
    GroupRunStatus.Converged -> R.string.spacepro_collab_status_converged
    GroupRunStatus.Stopped -> R.string.spacepro_collab_status_stopped
    GroupRunStatus.Aborted -> R.string.spacepro_collab_status_aborted
    is GroupRunStatus.Unknown -> R.string.spacepro_collab_status_unknown
}
