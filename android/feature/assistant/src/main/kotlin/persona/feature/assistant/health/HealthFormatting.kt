package persona.feature.assistant.health

import androidx.compose.runtime.Composable
import androidx.compose.ui.res.stringResource
import persona.core.contracts.api.HealthIntakeKind
import persona.core.contracts.api.HealthItemKind
import persona.core.contracts.api.HealthTrendMetricKind
import persona.core.contracts.api.HealthWorkoutActivity
import persona.feature.assistant.R
import java.text.NumberFormat
import java.time.Instant
import java.time.OffsetDateTime
import java.time.ZoneId
import java.util.Locale
import kotlin.math.roundToInt

internal fun formatHealthNumber(value: Double, locale: Locale = Locale.getDefault()): String {
    val fmt = NumberFormat.getNumberInstance(locale).apply {
        maximumFractionDigits = 1
        minimumFractionDigits = 0
    }
    return fmt.format(value)
}

internal fun formatHealthBytes(bytes: Long): String = when {
    bytes >= 1024L * 1024L -> String.format(Locale.getDefault(), "%.1f MB", bytes / (1024.0 * 1024.0))
    bytes >= 1024L -> String.format(Locale.getDefault(), "%d KB", (bytes / 1024L).coerceAtLeast(1L))
    else -> String.format(Locale.getDefault(), "%d B", bytes.coerceAtLeast(0L))
}

internal fun formatShortDate(iso: String): String =
    iso.takeIf { it.length >= 10 }?.substring(0, 10) ?: iso

/** The calendar day of an instant (`2026-03-02T23:30:00Z`) in the device's time zone, so Health days split where the person's do. */
internal fun formatLocalDate(instant: String, zone: ZoneId = ZoneId.systemDefault()): String =
    runCatching { Instant.parse(instant).atZone(zone).toLocalDate().toString() }
        .recoverCatching { OffsetDateTime.parse(instant).atZoneSameInstant(zone).toLocalDate().toString() }
        .getOrElse { formatShortDate(instant) }

internal fun formatShortDayLabel(date: String): String =
    if (date.length >= 10) date.substring(5, 10) else date

@Composable
internal fun healthItemLabel(kind: HealthItemKind): String = when (kind) {
    HealthItemKind.WATER -> stringResource(R.string.assistant_health_today_water)
    HealthItemKind.PROTEIN -> stringResource(R.string.assistant_health_today_protein)
    HealthItemKind.STRENGTH -> stringResource(R.string.assistant_health_today_strength)
    HealthItemKind.TRENDS -> stringResource(R.string.assistant_health_today_trends)
    HealthItemKind.ACTIVITY -> stringResource(R.string.assistant_health_today_activity)
    HealthItemKind.UNKNOWN -> stringResource(R.string.assistant_health)
}

@Composable
internal fun healthIntakeUnit(kind: HealthIntakeKind): String = when (kind) {
    HealthIntakeKind.WATER -> stringResource(R.string.assistant_health_today_unit_water)
    HealthIntakeKind.PROTEIN -> stringResource(R.string.assistant_health_today_unit_protein)
    HealthIntakeKind.UNKNOWN -> ""
}

@Composable
internal fun healthWorkoutActivityLabel(activity: HealthWorkoutActivity): String = when (activity) {
    HealthWorkoutActivity.RUNNING -> stringResource(R.string.assistant_health_workout_running)
    HealthWorkoutActivity.WALKING -> stringResource(R.string.assistant_health_workout_walking)
    HealthWorkoutActivity.CYCLING -> stringResource(R.string.assistant_health_workout_cycling)
    HealthWorkoutActivity.SWIMMING -> stringResource(R.string.assistant_health_workout_swimming)
    HealthWorkoutActivity.HIKING -> stringResource(R.string.assistant_health_workout_hiking)
    HealthWorkoutActivity.YOGA -> stringResource(R.string.assistant_health_workout_yoga)
    HealthWorkoutActivity.STRENGTH_TRAINING -> stringResource(R.string.assistant_health_workout_strength)
    HealthWorkoutActivity.INTERVAL_TRAINING -> stringResource(R.string.assistant_health_workout_interval)
    HealthWorkoutActivity.UNKNOWN -> stringResource(R.string.assistant_health_workout_other)
}

@Composable
internal fun healthTrendMetricLabel(kind: HealthTrendMetricKind): String = when (kind) {
    HealthTrendMetricKind.STEPS -> stringResource(R.string.assistant_health_trends_steps)
    HealthTrendMetricKind.HEART_RATE -> stringResource(R.string.assistant_health_trends_heart_rate)
    HealthTrendMetricKind.SLEEP -> stringResource(R.string.assistant_health_trends_sleep)
    HealthTrendMetricKind.WEIGHT -> stringResource(R.string.assistant_health_trends_weight)
    HealthTrendMetricKind.WORKOUT -> stringResource(R.string.assistant_health_workouts_title)
    HealthTrendMetricKind.UNKNOWN -> stringResource(R.string.assistant_health_trends_title)
}

@Composable
internal fun healthTrendMetricUnit(kind: HealthTrendMetricKind): String = when (kind) {
    HealthTrendMetricKind.STEPS -> stringResource(R.string.assistant_health_trends_unit_steps)
    HealthTrendMetricKind.HEART_RATE -> stringResource(R.string.assistant_health_trends_unit_bpm)
    HealthTrendMetricKind.SLEEP -> stringResource(R.string.assistant_health_trends_unit_hours)
    HealthTrendMetricKind.WEIGHT -> stringResource(R.string.assistant_health_trends_unit_kg)
    HealthTrendMetricKind.WORKOUT, HealthTrendMetricKind.UNKNOWN -> ""
}

@Composable
internal fun formatWorkoutSummaryLine(
    durationSeconds: Double,
    distanceMeters: Double?,
    energyKcal: Double?,
    heartRateAvg: Double?,
): String {
    val parts = mutableListOf<String>()
    val minutes = (durationSeconds / 60.0).roundToInt().coerceAtLeast(1)
    parts += stringResource(R.string.assistant_health_workout_duration_min, minutes)
    distanceMeters?.takeIf { it >= 100.0 }?.let { meters ->
        parts += stringResource(R.string.assistant_health_workout_distance_km, formatHealthNumber(meters / 1000.0))
    }
    energyKcal?.takeIf { it >= 1.0 }?.let { kcal ->
        parts += stringResource(R.string.assistant_health_workout_energy_kcal, kcal.roundToInt())
    }
    heartRateAvg?.takeIf { it >= 1.0 }?.let { bpm ->
        parts += stringResource(R.string.assistant_health_workout_hr_avg, bpm.roundToInt())
    }
    return parts.joinToString(" · ")
}

@Composable
internal fun formatHealthFeedbackText(feedback: HealthFeedback): String = when (feedback.kind) {
    HealthFeedbackKind.WATER_LOGGED ->
        stringResource(R.string.assistant_health_today_logged_water, formatHealthNumber(feedback.amount ?: 0.0))
    HealthFeedbackKind.PROTEIN_LOGGED ->
        stringResource(R.string.assistant_health_today_logged_protein, formatHealthNumber(feedback.amount ?: 0.0))
    HealthFeedbackKind.INTAKE_UNDONE ->
        stringResource(R.string.assistant_health_today_undone)
    HealthFeedbackKind.INTAKE_LOG_FAILED ->
        stringResource(R.string.assistant_health_today_log_failed, feedback.detail.orEmpty())
    HealthFeedbackKind.INTAKE_NOTE_TOO_LONG ->
        stringResource(R.string.assistant_health_today_note_too_long)
    HealthFeedbackKind.INTAKE_UNDO_FAILED ->
        stringResource(R.string.assistant_health_today_undo_failed, feedback.detail.orEmpty())
    HealthFeedbackKind.REPORT_DELETED ->
        stringResource(R.string.assistant_health_reports_deleted, feedback.detail.orEmpty())
    HealthFeedbackKind.REPORT_UPLOAD_FAILED ->
        stringResource(R.string.assistant_health_reports_upload_failed, feedback.detail.orEmpty())
    HealthFeedbackKind.REPORT_TARGET_MOVED ->
        stringResource(R.string.assistant_health_reports_target_moved)
    HealthFeedbackKind.REPORT_READ_FAILED ->
        stringResource(R.string.assistant_health_reports_read_failed)
    HealthFeedbackKind.REPORT_TOO_LARGE ->
        stringResource(R.string.assistant_health_reports_file_too_large)
    HealthFeedbackKind.WORKOUT_SUBMITTED ->
        stringResource(R.string.assistant_health_workouts_submitted)
    HealthFeedbackKind.WORKOUT_SUBMIT_FAILED ->
        stringResource(R.string.assistant_health_workouts_submit_failed, feedback.detail.orEmpty())
    HealthFeedbackKind.WORKOUT_TOO_SHORT ->
        stringResource(R.string.assistant_health_workouts_too_short)
    HealthFeedbackKind.MEMORY_DELETED ->
        stringResource(R.string.assistant_health_memory_deleted, feedback.detail.orEmpty())
    HealthFeedbackKind.MEMORY_DELETE_FAILED ->
        stringResource(R.string.assistant_health_memory_delete_failed, feedback.detail.orEmpty())
}
