package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.Machine
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HerdrState
import persona.core.contracts.api.LauncherQuotaAnswer
import persona.core.contracts.api.MachineRemoveResult
import persona.core.demo.DemoHub
import persona.core.hub.HttpMachineManagement
import persona.core.hub.OkHttpHubConnection

/**
 * Thin wire seam over [HttpMachineManagement] (covering all Wave 45 machine management routes plus
 * hub-wide `gatewayQuotas`) so live mode uses canonical `android/core/hub` HTTP transport while
 * JVM unit tests can inject deterministic fakes without reflection.
 */
internal interface SpatialMachineManagementWire {
    suspend fun reconnect(machineId: String)
    suspend fun deploy(machineId: String)
    suspend fun rename(machineId: String, name: String): String
    suspend fun remove(machineId: String): MachineRemoveResult
    suspend fun herdr(machineId: String): HerdrState
    suspend fun startHerdr(machineId: String): HerdrState
    suspend fun launchers(machineId: String): List<AgentLauncher>
    suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean = false): LauncherQuotaAnswer
    suspend fun gatewayQuotas(): List<LauncherQuotaAnswer>
}

private class HttpMachineManagementWireAdapter(
    private val http: HttpMachineManagement,
) : SpatialMachineManagementWire {
    override suspend fun reconnect(machineId: String) = http.reconnect(machineId)
    override suspend fun deploy(machineId: String) = http.deploy(machineId)
    override suspend fun rename(machineId: String, name: String): String = http.rename(machineId, name)
    override suspend fun remove(machineId: String): MachineRemoveResult = http.remove(machineId)
    override suspend fun herdr(machineId: String): HerdrState = http.herdr(machineId)
    override suspend fun startHerdr(machineId: String): HerdrState = http.startHerdr(machineId)
    override suspend fun launchers(machineId: String): List<AgentLauncher> = http.launchers(machineId)
    override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean): LauncherQuotaAnswer =
        http.launcherQuota(machineId, name, refresh)
    override suspend fun gatewayQuotas(): List<LauncherQuotaAnswer> = http.gatewayQuotas()
}

/**
 * Coordinates Wave 45 Native Machine Management inside the relaxed SpacePro Machines workbench:
 * - `reconnect`, `deploy`, feature-gated `rename` (`machine_rename`), 2-step feature-gated `remove`
 *   (`machine_remove`, respecting `restartRequired`),
 * - `herdr` / `startHerdr`,
 * - `launchers`, per-launcher `launcherQuota`, and hub-wide `gatewayQuotas`,
 * with atomic lazy job registration under `hubStorageLock`, pre-dispatch authority revalidation,
 * revocation isolation, bidirectional roster authority fencing across WS/HTTP/local mutations,
 * complete orphan pruning (including `selectedMachineFilterId`), `finally` cleanup without orphan
 * resurrection, and localized Demo mode parity.
 */
internal class SpatialMachineManagementCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val liveConnectionStateLocked: () -> ConnectionState? = { activeLiveConnectionLocked()?.state?.value },
    private val liveServerFeaturesLocked: () -> Set<String>? = { activeLiveConnectionLocked()?.serverFeatures?.value },
    private val currentMachinesRosterAuthoritySeqLocked: () -> Long = { 0L },
    private val advanceMachinesRosterAuthoritySeqLocked: () -> Unit = {},
    private val onReconcileMachinesLocked: (SpatialUiState, List<Machine>) -> SpatialUiState = { current, machines ->
        current.copy(machines = machines)
    },
    private val onMachinesChanged: (Long) -> Unit = {},
    private val demoStringsProvider: () -> SpatialMachineDemoStrings = { SpatialMachineDemoStrings() },
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    @Volatile
    internal var wireOverride: SpatialMachineManagementWire? = null

    private var cachedLiveConnection: OkHttpHubConnection? = null
    private var cachedLiveWire: SpatialMachineManagementWire? = null

    private var removeConfirmSeq: Long = 0L
    private var gatewayQuotasSeq: Long = 0L
    private var gatewayQuotasJob: Job? = null

    private val herdrSeqByMachine = HashMap<String, Long>()
    private val herdrJobByMachine = HashMap<String, Job>()
    private val herdrStartSeqByMachine = HashMap<String, Long>()
    private val herdrStartJobByMachine = HashMap<String, Job>()

    private val launchersSeqByMachine = HashMap<String, Long>()
    private val launchersJobByMachine = HashMap<String, Job>()

    private val quotaSeqByKey = HashMap<Pair<String, String>, Long>()
    private val quotaJobByKey = HashMap<Pair<String, String>, Job>()

    private val reconnectSeqByMachine = HashMap<String, Long>()
    private val reconnectJobByMachine = HashMap<String, Job>()
    private val deploySeqByMachine = HashMap<String, Long>()
    private val deployJobByMachine = HashMap<String, Job>()
    private var renameSeq: Long = 0L
    private var renameJob: Job? = null
    private var removeSeq: Long = 0L
    private var removeJob: Job? = null

    // Stateful Demo overlays (reset cleanly in clearLocked()).
    private val demoHerdrByMachine = HashMap<String, HerdrState>()
    private val demoRestartRequiredMachines = HashSet<String>()

    private val trackedJobsLock = Any()
    private val trackedJobsForTest = LinkedHashSet<Job>()

    /**
     * Creates a `CoroutineStart.LAZY` job tracked for tests without starting it yet, so callers
     * can register the job atomically under [hubStorageLock] before calling `job.start()` outside
     * the lock (eliminating any cancel/invalidation window before job registration).
     */
    private fun CoroutineScope.createLazyTrackedJob(
        block: suspend CoroutineScope.() -> Unit,
    ): Job = synchronized(trackedJobsLock) {
        val created = launch(ioDispatcher, start = CoroutineStart.LAZY, block = block)
        trackedJobsForTest.add(created)
        created.invokeOnCompletion {
            synchronized(trackedJobsLock) { trackedJobsForTest.remove(created) }
        }
        created
    }

    internal suspend fun awaitActiveJobsForTest() {
        while (true) {
            val snapshot = synchronized(trackedJobsLock) { trackedJobsForTest.toList() }
            if (snapshot.isEmpty()) break
            snapshot.forEach { it.join() }
        }
    }

    private fun isDemoLocked(): Boolean =
        activeDemoHubLocked() != null || state.value.workspaceMode == WorkspaceMode.Demo

    private fun isRevokedOrUnpairedLiveLocked(): Boolean {
        if (isDemoLocked()) return false
        val mode = state.value.workspaceMode
        return mode == WorkspaceMode.Unpaired ||
            (mode as? WorkspaceMode.Live)?.connectionState == ConnectionState.Revoked ||
            liveConnectionStateLocked() == ConnectionState.Revoked
    }

    private fun currentHubFeaturesLocked(): Set<String> =
        if (isDemoLocked()) state.value.hubFeatures else (liveServerFeaturesLocked() ?: state.value.hubFeatures)

    private fun isLiveAuthorityValidLocked(
        hubGen: Long,
        conn: OkHttpHubConnection?,
    ): Boolean = currentGenLocked() == hubGen &&
        activeLiveConnectionLocked() === conn &&
        !isRevokedOrUnpairedLiveLocked()

    private fun activeWireLocked(): SpatialMachineManagementWire? {
        if (isRevokedOrUnpairedLiveLocked()) return null
        wireOverride?.let { return it }
        val conn = activeLiveConnectionLocked() ?: return null
        if (cachedLiveConnection !== conn || cachedLiveWire == null) {
            cachedLiveConnection = conn
            cachedLiveWire = HttpMachineManagementWireAdapter(HttpMachineManagement(conn))
        }
        return cachedLiveWire
    }

    private fun updateMachineLocked(
        machineId: String,
        transform: (SpatialMachineDetailManagementState) -> SpatialMachineDetailManagementState,
    ) {
        state.update { current ->
            val mm = current.machineManagement
            val prev = mm.byMachine[machineId] ?: SpatialMachineDetailManagementState()
            current.copy(
                machineManagement = mm.copy(
                    byMachine = mm.byMachine + (machineId to transform(prev)),
                ),
            )
        }
    }

    /** Updates an existing management row only — never resurrects a pruned machine entry during cleanup. */
    private fun updateExistingMachineLocked(
        machineId: String,
        transform: (SpatialMachineDetailManagementState) -> SpatialMachineDetailManagementState,
    ) {
        state.update { current ->
            val mm = current.machineManagement
            val prev = mm.byMachine[machineId] ?: return@update current
            current.copy(
                machineManagement = mm.copy(
                    byMachine = mm.byMachine + (machineId to transform(prev)),
                ),
            )
        }
    }

    /**
     * Cancels all in-flight machine management jobs and advances every sequence fence on hub
     * teardown, hub switch, or `ConnectionState.Revoked` so late completions can never restore
     * cleared state.
     */
    fun clearLocked() {
        gatewayQuotasJob?.cancel(); gatewayQuotasJob = null; gatewayQuotasSeq++
        herdrJobByMachine.values.forEach { it.cancel() }; herdrJobByMachine.clear()
        herdrSeqByMachine.keys.toList().forEach { herdrSeqByMachine[it] = (herdrSeqByMachine[it] ?: 0L) + 1L }
        herdrStartJobByMachine.values.forEach { it.cancel() }; herdrStartJobByMachine.clear()
        herdrStartSeqByMachine.keys.toList().forEach { herdrStartSeqByMachine[it] = (herdrStartSeqByMachine[it] ?: 0L) + 1L }
        launchersJobByMachine.values.forEach { it.cancel() }; launchersJobByMachine.clear()
        launchersSeqByMachine.keys.toList().forEach { launchersSeqByMachine[it] = (launchersSeqByMachine[it] ?: 0L) + 1L }
        quotaJobByKey.values.forEach { it.cancel() }; quotaJobByKey.clear()
        quotaSeqByKey.keys.toList().forEach { quotaSeqByKey[it] = (quotaSeqByKey[it] ?: 0L) + 1L }
        reconnectJobByMachine.values.forEach { it.cancel() }; reconnectJobByMachine.clear()
        reconnectSeqByMachine.keys.toList().forEach { reconnectSeqByMachine[it] = (reconnectSeqByMachine[it] ?: 0L) + 1L }
        deployJobByMachine.values.forEach { it.cancel() }; deployJobByMachine.clear()
        deploySeqByMachine.keys.toList().forEach { deploySeqByMachine[it] = (deploySeqByMachine[it] ?: 0L) + 1L }
        renameJob?.cancel(); renameJob = null; renameSeq++
        removeJob?.cancel(); removeJob = null; removeSeq++
        removeConfirmSeq++
        demoHerdrByMachine.clear()
        demoRestartRequiredMachines.clear()
        cachedLiveConnection = null
        cachedLiveWire = null
    }

    fun onHubFeaturesUpdatedLocked(expectedHubGen: Long, features: Set<String>) {
        if (currentGenLocked() != expectedHubGen) return
        if (isDemoLocked()) return
        val clearRename = !SpatialMachineManagementModel.canRename(isDemo = false, hubFeatures = features) &&
            (state.value.machineManagement.renameDraft != null || renameJob != null)
        val clearRemove = !SpatialMachineManagementModel.canRemove(isDemo = false, hubFeatures = features) &&
            (state.value.machineManagement.removePrompt != null || removeJob != null)
        if (clearRename) {
            renameJob?.cancel(); renameJob = null; renameSeq++
        }
        if (clearRemove) {
            removeJob?.cancel(); removeJob = null; removeSeq++; removeConfirmSeq++
        }
        if (clearRename || clearRemove) {
            state.update { current ->
                val mm = current.machineManagement
                val nextBy = if (clearRemove) {
                    mm.byMachine.mapValues { (_, row) ->
                        if (row.removing) row.copy(removing = false) else row
                    }
                } else {
                    mm.byMachine
                }
                current.copy(
                    machineManagement = mm.copy(
                        renameDraft = if (clearRename) null else mm.renameDraft,
                        removePrompt = if (clearRemove) null else mm.removePrompt,
                        byMachine = nextBy,
                    ),
                )
            }
        }
    }

    /**
     * Reconciles per-machine management drafts, prompts, in-flight jobs, and `selectedMachineFilterId`
     * whenever an authoritative roster arrives (`MachinesEvent` or accepted HTTP snapshot) under
     * [hubStorageLock].
     */
    fun onMachinesUpdatedLocked(expectedHubGen: Long, machines: List<Machine>) {
        if (currentGenLocked() != expectedHubGen) return
        val liveById = LinkedHashMap<String, Machine>(machines.size)
        for (row in machines) liveById.putIfAbsent(row.id, row)
        val liveIds = liveById.keys
        val curState = state.value
        val mm = curState.machineManagement

        val knownTrackedIds = LinkedHashSet<String>().apply {
            addAll(mm.byMachine.keys)
            addAll(herdrJobByMachine.keys); addAll(herdrSeqByMachine.keys)
            addAll(herdrStartJobByMachine.keys); addAll(herdrStartSeqByMachine.keys)
            addAll(launchersJobByMachine.keys); addAll(launchersSeqByMachine.keys)
            addAll(reconnectJobByMachine.keys); addAll(reconnectSeqByMachine.keys)
            addAll(deployJobByMachine.keys); addAll(deploySeqByMachine.keys)
            quotaJobByKey.keys.forEach { add(it.first) }
            quotaSeqByKey.keys.forEach { add(it.first) }
        }
        val staleTrackedIds = knownTrackedIds.filter { it !in liveIds }
        for (staleId in staleTrackedIds) {
            cancelJobsForMachineLocked(staleId)
        }
        val staleStateIds = mm.byMachine.keys.filter { it !in liveIds }

        val clearRename = mm.renameDraft != null && mm.renameDraft.machineId !in liveIds
        if (clearRename) {
            renameJob?.cancel(); renameJob = null; renameSeq++
        }
        val clearRemove = mm.removePrompt != null && mm.removePrompt.machineId !in liveIds
        if (clearRemove) {
            removeJob?.cancel(); removeJob = null; removeSeq++; removeConfirmSeq++
        }
        val clearFilter = curState.selectedMachineFilterId?.let { it !in liveIds } == true
        val updatedRemoveDisplayName = if (!clearRemove && mm.removePrompt != null) {
            liveById[mm.removePrompt.machineId]?.displayName?.takeIf { it != mm.removePrompt.displayName }
        } else {
            null
        }
        if (staleStateIds.isNotEmpty() || clearRename || clearRemove || clearFilter || updatedRemoveDisplayName != null) {
            state.update { current ->
                val curMm = current.machineManagement
                val nextPrompt = when {
                    clearRemove -> null
                    updatedRemoveDisplayName != null && curMm.removePrompt != null ->
                        curMm.removePrompt.copy(displayName = updatedRemoveDisplayName)
                    else -> curMm.removePrompt
                }
                current.copy(
                    selectedMachineFilterId = if (clearFilter) null else current.selectedMachineFilterId,
                    machineManagement = curMm.copy(
                        byMachine = if (staleStateIds.isEmpty()) curMm.byMachine else curMm.byMachine - staleStateIds.toSet(),
                        renameDraft = if (clearRename) null else curMm.renameDraft,
                        removePrompt = nextPrompt,
                    ),
                )
            }
        }
    }

    private fun cancelJobsForMachineLocked(machineId: String) {
        herdrJobByMachine.remove(machineId)?.cancel()
        herdrSeqByMachine[machineId] = (herdrSeqByMachine[machineId] ?: 0L) + 1L
        herdrStartJobByMachine.remove(machineId)?.cancel()
        herdrStartSeqByMachine[machineId] = (herdrStartSeqByMachine[machineId] ?: 0L) + 1L
        launchersJobByMachine.remove(machineId)?.cancel()
        launchersSeqByMachine[machineId] = (launchersSeqByMachine[machineId] ?: 0L) + 1L
        reconnectJobByMachine.remove(machineId)?.cancel()
        reconnectSeqByMachine[machineId] = (reconnectSeqByMachine[machineId] ?: 0L) + 1L
        deployJobByMachine.remove(machineId)?.cancel()
        deploySeqByMachine[machineId] = (deploySeqByMachine[machineId] ?: 0L) + 1L
        val quotaKeys = LinkedHashSet<Pair<String, String>>().apply {
            quotaJobByKey.keys.filterTo(this) { it.first == machineId }
            quotaSeqByKey.keys.filterTo(this) { it.first == machineId }
        }
        for (key in quotaKeys) {
            quotaJobByKey.remove(key)?.cancel()
            quotaSeqByKey[key] = (quotaSeqByKey[key] ?: 0L) + 1L
        }
    }

    // ---- Runtime Inspection (Herdr + Launchers) ----

    fun loadMachineRuntime(
        machineId: String,
        forceRefresh: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        loadHerdr(cleanId, forceRefresh = forceRefresh, expectedHubGen = expectedHubGen)
        loadLaunchers(cleanId, forceRefresh = forceRefresh, expectedHubGen = expectedHubGen)
    }

    fun loadHerdr(
        machineId: String,
        forceRefresh: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            val cur = state.value.machineManagement.forMachine(cleanId)
            if (!forceRefresh && (cur.herdrLoading || cur.herdr != null || cur.herdrUnsupported)) return
            if (isDemoLocked()) {
                val demoState = demoHerdrByMachine[cleanId] ?: SpatialMachineManagementModel.demoHerdr(machine)
                demoHerdrByMachine[cleanId] = demoState
                updateMachineLocked(cleanId) {
                    it.copy(
                        herdr = demoState,
                        herdrLoading = false,
                        herdrUnsupported = false,
                        herdrError = null,
                        herdrFailed = false,
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            herdrJobByMachine.remove(cleanId)?.cancel()
            val seq = (herdrSeqByMachine[cleanId] ?: 0L) + 1L
            herdrSeqByMachine[cleanId] = seq
            updateMachineLocked(cleanId) {
                it.copy(herdrLoading = true, herdrError = null, herdrFailed = false, herdrUnsupported = false)
            }
            val created = scope.createLazyTrackedJob {
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        isLiveAuthorityValidLocked(hubGen, conn) &&
                            herdrSeqByMachine[cleanId] == seq &&
                            state.value.deduplicatedMachines.any { it.id == cleanId }
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.herdr(cleanId) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            herdrSeqByMachine[cleanId] != seq ||
                            state.value.deduplicatedMachines.none { it.id == cleanId }
                        ) {
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { herdrState ->
                            updateMachineLocked(cleanId) {
                                it.copy(
                                    herdr = herdrState,
                                    herdrLoading = false,
                                    herdrUnsupported = false,
                                    herdrError = null,
                                    herdrFailed = false,
                                )
                            }
                        }.onFailure { failure ->
                            val unsupported = SpatialMachineManagementModel.isUnsupportedRoute(failure)
                            val (_, detail) = SpatialMachineManagementModel.classifyFailure(failure, treat404AsNotFound = false)
                            updateMachineLocked(cleanId) {
                                it.copy(
                                    herdrLoading = false,
                                    herdrUnsupported = unsupported,
                                    herdrError = if (unsupported) null else detail,
                                    herdrFailed = !unsupported,
                                )
                            }
                        }
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && herdrSeqByMachine[cleanId] == seq) {
                            herdrJobByMachine.remove(cleanId)
                            if (state.value.machineManagement.byMachine[cleanId]?.herdrLoading == true) {
                                updateExistingMachineLocked(cleanId) { it.copy(herdrLoading = false) }
                            }
                        }
                    }
                }
            }
            herdrJobByMachine[cleanId] = created
            created
        }
        jobToStart.start()
    }

    fun startHerdr(
        machineId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            val cur = state.value.machineManagement.forMachine(cleanId)
            if (cur.herdrStarting || cur.removing) return
            if (isDemoLocked()) {
                if (!machine.online) {
                    updateMachineLocked(cleanId) {
                        it.copy(feedback = SpatialMachineFeedback(errorKind = SpatialMachineErrorKind.Offline))
                    }
                    return
                }
                val prev = demoHerdrByMachine[cleanId] ?: SpatialMachineManagementModel.demoHerdr(machine)
                val next = prev.copy(running = true, known = true)
                demoHerdrByMachine[cleanId] = next
                updateMachineLocked(cleanId) {
                    it.copy(
                        herdr = next,
                        herdrStarting = false,
                        herdrError = null,
                        herdrFailed = false,
                        feedback = SpatialMachineFeedback(noticeKind = SpatialMachineNoticeKind.HerdrStarted),
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            if (!machine.online) {
                updateMachineLocked(cleanId) {
                    it.copy(feedback = SpatialMachineFeedback(errorKind = SpatialMachineErrorKind.Offline))
                }
                return
            }
            val scope = activeScopeLocked() ?: defaultScope
            herdrStartJobByMachine.remove(cleanId)?.cancel()
            val seq = (herdrStartSeqByMachine[cleanId] ?: 0L) + 1L
            herdrStartSeqByMachine[cleanId] = seq
            updateMachineLocked(cleanId) {
                it.copy(herdrStarting = true, herdrError = null, herdrFailed = false, feedback = null)
            }
            val created = scope.createLazyTrackedJob {
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        isLiveAuthorityValidLocked(hubGen, conn) &&
                            herdrStartSeqByMachine[cleanId] == seq &&
                            state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }?.online == true &&
                            !state.value.machineManagement.forMachine(cleanId).removing
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.startHerdr(cleanId) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            herdrStartSeqByMachine[cleanId] != seq ||
                            state.value.deduplicatedMachines.none { it.id == cleanId }
                        ) {
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { started ->
                            // Advance read seq so any lagging earlier GET /herdr cannot overwrite the freshly started state!
                            herdrJobByMachine.remove(cleanId)?.cancel()
                            herdrSeqByMachine[cleanId] = (herdrSeqByMachine[cleanId] ?: 0L) + 1L
                            updateMachineLocked(cleanId) {
                                it.copy(
                                    herdr = started,
                                    herdrLoading = false,
                                    herdrStarting = false,
                                    herdrUnsupported = false,
                                    herdrError = null,
                                    herdrFailed = false,
                                    feedback = SpatialMachineFeedback(noticeKind = SpatialMachineNoticeKind.HerdrStarted),
                                )
                            }
                        }.onFailure { failure ->
                            val (kind, detail) = SpatialMachineManagementModel.classifyFailure(failure, treat404AsNotFound = false)
                            updateMachineLocked(cleanId) {
                                it.copy(
                                    herdrStarting = false,
                                    herdrUnsupported = kind == SpatialMachineErrorKind.Unsupported,
                                    feedback = SpatialMachineFeedback(errorKind = kind, detail = detail),
                                )
                            }
                        }
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && herdrStartSeqByMachine[cleanId] == seq) {
                            herdrStartJobByMachine.remove(cleanId)
                            if (state.value.machineManagement.byMachine[cleanId]?.herdrStarting == true) {
                                updateExistingMachineLocked(cleanId) { it.copy(herdrStarting = false) }
                            }
                        }
                    }
                }
            }
            herdrStartJobByMachine[cleanId] = created
            created
        }
        jobToStart.start()
    }

    fun loadLaunchers(
        machineId: String,
        forceRefresh: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            val cur = state.value.machineManagement.forMachine(cleanId)
            if (!forceRefresh && (cur.launchersLoading || cur.launchersLoaded)) return
            if (isDemoLocked()) {
                val demoList = SpatialMachineManagementModel.demoLaunchers(machine, demoStringsProvider())
                updateMachineLocked(cleanId) {
                    it.copy(
                        launchers = demoList,
                        launchersLoaded = true,
                        launchersLoading = false,
                        launchersError = null,
                        launchersFailed = false,
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            launchersJobByMachine.remove(cleanId)?.cancel()
            val seq = (launchersSeqByMachine[cleanId] ?: 0L) + 1L
            launchersSeqByMachine[cleanId] = seq
            updateMachineLocked(cleanId) {
                it.copy(launchersLoading = true, launchersError = null, launchersFailed = false)
            }
            val created = scope.createLazyTrackedJob {
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        isLiveAuthorityValidLocked(hubGen, conn) &&
                            launchersSeqByMachine[cleanId] == seq &&
                            state.value.deduplicatedMachines.any { it.id == cleanId }
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.launchers(cleanId) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            launchersSeqByMachine[cleanId] != seq ||
                            state.value.deduplicatedMachines.none { it.id == cleanId }
                        ) {
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { list ->
                            val validNames = list.mapTo(HashSet(list.size)) { it.name }
                            val staleQuotaKeys = LinkedHashSet<Pair<String, String>>().apply {
                                quotaJobByKey.keys.filterTo(this) { it.first == cleanId && it.second !in validNames }
                                quotaSeqByKey.keys.filterTo(this) { it.first == cleanId && it.second !in validNames }
                            }
                            for (key in staleQuotaKeys) {
                                quotaJobByKey.remove(key)?.cancel()
                                quotaSeqByKey[key] = (quotaSeqByKey[key] ?: 0L) + 1L
                            }
                            updateMachineLocked(cleanId) {
                                it.copy(
                                    launchers = list,
                                    launchersLoaded = true,
                                    launchersLoading = false,
                                    launchersError = null,
                                    launchersFailed = false,
                                    quotaByLauncher = it.quotaByLauncher.filterKeys { name -> name in validNames },
                                )
                            }
                        }.onFailure { failure ->
                            val (_, detail) = SpatialMachineManagementModel.classifyFailure(failure)
                            updateMachineLocked(cleanId) {
                                it.copy(
                                    launchersLoading = false,
                                    launchersError = detail,
                                    launchersFailed = true,
                                )
                            }
                        }
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && launchersSeqByMachine[cleanId] == seq) {
                            launchersJobByMachine.remove(cleanId)
                            if (state.value.machineManagement.byMachine[cleanId]?.launchersLoading == true) {
                                updateExistingMachineLocked(cleanId) { it.copy(launchersLoading = false) }
                            }
                        }
                    }
                }
            }
            launchersJobByMachine[cleanId] = created
            created
        }
        jobToStart.start()
    }

    fun loadLauncherQuota(
        machineId: String,
        launcherName: String,
        forceRefresh: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        val cleanName = launcherName.trim()
        if (cleanId.isEmpty() || cleanName.isEmpty()) return
        val key = cleanId to cleanName
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.deduplicatedMachines.none { it.id == cleanId }) return
            val detail = state.value.machineManagement.forMachine(cleanId)
            if (!detail.launchersLoaded || detail.launchers.none { it.name == cleanName }) return
            val existing = detail.quotaByLauncher[cleanName]
            if (!forceRefresh && existing?.loading == true) return
            if (isDemoLocked()) {
                val answer = SpatialMachineManagementModel.demoLauncherQuota(cleanId, cleanName, demoStringsProvider())
                updateMachineLocked(cleanId) { cur ->
                    cur.copy(
                        quotaByLauncher = cur.quotaByLauncher + (
                            cleanName to SpatialLauncherQuotaState(
                                loading = false,
                                answer = answer,
                                error = null,
                                failed = false,
                            )
                            ),
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            quotaJobByKey.remove(key)?.cancel()
            val seq = (quotaSeqByKey[key] ?: 0L) + 1L
            quotaSeqByKey[key] = seq
            updateMachineLocked(cleanId) { cur ->
                val prev = cur.quotaByLauncher[cleanName] ?: SpatialLauncherQuotaState()
                cur.copy(
                    quotaByLauncher = cur.quotaByLauncher + (cleanName to prev.copy(loading = true, error = null, failed = false)),
                )
            }
            val created = scope.createLazyTrackedJob {
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        isLiveAuthorityValidLocked(hubGen, conn) &&
                            quotaSeqByKey[key] == seq &&
                            state.value.deduplicatedMachines.any { it.id == cleanId } &&
                            state.value.machineManagement.forMachine(cleanId).let { d ->
                                d.launchersLoaded && d.launchers.any { it.name == cleanName }
                            }
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.launcherQuota(cleanId, cleanName, refresh = forceRefresh) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            quotaSeqByKey[key] != seq ||
                            state.value.deduplicatedMachines.none { it.id == cleanId }
                        ) {
                            return@createLazyTrackedJob
                        }
                        val currentDetail = state.value.machineManagement.forMachine(cleanId)
                        if (!currentDetail.launchersLoaded || currentDetail.launchers.none { it.name == cleanName }) {
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { answer ->
                            val answerErr = SpatialMachineManagementModel.redactErrorText(answer.error)
                            val isErrorOnly = answer.quota == null && !answer.unsupported
                            updateMachineLocked(cleanId) { cur ->
                                val prev = cur.quotaByLauncher[cleanName]
                                val keepCachedOnError = isErrorOnly && prev?.answer?.quota != null
                                val nextQuotaState = if (keepCachedOnError) {
                                    SpatialLauncherQuotaState(
                                        loading = false,
                                        answer = prev.answer,
                                        error = answerErr,
                                        failed = true,
                                    )
                                } else {
                                    SpatialLauncherQuotaState(
                                        loading = false,
                                        answer = answer,
                                        error = if (answer.unsupported) null else answerErr,
                                        failed = isErrorOnly,
                                    )
                                }
                                cur.copy(quotaByLauncher = cur.quotaByLauncher + (cleanName to nextQuotaState))
                            }
                        }.onFailure { failure ->
                            val (_, detailErr) = SpatialMachineManagementModel.classifyFailure(failure, treat404AsNotFound = false)
                            updateMachineLocked(cleanId) { cur ->
                                val prev = cur.quotaByLauncher[cleanName]
                                // Preserve real cached quota data on refresh failure, but drop any earlier error-only answer so it cannot shadow the latest failure.
                                val preservedQuotaAnswer = prev?.answer?.takeIf { it.quota != null }
                                cur.copy(
                                    quotaByLauncher = cur.quotaByLauncher + (
                                        cleanName to SpatialLauncherQuotaState(
                                            loading = false,
                                            answer = preservedQuotaAnswer,
                                            error = detailErr,
                                            failed = true,
                                        )
                                        ),
                                )
                            }
                        }
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && quotaSeqByKey[key] == seq) {
                            quotaJobByKey.remove(key)
                            val row = state.value.machineManagement.byMachine[cleanId]
                            val q = row?.quotaByLauncher?.get(cleanName)
                            if (q?.loading == true) {
                                updateExistingMachineLocked(cleanId) { cur ->
                                    val latest = cur.quotaByLauncher[cleanName] ?: return@updateExistingMachineLocked cur
                                    cur.copy(quotaByLauncher = cur.quotaByLauncher + (cleanName to latest.copy(loading = false)))
                                }
                            }
                        }
                    }
                }
            }
            quotaJobByKey[key] = created
            created
        }
        jobToStart.start()
    }

    // ---- Hub-wide Gateway Quotas ----

    fun toggleGatewayQuotas(expectedHubGen: Long? = null) {
        var shouldLoad = false
        var loadHubGen = 0L
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isRevokedOrUnpairedLiveLocked()) return
            loadHubGen = hubGen
            val cur = state.value.machineManagement.gatewayQuotas
            val nextExpanded = !cur.expanded
            state.update {
                it.copy(
                    machineManagement = it.machineManagement.copy(
                        gatewayQuotas = cur.copy(expanded = nextExpanded),
                    ),
                )
            }
            shouldLoad = nextExpanded && !cur.loaded && !cur.loading && !cur.unsupported
        }
        if (shouldLoad) {
            refreshGatewayQuotas(forceRefresh = false, expectedHubGen = loadHubGen)
        }
    }

    fun refreshGatewayQuotas(
        forceRefresh: Boolean = true,
        expectedHubGen: Long? = null,
    ) {
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val cur = state.value.machineManagement.gatewayQuotas
            if (!forceRefresh && (cur.loading || cur.loaded)) return
            if (isDemoLocked()) {
                val demoGateways = SpatialMachineManagementModel.demoGatewayQuotas(
                    state.value.deduplicatedMachines,
                    demoStringsProvider(),
                )
                state.update {
                    it.copy(
                        machineManagement = it.machineManagement.copy(
                            gatewayQuotas = it.machineManagement.gatewayQuotas.copy(
                                loading = false,
                                loaded = true,
                                unsupported = false,
                                gateways = demoGateways,
                                error = null,
                                failed = false,
                            ),
                        ),
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            gatewayQuotasJob?.cancel(); gatewayQuotasJob = null
            val seq = ++gatewayQuotasSeq
            state.update {
                it.copy(
                    machineManagement = it.machineManagement.copy(
                        gatewayQuotas = it.machineManagement.gatewayQuotas.copy(
                            loading = true,
                            unsupported = false,
                            error = null,
                            failed = false,
                        ),
                    ),
                )
            }
            val created = scope.createLazyTrackedJob {
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        isLiveAuthorityValidLocked(hubGen, conn) && gatewayQuotasSeq == seq
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.gatewayQuotas() }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (!isLiveAuthorityValidLocked(hubGen, conn) || gatewayQuotasSeq != seq) {
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { answers ->
                            state.update {
                                it.copy(
                                    machineManagement = it.machineManagement.copy(
                                        gatewayQuotas = it.machineManagement.gatewayQuotas.copy(
                                            loading = false,
                                            loaded = true,
                                            unsupported = false,
                                            gateways = answers,
                                            error = null,
                                            failed = false,
                                        ),
                                    ),
                                )
                            }
                        }.onFailure { failure ->
                            val unsupported = SpatialMachineManagementModel.isUnsupportedRoute(failure)
                            val (_, detail) = SpatialMachineManagementModel.classifyFailure(failure, treat404AsNotFound = false)
                            state.update {
                                it.copy(
                                    machineManagement = it.machineManagement.copy(
                                        gatewayQuotas = it.machineManagement.gatewayQuotas.copy(
                                            loading = false,
                                            unsupported = unsupported,
                                            error = if (unsupported) null else detail,
                                            failed = !unsupported,
                                        ),
                                    ),
                                )
                            }
                        }
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && gatewayQuotasSeq == seq) {
                            gatewayQuotasJob = null
                            if (state.value.machineManagement.gatewayQuotas.loading) {
                                state.update {
                                    it.copy(
                                        machineManagement = it.machineManagement.copy(
                                            gatewayQuotas = it.machineManagement.gatewayQuotas.copy(loading = false),
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
            }
            gatewayQuotasJob = created
            created
        }
        jobToStart.start()
    }

    // ---- Lifecycle Actions: Reconnect, Deploy, Rename, 2-Step Remove ----

    fun reconnectMachine(
        machineId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.deduplicatedMachines.none { it.id == cleanId }) return
            val cur = state.value.machineManagement.forMachine(cleanId)
            if (cur.reconnecting || cur.removing) return
            if (isDemoLocked()) {
                state.update { current ->
                    val nextMachines = current.machines.map { row ->
                        if (row.id == cleanId) row.copy(online = true, error = null) else row
                    }
                    onReconcileMachinesLocked(current, nextMachines)
                }
                updateMachineLocked(cleanId) {
                    it.copy(
                        reconnecting = false,
                        feedback = SpatialMachineFeedback(noticeKind = SpatialMachineNoticeKind.Reconnecting),
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            reconnectJobByMachine.remove(cleanId)?.cancel()
            val seq = (reconnectSeqByMachine[cleanId] ?: 0L) + 1L
            reconnectSeqByMachine[cleanId] = seq
            updateMachineLocked(cleanId) {
                it.copy(reconnecting = true, feedback = null)
            }
            val created = scope.createLazyTrackedJob {
                var succeeded = false
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        isLiveAuthorityValidLocked(hubGen, conn) &&
                            reconnectSeqByMachine[cleanId] == seq &&
                            state.value.deduplicatedMachines.any { it.id == cleanId } &&
                            !state.value.machineManagement.forMachine(cleanId).removing
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.reconnect(cleanId) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            reconnectSeqByMachine[cleanId] != seq ||
                            state.value.deduplicatedMachines.none { it.id == cleanId }
                        ) {
                            return@createLazyTrackedJob
                        }
                        res.onSuccess {
                            succeeded = true
                            updateMachineLocked(cleanId) {
                                it.copy(
                                    reconnecting = false,
                                    feedback = SpatialMachineFeedback(noticeKind = SpatialMachineNoticeKind.Reconnecting),
                                )
                            }
                        }.onFailure { failure ->
                            val (kind, detail) = SpatialMachineManagementModel.classifyFailure(failure)
                            updateMachineLocked(cleanId) {
                                it.copy(
                                    reconnecting = false,
                                    feedback = SpatialMachineFeedback(errorKind = kind, detail = detail),
                                )
                            }
                        }
                    }
                    if (succeeded && synchronized(hubStorageLock) { isLiveAuthorityValidLocked(hubGen, conn) }) {
                        onMachinesChanged(hubGen)
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && reconnectSeqByMachine[cleanId] == seq) {
                            reconnectJobByMachine.remove(cleanId)
                            if (state.value.machineManagement.byMachine[cleanId]?.reconnecting == true) {
                                updateExistingMachineLocked(cleanId) { it.copy(reconnecting = false) }
                            }
                        }
                    }
                }
            }
            reconnectJobByMachine[cleanId] = created
            created
        }
        jobToStart.start()
    }

    fun deployMachine(
        machineId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            val cur = state.value.machineManagement.forMachine(cleanId)
            if (cur.removing || !SpatialMachineManagementModel.canTriggerDeploy(machine, cur.deploying)) return
            if (isDemoLocked()) {
                updateMachineLocked(cleanId) {
                    it.copy(
                        deploying = false,
                        feedback = SpatialMachineFeedback(noticeKind = SpatialMachineNoticeKind.DeployStarted),
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            deployJobByMachine.remove(cleanId)?.cancel()
            val seq = (deploySeqByMachine[cleanId] ?: 0L) + 1L
            deploySeqByMachine[cleanId] = seq
            updateMachineLocked(cleanId) {
                it.copy(deploying = true, feedback = null)
            }
            val created = scope.createLazyTrackedJob {
                var succeeded = false
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        val latestMachine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId }
                        isLiveAuthorityValidLocked(hubGen, conn) &&
                            deploySeqByMachine[cleanId] == seq &&
                            latestMachine != null &&
                            !latestMachine.deploying &&
                            latestMachine.canDeploy != false &&
                            !state.value.machineManagement.forMachine(cleanId).removing
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.deploy(cleanId) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            deploySeqByMachine[cleanId] != seq ||
                            state.value.deduplicatedMachines.none { it.id == cleanId }
                        ) {
                            return@createLazyTrackedJob
                        }
                        res.onSuccess {
                            succeeded = true
                            updateMachineLocked(cleanId) {
                                it.copy(
                                    deploying = false,
                                    feedback = SpatialMachineFeedback(noticeKind = SpatialMachineNoticeKind.DeployStarted),
                                )
                            }
                        }.onFailure { failure ->
                            val (kind, detail) = SpatialMachineManagementModel.classifyFailure(failure)
                            updateMachineLocked(cleanId) {
                                it.copy(
                                    deploying = false,
                                    feedback = SpatialMachineFeedback(errorKind = kind, detail = detail),
                                )
                            }
                        }
                    }
                    if (succeeded && synchronized(hubStorageLock) { isLiveAuthorityValidLocked(hubGen, conn) }) {
                        onMachinesChanged(hubGen)
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && deploySeqByMachine[cleanId] == seq) {
                            deployJobByMachine.remove(cleanId)
                            if (state.value.machineManagement.byMachine[cleanId]?.deploying == true) {
                                updateExistingMachineLocked(cleanId) { it.copy(deploying = false) }
                            }
                        }
                    }
                }
            }
            deployJobByMachine[cleanId] = created
            created
        }
        jobToStart.start()
    }

    fun openRename(
        machineId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isRevokedOrUnpairedLiveLocked()) return
            if (!SpatialMachineManagementModel.canRename(isDemoLocked(), currentHubFeaturesLocked())) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            if (state.value.machineManagement.renameDraft?.saving == true) return
            if (state.value.machineManagement.forMachine(cleanId).removing) return
            if (state.value.machineManagement.removePrompt != null && state.value.machineManagement.removePrompt?.removing != true) {
                removeConfirmSeq++
            }
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(
                        renameDraft = SpatialMachineRenameDraft(
                            machineId = cleanId,
                            draftName = machine.name,
                        ),
                        removePrompt = if (current.machineManagement.removePrompt?.removing == true) {
                            current.machineManagement.removePrompt
                        } else {
                            null
                        },
                    ),
                )
            }
        }
    }

    fun updateRenameDraft(
        machineId: String,
        draftName: String,
        expectedHubGen: Long? = null,
    ) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isRevokedOrUnpairedLiveLocked()) return
            val cur = state.value.machineManagement.renameDraft ?: return
            if (cur.machineId != machineId || cur.saving) return
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(
                        renameDraft = cur.copy(
                            draftName = draftName,
                            errorKind = null,
                            errorDetail = null,
                        ),
                    ),
                )
            }
        }
    }

    fun closeRename(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.machineManagement.renameDraft?.saving == true) return
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(renameDraft = null),
                )
            }
        }
    }

    fun submitRename(
        machineId: String,
        overrideName: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val isDemo = isDemoLocked()
            if (!isDemo && isRevokedOrUnpairedLiveLocked()) return
            if (!SpatialMachineManagementModel.canRename(isDemo, currentHubFeaturesLocked())) return
            val curDraft = state.value.machineManagement.renameDraft
            if (curDraft == null || curDraft.machineId != cleanId || curDraft.saving) return
            if (state.value.machineManagement.forMachine(cleanId).removing) return
            if (state.value.deduplicatedMachines.none { it.id == cleanId }) return
            val rawInput = overrideName ?: curDraft.draftName
            val validated = SpatialMachineManagementModel.validateRenameInput(rawInput)
            if (validated !is SpatialMachineRenameValidation.Valid) {
                state.update { current ->
                    current.copy(
                        machineManagement = current.machineManagement.copy(
                            renameDraft = curDraft.copy(
                                draftName = rawInput,
                                errorKind = SpatialMachineErrorKind.InvalidName,
                                errorDetail = null,
                            ),
                        ),
                    )
                }
                return
            }
            val normalizedName = validated.normalizedName
            if (isDemo) {
                advanceMachinesRosterAuthoritySeqLocked()
                state.update { current ->
                    val mm = current.machineManagement
                    val prev = mm.byMachine[cleanId] ?: SpatialMachineDetailManagementState()
                    val nextMachines = current.machines.map { row ->
                        if (row.id == cleanId) row.copy(name = normalizedName) else row
                    }
                    val reconciled = onReconcileMachinesLocked(current, nextMachines)
                    reconciled.copy(
                        machineManagement = mm.copy(
                            renameDraft = null,
                            byMachine = mm.byMachine + (
                                cleanId to prev.copy(
                                    feedback = SpatialMachineFeedback(noticeKind = SpatialMachineNoticeKind.Renamed),
                                )
                                ),
                        ),
                    )
                }
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            val startRosterAuthoritySeq = currentMachinesRosterAuthoritySeqLocked()
            renameJob?.cancel(); renameJob = null
            val seq = ++renameSeq
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(
                        renameDraft = curDraft.copy(
                            draftName = normalizedName,
                            saving = true,
                            errorKind = null,
                            errorDetail = null,
                        ),
                    ),
                )
            }
            val created = scope.createLazyTrackedJob {
                var succeeded = false
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        val draft = state.value.machineManagement.renameDraft
                        isLiveAuthorityValidLocked(hubGen, conn) &&
                            SpatialMachineManagementModel.canRename(isDemo = false, hubFeatures = currentHubFeaturesLocked()) &&
                            renameSeq == seq &&
                            draft != null &&
                            draft.machineId == cleanId &&
                            draft.saving &&
                            !state.value.machineManagement.forMachine(cleanId).removing &&
                            state.value.deduplicatedMachines.any { it.id == cleanId }
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.rename(cleanId, normalizedName) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (!isLiveAuthorityValidLocked(hubGen, conn) ||
                            renameSeq != seq ||
                            state.value.deduplicatedMachines.none { it.id == cleanId }
                        ) {
                            return@createLazyTrackedJob
                        }
                        if (!SpatialMachineManagementModel.canRename(isDemo = false, hubFeatures = currentHubFeaturesLocked())) {
                            state.update { current ->
                                current.copy(
                                    machineManagement = current.machineManagement.copy(
                                        renameDraft = current.machineManagement.renameDraft?.takeUnless { it.machineId == cleanId },
                                    ),
                                )
                            }
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { serverName ->
                            succeeded = true
                            val canOptimisticallyApply = currentMachinesRosterAuthoritySeqLocked() == startRosterAuthoritySeq
                            if (canOptimisticallyApply) {
                                advanceMachinesRosterAuthoritySeqLocked()
                            }
                            state.update { current ->
                                val mm = current.machineManagement
                                val prev = mm.byMachine[cleanId] ?: SpatialMachineDetailManagementState()
                                val base = if (canOptimisticallyApply) {
                                    val nextMachines = current.machines.map { row ->
                                        if (row.id == cleanId) row.copy(name = serverName) else row
                                    }
                                    onReconcileMachinesLocked(current, nextMachines)
                                } else {
                                    current
                                }
                                base.copy(
                                    machineManagement = mm.copy(
                                        renameDraft = null,
                                        byMachine = mm.byMachine + (
                                            cleanId to prev.copy(
                                                feedback = SpatialMachineFeedback(noticeKind = SpatialMachineNoticeKind.Renamed),
                                            )
                                            ),
                                    ),
                                )
                            }
                        }.onFailure { failure ->
                            val (kind, detail) = SpatialMachineManagementModel.classifyFailure(failure)
                            state.update { current ->
                                val draft = current.machineManagement.renameDraft
                                current.copy(
                                    machineManagement = current.machineManagement.copy(
                                        renameDraft = draft?.takeIf { it.machineId == cleanId }?.copy(
                                            saving = false,
                                            errorKind = kind,
                                            errorDetail = detail,
                                        ),
                                    ),
                                )
                            }
                        }
                    }
                    if (succeeded && synchronized(hubStorageLock) { isLiveAuthorityValidLocked(hubGen, conn) }) {
                        onMachinesChanged(hubGen)
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && renameSeq == seq) {
                            renameJob = null
                            val draft = state.value.machineManagement.renameDraft
                            if (draft?.machineId == cleanId && draft.saving) {
                                state.update { current ->
                                    current.copy(
                                        machineManagement = current.machineManagement.copy(
                                            renameDraft = draft.copy(saving = false),
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
            }
            renameJob = created
            created
        }
        jobToStart.start()
    }

    fun openRemoveConfirm(
        machineId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isRevokedOrUnpairedLiveLocked()) return
            if (!SpatialMachineManagementModel.canRemove(isDemoLocked(), currentHubFeaturesLocked())) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            if (state.value.machineManagement.removePrompt?.removing == true) return
            if (state.value.machineManagement.forMachine(cleanId).removing) return
            if (state.value.machineManagement.renameDraft?.let { it.machineId == cleanId && it.saving } == true) return
            val token = ++removeConfirmSeq
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(
                        removePrompt = SpatialMachineRemovePrompt(
                            machineId = cleanId,
                            displayName = machine.displayName,
                            confirmToken = token,
                        ),
                        renameDraft = if (current.machineManagement.renameDraft?.saving == true) {
                            current.machineManagement.renameDraft
                        } else {
                            null
                        },
                    ),
                )
            }
        }
    }

    fun closeRemoveConfirm(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.machineManagement.removePrompt?.removing == true) return
            removeConfirmSeq++
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(removePrompt = null),
                )
            }
        }
    }

    fun confirmRemove(
        machineId: String,
        expectedConfirmToken: Long,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        val jobToStart: Job = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val isDemo = isDemoLocked()
            if (!isDemo && isRevokedOrUnpairedLiveLocked()) return
            if (!SpatialMachineManagementModel.canRemove(isDemo, currentHubFeaturesLocked())) return
            val prompt = state.value.machineManagement.removePrompt
            if (prompt == null || prompt.machineId != cleanId || prompt.confirmToken != expectedConfirmToken || prompt.removing) {
                return
            }
            if (state.value.machineManagement.renameDraft?.let { it.machineId == cleanId && it.saving } == true) return
            val machine = state.value.deduplicatedMachines.firstOrNull { it.id == cleanId } ?: return
            if (isDemo) {
                val restartRequired = machine.id in demoRestartRequiredMachines ||
                    machine.id.equals("studio", ignoreCase = true) ||
                    machine.id.equals("mac-studio", ignoreCase = true) ||
                    (state.value.deduplicatedMachines.size > 1 && state.value.deduplicatedMachines.firstOrNull()?.id == cleanId)
                applyRemoveSuccessLocked(cleanId, restartRequired = restartRequired, canEvictMachine = true)
                return
            }
            val conn = activeLiveConnectionLocked()
            val wire = activeWireLocked() ?: return
            val scope = activeScopeLocked() ?: defaultScope
            val startRosterAuthoritySeq = currentMachinesRosterAuthoritySeqLocked()
            removeJob?.cancel(); removeJob = null
            val seq = ++removeSeq
            state.update { current ->
                val mm = current.machineManagement
                val prev = mm.byMachine[cleanId] ?: SpatialMachineDetailManagementState()
                current.copy(
                    machineManagement = mm.copy(
                        removePrompt = prompt.copy(removing = true, errorKind = null, errorDetail = null),
                        byMachine = mm.byMachine + (cleanId to prev.copy(removing = true, feedback = null)),
                    ),
                )
            }
            val created = scope.createLazyTrackedJob {
                var succeeded = false
                try {
                    val stillValid = synchronized(hubStorageLock) {
                        val activePrompt = state.value.machineManagement.removePrompt
                        isLiveAuthorityValidLocked(hubGen, conn) &&
                            SpatialMachineManagementModel.canRemove(isDemo = false, hubFeatures = currentHubFeaturesLocked()) &&
                            removeSeq == seq &&
                            activePrompt != null &&
                            activePrompt.machineId == cleanId &&
                            activePrompt.confirmToken == expectedConfirmToken &&
                            activePrompt.removing &&
                            state.value.deduplicatedMachines.any { it.id == cleanId }
                    }
                    if (!stillValid) return@createLazyTrackedJob
                    val res = runCatching { wire.remove(cleanId) }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    synchronized(hubStorageLock) {
                        if (!isLiveAuthorityValidLocked(hubGen, conn) || removeSeq != seq) {
                            return@createLazyTrackedJob
                        }
                        if (!SpatialMachineManagementModel.canRemove(isDemo = false, hubFeatures = currentHubFeaturesLocked())) {
                            removeConfirmSeq++
                            state.update { current ->
                                val mm = current.machineManagement
                                val nextBy = if (cleanId in mm.byMachine) {
                                    mm.byMachine + (cleanId to mm.byMachine.getValue(cleanId).copy(removing = false))
                                } else {
                                    mm.byMachine
                                }
                                current.copy(
                                    machineManagement = mm.copy(
                                        removePrompt = mm.removePrompt?.takeUnless { it.machineId == cleanId },
                                        byMachine = nextBy,
                                    ),
                                )
                            }
                            return@createLazyTrackedJob
                        }
                        res.onSuccess { removeResult ->
                            succeeded = true
                            val canEvict = currentMachinesRosterAuthoritySeqLocked() == startRosterAuthoritySeq
                            applyRemoveSuccessLocked(
                                machineId = cleanId,
                                restartRequired = removeResult.restartRequired,
                                canEvictMachine = canEvict,
                            )
                        }.onFailure { failure ->
                            val (kind, detail) = SpatialMachineManagementModel.classifyFailure(failure)
                            state.update { current ->
                                val mm = current.machineManagement
                                val nextBy = if (cleanId in mm.byMachine) {
                                    mm.byMachine + (cleanId to mm.byMachine.getValue(cleanId).copy(removing = false))
                                } else {
                                    mm.byMachine
                                }
                                current.copy(
                                    machineManagement = mm.copy(
                                        removePrompt = mm.removePrompt?.takeIf { it.machineId == cleanId }?.copy(
                                            removing = false,
                                            errorKind = kind,
                                            errorDetail = detail,
                                        ),
                                        byMachine = nextBy,
                                    ),
                                )
                            }
                        }
                    }
                    if (succeeded && synchronized(hubStorageLock) { isLiveAuthorityValidLocked(hubGen, conn) }) {
                        onMachinesChanged(hubGen)
                    }
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && removeSeq == seq) {
                            removeJob = null
                            val curMm = state.value.machineManagement
                            val needPromptReset = curMm.removePrompt?.machineId == cleanId && curMm.removePrompt.removing
                            val needRowReset = curMm.byMachine[cleanId]?.removing == true
                            if (needPromptReset || needRowReset) {
                                state.update { current ->
                                    val mm = current.machineManagement
                                    val nextBy = if (needRowReset && cleanId in mm.byMachine) {
                                        mm.byMachine + (cleanId to mm.byMachine.getValue(cleanId).copy(removing = false))
                                    } else {
                                        mm.byMachine
                                    }
                                    current.copy(
                                        machineManagement = mm.copy(
                                            removePrompt = if (needPromptReset) mm.removePrompt?.copy(removing = false) else mm.removePrompt,
                                            byMachine = nextBy,
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
            }
            removeJob = created
            created
        }
        jobToStart.start()
    }

    private fun applyRemoveSuccessLocked(
        machineId: String,
        restartRequired: Boolean,
        canEvictMachine: Boolean,
    ) {
        removeConfirmSeq++
        if (restartRequired) {
            if (state.value.deduplicatedMachines.none { it.id == machineId }) {
                state.update { current ->
                    val mm = current.machineManagement
                    current.copy(
                        machineManagement = mm.copy(
                            removePrompt = mm.removePrompt?.takeUnless { it.machineId == machineId },
                            globalFeedback = SpatialMachineFeedback(noticeKind = SpatialMachineNoticeKind.RemovedRestartRequired),
                        ),
                    )
                }
                return
            }
            state.update { current ->
                val mm = current.machineManagement
                val prev = mm.byMachine[machineId] ?: SpatialMachineDetailManagementState()
                current.copy(
                    machineManagement = mm.copy(
                        removePrompt = null,
                        byMachine = mm.byMachine + (
                            machineId to prev.copy(
                                removing = false,
                                restartRequired = true,
                                feedback = SpatialMachineFeedback(noticeKind = SpatialMachineNoticeKind.RemovedRestartRequired),
                            )
                            ),
                    ),
                )
            }
        } else {
            val stillPresentAfterNewerEvent = !canEvictMachine && state.value.deduplicatedMachines.any { it.id == machineId }
            if (canEvictMachine) {
                advanceMachinesRosterAuthoritySeqLocked()
            }
            if (!stillPresentAfterNewerEvent) {
                cancelJobsForMachineLocked(machineId)
                if (state.value.machineManagement.renameDraft?.machineId == machineId) {
                    renameJob?.cancel(); renameJob = null; renameSeq++
                }
            }
            state.update { current ->
                val mm = current.machineManagement
                val base = if (canEvictMachine) {
                    onReconcileMachinesLocked(current, current.machines.filterNot { it.id == machineId })
                } else {
                    current
                }
                val clearSelection = !stillPresentAfterNewerEvent && base.selectedMachineFilterId == machineId
                val nextByMachine = if (stillPresentAfterNewerEvent) {
                    val prev = mm.byMachine[machineId]
                    if (prev != null && prev.removing) {
                        mm.byMachine + (machineId to prev.copy(removing = false))
                    } else {
                        mm.byMachine
                    }
                } else {
                    mm.byMachine - machineId
                }
                base.copy(
                    selectedMachineFilterId = if (clearSelection) null else base.selectedMachineFilterId,
                    machineManagement = mm.copy(
                        removePrompt = mm.removePrompt?.takeUnless { it.machineId == machineId },
                        renameDraft = if (stillPresentAfterNewerEvent) mm.renameDraft else mm.renameDraft?.takeUnless { it.machineId == machineId },
                        byMachine = nextByMachine,
                        globalFeedback = SpatialMachineFeedback(noticeKind = SpatialMachineNoticeKind.Removed),
                    ),
                )
            }
        }
    }

    fun dismissMachineFeedback(
        machineId: String,
        expectedHubGen: Long? = null,
    ) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val cur = state.value.machineManagement.byMachine[machineId] ?: return
            if (cur.feedback == null) return
            updateExistingMachineLocked(machineId) { it.copy(feedback = null) }
        }
    }

    fun dismissGlobalFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.machineManagement.globalFeedback == null) return
            state.update { current ->
                current.copy(
                    machineManagement = current.machineManagement.copy(globalFeedback = null),
                )
            }
        }
    }
}
