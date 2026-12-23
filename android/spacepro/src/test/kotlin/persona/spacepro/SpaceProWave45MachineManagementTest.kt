package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Machine
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HerdrState
import persona.core.contracts.api.LauncherHealth
import persona.core.contracts.api.LauncherQuota
import persona.core.contracts.api.LauncherQuotaAnswer
import persona.core.contracts.api.MachineRemoveResult
import persona.core.contracts.api.QuotaPool
import persona.core.contracts.api.QuotaUsage
import persona.core.contracts.api.QuotaWindow
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.RemoteScreenTarget
import persona.spacepro.state.SpatialDeployPhase
import persona.spacepro.state.SpatialLauncherHealthCategory
import persona.spacepro.state.SpatialMachineErrorKind
import persona.spacepro.state.SpatialMachineManagementCoordinator
import persona.spacepro.state.SpatialMachineManagementModel
import persona.spacepro.state.SpatialMachineManagementState
import persona.spacepro.state.SpatialMachineManagementWire
import persona.spacepro.state.SpatialMachineNoticeKind
import persona.spacepro.state.SpatialMachineRenameValidation
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicInteger

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave45MachineManagementTest {

    private fun testMachine(
        id: String,
        name: String = "",
        online: Boolean = true,
        os: String = "darwin",
        deploying: Boolean = false,
        deployPhase: String? = null,
        canDeploy: Boolean? = true,
    ): Machine = Machine(
        id = id,
        name = name,
        online = online,
        os = os,
        deploying = deploying,
        deployPhase = deployPhase,
        canDeploy = canDeploy,
    )

    private class FakeWire : SpatialMachineManagementWire {
        val reconnectCalls = CopyOnWriteArrayList<String>()
        val deployCalls = CopyOnWriteArrayList<String>()
        val renameCalls = CopyOnWriteArrayList<Pair<String, String>>()
        val removeCalls = CopyOnWriteArrayList<String>()
        val herdrCalls = CopyOnWriteArrayList<String>()
        val startHerdrCalls = CopyOnWriteArrayList<String>()
        val launchersCalls = CopyOnWriteArrayList<String>()
        val launcherQuotaCalls = CopyOnWriteArrayList<Triple<String, String, Boolean>>()
        val gatewayQuotasCallCount = AtomicInteger(0)

        var reconnectHandler: suspend (String) -> Unit = {}
        var deployHandler: suspend (String) -> Unit = {}
        var renameHandler: suspend (String, String) -> String = { _, name -> name }
        var removeHandler: suspend (String) -> MachineRemoveResult = { MachineRemoveResult(restartRequired = false) }
        var herdrHandler: suspend (String) -> HerdrState = { HerdrState(autostart = true, running = true, known = true) }
        var startHerdrHandler: suspend (String) -> HerdrState = { HerdrState(autostart = true, running = true, known = true) }
        var launchersHandler: suspend (String) -> List<AgentLauncher> = { emptyList() }
        var launcherQuotaHandler: suspend (String, String, Boolean) -> LauncherQuotaAnswer = { m, _, _ ->
            LauncherQuotaAnswer(machine = m, quota = LauncherQuota(gateway = "gw-1"))
        }
        var gatewayQuotasHandler: suspend () -> List<LauncherQuotaAnswer> = { emptyList() }

        override suspend fun reconnect(machineId: String) {
            reconnectCalls += machineId
            reconnectHandler(machineId)
        }

        override suspend fun deploy(machineId: String) {
            deployCalls += machineId
            deployHandler(machineId)
        }

        override suspend fun rename(machineId: String, name: String): String {
            renameCalls += machineId to name
            return renameHandler(machineId, name)
        }

        override suspend fun remove(machineId: String): MachineRemoveResult {
            removeCalls += machineId
            return removeHandler(machineId)
        }

        override suspend fun herdr(machineId: String): HerdrState {
            herdrCalls += machineId
            return herdrHandler(machineId)
        }

        override suspend fun startHerdr(machineId: String): HerdrState {
            startHerdrCalls += machineId
            return startHerdrHandler(machineId)
        }

        override suspend fun launchers(machineId: String): List<AgentLauncher> {
            launchersCalls += machineId
            return launchersHandler(machineId)
        }

        override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean): LauncherQuotaAnswer {
            launcherQuotaCalls += Triple(machineId, name, refresh)
            return launcherQuotaHandler(machineId, name, refresh)
        }

        override suspend fun gatewayQuotas(): List<LauncherQuotaAnswer> {
            gatewayQuotasCallCount.incrementAndGet()
            return gatewayQuotasHandler()
        }
    }

    private class Harness(
        initialState: SpatialUiState,
    ) {
        val lock = Any()
        val state = MutableStateFlow(initialState)
        val scope = TestScope(StandardTestDispatcher())
        var gen: Long = initialState.machineManagement.hubGeneration.coerceAtLeast(1L)
        var machinesEventSeq: Long = 0L
        val machinesChangedGens = CopyOnWriteArrayList<Long>()
        val wire = FakeWire()

        val coordinator = SpatialMachineManagementCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { gen },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            currentMachinesEventSeqLocked = { machinesEventSeq },
            onReconcileMachinesLocked = { cur, nextMachines ->
                val byId = nextMachines.associateBy { it.id }
                cur.copy(
                    machines = nextMachines,
                    remoteScreenTargets = cur.remoteScreenTargets.mapNotNull { (id, target) ->
                        val row = byId[id] ?: return@mapNotNull null
                        id to target.copy(machineName = row.displayName)
                    }.toMap(),
                    activeRemoteScreenMachineId = cur.activeRemoteScreenMachineId?.takeIf { byId[it]?.online == true },
                )
            },
            onMachinesChanged = { g -> machinesChangedGens += g },
        ).apply {
            wireOverride = wire
        }
    }

    @Test
    fun modelHelpers_validateFeatureGatesRenameLimitsFormattingAndRedaction() {
        // Feature gates: Demo enables both; Live requires explicit hello feature flags.
        assertTrue(SpatialMachineManagementModel.canRename(isDemo = true, hubFeatures = emptySet()))
        assertTrue(SpatialMachineManagementModel.canRemove(isDemo = true, hubFeatures = emptySet()))
        assertFalse(SpatialMachineManagementModel.canRename(isDemo = false, hubFeatures = emptySet()))
        assertFalse(SpatialMachineManagementModel.canRemove(isDemo = false, hubFeatures = setOf("machine_rename")))
        assertTrue(SpatialMachineManagementModel.canRename(isDemo = false, hubFeatures = setOf("machine_rename")))
        assertTrue(SpatialMachineManagementModel.canRemove(isDemo = false, hubFeatures = setOf("machine_remove")))

        // Rename validation: empty resets to ID, single line, no control chars, <= 40 Unicode code points.
        assertEquals(SpatialMachineRenameValidation.Valid(""), SpatialMachineManagementModel.validateRenameInput("   "))
        assertEquals(SpatialMachineRenameValidation.Valid("Studio Mac"), SpatialMachineManagementModel.validateRenameInput("  Studio Mac  "))
        assertEquals(SpatialMachineRenameValidation.Invalid, SpatialMachineManagementModel.validateRenameInput("Line1\nLine2"))
        assertEquals(SpatialMachineRenameValidation.Invalid, SpatialMachineManagementModel.validateRenameInput("Line1\rLine2"))
        assertEquals(SpatialMachineRenameValidation.Invalid, SpatialMachineManagementModel.validateRenameInput("Bad\u0007Bell"))
        // 40 emoji code points (each is a UTF-16 surrogate pair = 80 chars, still 40 code points -> valid).
        val fortyEmoji = "\uD83D\uDE80".repeat(40)
        assertEquals(40, SpatialMachineManagementModel.codePointLength(fortyEmoji))
        assertEquals(SpatialMachineRenameValidation.Valid(fortyEmoji), SpatialMachineManagementModel.validateRenameInput(fortyEmoji))
        assertEquals(SpatialMachineRenameValidation.Invalid, SpatialMachineManagementModel.validateRenameInput(fortyEmoji + "x"))

        // Deploy capability & phases.
        assertTrue(SpatialMachineManagementModel.canTriggerDeploy(testMachine("m1", canDeploy = true), localDeploying = false))
        assertFalse(SpatialMachineManagementModel.canTriggerDeploy(testMachine("m1", canDeploy = false), localDeploying = false))
        assertFalse(SpatialMachineManagementModel.canTriggerDeploy(testMachine("m1", deploying = true), localDeploying = false))
        assertFalse(SpatialMachineManagementModel.canTriggerDeploy(testMachine("m1"), localDeploying = true))
        assertEquals(SpatialDeployPhase.WaitingIdle, SpatialMachineManagementModel.deployPhaseOf("waiting_idle"))
        assertEquals(SpatialDeployPhase.Transferring, SpatialMachineManagementModel.deployPhaseOf("TRANSFERRING"))
        assertEquals(SpatialDeployPhase.Restarting, SpatialMachineManagementModel.deployPhaseOf("restarting"))
        assertEquals(SpatialDeployPhase.Confirming, SpatialMachineManagementModel.deployPhaseOf("confirming"))
        assertEquals(SpatialDeployPhase.Unknown, SpatialMachineManagementModel.deployPhaseOf("other"))

        // Launcher health categorization.
        assertEquals(SpatialLauncherHealthCategory.Ok, SpatialMachineManagementModel.launcherHealthCategory(LauncherHealth(state = "ok")))
        assertEquals(SpatialLauncherHealthCategory.Warning, SpatialMachineManagementModel.launcherHealthCategory(LauncherHealth(state = "degraded")))
        assertEquals(SpatialLauncherHealthCategory.Error, SpatialMachineManagementModel.launcherHealthCategory(LauncherHealth(state = "blocked")))
        assertEquals(SpatialLauncherHealthCategory.Unknown, SpatialMachineManagementModel.launcherHealthCategory(null))

        // Quota ratio & formatting.
        assertEquals(0.42f, SpatialMachineManagementModel.quotaRatio(QuotaWindow(usedRatio = 0.42))!!, 0.001f)
        assertEquals(0.5f, SpatialMachineManagementModel.quotaRatio(QuotaWindow(used = 50.0, limit = 100.0))!!, 0.001f)
        assertEquals(1.0f, SpatialMachineManagementModel.quotaRatio(QuotaWindow(used = 150.0, limit = 100.0))!!, 0.001f)
        assertNull(SpatialMachineManagementModel.quotaRatio(QuotaWindow(usedRatio = Double.NaN, used = Double.POSITIVE_INFINITY, limit = 0.0)))
        assertEquals("$12.50 / $100.00", SpatialMachineManagementModel.formatQuotaWindowAmount(QuotaWindow(used = 12.5, limit = 100.0, unit = "usd")))
        assertEquals("34% / 100%", SpatialMachineManagementModel.formatQuotaWindowAmount(QuotaWindow(used = 34.0, limit = 100.0, unit = "percent")))
        assertEquals("1.4M / 5.0M", SpatialMachineManagementModel.formatQuotaWindowAmount(QuotaWindow(used = 1_400_000.0, limit = 5_000_000.0, unit = "tokens")))
        assertEquals("64 / 200 req", SpatialMachineManagementModel.formatQuotaWindowAmount(QuotaWindow(used = 64.0, limit = 200.0, unit = "requests")))
        assertEquals("61%", SpatialMachineManagementModel.formatQuotaWindowAmount(QuotaWindow(usedRatio = 0.61)))

        // Error classification & unsupported detection.
        assertTrue(SpatialMachineManagementModel.isUnsupportedRoute(UnsupportedOperationException()))
        assertTrue(SpatialMachineManagementModel.isUnsupportedRoute(HubFailure(HubError.Server, status = 404)))
        assertTrue(SpatialMachineManagementModel.isUnsupportedRoute(HubFailure(HubError.Server, status = 501)))
        assertFalse(SpatialMachineManagementModel.isUnsupportedRoute(HubFailure(HubError.Server, status = 500)))
        assertEquals(
            SpatialMachineErrorKind.InvalidName,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 400, code = "invalid_name")).first,
        )
        assertEquals(
            SpatialMachineErrorKind.Forbidden,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 403, code = "forbidden")).first,
        )
        assertEquals(
            SpatialMachineErrorKind.DefaultMachine,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 409, code = "default_machine")).first,
        )
        assertEquals(
            SpatialMachineErrorKind.LinkSwitchInProgress,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 409, code = "link_switch_in_progress")).first,
        )
        assertEquals(
            SpatialMachineErrorKind.Offline,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 503, code = "member_unreachable")).first,
        )
        assertEquals(
            SpatialMachineErrorKind.NotFound,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 404), treat404AsNotFound = true).first,
        )
        assertEquals(
            SpatialMachineErrorKind.Unsupported,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 404), treat404AsNotFound = false).first,
        )

        // Secret and synthetic private host redaction (built dynamically to keep test fixtures free of literal private IPs).
        val syntheticPrivateHost = listOf("10", "0", "0", "1").joinToString(".")
        val leaked = "Failed against $syntheticPrivateHost with Bearer eyJhbGciOiJIUzI1NiJ9 and sk-secret12345678\nstack trace"
        val redacted = SpatialMachineManagementModel.redactErrorText(leaked)!!
        assertFalse(redacted.contains(syntheticPrivateHost))
        assertFalse(redacted.contains("eyJhbGciOiJIUzI1NiJ9"))
        assertFalse(redacted.contains("sk-secret12345678"))
        assertFalse(redacted.contains("\n"))
        assertTrue(redacted.contains("[private-host]"))
        assertTrue(redacted.contains("[redacted]"))
    }

    @Test
    fun liveRuntime_herdrStartSupersedesLaggingReadAndLaunchersRefreshPrunesOrphanQuotas() = runBlocking {
        val m1 = testMachine("m1", name = "Studio", online = true)
        val m2 = testMachine("m2", name = "Offline Box", online = false)
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1, m2),
                machineManagement = SpatialMachineManagementState(hubGeneration = 1L),
            ),
        )

        // Start a slow GET /herdr that would return running=false, then supersede it with startHerdr returning running=true.
        val slowHerdrGate = CompletableDeferred<Unit>()
        h.wire.herdrHandler = {
            slowHerdrGate.await()
            HerdrState(autostart = true, running = false, known = true)
        }
        h.wire.startHerdrHandler = { HerdrState(autostart = true, running = true, known = true) }
        h.wire.launchersHandler = {
            listOf(
                AgentLauncher(name = "claude", displayName = "Claude"),
                AgentLauncher(name = "codex", displayName = "Codex"),
            )
        }
        h.wire.launcherQuotaHandler = { mid, name, _ ->
            LauncherQuotaAnswer(machine = mid, quota = LauncherQuota(gateway = "gw-$name"))
        }

        h.coordinator.loadMachineRuntime("m1", forceRefresh = true, expectedHubGen = 1L)
        h.coordinator.startHerdr("m1", expectedHubGen = 1L)
        slowHerdrGate.complete(Unit)
        h.coordinator.awaitActiveJobsForTest()

        val detailAfterStart = h.state.value.machineManagement.forMachine("m1")
        assertEquals(true, detailAfterStart.herdr?.running)
        assertEquals(SpatialMachineNoticeKind.HerdrStarted, detailAfterStart.feedback?.noticeKind)
        assertEquals(2, detailAfterStart.launchers.size)

        // Inspect quota for both launchers, then refresh launchers where "codex" disappeared -> codex quota must prune!
        h.coordinator.loadLauncherQuota("m1", "claude", forceRefresh = false, expectedHubGen = 1L)
        h.coordinator.loadLauncherQuota("m1", "codex", forceRefresh = false, expectedHubGen = 1L)
        h.coordinator.awaitActiveJobsForTest()
        assertEquals(setOf("claude", "codex"), h.state.value.machineManagement.forMachine("m1").quotaByLauncher.keys)

        h.wire.launchersHandler = { listOf(AgentLauncher(name = "claude", displayName = "Claude")) }
        h.coordinator.loadLaunchers("m1", forceRefresh = true, expectedHubGen = 1L)
        h.coordinator.awaitActiveJobsForTest()
        assertEquals(setOf("claude"), h.state.value.machineManagement.forMachine("m1").quotaByLauncher.keys)

        // Starting herdr on an offline computer fails fast locally without hitting wire.
        val startCallsBefore = h.wire.startHerdrCalls.size
        h.coordinator.startHerdr("m2", expectedHubGen = 1L)
        assertEquals(startCallsBefore, h.wire.startHerdrCalls.size)
        assertEquals(SpatialMachineErrorKind.Offline, h.state.value.machineManagement.forMachine("m2").feedback?.errorKind)
    }

    @Test
    fun liveGatewayQuotas_autoLoadOnExpandAndHandleUnsupported404() = runBlocking {
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(testMachine("m1", name = "Studio")),
                machineManagement = SpatialMachineManagementState(hubGeneration = 3L),
            ),
        )
        h.wire.gatewayQuotasHandler = {
            listOf(LauncherQuotaAnswer(machine = "m1", quota = LauncherQuota(gateway = "anthropic")))
        }

        h.coordinator.toggleGatewayQuotas(expectedHubGen = 3L)
        h.coordinator.awaitActiveJobsForTest()
        assertTrue(h.state.value.machineManagement.gatewayQuotas.expanded)
        assertTrue(h.state.value.machineManagement.gatewayQuotas.loaded)
        assertEquals(1, h.state.value.machineManagement.gatewayQuotas.gateways.size)
        assertEquals(1, h.wire.gatewayQuotasCallCount.get())

        // Collapse & re-expand uses cache without firing an extra request.
        h.coordinator.toggleGatewayQuotas(expectedHubGen = 3L)
        h.coordinator.toggleGatewayQuotas(expectedHubGen = 3L)
        h.coordinator.awaitActiveJobsForTest()
        assertEquals(1, h.wire.gatewayQuotasCallCount.get())

        // Explicit refresh hits wire and classifies 404 as unsupported without error text.
        h.wire.gatewayQuotasHandler = { throw HubFailure(HubError.Server, status = 404) }
        h.coordinator.refreshGatewayQuotas(forceRefresh = true, expectedHubGen = 3L)
        h.coordinator.awaitActiveJobsForTest()
        assertTrue(h.state.value.machineManagement.gatewayQuotas.unsupported)
        assertNull(h.state.value.machineManagement.gatewayQuotas.error)
    }

    @Test
    fun liveRename_enforcesFeatureGateValidationAndMachinesEventSeqFencing() = runBlocking {
        val m1 = testMachine("m1", name = "Old Studio")
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1),
                remoteScreenTargets = mapOf(
                    "m1" to RemoteScreenTarget(machineId = "m1", machineName = "Old Studio", os = null),
                ),
                hubFeatures = emptySet(),
                machineManagement = SpatialMachineManagementState(hubGeneration = 2L),
            ),
        )

        // Blocked without machine_rename feature flag.
        h.coordinator.openRename("m1", expectedHubGen = 2L)
        assertNull(h.state.value.machineManagement.renameDraft)

        // Enable feature flag -> invalid multiline name stays inline without hitting wire.
        h.state.value = h.state.value.copy(hubFeatures = setOf("machine_rename"))
        h.coordinator.openRename("m1", expectedHubGen = 2L)
        h.coordinator.updateRenameDraft("m1", "Line1\nLine2", expectedHubGen = 2L)
        h.coordinator.submitRename("m1", expectedHubGen = 2L)
        assertEquals(SpatialMachineErrorKind.InvalidName, h.state.value.machineManagement.renameDraft?.errorKind)
        assertTrue(h.wire.renameCalls.isEmpty())

        // Valid rename with unchanged machinesEventSeq optimistically updates machine + remoteScreenTarget.
        h.wire.renameHandler = { _, name -> name }
        h.coordinator.updateRenameDraft("m1", "  New Studio  ", expectedHubGen = 2L)
        h.coordinator.submitRename("m1", expectedHubGen = 2L)
        h.coordinator.awaitActiveJobsForTest()
        assertNull(h.state.value.machineManagement.renameDraft)
        assertEquals("New Studio", h.state.value.machines.first().name)
        assertEquals("New Studio", h.state.value.remoteScreenTargets["m1"]?.machineName)
        assertEquals(listOf(2L), h.machinesChangedGens)

        // If a newer MachinesEvent arrives while PUT /name is in flight, optimistic write is skipped!
        val renameGate = CompletableDeferred<Unit>()
        h.wire.renameHandler = { _, name ->
            renameGate.await()
            name
        }
        h.coordinator.openRename("m1", expectedHubGen = 2L)
        h.coordinator.submitRename("m1", overrideName = "Stale Local Name", expectedHubGen = 2L)
        synchronized(h.lock) {
            h.machinesEventSeq += 1L
            h.state.value = h.state.value.copy(machines = listOf(m1.copy(name = "Authoritative Server Name")))
        }
        renameGate.complete(Unit)
        h.coordinator.awaitActiveJobsForTest()
        assertEquals("Authoritative Server Name", h.state.value.machines.first().name)
    }

    @Test
    fun liveRemove_enforcesMonotonicConfirmTokenRestartRequiredAndEvictionFencing() = runBlocking {
        val m1 = testMachine("m1", name = "Hub Host")
        val m2 = testMachine("m2", name = "Worker Mac")
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1, m2),
                selectedMachineFilterId = "m2",
                activeRemoteScreenMachineId = "m2",
                remoteScreenTargets = mapOf(
                    "m1" to RemoteScreenTarget(machineId = "m1", machineName = "Hub Host", os = null),
                    "m2" to RemoteScreenTarget(machineId = "m2", machineName = "Worker Mac", os = null),
                ),
                hubFeatures = setOf("machine_remove", "machine_rename"),
                machineManagement = SpatialMachineManagementState(hubGeneration = 5L),
            ),
        )

        // Open confirm, capture token, close (or open rename) -> old token MUST be rejected!
        h.coordinator.openRemoveConfirm("m1", expectedHubGen = 5L)
        val staleToken = h.state.value.machineManagement.removePrompt!!.confirmToken
        h.coordinator.openRename("m1", expectedHubGen = 5L)
        h.coordinator.openRemoveConfirm("m1", expectedHubGen = 5L)
        val freshToken = h.state.value.machineManagement.removePrompt!!.confirmToken
        assertTrue(freshToken > staleToken)
        h.coordinator.confirmRemove("m1", expectedConfirmToken = staleToken, expectedHubGen = 5L)
        assertTrue(h.wire.removeCalls.isEmpty())

        // Remote rename while remove prompt is open refreshes prompt displayName.
        synchronized(h.lock) {
            h.coordinator.onMachinesUpdatedLocked(5L, listOf(m1.copy(name = "Hub Primary"), m2))
        }
        assertEquals("Hub Primary", h.state.value.machineManagement.removePrompt?.displayName)

        // Remove returning restartRequired=true retains machine + shows persistent restart banner.
        h.wire.removeHandler = { MachineRemoveResult(restartRequired = true) }
        h.coordinator.confirmRemove("m1", expectedConfirmToken = freshToken, expectedHubGen = 5L)
        h.coordinator.awaitActiveJobsForTest()
        assertEquals(2, h.state.value.machines.size)
        assertTrue(h.state.value.machineManagement.forMachine("m1").restartRequired)
        assertEquals(
            SpatialMachineNoticeKind.RemovedRestartRequired,
            h.state.value.machineManagement.forMachine("m1").feedback?.noticeKind,
        )

        // Remove returning restartRequired=false evicts machine, clears selection & remote screen, sets global feedback.
        h.wire.removeHandler = { MachineRemoveResult(restartRequired = false) }
        h.coordinator.openRemoveConfirm("m2", expectedHubGen = 5L)
        val m2Token = h.state.value.machineManagement.removePrompt!!.confirmToken
        h.coordinator.confirmRemove("m2", expectedConfirmToken = m2Token, expectedHubGen = 5L)
        h.coordinator.awaitActiveJobsForTest()
        assertEquals(listOf("m1"), h.state.value.machines.map { it.id })
        assertNull(h.state.value.selectedMachineFilterId)
        assertNull(h.state.value.activeRemoteScreenMachineId)
        assertFalse("m2" in h.state.value.remoteScreenTargets)
        assertEquals(SpatialMachineNoticeKind.Removed, h.state.value.machineManagement.globalFeedback?.noticeKind)

        // If MachinesEvent re-adds a machine while DELETE is in flight, completion must NOT wipe the re-paired row!
        val m3 = testMachine("m3", name = "Re-paired Box")
        h.state.value = h.state.value.copy(machines = listOf(m1, m3))
        val removeGate = CompletableDeferred<Unit>()
        h.wire.removeHandler = {
            removeGate.await()
            MachineRemoveResult(restartRequired = false)
        }
        h.coordinator.openRemoveConfirm("m3", expectedHubGen = 5L)
        val m3Token = h.state.value.machineManagement.removePrompt!!.confirmToken
        h.coordinator.confirmRemove("m3", expectedConfirmToken = m3Token, expectedHubGen = 5L)
        synchronized(h.lock) {
            h.machinesEventSeq += 1L
        }
        removeGate.complete(Unit)
        h.coordinator.awaitActiveJobsForTest()
        assertTrue(h.state.value.machines.any { it.id == "m3" })
        assertFalse(h.state.value.machineManagement.forMachine("m3").removing)
    }

    @Test
    fun lifecycleFencing_clearLockedAndOnMachinesUpdatedPruneOrphansAndDropStaleResponses() = runBlocking {
        val m1 = testMachine("m1", name = "Studio")
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1),
                hubFeatures = setOf("machine_rename", "machine_remove"),
                machineManagement = SpatialMachineManagementState(hubGeneration = 7L),
            ),
        )
        val gate = CompletableDeferred<Unit>()
        h.wire.reconnectHandler = { gate.await() }
        h.coordinator.reconnectMachine("m1", expectedHubGen = 7L)
        assertTrue(h.state.value.machineManagement.forMachine("m1").reconnecting)

        // Switching hub generation + clearLocked cancels in-flight job and ignores late responses.
        synchronized(h.lock) {
            h.gen = 8L
            h.coordinator.clearLocked()
            h.state.value = h.state.value.copy(machineManagement = SpatialMachineManagementState(hubGeneration = 8L))
        }
        gate.complete(Unit)
        h.coordinator.awaitActiveJobsForTest()
        assertTrue(h.machinesChangedGens.isEmpty())
        assertFalse(h.state.value.machineManagement.forMachine("m1").reconnecting)

        // MachinesEvent removing m1 prunes drafts/prompts and bumps removeConfirmSeq.
        h.coordinator.openRemoveConfirm("m1", expectedHubGen = 8L)
        assertNotNull(h.state.value.machineManagement.removePrompt)
        synchronized(h.lock) {
            h.coordinator.onMachinesUpdatedLocked(8L, emptyList())
        }
        assertNull(h.state.value.machineManagement.removePrompt)
        assertTrue(h.state.value.machineManagement.byMachine.isEmpty())
    }

    @Test
    fun demoMode_supportsFullMachineManagementLifecycleOffline() {
        val m1 = testMachine("mac-studio", name = "Mac Studio", online = true, os = "darwin")
        val m2 = testMachine("linux-box", name = "Linux Box", online = true, os = "linux")
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                machines = listOf(m1, m2),
                machineManagement = SpatialMachineManagementState(hubGeneration = 1L),
            ),
        )

        h.coordinator.toggleGatewayQuotas(expectedHubGen = 1L)
        assertTrue(h.state.value.machineManagement.gatewayQuotas.expanded)
        assertEquals(2, h.state.value.machineManagement.gatewayQuotas.gateways.size)

        h.coordinator.loadMachineRuntime("linux-box", expectedHubGen = 1L)
        val linuxDetail = h.state.value.machineManagement.forMachine("linux-box")
        assertEquals(false, linuxDetail.herdr?.running)
        assertTrue(linuxDetail.launchersLoaded)
        assertEquals(2, linuxDetail.launchers.size)

        h.coordinator.startHerdr("linux-box", expectedHubGen = 1L)
        assertEquals(true, h.state.value.machineManagement.forMachine("linux-box").herdr?.running)

        h.coordinator.loadLauncherQuota("linux-box", "claude", expectedHubGen = 1L)
        assertNotNull(h.state.value.machineManagement.forMachine("linux-box").quotaByLauncher["claude"]?.answer?.quota)

        h.coordinator.openRename("linux-box", expectedHubGen = 1L)
        h.coordinator.submitRename("linux-box", overrideName = "Build Rig", expectedHubGen = 1L)
        assertEquals("Build Rig", h.state.value.machines.first { it.id == "linux-box" }.name)

        h.coordinator.deployMachine("mac-studio", expectedHubGen = 1L)
        assertEquals(SpatialMachineNoticeKind.DeployStarted, h.state.value.machineManagement.forMachine("mac-studio").feedback?.noticeKind)

        // Primary demo computer returns restartRequired=true; secondary evicts cleanly.
        h.coordinator.openRemoveConfirm("mac-studio", expectedHubGen = 1L)
        h.coordinator.confirmRemove("mac-studio", h.state.value.machineManagement.removePrompt!!.confirmToken, expectedHubGen = 1L)
        assertTrue(h.state.value.machineManagement.forMachine("mac-studio").restartRequired)
        assertEquals(2, h.state.value.machines.size)

        h.coordinator.openRemoveConfirm("linux-box", expectedHubGen = 1L)
        h.coordinator.confirmRemove("linux-box", h.state.value.machineManagement.removePrompt!!.confirmToken, expectedHubGen = 1L)
        assertEquals(listOf("mac-studio"), h.state.value.machines.map { it.id })
        assertEquals(SpatialMachineNoticeKind.Removed, h.state.value.machineManagement.globalFeedback?.noticeKind)
    }
}
