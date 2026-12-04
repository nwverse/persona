package persona.feature.settings

import android.content.res.Resources
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import kotlinx.coroutines.launch
import persona.core.contracts.api.ModelProfile
import persona.core.contracts.api.ModelProvider
import persona.core.contracts.api.ModelResetOverridesResponse
import persona.core.contracts.api.ModelSwitchAllResponse
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JListPage
import persona.core.designsystem.JLoading
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.JSheet
import persona.core.designsystem.JSwitchRow
import persona.core.designsystem.JTag
import persona.core.designsystem.JTextField
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons

internal fun LazyListScope.modelBulkSection(
    res: Resources,
    state: ModelSwitchAllUiState,
    query: String,
    onOpenSwitchAll: () -> Unit,
    onOpenResetOverrides: () -> Unit,
) {
    if (state.supported != true || query.isNotBlank()) return
    val picks = state.overrides.conversationPicks.size
    val routines = state.overrides.routineOverrides.size
    val resetSubtitle = if (picks == 0 && routines == 0) {
        res.getString(R.string.settings_model_bulk_reset_entry_none)
    } else {
        res.getString(R.string.settings_model_bulk_reset_entry_summary, picks, routines)
    }
    item("model-bulk-header") {
        JSectionHeader(stringResource(R.string.settings_model_bulk_section_title))
    }
    item("model-bulk-switch-entry") {
        JGroupItem(GroupPosition(first = true, last = false)) {
            JRow(
                title = stringResource(R.string.settings_model_bulk_entry_title),
                subtitle = stringResource(R.string.settings_model_bulk_entry_subtitle),
                leadingIcon = PersonaIcons.ai,
                modifier = Modifier.testTag("model-switch-all-entry"),
                onClick = onOpenSwitchAll,
            )
        }
    }
    item("model-bulk-reset-entry") {
        JGroupItem(GroupPosition(first = false, last = true)) {
            JRow(
                title = stringResource(R.string.settings_model_bulk_reset_entry_title),
                subtitle = resetSubtitle,
                leadingIcon = PersonaIcons.undo,
                modifier = Modifier.testTag("model-reset-overrides-entry"),
                onClick = onOpenResetOverrides,
            )
        }
    }
}

@Composable
internal fun ModelSwitchAllPage(
    bulkModel: ModelSwitchAllModel,
    providers: List<ModelProvider>,
    activeProfile: ModelProfile?,
    onBack: () -> Unit,
    onApplied: (ModelSwitchAllResponse) -> Unit,
) {
    val state by bulkModel.state.collectAsState()
    val res = LocalResources.current
    val scope = rememberCoroutineScope()
    val selectable = remember(providers) { selectableBulkProviders(providers) }
    val selectedProvider = selectable.firstOrNull { it.id == state.providerId }
    var activePicker by remember { mutableStateOf<String?>(null) }

    LaunchedEffect(providers, activeProfile?.id) {
        bulkModel.syncDefaults(providers, activeProfile != null)
    }
    LaunchedEffect(selectedProvider?.id, selectedProvider?.kind) {
        bulkModel.loadModelsForProvider(selectedProvider)
    }

    val preview = state.preview
    if (preview != null) {
        ModelSwitchAllPreviewPage(
            preview = preview,
            applying = state.applyBusy,
            error = state.error?.resolve(res),
            onBack = { bulkModel.clearPreview() },
            onConfirm = {
                scope.launch {
                    val result = bulkModel.applySwitch()
                    if (result != null) onApplied(result)
                }
            },
        )
        return
    }

    val providerDisplay = selectedProvider?.let { p ->
        if (p.kind == "api") res.getString(R.string.settings_model_bulk_provider_api_suffix, p.displayName)
        else p.displayName
    }.orEmpty()
    val modelDisplay = when {
        state.customModelMode -> state.customModelText.ifBlank { res.getString(R.string.settings_model_bulk_model_custom) }
        state.modelId.isNotBlank() -> state.listedModels.firstOrNull { it.id == state.modelId }?.label ?: state.modelId
        !selectedProvider?.model.isNullOrBlank() -> res.getString(R.string.settings_model_bulk_model_default_named, selectedProvider.model.orEmpty())
        else -> res.getString(R.string.settings_model_bulk_model_default)
    }
    val effortDisplay = when (state.effort) {
        "" -> res.getString(R.string.settings_model_bulk_effort_default)
        "off" -> res.getString(R.string.settings_model_bulk_effort_off)
        else -> state.effort
    }

    JListPage(title = stringResource(R.string.settings_model_bulk_page_title), onBack = onBack) {
        item("intro") {
            SettingsCaption(stringResource(R.string.settings_model_bulk_intro), Modifier.padding(top = Tokens.Space.s))
        }
        item("target-header") {
            JSectionHeader(stringResource(R.string.settings_model_bulk_target_section))
        }
        item("provider-row") {
            JGroupItem(GroupPosition(first = true, last = false)) {
                JRow(
                    title = stringResource(R.string.settings_model_bulk_provider_label),
                    value = providerDisplay,
                    modifier = Modifier.testTag("model-bulk-provider-row"),
                    onClick = { activePicker = "provider" },
                )
            }
        }
        item("model-row") {
            JGroupItem(GroupPosition(first = false, last = false)) {
                JRow(
                    title = stringResource(R.string.settings_model_bulk_model_label),
                    value = modelDisplay,
                    modifier = Modifier.testTag("model-bulk-model-row"),
                    onClick = { activePicker = "model" },
                )
            }
        }
        item("effort-row") {
            JGroupItem(GroupPosition(first = false, last = true)) {
                JRow(
                    title = stringResource(R.string.settings_model_bulk_effort_label),
                    value = effortDisplay,
                    modifier = Modifier.testTag("model-bulk-effort-row"),
                    onClick = { activePicker = "effort" },
                )
            }
        }
        if (state.customModelMode) {
            item("custom-model-input") {
                JTextField(
                    value = state.customModelText,
                    onValueChange = { bulkModel.setCustomModelText(it) },
                    placeholder = stringResource(R.string.settings_model_bulk_model_custom_hint),
                    singleLine = true,
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(top = Tokens.Space.s)
                        .testTag("model-bulk-custom-model-input"),
                )
            }
        }
        item("options-header") {
            JSectionHeader(stringResource(R.string.settings_model_bulk_options_section))
        }
        item("opt-sub") {
            JGroupItem(GroupPosition(first = true, last = false)) {
                JSwitchRow(
                    title = stringResource(R.string.settings_model_bulk_opt_sub_title),
                    subtitle = stringResource(R.string.settings_model_bulk_opt_sub_subtitle),
                    checked = state.includeSubPurposes,
                    onCheckedChange = { bulkModel.setIncludeSubPurposes(it) },
                    modifier = Modifier.testTag("model-bulk-opt-sub"),
                )
            }
        }
        item("opt-tiers") {
            val tierSubtitle = activeProfile?.let { res.getString(R.string.settings_model_bulk_opt_tiers_named, it.displayName) }
                ?: res.getString(R.string.settings_model_bulk_opt_tiers_none)
            JGroupItem(GroupPosition(first = false, last = false)) {
                JSwitchRow(
                    title = stringResource(R.string.settings_model_bulk_opt_tiers_title),
                    subtitle = tierSubtitle,
                    checked = state.includeTiers,
                    onCheckedChange = { bulkModel.setIncludeTiers(it) },
                    modifier = Modifier.testTag("model-bulk-opt-tiers"),
                )
            }
        }
        item("opt-picks") {
            JGroupItem(GroupPosition(first = false, last = false)) {
                JSwitchRow(
                    title = stringResource(R.string.settings_model_bulk_opt_picks_title, state.overrides.conversationPicks.size),
                    subtitle = stringResource(R.string.settings_model_bulk_opt_picks_subtitle),
                    checked = state.clearConversationPicks,
                    onCheckedChange = { bulkModel.setClearConversationPicks(it) },
                    modifier = Modifier.testTag("model-bulk-opt-picks"),
                )
            }
        }
        item("opt-routines") {
            JGroupItem(GroupPosition(first = false, last = true)) {
                JSwitchRow(
                    title = stringResource(R.string.settings_model_bulk_opt_routines_title, state.overrides.routineOverrides.size),
                    subtitle = stringResource(R.string.settings_model_bulk_opt_routines_subtitle),
                    checked = state.clearRoutineOverrides,
                    onCheckedChange = { bulkModel.setClearRoutineOverrides(it) },
                    modifier = Modifier.testTag("model-bulk-opt-routines"),
                )
            }
        }
        state.error?.let { err ->
            item("error") {
                JNotice(err.resolve(res), Modifier.padding(top = Tokens.Space.m), status = Status.NeedsYou)
            }
        }
        item("preview-action") {
            JButton(
                text = stringResource(R.string.settings_model_bulk_preview_button),
                onClick = { scope.launch { bulkModel.previewSwitch() } },
                loading = state.previewBusy,
                enabled = state.providerId.isNotBlank() && !state.previewBusy,
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = Tokens.Space.l)
                    .testTag("model-bulk-preview-button"),
            )
        }
    }

    ModelBulkPickerSheets(
        activePicker = activePicker,
        providers = selectable,
        selectedProvider = selectedProvider,
        state = state,
        onDismiss = { activePicker = null },
        onSelectProvider = { bulkModel.selectProvider(it); activePicker = null },
        onSelectModel = { bulkModel.selectModel(it); activePicker = null },
        onSelectCustomModel = { bulkModel.enableCustomModel(); activePicker = null },
        onSelectEffort = { bulkModel.selectEffort(it); activePicker = null },
    )
}

@Composable
private fun ModelBulkPickerSheets(
    activePicker: String?,
    providers: List<ModelProvider>,
    selectedProvider: ModelProvider?,
    state: ModelSwitchAllUiState,
    onDismiss: () -> Unit,
    onSelectProvider: (String) -> Unit,
    onSelectModel: (String) -> Unit,
    onSelectCustomModel: () -> Unit,
    onSelectEffort: (String) -> Unit,
) {
    val res = LocalResources.current
    when (activePicker) {
        "provider" -> JSheet(
            onDismiss = onDismiss,
            title = stringResource(R.string.settings_model_bulk_provider_pick_title),
            scrollable = true,
        ) {
            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                providers.forEachIndexed { index, provider ->
                    val label = if (provider.kind == "api") {
                        res.getString(R.string.settings_model_bulk_provider_api_suffix, provider.displayName)
                    } else {
                        provider.displayName
                    }
                    JGroupItem(GroupPosition.of(index, providers.size)) {
                        JRow(
                            title = label,
                            subtitle = provider.model?.takeIf(String::isNotBlank),
                            selected = provider.id == state.providerId,
                            chevron = false,
                            onClick = { onSelectProvider(provider.id) },
                        )
                    }
                }
            }
        }
        "model" -> JSheet(
            onDismiss = onDismiss,
            title = stringResource(R.string.settings_model_bulk_model_pick_title),
            scrollable = true,
        ) {
            val total = state.listedModels.size + 2
            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                val defaultLabel = selectedProvider?.model?.takeIf(String::isNotBlank)?.let {
                    res.getString(R.string.settings_model_bulk_model_default_named, it)
                } ?: res.getString(R.string.settings_model_bulk_model_default)
                JGroupItem(GroupPosition.of(0, total)) {
                    JRow(
                        title = defaultLabel,
                        selected = !state.customModelMode && state.modelId.isBlank(),
                        chevron = false,
                        onClick = { onSelectModel("") },
                    )
                }
                state.listedModels.forEachIndexed { idx, option ->
                    JGroupItem(GroupPosition.of(idx + 1, total)) {
                        JRow(
                            title = option.label,
                            selected = !state.customModelMode && state.modelId == option.id,
                            chevron = false,
                            onClick = { onSelectModel(option.id) },
                        )
                    }
                }
                JGroupItem(GroupPosition.of(total - 1, total)) {
                    JRow(
                        title = stringResource(R.string.settings_model_bulk_model_custom),
                        selected = state.customModelMode,
                        chevron = false,
                        onClick = onSelectCustomModel,
                    )
                }
            }
        }
        "effort" -> JSheet(
            onDismiss = onDismiss,
            title = stringResource(R.string.settings_model_bulk_effort_pick_title),
            scrollable = true,
        ) {
            val levels = buildList {
                add("")
                if (selectedProvider?.kind == "api") add("off")
                addAll(ModelProfileRules.EFFORT_LEVELS)
            }
            Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                levels.forEachIndexed { idx, level ->
                    val label = when (level) {
                        "" -> res.getString(R.string.settings_model_bulk_effort_default)
                        "off" -> res.getString(R.string.settings_model_bulk_effort_off)
                        else -> level
                    }
                    JGroupItem(GroupPosition.of(idx, levels.size)) {
                        JRow(
                            title = label,
                            selected = state.effort == level,
                            chevron = false,
                            onClick = { onSelectEffort(level) },
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun ModelSwitchAllPreviewPage(
    preview: ModelSwitchAllResponse,
    applying: Boolean,
    error: String?,
    onBack: () -> Unit,
    onConfirm: () -> Unit,
) {
    val res = LocalResources.current
    val targetLabel = formatBulkBinding(res, preview.target)
    JListPage(title = stringResource(R.string.settings_model_bulk_preview_title), onBack = onBack) {
        item("target") {
            JNotice(
                stringResource(R.string.settings_model_bulk_preview_target, targetLabel),
                Modifier.padding(top = Tokens.Space.s).testTag("model-bulk-preview-target"),
            )
        }
        if (preview.totalChangeCount == 0) {
            item("nothing") {
                JNotice(
                    stringResource(R.string.settings_model_bulk_preview_nothing),
                    Modifier.padding(top = Tokens.Space.s).testTag("model-bulk-preview-nothing"),
                )
            }
        }
        if (preview.purposes.isNotEmpty()) {
            item("purposes-header") {
                JSectionHeader(stringResource(R.string.settings_model_bulk_preview_purposes, preview.purposes.size))
            }
            itemsIndexed(preview.purposes, key = { _, item -> "bulk-p-${item.purposeId}" }) { idx, change ->
                val arrow = res.getString(
                    R.string.settings_model_bulk_change_arrow,
                    formatBulkBinding(res, change.before),
                    formatBulkBinding(res, change.after),
                )
                JGroupItem(GroupPosition.of(idx, preview.purposes.size)) {
                    JRow(title = change.name, subtitle = arrow, subtitleLines = 3, chevron = false)
                }
            }
        }
        if (preview.tiers.isNotEmpty()) {
            item("tiers-header") {
                JSectionHeader(stringResource(R.string.settings_model_bulk_preview_tiers, preview.tiers.size))
            }
            itemsIndexed(preview.tiers, key = { _, item -> "bulk-t-${item.tier}" }) { idx, change ->
                val arrow = res.getString(
                    R.string.settings_model_bulk_change_arrow,
                    formatBulkBinding(res, change.before),
                    formatBulkBinding(res, change.after),
                )
                JGroupItem(GroupPosition.of(idx, preview.tiers.size)) {
                    JRow(title = change.tier, subtitle = arrow, subtitleLines = 3, chevron = false)
                }
            }
        }
        if (preview.conversationPicks.isNotEmpty()) {
            item("picks-header") {
                JSectionHeader(stringResource(R.string.settings_model_bulk_preview_picks, preview.conversationPicks.size))
            }
            itemsIndexed(preview.conversationPicks, key = { _, item -> "bulk-c-${item.sessionId}" }) { idx, pick ->
                JGroupItem(GroupPosition.of(idx, preview.conversationPicks.size)) {
                    JRow(title = pick.title, subtitle = formatBulkBinding(res, pick.current), chevron = false)
                }
            }
        }
        if (preview.routineOverrides.isNotEmpty()) {
            item("routines-header") {
                JSectionHeader(stringResource(R.string.settings_model_bulk_preview_routines, preview.routineOverrides.size))
            }
            itemsIndexed(preview.routineOverrides, key = { _, item -> "bulk-r-${item.taskId}" }) { idx, routine ->
                JGroupItem(GroupPosition.of(idx, preview.routineOverrides.size)) {
                    JRow(title = routine.title, subtitle = formatBulkBinding(res, routine.current), chevron = false)
                }
            }
        }
        if (preview.skipped.isNotEmpty()) {
            item("skipped-header") {
                JSectionHeader(stringResource(R.string.settings_model_bulk_preview_skipped, preview.skipped.size))
            }
            itemsIndexed(preview.skipped, key = { idx, item -> "bulk-s-${item.purposeId ?: item.tier ?: item.name}-$idx" }) { idx, skipped ->
                val warn = skipped.code != "already_matches"
                JGroupItem(GroupPosition.of(idx, preview.skipped.size)) {
                    JRow(
                        title = skipped.name,
                        subtitle = skipped.reason,
                        subtitleLines = 4,
                        chevron = false,
                        modifier = Modifier.testTag("model-bulk-skipped-row-${skipped.purposeId ?: skipped.tier ?: idx}"),
                        trailing = {
                            JTag(
                                text = stringResource(
                                    if (warn) R.string.settings_model_bulk_skip_badge else R.string.settings_model_bulk_same_badge,
                                ),
                                status = if (warn) Status.NeedsYou else null,
                            )
                        },
                    )
                }
            }
        }
        if (preview.rollbackAvailable) {
            item("rollback-note") {
                SettingsCaption(stringResource(R.string.settings_model_bulk_rollback_note), Modifier.padding(top = Tokens.Space.s))
            }
        }
        if (!error.isNullOrBlank()) {
            item("apply-error") {
                JNotice(error, Modifier.padding(top = Tokens.Space.m), status = Status.NeedsYou)
            }
        }
        item("actions") {
            Column(
                modifier = Modifier.fillMaxWidth().padding(top = Tokens.Space.l),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                JButton(
                    text = stringResource(R.string.settings_model_bulk_apply_button),
                    onClick = onConfirm,
                    loading = applying,
                    enabled = !applying && preview.totalChangeCount > 0,
                    modifier = Modifier.fillMaxWidth().testTag("model-bulk-apply-button"),
                )
                JButton(
                    text = stringResource(R.string.settings_model_bulk_edit_button),
                    onClick = onBack,
                    kind = JButtonKind.Secondary,
                    enabled = !applying,
                    modifier = Modifier.fillMaxWidth(),
                )
            }
        }
    }
}

@Composable
internal fun ModelResetOverridesPage(
    bulkModel: ModelSwitchAllModel,
    onBack: () -> Unit,
    onResetDone: (ModelResetOverridesResponse) -> Unit,
) {
    val state by bulkModel.state.collectAsState()
    val res = LocalResources.current
    val scope = rememberCoroutineScope()

    LaunchedEffect(bulkModel) {
        bulkModel.loadResetPreview()
    }

    val preview = state.resetPreview
    val selectedCount = (if (state.resetPicks) preview?.conversationPicks?.size ?: 0 else 0) +
        (if (state.resetRoutines) preview?.routineOverrides?.size ?: 0 else 0)

    JListPage(title = stringResource(R.string.settings_model_bulk_reset_page_title), onBack = onBack) {
        item("intro") {
            SettingsCaption(stringResource(R.string.settings_model_bulk_reset_intro), Modifier.padding(top = Tokens.Space.s))
        }
        if (preview == null && state.resetBusy) {
            item("loading") { JLoading() }
        } else if (preview != null && preview.conversationPicks.isEmpty() && preview.routineOverrides.isEmpty()) {
            item("empty") {
                JNotice(
                    stringResource(R.string.settings_model_bulk_reset_empty),
                    Modifier.padding(top = Tokens.Space.m).testTag("model-bulk-reset-empty"),
                )
            }
        } else if (preview != null) {
            if (preview.conversationPicks.isNotEmpty()) {
                item("picks-toggle") {
                    JSectionHeader(stringResource(R.string.settings_model_bulk_preview_picks, preview.conversationPicks.size))
                }
                item("picks-switch") {
                    JGroupItem(GroupPosition.Single) {
                        JSwitchRow(
                            title = stringResource(R.string.settings_model_bulk_opt_picks_title, preview.conversationPicks.size),
                            checked = state.resetPicks,
                            onCheckedChange = { bulkModel.setResetPicks(it) },
                            modifier = Modifier.testTag("model-bulk-reset-picks-switch"),
                        )
                    }
                }
                itemsIndexed(preview.conversationPicks, key = { _, item -> "rp-${item.sessionId}" }) { idx, pick ->
                    JGroupItem(GroupPosition.of(idx, preview.conversationPicks.size)) {
                        JRow(title = pick.title, subtitle = formatBulkBinding(res, pick.current), chevron = false)
                    }
                }
            }
            if (preview.routineOverrides.isNotEmpty()) {
                item("routines-toggle") {
                    JSectionHeader(stringResource(R.string.settings_model_bulk_preview_routines, preview.routineOverrides.size))
                }
                item("routines-switch") {
                    JGroupItem(GroupPosition.Single) {
                        JSwitchRow(
                            title = stringResource(R.string.settings_model_bulk_opt_routines_title, preview.routineOverrides.size),
                            checked = state.resetRoutines,
                            onCheckedChange = { bulkModel.setResetRoutines(it) },
                            modifier = Modifier.testTag("model-bulk-reset-routines-switch"),
                        )
                    }
                }
                itemsIndexed(preview.routineOverrides, key = { _, item -> "rr-${item.taskId}" }) { idx, routine ->
                    JGroupItem(GroupPosition.of(idx, preview.routineOverrides.size)) {
                        JRow(title = routine.title, subtitle = formatBulkBinding(res, routine.current), chevron = false)
                    }
                }
            }
            state.resetError?.let { err ->
                item("reset-error") {
                    JNotice(err.resolve(res), Modifier.padding(top = Tokens.Space.m), status = Status.NeedsYou)
                }
            }
            item("confirm") {
                JButton(
                    text = stringResource(R.string.settings_model_bulk_reset_button),
                    onClick = {
                        scope.launch {
                            val result = bulkModel.applyResetOverrides()
                            if (result != null) onResetDone(result)
                        }
                    },
                    loading = state.resetBusy,
                    enabled = !state.resetBusy && selectedCount > 0,
                    modifier = Modifier.fillMaxWidth().padding(top = Tokens.Space.l).testTag("model-bulk-reset-confirm-button"),
                )
            }
        }
    }
}
