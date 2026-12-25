package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import persona.core.contracts.api.AttentionUpdateRequest
import persona.core.contracts.api.PushGradingApi

/**
 * Scope-fenced (`hubGeneration` + `managerScope`) and mutation-commit-fenced async coordinator
 * over [PushGradingApi].
 *
 * Any `refresh()` that started before a mutation committed is discarded via [mutationCommitSeq]
 * so stale server snapshots can never overwrite a just-saved setting.
 */
class SpatialPushGradingCoordinator(
    private val apiProvider: () -> PushGradingApi?,
    private val hubGenerationProvider: () -> Long,
    private val managerScopeProvider: () -> String? = { null },
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    private val stateLock = Any()
    private val _state = MutableStateFlow(
        SpatialPushGradingReducer.resetForScope(
            hubGeneration = hubGenerationProvider(),
            managerScope = managerScopeProvider(),
        ),
    )
    val state: StateFlow<SpatialPushGradingState> = _state.asStateFlow()

    private var refreshSeq: Long = 0L
    private var mutationCommitSeq: Long = 0L

    fun onScopeChanged(newGeneration: Long, newManagerScope: String?) {
        synchronized(stateLock) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            _state.value = SpatialPushGradingReducer.resetForScope(newGeneration, newManagerScope)
        }
    }

    fun dismissError() {
        synchronized(stateLock) {
            _state.value = _state.value.copy(errorKey = null, errorDetail = null)
        }
    }

    suspend fun refresh() {
        val hubGen = hubGenerationProvider()
        val scope = normalizedScope(managerScopeProvider())
        val api = apiProvider()
        if (api == null) {
            synchronized(stateLock) {
                if (!isCurrentScope(hubGen, scope)) return
                syncScopeLocked(hubGen, scope)
                refreshSeq += 1L
                _state.value = SpatialPushGradingReducer.applyError(
                    state = _state.value,
                    hubGeneration = hubGen,
                    managerScope = scope,
                    errorKey = SpatialPushGradingPolicy.ERROR_HUB_UNAVAILABLE,
                    errorDetail = null,
                    clearLoading = true,
                )
            }
            return
        }
        val (seq, startCommitSeq) = synchronized(stateLock) {
            if (!isCurrentScope(hubGen, scope)) return
            syncScopeLocked(hubGen, scope)
            val nextSeq = refreshSeq + 1L
            refreshSeq = nextSeq
            _state.value = _state.value.copy(loading = true, errorKey = null, errorDetail = null)
            nextSeq to mutationCommitSeq
        }
        try {
            val enabled = withContext(ioDispatcher) { api.pushGradingEnabled() }
            val intercepts = withContext(ioDispatcher) { api.heldPushes()?.intercepts }
            val attention = withContext(ioDispatcher) { api.attentionMode(scope) }
            val urgent = withContext(ioDispatcher) { api.urgentCallRing(scope) }
            val prefs = withContext(ioDispatcher) { api.workspaceAttentionPrefs(scope) }
            synchronized(stateLock) {
                if (!isCurrentScope(hubGen, scope) || seq != refreshSeq || startCommitSeq != mutationCommitSeq) {
                    if (isCurrentScope(hubGen, scope) && seq == refreshSeq) {
                        _state.value = _state.value.copy(loading = false)
                    }
                    return
                }
                _state.value = SpatialPushGradingReducer.applySnapshot(
                    state = _state.value,
                    hubGeneration = hubGen,
                    managerScope = scope,
                    pushGradingEnabled = enabled,
                    heldPushes = intercepts,
                    attentionStatus = attention,
                    urgentCallStatus = urgent,
                    workspacePrefs = prefs,
                )
            }
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (isCurrentScope(hubGen, scope) && seq == refreshSeq) {
                    _state.value = _state.value.copy(loading = false)
                }
            }
            throw ce
        } catch (error: Throwable) {
            val (key, detail) = SpatialPushGradingPolicy.mapFailure(error)
            synchronized(stateLock) {
                if (!isCurrentScope(hubGen, scope) || seq != refreshSeq) return
                _state.value = SpatialPushGradingReducer.applyError(
                    state = _state.value,
                    hubGeneration = hubGen,
                    managerScope = scope,
                    errorKey = key,
                    errorDetail = detail,
                    clearLoading = true,
                )
            }
        }
    }

    suspend fun setPushGradingEnabled(enabled: Boolean): Boolean {
        val hubGen = hubGenerationProvider()
        val scope = normalizedScope(managerScopeProvider())
        return runKeyedMutation(hubGen, scope, SpatialPushGradingPolicy.BUSY_PUSH_GRADING) { api ->
            val confirmed = withContext(ioDispatcher) { api.setPushGradingEnabled(enabled) }
            synchronized(stateLock) {
                if (!isCurrentScope(hubGen, scope)) return@runKeyedMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialPushGradingReducer.applyPushGrading(_state.value, hubGen, scope, confirmed)
            }
            true
        }
    }

    suspend fun setAttentionMode(mode: String, minutes: Int? = null): Boolean {
        val hubGen = hubGenerationProvider()
        val scope = normalizedScope(managerScopeProvider())
        if (!SpatialPushGradingPolicy.isValidMode(mode)) {
            recordLocalError(hubGen, scope, SpatialPushGradingPolicy.ERROR_INVALID_MODE)
            return false
        }
        val (currentStatus, supported) = synchronized(stateLock) {
            if (!isCurrentScope(hubGen, scope)) return false
            syncScopeLocked(hubGen, scope)
            _state.value.attentionStatus to _state.value.attentionSupported
        }
        if (currentStatus == null || !supported || !currentStatus.canWrite) {
            recordLocalError(
                hubGen,
                scope,
                if (currentStatus == null || !supported) SpatialPushGradingPolicy.ERROR_ATTENTION_UNAVAILABLE
                else SpatialPushGradingPolicy.ERROR_ATTENTION_READ_ONLY,
            )
            return false
        }
        val maxMinutes = currentStatus.maxMinutes
        val effectiveMinutes = SpatialPushGradingPolicy.resolveAttentionMinutes(mode, minutes, maxMinutes)
        if (!SpatialPushGradingPolicy.isValidAttentionMinutes(effectiveMinutes, maxMinutes, mode)) {
            recordLocalError(hubGen, scope, SpatialPushGradingPolicy.ERROR_INVALID_MINUTES)
            return false
        }
        return runKeyedMutation(hubGen, scope, SpatialPushGradingPolicy.BUSY_ATTENTION) { api ->
            val updated = withContext(ioDispatcher) {
                api.setAttentionMode(AttentionUpdateRequest(mode = mode, minutes = effectiveMinutes), scope)
            }
            synchronized(stateLock) {
                if (!isCurrentScope(hubGen, scope)) return@runKeyedMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialPushGradingReducer.applyAttention(_state.value, hubGen, scope, updated)
            }
            true
        }
    }

    suspend fun setUrgentCallRingComputers(ringComputers: Boolean): Boolean {
        val hubGen = hubGenerationProvider()
        val scope = normalizedScope(managerScopeProvider())
        val current = synchronized(stateLock) {
            if (!isCurrentScope(hubGen, scope)) return false
            syncScopeLocked(hubGen, scope)
            _state.value.urgentCallStatus
        } ?: run {
            recordLocalError(hubGen, scope, SpatialPushGradingPolicy.ERROR_URGENT_UNAVAILABLE)
            return false
        }
        if (!current.canWrite) {
            recordLocalError(hubGen, scope, SpatialPushGradingPolicy.ERROR_URGENT_UNAVAILABLE)
            return false
        }
        return runKeyedMutation(hubGen, scope, SpatialPushGradingPolicy.BUSY_URGENT_CALL) { api ->
            val updated = withContext(ioDispatcher) {
                api.setUrgentCallRingComputers(current, ringComputers, scope)
            }
            synchronized(stateLock) {
                if (!isCurrentScope(hubGen, scope)) return@runKeyedMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialPushGradingReducer.applyUrgentCall(_state.value, hubGen, scope, updated)
            }
            true
        }
    }

    suspend fun saveDigestWindow(minutes: Int): Boolean {
        val hubGen = hubGenerationProvider()
        val scope = normalizedScope(managerScopeProvider())
        if (!SpatialPushGradingPolicy.isValidDigestWindow(minutes)) {
            recordLocalError(hubGen, scope, SpatialPushGradingPolicy.ERROR_INVALID_DIGEST)
            return false
        }
        val supported = synchronized(stateLock) {
            if (!isCurrentScope(hubGen, scope)) return false
            syncScopeLocked(hubGen, scope)
            _state.value.workspacePrefsSupported
        }
        if (!supported) return false
        return runKeyedMutation(hubGen, scope, SpatialPushGradingPolicy.BUSY_DIGEST_WINDOW) { api ->
            val result = withContext(ioDispatcher) { api.saveWorkspaceDigestWindow(minutes, scope) }
            synchronized(stateLock) {
                if (!isCurrentScope(hubGen, scope)) return@runKeyedMutation false
                if (result != null) {
                    mutationCommitSeq += 1L
                    refreshSeq += 1L
                    _state.value = SpatialPushGradingReducer.applyDigestWindow(
                        _state.value,
                        hubGen,
                        scope,
                        result.digestWindowMinutes ?: minutes,
                    )
                } else {
                    _state.value = SpatialPushGradingReducer.applyError(
                        state = _state.value,
                        hubGeneration = hubGen,
                        managerScope = scope,
                        errorKey = SpatialPushGradingPolicy.ERROR_DIGEST_UNAVAILABLE,
                        errorDetail = null,
                        clearingBusyKey = SpatialPushGradingPolicy.BUSY_DIGEST_WINDOW,
                    )
                }
            }
            result != null
        }
    }

    private suspend fun runKeyedMutation(
        hubGen: Long,
        scope: String?,
        busyKey: String,
        action: suspend (PushGradingApi) -> Boolean,
    ): Boolean {
        val api = apiProvider() ?: run {
            recordLocalError(hubGen, scope, SpatialPushGradingPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        val claimed = synchronized(stateLock) {
            if (!isCurrentScope(hubGen, scope)) return false
            syncScopeLocked(hubGen, scope)
            if (busyKey in _state.value.busyKeys) {
                false
            } else {
                refreshSeq += 1L
                _state.value = _state.value.copy(
                    busyKeys = _state.value.busyKeys + busyKey,
                    loading = false,
                    errorKey = null,
                    errorDetail = null,
                )
                true
            }
        }
        if (!claimed) return false
        return try {
            action(api)
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (isCurrentScope(hubGen, scope)) {
                    _state.value = _state.value.copy(busyKeys = _state.value.busyKeys - busyKey)
                }
            }
            throw ce
        } catch (error: Throwable) {
            val (key, detail) = SpatialPushGradingPolicy.mapFailure(error)
            synchronized(stateLock) {
                if (!isCurrentScope(hubGen, scope)) return false
                _state.value = SpatialPushGradingReducer.applyError(
                    state = _state.value,
                    hubGeneration = hubGen,
                    managerScope = scope,
                    errorKey = key,
                    errorDetail = detail,
                    clearingBusyKey = busyKey,
                )
            }
            false
        }
    }

    private fun recordLocalError(hubGen: Long, scope: String?, errorKey: String) {
        synchronized(stateLock) {
            if (!isCurrentScope(hubGen, scope)) return
            syncScopeLocked(hubGen, scope)
            _state.value = SpatialPushGradingReducer.applyError(
                state = _state.value,
                hubGeneration = hubGen,
                managerScope = scope,
                errorKey = errorKey,
                errorDetail = null,
            )
        }
    }

    private fun normalizedScope(raw: String?): String? = raw?.takeIf { it.isNotBlank() }

    private fun isCurrentScope(hubGen: Long, scope: String?): Boolean =
        hubGen == hubGenerationProvider() && scope == normalizedScope(managerScopeProvider())

    private fun syncScopeLocked(hubGen: Long, scope: String?) {
        if (_state.value.hubGeneration != hubGen || _state.value.managerScope != scope) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            _state.value = SpatialPushGradingReducer.resetForScope(hubGen, scope)
        }
    }
}
