package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import persona.core.contracts.WorkspaceBoardAction
import persona.core.contracts.WorkspaceBoardMutation
import persona.core.contracts.api.WorkspaceBoardActivityPageResult
import persona.core.contracts.api.WorkspaceBoardApi
import persona.core.contracts.api.WorkspaceBoardMutateResult
import persona.core.contracts.api.WorkspaceBoardSettingResult

/**
 * Generation-fenced, `mutationCommitSeq`-fenced, and `activitySeq`-fenced async coordinator
 * over [WorkspaceBoardApi].
 */
class SpatialWorkspaceBoardCoordinator(
    private val apiProvider: () -> WorkspaceBoardApi?,
    private val hubGenerationProvider: () -> Long,
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    private val stateLock = Any()
    private val _state = MutableStateFlow(SpatialWorkspaceBoardReducer.resetForHub(hubGenerationProvider()))
    val state: StateFlow<SpatialWorkspaceBoardState> = _state.asStateFlow()

    private var refreshSeq: Long = 0L
    private var mutationCommitSeq: Long = 0L
    private var activitySeq: Long = 0L

    fun onHubChanged(newGeneration: Long) {
        synchronized(stateLock) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            activitySeq += 1L
            _state.value = SpatialWorkspaceBoardReducer.resetForHub(newGeneration)
        }
    }

    fun selectColumn(columnId: String) {
        synchronized(stateLock) {
            if (_state.value.columns.any { it.id == columnId }) {
                _state.value = _state.value.copy(selectedColumnId = columnId)
            }
        }
    }

    fun setShowArchived(show: Boolean) {
        synchronized(stateLock) {
            _state.value = _state.value.copy(showArchived = show)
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
            recordUnavailable(hubGen, clearLoading = true)
            return
        }
        val (seq, startCommitSeq) = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return
            syncGenLocked(hubGen)
            val next = refreshSeq + 1L
            refreshSeq = next
            _state.value = _state.value.copy(loading = true, errorKey = null, errorDetail = null)
            next to mutationCommitSeq
        }
        try {
            val settings = withContext(ioDispatcher) { api.readSettings() }
            val board = when {
                settings is WorkspaceBoardSettingResult.Loaded && !settings.settings.enabled ->
                    persona.core.contracts.api.WorkspaceBoardReadResult.Loaded(
                        persona.core.contracts.WorkspaceBoardState(revision = 0L, canWrite = false),
                    )
                else -> withContext(ioDispatcher) { api.readBoard() }
            }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != refreshSeq || startCommitSeq != mutationCommitSeq) {
                    if (hubGen == hubGenerationProvider() && seq == refreshSeq) {
                        _state.value = _state.value.copy(loading = false)
                    }
                    return
                }
                _state.value = SpatialWorkspaceBoardReducer.applyLoaded(_state.value, hubGen, settings, board)
            }
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider() && seq == refreshSeq) {
                    _state.value = _state.value.copy(loading = false)
                }
            }
            throw ce
        } catch (error: Throwable) {
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != refreshSeq) return
                _state.value = _state.value.copy(
                    loading = false,
                    errorKey = SpatialWorkspaceBoardPolicy.ERROR_REQUEST_FAILED,
                    errorDetail = SpatialWorkspaceBoardPolicy.redact(error.message),
                )
            }
        }
    }

    suspend fun toggleBoardEnabled(enabled: Boolean): Boolean {
        val hubGen = hubGenerationProvider()
        val api = apiProvider() ?: run {
            recordUnavailable(hubGen)
            return false
        }
        val claimed = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncGenLocked(hubGen)
            if (SpatialWorkspaceBoardPolicy.BUSY_SETTINGS in _state.value.busyKeys) {
                false
            } else {
                refreshSeq += 1L
                _state.value = _state.value.copy(
                    busyKeys = _state.value.busyKeys + SpatialWorkspaceBoardPolicy.BUSY_SETTINGS,
                    loading = false,
                    errorKey = null,
                    errorDetail = null,
                )
                true
            }
        }
        if (!claimed) return false
        val result = try {
            withContext(ioDispatcher) { api.putSettings(enabled) }
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider()) {
                    _state.value = _state.value.copy(busyKeys = _state.value.busyKeys - SpatialWorkspaceBoardPolicy.BUSY_SETTINGS)
                }
            }
            throw ce
        } catch (error: Throwable) {
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return false
                _state.value = _state.value.copy(
                    busyKeys = _state.value.busyKeys - SpatialWorkspaceBoardPolicy.BUSY_SETTINGS,
                    errorKey = SpatialWorkspaceBoardPolicy.ERROR_REQUEST_FAILED,
                    errorDetail = SpatialWorkspaceBoardPolicy.redact(error.message),
                )
            }
            return false
        }

        // Phase 1: commit settings write unconditionally under hubGen fence and bump commit/refresh fences.
        val reloadFence: Pair<Long, Long>? = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            val nextBusy = _state.value.busyKeys - SpatialWorkspaceBoardPolicy.BUSY_SETTINGS
            when (result) {
                is WorkspaceBoardSettingResult.Loaded -> {
                    mutationCommitSeq += 1L
                    refreshSeq += 1L
                    if (!result.settings.enabled) {
                        _state.value = _state.value.copy(
                            busyKeys = nextBusy,
                            loaded = true,
                            supported = true,
                            settings = result.settings,
                            errorKey = null,
                            errorDetail = null,
                        )
                        null
                    } else {
                        _state.value = _state.value.copy(
                            loaded = true,
                            loading = false,
                            supported = true,
                            settings = result.settings,
                            errorKey = null,
                            errorDetail = null,
                        )
                        refreshSeq to mutationCommitSeq
                    }
                }
                is WorkspaceBoardSettingResult.Unsupported -> {
                    _state.value = _state.value.copy(
                        busyKeys = nextBusy,
                        supported = false,
                        errorKey = SpatialWorkspaceBoardPolicy.ERROR_UNSUPPORTED,
                    )
                    return false
                }
                is WorkspaceBoardSettingResult.Failed -> {
                    _state.value = _state.value.copy(
                        busyKeys = nextBusy,
                        errorKey = SpatialWorkspaceBoardPolicy.ERROR_REQUEST_FAILED,
                        errorDetail = SpatialWorkspaceBoardPolicy.redact(result.message),
                    )
                    return false
                }
            }
        }
        if (reloadFence == null) return true

        // Phase 2: follow-up board reload fenced strictly on (reloadSeq, reloadCommitSeq).
        val (reloadSeq, reloadCommitSeq) = reloadFence
        val reloadResult = try {
            Result.success(withContext(ioDispatcher) { api.readBoard() })
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider()) {
                    _state.value = _state.value.copy(busyKeys = _state.value.busyKeys - SpatialWorkspaceBoardPolicy.BUSY_SETTINGS)
                }
            }
            throw ce
        } catch (error: Throwable) {
            Result.failure(error)
        }

        return synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            val cleared = _state.value.copy(busyKeys = _state.value.busyKeys - SpatialWorkspaceBoardPolicy.BUSY_SETTINGS)
            if (reloadSeq != refreshSeq || reloadCommitSeq != mutationCommitSeq) {
                _state.value = cleared
                true
            } else if (reloadResult.isSuccess) {
                _state.value = SpatialWorkspaceBoardReducer.applyLoaded(
                    cleared,
                    hubGen,
                    result,
                    reloadResult.getOrThrow(),
                )
                true
            } else {
                _state.value = cleared.copy(
                    errorKey = SpatialWorkspaceBoardPolicy.ERROR_REQUEST_FAILED,
                    errorDetail = SpatialWorkspaceBoardPolicy.redact(reloadResult.exceptionOrNull()?.message),
                )
                false
            }
        }
    }

    suspend fun moveCard(cardId: String, targetColumnId: String): Boolean =
        mutateBoard { rev ->
            WorkspaceBoardMutation(
                revision = rev,
                action = WorkspaceBoardAction.MOVE_CARD,
                id = cardId,
                columnId = targetColumnId,
            )
        }

    suspend fun setCardPinned(cardId: String, pinned: Boolean): Boolean =
        mutateBoard { rev ->
            WorkspaceBoardMutation(
                revision = rev,
                action = WorkspaceBoardAction.UPDATE_CARD,
                id = cardId,
                pinned = pinned,
            )
        }

    suspend fun setCardArchived(cardId: String, archived: Boolean): Boolean =
        mutateBoard { rev ->
            WorkspaceBoardMutation(
                revision = rev,
                action = WorkspaceBoardAction.UPDATE_CARD,
                id = cardId,
                archived = archived,
            )
        }

    suspend fun addColumn(rawTitle: String): Boolean {
        val title = SpatialWorkspaceBoardPolicy.normalizeTitle(rawTitle)
        if (title.isEmpty()) {
            val hubGen = hubGenerationProvider()
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider()) {
                    syncGenLocked(hubGen)
                    _state.value = _state.value.copy(
                        errorKey = SpatialWorkspaceBoardPolicy.ERROR_INVALID_TITLE,
                        errorDetail = null,
                    )
                }
            }
            return false
        }
        return mutateBoard { rev ->
            WorkspaceBoardMutation(
                revision = rev,
                action = WorkspaceBoardAction.ADD_COLUMN,
                title = title,
            )
        }
    }

    suspend fun loadActivity(cardId: String? = null, limit: Int = 20): Boolean {
        val hubGen = hubGenerationProvider()
        val api = apiProvider() ?: run {
            recordUnavailable(hubGen)
            return false
        }
        val seq = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncGenLocked(hubGen)
            val next = activitySeq + 1L
            activitySeq = next
            next
        }
        return try {
            val result = withContext(ioDispatcher) { api.readActivity(limit = limit, cardId = cardId) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != activitySeq) return false
                when (result) {
                    is WorkspaceBoardActivityPageResult.Loaded -> {
                        _state.value = _state.value.copy(activityPage = result.page)
                        true
                    }
                    is WorkspaceBoardActivityPageResult.Unsupported -> false
                    is WorkspaceBoardActivityPageResult.Failed -> {
                        _state.value = _state.value.copy(
                            errorKey = SpatialWorkspaceBoardPolicy.ERROR_REQUEST_FAILED,
                            errorDetail = SpatialWorkspaceBoardPolicy.redact(result.message),
                        )
                        false
                    }
                }
            }
        } catch (ce: CancellationException) {
            throw ce
        } catch (error: Throwable) {
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != activitySeq) return false
                _state.value = _state.value.copy(
                    errorKey = SpatialWorkspaceBoardPolicy.ERROR_REQUEST_FAILED,
                    errorDetail = SpatialWorkspaceBoardPolicy.redact(error.message),
                )
            }
            false
        }
    }

    private suspend fun mutateBoard(build: (Long) -> WorkspaceBoardMutation): Boolean {
        val hubGen = hubGenerationProvider()
        val api = apiProvider() ?: run {
            recordUnavailable(hubGen)
            return false
        }
        val claimedMutation = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncGenLocked(hubGen)
            val board = _state.value.board
            if (board == null || !board.canWrite) {
                _state.value = _state.value.copy(
                    errorKey = SpatialWorkspaceBoardPolicy.ERROR_READ_ONLY,
                    errorDetail = null,
                )
                return false
            }
            if (SpatialWorkspaceBoardPolicy.BUSY_BOARD in _state.value.busyKeys) {
                null
            } else {
                refreshSeq += 1L
                _state.value = _state.value.copy(
                    busyKeys = _state.value.busyKeys + SpatialWorkspaceBoardPolicy.BUSY_BOARD,
                    loading = false,
                    errorKey = null,
                    errorDetail = null,
                )
                build(board.revision)
            }
        } ?: return false
        return try {
            val result = withContext(ioDispatcher) { api.mutateBoard(claimedMutation) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return false
                if (result is WorkspaceBoardMutateResult.Saved) {
                    mutationCommitSeq += 1L
                    refreshSeq += 1L
                }
                _state.value = SpatialWorkspaceBoardReducer.applyMutateResult(_state.value, hubGen, result)
                result is WorkspaceBoardMutateResult.Saved
            }
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider()) {
                    _state.value = _state.value.copy(busyKeys = _state.value.busyKeys - SpatialWorkspaceBoardPolicy.BUSY_BOARD)
                }
            }
            throw ce
        } catch (error: Throwable) {
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return false
                _state.value = _state.value.copy(
                    busyKeys = _state.value.busyKeys - SpatialWorkspaceBoardPolicy.BUSY_BOARD,
                    errorKey = SpatialWorkspaceBoardPolicy.ERROR_REQUEST_FAILED,
                    errorDetail = SpatialWorkspaceBoardPolicy.redact(error.message),
                )
            }
            false
        }
    }

    private fun recordUnavailable(hubGen: Long, clearLoading: Boolean = false) {
        synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return
            syncGenLocked(hubGen)
            if (clearLoading) refreshSeq += 1L
            _state.value = _state.value.copy(
                loading = if (clearLoading) false else _state.value.loading,
                errorKey = SpatialWorkspaceBoardPolicy.ERROR_HUB_UNAVAILABLE,
                errorDetail = null,
            )
        }
    }

    private fun syncGenLocked(currentGen: Long) {
        if (_state.value.hubGeneration != currentGen) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            activitySeq += 1L
            _state.value = SpatialWorkspaceBoardReducer.resetForHub(currentGen)
        }
    }
}
