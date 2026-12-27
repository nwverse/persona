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
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.style.TextOverflow
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import persona.core.contracts.api.HubManager
import persona.spacepro.R
import persona.spacepro.state.RedactedInstallCode
import persona.spacepro.state.SpatialHubManagersPolicy
import persona.spacepro.state.SpatialHubManagersState

/**
 * Default-collapsed Cloud Crystal Hub Managers card for inspecting roster status, creating new
 * managers, rotating one-time install codes (masked by default), renaming, promoting default,
 * toggling visibility for the built-in assistant, restarting, and confirming deletion.
 *
 * Kept intentionally standalone (unmounted on governed `SettingsPane.kt`) so zero governed button
 * predicates change until a slot is registered in `spec/ui-governance/slots.json`.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun SpatialHubManagersSection(
    state: SpatialHubManagersState,
    onRefresh: () -> Unit,
    onCreateManager: (String) -> Unit,
    onNewCode: (String) -> Unit,
    onRenameManager: (String, String) -> Unit,
    onMakeDefault: (String) -> Unit,
    onSetHide: (String, Boolean) -> Unit,
    onRestartManager: (String) -> Unit,
    onDeleteManager: (String) -> Unit,
    onDismissInstallCode: () -> Unit,
    onCopyInstallCode: (String) -> Unit,
    onDismissError: () -> Unit,
    modifier: Modifier = Modifier,
    initiallyExpanded: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    var expanded by remember { mutableStateOf(initiallyExpanded) }
    var createDraft by remember { mutableStateOf("") }
    var renamingId by remember { mutableStateOf<String?>(null) }
    var renameDraft by remember { mutableStateOf("") }
    var confirmDeleteId by remember { mutableStateOf<String?>(null) }
    var codeRevealed by remember { mutableStateOf(false) }

    LaunchedEffect(state.hubGeneration) {
        renamingId = null
        renameDraft = ""
        confirmDeleteId = null
        codeRevealed = false
    }
    LaunchedEffect(expanded) {
        if (!expanded) {
            renamingId = null
            renameDraft = ""
            confirmDeleteId = null
            codeRevealed = false
        }
    }
    LaunchedEffect(state.activeInstallCode?.issuedSeq) {
        codeRevealed = false
    }
    LaunchedEffect(state.lastCreatedSeq) {
        if (state.lastCreatedSeq > 0L) {
            createDraft = ""
        }
    }
    LaunchedEffect(state.managers, state.defaultId) {
        val defaultId = state.effectiveDefaultId
        if (renamingId != null && state.managers.none { it.id == renamingId }) {
            renamingId = null
            renameDraft = ""
        }
        val deleteTarget = confirmDeleteId?.let { id -> state.managers.firstOrNull { it.id == id } }
        if (confirmDeleteId != null &&
            (deleteTarget == null || !SpatialHubManagersPolicy.canDelete(deleteTarget, defaultId))
        ) {
            confirmDeleteId = null
        }
    }

    val stateDesc = stringResource(
        if (expanded) R.string.spacepro_managers_collapse
        else R.string.spacepro_managers_expand,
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
                    text = stringResource(R.string.spacepro_managers_title),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = stringResource(R.string.spacepro_managers_count, state.managers.size),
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
            if (!state.supported) {
                Text(
                    text = stringResource(R.string.spacepro_managers_unsupported),
                    style = spatialBodyStyle(),
                    color = palette.secondaryInk,
                )
            } else {
                val createHint = stringResource(R.string.spacepro_managers_name_hint)
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    TextField(
                        value = createDraft,
                        onValueChange = { createDraft = it },
                        placeholder = { Text(createHint) },
                        singleLine = true,
                        modifier = Modifier
                            .fillMaxWidth()
                            .semantics { contentDescription = createHint },
                    )
                    Button(
                        enabled = !state.creating && SpatialHubManagersPolicy.validateName(createDraft) != null,
                        onClick = {
                            val normalized = SpatialHubManagersPolicy.validateName(createDraft) ?: return@Button
                            onCreateManager(normalized)
                        },
                    ) {
                        Text(stringResource(R.string.spacepro_managers_create))
                    }
                    Button(
                        enabled = !state.loading,
                        onClick = onRefresh,
                    ) {
                        Text(stringResource(R.string.spacepro_managers_refresh))
                    }
                }

                state.errorKey?.let { key ->
                    val message = when (key) {
                        SpatialHubManagersPolicy.ERROR_BUILTIN_IN_USE ->
                            stringResource(R.string.spacepro_managers_error_builtin_in_use)
                        SpatialHubManagersPolicy.ERROR_INVALID_NAME ->
                            stringResource(R.string.spacepro_managers_error_invalid_name)
                        SpatialHubManagersPolicy.ERROR_HUB_UNAVAILABLE ->
                            stringResource(R.string.spacepro_managers_error_unavailable)
                        SpatialHubManagersPolicy.ERROR_RESTART_UNAVAILABLE ->
                            stringResource(R.string.spacepro_managers_error_restart_unavailable)
                        SpatialHubManagersPolicy.ERROR_UNSUPPORTED ->
                            stringResource(R.string.spacepro_managers_unsupported)
                        else -> stringResource(
                            R.string.spacepro_managers_error_failed,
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
                            text = message,
                            style = spatialMetaStyle(),
                            color = palette.dangerAccent,
                            modifier = Modifier.weight(1f),
                        )
                        Button(onClick = onDismissError) {
                            Text(stringResource(R.string.spacepro_managers_dismiss))
                        }
                    }
                }

                state.lastRestartResult?.let { restart ->
                    Text(
                        text = stringResource(
                            R.string.spacepro_managers_restart_result,
                            restart.manager,
                            restart.mode.orEmpty().ifBlank { "ok" },
                        ),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                }

                state.activeInstallCode?.let { install ->
                    InstallCodeCard(
                        install = install,
                        revealed = codeRevealed,
                        onToggleReveal = { codeRevealed = !codeRevealed },
                        onCopy = { onCopyInstallCode(install.code) },
                        onDismiss = onDismissInstallCode,
                    )
                }

                if (state.sortedManagers.isEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_managers_empty),
                        style = spatialBodyStyle(),
                        color = palette.secondaryInk,
                    )
                } else {
                    val defaultId = state.effectiveDefaultId
                    state.sortedManagers.forEach { manager ->
                        key(manager.id) {
                            ManagerEntryRow(
                                manager = manager,
                                isDefault = SpatialHubManagersPolicy.isDefaultManager(manager, defaultId),
                                isBusy = manager.id in state.busyManagerIds,
                                defaultId = defaultId,
                                isRenaming = renamingId == manager.id,
                                renameDraft = renameDraft,
                                isConfirmingDelete = confirmDeleteId == manager.id,
                                onStartRename = {
                                    renamingId = manager.id
                                    renameDraft = manager.name
                                    confirmDeleteId = null
                                },
                                onRenameDraftChange = { renameDraft = it },
                                onCancelRename = {
                                    renamingId = null
                                    renameDraft = ""
                                },
                                onSaveRename = {
                                    val valid = SpatialHubManagersPolicy.validateName(renameDraft) ?: return@ManagerEntryRow
                                    onRenameManager(manager.id, valid)
                                    renamingId = null
                                    renameDraft = ""
                                },
                                onMakeDefault = { onMakeDefault(manager.id) },
                                onToggleHide = { onSetHide(manager.id, !manager.hide) },
                                onNewCode = {
                                    codeRevealed = false
                                    onNewCode(manager.id)
                                },
                                onRestart = { onRestartManager(manager.id) },
                                onRequestDelete = {
                                    confirmDeleteId = manager.id
                                    renamingId = null
                                },
                                onCancelDelete = { confirmDeleteId = null },
                                onConfirmDelete = {
                                    onDeleteManager(manager.id)
                                    confirmDeleteId = null
                                },
                            )
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun InstallCodeCard(
    install: RedactedInstallCode,
    revealed: Boolean,
    onToggleReveal: () -> Unit,
    onCopy: () -> Unit,
    onDismiss: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val maskedCd = stringResource(R.string.spacepro_managers_code_masked_cd)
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
            text = stringResource(R.string.spacepro_managers_code_title, install.managerName.ifBlank { install.managerId }),
            style = spatialSubtitleStyle(),
            color = palette.primaryInk,
        )
        Text(
            text = if (revealed) install.code else stringResource(R.string.spacepro_managers_code_masked),
            style = spatialBodyStyle(),
            color = palette.primaryInk,
            modifier = if (revealed) Modifier else Modifier.semantics { contentDescription = maskedCd },
        )
        if (install.expiresAt.isNotBlank()) {
            Text(
                text = stringResource(R.string.spacepro_managers_code_expires, install.expiresAt),
                style = spatialMetaStyle(),
                color = palette.secondaryInk,
            )
        }
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Button(onClick = onToggleReveal) {
                Text(
                    stringResource(
                        if (revealed) R.string.spacepro_managers_code_hide
                        else R.string.spacepro_managers_code_reveal,
                    ),
                )
            }
            Button(onClick = onCopy) {
                Text(stringResource(R.string.spacepro_managers_code_copy))
            }
            Button(onClick = onDismiss) {
                Text(stringResource(R.string.spacepro_managers_dismiss))
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ManagerEntryRow(
    manager: HubManager,
    isDefault: Boolean,
    isBusy: Boolean,
    defaultId: String,
    isRenaming: Boolean,
    renameDraft: String,
    isConfirmingDelete: Boolean,
    onStartRename: () -> Unit,
    onRenameDraftChange: (String) -> Unit,
    onCancelRename: () -> Unit,
    onSaveRename: () -> Unit,
    onMakeDefault: () -> Unit,
    onToggleHide: () -> Unit,
    onNewCode: () -> Unit,
    onRestart: () -> Unit,
    onRequestDelete: () -> Unit,
    onCancelDelete: () -> Unit,
    onConfirmDelete: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    val displayName = manager.name.ifBlank { manager.id }
    val renameHint = stringResource(R.string.spacepro_managers_name_hint)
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
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Text(
                text = displayName,
                style = spatialSubtitleStyle(),
                color = palette.primaryInk,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            ManagerPill(
                label = stringResource(
                    when {
                        manager.isInstalling -> R.string.spacepro_managers_status_installing
                        manager.online -> R.string.spacepro_managers_status_online
                        else -> R.string.spacepro_managers_status_offline
                    },
                ),
            )
            if (isDefault) {
                ManagerPill(label = stringResource(R.string.spacepro_managers_badge_default))
            }
            if (manager.builtin) {
                ManagerPill(label = stringResource(R.string.spacepro_managers_badge_builtin))
            }
            if (manager.hidden) {
                ManagerPill(label = stringResource(R.string.spacepro_managers_badge_hidden))
            }
        }

        if (isRenaming) {
            TextField(
                value = renameDraft,
                onValueChange = onRenameDraftChange,
                placeholder = { Text(renameHint) },
                singleLine = true,
                modifier = Modifier
                    .fillMaxWidth()
                    .semantics { contentDescription = "$displayName $renameHint" },
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Button(
                    enabled = !isBusy && SpatialHubManagersPolicy.validateName(renameDraft) != null,
                    onClick = onSaveRename,
                ) {
                    Text(stringResource(R.string.spacepro_managers_save))
                }
                Button(onClick = onCancelRename) {
                    Text(stringResource(R.string.spacepro_managers_cancel))
                }
            }
        } else if (isConfirmingDelete) {
            Text(
                text = stringResource(R.string.spacepro_managers_delete_confirm, displayName),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Button(
                    enabled = !isBusy,
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.dangerAccent,
                        contentColor = palette.onDangerAccent,
                    ),
                    onClick = onConfirmDelete,
                ) {
                    Text(stringResource(R.string.spacepro_managers_delete))
                }
                Button(onClick = onCancelDelete) {
                    Text(stringResource(R.string.spacepro_managers_cancel))
                }
            }
        } else {
            val renameLabel = stringResource(R.string.spacepro_managers_rename)
            val restartLabel = stringResource(R.string.spacepro_managers_restart)
            val deleteLabel = stringResource(R.string.spacepro_managers_delete)
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            ) {
                Button(
                    enabled = !isBusy,
                    onClick = onStartRename,
                    modifier = Modifier.semantics { contentDescription = "$renameLabel $displayName" },
                ) {
                    Text(renameLabel)
                }
                if (SpatialHubManagersPolicy.canMakeDefault(manager, defaultId)) {
                    Button(enabled = !isBusy, onClick = onMakeDefault) {
                        Text(stringResource(R.string.spacepro_managers_make_default))
                    }
                }
                if (SpatialHubManagersPolicy.canToggleHide(manager, defaultId)) {
                    Button(enabled = !isBusy, onClick = onToggleHide) {
                        Text(
                            stringResource(
                                if (manager.hide) R.string.spacepro_managers_show
                                else R.string.spacepro_managers_hide,
                            ),
                        )
                    }
                }
                if (SpatialHubManagersPolicy.canIssueNewCode(manager)) {
                    Button(enabled = !isBusy, onClick = onNewCode) {
                        Text(stringResource(R.string.spacepro_managers_new_code))
                    }
                }
                if (SpatialHubManagersPolicy.canRestart(manager)) {
                    Button(
                        enabled = !isBusy,
                        onClick = onRestart,
                        modifier = Modifier.semantics { contentDescription = "$restartLabel $displayName" },
                    ) {
                        Text(restartLabel)
                    }
                }
                if (SpatialHubManagersPolicy.canDelete(manager, defaultId)) {
                    Button(
                        enabled = !isBusy,
                        onClick = onRequestDelete,
                        modifier = Modifier.semantics { contentDescription = "$deleteLabel $displayName" },
                    ) {
                        Text(deleteLabel)
                    }
                }
            }
        }
    }
}

@Composable
private fun ManagerPill(label: String) {
    val palette = LocalSpatialPalette.current
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(palette.selectedSurface)
            .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.MicroGap),
    ) {
        Text(
            text = label,
            style = spatialMetaStyle(),
            color = palette.primaryInk,
            maxLines = 1,
        )
    }
}
