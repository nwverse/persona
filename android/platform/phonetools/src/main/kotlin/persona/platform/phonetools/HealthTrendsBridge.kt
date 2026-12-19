package persona.platform.phonetools

import android.content.Context
import android.content.Intent
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.compose.runtime.Composable
import androidx.health.connect.client.HealthConnectClient
import androidx.health.connect.client.PermissionController
import androidx.health.connect.client.permission.HealthPermission
import androidx.health.connect.client.records.ActiveCaloriesBurnedRecord
import androidx.health.connect.client.records.DistanceRecord
import androidx.health.connect.client.records.ElevationGainedRecord
import androidx.health.connect.client.records.ExerciseSessionRecord
import androidx.health.connect.client.records.HeartRateRecord
import androidx.health.connect.client.records.RestingHeartRateRecord
import androidx.health.connect.client.records.SleepSessionRecord
import androidx.health.connect.client.records.StepsRecord
import androidx.health.connect.client.records.WeightRecord
import androidx.health.connect.client.request.AggregateRequest
import androidx.health.connect.client.request.ReadRecordsRequest
import androidx.health.connect.client.time.TimeRangeFilter
import kotlinx.coroutines.CancellationException
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.doubleOrNull
import persona.core.contracts.api.HealthDeviceWorkout
import persona.core.contracts.api.HealthTrendMetricKind
import persona.core.contracts.api.HealthTrendPoint
import persona.core.contracts.api.HealthTrendSeries
import persona.core.contracts.api.HealthTrendsAccessState
import persona.core.contracts.api.HealthTrendsSnapshot
import persona.core.contracts.api.HealthTrendsSource
import persona.core.contracts.api.HealthWorkoutActivity
import persona.core.contracts.api.HealthWorkoutUpload
import java.time.Duration
import java.time.Instant
import java.time.ZoneId

/**
 * On-device Health Connect trends and workouts bridge reusing [Health] and [Workouts] permission sets
 * and aggregation logic (`#4052`, `docs/assistant/health.md`).
 */
class AndroidHealthTrendsSource(
    private val context: Context,
) : HealthTrendsSource {

    override val permissions: Set<String> = HealthTrendsMapper.trendPermissions

    override suspend fun read(days: Int): HealthTrendsSnapshot {
        val boundedDays = days.coerceIn(1, 90)
        val sdkStatus = Health.status(context)
        if (sdkStatus != HealthConnectClient.SDK_AVAILABLE) {
            val access = HealthTrendsMapper.accessForSdkStatus(sdkStatus)
            return HealthTrendsSnapshot(access = access, days = boundedDays)
        }
        val granted = try {
            HealthConnectClient.getOrCreate(context).permissionController.getGrantedPermissions()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            emptySet()
        }
        val access = HealthTrendsMapper.accessForPermissions(granted)
        if (access == HealthTrendsAccessState.PERMISSION_REQUIRED) {
            return HealthTrendsSnapshot(
                access = access,
                days = boundedDays,
                missingMetrics = HealthTrendsMapper.missingMetrics(granted),
            )
        }
        val client = HealthConnectClient.getOrCreate(context)
        val zone = ZoneId.systemDefault()
        val now = Instant.now()
        val (start, end) = Health.window(boundedDays, now, zone)
        val series = mutableListOf<HealthTrendSeries>()

        if (HealthTrendsMapper.stepsPermission in granted) {
            readQuantitySeries(client, "steps", HealthTrendMetricKind.STEPS, start, end, zone)?.let(series::add)
        }
        if (HealthTrendsMapper.heartRatePermission in granted) {
            readQuantitySeries(client, "heart_rate", HealthTrendMetricKind.HEART_RATE, start, end, zone)?.let(series::add)
        } else if (HealthTrendsMapper.restingHeartRatePermission in granted) {
            readQuantitySeries(client, "resting_heart_rate", HealthTrendMetricKind.HEART_RATE, start, end, zone)?.let(series::add)
        }
        if (HealthTrendsMapper.sleepPermission in granted) {
            readSleepSeries(client, start, end, zone)?.let(series::add)
        }
        if (HealthTrendsMapper.weightPermission in granted) {
            readQuantitySeries(client, "weight", HealthTrendMetricKind.WEIGHT, start, end, zone)?.let(series::add)
        }
        val workouts = if (HealthTrendsMapper.exercisePermission in granted) {
            readRecentWorkouts(client, granted, now, boundedDays)
        } else {
            emptyList()
        }
        return HealthTrendsSnapshot(
            access = access,
            days = boundedDays,
            series = series,
            workouts = workouts,
            missingMetrics = HealthTrendsMapper.missingMetrics(granted),
        )
    }

    override suspend fun buildWorkoutUpload(workout: HealthDeviceWorkout): HealthWorkoutUpload? =
        HealthTrendsMapper.buildWorkoutUpload(workout)

    private suspend fun readQuantitySeries(
        client: HealthConnectClient,
        metric: String,
        kind: HealthTrendMetricKind,
        start: Instant,
        end: Instant,
        zone: ZoneId,
    ): HealthTrendSeries? = try {
        val raw = Health.quantity(client, metric, start, end, zone)
        HealthTrendsMapper.seriesFromQuantityMap(kind, raw)
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (_: Exception) {
        null
    }

    private suspend fun readSleepSeries(
        client: HealthConnectClient,
        start: Instant,
        end: Instant,
        zone: ZoneId,
    ): HealthTrendSeries? = try {
        val sessions = client.readRecords(
            ReadRecordsRequest(
                SleepSessionRecord::class,
                TimeRangeFilter.between(start.minus(Duration.ofDays(1)), end),
            ),
        ).records
        val spans = sessions.flatMap { s ->
            if (s.stages.isEmpty()) listOf(s.startTime to s.endTime)
            else s.stages.filter { it.stage in Health.asleepStages }.map { it.startTime to it.endTime }
        }
        HealthTrendsMapper.seriesFromDoubles(HealthTrendMetricKind.SLEEP, Health.sleepByDay(spans, start, end, zone))
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (_: Exception) {
        null
    }

    private suspend fun readRecentWorkouts(
        client: HealthConnectClient,
        granted: Set<String>,
        now: Instant,
        days: Int,
    ): List<HealthDeviceWorkout> = try {
        val since = now.atZone(ZoneId.systemDefault()).minusDays(days.toLong()).toInstant()
        val sessions = client.readRecords(
            ReadRecordsRequest(
                ExerciseSessionRecord::class,
                TimeRangeFilter.between(since, now),
                ascendingOrder = false,
                pageSize = 20,
            ),
        ).records
        sessions.map { session ->
            val metrics = buildSet {
                if (HealthTrendsMapper.distancePermission in granted) add(DistanceRecord.DISTANCE_TOTAL)
                if (HealthTrendsMapper.caloriesPermission in granted) add(ActiveCaloriesBurnedRecord.ACTIVE_CALORIES_TOTAL)
                if (HealthTrendsMapper.elevationPermission in granted) add(ElevationGainedRecord.ELEVATION_GAINED_TOTAL)
                if (HealthTrendsMapper.heartRatePermission in granted) {
                    add(HeartRateRecord.BPM_AVG)
                    add(HeartRateRecord.BPM_MAX)
                }
            }
            val totals = if (metrics.isEmpty()) null else try {
                client.aggregate(
                    AggregateRequest(
                        metrics,
                        TimeRangeFilter.between(session.startTime, session.endTime),
                        setOf(session.metadata.dataOrigin),
                    ),
                )
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                null
            }
            val activity = HealthTrendsMapper.activityForExerciseType(session.exerciseType)
            val sourceName = try {
                val pm = context.packageManager
                pm.getApplicationLabel(pm.getApplicationInfo(session.metadata.dataOrigin.packageName, 0)).toString()
            } catch (_: Exception) {
                session.metadata.dataOrigin.packageName
            }
            val duration = Duration.between(session.startTime, session.endTime).seconds.toDouble().coerceAtLeast(0.0)
            val hrPair = WorkoutMath.heartRatePair(
                totals?.get(HeartRateRecord.BPM_AVG)?.toDouble(),
                totals?.get(HeartRateRecord.BPM_MAX)?.toDouble(),
            )
            HealthDeviceWorkout(
                id = session.metadata.id,
                title = session.title?.trim().orEmpty(),
                activity = activity,
                source = sourceName,
                start = session.startTime.toString(),
                end = session.endTime.toString(),
                durationSeconds = duration,
                distanceMeters = totals?.get(DistanceRecord.DISTANCE_TOTAL)?.inMeters?.let { Math.round(it).toDouble() },
                energyKcal = totals?.get(ActiveCaloriesBurnedRecord.ACTIVE_CALORIES_TOTAL)?.inKilocalories?.let { Math.round(it).toDouble() },
                elevationGainMeters = WorkoutMath.elevation(totals?.get(ElevationGainedRecord.ELEVATION_GAINED_TOTAL)?.inMeters),
                heartRateAvg = hrPair?.first,
                heartRateMax = hrPair?.second,
            )
        }
    } catch (cancelled: CancellationException) {
        throw cancelled
    } catch (_: Exception) {
        emptyList()
    }

    companion object {
        fun installHealthConnectIntent(): Intent = Health.installIntent()
    }
}

/**
 * Composable launcher reusing Health Connect's standard permission consent contract
 * (`PermissionController.createRequestPermissionResultContract`), invoking [onResult] once the user returns.
 */
@Composable
fun rememberHealthTrendsPermissionRequester(onResult: () -> Unit): () -> Unit {
    val launcher = rememberLauncherForActivityResult(
        PermissionController.createRequestPermissionResultContract(),
    ) { _ ->
        onResult()
    }
    return {
        try {
            launcher.launch(HealthTrendsMapper.trendPermissions)
        } catch (_: Exception) {
        }
    }
}

/** Pure mapping helpers for Health Connect availability, permissions and daily series (unit-tested on JVM). */
internal object HealthTrendsMapper {
    val stepsPermission: String = HealthPermission.getReadPermission(StepsRecord::class)
    val heartRatePermission: String = HealthPermission.getReadPermission(HeartRateRecord::class)
    val restingHeartRatePermission: String = HealthPermission.getReadPermission(RestingHeartRateRecord::class)
    val sleepPermission: String = HealthPermission.getReadPermission(SleepSessionRecord::class)
    val weightPermission: String = HealthPermission.getReadPermission(WeightRecord::class)
    val exercisePermission: String = HealthPermission.getReadPermission(ExerciseSessionRecord::class)
    val distancePermission: String = HealthPermission.getReadPermission(DistanceRecord::class)
    val caloriesPermission: String = HealthPermission.getReadPermission(ActiveCaloriesBurnedRecord::class)
    val elevationPermission: String = HealthPermission.getReadPermission(ElevationGainedRecord::class)

    val coreTrendPermissions: Set<String> = setOf(
        stepsPermission,
        heartRatePermission,
        sleepPermission,
        weightPermission,
        exercisePermission,
    )

    val trendPermissions: Set<String> = coreTrendPermissions + setOf(
        restingHeartRatePermission,
        distancePermission,
        caloriesPermission,
        elevationPermission,
    )

    fun accessForSdkStatus(status: Int): HealthTrendsAccessState = when (status) {
        HealthConnectClient.SDK_AVAILABLE -> HealthTrendsAccessState.AVAILABLE
        HealthConnectClient.SDK_UNAVAILABLE_PROVIDER_UPDATE_REQUIRED -> HealthTrendsAccessState.UPDATE_REQUIRED
        else -> HealthTrendsAccessState.HEALTH_CONNECT_UNAVAILABLE
    }

    private const val CORE_METRIC_COUNT = 5

    fun accessForPermissions(granted: Set<String>): HealthTrendsAccessState {
        val missing = missingMetrics(granted).size
        return when {
            missing >= CORE_METRIC_COUNT -> HealthTrendsAccessState.PERMISSION_REQUIRED
            missing > 0 -> HealthTrendsAccessState.PARTIAL_PERMISSION
            else -> HealthTrendsAccessState.AVAILABLE
        }
    }

    fun missingMetrics(granted: Set<String>): List<HealthTrendMetricKind> = buildList {
        if (stepsPermission !in granted) add(HealthTrendMetricKind.STEPS)
        if (heartRatePermission !in granted && restingHeartRatePermission !in granted) add(HealthTrendMetricKind.HEART_RATE)
        if (sleepPermission !in granted) add(HealthTrendMetricKind.SLEEP)
        if (weightPermission !in granted) add(HealthTrendMetricKind.WEIGHT)
        if (exercisePermission !in granted) add(HealthTrendMetricKind.WORKOUT)
    }

    fun seriesFromDoubles(kind: HealthTrendMetricKind, values: Map<String, Double>): HealthTrendSeries? {
        if (values.isEmpty()) return null
        val points = values.entries.sortedBy { it.key }.map { (date, v) -> HealthTrendPoint(date = date, value = v) }
        val avg = Health.round1(points.map { it.value }.average())
        return HealthTrendSeries(
            kind = kind,
            points = points,
            latestValue = points.lastOrNull()?.value,
            averageValue = avg,
        )
    }

    fun seriesFromQuantityMap(kind: HealthTrendMetricKind, values: Map<String, kotlinx.serialization.json.JsonElement>): HealthTrendSeries? {
        val points = values.entries.sortedBy { it.key }.mapNotNull { (date, element) ->
            when (element) {
                is JsonPrimitive -> element.doubleOrNull?.let { HealthTrendPoint(date = date, value = it) }
                is JsonObject -> {
                    val avg = (element["average"] as? JsonPrimitive)?.doubleOrNull ?: return@mapNotNull null
                    val max = (element["max"] as? JsonPrimitive)?.doubleOrNull
                    HealthTrendPoint(date = date, value = avg, secondaryValue = max)
                }
                else -> null
            }
        }
        if (points.isEmpty()) return null
        val avg = Health.round1(points.map { it.value }.average())
        return HealthTrendSeries(
            kind = kind,
            points = points,
            latestValue = points.lastOrNull()?.value,
            averageValue = avg,
        )
    }

    fun buildWorkoutUpload(workout: HealthDeviceWorkout): HealthWorkoutUpload? =
        persona.core.contracts.api.HealthDomain.sanitizeWorkoutUpload(
            HealthWorkoutUpload(
                id = workout.id,
                title = workout.title,
                activity = workout.activity,
                source = workout.source,
                start = workout.start,
                end = workout.end,
                enabledAt = workout.start,
                durationSeconds = workout.durationSeconds,
                distanceMeters = workout.distanceMeters,
                energyKcal = workout.energyKcal,
                elevationGainMeters = workout.elevationGainMeters,
                heartRateAvg = workout.heartRateAvg,
                heartRateMax = workout.heartRateMax,
            ),
        )

    fun activityForExerciseType(type: Int): HealthWorkoutActivity = when (type) {
        ExerciseSessionRecord.EXERCISE_TYPE_RUNNING,
        ExerciseSessionRecord.EXERCISE_TYPE_RUNNING_TREADMILL -> HealthWorkoutActivity.RUNNING
        ExerciseSessionRecord.EXERCISE_TYPE_WALKING -> HealthWorkoutActivity.WALKING
        ExerciseSessionRecord.EXERCISE_TYPE_BIKING,
        ExerciseSessionRecord.EXERCISE_TYPE_BIKING_STATIONARY -> HealthWorkoutActivity.CYCLING
        ExerciseSessionRecord.EXERCISE_TYPE_SWIMMING_POOL,
        ExerciseSessionRecord.EXERCISE_TYPE_SWIMMING_OPEN_WATER -> HealthWorkoutActivity.SWIMMING
        ExerciseSessionRecord.EXERCISE_TYPE_HIKING -> HealthWorkoutActivity.HIKING
        ExerciseSessionRecord.EXERCISE_TYPE_YOGA -> HealthWorkoutActivity.YOGA
        ExerciseSessionRecord.EXERCISE_TYPE_STRENGTH_TRAINING,
        ExerciseSessionRecord.EXERCISE_TYPE_WEIGHTLIFTING -> HealthWorkoutActivity.STRENGTH_TRAINING
        ExerciseSessionRecord.EXERCISE_TYPE_HIGH_INTENSITY_INTERVAL_TRAINING -> HealthWorkoutActivity.INTERVAL_TRAINING
        else -> HealthWorkoutActivity.UNKNOWN
    }
}
