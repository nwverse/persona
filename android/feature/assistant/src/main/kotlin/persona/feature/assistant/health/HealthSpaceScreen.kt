package persona.feature.assistant.health

import android.content.Context
import android.net.Uri
import android.provider.OpenableColumns
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.contracts.HealthIntakeEvent
import persona.core.contracts.HealthItemsEvent
import persona.core.contracts.Hello
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.HealthApi
import persona.core.contracts.api.HealthDeviceWorkout
import persona.core.contracts.api.HealthDomain
import persona.core.contracts.api.HealthIntakeKind
import persona.core.contracts.api.HealthMemoryEntry
import persona.core.contracts.api.HealthReport
import persona.core.contracts.api.HealthTrendsSource
import persona.core.contracts.api.HubConnection
import persona.feature.assistant.ConversationRow
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JCard
import persona.core.designsystem.JChip
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JNotice
import persona.core.designsystem.JSectionHeader
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.pagePadding
import persona.feature.assistant.HealthEntry
import persona.feature.assistant.R

/**
 * Full Android Health space home (`#4052`), wired into `AssistantScreen.kt`.
 * Preserves `HealthEntry` chat history & new-chat composer while adding Today intake,
 * customizable Health items, checkup & workout reports, on-device Health Connect trends,
 * and Health-isolated memory & privacy sources.
 */
@Composable
internal fun HealthSpaceHome(
    chats: List<Session>?,
    /** The default manager [chats] was read for; a list read for another default is ignored. */
    chatsDefaultManagerId: String?,
    hubId: String,
    defaultManagerId: String,
    hubFeatures: Set<String>,
    offline: Boolean,
    healthApi: HealthApi?,
    trendsSource: HealthTrendsSource?,
    connection: HubConnection?,
    permissionRequester: (@Composable (onResult: () -> Unit) -> () -> Unit)?,
    onOpenHealthConnectInstall: (() -> Unit)?,
    contentPadding: PaddingValues,
    onOpen: (SessionKey) -> Unit,
    onCopy: (SessionKey) -> Unit,
    onQuickPrompt: (String) -> Unit,
) {
    val scope = rememberCoroutineScope()
    val context = LocalContext.current
    val store = remember(trendsSource) { HealthSpaceStore(scope = scope, trendsSource = trendsSource) }
    DisposableEffect(store) { onDispose { store.clear() } }

    LaunchedEffect(hubId, defaultManagerId, healthApi, hubFeatures, offline) {
        store.bindScope(
            hubId = hubId,
            defaultManagerId = defaultManagerId,
            api = healthApi,
            features = hubFeatures,
            offline = offline,
        )
    }

    LaunchedEffect(connection, store) {
        val conn = connection ?: return@LaunchedEffect
        conn.events.collect { event ->
            when (event) {
                HealthIntakeEvent -> store.onIntakeInvalidated()
                is HealthItemsEvent -> store.onItemsInvalidated()
                is Hello -> store.refreshRemote()
                else -> Unit
            }
        }
    }

    val state by store.state.collectAsState()
    val requestPermissions = permissionRequester?.invoke { store.refreshTrends(state.trendsDays) } ?: {}
    val documentPicker = rememberLauncherForActivityResult(ActivityResultContracts.OpenDocument()) { uri ->
        if (uri == null) return@rememberLauncherForActivityResult
        // The computer the reports list showed when the file was picked: the file goes there or nowhere.
        val generation = store.state.value.scopeGeneration
        val machineId = store.state.value.machineId
        scope.launch {
            when (val picked = readPickedReport(context, uri)) {
                is PickedReportResult.Ready -> store.uploadReport(
                    fileName = picked.name,
                    bytes = picked.bytes,
                    contentType = picked.mimeType,
                    buildPrompt = { quotedPath -> context.getString(R.string.assistant_health_reports_prompt, quotedPath) },
                    onUploadedPrompt = onQuickPrompt,
                    expectedGeneration = generation,
                    expectedMachineId = machineId,
                )
                PickedReportResult.TooLarge -> store.reportFileTooLarge(expectedGeneration = generation)
                PickedReportResult.ReadFailed -> store.reportFileReadFailed(expectedGeneration = generation)
            }
        }
    }

    val mergedChats = remember(chats, chatsDefaultManagerId, state.chats, defaultManagerId) {
        HealthEntry.history(healthHistorySource(chats, chatsDefaultManagerId, state.chats, defaultManagerId))
    }

    val hasEnhancedBackend = healthApi != null || trendsSource != null
    HealthSpaceContent(
        state = state,
        history = mergedChats,
        showFullSpace = hasEnhancedBackend,
        contentPadding = contentPadding,
        onOpenChat = onOpen,
        onCopyChat = onCopy,
        onQuickPrompt = onQuickPrompt,
        onRefresh = store::refreshAll,
        onDrankWater = store::logWaterCup,
        onOpenCustomIntake = store::openCustomIntake,
        onDismissCustomIntake = store::dismissCustomIntake,
        onSubmitCustomIntake = store::logCustomIntake,
        onUndoIntake = store::undoIntake,
        onRetryIntake = store::retryIntake,
        onDismissFeedback = store::dismissFeedback,
        onOpenItemsEditor = store::openItemsEditor,
        onToggleItemRow = store::toggleEditorRow,
        onMoveItemRow = store::moveEditorRow,
        onSaveItems = store::saveItemsEditor,
        onDismissItemsEditor = store::dismissItemsEditor,
        onUploadReport = { documentPicker.launch(arrayOf("application/pdf", "image/*")) },
        onOpenReport = store::openReport,
        onDeleteOpenReport = store::deleteOpenReport,
        onDismissReport = store::dismissReport,
        onSubmitWorkout = store::submitWorkout,
        onSelectTrendDays = store::refreshTrends,
        onRequestPermissions = requestPermissions,
        onOpenHealthConnectInstall = { onOpenHealthConnectInstall?.invoke() },
        onOpenMemory = store::openMemory,
        onDeleteOpenMemory = store::deleteOpenMemory,
        onDismissMemory = store::dismissMemory,
    )
}

/** Pure state-driven renderer for the Health space (used by both production and Compose/screenshot tests). */
@Composable
internal fun HealthSpaceContent(
    state: HealthSpaceState,
    history: List<Session>,
    showFullSpace: Boolean,
    contentPadding: PaddingValues,
    onOpenChat: (SessionKey) -> Unit,
    onCopyChat: (SessionKey) -> Unit,
    onQuickPrompt: (String) -> Unit,
    onRefresh: () -> Unit,
    onDrankWater: () -> Unit,
    onOpenCustomIntake: (HealthIntakeKind) -> Unit,
    onDismissCustomIntake: () -> Unit,
    onSubmitCustomIntake: (HealthIntakeKind, Double, String) -> Unit,
    onUndoIntake: (HealthIntakeUndoAction) -> Unit,
    onRetryIntake: (HealthIntakeRetryAction) -> Unit,
    onDismissFeedback: () -> Unit,
    onOpenItemsEditor: () -> Unit,
    onToggleItemRow: (Int, Boolean) -> Unit,
    onMoveItemRow: (Int, Int) -> Unit,
    onSaveItems: () -> Unit,
    onDismissItemsEditor: () -> Unit,
    onUploadReport: () -> Unit,
    onOpenReport: (HealthReport) -> Unit,
    onDeleteOpenReport: () -> Unit,
    onDismissReport: () -> Unit,
    onSubmitWorkout: (HealthDeviceWorkout) -> Unit,
    onSelectTrendDays: (Int) -> Unit,
    onRequestPermissions: () -> Unit,
    onOpenHealthConnectInstall: () -> Unit,
    onOpenMemory: (HealthMemoryEntry) -> Unit,
    onDeleteOpenMemory: () -> Unit,
    onDismissMemory: () -> Unit,
    listState: LazyListState = rememberLazyListState(),
) {
    LazyColumn(
        state = listState,
        modifier = Modifier.fillMaxSize().testTag("health-space-list"),
        contentPadding = PaddingValues(
            start = pagePadding,
            end = pagePadding,
            top = contentPadding.calculateTopPadding() + Tokens.Space.l,
            bottom = contentPadding.calculateBottomPadding() + Tokens.Space.xl,
        ),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
    ) {
        item(key = "health-lead") {
            HealthLeadHeader(
                showActions = showFullSpace,
                canEditItems = state.itemsFeatureEnabled && state.itemsState != null,
                onEditItems = onOpenItemsEditor,
                onRefresh = onRefresh,
            )
        }

        if (showFullSpace && state.offline) {
            item(key = "health-offline") {
                JNotice(
                    text = stringResource(R.string.assistant_health_offline_notice),
                    status = Status.Offline,
                    icon = PersonaIcons.info,
                    modifier = Modifier.testTag("health-offline-notice"),
                )
            }
        } else if (showFullSpace && state.degraded) {
            item(key = "health-degraded") {
                JNotice(
                    text = stringResource(R.string.assistant_health_degraded_notice),
                    status = Status.Unknown,
                    icon = PersonaIcons.info,
                    modifier = Modifier.testTag("health-degraded-notice"),
                )
            }
        }

        state.feedback?.let { feedback ->
            item(key = "health-feedback") {
                HealthFeedbackBanner(
                    feedback = feedback,
                    onUndo = onUndoIntake,
                    onRetry = onRetryIntake,
                    onDismiss = onDismissFeedback,
                )
            }
        }

        if (showFullSpace) {
            item(key = "health-today") {
                HealthTodaySection(
                    state = state,
                    onDrankWater = onDrankWater,
                    onOpenCustomIntake = onOpenCustomIntake,
                    onEditItems = onOpenItemsEditor,
                    onRetryLoad = onRefresh,
                )
            }
        }

        if (history.isNotEmpty()) {
            item(key = "health-history") {
                JSectionHeader(
                    title = stringResource(R.string.assistant_health_history),
                    count = history.size,
                )
            }
            itemsIndexed(history, key = { _, session -> "health/" + session.key.path }) { index, session ->
                ConversationRow(
                    session = session,
                    selected = false,
                    position = GroupPosition.of(index, history.size),
                    onOpen = { onOpenChat(session.key) },
                    onEnd = null,
                    onCopy = { onCopyChat(session.key) },
                )
            }
        } else if (showFullSpace) {
            item(key = "health-chats-empty") {
                HealthQuickStartCard(onQuickPrompt = onQuickPrompt)
            }
        }

        if (showFullSpace && state.trends != null && state.showTrendsSection) {
            item(key = "health-trends") {
                HealthTrendsSection(
                    state = state,
                    onSelectDays = onSelectTrendDays,
                    onRequestPermissions = onRequestPermissions,
                    onOpenHealthConnectInstall = onOpenHealthConnectInstall,
                )
            }
        }

        if (showFullSpace) {
            item(key = "health-reports") {
                HealthReportsSection(
                    state = state,
                    onUploadReport = onUploadReport,
                    onOpenReport = onOpenReport,
                    onRetryReports = onRefresh,
                    onSubmitWorkout = onSubmitWorkout,
                )
            }
            item(key = "health-memory-sources") {
                HealthMemoryAndSourcesSection(
                    state = state,
                    onOpenMemory = onOpenMemory,
                    onRetryMemory = onRefresh,
                )
            }
        }
    }

    state.customIntakeKind?.let { kind ->
        HealthCustomIntakeDialog(
            kind = kind,
            onDismiss = onDismissCustomIntake,
            onSubmit = { amount, note -> onSubmitCustomIntake(kind, amount, note) },
        )
    }

    if (state.editingItems) {
        HealthItemsEditorDialog(
            state = state,
            onToggle = onToggleItemRow,
            onMove = onMoveItemRow,
            onSave = onSaveItems,
            onDismiss = onDismissItemsEditor,
        )
    }

    if (state.openReport != null) {
        HealthReportDetailDialog(
            state = state,
            onDelete = onDeleteOpenReport,
            onDismiss = onDismissReport,
        )
    }

    if (state.openMemory != null) {
        HealthMemoryDetailDialog(
            state = state,
            onDelete = onDeleteOpenMemory,
            onDismiss = onDismissMemory,
        )
    }
}

@Composable
private fun HealthLeadHeader(
    showActions: Boolean,
    canEditItems: Boolean,
    onEditItems: () -> Unit,
    onRefresh: () -> Unit,
) {
    Column(
        modifier = Modifier.fillMaxWidth().padding(vertical = Tokens.Space.s),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = stringResource(R.string.assistant_health_title),
                style = PersonaTheme.type.largeTitle,
                color = PersonaTheme.palette.ink,
                modifier = Modifier.weight(1f),
            )
            if (showActions) {
                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                    if (canEditItems) {
                        JIconButton(
                            icon = PersonaIcons.options,
                            contentDescription = stringResource(R.string.assistant_health_edit_items),
                            onClick = onEditItems,
                            raised = false,
                            modifier = Modifier.testTag("health-edit-items-button"),
                        )
                    }
                    JIconButton(
                        icon = PersonaIcons.retry,
                        contentDescription = stringResource(R.string.assistant_health_refresh),
                        onClick = onRefresh,
                        raised = false,
                        modifier = Modifier.testTag("health-refresh-button"),
                    )
                }
            }
        }
        Text(
            text = stringResource(R.string.assistant_health_lead),
            style = PersonaTheme.type.callout,
            color = PersonaTheme.palette.ink2,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun HealthQuickStartCard(onQuickPrompt: (String) -> Unit) {
    val suggestions = listOf(
        stringResource(R.string.assistant_health_suggestion_sleep),
        stringResource(R.string.assistant_health_suggestion_steps),
        stringResource(R.string.assistant_health_suggestion_heart),
        stringResource(R.string.assistant_health_suggestion_log),
    )
    JCard(Modifier.fillMaxWidth().testTag("health-chats-empty")) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
            Text(
                text = stringResource(R.string.assistant_health_chats_empty_title),
                style = PersonaTheme.type.headline,
                color = PersonaTheme.palette.ink,
            )
            Text(
                text = stringResource(R.string.assistant_health_chats_empty_body),
                style = PersonaTheme.type.callout,
                color = PersonaTheme.palette.ink2,
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
            ) {
                suggestions.forEach { prompt ->
                    JChip(
                        text = prompt,
                        onClick = { onQuickPrompt(prompt) },
                        icon = PersonaIcons.health,
                    )
                }
            }
        }
    }
}

@Composable
private fun HealthFeedbackBanner(
    feedback: HealthFeedback,
    onUndo: (HealthIntakeUndoAction) -> Unit,
    onRetry: (HealthIntakeRetryAction) -> Unit,
    onDismiss: () -> Unit,
) {
    val status = when (feedback.tone) {
        HealthFeedbackTone.Success -> Status.Working
        HealthFeedbackTone.Info -> Status.Unknown
        HealthFeedbackTone.Error -> Status.Error
    }
    val icon = when (feedback.tone) {
        HealthFeedbackTone.Success -> PersonaIcons.success
        HealthFeedbackTone.Info -> PersonaIcons.info
        HealthFeedbackTone.Error -> PersonaIcons.error
    }
    val actionLabel = when {
        feedback.undo != null -> stringResource(R.string.assistant_health_today_undo)
        feedback.retry != null -> stringResource(R.string.assistant_health_today_retry)
        else -> stringResource(R.string.assistant_health_reports_close)
    }
    val onAction: () -> Unit = when {
        feedback.undo != null -> ({ onUndo(feedback.undo) })
        feedback.retry != null -> ({ onRetry(feedback.retry) })
        else -> onDismiss
    }
    JNotice(
        text = formatHealthFeedbackText(feedback),
        status = status,
        icon = icon,
        actionLabel = actionLabel,
        onAction = onAction,
        modifier = Modifier.testTag("health-feedback-banner"),
    )
}

internal sealed interface PickedReportResult {
    data class Ready(
        val name: String,
        val bytes: ByteArray,
        val mimeType: String,
    ) : PickedReportResult

    data object TooLarge : PickedReportResult
    data object ReadFailed : PickedReportResult
}

internal fun fallbackReportFileName(mimeType: String): String = when (mimeType.lowercase()) {
    "image/png" -> "checkup-report.png"
    "image/jpeg", "image/jpg" -> "checkup-report.jpg"
    "image/webp" -> "checkup-report.webp"
    else -> "checkup-report.pdf"
}

private suspend fun readPickedReport(context: Context, uri: Uri): PickedReportResult = withContext(Dispatchers.IO) {
    try {
        val resolver = context.contentResolver
        val mime = resolver.getType(uri)?.takeIf(String::isNotBlank) ?: "application/octet-stream"
        var displayName = fallbackReportFileName(mime)
        var declaredSize: Long? = null
        resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)?.use { cursor ->
            if (cursor.moveToFirst()) {
                val nameIdx = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                if (nameIdx >= 0) cursor.getString(nameIdx)?.takeIf(String::isNotBlank)?.let { displayName = it }
                val sizeIdx = cursor.getColumnIndex(OpenableColumns.SIZE)
                if (sizeIdx >= 0 && !cursor.isNull(sizeIdx)) {
                    declaredSize = cursor.getLong(sizeIdx)
                }
            }
        }
        if (declaredSize != null && declaredSize!! > HealthDomain.MAX_REPORT_UPLOAD_BYTES) {
            return@withContext PickedReportResult.TooLarge
        }
        val maxBytes = HealthDomain.MAX_REPORT_UPLOAD_BYTES
        val bytes = resolver.openInputStream(uri)?.use { stream ->
            val out = java.io.ByteArrayOutputStream()
            val buf = ByteArray(8192)
            var total = 0L
            while (true) {
                val read = stream.read(buf)
                if (read <= 0) break
                total += read
                if (total > maxBytes) return@withContext PickedReportResult.TooLarge
                out.write(buf, 0, read)
            }
            out.toByteArray()
        } ?: return@withContext PickedReportResult.ReadFailed
        if (bytes.isEmpty()) return@withContext PickedReportResult.ReadFailed
        PickedReportResult.Ready(name = displayName, bytes = bytes, mimeType = mime)
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (_: Exception) {
        PickedReportResult.ReadFailed
    }
}
