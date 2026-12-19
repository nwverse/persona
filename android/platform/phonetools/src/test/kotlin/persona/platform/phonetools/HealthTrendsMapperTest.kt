package persona.platform.phonetools

import androidx.health.connect.client.HealthConnectClient
import androidx.health.connect.client.records.ExerciseSessionRecord
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.HealthTrendMetricKind
import persona.core.contracts.api.HealthTrendsAccessState
import persona.core.contracts.api.HealthWorkoutActivity

class HealthTrendsMapperTest {

    @Test
    fun sdkStatusMapsToTypedAccessStates() {
        assertEquals(
            HealthTrendsAccessState.AVAILABLE,
            HealthTrendsMapper.accessForSdkStatus(HealthConnectClient.SDK_AVAILABLE),
        )
        assertEquals(
            HealthTrendsAccessState.UPDATE_REQUIRED,
            HealthTrendsMapper.accessForSdkStatus(HealthConnectClient.SDK_UNAVAILABLE_PROVIDER_UPDATE_REQUIRED),
        )
        assertEquals(
            HealthTrendsAccessState.HEALTH_CONNECT_UNAVAILABLE,
            HealthTrendsMapper.accessForSdkStatus(HealthConnectClient.SDK_UNAVAILABLE),
        )
    }

    @Test
    fun permissionsMapToMissingPartialAndFullAccessStates() {
        assertEquals(
            HealthTrendsAccessState.PERMISSION_REQUIRED,
            HealthTrendsMapper.accessForPermissions(emptySet()),
        )
        assertEquals(5, HealthTrendsMapper.missingMetrics(emptySet()).size)

        val partial = setOf(HealthTrendsMapper.stepsPermission, HealthTrendsMapper.sleepPermission)
        assertEquals(
            HealthTrendsAccessState.PARTIAL_PERMISSION,
            HealthTrendsMapper.accessForPermissions(partial),
        )
        val missing = HealthTrendsMapper.missingMetrics(partial)
        assertTrue(HealthTrendMetricKind.HEART_RATE in missing)
        assertTrue(HealthTrendMetricKind.WEIGHT in missing)
        assertTrue(HealthTrendMetricKind.WORKOUT in missing)
        assertTrue(HealthTrendMetricKind.STEPS !in missing)

        assertEquals(
            HealthTrendsAccessState.AVAILABLE,
            HealthTrendsMapper.accessForPermissions(HealthTrendsMapper.coreTrendPermissions),
        )
        assertTrue(HealthTrendsMapper.missingMetrics(HealthTrendsMapper.coreTrendPermissions).isEmpty())

        // Granting ONLY restingHeartRatePermission must NOT return PERMISSION_REQUIRED (consistent with missingMetrics).
        val restingOnly = setOf(HealthTrendsMapper.restingHeartRatePermission)
        assertEquals(
            HealthTrendsAccessState.PARTIAL_PERMISSION,
            HealthTrendsMapper.accessForPermissions(restingOnly),
        )
        assertTrue(HealthTrendMetricKind.HEART_RATE !in HealthTrendsMapper.missingMetrics(restingOnly))
        assertEquals(4, HealthTrendsMapper.missingMetrics(restingOnly).size)

        // All other 4 core metrics + restingHeartRatePermission (without heartRatePermission) satisfies all 5 metrics.
        val allWithResting = setOf(
            HealthTrendsMapper.stepsPermission,
            HealthTrendsMapper.restingHeartRatePermission,
            HealthTrendsMapper.sleepPermission,
            HealthTrendsMapper.weightPermission,
            HealthTrendsMapper.exercisePermission,
        )
        assertEquals(HealthTrendsAccessState.AVAILABLE, HealthTrendsMapper.accessForPermissions(allWithResting))
        assertTrue(HealthTrendsMapper.missingMetrics(allWithResting).isEmpty())
    }

    @Test
    fun dailySeriesMappingsSortByDateAndComputeLatestAndAverage() {
        val steps = HealthTrendsMapper.seriesFromDoubles(
            HealthTrendMetricKind.STEPS,
            mapOf("2026-12-15" to 9200.0, "2026-12-13" to 6400.0, "2026-12-14" to 8100.0),
        )
        assertNotNull(steps)
        assertEquals(listOf("2026-12-13", "2026-12-14", "2026-12-15"), steps!!.points.map { it.date })
        assertEquals(9200.0, steps.latestValue!!, 0.01)
        assertEquals(7900.0, steps.averageValue!!, 0.01)

        val hr = HealthTrendsMapper.seriesFromQuantityMap(
            HealthTrendMetricKind.HEART_RATE,
            mapOf(
                "2026-12-14" to buildJsonObject {
                    put("average", JsonPrimitive(66.0))
                    put("max", JsonPrimitive(132.0))
                },
                "2026-12-15" to buildJsonObject {
                    put("average", JsonPrimitive(62.0))
                    put("max", JsonPrimitive(124.0))
                },
            ),
        )
        assertNotNull(hr)
        assertEquals(62.0, hr!!.latestValue!!, 0.01)
        assertEquals(64.0, hr.averageValue!!, 0.01)
        assertEquals(124.0, hr.points.last().secondaryValue!!, 0.01)

        assertNull(HealthTrendsMapper.seriesFromDoubles(HealthTrendMetricKind.SLEEP, emptyMap()))
    }

    @Test
    fun exerciseTypesMapToTypedWorkoutActivitiesWithUnknownFallback() {
        assertEquals(
            HealthWorkoutActivity.RUNNING,
            HealthTrendsMapper.activityForExerciseType(ExerciseSessionRecord.EXERCISE_TYPE_RUNNING),
        )
        assertEquals(
            HealthWorkoutActivity.CYCLING,
            HealthTrendsMapper.activityForExerciseType(ExerciseSessionRecord.EXERCISE_TYPE_BIKING),
        )
        assertEquals(
            HealthWorkoutActivity.STRENGTH_TRAINING,
            HealthTrendsMapper.activityForExerciseType(ExerciseSessionRecord.EXERCISE_TYPE_WEIGHTLIFTING),
        )
        assertEquals(
            HealthWorkoutActivity.UNKNOWN,
            HealthTrendsMapper.activityForExerciseType(-999),
        )
    }

    @Test
    fun buildWorkoutUploadNormalizesNonUuidAndEnforcesServerConstraints() {
        val deviceWorkout = persona.core.contracts.api.HealthDeviceWorkout(
            id = "hc-strength-001",
            title = "Strength session",
            activity = HealthWorkoutActivity.STRENGTH_TRAINING,
            source = "Health Connect",
            start = "2026-12-15T06:00:00Z",
            end = "2026-12-15T06:40:00Z",
            durationSeconds = 2400.0,
            elevationGainMeters = 25000.0,
        )
        val upload = HealthTrendsMapper.buildWorkoutUpload(deviceWorkout)
        assertNotNull(upload)
        assertEquals("Strength training", upload!!.activity.wireName)
        assertEquals("Strength session", upload.title)
        assertTrue(Regex("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$").matches(upload.id))
        assertNull(upload.elevationGainMeters)

        // Blank Health Connect session title falls back to "Workout report".
        val blankTitleUpload = HealthTrendsMapper.buildWorkoutUpload(deviceWorkout.copy(title = ""))
        assertNotNull(blankTitleUpload)
        assertEquals("Workout report", blankTitleUpload!!.title)

        // Too short (< 600s) returns null
        assertNull(HealthTrendsMapper.buildWorkoutUpload(deviceWorkout.copy(durationSeconds = 300.0)))
    }
}
