package persona.feature.settings

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.height
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.launch
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JAction
import persona.core.designsystem.JActionSheet
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.moduleapi.UIPlacementFormFactor
import persona.core.moduleapi.UIPlacementVisibilityTarget
import persona.feature.chat.ConversationHeaderAction
import persona.feature.chat.ConversationHeaderPlacement
import persona.feature.chat.LocalSavedPromptPlacements
import persona.feature.chat.LocalSavedPrompts
import persona.feature.chat.SavedPromptPlacement

@Composable
private fun placementForm() =
    if (LocalWindowLayout.current.regular) UIPlacementFormFactor.Regular else UIPlacementFormFactor.Compact

@Composable
private fun windowScope(form: UIPlacementFormFactor) = stringResource(
    if (form == UIPlacementFormFactor.Regular) R.string.settings_layout_regular else R.string.settings_layout_compact,
)

@Composable
internal fun ConversationHeaderPlacementSettings(editor: UIPlacementEditor) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val form = placementForm()
    val layout = remember(state.snapshot, form) { ConversationHeaderPlacement(state.snapshot, form) }
    val rows = ConversationHeaderAction.entries.map { action ->
        PlacementRow(action.id, stringResource(action.label), layout.choice(action), layout.target(action))
    }
    key(form) {
        val scopeHint = "${windowScope(form)}\n${stringResource(R.string.settings_layout_overflow)}"
        PlacementSettingsSection(
            editor, state, stringResource(R.string.settings_layout_conversation_header), scopeHint, rows,
        )
    }
}

@Composable
internal fun SavedPromptPlacementSettings(assistantName: String) {
    val source = LocalSavedPromptPlacements.current ?: return
    val form = placementForm()
    val current = source.editor.state.collectAsStateWithLifecycle().value
    val state = if (current.assistant == source.assistant) current else UIPlacementEditorState(access = UIPlacementAccess.Loading)
    val snapshot = source.snapshot(state)
    val prompts = LocalSavedPrompts.current
    val layout = remember(snapshot, form, prompts) { SavedPromptPlacement(snapshot, form, prompts) }
    val rows = prompts.map { prompt ->
        PlacementRow(SavedPromptPlacement.id(prompt.id), prompt.name, layout.choice(prompt.id), layout.target(prompt.id))
    }
    val ownerHint = stringResource(R.string.settings_layout_prompt_hint, assistantName)
    key(source, form) {
        PlacementSettingsSection(source.editor, state.copy(snapshot = snapshot),
            stringResource(R.string.settings_layout_prompt_title), "$ownerHint\n${windowScope(form)}", rows, privatePrompts = true)
    }
}

private data class PlacementRow(
    val id: UIPlacementID,
    val title: String,
    val choice: UIPlacementVisibility,
    val target: UIPlacementVisibilityTarget?,
)

@Composable
private fun PlacementSettingsSection(
    editor: UIPlacementEditor,
    state: UIPlacementEditorState,
    title: String,
    scopeHint: String,
    rows: List<PlacementRow>,
    privatePrompts: Boolean = false,
) {
    val scope = rememberCoroutineScope()
    var editing by remember(editor) { mutableStateOf<UIPlacementID?>(null) }
    var saving by remember(editor) { mutableStateOf(false) }
    var result by remember(editor) { mutableStateOf<UIPlacementEditResult?>(null) }
    val preview = state.snapshot
    val ready = state.access == UIPlacementAccess.Ready && !saving
    val pinned = stringResource(if (privatePrompts) R.string.settings_layout_prompt_pinned else R.string.settings_layout_pinned)
    val more = stringResource(if (privatePrompts) R.string.settings_layout_prompt_more else R.string.settings_layout_more)
    val hidden = stringResource(R.string.settings_layout_hidden)
    val labels = mapOf(UIPlacementVisibility.Pinned to pinned, UIPlacementVisibility.More to more, UIPlacementVisibility.Hidden to hidden)
    val picked = rows.firstOrNull { it.id == editing }
    val target = picked?.target

    fun save(choice: UIPlacementVisibility?) {
        if (!ready || saving || preview == null || target == null) return
        saving = true
        result = null
        scope.launch {
            try {
                result = editor.edit(preview, target.change(choice))
            } finally {
                saving = false
            }
        }
    }

    Column {
        JSectionHeader(title)
        Text(scopeHint, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
        val status = when {
            saving || state.access == UIPlacementAccess.Saving -> R.string.settings_layout_saving
            state.access == UIPlacementAccess.Loading -> R.string.settings_layout_loading
            state.access == UIPlacementAccess.Unsupported -> R.string.settings_layout_unsupported
            state.access == UIPlacementAccess.ReadOnly -> R.string.settings_layout_read_only
            state.access == UIPlacementAccess.Unavailable -> R.string.settings_layout_unavailable
            result == UIPlacementEditResult.Conflict -> R.string.settings_layout_conflict
            result == UIPlacementEditResult.Failed -> R.string.settings_layout_failed
            rows.isEmpty() && privatePrompts -> R.string.settings_layout_prompt_empty
            rows.isNotEmpty() && rows.all { it.target == null } -> R.string.settings_layout_unsupported
            else -> null
        }
        if (status != null) {
            Spacer(Modifier.height(Tokens.Space.s))
            val feedback = Modifier.semantics { liveRegion = LiveRegionMode.Polite }
            if (status == R.string.settings_layout_unavailable) {
                JNotice(stringResource(status), feedback, status = Status.Offline,
                    actionLabel = stringResource(R.string.settings_retry_read), onAction = editor::refresh)
            } else {
                Text(stringResource(status), feedback, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
            }
        }
        if (rows.isNotEmpty()) Spacer(Modifier.height(Tokens.Space.s))
        rows.forEachIndexed { index, row ->
            JGroupItem(GroupPosition.of(index, rows.size)) {
                JRow(row.title, value = labels.getValue(row.choice), titleLines = 2, enabled = ready && row.target != null,
                    onClick = { editing = row.id })
            }
        }
    }
    if (picked != null && target != null && ready) {
        JActionSheet(
            title = picked.title,
            onDismiss = { editing = null },
            multilineActions = true,
            actions = UIPlacementVisibility.ALL.map { choice ->
                JAction(labels.getValue(choice), checked = picked.choice == choice,
                    enabled = picked.choice != choice || !target.hasOverride, onClick = { save(choice) })
            } + JAction(stringResource(R.string.settings_layout_restore),
                enabled = target.hasOverride, separatorBefore = true, onClick = { save(null) }),
        )
    }
}
