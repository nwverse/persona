package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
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
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Text
import persona.core.contracts.api.HubChannel
import persona.core.contracts.api.HubUpdateBackup
import persona.spacepro.R
import persona.spacepro.state.SpatialHubOpsBackupsPolicy
import persona.spacepro.state.SpatialHubOpsBackupsState

/**
 * Default-collapsed standalone Cloud Crystal section for Hub backup discovery/restore and
 * channel bindings management. Unmounted on governed `SettingsPane.kt` until registered in
 * `spec/ui-governance/slots.json`.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun SpatialHubOpsBackupsSection(
    state: SpatialHubOpsBackupsState,
    onRefresh: () -> Unit,
    onInspectBackup: (String) -> Unit,
    onApplyBackup: (String) -> Unit,
    onToggleChannel: (String, Boolean) -> Unit,
    onTestChannel: (String) -> Unit,
    onUnbindChannel: (String) -> Unit,
    onDismissError: () -> Unit,
    modifier: Modifier = Modifier,
    initiallyExpanded: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    var expanded by remember { mutableStateOf(initiallyExpanded) }
    var confirmApplyId by remember(state.hubGeneration) { mutableStateOf<String?>(null) }
    var confirmUnbindId by remember(state.hubGeneration) { mutableStateOf<String?>(null) }

    LaunchedEffect(expanded) {
        if (!expanded) {
            confirmApplyId = null
            confirmUnbindId = null
        }
    }
    LaunchedEffect(state.backups, state.channels) {
        if (confirmApplyId != null && state.backups.none { it.id == confirmApplyId }) {
            confirmApplyId = null
        }
        val unbindTarget = confirmUnbindId?.let { id -> state.channels.firstOrNull { it.id == id } }
        if (confirmUnbindId != null && (unbindTarget == null || !SpatialHubOpsBackupsPolicy.canUnbind(unbindTarget))) {
            confirmUnbindId = null
        }
    }

    val stateDesc = stringResource(
        if (expanded) R.string.spacepro_ops_collapse else R.string.spacepro_ops_expand,
    )

    Column(
        modifier = modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.GapCozy),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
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
                    text = stringResource(R.string.spacepro_ops_title),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = stringResource(R.string.spacepro_ops_summary, state.backups.size, state.channels.size),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                    maxLines = 1,
                )
            }
            Text(
                text = stateDesc,
                style = spatialMetaStyle(),
                color = palette.primaryInk,
                maxLines = 1,
            )
        }

        if (expanded) {
            Column(
                modifier = Modifier.fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                Button(enabled = !state.loading, onClick = onRefresh) {
                    Text(stringResource(R.string.spacepro_ops_refresh))
                }

                state.errorKey?.let { key ->
                    val msg = when (key) {
                        SpatialHubOpsBackupsPolicy.ERROR_HUB_UNAVAILABLE ->
                            stringResource(R.string.spacepro_ops_error_unavailable)
                        SpatialHubOpsBackupsPolicy.ERROR_CHANNELS_UNSUPPORTED ->
                            stringResource(R.string.spacepro_ops_channels_unsupported)
                        SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_READ_ONLY ->
                            stringResource(R.string.spacepro_ops_error_read_only)
                        SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_CONFLICT ->
                            stringResource(R.string.spacepro_ops_error_conflict)
                        SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_NOT_FOUND ->
                            stringResource(R.string.spacepro_ops_error_not_found)
                        SpatialHubOpsBackupsPolicy.ERROR_INVALID_RETAIN ->
                            stringResource(R.string.spacepro_ops_error_invalid_retain)
                        SpatialHubOpsBackupsPolicy.ERROR_INVALID_DIRECTORY ->
                            stringResource(R.string.spacepro_ops_error_invalid_directory)
                        else -> stringResource(
                            R.string.spacepro_ops_error_failed,
                            state.errorDetail ?: "",
                        ).trimEnd(':', '：', ' ')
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
                        Text(
                            text = msg,
                            style = spatialMetaStyle(),
                            color = palette.dangerAccent,
                            modifier = Modifier.weight(1f),
                        )
                        Button(onClick = onDismissError) {
                            Text(stringResource(R.string.spacepro_ops_dismiss))
                        }
                    }
                }

                if (!state.loaded) {
                    Text(
                        text = stringResource(R.string.spacepro_ops_unloaded),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                } else {
                    Text(
                        text = stringResource(R.string.spacepro_ops_backups_title),
                        style = spatialSubtitleStyle(),
                        color = palette.primaryInk,
                    )
                    if (state.backups.isEmpty()) {
                        Text(
                            text = stringResource(R.string.spacepro_ops_backups_empty),
                            style = spatialMetaStyle(),
                            color = palette.secondaryInk,
                        )
                    } else {
                        state.backups.forEach { backup ->
                            key(backup.id) {
                                BackupRow(
                                    backup = backup,
                                    isBusy = SpatialHubOpsBackupsPolicy.busyApplyBackup(backup.id) in state.busyKeys,
                                    isConfirming = confirmApplyId == backup.id,
                                    onInspect = { onInspectBackup(backup.id) },
                                    onRequestApply = { confirmApplyId = backup.id },
                                    onCancelApply = { confirmApplyId = null },
                                    onConfirmApply = {
                                        onApplyBackup(backup.id)
                                        confirmApplyId = null
                                    },
                                )
                            }
                        }
                        state.activeBackupEntries?.let { entriesResp ->
                            Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
                                Text(
                                    text = "${state.activeBackupId.orEmpty()} · ${entriesResp.path.ifBlank { "/" }} (${entriesResp.entries.size})",
                                    style = spatialMetaStyle(),
                                    color = palette.primaryInk,
                                )
                                SpatialHubOpsBackupsPolicy.sortedEntries(entriesResp.entries).take(12).forEach { entry ->
                                    Text(
                                        text = "${entry.kind}: ${entry.name}",
                                        style = spatialMetaStyle(),
                                        color = palette.secondaryInk,
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                }
                            }
                        }
                    }
                    state.restoreInProgressBackupId?.let { restoringId ->
                        Text(
                            text = stringResource(
                                R.string.spacepro_ops_restore_in_progress,
                                restoringId,
                                state.lastApplyStatus?.state?.ifBlank { "working" } ?: "working",
                            ),
                            style = spatialMetaStyle(),
                            color = palette.secondaryInk,
                        )
                    }

                    Text(
                        text = stringResource(R.string.spacepro_ops_channels_title),
                        style = spatialSubtitleStyle(),
                        color = palette.primaryInk,
                    )
                    if (!state.channelsSupported) {
                        Text(
                            text = stringResource(R.string.spacepro_ops_channels_unsupported),
                            style = spatialMetaStyle(),
                            color = palette.secondaryInk,
                        )
                    } else if (state.channels.isEmpty()) {
                        Text(
                            text = stringResource(R.string.spacepro_ops_channels_empty),
                            style = spatialMetaStyle(),
                            color = palette.secondaryInk,
                        )
                    } else {
                        state.channels.forEach { channel ->
                            key(channel.id) {
                                ChannelRow(
                                    channel = channel,
                                    isBusy = SpatialHubOpsBackupsPolicy.busyChannel(channel.id) in state.busyKeys,
                                    isConfirmingUnbind = confirmUnbindId == channel.id,
                                    onToggle = { onToggleChannel(channel.id, !channel.enabled) },
                                    onTest = { onTestChannel(channel.id) },
                                    onRequestUnbind = { confirmUnbindId = channel.id },
                                    onCancelUnbind = { confirmUnbindId = null },
                                    onConfirmUnbind = {
                                        onUnbindChannel(channel.id)
                                        confirmUnbindId = null
                                    },
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun BackupRow(
    backup: HubUpdateBackup,
    isBusy: Boolean,
    isConfirming: Boolean,
    onInspect: () -> Unit,
    onRequestApply: () -> Unit,
    onCancelApply: () -> Unit,
    onConfirmApply: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.cardSurface)
            .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.GapCozy),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = "${backup.version.ifBlank { backup.id }} (#${backup.build})",
            style = spatialSubtitleStyle(),
            color = palette.primaryInk,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        if (backup.updatedAt.isNotBlank() || backup.createdAt.isNotBlank()) {
            Text(
                text = backup.updatedAt.ifBlank { backup.createdAt },
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        }
        if (isConfirming) {
            Text(
                text = stringResource(R.string.spacepro_ops_backup_apply_confirm),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                Button(
                    enabled = !isBusy,
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.dangerAccent,
                        contentColor = palette.onDangerAccent,
                    ),
                    onClick = onConfirmApply,
                ) {
                    Text(stringResource(R.string.spacepro_ops_backup_apply))
                }
                Button(onClick = onCancelApply) {
                    Text(stringResource(R.string.spacepro_ops_cancel))
                }
            }
        } else {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                Button(enabled = !isBusy, onClick = onInspect) {
                    Text(stringResource(R.string.spacepro_ops_backup_inspect))
                }
                Button(enabled = !isBusy, onClick = onRequestApply) {
                    Text(stringResource(R.string.spacepro_ops_backup_apply))
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ChannelRow(
    channel: HubChannel,
    isBusy: Boolean,
    isConfirmingUnbind: Boolean,
    onToggle: () -> Unit,
    onTest: () -> Unit,
    onRequestUnbind: () -> Unit,
    onCancelUnbind: () -> Unit,
    onConfirmUnbind: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.cardSurface)
            .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.GapCozy),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap),
        ) {
            Text(
                text = channel.label,
                style = spatialSubtitleStyle(),
                color = palette.primaryInk,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Box(
                modifier = Modifier
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                    .background(palette.selectedSurface)
                    .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.MicroGap),
            ) {
                Text(
                    text = stringResource(
                        when (channel.state) {
                            "connected" -> R.string.spacepro_ops_channel_state_connected
                            "not_connected" -> R.string.spacepro_ops_channel_state_not_connected
                            "error" -> R.string.spacepro_ops_channel_state_error
                            "disabled" -> R.string.spacepro_ops_channel_state_disabled
                            "not_installed" -> R.string.spacepro_ops_channel_state_not_installed
                            else -> R.string.spacepro_ops_channel_state_unknown
                        },
                    ),
                    style = spatialMetaStyle(),
                    color = palette.primaryInk,
                )
            }
        }
        if (isConfirmingUnbind) {
            Text(
                text = stringResource(R.string.spacepro_ops_channel_unbind_confirm, channel.label),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                Button(
                    enabled = !isBusy,
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.dangerAccent,
                        contentColor = palette.onDangerAccent,
                    ),
                    onClick = onConfirmUnbind,
                ) {
                    Text(stringResource(R.string.spacepro_ops_channel_unbind))
                }
                Button(onClick = onCancelUnbind) {
                    Text(stringResource(R.string.spacepro_ops_cancel))
                }
            }
        } else {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                if (SpatialHubOpsBackupsPolicy.canToggleEnabled(channel)) {
                    Button(enabled = !isBusy, onClick = onToggle) {
                        Text(
                            stringResource(
                                if (channel.enabled) R.string.spacepro_ops_channel_disable
                                else R.string.spacepro_ops_channel_enable,
                            ),
                        )
                    }
                }
                if (SpatialHubOpsBackupsPolicy.canSendTest(channel)) {
                    Button(enabled = !isBusy, onClick = onTest) {
                        Text(stringResource(R.string.spacepro_ops_channel_test))
                    }
                }
                if (SpatialHubOpsBackupsPolicy.canUnbind(channel)) {
                    Button(enabled = !isBusy, onClick = onRequestUnbind) {
                        Text(stringResource(R.string.spacepro_ops_channel_unbind))
                    }
                }
            }
        }
    }
}
