package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentArchives
import persona.spacepro.state.SpatialAgentArchivesCoordinator
import persona.spacepro.state.SpatialAgentArchivesPolicy
import persona.spacepro.state.SpatialAgentArchivesReducer
import persona.spacepro.state.SpatialAgentArchivesState

class SpaceProWave56AgentArchivesTest {

    private class FakeAgentArchives : AgentArchives {
        override var supported: Boolean = true
        var listHandler: suspend (String?) -> List<Session> = {
            listOf(
                Session(machineId = "m1", sessionId = "s1", title = "Build Fix", archived = true, updatedAt = "2026-12-25T10:00:00Z"),
                Session(machineId = "m2", sessionId = "s2", title = "Docs Cleanup", archived = true, updatedAt = "2026-12-25T12:00:00Z"),
            )
        }
        var restoreHandler: suspend (SessionKey) -> Unit = {}

        override suspend fun list(): List<Session> = list(null)
        override suspend fun list(machineId: String?): List<Session> = listHandler(machineId)
        override suspend fun archive(key: SessionKey) {}
        override suspend fun restore(key: SessionKey) = restoreHandler(key)
    }

    @Test
    fun coordinatorSupportsFilterRestoreUnsupportedAndCommitFencing() = runBlocking {
        val fake = FakeAgentArchives()
        val coordinator = SpatialAgentArchivesCoordinator({ fake }, { 1L })

        coordinator.refresh()
        assertTrue(coordinator.state.value.loaded)
        assertEquals(listOf("s2", "s1"), coordinator.state.value.visibleSessions.map { it.sessionId })

        coordinator.setMachineFilter("m1")
        assertEquals(listOf("s1"), coordinator.state.value.visibleSessions.map { it.sessionId })
        coordinator.setMachineFilter(null)

        // Mid-restore refresh cannot resurrect restored session.
        val started = CompletableDeferred<Unit>()
        val gate = CompletableDeferred<Unit>()
        fake.listHandler = {
            started.complete(Unit)
            gate.await()
            listOf(Session(machineId = "m1", sessionId = "s1", title = "Ghost"))
        }
        val staleRefresh = async { coordinator.refresh() }
        started.await()
        assertTrue(coordinator.restore(SessionKey("m1", "s1")))
        gate.complete(Unit)
        staleRefresh.await()
        assertFalse(coordinator.state.value.sessions.any { it.sessionId == "s1" })
        assertFalse(coordinator.state.value.loading)

        fake.supported = false
        coordinator.refresh()
        assertFalse(coordinator.state.value.supported)

        // 404 on restore classifies as ERROR_REQUEST_FAILED, NOT ERROR_UNSUPPORTED.
        val (restoreKey, _) = SpatialAgentArchivesPolicy.mapFailure(
            persona.core.hub.HubFailure(persona.core.hub.HubError.Server, status = 404),
            fromList = false,
        )
        assertEquals(SpatialAgentArchivesPolicy.ERROR_REQUEST_FAILED, restoreKey)
    }

    @Test
    fun reducerDeduplicatesAndIsolatesGenerations() {
        var state = SpatialAgentArchivesState(hubGeneration = 5L)
        repeat(200) { step ->
            val rows = listOf(
                Session(machineId = "m", sessionId = "s-${step % 3}", title = "A"),
                Session(machineId = "m", sessionId = "s-${step % 3}", title = "Dup"),
            )
            state = SpatialAgentArchivesReducer.applyLoaded(state, 5L, rows, supported = true)
            assertEquals(1, state.sessions.size)
            assertEquals(state, SpatialAgentArchivesReducer.applyRestored(state, 999L, state.sessions.first().key))
        }
        assertFalse(SpatialAgentArchivesPolicy.redact("Cookie: sid=SECRET1; x=SECRET2").orEmpty().contains("SECRET2"))
    }
}
