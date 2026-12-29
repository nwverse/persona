package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import persona.core.contracts.api.CollabDetail
import persona.core.contracts.api.CollabTransport
import persona.core.contracts.generated.ExtensionMessagingConversation
import persona.core.contracts.generated.GroupID
import persona.core.contracts.generated.GroupRunID
import persona.core.hub.HubFailure

/**
 * Generation-fenced, `mutationCommitSeq`-fenced, and `detailSeq`-fenced async coordinator over
 * [CollabTransport].
 */
class SpatialCollabCoordinator(
    private val apiProvider: () -> CollabTransport?,
    private val hubGenerationProvider: () -> Long,
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    private val stateLock = Any()
    private val _state = MutableStateFlow(SpatialCollabReducer.resetForHub(hubGenerationProvider()))
    val state: StateFlow<SpatialCollabState> = _state.asStateFlow()

    private var refreshSeq: Long = 0L
    private var mutationCommitSeq: Long = 0L
    private var detailSeq: Long = 0L

    fun onHubChanged(newGeneration: Long) {
        synchronized(stateLock) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            detailSeq += 1L
            _state.value = SpatialCollabReducer.resetForHub(newGeneration)
        }
    }

    fun dismissError() {
        synchronized(stateLock) {
            _state.value = _state.value.copy(errorKey = null, errorDetail = null)
        }
    }

    private data class RefreshSnapshot(
        val seq: Long,
        val startCommitSeq: Long,
        val selectedAtStart: GroupID?,
        val detailAtStart: Long,
    )

    suspend fun refresh() {
        val hubGen = hubGenerationProvider()
        val api = apiProvider()
        if (api == null) {
            recordError(hubGen, SpatialCollabPolicy.ERROR_HUB_UNAVAILABLE, clearLoading = true)
            return
        }
        val snap = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return
            syncGenLocked(hubGen)
            val next = refreshSeq + 1L
            refreshSeq = next
            _state.value = _state.value.copy(loading = true, errorKey = null, errorDetail = null)
            RefreshSnapshot(
                seq = next,
                startCommitSeq = mutationCommitSeq,
                selectedAtStart = _state.value.selectedGroupId,
                detailAtStart = detailSeq,
            )
        }
        var readingSettings = true
        try {
            var settings = withContext(ioDispatcher) { api.settings() }
            readingSettings = false
            var convs: List<ExtensionMessagingConversation> = if (settings.enabled) {
                try {
                    loadAllConversations(api)
                } catch (err: HubFailure) {
                    if (err.code == "collab_off") {
                        settings = settings.copy(enabled = false)
                        emptyList()
                    } else {
                        throw err
                    }
                }
            } else {
                emptyList()
            }
            var refreshedDetail: CollabDetail? = null
            var detailReconciled = false
            val selectedAtStart = snap.selectedAtStart
            if (settings.enabled && selectedAtStart != null && convs.any { it.id == selectedAtStart.raw }) {
                try {
                    refreshedDetail = withContext(ioDispatcher) { api.detail(selectedAtStart) }
                    detailReconciled = true
                } catch (err: HubFailure) {
                    when {
                        err.code == "collab_off" -> {
                            settings = settings.copy(enabled = false)
                            convs = emptyList()
                        }
                        err.status == 404 && err.code != "no_manager" -> {
                            convs = convs.filterNot { it.id == selectedAtStart.raw }
                            refreshedDetail = null
                            detailReconciled = true
                        }
                        else -> throw err
                    }
                }
            }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || snap.seq != refreshSeq || snap.startCommitSeq != mutationCommitSeq) {
                    if (hubGen == hubGenerationProvider() && snap.seq == refreshSeq) {
                        _state.value = _state.value.copy(loading = false)
                    }
                    return
                }
                val prevSelected = _state.value.selectedGroupId
                val replaceDetail = detailReconciled &&
                    detailSeq == snap.detailAtStart &&
                    prevSelected == selectedAtStart
                val nextState = SpatialCollabReducer.applyLoaded(
                    state = _state.value,
                    hubGeneration = hubGen,
                    settings = settings,
                    conversations = convs,
                    refreshedDetail = refreshedDetail,
                    replaceDetail = replaceDetail,
                )
                if (!settings.enabled || (prevSelected != null && nextState.selectedGroupId != prevSelected)) {
                    detailSeq += 1L
                }
                _state.value = nextState
            }
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider() && snap.seq == refreshSeq) {
                    _state.value = _state.value.copy(loading = false)
                }
            }
            throw ce
        } catch (error: Throwable) {
            val (key, detail) = SpatialCollabPolicy.mapFailure(error, fromSettings = readingSettings)
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || snap.seq != refreshSeq) return
                _state.value = if (key == SpatialCollabPolicy.ERROR_UNSUPPORTED) {
                    detailSeq += 1L
                    _state.value.copy(
                        loaded = true,
                        loading = false,
                        supported = false,
                        settings = null,
                        conversations = emptyList(),
                        selectedGroupId = null,
                        activeDetail = null,
                        errorKey = null,
                        errorDetail = null,
                    )
                } else {
                    SpatialCollabReducer.applyError(_state.value, hubGen, key, detail, clearLoading = true)
                }
            }
        }
    }

    suspend fun setEnabled(enabled: Boolean): Boolean {
        val hubGen = hubGenerationProvider()
        val api = apiProvider() ?: run {
            recordError(hubGen, SpatialCollabPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        val claimed = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncGenLocked(hubGen)
            val curSettings = _state.value.settings
            if (curSettings != null && !curSettings.writable) {
                _state.value = SpatialCollabReducer.applyError(_state.value, hubGen, SpatialCollabPolicy.ERROR_READ_ONLY, null)
                return false
            }
            if (SpatialCollabPolicy.BUSY_SETTINGS in _state.value.busyKeys) {
                false
            } else {
                refreshSeq += 1L
                _state.value = _state.value.copy(
                    busyKeys = _state.value.busyKeys + SpatialCollabPolicy.BUSY_SETTINGS,
                    loading = false,
                    errorKey = null,
                    errorDetail = null,
                )
                true
            }
        }
        if (!claimed) return false
        val updated = try {
            withContext(ioDispatcher) { api.setEnabled(enabled) }
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider()) {
                    _state.value = _state.value.copy(busyKeys = _state.value.busyKeys - SpatialCollabPolicy.BUSY_SETTINGS)
                }
            }
            throw ce
        } catch (error: Throwable) {
            val (key, detail) = SpatialCollabPolicy.mapFailure(error, fromSettings = false)
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return false
                _state.value = SpatialCollabReducer.applyError(
                    _state.value,
                    hubGen,
                    key,
                    detail,
                    clearingBusyKey = SpatialCollabPolicy.BUSY_SETTINGS,
                )
            }
            return false
        }

        // Phase 1: commit settings write unconditionally under hubGen fence and bump commit/detail/refresh fences.
        val reloadFence: Pair<Long, Long>? = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            mutationCommitSeq += 1L
            refreshSeq += 1L
            detailSeq += 1L
            if (!updated.enabled) {
                val cleared = _state.value.copy(busyKeys = _state.value.busyKeys - SpatialCollabPolicy.BUSY_SETTINGS)
                _state.value = SpatialCollabReducer.applyLoaded(cleared, hubGen, updated, emptyList())
                null
            } else {
                _state.value = _state.value.copy(
                    loaded = true,
                    loading = false,
                    supported = true,
                    settings = updated,
                    errorKey = null,
                    errorDetail = null,
                )
                refreshSeq to mutationCommitSeq
            }
        }
        if (reloadFence == null) return true

        // Phase 2: follow-up conversations reload fenced strictly on (reloadSeq, reloadCommitSeq).
        val (reloadSeq, reloadCommitSeq) = reloadFence
        val reloadResult = try {
            Result.success(loadAllConversations(api))
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider()) {
                    _state.value = _state.value.copy(busyKeys = _state.value.busyKeys - SpatialCollabPolicy.BUSY_SETTINGS)
                }
            }
            throw ce
        } catch (error: Throwable) {
            Result.failure(error)
        }

        return synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            val cleared = _state.value.copy(busyKeys = _state.value.busyKeys - SpatialCollabPolicy.BUSY_SETTINGS)
            if (reloadSeq != refreshSeq || reloadCommitSeq != mutationCommitSeq) {
                _state.value = cleared
                true
            } else if (reloadResult.isSuccess) {
                _state.value = SpatialCollabReducer.applyLoaded(cleared, hubGen, updated, reloadResult.getOrThrow())
                true
            } else {
                val err = reloadResult.exceptionOrNull()!!
                if (err is HubFailure && err.code == "collab_off") {
                    detailSeq += 1L
                    _state.value = SpatialCollabReducer.applyLoaded(cleared, hubGen, updated.copy(enabled = false), emptyList())
                } else {
                    val (key, detail) = SpatialCollabPolicy.mapFailure(err, fromSettings = false)
                    _state.value = SpatialCollabReducer.applyError(cleared, hubGen, key, detail)
                }
                false
            }
        }
    }

    suspend fun openGroup(group: GroupID): Boolean {
        val hubGen = hubGenerationProvider()
        val api = apiProvider() ?: run {
            recordError(hubGen, SpatialCollabPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        val seq = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncGenLocked(hubGen)
            if (_state.value.loaded && (!_state.value.supported || !_state.value.isEnabled)) return false
            val next = detailSeq + 1L
            detailSeq = next
            next
        }
        return try {
            val detail = withContext(ioDispatcher) { api.detail(group) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != detailSeq) return false
                if (_state.value.loaded && (!_state.value.supported || !_state.value.isEnabled)) return false
                _state.value = SpatialCollabReducer.applyDetail(_state.value, hubGen, detail)
            }
            true
        } catch (ce: CancellationException) {
            throw ce
        } catch (error: Throwable) {
            val (key, detail) = SpatialCollabPolicy.mapFailure(error, fromSettings = false)
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != detailSeq) return false
                if (_state.value.loaded && (!_state.value.supported || !_state.value.isEnabled)) return false
                _state.value = SpatialCollabReducer.applyError(_state.value, hubGen, key, detail)
            }
            false
        }
    }

    suspend fun startRoundtable(group: GroupID, rawTopic: String): Boolean {
        val hubGen = hubGenerationProvider()
        val topic = SpatialCollabPolicy.normalizeTopic(rawTopic)
        if (topic.isEmpty()) {
            recordError(hubGen, SpatialCollabPolicy.ERROR_INVALID_TOPIC)
            return false
        }
        val api = apiProvider() ?: run {
            recordError(hubGen, SpatialCollabPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        return runGroupMutation(hubGen, group) {
            val run = withContext(ioDispatcher) { api.roundtable(group, topic) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runGroupMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                detailSeq += 1L
                _state.value = SpatialCollabReducer.applyRunUpdated(_state.value, hubGen, group, run)
            }
            true
        }
    }

    suspend fun stopRun(group: GroupID, runId: GroupRunID): Boolean {
        val hubGen = hubGenerationProvider()
        val api = apiProvider() ?: run {
            recordError(hubGen, SpatialCollabPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        return runGroupMutation(hubGen, group) {
            val run = withContext(ioDispatcher) { api.stop(group, runId) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runGroupMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                detailSeq += 1L
                _state.value = SpatialCollabReducer.applyRunUpdated(_state.value, hubGen, group, run)
            }
            true
        }
    }

    private suspend fun runGroupMutation(
        hubGen: Long,
        group: GroupID,
        action: suspend () -> Boolean,
    ): Boolean {
        val busyKey = SpatialCollabPolicy.busyGroup(group)
        val claimed = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncGenLocked(hubGen)
            val curSettings = _state.value.settings
            if (curSettings != null && !curSettings.writable) {
                _state.value = SpatialCollabReducer.applyError(_state.value, hubGen, SpatialCollabPolicy.ERROR_READ_ONLY, null)
                return false
            }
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
            action()
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider()) {
                    _state.value = _state.value.copy(busyKeys = _state.value.busyKeys - busyKey)
                }
            }
            throw ce
        } catch (error: Throwable) {
            val (key, detail) = SpatialCollabPolicy.mapFailure(error, fromSettings = false)
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return false
                _state.value = SpatialCollabReducer.applyError(_state.value, hubGen, key, detail, clearingBusyKey = busyKey)
            }
            false
        }
    }

    private fun recordError(hubGen: Long, key: String, clearLoading: Boolean = false) {
        synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return
            syncGenLocked(hubGen)
            if (clearLoading) refreshSeq += 1L
            _state.value = SpatialCollabReducer.applyError(_state.value, hubGen, key, null, clearLoading = clearLoading)
        }
    }

    private suspend fun loadAllConversations(api: CollabTransport): List<ExtensionMessagingConversation> {
        val all = ArrayList<ExtensionMessagingConversation>()
        val seenCursors = HashSet<String>()
        var cursor: String? = null
        repeat(MAX_CONVERSATION_PAGES) {
            val page = withContext(ioDispatcher) { api.conversations(cursor) }
            all.addAll(page.conversations)
            val next = page.nextCursor?.takeIf { it.isNotBlank() } ?: return all
            if (!seenCursors.add(next)) return all
            cursor = next
        }
        return all
    }

    private fun syncGenLocked(currentGen: Long) {
        if (_state.value.hubGeneration != currentGen) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            detailSeq += 1L
            _state.value = SpatialCollabReducer.resetForHub(currentGen)
        }
    }

    private companion object {
        const val MAX_CONVERSATION_PAGES = 32
    }
}
