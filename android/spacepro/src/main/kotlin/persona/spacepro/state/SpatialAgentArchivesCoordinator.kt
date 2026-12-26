package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentArchives

/**
 * Generation-fenced and `mutationCommitSeq`-fenced async coordinator over [AgentArchives].
 */
class SpatialAgentArchivesCoordinator(
    private val apiProvider: () -> AgentArchives?,
    private val hubGenerationProvider: () -> Long,
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    private val stateLock = Any()
    private val _state = MutableStateFlow(SpatialAgentArchivesReducer.resetForHub(hubGenerationProvider()))
    val state: StateFlow<SpatialAgentArchivesState> = _state.asStateFlow()

    private var refreshSeq: Long = 0L
    private var mutationCommitSeq: Long = 0L

    fun onHubChanged(newGeneration: Long) {
        synchronized(stateLock) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            _state.value = SpatialAgentArchivesReducer.resetForHub(newGeneration)
        }
    }

    fun setMachineFilter(machineId: String?) {
        synchronized(stateLock) {
            _state.value = _state.value.copy(machineFilter = machineId?.trim()?.takeIf { it.isNotEmpty() })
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
            recordError(hubGen, SpatialAgentArchivesPolicy.ERROR_HUB_UNAVAILABLE, clearLoading = true)
            return
        }
        if (!api.supported) {
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return
                syncGenLocked(hubGen)
                refreshSeq += 1L
                _state.value = SpatialAgentArchivesReducer.applyLoaded(_state.value, hubGen, emptyList(), supported = false)
            }
            return
        }
        val (seq, startCommitSeq, filter) = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return
            syncGenLocked(hubGen)
            val next = refreshSeq + 1L
            refreshSeq = next
            _state.value = _state.value.copy(loading = true, errorKey = null, errorDetail = null)
            Triple(next, mutationCommitSeq, _state.value.machineFilter)
        }
        try {
            val sessions = withContext(ioDispatcher) { api.list(filter) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != refreshSeq || startCommitSeq != mutationCommitSeq) {
                    if (hubGen == hubGenerationProvider() && seq == refreshSeq) {
                        _state.value = _state.value.copy(loading = false)
                    }
                    return
                }
                _state.value = SpatialAgentArchivesReducer.applyLoaded(_state.value, hubGen, sessions, supported = true)
            }
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider() && seq == refreshSeq) {
                    _state.value = _state.value.copy(loading = false)
                }
            }
            throw ce
        } catch (error: Throwable) {
            val (key, detail) = SpatialAgentArchivesPolicy.mapFailure(error, fromList = true)
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != refreshSeq) return
                _state.value = if (key == SpatialAgentArchivesPolicy.ERROR_UNSUPPORTED) {
                    SpatialAgentArchivesReducer.applyLoaded(_state.value, hubGen, emptyList(), supported = false)
                } else {
                    SpatialAgentArchivesReducer.applyError(_state.value, hubGen, key, detail, clearLoading = true)
                }
            }
        }
    }

    suspend fun restore(key: SessionKey): Boolean {
        val hubGen = hubGenerationProvider()
        val api = apiProvider() ?: run {
            recordError(hubGen, SpatialAgentArchivesPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        if (!api.supports(key)) {
            recordError(hubGen, SpatialAgentArchivesPolicy.ERROR_UNSUPPORTED)
            return false
        }
        val claimed = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncGenLocked(hubGen)
            if (key in _state.value.busySessionKeys) {
                false
            } else {
                refreshSeq += 1L
                _state.value = _state.value.copy(
                    busySessionKeys = _state.value.busySessionKeys + key,
                    loading = false,
                    errorKey = null,
                    errorDetail = null,
                )
                true
            }
        }
        if (!claimed) return false
        return try {
            withContext(ioDispatcher) { api.restore(key) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialAgentArchivesReducer.applyRestored(_state.value, hubGen, key)
            }
            true
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider()) {
                    _state.value = _state.value.copy(busySessionKeys = _state.value.busySessionKeys - key)
                }
            }
            throw ce
        } catch (error: Throwable) {
            val (errKey, detail) = SpatialAgentArchivesPolicy.mapFailure(error, fromList = false)
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return false
                _state.value = SpatialAgentArchivesReducer.applyError(
                    _state.value,
                    hubGen,
                    errKey,
                    detail,
                    clearingKey = key,
                )
            }
            false
        }
    }

    private fun recordError(hubGen: Long, key: String, clearLoading: Boolean = false) {
        synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return
            syncGenLocked(hubGen)
            if (clearLoading) refreshSeq += 1L
            _state.value = SpatialAgentArchivesReducer.applyError(_state.value, hubGen, key, null, clearLoading = clearLoading)
        }
    }

    private fun syncGenLocked(currentGen: Long) {
        if (_state.value.hubGeneration != currentGen) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            _state.value = SpatialAgentArchivesReducer.resetForHub(currentGen)
        }
    }
}
