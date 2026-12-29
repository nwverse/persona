package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.HubManagers
import persona.core.contracts.api.ManagerCode
import persona.core.contracts.api.ManagerRestartResult
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.ManagersUnsupported
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.RedactedInstallCode
import persona.spacepro.state.SpatialHubManagersCoordinator
import persona.spacepro.state.SpatialHubManagersPolicy
import persona.spacepro.state.SpatialHubManagersReducer
import persona.spacepro.state.SpatialHubManagersState
import kotlin.random.Random

class SpaceProWave50HubManagersTest {

    private class FakeHubManagers : HubManagers {
        var rosterHandler: suspend () -> ManagerRoster = { ManagerRoster() }
        var createHandler: suspend (String) -> ManagerCode = { name ->
            ManagerCode(
                code = "ONE-TIME-CODE-123",
                expiresAt = "2026-12-26T00:10:00Z",
                manager = HubManager(id = "mgr-new", name = name, installing = "2026-12-26T00:10:00Z"),
            )
        }
        var newCodeHandler: suspend (String) -> ManagerCode = { id ->
            ManagerCode(code = "ROTATED-$id", expiresAt = "2026-12-26T00:20:00Z")
        }
        var renameHandler: suspend (String, String) -> HubManager = { id, name ->
            HubManager(id = id, name = name, online = true)
        }
        var makeDefaultHandler: suspend (String) -> HubManager = { id ->
            HubManager(id = id, name = id, online = true, isDefault = true)
        }
        var setHideHandler: suspend (String, Boolean) -> Unit = { _, _ -> }
        var deleteHandler: suspend (String) -> Unit = {}
        var restartHandler: suspend (String) -> ManagerRestartResult = { id ->
            ManagerRestartResult(ok = true, manager = id, mode = "graceful")
        }
        var deleteCalls = 0
        var restartCalls = 0

        override suspend fun roster(): ManagerRoster = rosterHandler()
        override suspend fun create(name: String): ManagerCode = createHandler(name)
        override suspend fun newCode(id: String): ManagerCode = newCodeHandler(id)
        override suspend fun rename(id: String, name: String): HubManager = renameHandler(id, name)
        override suspend fun makeDefault(id: String): HubManager = makeDefaultHandler(id)
        override suspend fun setHide(id: String, hide: Boolean) = setHideHandler(id, hide)
        override suspend fun delete(id: String) {
            deleteCalls += 1
            deleteHandler(id)
        }
        override suspend fun restart(id: String): ManagerRestartResult {
            restartCalls += 1
            return restartHandler(id)
        }
    }

    @Test
    fun nameNormalizationAndValidationEnforceCodePointsAndStripControls() {
        assertNull(SpatialHubManagersPolicy.validateName("   \u0000\n\t  "))
        assertEquals("Alpha", SpatialHubManagersPolicy.validateName("  \u0007Alpha\u001B  "))
        assertEquals("Ok", SpatialHubManagersPolicy.validateName("O\uD800k\uDC00"))
        val fortyEmoji = "😀".repeat(40)
        assertEquals(fortyEmoji, SpatialHubManagersPolicy.validateName(fortyEmoji))
        assertNull(SpatialHubManagersPolicy.validateName("😀".repeat(41)))
    }

    @Test
    fun redactedInstallCodeNeverDisclosesSecretsInToString() {
        val code = RedactedInstallCode(
            issuedSeq = 1L,
            managerId = "m1",
            managerName = "Ops",
            code = "SECRET-CODE-999",
            expiresAt = "2026-12-26T00:00:00Z",
        )
        val rendered = code.toString()
        assertFalse(rendered.contains("SECRET-CODE-999"))
        assertTrue(rendered.contains("hasCode=true"))
        val jsonLeak = """{"code": "SECRET-CODE-999", "detail": "failed code SECRET-CODE-999"}"""
        val redacted = SpatialHubManagersPolicy.redactMessage(jsonLeak, knownSecret = "SECRET-CODE-999").orEmpty()
        assertFalse(redacted.contains("SECRET-CODE-999"))
    }

    @Test
    fun mutationErrorsDoNotDisableUiAndSurfaceRestartUnavailable() = runBlocking {
        val fake = FakeHubManagers()
        fake.rosterHandler = {
            ManagerRoster(
                defaultId = "work",
                managers = listOf(
                    HubManager(id = "work", name = "Work", online = true, isDefault = true),
                    HubManager(id = "assistant", name = "Main", online = true, builtin = true),
                    HubManager(id = "edge", name = "Edge", online = true),
                ),
            )
        }
        val coordinator = SpatialHubManagersCoordinator({ fake }, { 1L })
        coordinator.refresh()
        assertTrue(coordinator.issueNewCode("edge"))
        val firstSeq = coordinator.state.value.activeInstallCode!!.issuedSeq

        // Rotating code bumps issuedSeq even if expiresAt is identical.
        assertTrue(coordinator.issueNewCode("edge"))
        val secondSeq = coordinator.state.value.activeInstallCode!!.issuedSeq
        assertTrue(secondSeq > firstSeq)

        // Codeless 404 on mutation must NOT flip supported = false or wipe activeInstallCode.
        fake.renameHandler = { _, _ -> throw HubFailure(HubError.Server, message = "gone", status = 404, code = null) }
        assertFalse(coordinator.renameManager("edge", "Edge 2"))
        assertTrue(coordinator.state.value.supported)
        assertNotNull(coordinator.state.value.activeInstallCode)
        assertEquals(SpatialHubManagersPolicy.ERROR_REQUEST_FAILED, coordinator.state.value.errorKey)

        // UnsupportedOperationException from default HubManagers.restart() maps cleanly.
        fake.restartHandler = { throw UnsupportedOperationException("Manager restart unavailable") }
        assertFalse(coordinator.restartManager("edge"))
        assertEquals(SpatialHubManagersPolicy.ERROR_RESTART_UNAVAILABLE, coordinator.state.value.errorKey)

        // create() with manager == null still surfaces the one-time install code.
        fake.createHandler = { _ ->
            ManagerCode(code = "ORPHAN-CODE-42", expiresAt = "2026-12-26T00:30:00Z", manager = null)
        }
        assertTrue(coordinator.createManager("Orphan"))
        assertEquals("ORPHAN-CODE-42", coordinator.state.value.activeInstallCode?.code)

        // Blank newCode clears stale install code instead of retaining previous secret.
        fake.newCodeHandler = { _ -> ManagerCode(code = "", expiresAt = "") }
        assertTrue(coordinator.issueNewCode("edge"))
        assertNull(coordinator.state.value.activeInstallCode)
    }

    @Test
    fun wave50MaReviewFixesHandleCommitFencingRestartOkHideAndCreateSeq() = runBlocking {
        val fake = FakeHubManagers()
        fake.rosterHandler = {
            ManagerRoster(
                defaultId = "work",
                managers = listOf(
                    HubManager(id = "work", name = "Work", online = true, isDefault = true),
                    HubManager(id = "assistant", name = "Main", online = true, builtin = true, hide = false),
                    HubManager(id = "edge", name = "Edge", online = true),
                ),
            )
        }
        val coordinator = SpatialHubManagersCoordinator({ fake }, { 1L })
        coordinator.refresh()

        // 1. restart(ok = false) reports failure instead of success.
        fake.restartHandler = { id -> ManagerRestartResult(ok = false, manager = id, mode = "denied") }
        assertFalse(coordinator.restartManager("edge"))
        assertEquals(SpatialHubManagersPolicy.ERROR_REQUEST_FAILED, coordinator.state.value.errorKey)
        assertNull(coordinator.state.value.lastRestartResult)

        // 2. HTTP 409 restart_unsupported maps to ERROR_RESTART_UNAVAILABLE.
        fake.restartHandler = {
            throw HubFailure(HubError.Server, message = "unsupported", status = 409, code = "restart_unsupported")
        }
        assertFalse(coordinator.restartManager("edge"))
        assertEquals(SpatialHubManagersPolicy.ERROR_RESTART_UNAVAILABLE, coordinator.state.value.errorKey)

        // 3. setHide updates local hide=true even when follow-up roster read throws.
        fake.setHideHandler = { _, _ -> }
        fake.rosterHandler = { throw HubFailure(HubError.Timeout, message = "timeout") }
        assertTrue(coordinator.setHide("assistant", true))
        assertTrue(coordinator.state.value.managers.first { it.id == "assistant" }.hide)
        assertTrue(coordinator.state.value.busyManagerIds.isEmpty())

        // 4. lastCreatedSeq increments on create, NOT on code rotation.
        val beforeCreate = coordinator.state.value.lastCreatedSeq
        assertTrue(coordinator.issueNewCode("edge"))
        assertEquals(beforeCreate, coordinator.state.value.lastCreatedSeq)
        assertTrue(coordinator.createManager("Worker"))
        assertEquals(beforeCreate + 1L, coordinator.state.value.lastCreatedSeq)

        // 5. Refresh started mid-mutation must NOT overwrite committed rename.
        val renameStarted = CompletableDeferred<Unit>()
        val renameGate = CompletableDeferred<Unit>()
        val refreshStarted = CompletableDeferred<Unit>()
        val refreshGate = CompletableDeferred<Unit>()
        fake.renameHandler = { id, name ->
            renameStarted.complete(Unit)
            renameGate.await()
            HubManager(id = id, name = name, online = true)
        }
        fake.rosterHandler = {
            refreshStarted.complete(Unit)
            refreshGate.await()
            ManagerRoster(
                defaultId = "work",
                managers = listOf(
                    HubManager(id = "work", name = "Work", online = true, isDefault = true),
                    HubManager(id = "edge", name = "Edge Old", online = true),
                ),
            )
        }
        val renameJob = async { coordinator.renameManager("edge", "Edge New") }
        renameStarted.await()
        val refreshJob = async { coordinator.refresh() }
        refreshStarted.await()
        renameGate.complete(Unit)
        assertTrue(renameJob.await())
        refreshGate.complete(Unit)
        refreshJob.await()
        assertEquals("Edge New", coordinator.state.value.managers.first { it.id == "edge" }.name)
    }

    @Test
    fun setHideFollowUpRosterIsRefreshSeqFenced() = runBlocking {
        val setHideDone = CompletableDeferred<Unit>()
        val rosterGate = CompletableDeferred<Unit>()
        val fake = FakeHubManagers()
        var rosterCall = 0
        fake.rosterHandler = {
            rosterCall += 1
            if (rosterCall == 1) {
                ManagerRoster(
                    defaultId = "work",
                    managers = listOf(
                        HubManager(id = "work", name = "Work", online = true, isDefault = true),
                        HubManager(id = "assistant", name = "Main", online = true, builtin = true, hide = false),
                    ),
                )
            } else {
                setHideDone.complete(Unit)
                rosterGate.await()
                ManagerRoster(
                    defaultId = "work",
                    managers = listOf(HubManager(id = "stale", name = "Stale", online = false)),
                )
            }
        }
        fake.setHideHandler = { _, _ -> }
        val coordinator = SpatialHubManagersCoordinator({ fake }, { 1L })
        coordinator.refresh()

        val hideJob = async { coordinator.setHide("assistant", true) }
        setHideDone.await()
        // Interleave a newer rename on a different manager, which bumps refreshSeq.
        fake.renameHandler = { id, name -> HubManager(id = id, name = name, online = true, isDefault = true) }
        assertTrue(coordinator.renameManager("work", "Work Renamed"))
        rosterGate.complete(Unit)
        assertTrue(hideJob.await())
        // Stale follow-up roster must NOT overwrite the newer rename.
        assertTrue(coordinator.state.value.managers.any { it.id == "work" && it.name == "Work Renamed" })
        assertFalse(coordinator.state.value.managers.any { it.id == "stale" })
        assertTrue(coordinator.state.value.busyManagerIds.isEmpty())
    }

    @Test
    fun policyPredicatesAndSortingMatchHubContract() {
        val builtin = HubManager(id = "assistant", name = "Main", online = true, builtin = true)
        val defaultMgr = HubManager(id = "work", name = "Work", online = true, isDefault = true)
        val secondary = HubManager(id = "lab", name = "Lab", online = false)
        val installing = HubManager(id = "new", name = "Alpha New", installing = "2026-12-26T00:10:00Z")

        assertFalse(SpatialHubManagersPolicy.canDelete(builtin, "work"))
        assertFalse(SpatialHubManagersPolicy.canDelete(defaultMgr, "work"))
        assertTrue(SpatialHubManagersPolicy.canDelete(secondary, "work"))
        assertTrue(SpatialHubManagersPolicy.canDelete(installing, "work"))

        assertFalse(SpatialHubManagersPolicy.canMakeDefault(defaultMgr, "work"))
        assertFalse(SpatialHubManagersPolicy.canMakeDefault(installing, "work"))
        assertTrue(SpatialHubManagersPolicy.canMakeDefault(secondary, "work"))

        assertTrue(SpatialHubManagersPolicy.canToggleHide(builtin, "work"))
        assertFalse(SpatialHubManagersPolicy.canToggleHide(builtin, "assistant"))
        assertFalse(SpatialHubManagersPolicy.canToggleHide(secondary, "work"))

        assertFalse(SpatialHubManagersPolicy.canRestart(installing))
        assertTrue(SpatialHubManagersPolicy.canRestart(secondary))
        assertFalse(SpatialHubManagersPolicy.canIssueNewCode(builtin))
        assertTrue(SpatialHubManagersPolicy.canIssueNewCode(secondary))

        val prevLocale = java.util.Locale.getDefault()
        try {
            java.util.Locale.setDefault(java.util.Locale.forLanguageTag("tr-TR"))
            val sorted = SpatialHubManagersPolicy.sortedRows(
                listOf(installing, secondary, builtin, defaultMgr),
                defaultId = "work",
            )
            assertEquals(listOf("work", "lab", "assistant", "new"), sorted.map { it.id })
            val iRows = SpatialHubManagersPolicy.sortedRows(
                listOf(
                    HubManager(id = "b", name = "IZMIR"),
                    HubManager(id = "a", name = "idaho"),
                ),
                defaultId = "none",
            )
            assertEquals(listOf("a", "b"), iRows.map { it.id })
        } finally {
            java.util.Locale.setDefault(prevLocale)
        }
    }

    @Test
    fun coordinatorSupportsCrudUnsupportedFallbackAndErrorMapping() = runBlocking {
        var gen = 1L
        val fake = FakeHubManagers()
        fake.rosterHandler = {
            ManagerRoster(
                defaultId = "assistant",
                managers = listOf(
                    HubManager(id = "assistant", name = "Built-in", online = true, builtin = true, isDefault = true),
                    HubManager(id = "edge", name = "Edge", online = true),
                ),
            )
        }
        val coordinator = SpatialHubManagersCoordinator({ fake }, { gen })

        coordinator.refresh()
        assertTrue(coordinator.state.value.loaded)
        assertEquals(listOf("assistant", "edge"), coordinator.state.value.managers.map { it.id })

        assertTrue(coordinator.createManager("  Build Box  "))
        assertNotNull(coordinator.state.value.activeInstallCode)
        assertEquals("mgr-new", coordinator.state.value.activeInstallCode?.managerId)

        assertTrue(coordinator.deleteManager("mgr-new"))
        assertNull(coordinator.state.value.activeInstallCode)

        assertTrue(coordinator.issueNewCode("edge"))
        assertEquals("ROTATED-edge", coordinator.state.value.activeInstallCode?.code)
        assertTrue(coordinator.renameManager("edge", "Edge Node"))
        assertEquals("Edge Node", coordinator.state.value.managers.first { it.id == "edge" }.name)

        assertTrue(coordinator.restartManager("edge"))
        assertEquals("graceful", coordinator.state.value.lastRestartResult?.mode)

        assertTrue(coordinator.makeDefault("edge"))
        assertEquals("edge", coordinator.state.value.defaultId)

        fake.setHideHandler = { _, _ ->
            throw HubFailure(HubError.Server, message = "refused", status = 409, code = "builtin_in_use")
        }
        assertFalse(coordinator.setHide("assistant", true))
        assertEquals(SpatialHubManagersPolicy.ERROR_BUILTIN_IN_USE, coordinator.state.value.errorKey)

        // Switching hubs clears one-time install code immediately.
        gen = 2L
        coordinator.onHubChanged(gen)
        assertNull(coordinator.state.value.activeInstallCode)
        assertTrue(coordinator.state.value.managers.isEmpty())

        fake.rosterHandler = { throw ManagersUnsupported() }
        coordinator.refresh()
        assertFalse(coordinator.state.value.supported)
        assertEquals(SpatialHubManagersPolicy.ERROR_UNSUPPORTED, coordinator.state.value.errorKey)
    }

    @Test
    fun coordinatorFencesStaleRefreshAndSerializesPerManagerMutations() = runBlocking {
        var gen = 1L
        val firstRefreshGate = CompletableDeferred<Unit>()
        val firstRefreshStarted = CompletableDeferred<Unit>()
        val deleteGate = CompletableDeferred<Unit>()
        val deleteStarted = CompletableDeferred<Unit>()
        val fake = FakeHubManagers()
        var refreshCount = 0
        fake.rosterHandler = {
            refreshCount += 1
            if (refreshCount == 1) {
                firstRefreshStarted.complete(Unit)
                firstRefreshGate.await()
                ManagerRoster(defaultId = "assistant", managers = listOf(HubManager(id = "stale", name = "Stale")))
            } else {
                ManagerRoster(
                    defaultId = "assistant",
                    managers = listOf(
                        HubManager(id = "assistant", name = "Main", online = true, builtin = true, isDefault = true),
                        HubManager(id = "target", name = "Target", online = true),
                    ),
                )
            }
        }
        fake.deleteHandler = {
            deleteStarted.complete(Unit)
            deleteGate.await()
        }

        val coordinator = SpatialHubManagersCoordinator({ fake }, { gen })
        val staleRefresh = async { coordinator.refresh() }
        firstRefreshStarted.await()

        coordinator.refresh()
        firstRefreshGate.complete(Unit)
        staleRefresh.await()
        assertEquals(listOf("assistant", "target"), coordinator.state.value.managers.map { it.id })

        val d1 = async { coordinator.deleteManager("target") }
        deleteStarted.await()
        assertFalse(coordinator.deleteManager("target"))
        assertEquals(1, fake.deleteCalls)
        deleteGate.complete(Unit)
        assertTrue(d1.await())
        assertEquals(1, fake.deleteCalls)
        assertTrue(coordinator.state.value.busyManagerIds.isEmpty())

        // Generation jump drops in-flight mutation output.
        val restartGate = CompletableDeferred<Unit>()
        val restartStarted = CompletableDeferred<Unit>()
        fake.restartHandler = { id ->
            restartStarted.complete(Unit)
            restartGate.await()
            ManagerRestartResult(ok = true, manager = id, mode = "forced")
        }
        fake.rosterHandler = {
            ManagerRoster(
                defaultId = "assistant",
                managers = listOf(HubManager(id = "assistant", name = "Main", online = true, builtin = true, isDefault = true)),
            )
        }
        coordinator.refresh()
        val r1 = async { coordinator.restartManager("assistant") }
        restartStarted.await()
        gen = 2L
        coordinator.onHubChanged(gen)
        restartGate.complete(Unit)
        assertFalse(r1.await())
        assertNull(coordinator.state.value.lastRestartResult)
    }

    @Test
    fun seededReducerPropertyTestPreservesInvariants() {
        val rng = Random(50_050L)
        val ids = listOf("assistant", "m1", "m2", "m3", "m4")
        var state = SpatialHubManagersState(hubGeneration = 7L)

        repeat(200) { step ->
            val id = ids[rng.nextInt(ids.size)]
            state = when (rng.nextInt(6)) {
                0 -> {
                    val count = rng.nextInt(1, ids.size + 1)
                    val picked = ids.shuffled(rng).take(count)
                    val defaultId = picked.first()
                    val rows = picked.map { rowId ->
                        HubManager(
                            id = rowId,
                            name = "Mgr-$rowId-$step",
                            online = rng.nextBoolean(),
                            builtin = rowId == "assistant",
                            installing = if (rowId != defaultId && rng.nextInt(4) == 0) "2026-12-26T00:10:00Z" else null,
                        )
                    }
                    SpatialHubManagersReducer.applyRoster(state, 7L, ManagerRoster(rows, defaultId))
                }
                1 -> SpatialHubManagersReducer.applyCreated(
                    state,
                    7L,
                    ManagerCode(
                        code = "CODE-$step",
                        expiresAt = "2026-12-26T00:10:00Z",
                        manager = HubManager(id = id, name = "New-$step", installing = "2026-12-26T00:10:00Z"),
                    ),
                    requestedName = "New-$step",
                )
                2 -> SpatialHubManagersReducer.applyNewCode(
                    state,
                    7L,
                    id,
                    ManagerCode(code = "ROT-$step", expiresAt = "2026-12-26T00:20:00Z"),
                )
                3 -> SpatialHubManagersReducer.applyUpdated(
                    state,
                    7L,
                    HubManager(
                        id = id,
                        name = "Renamed-$step",
                        online = true,
                        builtin = id == "assistant",
                        isDefault = rng.nextInt(3) == 0,
                    ),
                )
                4 -> SpatialHubManagersReducer.applyDeleted(state, 7L, id)
                else -> SpatialHubManagersReducer.applyRestarted(
                    state,
                    7L,
                    id,
                    ManagerRestartResult(ok = true, manager = id, mode = "graceful"),
                )
            }

            // Invariant 1: unique manager IDs.
            assertEquals(state.managers.size, state.managers.map { it.id }.toSet().size)
            // Invariant 2: at most one manager flagged default.
            assertTrue(state.managers.count { it.isDefault } <= 1)
            // Invariant 3: state.toString() never leaks raw code strings.
            assertFalse(state.toString().contains("CODE-"))
            assertFalse(state.toString().contains("ROT-"))
            // Invariant 4: wrong-generation writes are ignored.
            assertEquals(state, SpatialHubManagersReducer.applyDeleted(state, 999L, state.managers.firstOrNull()?.id ?: "x"))
        }
    }
}
