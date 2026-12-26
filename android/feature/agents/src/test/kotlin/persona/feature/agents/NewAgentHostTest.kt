package persona.feature.agents

import androidx.lifecycle.viewModelScope
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.*
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.api.*
import kotlin.coroutines.Continuation
import kotlin.coroutines.resume
import kotlin.coroutines.suspendCoroutine

/**
 * New Agent's launchers follow the engine a start opens in (#19313, the web's NewAgent.host-launchers.test.tsx): on a
 * computer with Orca and Paseo, Orca the default, a Paseo workspace reads Paseo's launchers once, keeps a pick it has,
 * gives one it lacks way to its default and says so, brings that pick back on the computer's own list, and waits with
 * the list shown meanwhile.
 */
@OptIn(kotlinx.coroutines.ExperimentalCoroutinesApi::class)
class NewAgentHostTest {
    private val own = listOf(AgentLauncher("claude"), AgentLauncher("codex", agentType = "codex"), AgentLauncher("krcc"))
    private val paseo = listOf(AgentLauncher("claude-sub", displayName = "Claude Sub", source = "paseo"),
        AgentLauncher("codex-cpa", agentType = "codex", source = "paseo"), AgentLauncher("krcc", source = "paseo"))
    private val box = Machine("box", online = true, engine = "orca", engineHosts = listOf("orca", "paseo"), engineDefault = "orca")
    private fun ws(source: String) = AgentWorkspace("box/$source/app", "box", source, "app", "app", "/code/app", "main", isMain = true,
        workspaceKind = "git", online = true, available = true)

    @Test fun theHostListedIsAWorkspacesEngineOtherThanTheDefault() {
        assertEquals("", NewAgentHost.listed(null, box))
        assertEquals("", NewAgentHost.listed("orca", box))
        assertEquals("paseo", NewAgentHost.listed("paseo", box))
        assertEquals("paseo", NewAgentHost.listed("paseo", null))
        assertEquals(NewAgentHost.Fit.Keep, NewAgentHost.fit("", false, paseo))
        assertEquals(NewAgentHost.Fit.Keep, NewAgentHost.fit("krcc", false, paseo))
        assertEquals(NewAgentHost.Fit.Drop, NewAgentHost.fit("codex", false, paseo))
        assertEquals(NewAgentHost.Fit.Restore, NewAgentHost.fit("codex", true, own))
    }

    @Test fun aPaseoWorkspaceListsPaseosLaunchersAndKeepsAPickItHas() = runTest {
        Dispatchers.setMain(StandardTestDispatcher(testScheduler))
        val service = Service()
        val model = NewAgentViewModel(service, Store("krcc"), MutableStateFlow(listOf(box)))
        try {
            advanceUntilIdle()
            assertEquals(listOf<String?>(null), service.lists)
            assertEquals(own, model.state.value.launchers)
            model.pickWorkspace(ws("paseo"))
            advanceUntilIdle()
            assertEquals(listOf(null, "paseo"), service.lists)
            assertEquals(paseo, model.state.value.launchers)
            assertEquals("paseo", model.state.value.launchersHost)
            assertEquals("krcc", model.state.value.selection.launcher)
            assertNull(model.state.value.hostDropped)
            // the model list is that provider's on Paseo
            assertEquals("krcc@paseo", service.models.last())
            // the computer's own list again, and Paseo's, from what was read
            model.chooseByFolder()
            assertEquals(own, model.state.value.launchers)
            model.pickWorkspace(ws("paseo"))
            advanceUntilIdle()
            assertEquals(listOf(null, "paseo"), service.lists)
            // an Orca workspace is the default's: no read of its own
            model.pickWorkspace(ws("orca"))
            advanceUntilIdle()
            assertEquals(listOf(null, "paseo"), service.lists)
            assertEquals(own, model.state.value.launchers)
            model.pickWorkspace(ws("paseo"))
            advanceUntilIdle()
            model.submit()
            advanceUntilIdle()
            assertEquals("krcc", service.request?.launcher)
            assertEquals("paseo", service.request?.host)
        } finally {
            model.viewModelScope.cancel()
            Dispatchers.resetMain()
        }
    }

    @Test fun aPickPaseoLacksGoesToItsDefaultSaidAndComesBack() = runTest {
        Dispatchers.setMain(StandardTestDispatcher(testScheduler))
        val service = Service()
        val model = NewAgentViewModel(service, Store("codex"), MutableStateFlow(listOf(box)))
        try {
            advanceUntilIdle()
            assertEquals("codex", model.state.value.selection.launcher)
            model.pickWorkspace(ws("paseo"))
            advanceUntilIdle()
            // an older hub's form (no model configuration to follow): Paseo's first launcher that can start
            assertEquals("claude-sub", model.state.value.selection.launcher)
            val note = requireNotNull(model.state.value.hostDropped)
            assertEquals(R.string.agents_new_host_dropped, note.id)
            model.chooseByFolder()
            assertEquals("codex", model.state.value.selection.launcher)
            assertNull(model.state.value.hostDropped)
            // a pick made on Paseo's list is the one that stays
            model.pickWorkspace(ws("paseo"))
            advanceUntilIdle()
            model.selection(model.state.value.selection.copy(launcher = "codex-cpa"))
            assertNull(model.state.value.hostDropped)
            model.chooseByFolder()
            assertNotEquals("codex", model.state.value.selection.launcher)
            assertNotNull(model.state.value.hostDropped)
        } finally {
            model.viewModelScope.cancel()
            Dispatchers.resetMain()
        }
    }

    @Test fun theListStaysWaitingWhileReadAndAFailureReadsThatOneAgain() = runTest {
        Dispatchers.setMain(StandardTestDispatcher(testScheduler))
        val service = Service()
        val model = NewAgentViewModel(service, Store("krcc"), MutableStateFlow(listOf(box)))
        try {
            advanceUntilIdle()
            val gate = CompletableDeferred<Unit>()
            service.gate = gate
            model.pickWorkspace(ws("paseo"))
            runCurrent()
            assertTrue(model.state.value.hostLoading)
            assertEquals(own, model.state.value.launchers)
            model.submit() // Start waits
            gate.complete(Unit)
            advanceUntilIdle()
            assertNull(service.request)
            assertFalse(model.state.value.hostLoading)

            model.chooseByFolder()
            service.failPaseo = true
            service.lists.clear()
            model.selectMachine("box") // a fresh read of the computer: Paseo's is read again
            advanceUntilIdle()
            model.pickWorkspace(ws("paseo"))
            advanceUntilIdle()
            assertTrue(model.state.value.hostUnread)
            assertEquals(R.string.agents_new_error_host_launchers, model.state.value.error?.id)
            assertEquals(own, model.state.value.launchers)
            model.prompt("Keep this draft")
            // The old engine's list is still visible. Neither the footer nor submit may start from it.
            assertFalse(startable(model.state.value, listOf(box)))
            assertEquals(NewAgentStartBlockerCode.HostLaunchersUnavailable,
                firstFooterStartBlocker(model.state.value, listOf(box), online = true)?.code)
            model.submit()
            advanceUntilIdle()
            assertNull(service.request)
            service.failPaseo = false
            model.reload()
            advanceUntilIdle()
            assertEquals(listOf(null, "paseo", "paseo"), service.lists)
            assertEquals(paseo, model.state.value.launchers)
            assertNull(model.state.value.error)
            assertNotNull(model.state.value.workspace)
            assertEquals("Keep this draft", model.state.value.prompt)
            assertTrue(model.state.value.hostReady)
        } finally {
            model.viewModelScope.cancel()
            Dispatchers.resetMain()
        }
    }

    @Test fun aRecentFolderRestoresTheDefaultEngineBeforeResolvingTheLauncher() = runTest {
        Dispatchers.setMain(StandardTestDispatcher(testScheduler))
        val service = Service()
        val model = NewAgentViewModel(service, Store("krcc"), MutableStateFlow(listOf(box)))
        try {
            advanceUntilIdle()
            model.pickWorkspace(ws("paseo"))
            advanceUntilIdle()
            model.inWorktree(true)
            model.worktreeBranch("old-branch")
            model.runTimes(3)
            model.prompt("Keep me")
            model.useRecent(RecentSetup("box", "/code/recent", "claude"))
            val state = model.state.value
            assertNull(state.workspace)
            assertEquals(own, state.launchers)
            assertEquals("claude", state.selection.launcher)
            assertEquals("", state.launchersHost)
            assertEquals("", state.worktreeBranch)
            assertEquals(1, state.runTimes)
            assertFalse(state.inWorktree)
            assertTrue(state.hostReady)
            assertEquals("Keep me", state.prompt)
            model.submit()
            advanceUntilIdle()
            val request = requireNotNull(service.request)
            assertNull(request.workspaceId)
            assertNull(request.host)
            assertEquals("/code/recent", request.cwd)
            assertEquals("claude", request.launcher)
        } finally {
            model.viewModelScope.cancel()
            Dispatchers.resetMain()
        }
    }

    @Test fun aRecentFolderCancelsAnInFlightHostReadAndAFolderCanRecoverFromFailure() = runTest {
        Dispatchers.setMain(StandardTestDispatcher(testScheduler))
        val service = Service()
        val model = NewAgentViewModel(service, Store("krcc"), MutableStateFlow(listOf(box)))
        try {
            advanceUntilIdle()
            val gate = CompletableDeferred<Unit>()
            service.gate = gate
            model.pickWorkspace(ws("paseo"))
            runCurrent()
            model.useRecent(RecentSetup("box", "/code/recent", "claude"))
            assertTrue(model.state.value.hostReady)
            gate.complete(Unit)
            advanceUntilIdle()
            assertEquals(own, model.state.value.launchers)
            service.failPaseo = true
            model.pickWorkspace(ws("paseo"))
            advanceUntilIdle()
            assertTrue(model.state.value.hostUnread)
            model.chooseByFolder()
            assertTrue(model.state.value.hostReady)
            assertNull(model.state.value.error)
            assertEquals("/code/recent", model.state.value.selection.cwd)
            assertTrue(startable(model.state.value, listOf(box)))
        } finally {
            model.viewModelScope.cancel()
            Dispatchers.resetMain()
        }
    }

    @Test fun aRepeatedPickKeepsTheDraftButChangingEngineAtTheSamePathClearsWorktreeSettings() = runTest {
        Dispatchers.setMain(StandardTestDispatcher(testScheduler))
        val model = NewAgentViewModel(Service(), Store("krcc"), MutableStateFlow(listOf(box)))
        try {
            advanceUntilIdle()
            model.pickWorkspace(ws("orca"))
            model.inWorktree(true)
            model.worktreeBranch("draft")
            model.runTimes(3)
            model.pickWorkspace(ws("orca"))
            assertTrue(model.state.value.inWorktree)
            assertEquals("draft", model.state.value.worktreeBranch)
            model.pickWorkspace(ws("paseo"))
            assertFalse(model.state.value.inWorktree)
            assertEquals("", model.state.value.worktreeBranch)
            assertEquals(1, model.state.value.runTimes)
        } finally {
            model.viewModelScope.cancel()
            Dispatchers.resetMain()
        }
    }

    @Test fun aDifferentEnginesFallbackLauncherDoesNotInheritAllowEverything() = runTest {
        verifyProviderSwitch("alternative")
    }

    @Test fun aDifferentEnginesSameNamedLauncherDoesNotInheritAllowEverything() = runTest {
        verifyProviderSwitch("codex")
    }

    @Test fun aRestoredLauncherDoesNotInheritTheFallbackProvidersPermission() = runTest {
        verifyProviderSwitch("alternative", restore = true)
    }

    private fun TestScope.verifyProviderSwitch(other: String, restore: Boolean = false) {
        Dispatchers.setMain(StandardTestDispatcher(testScheduler))
        val service = Service()
        val provider = AgentLauncher("codex", agentType = "codex", promptOptional = true,
            permissionModes = listOf("default", "bypassPermissions"))
        val options = object : AgentCreationService by service {
            override suspend fun launcherList(machineId: String) = AssistantLaunchers(listOf(provider))
            override suspend fun launcherList(machineId: String, host: String?) =
                AssistantLaunchers(listOf(provider.copy(name = other, source = host)))
        }
        val model = NewAgentViewModel(options, Store("codex"), MutableStateFlow(listOf(box)))
        try {
            advanceUntilIdle()
            model.prompt("Keep the unsent request")
            model.providerMode("bypassPermissions")
            model.pickWorkspace(ws("orca"))
            assertEquals("bypassPermissions", model.state.value.providerMode)
            model.pickWorkspace(ws("paseo"))
            advanceUntilIdle()
            if (restore) {
                assertEquals(other, model.state.value.selection.launcher)
                model.providerMode("bypassPermissions")
                model.chooseByFolder()
                advanceUntilIdle()
            }
            model.submit()
            advanceUntilIdle()
            val request = requireNotNull(service.request)
            assertEquals(if (restore) "codex" else other, request.launcher)
            assertEquals(if (restore) null else "paseo", request.host)
            assertEquals("Keep the unsent request", request.prompt)
            assertNull(request.permissionMode)
        } finally {
            model.viewModelScope.cancel()
            Dispatchers.resetMain()
        }
    }

    @Test fun aLateModelReadCannotReplaceANewerListAfterReturningFromAnotherHost() = runTest {
        Dispatchers.setMain(StandardTestDispatcher(testScheduler))
        val service = Service()
        lateinit var finishOld: Continuation<Unit>
        var reads = 0
        val options = object : AgentCreationService by service {
            override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean, host: String?): LauncherModels {
                val id = "choice-${++reads}"
                // A transport may finish even after a host change cancels its caller.
                if (reads == 1) suspendCoroutine<Unit> { finishOld = it }
                return LauncherModels("claude", listOf(AgentModel(id, id)))
            }
        }
        val model = NewAgentViewModel(options, Store("krcc"), MutableStateFlow(listOf(box)))
        try {
            advanceUntilIdle()
            model.pickWorkspace(ws("paseo"))
            advanceUntilIdle()
            assertEquals("choice-2", model.state.value.modelList?.models?.single()?.id)
            model.useRecent(RecentSetup("box", "/code/recent", "krcc", model = "choice-3"))
            advanceUntilIdle()
            assertEquals("choice-3", model.state.value.sentModel)
            finishOld.resume(Unit)
            advanceUntilIdle()
            model.submit()
            advanceUntilIdle()
            assertEquals("choice-3", requireNotNull(service.request).model)
        } finally {
            model.viewModelScope.cancel()
            Dispatchers.resetMain()
        }
    }

    @Test fun aCancelledBrowserReadCannotReplaceTheFolderChosenAfterReopening() = runTest {
        Dispatchers.setMain(StandardTestDispatcher(testScheduler))
        val service = Service()
        lateinit var finishOld: Continuation<Unit>
        val options = object : AgentCreationService by service {
            override suspend fun directories(machineId: String, path: String): AgentDirectories {
                if (path == "/code/old") suspendCoroutine<Unit> { finishOld = it }
                return AgentDirectories(path.ifEmpty { "/code" })
            }
        }
        val model = NewAgentViewModel(options, Store("krcc"), MutableStateFlow(listOf(box)))
        try {
            advanceUntilIdle()
            model.browse("/code/old")
            runCurrent()
            model.closeBrowser()
            model.browse("/code/current")
            advanceUntilIdle()
            finishOld.resume(Unit)
            advanceUntilIdle()
            model.closeBrowser(use = true)
            model.submit()
            advanceUntilIdle()
            assertEquals("/code/current", requireNotNull(service.request).cwd)
        } finally {
            model.viewModelScope.cancel()
            Dispatchers.resetMain()
        }
    }

    private inner class ChangingHosts : AgentCreationService by Service() {
        val machines = MutableStateFlow(listOf(box))
        val reads = mutableListOf<String>()
        val requests = mutableListOf<AgentStartRequest>()
        var fail = false
        var holdNext = false
        lateinit var store: Store
        var provider = false
        var models: CompletableDeferred<LauncherModels?>? = null
        var pending = false
        var queried: String? = null
        var worktree: CompletableDeferred<WorktreeAdded>? = null
        var created = 0
        lateinit var finishOld: Continuation<Unit>
        val default get() = machines.value.single().engineDefault!!
        fun switchTo(engine: String) { machines.value = listOf(box.copy(engineDefault = engine)) }

        override suspend fun launcherList(machineId: String) = launcherList(machineId, null)
        override suspend fun launcherList(machineId: String, host: String?): AssistantLaunchers {
            val engine = host ?: default
            reads += engine
            if (holdNext) {
                holdNext = false
                suspendCoroutine<Unit> { finishOld = it }
            }
            if (fail) error("Temporarily unavailable")
            val shared = AgentLauncher("shared", source = engine, agentType = if (provider) "codex" else "claude", promptOptional = true)
            return AssistantLaunchers(listOf(AgentLauncher(engine), shared))
        }

        fun catalog(engine: String) = LauncherModels(if (provider) "codex" else "claude",
            listOf(AgentModel("model-$engine", engine, efforts = listOf("low", "high"), isDefault = true)))

        override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean, host: String?): LauncherModels? {
            val gate = models
            return if (gate == null) catalog(host ?: default) else gate.await()
        }

        override suspend fun worktreeStatus(machineId: String, cwd: String, kind: String?) =
            worktree?.let { WorktreeStatus(path = cwd) }

        override suspend fun addWorktree(machineId: String, cwd: String, nameHint: String, branch: String, kind: String?): WorktreeAdded {
            created++
            return requireNotNull(worktree).await()
        }

        override suspend fun start(request: AgentStartRequest, operationId: String): AgentStartResult {
            requests += request
            if (pending) return AgentStartResult.Unknown
            return AgentStartResult.Created(Session(machineId = request.machineId, sessionId = "s1"))
        }

        override suspend fun operation(operationId: String, machineId: String): AgentStartResult {
            queried = operationId
            return AgentStartResult.Created(Session(machineId = machineId, sessionId = "s1"))
        }
    }

    private fun changingHosts(
        launcher: String = "shared",
        configure: ChangingHosts.() -> Unit = {},
        verify: TestScope.(ChangingHosts, NewAgentViewModel) -> Unit,
    ) = runTest {
        Dispatchers.setMain(StandardTestDispatcher(testScheduler))
        val service = ChangingHosts().apply(configure)
        service.store = Store(launcher)
        val model = NewAgentViewModel(service, service.store, service.machines)
        try {
            verify(service, model)
        } finally {
            model.viewModelScope.cancel()
            Dispatchers.resetMain()
        }
    }

    @Test fun changingDefaultRefreshesASameNamedLaunchersModelsWithoutResettingTheDraft() = changingHosts { service, model ->
        advanceUntilIdle()
        model.prompt("Keep this")
        model.pickModel("model-orca")
        service.switchTo("paseo")
        advanceUntilIdle()
        assertEquals("paseo", model.state.value.runningLauncher?.source)
        assertEquals("model-paseo", model.state.value.modelList?.models?.single()?.id)
        model.submit()
        advanceUntilIdle()
        val request = service.requests.single()
        assertEquals("shared", request.launcher)
        assertEquals("Keep this", request.prompt)
        assertNull(request.model)
        assertNull(request.host)
    }

    @Test fun aTapBeforeTheComputerUpdateNeverStartsAnUnavailableLauncherOrItsFallback() = changingHosts("orca") { service, model ->
        advanceUntilIdle()
        model.prompt("Keep this")
        service.switchTo("paseo")
        model.submit()
        advanceUntilIdle()
        assertTrue(service.requests.isEmpty())
        assertEquals("paseo", model.state.value.selection.launcher)
        assertNotNull(model.state.value.hostDropped)
        model.submit()
        advanceUntilIdle()
        assertEquals("paseo", service.requests.single().launcher)
        assertEquals("Keep this", service.requests.single().prompt)
    }

    @Test fun anExplicitWorkspaceSurvivesDefaultChangesAndRecentUsesTheNewDefault() = changingHosts { service, model ->
        advanceUntilIdle()
        model.pickWorkspace(ws("paseo"))
        advanceUntilIdle()
        for (engine in listOf("paseo", "orca")) {
            service.switchTo(engine)
            advanceUntilIdle()
            assertTrue(model.state.value.hostReady)
            assertEquals(ws("paseo"), model.state.value.workspace)
            assertEquals("paseo", model.state.value.runningLauncher?.source)
            assertEquals("/code/app", model.state.value.selection.cwd)
        }
        service.switchTo("paseo")
        model.useRecent(RecentSetup("box", "/code/new", launcher = "paseo"))
        advanceUntilIdle()
        model.submit()
        advanceUntilIdle()
        val request = service.requests.single()
        assertNull(request.host)
        assertEquals("/code/new", request.cwd)
        assertEquals("paseo", request.launcher)
    }

    @Test fun retryAfterAChangedDefaultCannotReuseTheOldDefaultCacheEntry() = changingHosts { service, model ->
        advanceUntilIdle()
        service.fail = true
        service.switchTo("paseo")
        advanceUntilIdle()
        assertTrue(model.state.value.hostUnread)
        model.submit()
        advanceUntilIdle()
        assertTrue(service.requests.isEmpty())
        service.fail = false
        model.reload()
        advanceUntilIdle()
        assertEquals("paseo", model.state.value.runningLauncher?.source)
        assertEquals(listOf("orca", "paseo", "paseo"), service.reads)
    }

    @Test fun lateInitialDefaultReadIsDiscardedWhenTheDefaultChanges() = changingHosts(configure = { holdNext = true }) { service, model ->
        runCurrent()
        service.switchTo("paseo")
        service.finishOld.resume(Unit)
        advanceUntilIdle()
        assertEquals("paseo", model.state.value.runningLauncher?.source)
        assertTrue(model.state.value.hostReady)
        assertEquals(listOf("orca", "paseo"), service.reads)
    }

    @Test fun aCancelledDefaultReadCannotPopulateTheCacheForALaterSwitch() = changingHosts { service, model ->
        advanceUntilIdle()
        service.holdNext = true
        service.switchTo("paseo")
        runCurrent()
        assertTrue(model.state.value.hostLoading)
        service.switchTo("orca")
        runCurrent()
        service.finishOld.resume(Unit)
        advanceUntilIdle()
        assertEquals("orca", model.state.value.runningLauncher?.source)
        service.switchTo("paseo")
        advanceUntilIdle()
        assertEquals(listOf("orca", "paseo", "paseo"), service.reads)
        assertEquals("paseo", model.state.value.runningLauncher?.source)
    }

    @Test fun returningToTheOriginalEngineMidSubmitDoesNotStrandTheForm() = changingHosts { service, model ->
        advanceUntilIdle()
        model.prompt("Still here")
        service.holdNext = true
        service.switchTo("paseo")
        model.submit()
        runCurrent()
        service.switchTo("orca")
        runCurrent()
        service.finishOld.resume(Unit)
        advanceUntilIdle()
        assertTrue(model.state.value.hostReady)
        assertFalse(model.state.value.starting)
        assertTrue(service.requests.isEmpty())
        model.submit()
        advanceUntilIdle()
        assertEquals("Still here", service.requests.single().prompt)
    }

    @Test fun anImmediateTapCannotSilentlyDropTheChosenModel() = changingHosts { service, model ->
        advanceUntilIdle()
        model.pickModel("model-orca")
        service.switchTo("paseo")
        model.submit()
        advanceUntilIdle()
        assertTrue(service.requests.isEmpty())
        assertTrue(model.state.value.hostReady)
        assertFalse(model.state.value.starting)
        model.pickModel("model-paseo")
        model.submit()
        advanceUntilIdle()
        assertEquals("model-paseo", service.requests.single().model)
    }

    private fun TestScope.prepareCheckoutRetry(service: ChangingHosts, model: NewAgentViewModel) {
        service.worktree = CompletableDeferred()
        advanceUntilIdle()
        model.prompt("Keep the draft")
        model.inWorktree(true)
        model.submit()
        runCurrent()
        assertEquals(1, service.created)
        service.fail = true
        service.switchTo("paseo")
        requireNotNull(service.worktree).complete(WorktreeAdded("/code/created"))
        advanceUntilIdle()
        assertTrue(service.requests.isEmpty())
        assertTrue(model.state.value.hostUnread)
        service.fail = false
        model.reload()
        advanceUntilIdle()
    }

    @Test fun aRefreshFailureAfterCreatingAWorktreeKeepsTheCheckoutForRetry() = changingHosts { service, model ->
        prepareCheckoutRetry(service, model)
        model.submit()
        advanceUntilIdle()
        assertEquals(1, service.created)
        assertEquals("/code/created", service.requests.single().cwd)
        assertEquals("Keep the draft", service.requests.single().prompt)
        assertEquals("/code/remembered", service.store.saved?.cwd)
        assertEquals("/code/remembered", service.store.recents.single().cwd)
    }

    @Test fun pendingWorktreeRetryRestoresTheOriginalFolderAndChecksTheSameOperation() = changingHosts { service, model ->
        prepareCheckoutRetry(service, model)
        service.pending = true
        model.submit()
        advanceUntilIdle()
        val pending = requireNotNull(model.state.value.pending)
        assertEquals("/code/created", pending.request.cwd)
        assertEquals("/code/remembered", service.store.operation?.folder)
        model.viewModelScope.cancel()
        val restored = NewAgentViewModel(service, service.store, service.machines)
        try {
            advanceUntilIdle()
            restored.submit()
            advanceUntilIdle()
            assertEquals(pending.id, service.queried)
            assertEquals(1, service.requests.size)
            assertEquals(1, service.created)
            assertEquals("/code/remembered", service.store.saved?.cwd)
            assertEquals("/code/remembered", service.store.recents.single().cwd)
        } finally { restored.viewModelScope.cancel() }
    }

    @Test fun choosingAnotherFolderRetiresTheRetryOrigin() = changingHosts { service, model ->
        prepareCheckoutRetry(service, model)
        model.useFolder("/code/other")
        model.submit()
        advanceUntilIdle()
        assertEquals("/code/other", service.store.saved?.cwd)
        assertEquals("/code/other", service.store.recents.single().cwd)
        assertNull(service.store.operation?.folder)
    }

    @Test fun aSelectedModelWaitsForItsReplacementCatalog() = changingHosts { service, model ->
        advanceUntilIdle()
        model.prompt("Keep the first message")
        model.pickModel("model-orca")
        val gate = CompletableDeferred<LauncherModels?>()
        service.models = gate
        service.switchTo("paseo")
        runCurrent()
        assertTrue(model.state.value.models.loading)
        model.submit()
        runCurrent()
        assertTrue(service.requests.isEmpty())
        assertFalse(startable(model.state.value, service.machines.value))
        gate.complete(service.catalog("orca"))
        advanceUntilIdle()
        model.submit()
        advanceUntilIdle()
        val sent = service.requests.single()
        assertEquals("model-orca", sent.model)
        assertEquals("Keep the first message", sent.prompt)
    }

    @Test fun aDeferredProviderEffortIsPreserved() = changingHosts(configure = { provider = true }) { service, model ->
        verifyEffortChange(service, model, immediate = false)
    }

    @Test fun anImmediateTapCannotLoseAProviderEffort() = changingHosts(configure = { provider = true }) { service, model ->
        verifyEffortChange(service, model, immediate = true)
    }

    @Test fun anImmediateTapCannotSendAnUnconfirmedClaudeEffort() = changingHosts { service, model ->
        verifyEffortChange(service, model, immediate = true)
    }

    private fun TestScope.verifyEffortChange(service: ChangingHosts, model: NewAgentViewModel, immediate: Boolean) {
        advanceUntilIdle()
        if (service.provider) model.providerEffort("high") else model.selection(model.state.value.selection.copy(effort = "high"))
        assertEquals("high", model.state.value.sentEffort)
        val gate = CompletableDeferred<LauncherModels?>()
        service.models = gate
        service.switchTo("paseo")
        if (!immediate) runCurrent()
        model.submit()
        runCurrent()
        assertTrue(service.requests.isEmpty())
        assertFalse(model.state.value.starting)
        assertFalse(startable(model.state.value, service.machines.value))
        gate.complete(service.catalog("paseo"))
        advanceUntilIdle()
        model.submit()
        advanceUntilIdle()
        assertEquals("high", service.requests.single().effort)
    }

    @Test fun aDefaultOnlyStartDoesNotWaitForReplacementModels() = changingHosts { service, model ->
        advanceUntilIdle()
        service.models = CompletableDeferred()
        service.switchTo("paseo")
        runCurrent()
        assertTrue(model.state.value.models.loading)
        model.submit()
        runCurrent()
        assertNull(service.requests.single().model)
    }

    @Test fun retryingAFailedReplacementPreservesTheProviderPicks() = changingHosts(configure = { provider = true }) { service, model ->
        advanceUntilIdle()
        model.pickModel("model-orca")
        model.providerEffort("high")
        service.models = CompletableDeferred<LauncherModels?>().apply { completeExceptionally(IllegalStateException("Unavailable")) }
        model.pickWorkspace(ws("paseo"))
        advanceUntilIdle()
        assertNotNull(model.state.value.models.error)
        assertFalse(model.state.value.starting)
        val gate = CompletableDeferred<LauncherModels?>()
        service.models = gate
        model.reloadModels()
        runCurrent()
        assertFalse(startable(model.state.value, service.machines.value))
        gate.complete(service.catalog("orca"))
        advanceUntilIdle()
        model.submit()
        advanceUntilIdle()
        val sent = service.requests.single()
        assertEquals("model-orca", sent.model)
        assertEquals("high", sent.effort)
        assertEquals("paseo", sent.host)
    }

    @Test fun noModelListLeavesTheDefaultPathUsableAfterReplacement() = changingHosts { service, model ->
        advanceUntilIdle()
        model.pickModel("model-orca")
        service.models = CompletableDeferred<LauncherModels?>().apply { complete(null) }
        service.switchTo("paseo")
        model.submit()
        advanceUntilIdle()
        assertTrue(service.requests.isEmpty())
        assertTrue(startable(model.state.value, service.machines.value))
        model.submit()
        advanceUntilIdle()
        assertNull(service.requests.single().model)
    }

    private class Store(private val launcher: String) : AgentCreationStore {
        override suspend fun lastMachine(scope: String) = "box"
        override suspend fun defaults(scope: String, machine: String) = AgentDefaults("/code/remembered", launcher)
        var saved: AgentDefaults? = null
        var recents = emptyList<RecentSetup>()
        var operation: AgentStartOperation? = null
        override suspend fun saveDefaults(scope: String, machine: String, defaults: AgentDefaults) { saved = defaults }
        override suspend fun pending(scope: String): AgentStartOperation? = operation
        override suspend fun pending(scope: String, value: AgentStartOperation?) { operation = value?.let { decodeOperation(encodeOperation(it)) } }
        override suspend fun updateRecentSetups(scope: String, change: (List<RecentSetup>) -> List<RecentSetup>) =
            change(recents).also { recents = it }
    }

    private inner class Service : AgentCreationService {
        override val scope = "hub/pairing"
        val lists = mutableListOf<String?>()
        val models = mutableListOf<String>()
        var gate: CompletableDeferred<Unit>? = null
        var failPaseo = false
        var request: AgentStartRequest? = null
        override suspend fun launchers(machineId: String) = own
        override suspend fun launcherList(machineId: String) = launcherList(machineId, null)
        override suspend fun launcherList(machineId: String, host: String?): AssistantLaunchers {
            lists += host
            if (host == null) return AssistantLaunchers(own)
            gate?.let { gate = null; it.await() }
            if (failPaseo) throw IllegalStateException("Paseo did not answer")
            return AssistantLaunchers(paseo)
        }
        override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean, host: String?): LauncherModels {
            models += "$launcher@${host.orEmpty()}"
            return LauncherModels(launcherAgentOf(launcher), emptyList())
        }
        private fun launcherAgentOf(name: String) = if (name.startsWith("codex")) "codex" else "claude"
        override suspend fun directories(machineId: String, path: String) = AgentDirectories(path.ifEmpty { "/code" })
        override suspend fun start(request: AgentStartRequest, operationId: String): AgentStartResult {
            this.request = request
            return AgentStartResult.Created(Session(machineId = request.machineId, sessionId = "s1"))
        }
        override suspend fun operation(operationId: String): AgentStartResult = AgentStartResult.Unknown
        override suspend fun workspaces(machineId: String) = listOf(ws("paseo"), ws("orca"))
    }
}
