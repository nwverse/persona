package persona.feature.assistant.health

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import persona.core.contracts.api.HealthMemoryEntry
import persona.core.designsystem.JCard
import persona.core.designsystem.JDialog
import persona.core.designsystem.JDivider
import persona.core.designsystem.JIcon
import persona.core.designsystem.JLoading
import persona.core.designsystem.JNotice
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon
import persona.feature.assistant.R

/** Health-space isolated memory section (`GET /api/v1/assistant/memory?space=health`) plus Data Sources & Privacy. */
@Composable
internal fun HealthMemoryAndSourcesSection(
    state: HealthSpaceState,
    onOpenMemory: (HealthMemoryEntry) -> Unit,
    onRetryMemory: () -> Unit,
) {
    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
    ) {
        if (state.memorySupported) {
            HealthMemoryBlock(
                state = state,
                onOpenMemory = onOpenMemory,
                onRetryMemory = onRetryMemory,
            )
        }
        HealthSourcesBlock()
    }
}

@Composable
private fun HealthMemoryBlock(
    state: HealthSpaceState,
    onOpenMemory: (HealthMemoryEntry) -> Unit,
    onRetryMemory: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val entries = state.memory

    Column(
        modifier = Modifier.fillMaxWidth().testTag("health-memory-section"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        JSectionHeader(
            title = stringResource(R.string.assistant_health_memory_title),
            count = entries?.size?.takeIf { it > 0 },
        )
        when {
            state.memoryError != null && entries.isNullOrEmpty() -> {
                JNotice(
                    text = stringResource(R.string.assistant_health_memory_load_failed, state.memoryError),
                    status = Status.Error,
                    icon = PersonaIcons.error,
                    actionLabel = stringResource(R.string.assistant_health_today_retry),
                    onAction = onRetryMemory,
                )
            }
            entries == null && state.memoryLoading -> {
                JLoading(Modifier.testTag("health-memory-loading"))
            }
            entries.isNullOrEmpty() -> {
                JCard(Modifier.fillMaxWidth()) {
                    Text(
                        text = stringResource(R.string.assistant_health_memory_empty),
                        style = PersonaTheme.type.callout,
                        color = palette.ink2,
                    )
                }
            }
            else -> {
                JCard(Modifier.fillMaxWidth()) {
                    Column(modifier = Modifier.fillMaxWidth()) {
                        entries.forEachIndexed { index, entry ->
                            if (index > 0) JDivider()
                            MemoryEntryRow(entry = entry, onClick = { onOpenMemory(entry) })
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun MemoryEntryRow(
    entry: HealthMemoryEntry,
    onClick: () -> Unit,
) {
    val palette = PersonaTheme.palette
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onClick)
            .padding(vertical = Tokens.Space.s)
            .testTag("health-memory-${entry.name}"),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        JIcon(
            icon = PersonaIcons.memory,
            contentDescription = null,
            tint = palette.accent,
        )
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        ) {
            Text(
                text = entry.title,
                style = PersonaTheme.type.headline,
                color = palette.ink,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            if (entry.detail.isNotBlank()) {
                Text(
                    text = entry.detail,
                    style = PersonaTheme.type.caption,
                    color = palette.ink2,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        JIcon(
            icon = PersonaIcons.disclosure,
            contentDescription = null,
            tint = palette.ink3,
            size = Tokens.Size.markS,
        )
    }
}

@Composable
private fun HealthSourcesBlock() {
    Column(
        modifier = Modifier.fillMaxWidth().testTag("health-sources-section"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        JSectionHeader(title = stringResource(R.string.assistant_health_sources_title))
        JCard(Modifier.fillMaxWidth()) {
            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
                SourceInfoRow(
                    icon = PersonaIcons.phone,
                    title = stringResource(R.string.assistant_health_source_phone_title),
                    body = stringResource(R.string.assistant_health_source_phone_body),
                )
                JDivider()
                SourceInfoRow(
                    icon = PersonaIcons.document,
                    title = stringResource(R.string.assistant_health_source_reports_title),
                    body = stringResource(R.string.assistant_health_source_reports_body),
                )
                JDivider()
                SourceInfoRow(
                    icon = PersonaIcons.locked,
                    title = stringResource(R.string.assistant_health_source_privacy_title),
                    body = stringResource(R.string.assistant_health_source_privacy_body),
                )
            }
        }
    }
}

@Composable
private fun SourceInfoRow(
    icon: PhIcon,
    title: String,
    body: String,
) {
    val palette = PersonaTheme.palette
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        verticalAlignment = Alignment.Top,
    ) {
        JIcon(icon = icon, contentDescription = null, tint = palette.ink2)
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        ) {
            Text(text = title, style = PersonaTheme.type.headline, color = palette.ink)
            Text(text = body, style = PersonaTheme.type.caption, color = palette.ink2)
        }
    }
}

/** Detail & delete dialog for a single Health memory note. */
@Composable
internal fun HealthMemoryDetailDialog(
    state: HealthSpaceState,
    onDelete: () -> Unit,
    onDismiss: () -> Unit,
) {
    val entry = state.openMemory ?: return
    // Deleting is permanent, so it asks first; a failed delete keeps the confirmation open with its reason.
    var confirmingDelete by remember(entry.name) { mutableStateOf(state.memoryDeleteError != null) }

    if (confirmingDelete) {
        JDialog(
            onDismiss = { confirmingDelete = false },
            title = entry.title,
            text = stringResource(R.string.assistant_health_memory_delete_body),
            confirm = stringResource(R.string.assistant_health_memory_delete_confirm) to onDelete,
            dismiss = stringResource(R.string.assistant_health_items_cancel) to { confirmingDelete = false },
            destructive = true,
            confirmEnabled = !state.offline && !state.deletingMemory,
            confirmLoading = state.deletingMemory,
        ) {
            state.memoryDeleteError?.let { reason ->
                JNotice(
                    text = stringResource(R.string.assistant_health_memory_delete_failed, reason),
                    status = Status.Error,
                    icon = PersonaIcons.error,
                    modifier = Modifier.testTag("health-memory-delete-error"),
                )
            }
        }
        return
    }

    JDialog(
        onDismiss = onDismiss,
        title = entry.title,
        confirm = stringResource(R.string.assistant_health_reports_close) to onDismiss,
        dismiss = if (!state.offline) {
            stringResource(R.string.assistant_health_memory_delete) to { confirmingDelete = true }
        } else null,
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState()),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Text(
                text = entry.body.ifBlank { entry.detail },
                style = PersonaTheme.type.body,
                color = PersonaTheme.palette.ink,
            )
        }
    }
}
