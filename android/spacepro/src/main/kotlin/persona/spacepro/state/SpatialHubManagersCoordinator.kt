package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import persona.core.contracts.api.HubManagers

/**
 * Generation-fenced async coordinator for Hub Managers (`/api/v1/managers`).
 *
 * Guarantees:
 * - Stale responses from a previous [hubGeneration] never mutate the active Hub state.
 * - Switching Hubs wipes any in-memory one-time install code immediately.
 * - Per-manager mutations serialize via [SpatialHubManagersState.busyManagerIds] so rapid double-taps
 *   cannot issue duplicate `delete`, `restart`, `makeDefault`, `setHide`, `rename`, or `newCode` calls.
 * - Older `refresh()` or `setHide()` follow-up roster reads cannot overwrite newer refreshes or mutations
 *   (`refreshSeq` fencing).
 */
class SpatialHubManagersCoordinator(
    private val apiProvider: () -> HubManagers?,
    private val hubGenerationProvider: () -> Long,
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    private val stateLock = Any()
    private val _state = MutableStateFlow(
        SpatialHubManagersReducer.resetForHub(hubGenerationProvider()),
    )
    val state: StateFlow<SpatialHubManagersState> = _state.asStateFlow()

    private var refreshSeq: Long = 0L
    private var mutationCommitSeq: Long = 0L

    fun onHubChanged(newGeneration: Long) {
        synchronized(stateLock) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            _state.value = SpatialHubManagersReducer.resetForHub(newGeneration)
        }
    }

    fun dismissInstallCode() {
        synchronized(stateLock) {
            _state.value = _state.value.copy(activeInstallCode = null)
        }
    }

    fun dismissError() {
        synchronized(stateLock) {
            _state.value = _state.value.copy(errorKey = null, errorDetail = null)
        }
    }

    suspend fun refresh() {
        val hubGen = hubGenerationProvider()
        val api = apiProvider()
        if (api == null) {
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return
                syncHubGenerationLocked(hubGen)
                refreshSeq += 1L
                _state.value = SpatialHubManagersReducer.applyError(
                    state = _state.value,
                    hubGeneration = hubGen,
                    errorKey = SpatialHubManagersPolicy.ERROR_HUB_UNAVAILABLE,
                    errorDetail = null,
                    clearLoading = true,
                )
            }
            return
        }
        val (seq, startCommitSeq) = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return
            syncHubGenerationLocked(hubGen)
            val nextSeq = refreshSeq + 1L
            refreshSeq = nextSeq
            _state.value = _state.value.copy(loading = true, errorKey = null, errorDetail = null)
            nextSeq to mutationCommitSeq
        }
        try {
            val roster = withContext(ioDispatcher) { api.roster() }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != refreshSeq || startCommitSeq != mutationCommitSeq) {
                    if (hubGen == hubGenerationProvider() && seq == refreshSeq) {
                        _state.value = _state.value.copy(loading = false)
                    }
                    return
                }
                _state.value = SpatialHubManagersReducer.applyRoster(_state.value, hubGen, roster)
            }
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider() && seq == refreshSeq) {
                    _state.value = _state.value.copy(loading = false)
                }
            }
            throw ce
        } catch (error: Throwable) {
            val knownSecret = synchronized(stateLock) { _state.value.activeInstallCode?.code }
            val (key, detail) = SpatialHubManagersPolicy.mapFailure(
                error = error,
                fromRoster = true,
                knownSecret = knownSecret,
            )
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != refreshSeq) return
                _state.value = if (key == SpatialHubManagersPolicy.ERROR_UNSUPPORTED) {
                    SpatialHubManagersReducer.applyUnsupported(_state.value, hubGen)
                } else {
                    SpatialHubManagersReducer.applyError(
                        state = _state.value,
                        hubGeneration = hubGen,
                        errorKey = key,
                        errorDetail = detail,
                        clearLoading = true,
                    )
                }
            }
        }
    }

    suspend fun createManager(rawName: String): Boolean {
        val hubGen = hubGenerationProvider()
        val name = SpatialHubManagersPolicy.validateName(rawName) ?: run {
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return false
                syncHubGenerationLocked(hubGen)
                _state.value = SpatialHubManagersReducer.applyError(
                    state = _state.value,
                    hubGeneration = hubGen,
                    errorKey = SpatialHubManagersPolicy.ERROR_INVALID_NAME,
                    errorDetail = null,
                )
            }
            return false
        }
        val api = apiProvider() ?: run {
            recordUnavailable(hubGen)
            return false
        }
        val started = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncHubGenerationLocked(hubGen)
            if (_state.value.creating || !_state.value.supported) {
                false
            } else {
                refreshSeq += 1L
                _state.value = _state.value.copy(creating = true, loading = false, errorKey = null, errorDetail = null)
                true
            }
        }
        if (!started) return false
        return try {
            val code = withContext(ioDispatcher) { api.create(name) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialHubManagersReducer.applyCreated(_state.value, hubGen, code, name)
            }
            true
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider()) {
                    _state.value = _state.value.copy(creating = false)
                }
            }
            throw ce
        } catch (error: Throwable) {
            handleMutationFailure(hubGen, error, clearCreating = true)
            false
        }
    }

    suspend fun issueNewCode(managerId: String): Boolean {
        val hubGen = hubGenerationProvider()
        val allowed = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncHubGenerationLocked(hubGen)
            val row = _state.value.managers.firstOrNull { it.id == managerId }
            _state.value.supported && row != null && SpatialHubManagersPolicy.canIssueNewCode(row)
        }
        if (!allowed) return false
        return runManagerMutation(hubGen, managerId) { api, _ ->
            val code = withContext(ioDispatcher) { api.newCode(managerId) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runManagerMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialHubManagersReducer.applyNewCode(_state.value, hubGen, managerId, code)
            }
            true
        }
    }

    suspend fun renameManager(managerId: String, rawName: String): Boolean {
        val hubGen = hubGenerationProvider()
        val name = SpatialHubManagersPolicy.validateName(rawName) ?: run {
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return false
                syncHubGenerationLocked(hubGen)
                _state.value = SpatialHubManagersReducer.applyError(
                    state = _state.value,
                    hubGeneration = hubGen,
                    errorKey = SpatialHubManagersPolicy.ERROR_INVALID_NAME,
                    errorDetail = null,
                )
            }
            return false
        }
        val exists = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncHubGenerationLocked(hubGen)
            _state.value.supported && _state.value.managers.any { it.id == managerId }
        }
        if (!exists) return false
        return runManagerMutation(hubGen, managerId) { api, _ ->
            val updated = withContext(ioDispatcher) { api.rename(managerId, name) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runManagerMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialHubManagersReducer.applyUpdated(_state.value, hubGen, updated)
            }
            true
        }
    }

    suspend fun makeDefault(managerId: String): Boolean {
        val hubGen = hubGenerationProvider()
        val allowed = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncHubGenerationLocked(hubGen)
            val row = _state.value.managers.firstOrNull { it.id == managerId }
            _state.value.supported && row != null &&
                SpatialHubManagersPolicy.canMakeDefault(row, _state.value.effectiveDefaultId)
        }
        if (!allowed) return false
        return runManagerMutation(hubGen, managerId) { api, _ ->
            val updated = withContext(ioDispatcher) { api.makeDefault(managerId) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runManagerMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialHubManagersReducer.applyUpdated(_state.value, hubGen, updated)
            }
            true
        }
    }

    suspend fun setHide(managerId: String, hide: Boolean): Boolean {
        val hubGen = hubGenerationProvider()
        val allowed = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncHubGenerationLocked(hubGen)
            val row = _state.value.managers.firstOrNull { it.id == managerId }
            _state.value.supported && row != null &&
                SpatialHubManagersPolicy.canToggleHide(row, _state.value.effectiveDefaultId)
        }
        if (!allowed) return false
        return runManagerMutation(hubGen, managerId) { api, claimedSeq ->
            withContext(ioDispatcher) { api.setHide(managerId, hide) }
            val commitSeq = synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runManagerMutation false
                mutationCommitSeq += 1L
                _state.value = SpatialHubManagersReducer.applyHideUpdated(_state.value, hubGen, managerId, hide)
                mutationCommitSeq
            }
            val refreshed = try {
                withContext(ioDispatcher) { api.roster() }
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: Throwable) {
                // setHide already succeeded and local hide state is updated.
                return@runManagerMutation true
            }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runManagerMutation false
                if (claimedSeq == refreshSeq && commitSeq == mutationCommitSeq) {
                    _state.value = SpatialHubManagersReducer.applyRoster(_state.value, hubGen, refreshed)
                }
            }
            true
        }
    }

    suspend fun deleteManager(managerId: String): Boolean {
        val hubGen = hubGenerationProvider()
        val allowed = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncHubGenerationLocked(hubGen)
            val row = _state.value.managers.firstOrNull { it.id == managerId }
            _state.value.supported && row != null &&
                SpatialHubManagersPolicy.canDelete(row, _state.value.effectiveDefaultId)
        }
        if (!allowed) return false
        return runManagerMutation(hubGen, managerId) { api, _ ->
            withContext(ioDispatcher) { api.delete(managerId) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runManagerMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialHubManagersReducer.applyDeleted(_state.value, hubGen, managerId)
            }
            true
        }
    }

    suspend fun restartManager(managerId: String): Boolean {
        val hubGen = hubGenerationProvider()
        val allowed = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncHubGenerationLocked(hubGen)
            val row = _state.value.managers.firstOrNull { it.id == managerId }
            _state.value.supported && row != null && SpatialHubManagersPolicy.canRestart(row)
        }
        if (!allowed) return false
        return runManagerMutation(hubGen, managerId, fromRestart = true) { api, _ ->
            val result = withContext(ioDispatcher) { api.restart(managerId) }
            if (!result.ok) {
                synchronized(stateLock) {
                    if (hubGen != hubGenerationProvider()) return@runManagerMutation false
                    _state.value = SpatialHubManagersReducer.applyError(
                        state = _state.value,
                        hubGeneration = hubGen,
                        errorKey = SpatialHubManagersPolicy.ERROR_REQUEST_FAILED,
                        errorDetail = "restart_rejected",
                        clearingManagerId = managerId,
                    )
                }
                return@runManagerMutation false
            }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runManagerMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialHubManagersReducer.applyRestarted(_state.value, hubGen, managerId, result)
            }
            true
        }
    }

    private suspend fun runManagerMutation(
        hubGen: Long,
        managerId: String,
        fromRestart: Boolean = false,
        action: suspend (HubManagers, Long) -> Boolean,
    ): Boolean {
        val api = apiProvider() ?: run {
            recordUnavailable(hubGen)
            return false
        }
        val claimedSeq = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncHubGenerationLocked(hubGen)
            if (managerId in _state.value.busyManagerIds || !_state.value.supported) {
                null
            } else {
                val nextSeq = refreshSeq + 1L
                refreshSeq = nextSeq
                _state.value = _state.value.copy(
                    busyManagerIds = _state.value.busyManagerIds + managerId,
                    loading = false,
                    errorKey = null,
                    errorDetail = null,
                )
                nextSeq
            }
        } ?: return false
        return try {
            action(api, claimedSeq)
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider()) {
                    _state.value = _state.value.copy(
                        busyManagerIds = _state.value.busyManagerIds - managerId,
                    )
                }
            }
            throw ce
        } catch (error: Throwable) {
            handleMutationFailure(hubGen, error, managerId = managerId, fromRestart = fromRestart)
            false
        }
    }

    private fun handleMutationFailure(
        hubGen: Long,
        error: Throwable,
        managerId: String? = null,
        clearCreating: Boolean = false,
        fromRestart: Boolean = false,
    ) {
        val knownSecret = synchronized(stateLock) { _state.value.activeInstallCode?.code }
        val (key, detail) = SpatialHubManagersPolicy.mapFailure(
            error = error,
            fromRoster = false,
            fromRestart = fromRestart,
            knownSecret = knownSecret,
        )
        synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return
            _state.value = SpatialHubManagersReducer.applyError(
                state = _state.value,
                hubGeneration = hubGen,
                errorKey = key,
                errorDetail = detail,
                clearingManagerId = managerId,
                clearCreating = clearCreating,
            )
        }
    }

    private fun recordUnavailable(hubGen: Long) {
        synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return
            syncHubGenerationLocked(hubGen)
            _state.value = SpatialHubManagersReducer.applyError(
                state = _state.value,
                hubGeneration = hubGen,
                errorKey = SpatialHubManagersPolicy.ERROR_HUB_UNAVAILABLE,
                errorDetail = null,
            )
        }
    }

    private fun syncHubGenerationLocked(currentGen: Long) {
        if (_state.value.hubGeneration != currentGen) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            _state.value = SpatialHubManagersReducer.resetForHub(currentGen)
        }
    }
}
