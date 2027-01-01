package persona.module.taskworkspace

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JIcon
import persona.core.designsystem.JIconButton
import persona.core.designsystem.JNotice
import persona.core.designsystem.JSpark
import persona.core.designsystem.JSparkline
import persona.core.designsystem.JStatusDot
import persona.core.designsystem.JTag
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.SparkSize
import persona.core.designsystem.Status
import persona.core.designsystem.Tone
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons

/**
 * Live title/status reference for a task linked from a key result. Titles are resolved from the
 * current workspace task map at composition time and are never cached in OKR state, so a renamed
 * or deleted task always reflects the latest workspace projection.
 */
data class OkrLinkedTask(
    val id: String,
    val title: String,
    val status: Status,
)

/**
 * Lightweight, read-only Direction OKR board (Refs #51120):
 * - Objective, guardrails and out-of-scope context.
 * - Key results with three strictly separated expandable regions: criteria, newest-first notes
 *   with cursor pagination, and live linked tasks.
 * - An independent observations board (metrics, trend sparkline, optional table) decoupled from OKR.
 *
 * The card renders nothing when neither OKR nor metrics is enabled, while loading, or when the
 * hub/module is unavailable (404/501/503). It never shows a direction-level health light,
 * total score, percentage progress bar or any collection/approval controls.
 */
@Composable
internal fun DirectionOkrBoardCard(
    okr: DirectionOkrUiState,
    resolveTask: (String) -> OkrLinkedTask?,
    onOpenTask: (String) -> Unit,
    onRefresh: () -> Unit,
    onToggleKr: (String) -> Unit,
    onLoadMoreNotes: (String) -> Unit,
    onLoadMorePoints: (String) -> Unit,
    onEnsureLinkedTasks: (List<String>) -> Unit = {},
    modifier: Modifier = Modifier,
) {
    val snapshot = okr.snapshot
    if (snapshot == null) {
        if (okr.loadError) {
            OkrLoadErrorCard(onRefresh)
        }
        return
    }
    if (!okr.visible) {
        if (okr.loadError) {
            OkrLoadErrorCard(onRefresh)
        }
        return
    }

    val palette = PersonaTheme.palette
    val type = PersonaTheme.type

    JCard(
        modifier = modifier
            .fillMaxWidth()
            .testTag("task-workspace-okr-panel"),
    ) {
        Column(
            modifier = Modifier.fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            if (snapshot.legacyChanged) {
                JNotice(
                    text = stringResource(R.string.task_workspace_okr_legacy_changed),
                    status = Status.Unknown,
                    icon = PersonaIcons.info,
                    modifier = Modifier.testTag("task-workspace-okr-legacy"),
                )
            }

            if (okr.loadError) {
                JNotice(
                    text = stringResource(R.string.task_workspace_okr_load_failed),
                    status = Status.Error,
                    icon = PersonaIcons.error,
                    actionLabel = stringResource(R.string.task_workspace_retry),
                    onAction = onRefresh,
                    inlineAction = true,
                    modifier = Modifier.testTag("task-workspace-okr-load-error"),
                )
            }

            Row(verticalAlignment = Alignment.CenterVertically) {
                JIcon(
                    icon = PersonaIcons.goal,
                    contentDescription = null,
                    tint = palette.ink2,
                    modifier = Modifier.padding(end = Tokens.Space.xs),
                )
                Text(
                    text = stringResource(R.string.task_workspace_okr_section_heading),
                    style = type.headline,
                    color = palette.ink,
                    modifier = Modifier.weight(1f),
                )
                JIconButton(
                    icon = PersonaIcons.retry,
                    contentDescription = stringResource(R.string.task_workspace_refresh),
                    onClick = onRefresh,
                    modifier = Modifier.testTag("task-workspace-okr-refresh"),
                )
            }

            val okrContent = snapshot.okr?.takeIf { snapshot.okrVisible }
            if (okrContent != null) {
                if (okrContent.objective.isNotBlank()) {
                    OkrLabeledParagraph(
                        label = stringResource(R.string.task_workspace_okr_objective_label),
                        body = okrContent.objective,
                        tag = "task-workspace-okr-objective",
                    )
                }
                if (okrContent.guardrails.isNotEmpty()) {
                    OkrBulletList(
                        label = stringResource(R.string.task_workspace_okr_guardrails_label),
                        items = okrContent.guardrails,
                        icon = PersonaIcons.protection,
                        tag = "task-workspace-okr-guardrails",
                    )
                }
                if (okrContent.outOfScope.isNotEmpty()) {
                    OkrBulletList(
                        label = stringResource(R.string.task_workspace_okr_out_of_scope_label),
                        items = okrContent.outOfScope,
                        icon = PersonaIcons.model,
                        tag = "task-workspace-okr-out-of-scope",
                    )
                }

                OkrKeyResultSection(
                    okr = okr,
                    keyResults = okrContent.keyResults,
                    resolveTask = resolveTask,
                    onOpenTask = onOpenTask,
                    onToggleKr = onToggleKr,
                    onLoadMoreNotes = onLoadMoreNotes,
                    onEnsureLinkedTasks = onEnsureLinkedTasks,
                )
            }

            val metrics = snapshot.metrics?.takeIf { snapshot.metricsVisible }
            if (metrics != null) {
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(Tokens.Size.line)
                        .background(palette.line),
                )
                OkrMetricsSection(
                    okr = okr,
                    metrics = metrics,
                    onLoadMorePoints = onLoadMorePoints,
                )
            }
        }
    }
}

/** Compact retry card shown when the initial OKR load fails transiently (offline/5xx). */
@Composable
private fun OkrLoadErrorCard(onRefresh: () -> Unit) {
    JCard(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("task-workspace-okr-panel"),
    ) {
        JNotice(
            text = stringResource(R.string.task_workspace_okr_load_failed),
            status = Status.Error,
            icon = PersonaIcons.error,
            actionLabel = stringResource(R.string.task_workspace_retry),
            onAction = onRefresh,
            inlineAction = true,
            modifier = Modifier.testTag("task-workspace-okr-load-error"),
        )
    }
}

@Composable
private fun OkrLabeledParagraph(
    label: String,
    body: String,
    tag: String,
) {
    val palette = PersonaTheme.palette
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
        Text(label, style = PersonaTheme.type.labelSmall, color = palette.ink3)
        Text(
            text = body,
            style = PersonaTheme.type.body,
            color = palette.ink,
            modifier = Modifier.testTag(tag),
        )
    }
}

@Composable
private fun OkrBulletList(
    label: String,
    items: List<String>,
    icon: persona.core.designsystem.icons.PhIcon,
    tag: String,
) {
    val palette = PersonaTheme.palette
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            JIcon(icon, contentDescription = null, size = Tokens.Size.iconXS, tint = palette.ink3)
            Spacer(Modifier.width(Tokens.Space.xs))
            Text(label, style = PersonaTheme.type.labelSmall, color = palette.ink3)
        }
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .testTag(tag)
                .padding(start = Tokens.Space.l),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        ) {
            for (item in items) {
                Row {
                    Text("•", style = PersonaTheme.type.callout, color = palette.ink2)
                    Spacer(Modifier.width(Tokens.Space.xs))
                    Text(item, style = PersonaTheme.type.callout, color = palette.ink)
                }
            }
        }
    }
}

@Composable
private fun OkrKeyResultSection(
    okr: DirectionOkrUiState,
    keyResults: List<OkrKeyResult>,
    resolveTask: (String) -> OkrLinkedTask?,
    onOpenTask: (String) -> Unit,
    onToggleKr: (String) -> Unit,
    onLoadMoreNotes: (String) -> Unit,
    onEnsureLinkedTasks: (List<String>) -> Unit,
) {
    val palette = PersonaTheme.palette
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        Text(
            text = stringResource(R.string.task_workspace_okr_kr_list_label),
            style = PersonaTheme.type.label,
            color = palette.ink2,
        )
        if (keyResults.isEmpty()) {
            Text(
                text = stringResource(R.string.task_workspace_okr_kr_empty),
                style = PersonaTheme.type.callout,
                color = palette.ink3,
                modifier = Modifier.testTag("task-workspace-okr-kr-empty"),
            )
        } else {
            for (kr in keyResults) {
                OkrKeyResultRow(
                    kr = kr,
                    expanded = kr.id in okr.expandedKrIds,
                    notes = okr.notesFor(kr.id),
                    noteCursor = okr.nextNoteCursor(kr.id),
                    notesLoading = kr.id in okr.loadingNotesKrIds,
                    pagingLocked = okr.refreshing,
                    resolveTask = resolveTask,
                    onOpenTask = onOpenTask,
                    onToggle = { onToggleKr(kr.id) },
                    onLoadMoreNotes = { onLoadMoreNotes(kr.id) },
                    onEnsureLinkedTasks = onEnsureLinkedTasks,
                    snapshotGeneration = okr.okrSnapshotGen,
                )
            }
        }
    }
}

@Composable
private fun OkrKeyResultRow(
    kr: OkrKeyResult,
    expanded: Boolean,
    notes: List<OkrProgressNote>,
    noteCursor: String?,
    notesLoading: Boolean,
    resolveTask: (String) -> OkrLinkedTask?,
    onOpenTask: (String) -> Unit,
    onToggle: () -> Unit,
    onLoadMoreNotes: () -> Unit,
    onEnsureLinkedTasks: (List<String>) -> Unit,
    snapshotGeneration: Long = 0L,
    pagingLocked: Boolean = false,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val expandDescription = if (expanded) {
        stringResource(R.string.task_workspace_okr_kr_collapse, kr.title)
    } else {
        stringResource(R.string.task_workspace_okr_kr_expand, kr.title)
    }
    val stateExpandedLabel = stringResource(R.string.task_workspace_okr_state_expanded)
    val stateCollapsedLabel = stringResource(R.string.task_workspace_okr_state_collapsed)
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(PersonaTheme.shapes.controlShape),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = Tokens.MinTouch.android)
                .testTag("task-workspace-okr-kr-${kr.id}")
                .clickable(
                    role = Role.Button,
                    onClickLabel = expandDescription,
                    onClick = onToggle,
                )
                .semantics {
                    stateDescription = if (expanded) {
                        stateExpandedLabel
                    } else {
                        stateCollapsedLabel
                    }
                }
                .padding(vertical = Tokens.Space.s),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            if (kr.status != OkrKrStatus.Unknown) {
                JTag(
                    text = krStatusLabel(kr.status),
                    tone = krStatusTone(kr.status),
                    modifier = Modifier.padding(end = Tokens.Space.xs),
                )
            }
            if (!kr.scale.isNullOrBlank()) {
                JTag(
                    text = kr.scale,
                    tone = Tone.Neutral,
                    modifier = Modifier.padding(end = Tokens.Space.xs),
                )
            }
            Text(
                text = kr.title,
                style = type.bodyStrong,
                color = palette.ink,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            JIcon(
                icon = if (expanded) PersonaIcons.collapse else PersonaIcons.disclosure,
                contentDescription = expandDescription,
                tint = palette.ink3,
            )
        }

        if (expanded) {
            LaunchedEffect(kr.id, kr.linkedTaskIds, snapshotGeneration) {
                onEnsureLinkedTasks(kr.linkedTaskIds)
            }
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(start = Tokens.Space.s, end = Tokens.Space.s, bottom = Tokens.Space.s),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
            ) {
                // Zone 1: acceptance criteria.
                OkrDetailZone(label = stringResource(R.string.task_workspace_okr_kr_criteria_label)) {
                    if (kr.criteria.isEmpty()) {
                        OkrMutedText(stringResource(R.string.task_workspace_okr_kr_criteria_empty))
                    } else {
                        for (criterion in kr.criteria) {
                            OkrBulletedText(criterion)
                        }
                    }
                }

                // Zone 2: newest-first progress notes with cursor pagination.
                OkrDetailZone(label = stringResource(R.string.task_workspace_okr_kr_notes_label)) {
                    if (notes.isEmpty()) {
                        OkrMutedText(stringResource(R.string.task_workspace_okr_kr_notes_empty))
                    } else {
                        for (note in notes) {
                            OkrNoteItem(note)
                        }
                    }
                    if (noteCursor != null) {
                        JButton(
                            text = if (notesLoading) {
                                stringResource(R.string.task_workspace_okr_loading_more)
                            } else {
                                stringResource(R.string.task_workspace_okr_load_more)
                            },
                            onClick = onLoadMoreNotes,
                            kind = JButtonKind.Quiet,
                            size = JButtonSize.Small,
                            enabled = !notesLoading && !pagingLocked,
                            loading = notesLoading,
                            modifier = Modifier.testTag("task-workspace-okr-notes-load-more-${kr.id}"),
                        )
                    }
                }

                // Zone 3: live linked tasks resolved from the current workspace map.
                OkrDetailZone(label = stringResource(R.string.task_workspace_okr_kr_tasks_label)) {
                    if (kr.linkedTaskIds.isEmpty()) {
                        OkrMutedText(stringResource(R.string.task_workspace_okr_kr_tasks_empty))
                    } else {
                        for (taskId in kr.linkedTaskIds) {
                            val task = resolveTask(taskId)
                            if (task != null) {
                                Row(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .heightIn(min = Tokens.MinTouch.android)
                                        .clip(PersonaTheme.shapes.controlShape)
                                        .clickable(role = Role.Button) { onOpenTask(taskId) }
                                        .testTag("task-workspace-okr-task-$taskId")
                                        .padding(vertical = Tokens.Space.xs),
                                    verticalAlignment = Alignment.CenterVertically,
                                ) {
                                    JStatusDot(status = task.status, size = Tokens.Size.dotS)
                                    Spacer(Modifier.width(Tokens.Space.s))
                                    Text(
                                        text = task.status.localizedLabel,
                                        style = PersonaTheme.type.micro,
                                        color = PersonaTheme.palette.ink3,
                                        maxLines = 1,
                                    )
                                    Spacer(Modifier.width(Tokens.Space.xs))
                                    Text(
                                        text = task.title,
                                        style = PersonaTheme.type.callout,
                                        color = PersonaTheme.palette.ink,
                                        maxLines = 2,
                                        overflow = TextOverflow.Ellipsis,
                                        modifier = Modifier.weight(1f),
                                    )
                                    JIcon(
                                        icon = PersonaIcons.link,
                                        contentDescription = null,
                                        size = Tokens.Size.iconXS,
                                        tint = PersonaTheme.palette.ink3,
                                    )
                                }
                            } else {
                                val shortId = shortTaskId(taskId)
                                val unavailableDescription =
                                    stringResource(R.string.task_workspace_okr_task_unavailable)
                                Row(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .heightIn(min = Tokens.MinTouch.android)
                                        .padding(vertical = Tokens.Space.xs)
                                        .testTag("task-workspace-okr-task-placeholder-$taskId")
                                        .semantics {
                                            contentDescription = "$shortId. $unavailableDescription"
                                        },
                                    verticalAlignment = Alignment.CenterVertically,
                                ) {
                                    JIcon(
                                        icon = PersonaIcons.link,
                                        contentDescription = null,
                                        size = Tokens.Size.iconXS,
                                        tint = PersonaTheme.palette.ink3,
                                    )
                                    Spacer(Modifier.width(Tokens.Space.s))
                                    Text(
                                        text = stringResource(R.string.task_workspace_okr_task_placeholder, shortId),
                                        style = PersonaTheme.type.callout,
                                        color = PersonaTheme.palette.ink3,
                                    )
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun OkrDetailZone(
    label: String,
    content: @Composable () -> Unit,
) {
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        Text(
            text = label,
            style = PersonaTheme.type.labelSmall,
            color = PersonaTheme.palette.ink3,
        )
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
            content()
        }
    }
}

@Composable
private fun OkrMutedText(text: String) {
    Text(text, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink3)
}

@Composable
private fun OkrBulletedText(text: String) {
    Row {
        Text("•", style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
        Spacer(Modifier.width(Tokens.Space.xs))
        Text(
            text = text,
            style = PersonaTheme.type.callout,
            color = PersonaTheme.palette.ink,
        )
    }
}

@Composable
private fun OkrNoteItem(note: OkrProgressNote) {
    val palette = PersonaTheme.palette
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(PersonaTheme.shapes.controlShape)
            .background(palette.surfaceStrong)
            .padding(Tokens.Space.s),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        Text(
            text = note.text.ifBlank { "—" },
            style = PersonaTheme.type.callout,
            color = palette.ink,
        )
        val time = OkrFormat.timestamp(note.at)
        if (time != null) {
            Text(time, style = PersonaTheme.type.micro, color = palette.ink3)
        }
    }
}

@Composable
private fun OkrMetricsSection(
    okr: DirectionOkrUiState,
    metrics: DirectionMetricsContent,
    onLoadMorePoints: (String) -> Unit,
) {
    val palette = PersonaTheme.palette
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
            Text(
                text = stringResource(R.string.task_workspace_okr_metrics_heading),
                style = PersonaTheme.type.label,
                color = palette.ink2,
            )
            Text(
                text = stringResource(R.string.task_workspace_okr_metrics_note),
                style = PersonaTheme.type.caption,
                color = palette.ink3,
            )
        }

        for (metric in metrics.metrics) {
            OkrMetricCard(
                metric = metric,
                points = okr.pointsFor(metric.id),
                nextCursor = okr.nextPointCursor(metric.id),
                loading = metric.id in okr.loadingPointsMetricIds,
                pagingLocked = okr.refreshing,
                onLoadMore = { onLoadMorePoints(metric.id) },
            )
        }

        metrics.table?.let { table ->
            OkrMetricTableView(table)
        }
    }
}

@Composable
private fun OkrMetricCard(
    metric: OkrMetric,
    points: List<OkrMetricPoint>,
    nextCursor: String?,
    loading: Boolean,
    pagingLocked: Boolean = false,
    onLoadMore: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val latest = points.firstOrNull()
    val chartValues = points.asReversed().map { it.value }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(PersonaTheme.shapes.cardShape)
            .background(palette.surfaceStrong)
            .padding(Tokens.Space.m),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(
                text = metric.title,
                style = PersonaTheme.type.bodyStrong,
                color = palette.ink,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (!metric.unit.isNullOrBlank()) {
                JTag(text = metric.unit, tone = Tone.Neutral)
            }
        }

        Row(verticalAlignment = Alignment.Bottom) {
            Text(
                text = OkrFormat.value(latest?.value, metric.unit),
                style = PersonaTheme.type.title,
                color = palette.ink,
                modifier = Modifier.testTag("task-workspace-okr-metric-latest-${metric.id}"),
            )
            Spacer(Modifier.width(Tokens.Space.s))
            val time = OkrFormat.timestamp(latest?.at)
            if (time != null) {
                Text(
                    text = time,
                    style = PersonaTheme.type.caption,
                    color = palette.ink3,
                    modifier = Modifier.padding(bottom = Tokens.Space.xxs),
                )
            }
        }

        Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xl)) {
            OkrMetricFact(
                label = stringResource(R.string.task_workspace_okr_metric_baseline),
                value = OkrFormat.value(metric.baseline, metric.unit),
            )
            OkrMetricFact(
                label = stringResource(R.string.task_workspace_okr_metric_target),
                value = OkrFormat.value(metric.target, metric.unit),
            )
        }

        if (chartValues.size >= 2) {
            val chartDescription =
                stringResource(R.string.task_workspace_okr_chart_label, metric.title)
            JSparkline(
                spark = JSpark(values = chartValues, fill = true),
                modifier = Modifier
                    .fillMaxWidth()
                    .height(SparkSize.height)
                    .testTag("task-workspace-okr-spark-${metric.id}")
                    .semantics {
                        contentDescription = chartDescription
                    },
            )
        } else {
            Text(
                text = stringResource(R.string.task_workspace_okr_chart_no_points),
                style = PersonaTheme.type.caption,
                color = palette.ink3,
            )
        }

        latest?.note?.takeIf { it.isNotBlank() }?.let { note ->
            Text(note, style = PersonaTheme.type.caption, color = palette.ink2)
        }

        if (nextCursor != null) {
            JButton(
                text = if (loading) {
                    stringResource(R.string.task_workspace_okr_loading_more)
                } else {
                    stringResource(R.string.task_workspace_okr_metric_load_more)
                },
                onClick = onLoadMore,
                kind = JButtonKind.Quiet,
                size = JButtonSize.Small,
                enabled = !loading && !pagingLocked,
                loading = loading,
                modifier = Modifier.testTag("task-workspace-okr-points-load-more-${metric.id}"),
            )
        }
    }
}

@Composable
private fun OkrMetricFact(label: String, value: String) {
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
        Text(label, style = PersonaTheme.type.micro, color = PersonaTheme.palette.ink3)
        Text(value, style = PersonaTheme.type.number, color = PersonaTheme.palette.ink)
    }
}

@Composable
private fun OkrMetricTableView(table: OkrMetricTable) {
    val palette = PersonaTheme.palette
    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        table.title?.takeIf { it.isNotBlank() }?.let { title ->
            Text(
                text = title,
                style = PersonaTheme.type.label,
                color = palette.ink2,
            )
        }
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .horizontalScroll(rememberScrollState())
                .testTag("task-workspace-okr-table"),
        ) {
            Column {
                Row {
                    for (column in table.columns) {
                        OkrTableCell(column, header = true)
                    }
                }
                for (row in table.rows) {
                    Row {
                        for (index in table.columns.indices) {
                            OkrTableCell(row.getOrNull(index).orEmpty(), header = false)
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun OkrTableCell(text: String, header: Boolean) {
    val palette = PersonaTheme.palette
    Box(
        modifier = Modifier
            .width(Tokens.Size.box120)
            .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xs),
    ) {
        Text(
            text = text,
            style = if (header) PersonaTheme.type.labelSmall else PersonaTheme.type.caption,
            color = if (header) palette.ink2 else palette.ink,
            fontWeight = if (header) FontWeight.SemiBold else null,
        )
    }
}

/**
 * Cross-direction overview shown when no direction is selected. Empty or unavailable state
 * renders nothing (no empty placeholder card); each row selects that direction.
 */
@Composable
internal fun DirectionOkrOverviewCard(
    state: OkrOverviewState,
    onSelectDirection: (String) -> Unit,
    modifier: Modifier = Modifier,
) {
    if (state.items.isEmpty()) return
    val palette = PersonaTheme.palette
    JCard(
        modifier = modifier
            .fillMaxWidth()
            .testTag("task-workspace-okr-overview"),
    ) {
        Column(
            modifier = Modifier.fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                JIcon(
                    icon = PersonaIcons.goal,
                    contentDescription = null,
                    tint = palette.ink2,
                    modifier = Modifier.padding(end = Tokens.Space.xs),
                )
                Text(
                    text = stringResource(R.string.task_workspace_okr_overview_heading),
                    style = PersonaTheme.type.headline,
                    color = palette.ink,
                )
            }
            for ((index, item) in state.items.withIndex()) {
                if (index > 0) {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(Tokens.Size.line)
                            .background(palette.line),
                    )
                }
                OkrOverviewRow(
                    item = item,
                    onClick = { onSelectDirection(item.directionId) },
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun OkrOverviewRow(
    item: OkrOverviewItem,
    onClick: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val openDescription = stringResource(R.string.task_workspace_okr_overview_open, item.directionName)
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(min = Tokens.MinTouch.android)
            .clip(PersonaTheme.shapes.controlShape)
            .clickable(role = Role.Button, onClickLabel = openDescription, onClick = onClick)
            .testTag("task-workspace-okr-overview-dir-${item.directionId}")
            .padding(vertical = Tokens.Space.xs),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            JIcon(
                icon = PersonaIcons.goal,
                contentDescription = null,
                size = Tokens.Size.iconXS,
                tint = palette.ink3,
            )
            Spacer(Modifier.width(Tokens.Space.xs))
            Text(
                text = item.directionName,
                style = PersonaTheme.type.bodyStrong,
                color = palette.ink,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (item.legacyChanged) {
                JIcon(
                    icon = PersonaIcons.info,
                    contentDescription = stringResource(R.string.task_workspace_okr_overview_legacy_hint),
                    size = Tokens.Size.iconXS,
                    tint = palette.ink3,
                    modifier = Modifier.padding(start = Tokens.Space.xs),
                )
            }
            JIcon(
                icon = PersonaIcons.forward,
                contentDescription = openDescription,
                size = Tokens.Size.iconXS,
                tint = palette.ink3,
                modifier = Modifier.padding(start = Tokens.Space.xs),
            )
        }
        if (item.objective.isNotBlank()) {
            Text(
                text = item.objective,
                style = PersonaTheme.type.caption,
                color = palette.ink2,
                maxLines = 3,
                overflow = TextOverflow.Ellipsis,
            )
        }
        if (item.keyResults.isNotEmpty()) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
            ) {
                for (kr in item.keyResults) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        modifier = Modifier
                            .clip(PersonaTheme.shapes.chipShape)
                            .background(palette.surfaceStrong)
                            .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xxs),
                    ) {
                        if (kr.status != OkrKrStatus.Unknown) {
                            JTag(text = krStatusLabel(kr.status), tone = krStatusTone(kr.status))
                            Spacer(Modifier.width(Tokens.Space.xxs))
                        }
                        if (!kr.scale.isNullOrBlank()) {
                            Text(
                                text = kr.scale,
                                style = PersonaTheme.type.micro,
                                color = palette.ink3,
                                modifier = Modifier.padding(end = Tokens.Space.xxs),
                            )
                        }
                        Text(
                            text = kr.title,
                            style = PersonaTheme.type.micro,
                            color = palette.ink2,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
            }
        }
        if (item.legacyChanged) {
            Text(
                text = stringResource(R.string.task_workspace_okr_overview_legacy_hint),
                style = PersonaTheme.type.micro,
                color = palette.ink3,
            )
        }
    }
}

@Composable
private fun krStatusLabel(status: OkrKrStatus): String = when (status) {
    OkrKrStatus.Met -> stringResource(R.string.task_workspace_okr_kr_status_met)
    OkrKrStatus.Partial -> stringResource(R.string.task_workspace_okr_kr_status_partial)
    OkrKrStatus.NotMet -> stringResource(R.string.task_workspace_okr_kr_status_not_met)
    OkrKrStatus.Paused -> stringResource(R.string.task_workspace_okr_kr_status_paused)
    OkrKrStatus.Unknown -> ""
}

private fun krStatusTone(status: OkrKrStatus): Tone = when (status) {
    OkrKrStatus.Met -> Tone.Positive
    OkrKrStatus.Partial -> Tone.Caution
    OkrKrStatus.NotMet -> Tone.Danger
    OkrKrStatus.Paused -> Tone.Neutral
    OkrKrStatus.Unknown -> Tone.Neutral
}

/** Last path segment after `_`/`-`, then the last 8 characters, mirroring the Web placeholder. */
internal fun shortTaskId(taskId: String): String {
    val trimmed = taskId.trim()
    val segment = trimmed.substringAfterLast('_').substringAfterLast('-')
    val source = segment.ifBlank { trimmed }
    return if (source.length > 8) source.takeLast(8) else source
}
