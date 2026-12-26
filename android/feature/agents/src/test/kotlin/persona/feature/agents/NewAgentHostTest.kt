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

    private class Store(private val launcher: String) : AgentCreationStore {
        override suspend fun lastMachine(scope: String) = "box"
        override suspend fun defaults(scope: String, machine: String) = AgentDefaults("/code/remembered", launcher)
        override suspend fun saveDefaults(scope: String, machine: String, defaults: AgentDefaults) {}
        override suspend fun pending(scope: String): AgentStartOperation? = null
        override suspend fun pending(scope: String, value: AgentStartOperation?) {}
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
