package persona.core.contracts.api

import kotlinx.serialization.Serializable
import persona.core.contracts.Session

/** Hello feature flag announcing built-in water/protein intake routes (`/api/v1/assistant/health/intake`). */
const val HEALTH_INTAKE_FEATURE = "health_intake"

/** Hello feature flag announcing customizable Health items (`/api/v1/assistant/health/items`). */
const val HEALTH_ITEMS_FEATURE = "health_items"

/** Hello feature flag announcing strength training support in the Health module. */
const val HEALTH_STRENGTH_FEATURE = "health_strength"

/**
 * Closed set of known Health tracked item kinds (`docs/assistant/health.md` "Health items"),
 * with [UNKNOWN] fallback for future server catalog entries.
 */
@Serializable
enum class HealthItemKind(val wireName: String) {
    WATER("water"),
    PROTEIN("protein"),
    STRENGTH("strength"),
    ACTIVITY("activity"),
    TRENDS("trends"),
    UNKNOWN("unknown");

    companion object {
        fun fromWire(raw: String?): HealthItemKind = when (raw?.trim()?.lowercase()) {
            "water" -> WATER
            "protein" -> PROTEIN
            "strength" -> STRENGTH
            "activity" -> ACTIVITY
            "trends" -> TRENDS
            else -> UNKNOWN
        }
    }
}

/**
 * Typed Health item identifier that classifies known server IDs into [HealthItemKind]
 * while preserving the exact [rawId] of unknown future IDs for lossless round-trip saves.
 */
@Serializable
data class HealthItemId(
    val kind: HealthItemKind,
    val rawId: String,
) {
    val wireValue: String get() = if (kind == HealthItemKind.UNKNOWN) rawId else kind.wireName

    companion object {
        val Water = HealthItemId(HealthItemKind.WATER, HealthItemKind.WATER.wireName)
        val Protein = HealthItemId(HealthItemKind.PROTEIN, HealthItemKind.PROTEIN.wireName)
        val Strength = HealthItemId(HealthItemKind.STRENGTH, HealthItemKind.STRENGTH.wireName)
        val Activity = HealthItemId(HealthItemKind.ACTIVITY, HealthItemKind.ACTIVITY.wireName)
        val Trends = HealthItemId(HealthItemKind.TRENDS, HealthItemKind.TRENDS.wireName)

        fun parse(raw: String): HealthItemId {
            val trimmed = raw.trim()
            val kind = HealthItemKind.fromWire(trimmed)
            return if (kind == HealthItemKind.UNKNOWN) HealthItemId(HealthItemKind.UNKNOWN, trimmed)
            else HealthItemId(kind, kind.wireName)
        }
    }
}

/** Closed set of Health item data sources reported in the server catalog, with [UNKNOWN] fallback. */
@Serializable
enum class HealthItemSource(val wireName: String) {
    PERSONA("persona"),
    APPLE_HEALTH("apple_health"),
    UNKNOWN("unknown");

    companion object {
        fun fromWire(raw: String?): HealthItemSource = when (raw?.trim()?.lowercase()) {
            "persona" -> PERSONA
            "apple_health" -> APPLE_HEALTH
            else -> UNKNOWN
        }
    }
}

/** Closed set of intake kinds supported by `/api/v1/assistant/health/intake`, with [UNKNOWN] fallback. */
@Serializable
enum class HealthIntakeKind(val wireName: String) {
    WATER("water"),
    PROTEIN("protein"),
    UNKNOWN("unknown");

    companion object {
        fun fromWire(raw: String?): HealthIntakeKind = when (raw?.trim()?.lowercase()) {
            "water" -> WATER
            "protein" -> PROTEIN
            else -> UNKNOWN
        }
    }
}

/** Closed set of report types in the Health space, with [UNKNOWN] fallback. */
@Serializable
enum class HealthReportKind(val wireName: String) {
    CHECKUP("checkup"),
    WORKOUT("workout"),
    UNKNOWN("unknown");

    companion object {
        fun fromWire(raw: String?): HealthReportKind = when (raw?.trim()?.lowercase()) {
            "checkup" -> CHECKUP
            "workout" -> WORKOUT
            else -> UNKNOWN
        }
    }
}

/** Closed set of report processing states, with [UNKNOWN] fallback. */
@Serializable
enum class HealthReportStatus(val wireName: String) {
    RECORDED("recorded"),
    UNRECORDED("unrecorded"),
    SUBMITTED("submitted"),
    FAILED("failed"),
    UNKNOWN("unknown");

    companion object {
        fun fromWire(raw: String?): HealthReportStatus = when (raw?.trim()?.lowercase()) {
            "recorded" -> RECORDED
            "unrecorded" -> UNRECORDED
            "submitted" -> SUBMITTED
            "failed" -> FAILED
            else -> UNKNOWN
        }
    }
}

/** Closed set of on-device Health Connect trend metric kinds, with [UNKNOWN] fallback. */
@Serializable
enum class HealthTrendMetricKind(val wireName: String) {
    STEPS("steps"),
    HEART_RATE("heart_rate"),
    SLEEP("sleep"),
    WEIGHT("weight"),
    WORKOUT("workout"),
    UNKNOWN("unknown");

    companion object {
        fun fromWire(raw: String?): HealthTrendMetricKind = when (raw?.trim()?.lowercase()) {
            "steps" -> STEPS
            "heart_rate" -> HEART_RATE
            "sleep" -> SLEEP
            "weight" -> WEIGHT
            "workout" -> WORKOUT
            else -> UNKNOWN
        }
    }
}

/** Closed set of on-device Health Connect availability and consent states, with [UNKNOWN] fallback. */
@Serializable
enum class HealthTrendsAccessState(val wireName: String) {
    AVAILABLE("available"),
    PERMISSION_REQUIRED("permission_required"),
    PARTIAL_PERMISSION("partial_permission"),
    HEALTH_CONNECT_UNAVAILABLE("health_connect_unavailable"),
    UPDATE_REQUIRED("update_required"),
    UNKNOWN("unknown");

    companion object {
        fun fromWire(raw: String?): HealthTrendsAccessState = when (raw?.trim()?.lowercase()) {
            "available" -> AVAILABLE
            "permission_required" -> PERMISSION_REQUIRED
            "partial_permission" -> PARTIAL_PERMISSION
            "health_connect_unavailable" -> HEALTH_CONNECT_UNAVAILABLE
            "update_required" -> UPDATE_REQUIRED
            else -> UNKNOWN
        }
    }
}

/** Closed set of strength training readiness states, with [UNKNOWN] fallback. */
@Serializable
enum class HealthStrengthStatus(val wireName: String) {
    AVAILABLE("available"),
    UNAVAILABLE("unavailable"),
    EMPTY("empty"),
    UNKNOWN("unknown");

    companion object {
        fun fromWire(raw: String?): HealthStrengthStatus = when (raw?.trim()?.lowercase()) {
            "available" -> AVAILABLE
            "unavailable" -> UNAVAILABLE
            "empty" -> EMPTY
            else -> UNKNOWN
        }
    }
}

/**
 * Closed set of workout activities recognized by `POST /api/v1/assistant/health/workouts`, with [UNKNOWN] fallback.
 * Wire names match `server/internal/assistantwire/health_strength.go` (`WorkoutActivityStrength = "Strength training"`)
 * and `android/platform/phonetools/Workouts.kt` / iOS `WorkoutReader.activityName`.
 */
@Serializable
enum class HealthWorkoutActivity(val wireName: String) {
    RUNNING("Running"),
    WALKING("Walking"),
    CYCLING("Cycling"),
    SWIMMING("Swimming"),
    HIKING("Hiking"),
    YOGA("Yoga"),
    STRENGTH_TRAINING("Strength training"),
    INTERVAL_TRAINING("Interval training"),
    UNKNOWN("Workout");

    companion object {
        fun fromWire(raw: String?): HealthWorkoutActivity = when (raw?.trim()?.lowercase()?.replace(' ', '_')) {
            "running" -> RUNNING
            "walking" -> WALKING
            "cycling" -> CYCLING
            "swimming" -> SWIMMING
            "hiking" -> HIKING
            "yoga" -> YOGA
            "strength_training", "strength" -> STRENGTH_TRAINING
            "interval_training" -> INTERVAL_TRAINING
            else -> UNKNOWN
        }
    }
}

/** One entry of `GET /api/v1/assistant/health/items` `catalog`. */
data class HealthCatalogItem(
    val id: HealthItemId,
    val source: HealthItemSource,
)

/** Ordered Health tracking preferences with optimistic concurrency [revision]. */
data class HealthItemsState(
    val catalog: List<HealthCatalogItem>,
    val items: List<HealthItemId>,
    val revision: Long,
    val saved: Boolean,
)

/** One water or protein record (`HealthIntakeRow` in `docs/protocol/protocol.md`). */
data class HealthIntakeEntry(
    val id: String,
    val kind: HealthIntakeKind,
    val amount: Double,
    val at: String,
    val note: String = "",
    val seq: Long = 0L,
    val createdAt: String = "",
    val deletedAt: String? = null,
)

/** Today's total, goal and active entries for one intake kind. */
data class HealthIntakeKindSummary(
    val today: Double,
    val goal: Int,
    val entries: List<HealthIntakeEntry> = emptyList(),
)

/** Per-day totals returned by `GET /api/v1/assistant/health/intake`. */
data class HealthIntakeDay(
    val date: String,
    val water: Double,
    val protein: Double,
)

/** Today's totals returned after logging or undoing an intake entry. */
data class HealthIntakeTotals(
    val water: Double,
    val protein: Double,
)

/** Full response of `GET /api/v1/assistant/health/intake`. */
data class HealthIntakeSnapshot(
    val items: List<HealthItemId> = emptyList(),
    val water: HealthIntakeKindSummary = HealthIntakeKindSummary(0.0, 2000),
    val protein: HealthIntakeKindSummary = HealthIntakeKindSummary(0.0, 60),
    val days: List<HealthIntakeDay> = emptyList(),
    val zone: String = "UTC",
    val waterExtensionPending: Boolean = false,
)

/** Idempotent write draft (`POST /api/v1/assistant/health/intake`). Omitted [amount] uses water cup size. */
data class HealthIntakeDraft(
    val id: String,
    val kind: HealthIntakeKind,
    val amount: Double? = null,
    val at: String? = null,
    val note: String = "",
)

/** Response of `POST` or `DELETE /api/v1/assistant/health/intake`. */
data class HealthIntakeMutation(
    val entry: HealthIntakeEntry? = null,
    val today: HealthIntakeTotals,
    val zone: String = "UTC",
)

/** One checkup report in `reports/` (`GET /api/v1/machines/{mid}/health/reports`). */
data class HealthReport(
    val name: String,
    val title: String,
    val path: String? = null,
    val recordPath: String? = null,
    val size: Long = 0L,
    val modifiedAt: String = "",
    val kind: HealthReportKind = HealthReportKind.CHECKUP,
    val status: HealthReportStatus = if (recordPath.isNullOrBlank()) HealthReportStatus.UNRECORDED else HealthReportStatus.RECORDED,
)

/** Response of `POST /api/v1/machines/{mid}/files?dest=health` (`proto.UploadedFile`). */
data class HealthUploadedFile(
    val path: String,
    val name: String,
    val size: Long,
)

/** Minute-average heart rate sample for `POST /api/v1/assistant/health/workouts`. */
data class HealthWorkoutHeartRatePoint(
    val minute: Int,
    val bpm: Double,
)

/** Whole-kilometre split for `POST /api/v1/assistant/health/workouts`. */
data class HealthWorkoutSplit(
    val km: Int,
    val seconds: Double,
)

/** Aggregate workout report payload for `POST /api/v1/assistant/health/workouts`. */
data class HealthWorkoutUpload(
    val id: String,
    val title: String,
    val activity: HealthWorkoutActivity,
    val rawActivity: String? = null,
    val source: String,
    val start: String,
    val end: String,
    val enabledAt: String,
    val durationSeconds: Double,
    val distanceMeters: Double? = null,
    val energyKcal: Double? = null,
    val elevationGainMeters: Double? = null,
    val heartRateAvg: Double? = null,
    val heartRateMax: Double? = null,
    val heartRate: List<HealthWorkoutHeartRatePoint> = emptyList(),
    val splits: List<HealthWorkoutSplit> = emptyList(),
)

/** Parsed Health-space memory entry (`GET /api/v1/assistant/memory?space=health`). */
data class HealthMemoryEntry(
    val name: String,
    val title: String,
    val detail: String = "",
    val body: String = "",
    val updatedAt: String = "",
)

/** Health-space conversations and their target machine ID (`GET /api/v1/assistant?space=health`). */
data class HealthSpaceConversations(
    val machineId: String?,
    val conversations: List<Session>,
)

/** One daily data point for an on-device Health Connect trend series. */
data class HealthTrendPoint(
    val date: String,
    val value: Double,
    val secondaryValue: Double? = null,
)

/** Aggregated on-device trend series for a single Health Connect metric. */
data class HealthTrendSeries(
    val kind: HealthTrendMetricKind,
    val points: List<HealthTrendPoint>,
    val latestValue: Double? = null,
    val averageValue: Double? = null,
)

/** One on-device workout read from Health Connect, ready for display and optional report upload. */
data class HealthDeviceWorkout(
    val id: String,
    val title: String,
    val activity: HealthWorkoutActivity,
    val source: String,
    val start: String,
    val end: String,
    val durationSeconds: Double,
    val distanceMeters: Double? = null,
    val energyKcal: Double? = null,
    val elevationGainMeters: Double? = null,
    val heartRateAvg: Double? = null,
    val heartRateMax: Double? = null,
)

/** On-device Health Connect trends and workouts snapshot. */
data class HealthTrendsSnapshot(
    val access: HealthTrendsAccessState,
    val days: Int = 7,
    val series: List<HealthTrendSeries> = emptyList(),
    val workouts: List<HealthDeviceWorkout> = emptyList(),
    val missingMetrics: List<HealthTrendMetricKind> = emptyList(),
)

/**
 * Device-local Health Connect trends reader implemented in `:platform:phonetools`,
 * injected into `:feature:assistant` so feature UI never imports Health Connect directly.
 */
interface HealthTrendsSource {
    val permissions: Set<String>
    suspend fun read(days: Int = 7): HealthTrendsSnapshot
    suspend fun buildWorkoutUpload(workout: HealthDeviceWorkout): HealthWorkoutUpload? = null
}

/** Top-level exception thrown when `PUT /api/v1/assistant/health/items` loses a 409 revision race. */
class HealthItemsStaleException(
    val current: HealthItemsState,
) : Exception("Health items changed on another device")

/** Top-level exception thrown when an older hub lacks a Health route (404/405/501). */
class HealthRouteUnsupportedException(
    message: String = "Health route is not available on this hub",
) : Exception(message)

/** Top-level exception thrown when a node predates Health report routes (409 `node_outdated`). */
class HealthNodeOutdatedException(
    message: String = "Update the computer's Persona Link to manage checkup reports",
) : Exception(message)

/**
 * Hub HTTP contract for the Android Health space (`#4052`).
 * The Health space always belongs to the hub's default manager (`docs/assistant/health.md`):
 * requests never carry a secondary `X-Persona-Manager` header and always respect pairing-change cancellation.
 */
interface HealthApi {
    /** `GET /api/v1/assistant?space=health` returning both the machine ID and Health conversations. */
    suspend fun spaceConversations(): HealthSpaceConversations

    /** `GET /api/v1/assistant/health/items?space=health`. */
    suspend fun items(): HealthItemsState

    /** `PUT /api/v1/assistant/health/items?space=health`; throws [HealthItemsStaleException] on 409. */
    suspend fun saveItems(items: List<HealthItemId>, revision: Long): HealthItemsState

    /** `GET /api/v1/assistant/health/intake?days=<days>&space=health`. */
    suspend fun intake(days: Int = 7): HealthIntakeSnapshot

    /** `POST /api/v1/assistant/health/intake?space=health`. */
    suspend fun logIntake(draft: HealthIntakeDraft): HealthIntakeMutation

    /** `DELETE /api/v1/assistant/health/intake/{id}?space=health`. */
    suspend fun undoIntake(id: String): HealthIntakeMutation

    /** `GET /api/v1/machines/{mid}/health/reports`. */
    suspend fun reports(machineId: String): List<HealthReport>

    /** `GET /api/v1/machines/{mid}/file?path=<recordPath>`. */
    suspend fun reportRecord(machineId: String, recordPath: String): String

    /** `DELETE /api/v1/machines/{mid}/health/reports/{name}`. */
    suspend fun deleteReport(machineId: String, name: String)

    /** `POST /api/v1/machines/{mid}/files?name=<fileName>&dest=health`. */
    suspend fun uploadReport(
        machineId: String,
        fileName: String,
        bytes: ByteArray,
        contentType: String = "application/octet-stream",
    ): HealthUploadedFile

    /** `POST /api/v1/assistant/health/workouts`. */
    suspend fun submitWorkoutReport(report: HealthWorkoutUpload): Boolean

    /** `GET /api/v1/assistant/memory?space=health`. */
    suspend fun memory(): List<HealthMemoryEntry>

    /** `DELETE /api/v1/assistant/memory/{name}?space=health`. */
    suspend fun deleteMemory(name: String)
}
