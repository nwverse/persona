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
import persona.core.contracts.api.HealthDeviceWorkout
import persona.core.contracts.api.HealthReport
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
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
import persona.feature.assistant.R

/**
 * Checkup reports & workout reports sections (`#4052`, `docs/assistant/health.md`).
 * Keeps upload buttons single-line and full-width so 360dp and large fontScale remain legible without wrapping.
 */
@Composable
internal fun HealthReportsSection(
    state: HealthSpaceState,
    onUploadReport: () -> Unit,
    onOpenReport: (HealthReport) -> Unit,
    onRetryReports: () -> Unit,
    onSubmitWorkout: (HealthDeviceWorkout) -> Unit,
) {
    Column(
        modifier = Modifier.fillMaxWidth().testTag("health-reports-section"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.m),
    ) {
        CheckupReportsBlock(
            state = state,
            onUploadReport = onUploadReport,
            onOpenReport = onOpenReport,
            onRetryReports = onRetryReports,
        )
        WorkoutReportsBlock(
            state = state,
            onSubmitWorkout = onSubmitWorkout,
        )
    }
}

@Composable
private fun CheckupReportsBlock(
    state: HealthSpaceState,
    onUploadReport: () -> Unit,
    onOpenReport: (HealthReport) -> Unit,
    onRetryReports: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val reports = state.reports

    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        JSectionHeader(
            title = stringResource(R.string.assistant_health_reports_title),
            count = reports?.size?.takeIf { it > 0 },
        )
        JButton(
            text = stringResource(R.string.assistant_health_reports_upload),
            onClick = onUploadReport,
            kind = JButtonKind.Secondary,
            size = JButtonSize.Large,
            icon = PersonaIcons.attachment,
            enabled = !state.offline && !state.reportsOutdated && state.reportsSupported && !state.machineId.isNullOrBlank(),
            loading = state.uploadingReport,
            loadingText = stringResource(R.string.assistant_health_reports_uploading),
            modifier = Modifier.fillMaxWidth().testTag("health-upload-report-button"),
        )
        when {
            state.reportsOutdated -> {
                JNotice(
                    text = stringResource(R.string.assistant_health_reports_outdated),
                    status = Status.NeedsYou,
                    icon = PersonaIcons.info,
                )
            }
            !state.reportsSupported -> Unit
            state.reportsMachineMissing && state.machineId.isNullOrBlank() -> {
                JNotice(
                    text = stringResource(R.string.assistant_health_reports_unavailable),
                    status = Status.Offline,
                    icon = PersonaIcons.info,
                    modifier = Modifier.testTag("health-reports-unavailable"),
                )
            }
            state.reportsError != null && reports.isNullOrEmpty() -> {
                JNotice(
                    text = stringResource(R.string.assistant_health_reports_load_failed, state.reportsError),
                    status = Status.Error,
                    icon = PersonaIcons.error,
                    actionLabel = stringResource(R.string.assistant_health_today_retry),
                    onAction = onRetryReports,
                )
            }
            reports == null && state.reportsLoading -> {
                JLoading(Modifier.testTag("health-reports-loading"))
            }
            reports.isNullOrEmpty() -> {
                JCard(Modifier.fillMaxWidth()) {
                    Text(
                        text = stringResource(R.string.assistant_health_reports_empty),
                        style = PersonaTheme.type.callout,
                        color = palette.ink2,
                    )
                }
            }
            else -> {
                JCard(Modifier.fillMaxWidth()) {
                    Column(modifier = Modifier.fillMaxWidth()) {
                        reports.forEachIndexed { index, report ->
                            if (index > 0) JDivider()
                            CheckupReportRow(report = report, onClick = { onOpenReport(report) })
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun CheckupReportRow(
    report: HealthReport,
    onClick: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val statusText = if (!report.recordPath.isNullOrBlank()) {
        stringResource(R.string.assistant_health_reports_recorded)
    } else {
        stringResource(R.string.assistant_health_reports_unrecorded)
    }
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onClick)
            .padding(vertical = Tokens.Space.s)
            .testTag("health-report-${report.name}"),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        JIcon(
            icon = PersonaIcons.document,
            contentDescription = null,
            tint = palette.accent,
        )
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        ) {
            Text(
                text = report.title,
                style = PersonaTheme.type.headline,
                color = palette.ink,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = listOfNotNull(
                    statusText,
                    formatHealthBytes(report.size).takeIf { report.size > 0L },
                    formatShortDate(report.modifiedAt).takeIf(String::isNotBlank),
                ).joinToString(" · "),
                style = PersonaTheme.type.caption,
                color = palette.ink2,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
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
private fun WorkoutReportsBlock(
    state: HealthSpaceState,
    onSubmitWorkout: (HealthDeviceWorkout) -> Unit,
) {
    val palette = PersonaTheme.palette
    val workouts = state.deviceWorkouts

    Column(
        modifier = Modifier.fillMaxWidth().testTag("health-workouts-section"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        JSectionHeader(
            title = stringResource(R.string.assistant_health_workouts_title),
            count = workouts.size.takeIf { it > 0 },
        )
        if (workouts.isEmpty()) {
            JCard(Modifier.fillMaxWidth()) {
                Text(
                    text = stringResource(R.string.assistant_health_workouts_empty),
                    style = PersonaTheme.type.callout,
                    color = palette.ink2,
                )
            }
        } else {
            JCard(Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.fillMaxWidth()) {
                    workouts.forEachIndexed { index, workout ->
                        if (index > 0) JDivider()
                        WorkoutRow(
                            workout = workout,
                            offline = state.offline,
                            submitting = state.submittingWorkoutId == workout.id,
                            submitted = workout.id in state.submittedWorkoutIds,
                            onSubmit = { onSubmitWorkout(workout) },
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun WorkoutRow(
    workout: HealthDeviceWorkout,
    offline: Boolean,
    submitting: Boolean,
    submitted: Boolean,
    onSubmit: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val title = workout.title.takeIf(String::isNotBlank) ?: healthWorkoutActivityLabel(workout.activity)
    val summary = formatWorkoutSummaryLine(
        durationSeconds = workout.durationSeconds,
        distanceMeters = workout.distanceMeters,
        energyKcal = workout.energyKcal,
        heartRateAvg = workout.heartRateAvg,
    )
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(vertical = Tokens.Space.s)
            .testTag("health-workout-${workout.id}"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = title,
                style = PersonaTheme.type.headline,
                color = palette.ink,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            Text(
                text = formatLocalDate(workout.start),
                style = PersonaTheme.type.caption,
                color = palette.ink3,
                maxLines = 1,
            )
        }
        Text(
            text = summary,
            style = PersonaTheme.type.caption,
            color = palette.ink2,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
        JButton(
            text = if (submitted) {
                stringResource(R.string.assistant_health_workouts_sent)
            } else {
                stringResource(R.string.assistant_health_workouts_send)
            },
            onClick = onSubmit,
            kind = if (submitted) JButtonKind.Quiet else JButtonKind.Secondary,
            size = JButtonSize.Small,
            icon = if (submitted) PersonaIcons.success else PersonaIcons.send,
            enabled = !offline && !submitted && !submitting,
            loading = submitting,
            modifier = Modifier.testTag("health-workout-send-${workout.id}"),
        )
    }
}

/** Detail & permanent-delete confirmation dialog for an opened checkup report. */
@Composable
internal fun HealthReportDetailDialog(
    state: HealthSpaceState,
    onDelete: () -> Unit,
    onDismiss: () -> Unit,
) {
    val report = state.openReport ?: return
    // A failed delete keeps the confirmation open with its reason, so the person can retry or cancel.
    var confirmingDelete by remember(report.name) { mutableStateOf(state.reportDeleteError != null) }

    if (confirmingDelete) {
        JDialog(
            onDismiss = { confirmingDelete = false },
            title = report.title,
            text = stringResource(R.string.assistant_health_reports_delete_body),
            confirm = stringResource(R.string.assistant_health_reports_delete_confirm) to onDelete,
            dismiss = stringResource(R.string.assistant_health_items_cancel) to { confirmingDelete = false },
            destructive = true,
            confirmEnabled = !state.offline && !state.deletingReport,
            confirmLoading = state.deletingReport,
        ) {
            state.reportDeleteError?.let { reason ->
                JNotice(
                    text = stringResource(R.string.assistant_health_reports_delete_failed, reason),
                    status = Status.Error,
                    icon = PersonaIcons.error,
                    modifier = Modifier.testTag("health-report-delete-error"),
                )
            }
        }
        return
    }

    JDialog(
        onDismiss = onDismiss,
        title = report.title,
        confirm = stringResource(R.string.assistant_health_reports_close) to onDismiss,
        dismiss = if (!state.offline) {
            stringResource(R.string.assistant_health_reports_delete) to { confirmingDelete = true }
        } else null,
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState()),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            when {
                state.openReportError != null -> {
                    JNotice(
                        text = stringResource(R.string.assistant_health_reports_load_failed, state.openReportError),
                        status = Status.Error,
                        icon = PersonaIcons.error,
                    )
                }
                state.openReportLoading -> {
                    Text(
                        text = stringResource(R.string.assistant_health_reports_loading_record),
                        style = PersonaTheme.type.callout,
                        color = PersonaTheme.palette.ink2,
                    )
                }
                !state.openReportRecord.isNullOrBlank() -> {
                    Text(
                        text = state.openReportRecord,
                        style = PersonaTheme.type.body,
                        color = PersonaTheme.palette.ink,
                    )
                }
                else -> {
                    Text(
                        text = stringResource(R.string.assistant_health_reports_no_record),
                        style = PersonaTheme.type.callout,
                        color = PersonaTheme.palette.ink2,
                    )
                }
            }
        }
    }
}
