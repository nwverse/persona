package persona.spacepro

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.CollabCreate
import persona.core.contracts.api.CollabDetail
import persona.core.contracts.api.CollabSettings
import persona.core.contracts.api.CollabTransport
import persona.core.contracts.generated.CollabGroup
import persona.core.contracts.generated.ExtensionMessagingConversation
import persona.core.contracts.generated.ExtensionMessagingConversationPage
import persona.core.contracts.generated.ExtensionMessagingOutgoing
import persona.core.contracts.generated.ExtensionMessagingSendReceipt
import persona.core.contracts.generated.ExtensionMessagingSources
import persona.core.contracts.generated.GroupID
import persona.core.contracts.generated.GroupRun
import persona.core.contracts.generated.GroupRunID
import persona.core.contracts.generated.GroupRunStatus
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.SpatialCollabCoordinator
import persona.spacepro.state.SpatialCollabPolicy
import persona.spacepro.state.SpatialCollabReducer
import persona.spacepro.state.SpatialCollabState

class SpaceProWave57CollabTest {

    private class FakeCollabTransport : CollabTransport {
        var settingsValue = CollabSettings(enabled = true, writable = true)
        var settingsHandler: suspend () -> CollabSettings = { settingsValue }
        var setEnabledHandler: suspend (Boolean) -> CollabSettings = { enabled ->
            settingsValue = settingsValue.copy(enabled = enabled)
            settingsValue
        }
        var conversationsHandler: suspend () -> ExtensionMessagingConversationPage = {
            ExtensionMessagingConversationPage(
                conversations = listOf(ExtensionMessagingConversation(id = "g1", name = "Architecture")),
            )
        }
        var detailHandler: suspend (GroupID) -> CollabDetail = { gid ->
            CollabDetail(
                group = CollabGroup(id = gid, name = "Architecture"),
                members = emptyList(),
                messages = emptyList(),
                activeRun = null,
            )
        }
        var roundtableHandler: suspend (GroupID, String) -> GroupRun = { gid, topic ->
            GroupRun(id = GroupRunID("r1"), groupId = gid, topic = topic, status = GroupRunStatus.Running, currentRound = 1)
        }
        var stopHandler: suspend (GroupID, GroupRunID) -> GroupRun = { gid, rid ->
            GroupRun(id = rid, groupId = gid, status = GroupRunStatus.Stopped, currentRound = 1)
        }

        override suspend fun settings() = settingsHandler()
        override suspend fun setEnabled(enabled: Boolean) = setEnabledHandler(enabled)
        override suspend fun sources() = ExtensionMessagingSources()
        override suspend fun conversations(cursor: String?) = conversationsHandler()
        override suspend fun create(input: CollabCreate) = detailHandler(GroupID("new"))
        override suspend fun detail(group: GroupID) = detailHandler(group)
        override suspend fun send(group: GroupID, message: ExtensionMessagingOutgoing) = ExtensionMessagingSendReceipt()
        override suspend fun markRead(group: GroupID, position: Long) {}
        override suspend fun roundtable(group: GroupID, topic: String) = roundtableHandler(group, topic)
        override suspend fun stop(group: GroupID, run: GroupRunID) = stopHandler(group, run)
    }

    @Test
    fun coordinatorSupportsRoundtableStopDisabledUnsupportedAndCommitFencing() = runBlocking {
        val fake = FakeCollabTransport()
        val coordinator = SpatialCollabCoordinator({ fake }, { 1L })

        coordinator.refresh()
        assertTrue(coordinator.state.value.loaded)
        assertEquals(listOf("g1"), coordinator.state.value.conversations.map { it.id })

        assertTrue(coordinator.openGroup(GroupID("g1")))
        assertFalse(coordinator.startRoundtable(GroupID("g1"), "\u0007Review API"))
        assertEquals(SpatialCollabPolicy.ERROR_INVALID_TOPIC, coordinator.state.value.errorKey)
        assertFalse(coordinator.startRoundtable(GroupID("g1"), "Review\u0007API"))
        assertEquals(SpatialCollabPolicy.ERROR_INVALID_TOPIC, coordinator.state.value.errorKey)

        assertTrue(coordinator.startRoundtable(GroupID("g1"), "Review API"))
        assertEquals(GroupRunStatus.Running, coordinator.state.value.activeRun?.status)

        // Mid-stop refresh cannot overwrite stopped state.
        val started = CompletableDeferred<Unit>()
        val gate = CompletableDeferred<Unit>()
        fake.conversationsHandler = {
            started.complete(Unit)
            gate.await()
            ExtensionMessagingConversationPage(conversations = listOf(ExtensionMessagingConversation(id = "stale", name = "Stale")))
        }
        val staleRefresh = async { coordinator.refresh() }
        started.await()
        assertTrue(coordinator.stopRun(GroupID("g1"), GroupRunID("r1")))
        gate.complete(Unit)
        staleRefresh.await()
        assertNull(coordinator.state.value.activeRun)
        assertFalse(coordinator.state.value.loading)

        // Domain 404 codes (collab_off / no_manager) do not flip supported to false.
        fake.conversationsHandler = { throw HubFailure(HubError.Server, status = 404, code = "collab_off") }
        coordinator.refresh()
        assertTrue(coordinator.state.value.supported)
        assertFalse(coordinator.state.value.isEnabled)

        fake.settingsHandler = { throw HubFailure(HubError.Server, status = 404, code = "no_manager") }
        coordinator.refresh()
        assertTrue(coordinator.state.value.supported)
        assertEquals(SpatialCollabPolicy.ERROR_REQUEST_FAILED, coordinator.state.value.errorKey)

        // Route-level 404 on settings degrades to unsupported and clears stale state.
        fake.settingsHandler = { throw HubFailure(HubError.Server, status = 404) }
        coordinator.refresh()
        assertFalse(coordinator.state.value.supported)
        assertNull(coordinator.state.value.settings)
        assertTrue(coordinator.state.value.conversations.isEmpty())
        assertNull(coordinator.state.value.activeDetail)
    }

    @Test
    fun coordinatorFencesSetEnabledReloadCancellationOpenGroupAndReadOnly() = runBlocking {
        val fake = FakeCollabTransport()
        val coordinator = SpatialCollabCoordinator({ fake }, { 1L })
        coordinator.refresh()
        assertTrue(coordinator.state.value.isEnabled)

        // Concurrent refresh during setEnabled(false) must neither drop settings commit nor overwrite it.
        val writeStarted = CompletableDeferred<Unit>()
        val writeGate = CompletableDeferred<Unit>()
        val refreshStarted = CompletableDeferred<Unit>()
        val refreshGate = CompletableDeferred<Unit>()
        fake.setEnabledHandler = { enabled ->
            writeStarted.complete(Unit)
            writeGate.await()
            fake.settingsValue = fake.settingsValue.copy(enabled = enabled)
            fake.settingsValue
        }
        fake.settingsHandler = {
            refreshStarted.complete(Unit)
            refreshGate.await()
            CollabSettings(enabled = true, writable = true)
        }
        val toggleJob = async { coordinator.setEnabled(false) }
        writeStarted.await()
        val staleRefresh = async { coordinator.refresh() }
        refreshStarted.await()
        writeGate.complete(Unit)
        assertTrue(toggleJob.await())
        refreshGate.complete(Unit)
        staleRefresh.await()
        assertFalse(coordinator.state.value.isEnabled)
        assertTrue(coordinator.state.value.conversations.isEmpty())

        // Reset handlers and verify CancellationException propagates during setEnabled(true) follow-up reload.
        fake.settingsHandler = { fake.settingsValue }
        fake.setEnabledHandler = { enabled ->
            fake.settingsValue = fake.settingsValue.copy(enabled = enabled)
            fake.settingsValue
        }
        val reloadStarted = CompletableDeferred<Unit>()
        val reloadGate = CompletableDeferred<Unit>()
        fake.conversationsHandler = {
            reloadStarted.complete(Unit)
            reloadGate.await()
            ExtensionMessagingConversationPage()
        }
        var caughtCancel = false
        val cancelJob = launch {
            try {
                coordinator.setEnabled(true)
            } catch (_: CancellationException) {
                caughtCancel = true
            }
        }
        reloadStarted.await()
        cancelJob.cancel()
        cancelJob.join()
        assertTrue(caughtCancel)
        assertTrue(coordinator.state.value.busyKeys.isEmpty())
        assertTrue(coordinator.state.value.isEnabled)

        // In-flight openGroup racing with setEnabled(false) cannot resurrect activeDetail.
        val detailStarted = CompletableDeferred<Unit>()
        val detailGate = CompletableDeferred<Unit>()
        fake.detailHandler = { gid ->
            detailStarted.complete(Unit)
            detailGate.await()
            CollabDetail(group = CollabGroup(id = gid, name = "Stale"), members = emptyList(), messages = emptyList(), activeRun = null)
        }
        val openJob = async { coordinator.openGroup(GroupID("g1")) }
        detailStarted.await()
        assertTrue(coordinator.setEnabled(false))
        detailGate.complete(Unit)
        assertFalse(openJob.await())
        assertNull(coordinator.state.value.activeDetail)

        // Read-only settings block startRoundtable and stopRun, and wire 403 maps to ERROR_READ_ONLY.
        fake.settingsValue = CollabSettings(enabled = true, writable = false)
        fake.conversationsHandler = { ExtensionMessagingConversationPage() }
        coordinator.refresh()
        assertFalse(coordinator.startRoundtable(GroupID("g1"), "Valid topic"))
        assertEquals(SpatialCollabPolicy.ERROR_READ_ONLY, coordinator.state.value.errorKey)
        assertFalse(coordinator.stopRun(GroupID("g1"), GroupRunID("r1")))
        assertEquals(SpatialCollabPolicy.ERROR_READ_ONLY, coordinator.state.value.errorKey)
        val (wireKey, _) = SpatialCollabPolicy.mapFailure(
            HubFailure(HubError.Server, status = 403, code = "messaging_write_needs_device"),
        )
        assertEquals(SpatialCollabPolicy.ERROR_READ_ONLY, wireKey)
    }

    @Test
    fun reducerDeduplicatesAndIsolatesGenerations() {
        var state = SpatialCollabState(hubGeneration = 3L)
        repeat(100) { step ->
            val convs = listOf(
                ExtensionMessagingConversation(id = "g-${step % 2}", name = "A"),
                ExtensionMessagingConversation(id = "g-${step % 2}", name = "Dup"),
            )
            state = SpatialCollabReducer.applyLoaded(state, 3L, CollabSettings(true, true), convs)
            assertEquals(1, state.conversations.size)
            assertEquals(state, SpatialCollabReducer.applyError(state, 999L, "err", null))
        }
        assertFalse(SpatialCollabPolicy.redact("Cookie: sid=SECRET1; k=SECRET2").orEmpty().contains("SECRET2"))
    }
}
