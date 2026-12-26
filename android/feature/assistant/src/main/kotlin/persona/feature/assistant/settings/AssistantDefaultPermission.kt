package persona.feature.assistant.settings

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import persona.core.contracts.api.UnifiedPermissionTiers
import persona.core.designsystem.*
import persona.feature.assistant.R

@Composable
internal fun assistantPermissionTierLabel(tier: String): String = when (UnifiedPermissionTiers.normalize(tier)) {
    UnifiedPermissionTiers.ACCEPT_EDITS -> stringResource(R.string.assistant_settings_permission_edits)
    UnifiedPermissionTiers.AUTO -> stringResource(R.string.assistant_settings_permission_auto)
    UnifiedPermissionTiers.FULL_ACCESS -> stringResource(R.string.assistant_settings_permission_full)
    else -> stringResource(R.string.assistant_settings_permission_default)
}

/**
 * The manager's future-session default, distinct from the current main conversation's mode.
 * When [unifiedTier] is non-null (manager supports unified `permission_tier`), renders a read-only
 * summary row that navigates to Settings → Permissions instead of a conflicting writable picker.
 */
@Composable
internal fun AssistantDefaultPermission(
    mode: String,
    enabled: Boolean,
    supported: Boolean,
    onPick: (String) -> Unit,
    unifiedTier: String? = null,
    onOpenPermissions: (() -> Unit)? = null,
) {
    val title = stringResource(R.string.assistant_settings_permission)
    if (!unifiedTier.isNullOrBlank()) {
        Column {
            JSectionHeader(title)
            JGroupItem(GroupPosition.Single) {
                JRow(
                    title = title,
                    value = assistantPermissionTierLabel(unifiedTier),
                    subtitle = stringResource(R.string.assistant_settings_permission_unified_managed_hint),
                    subtitleLines = 3,
                    titleLines = 2,
                    chevron = onOpenPermissions != null,
                    modifier = Modifier.testTag("assistant-default-permission-managed"),
                    onClick = onOpenPermissions,
                )
            }
        }
        return
    }
    var choosing by remember { mutableStateOf(false) }
    val options = listOf(
        "default" to R.string.assistant_settings_permission_default,
        "acceptEdits" to R.string.assistant_settings_permission_edits,
        "plan" to R.string.assistant_settings_permission_plan,
        "auto" to R.string.assistant_settings_permission_auto,
        "bypassPermissions" to R.string.assistant_settings_permission_full,
    )
    Column {
        JSectionHeader(title)
        JGroupItem(GroupPosition.Single) {
            JRow(title, value = options.firstOrNull { it.first == mode }?.let { stringResource(it.second) } ?: mode,
                subtitle = stringResource(if (supported) R.string.assistant_settings_permission_hint
                    else R.string.assistant_settings_permission_unavailable), subtitleLines = 3,
                enabled = enabled && supported, onClick = { choosing = true })
        }
    }
    if (choosing && enabled && supported) JSheet(onDismiss = { choosing = false }, title = title) {
        LazyColumn {
            itemsIndexed(options, key = { _, it -> it.first }) { index, option ->
                JGroupItem(GroupPosition.of(index, options.size)) {
                    JRow(stringResource(option.second), leading = { JRadio(mode == option.first, null) },
                        chevron = false, onClick = { choosing = false; onPick(option.first) })
                }
            }
        }
    }
}
