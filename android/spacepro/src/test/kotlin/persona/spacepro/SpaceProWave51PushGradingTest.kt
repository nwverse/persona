package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.PushIntercept
import persona.core.contracts.PushInterceptsResponse
import persona.core.contracts.api.AttentionMode
import persona.core.contracts.api.AttentionState
import persona.core.contracts.api.AttentionStatusResponse
import persona.core.contracts.api.AttentionUpdateRequest
import persona.core.contracts.api.PushGradingApi
import persona.core.contracts.api.UrgentCallRingStatus
import persona.core.contracts.api.WorkspaceAttentionPrefsResponse
import persona.spacepro.state.SpatialPushGradingCoordinator
import persona.spacepro.state.SpatialPushGradingPolicy
import persona.spacepro.state.SpatialPushGradingReducer
import persona.spacepro.state.SpatialPushGradingState
import kotlin.random.Random

class SpaceProWave51PushGradingTest {

    private class FakePushGradingApi : PushGradingApi {
        var enabledHandler: suspend () -> Boolean? = { true }
        var setEnabledHandler: suspend (Boolean) -> Boolean = { it }
        var heldHandler: suspend () -> PushInterceptsResponse? = { PushInterceptsResponse() }
        var attentionHandler: suspend (String?) -> AttentionStatusResponse? = {
            AttentionStatusResponse(attention = AttentionState(mode = AttentionMode.NORMAL), canWrite = true, maxMinutes = 1440)
        }
        var setAttentionHandler: suspend (AttentionUpdateRequest, String?) -> AttentionStatusResponse = { req, _ ->
            AttentionStatusResponse(attention = AttentionState(mode = req.mode), canWrite = true, maxMinutes = 1440)
        }
        var urgentHandler: suspend (String?) -> UrgentCallRingStatus? = {
            UrgentCallRingStatus(
                ringComputers = false,
                canWrite = true,
                rawSettings = buildJsonObject { put("custom_field", JsonPrimitive("keep")) },
            )
        }
        var setUrgentHandler: suspend (UrgentCallRingStatus, Boolean, String?) -> UrgentCallRingStatus = { cur, ring, _ ->
            cur.copy(ringComputers = ring)
        }
        var prefsHandler: suspend (String?) -> WorkspaceAttentionPrefsResponse? = {
            WorkspaceAttentionPrefsResponse(manager = "assistant", digestWindowMinutes = 30)
        }
        var savePrefsHandler: suspend (Int, String?) -> WorkspaceAttentionPrefsResponse? = { min, _ ->
            WorkspaceAttentionPrefsResponse(manager = "assistant", digestWindowMinutes = min)
        }

        override suspend fun pushGradingEnabled(): Boolean? = enabledHandler()
        override suspend fun setPushGradingEnabled(enabled: Boolean): Boolean = setEnabledHandler(enabled)
        override suspend fun heldPushes(): PushInterceptsResponse? = heldHandler()
        override suspend fun attentionMode(manager: String?): AttentionStatusResponse? = attentionHandler(manager)
        override suspend fun setAttentionMode(request: AttentionUpdateRequest, manager: String?): AttentionStatusResponse =
            setAttentionHandler(request, manager)
        override suspend fun urgentCallRing(manager: String?): UrgentCallRingStatus? = urgentHandler(manager)
        override suspend fun setUrgentCallRingComputers(
            current: UrgentCallRingStatus,
            ringComputers: Boolean,
            manager: String?,
        ): UrgentCallRingStatus = setUrgentHandler(current, ringComputers, manager)
        override suspend fun workspaceAttentionPrefs(manager: String?): WorkspaceAttentionPrefsResponse? = prefsHandler(manager)
        override suspend fun saveWorkspaceDigestWindow(minutes: Int, manager: String?): WorkspaceAttentionPrefsResponse? =
            savePrefsHandler(minutes, manager)
    }

    @Test
    fun policyValidatesModesMinutesDigestAndRedactsSecrets() {
        assertTrue(SpatialPushGradingPolicy.isValidMode(AttentionMode.QUIET))
        assertFalse(SpatialPushGradingPolicy.isValidMode("turbo"))
        assertTrue(SpatialPushGradingPolicy.isValidAttentionMinutes(null, 1440, AttentionMode.NORMAL))
        assertFalse(SpatialPushGradingPolicy.isValidAttentionMinutes(null, 1440, AttentionMode.IMMERSIVE))
        assertTrue(SpatialPushGradingPolicy.isValidAttentionMinutes(60, 1440, AttentionMode.QUIET))
        assertFalse(SpatialPushGradingPolicy.isValidAttentionMinutes(0, 1440, AttentionMode.FRAGMENT))
        assertFalse(SpatialPushGradingPolicy.isValidAttentionMinutes(2000, 1440, AttentionMode.IMMERSIVE))
        assertEquals(60, SpatialPushGradingPolicy.resolveAttentionMinutes(AttentionMode.QUIET, null, 1440))
        assertNull(SpatialPushGradingPolicy.resolveAttentionMinutes(AttentionMode.NORMAL, 30, 1440))
        assertTrue(SpatialPushGradingPolicy.isValidDigestWindow(60))
        assertFalse(SpatialPushGradingPolicy.isValidDigestWindow(45))

        val leaked = """Bearer abcdef12345 {"token": "SUPERSECRET"} api_key=MYKEY123"""
        val redacted = SpatialPushGradingPolicy.redactMessage(leaked).orEmpty()
        assertFalse(redacted.contains("abcdef12345"))
        assertFalse(redacted.contains("SUPERSECRET"))
        assertFalse(redacted.contains("MYKEY123"))

        // Timezone offsets sort by instant, not lexicographic prefix.
        val sorted = SpatialPushGradingPolicy.normalizeHeldPushes(
            listOf(
                PushIntercept(at = "2026-12-26T02:00:00+02:00", level = "P2", reason = "older", title = "OffsetOlder"),
                PushIntercept(at = "2026-12-26T00:30:00Z", level = "P1", reason = "newer", title = "UtcNewer"),
            ),
        )
        assertEquals(listOf("UtcNewer", "OffsetOlder"), sorted.map { it.title })
    }

    @Test
    fun coordinatorSupportsRefreshAndMutationsWithScopeAndCommitFencing() = runBlocking {
        var gen = 1L
        var scope: String? = null
        val fake = FakePushGradingApi()
        fake.heldHandler = {
            PushInterceptsResponse(
                listOf(
                    PushIntercept(at = "2026-12-26T00:01:00Z", level = "P2", reason = "quiet", title = "Older"),
                    PushIntercept(at = "2026-12-26T00:05:00Z", level = "P1", reason = "quiet", title = "Newer"),
                ),
            )
        }
        val coordinator = SpatialPushGradingCoordinator({ fake }, { gen }, { scope })

        coordinator.refresh()
        assertTrue(coordinator.state.value.loaded)
        assertEquals(listOf("Newer", "Older"), coordinator.state.value.heldPushes.map { it.title })

        assertTrue(coordinator.setPushGradingEnabled(false))
        assertEquals(false, coordinator.state.value.pushGradingEnabled)

        assertFalse(coordinator.setAttentionMode("invalid_mode"))
        assertEquals(SpatialPushGradingPolicy.ERROR_INVALID_MODE, coordinator.state.value.errorKey)

        var lastAttentionRequest: AttentionUpdateRequest? = null
        fake.setAttentionHandler = { req, _ ->
            lastAttentionRequest = req
            AttentionStatusResponse(attention = AttentionState(mode = req.mode), canWrite = true, maxMinutes = 1440)
        }
        assertTrue(coordinator.setAttentionMode(AttentionMode.IMMERSIVE, minutes = null))
        assertEquals(AttentionMode.IMMERSIVE, coordinator.state.value.activeAttentionMode)
        assertEquals(SpatialPushGradingPolicy.DEFAULT_TIMED_ATTENTION_MINUTES, lastAttentionRequest?.minutes)
        assertTrue(coordinator.setAttentionMode(AttentionMode.NORMAL, minutes = 45))
        assertNull(lastAttentionRequest?.minutes)

        // Null saveWorkspaceDigestWindow reports retryable error without hiding controls.
        fake.savePrefsHandler = { _, _ -> null }
        assertFalse(coordinator.saveDigestWindow(60))
        assertTrue(coordinator.state.value.workspacePrefsSupported)
        assertEquals(SpatialPushGradingPolicy.ERROR_DIGEST_UNAVAILABLE, coordinator.state.value.errorKey)

        // Pre-cap totalHeldPushes preserves server total even when normalized list caps at 50.
        val manyHeld = (0 until 65).map { i ->
            PushIntercept(at = "2026-12-26T00:${(i % 60).toString().padStart(2, '0')}:00Z", level = "P2", reason = "quiet")
        }
        fake.heldHandler = { PushInterceptsResponse(manyHeld) }
        fake.savePrefsHandler = { min, _ -> WorkspaceAttentionPrefsResponse(manager = "assistant", digestWindowMinutes = min) }
        coordinator.refresh()
        assertEquals(50, coordinator.state.value.heldPushes.size)
        assertEquals(65, coordinator.state.value.totalHeldPushes)

        assertTrue(coordinator.setUrgentCallRingComputers(true))
        assertEquals(true, coordinator.state.value.urgentCallStatus?.ringComputers)
        assertEquals(JsonPrimitive("keep"), coordinator.state.value.urgentCallStatus?.rawSettings?.get("custom_field"))

        assertFalse(coordinator.saveDigestWindow(17))
        assertEquals(SpatialPushGradingPolicy.ERROR_INVALID_DIGEST, coordinator.state.value.errorKey)
        assertTrue(coordinator.saveDigestWindow(120))
        assertEquals(120, coordinator.state.value.digestWindowMinutes)

        // Start a refresh mid-mutation: once the mutation commits, the stale refresh must NOT overwrite it.
        val refreshStarted = CompletableDeferred<Unit>()
        val refreshGate = CompletableDeferred<Unit>()
        fake.enabledHandler = {
            refreshStarted.complete(Unit)
            refreshGate.await()
            true // stale value from before setPushGradingEnabled(false)
        }
        val staleRefresh = async { coordinator.refresh() }
        refreshStarted.await()
        assertTrue(coordinator.setPushGradingEnabled(false))
        refreshGate.complete(Unit)
        staleRefresh.await()
        assertEquals(false, coordinator.state.value.pushGradingEnabled)
        assertFalse(coordinator.state.value.loading)

        // Switching manager scope resets cleanly and drops old data.
        scope = "ops"
        coordinator.onScopeChanged(gen, scope)
        assertNull(coordinator.state.value.pushGradingEnabled)
        assertTrue(coordinator.state.value.heldPushes.isEmpty())
    }

    @Test
    fun readOnlyAttentionAndUnsupportedEndpointsFailCleanly() = runBlocking {
        val fake = FakePushGradingApi()
        fake.enabledHandler = { null }
        fake.heldHandler = { null }
        fake.urgentHandler = { null }
        fake.prefsHandler = { null }
        fake.attentionHandler = {
            AttentionStatusResponse(attention = AttentionState(mode = AttentionMode.QUIET), canWrite = false)
        }
        val coordinator = SpatialPushGradingCoordinator({ fake }, { 1L })
        coordinator.refresh()
        assertFalse(coordinator.state.value.pushGradingSupported)
        assertFalse(coordinator.state.value.heldPushesSupported)
        assertFalse(coordinator.state.value.urgentCallSupported)
        assertFalse(coordinator.state.value.workspacePrefsSupported)

        assertFalse(coordinator.setAttentionMode(AttentionMode.NORMAL))
        assertEquals(SpatialPushGradingPolicy.ERROR_ATTENTION_READ_ONLY, coordinator.state.value.errorKey)
        assertFalse(coordinator.setUrgentCallRingComputers(true))
        assertEquals(SpatialPushGradingPolicy.ERROR_URGENT_UNAVAILABLE, coordinator.state.value.errorKey)
    }

    @Test
    fun seededReducerPropertyTestPreservesScopeAndOrderingInvariants() {
        val rng = Random(51_051L)
        var state = SpatialPushGradingState(hubGeneration = 3L, managerScope = "ops")
        repeat(200) { step ->
            state = when (rng.nextInt(5)) {
                0 -> SpatialPushGradingReducer.applyPushGrading(state, 3L, "ops", rng.nextBoolean())
                1 -> SpatialPushGradingReducer.applyAttention(
                    state,
                    3L,
                    "ops",
                    AttentionStatusResponse(
                        attention = AttentionState(mode = AttentionMode.ORDERED[rng.nextInt(AttentionMode.ORDERED.size)]),
                        canWrite = rng.nextBoolean(),
                    ),
                )
                2 -> SpatialPushGradingReducer.applyUrgentCall(
                    state,
                    3L,
                    "ops",
                    UrgentCallRingStatus(ringComputers = rng.nextBoolean(), canWrite = true),
                )
                3 -> SpatialPushGradingReducer.applyDigestWindow(
                    state,
                    3L,
                    "ops",
                    SpatialPushGradingPolicy.VALID_DIGEST_OPTIONS[rng.nextInt(SpatialPushGradingPolicy.VALID_DIGEST_OPTIONS.size)],
                )
                else -> SpatialPushGradingReducer.applySnapshot(
                    state = state,
                    hubGeneration = 3L,
                    managerScope = "ops",
                    pushGradingEnabled = rng.nextBoolean(),
                    heldPushes = (0..step % 6).map { i ->
                        PushIntercept(at = "2026-12-26T00:0$i:00Z", level = "P2", reason = "quiet")
                    },
                    attentionStatus = null,
                    urgentCallStatus = null,
                    workspacePrefs = null,
                )
            }
            assertEquals(state.heldPushes, state.heldPushes.sortedByDescending { it.at })
            assertEquals(state, SpatialPushGradingReducer.applyPushGrading(state, 99L, "ops", true))
            assertEquals(state, SpatialPushGradingReducer.applyPushGrading(state, 3L, "other", true))
        }
    }
}
