package persona.feature.assistant.health

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import persona.core.designsystem.JDialog
import persona.core.designsystem.JDivider
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JNotice
import persona.core.designsystem.JSwitch
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.feature.assistant.R

/**
 * Dialog for choosing which items Health tracks and arranging their order (`health.items`).
 * Unknown and platform-hidden server IDs are preserved in their original relative positions on save.
 */
@Composable
internal fun HealthItemsEditorDialog(
    state: HealthSpaceState,
    onToggle: (Int, Boolean) -> Unit,
    onMove: (Int, Int) -> Unit,
    onSave: () -> Unit,
    onDismiss: () -> Unit,
) {
    JDialog(
        onDismiss = onDismiss,
        title = stringResource(R.string.assistant_health_items_title),
        text = stringResource(R.string.assistant_health_items_intro),
        confirm = stringResource(R.string.assistant_health_items_save) to onSave,
        dismiss = stringResource(R.string.assistant_health_items_cancel) to onDismiss,
        confirmEnabled = !state.offline && !state.editorSaving,
        confirmLoading = state.editorSaving,
    ) {
        Column(
            modifier = Modifier.fillMaxWidth().testTag("health-items-editor"),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            if (state.editorConflict) {
                JNotice(
                    text = stringResource(R.string.assistant_health_items_stale),
                    status = Status.NeedsYou,
                    icon = PersonaIcons.info,
                    modifier = Modifier.testTag("health-items-conflict"),
                )
            }
            state.editorError?.takeIf(String::isNotBlank)?.let { error ->
                JNotice(
                    text = stringResource(R.string.assistant_health_items_save_failed, error),
                    status = Status.Error,
                    icon = PersonaIcons.error,
                )
            }
            Column(modifier = Modifier.fillMaxWidth()) {
                state.editorRows.forEachIndexed { index, row ->
                    val label = healthItemLabel(row.id.kind)
                    if (index > 0) JDivider()
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .testTag("health-item-row-${row.id.wireValue}"),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    ) {
                        Text(
                            text = label,
                            style = PersonaTheme.type.headline,
                            color = PersonaTheme.palette.ink,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f),
                        )
                        JIconButton(
                            icon = PersonaIcons.queueUp,
                            contentDescription = stringResource(R.string.assistant_health_items_move_up, label),
                            onClick = { onMove(index, -1) },
                            enabled = !state.editorSaving && index > 0,
                            raised = false,
                        )
                        JIconButton(
                            icon = PersonaIcons.queueDown,
                            contentDescription = stringResource(R.string.assistant_health_items_move_down, label),
                            onClick = { onMove(index, 1) },
                            enabled = !state.editorSaving && index < state.editorRows.lastIndex,
                            raised = false,
                        )
                        JSwitch(
                            checked = row.enabled,
                            onCheckedChange = { checked -> onToggle(index, checked) },
                            enabled = !state.editorSaving,
                        )
                    }
                }
            }
        }
    }
}
