package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.ChannelAccount
import persona.core.contracts.api.ChannelChange
import persona.core.contracts.api.ChannelDetail
import persona.core.contracts.api.ChannelManagement
import persona.core.contracts.api.ChannelSettingsMoved
import persona.core.contracts.api.ChannelsUnsupported
import persona.core.contracts.api.ExtensionMarketSettings
import persona.core.contracts.api.HubBackupEntriesResponse
import persona.core.contracts.api.HubBackupScopeResponse
import persona.core.contracts.api.HubChannel
import persona.core.contracts.api.HubOpsApi
import persona.core.contracts.api.HubUpdateBackup
import persona.core.contracts.api.HubUpdateStatus
import persona.spacepro.state.SpatialHubOpsBackupsCoordinator
import persona.spacepro.state.SpatialHubOpsBackupsPolicy
import persona.spacepro.state.SpatialHubOpsBackupsReducer
import persona.spacepro.state.SpatialHubOpsBackupsState
import kotlin.random.Random

class SpaceProWave53BackupsChannelsTest {

    private class FakeHubOpsApi : HubOpsApi {
        var listHandler: suspend () -> List<HubUpdateBackup> = {
            listOf(
                HubUpdateBackup(id = "b1", version = "1.0.0", build = 10, updatedAt = "2026-12-25T10:00:00Z"),
                HubUpdateBackup(id = "b2", version = "1.1.0", build = 11, updatedAt = "2026-12-25T12:00:00Z"),
            )
        }
        var scopeHandler: suspend (String?) -> HubBackupScopeResponse = { path ->
            HubBackupScopeResponse(path = path.orEmpty())
        }
        var entriesHandler: suspend (String, String?) -> HubBackupEntriesResponse = { id, path ->
            HubBackupEntriesResponse(path = path.orEmpty())
        }
        var applyHandler: suspend (String) -> HubUpdateStatus = { HubUpdateStatus() }
        var saveHandler: suspend (String?, Int?) -> HubUpdateStatus = { _, _ -> HubUpdateStatus() }

        override suspend fun listBackups(): List<HubUpdateBackup> = listHandler()
        override suspend fun backupScope(path: String?): HubBackupScopeResponse = scopeHandler(path)
        override suspend fun backupEntries(id: String, path: String?): HubBackupEntriesResponse = entriesHandler(id, path)
        override suspend fun applyBackup(id: String): HubUpdateStatus = applyHandler(id)
        override suspend fun saveBackupSettings(directory: String?, retain: Int?): HubUpdateStatus = saveHandler(directory, retain)
        override suspend fun getExtensionMarketSettings(manager: String): ExtensionMarketSettings = ExtensionMarketSettings()
        override suspend fun setExtensionMarketSettings(manager: String, settings: ExtensionMarketSettings): ExtensionMarketSettings = settings
    }

    private class FakeChannelManagement : ChannelManagement {
        override val available = kotlinx.coroutines.flow.flowOf(true)
        var lastChange: ChannelChange? = null
        var listHandler: suspend () -> List<HubChannel> = {
            listOf(
                HubChannel(
                    id = "feishu",
                    name = "Feishu",
                    installed = true,
                    enabled = true,
                    state = "connected",
                    revision = "rev-1",
                    bind = "qr",
                    account = ChannelAccount(id = "u1", name = "Owner"),
                ),
                HubChannel(
                    id = "ro",
                    name = "Static",
                    installed = true,
                    enabled = true,
                    state = "disabled",
                    readOnly = true,
                ),
            )
        }
        var updateHandler: suspend (String, ChannelChange) -> ChannelDetail = { id, change ->
            lastChange = change
            ChannelDetail(
                channel = HubChannel(
                    id = id,
                    name = "Feishu",
                    installed = true,
                    enabled = change.enabled ?: true,
                    state = if (change.enabled == false) "disabled" else "connected",
                    revision = "rev-2",
                    bind = "qr",
                    account = ChannelAccount(id = "u1", name = "Owner"),
                ),
            )
        }
        var unbindHandler: suspend (String) -> ChannelDetail = { id ->
            ChannelDetail(
                channel = HubChannel(id = id, name = "Feishu", installed = true, enabled = false, state = "not_connected"),
            )
        }
        var testHandler: suspend (String) -> Unit = {}

        override suspend fun channels(): List<HubChannel> = listHandler()
        override suspend fun channel(id: String): ChannelDetail = ChannelDetail(HubChannel(id = id))
        override suspend fun update(id: String, change: ChannelChange): ChannelDetail = updateHandler(id, change)
        override suspend fun bind(id: String, step: String?, values: Map<String, String>?) = throw UnsupportedOperationException()
        override suspend fun unbind(id: String): ChannelDetail = unbindHandler(id)
        override suspend fun test(id: String) = testHandler(id)
    }

    @Test
    fun policyValidationAndRedactionWork() {
        assertTrue(SpatialHubOpsBackupsPolicy.isValidRetain(null))
        assertTrue(SpatialHubOpsBackupsPolicy.isValidRetain(50))
        assertFalse(SpatialHubOpsBackupsPolicy.isValidRetain(0))
        assertFalse(SpatialHubOpsBackupsPolicy.isValidRetain(51))
        assertEquals("", SpatialHubOpsBackupsPolicy.normalizeBackupDirectory("   "))
        val leaked = "Authorization: Bearer SECRET999"
        assertFalse(SpatialHubOpsBackupsPolicy.redactMessage(leaked).orEmpty().contains("SECRET999"))
    }

    @Test
    fun coordinatorSupportsBackupsChannelsAndCommitFencing() = runBlocking {
        val ops = FakeHubOpsApi()
        val channels = FakeChannelManagement()
        val coordinator = SpatialHubOpsBackupsCoordinator({ ops }, { channels }, { 1L })

        coordinator.refresh()
        assertTrue(coordinator.state.value.loaded)
        assertEquals(listOf("b2", "b1"), coordinator.state.value.backups.map { it.id })
        assertEquals(listOf("feishu", "ro"), coordinator.state.value.channels.map { it.id })

        assertTrue(coordinator.inspectBackupEntries("b2", "config"))
        assertEquals("b2", coordinator.state.value.activeBackupId)

        assertTrue(coordinator.testChannel("feishu"))
        assertEquals("feishu", coordinator.state.value.lastTestedChannelId)

        assertFalse(coordinator.saveBackupSettings("/tmp/b", retain = 200))
        assertEquals(SpatialHubOpsBackupsPolicy.ERROR_INVALID_RETAIN, coordinator.state.value.errorKey)
        assertFalse(coordinator.saveBackupSettings("/tmp/bad\u0000dir", retain = 5))
        assertEquals(SpatialHubOpsBackupsPolicy.ERROR_INVALID_DIRECTORY, coordinator.state.value.errorKey)
        assertTrue(coordinator.saveBackupSettings("/tmp/b", retain = 5))
        assertEquals(5, coordinator.state.value.lastSavedRetain)
        assertTrue(
            SpatialHubOpsBackupsPolicy.canUnbind(
                HubChannel(id = "wx", bind = "qr", state = "connected", account = null, readOnly = false),
            ),
        )
        ops.applyHandler = { HubUpdateStatus(state = "applying_backup") }
        assertTrue(coordinator.applyBackup("b1"))
        assertEquals("b1", coordinator.state.value.restoreInProgressBackupId)
        assertTrue(SpatialHubOpsBackupsPolicy.busyApplyBackup("b1") in coordinator.state.value.busyKeys)
        coordinator.onHubUpdateStatus(HubUpdateStatus(state = "updated"))
        assertEquals(null, coordinator.state.value.restoreInProgressBackupId)
        assertFalse(SpatialHubOpsBackupsPolicy.busyApplyBackup("b1") in coordinator.state.value.busyKeys)
        ops.applyHandler = { HubUpdateStatus(state = "idle") }

        assertTrue(coordinator.setChannelEnabled("feishu", false))
        assertEquals("rev-1", channels.lastChange?.expectedRevision)
        assertFalse(coordinator.state.value.channels.first { it.id == "feishu" }.enabled)

        // Read-only channel rejected before network call.
        assertFalse(coordinator.setChannelEnabled("ro", false))
        assertEquals(SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_READ_ONLY, coordinator.state.value.errorKey)

        // Optimistic concurrency conflict surfaced cleanly.
        channels.updateHandler = { _, _ -> throw ChannelSettingsMoved("moved", currentRevision = "rev-9") }
        assertFalse(coordinator.setChannelEnabled("feishu", true))
        assertEquals(SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_CONFLICT, coordinator.state.value.errorKey)

        assertTrue(coordinator.unbindChannel("feishu"))
        // After unbind, channel is not connected so testChannel refuses before hitting Hub.
        assertFalse(coordinator.testChannel("feishu"))
        assertEquals(SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_UNAVAILABLE, coordinator.state.value.errorKey)

        // Mid-mutation refresh cannot overwrite committed applyBackup.
        val started = CompletableDeferred<Unit>()
        val gate = CompletableDeferred<Unit>()
        ops.listHandler = {
            started.complete(Unit)
            gate.await()
            listOf(HubUpdateBackup(id = "stale", version = "0.1", build = 1))
        }
        val staleRefresh = async { coordinator.refresh() }
        started.await()
        assertTrue(coordinator.applyBackup("b2"))
        gate.complete(Unit)
        staleRefresh.await()
        assertFalse(coordinator.state.value.backups.any { it.id == "stale" })
        assertFalse(coordinator.state.value.loading)

        // ChannelsUnsupported degrades channels only without failing backups.
        ops.listHandler = { listOf(HubUpdateBackup(id = "b9", version = "2.0", build = 20)) }
        channels.listHandler = { throw ChannelsUnsupported() }
        coordinator.refresh()
        assertFalse(coordinator.state.value.channelsSupported)
        assertEquals(listOf("b9"), coordinator.state.value.backups.map { it.id })
    }

    @Test
    fun seededReducerPropertyTestMaintainsUniqueIdsAndGenerationIsolation() {
        val rng = Random(53_053L)
        var state = SpatialHubOpsBackupsState(hubGeneration = 4L)
        repeat(200) { step ->
            val backups = (0..step % 5).map { i ->
                HubUpdateBackup(id = "b$i", version = "1.$i", build = i.toLong(), updatedAt = "2026-12-25T0$i:00:00Z")
            }
            val channels = (0..step % 4).map { i ->
                HubChannel(id = "c$i", name = "Ch $i", state = if (rng.nextBoolean()) "connected" else "disabled")
            }
            state = SpatialHubOpsBackupsReducer.applyLoaded(state, 4L, backups, channels, true)
            assertEquals(state.backups.size, state.backups.map { it.id }.toSet().size)
            assertEquals(state.channels.size, state.channels.map { it.id }.toSet().size)
            assertEquals(state, SpatialHubOpsBackupsReducer.applyLoaded(state, 999L, emptyList(), emptyList(), false))
        }
    }
}
