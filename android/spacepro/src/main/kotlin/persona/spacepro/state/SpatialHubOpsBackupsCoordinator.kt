package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import persona.core.contracts.api.ChannelChange
import persona.core.contracts.api.ChannelManagement
import persona.core.contracts.api.ChannelsUnsupported
import persona.core.contracts.api.HubOpsApi
import persona.core.hub.HubFailure

/**
 * Generation-fenced, `mutationCommitSeq`-fenced, and `explorerSeq`-fenced async coordinator over
 * [HubOpsApi] (backups) and [ChannelManagement].
 */
class SpatialHubOpsBackupsCoordinator(
    private val opsApiProvider: () -> HubOpsApi?,
    private val channelsApiProvider: () -> ChannelManagement?,
    private val hubGenerationProvider: () -> Long,
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    private val stateLock = Any()
    private val _state = MutableStateFlow(SpatialHubOpsBackupsReducer.resetForHub(hubGenerationProvider()))
    val state: StateFlow<SpatialHubOpsBackupsState> = _state.asStateFlow()

    private var refreshSeq: Long = 0L
    private var mutationCommitSeq: Long = 0L
    private var explorerSeq: Long = 0L

    fun onHubChanged(newGeneration: Long) {
        synchronized(stateLock) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            explorerSeq += 1L
            _state.value = SpatialHubOpsBackupsReducer.resetForHub(newGeneration)
        }
    }

    fun onHubUpdateStatus(status: persona.core.contracts.api.HubUpdateStatus) {
        val hubGen = hubGenerationProvider()
        synchronized(stateLock) {
            syncGenLocked(hubGen)
            _state.value = SpatialHubOpsBackupsReducer.applyUpdateStatus(_state.value, hubGen, status)
        }
    }

    fun dismissError() {
        synchronized(stateLock) {
            _state.value = _state.value.copy(errorKey = null, errorDetail = null)
        }
    }

    suspend fun refresh() {
        val hubGen = hubGenerationProvider()
        val opsApi = opsApiProvider()
        val channelsApi = channelsApiProvider()
        if (opsApi == null && channelsApi == null) {
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return
                syncGenLocked(hubGen)
                refreshSeq += 1L
                explorerSeq += 1L
                _state.value = SpatialHubOpsBackupsReducer.applyError(
                    _state.value,
                    hubGen,
                    SpatialHubOpsBackupsPolicy.ERROR_HUB_UNAVAILABLE,
                    null,
                    clearLoading = true,
                )
            }
            return
        }
        val (seq, startCommitSeq) = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return
            syncGenLocked(hubGen)
            val nextSeq = refreshSeq + 1L
            refreshSeq = nextSeq
            _state.value = _state.value.copy(loading = true, errorKey = null, errorDetail = null)
            nextSeq to mutationCommitSeq
        }
        try {
            val backups = if (opsApi != null) withContext(ioDispatcher) { opsApi.listBackups() } else emptyList()
            var channelsSupported = true
            val channels = if (channelsApi != null) {
                try {
                    withContext(ioDispatcher) { channelsApi.channels() }
                } catch (ce: CancellationException) {
                    throw ce
                } catch (_: ChannelsUnsupported) {
                    channelsSupported = false
                    null
                } catch (e: HubFailure) {
                    if (e.status == 404 && e.code == null) {
                        channelsSupported = false
                        null
                    } else {
                        throw e
                    }
                }
            } else {
                channelsSupported = false
                null
            }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != refreshSeq || startCommitSeq != mutationCommitSeq) {
                    if (hubGen == hubGenerationProvider() && seq == refreshSeq) {
                        _state.value = _state.value.copy(loading = false)
                    }
                    return
                }
                _state.value = SpatialHubOpsBackupsReducer.applyLoaded(
                    _state.value,
                    hubGen,
                    backups,
                    channels,
                    channelsSupported,
                )
            }
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider() && seq == refreshSeq) {
                    _state.value = _state.value.copy(loading = false)
                }
            }
            throw ce
        } catch (error: Throwable) {
            val (key, detail) = SpatialHubOpsBackupsPolicy.mapFailure(error)
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != refreshSeq) return
                _state.value = SpatialHubOpsBackupsReducer.applyError(
                    _state.value,
                    hubGen,
                    key,
                    detail,
                    clearLoading = true,
                )
            }
        }
    }

    suspend fun inspectBackupScope(path: String? = null): Boolean {
        val hubGen = hubGenerationProvider()
        val opsApi = opsApiProvider() ?: return false
        val seq = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncGenLocked(hubGen)
            val next = explorerSeq + 1L
            explorerSeq = next
            next
        }
        return try {
            val scope = withContext(ioDispatcher) { opsApi.backupScope(path) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != explorerSeq) return false
                _state.value = _state.value.copy(backupScope = scope, errorKey = null, errorDetail = null)
            }
            true
        } catch (ce: CancellationException) {
            throw ce
        } catch (error: Throwable) {
            val (key, detail) = SpatialHubOpsBackupsPolicy.mapFailure(error)
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != explorerSeq) return false
                _state.value = SpatialHubOpsBackupsReducer.applyError(_state.value, hubGen, key, detail)
            }
            false
        }
    }

    suspend fun inspectBackupEntries(backupId: String, path: String? = null): Boolean {
        val hubGen = hubGenerationProvider()
        val opsApi = opsApiProvider() ?: return false
        val seq = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncGenLocked(hubGen)
            val next = explorerSeq + 1L
            explorerSeq = next
            next
        }
        return try {
            val entries = withContext(ioDispatcher) { opsApi.backupEntries(backupId, path) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != explorerSeq) return false
                // Guard against resurrecting a backup ID deleted by a concurrent refresh.
                if (_state.value.loaded && _state.value.backups.none { it.id == backupId }) return false
                _state.value = _state.value.copy(
                    activeBackupId = backupId,
                    activeBackupEntries = entries,
                    errorKey = null,
                    errorDetail = null,
                )
            }
            true
        } catch (ce: CancellationException) {
            throw ce
        } catch (error: Throwable) {
            val (key, detail) = SpatialHubOpsBackupsPolicy.mapFailure(error)
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != explorerSeq) return false
                _state.value = SpatialHubOpsBackupsReducer.applyError(_state.value, hubGen, key, detail)
            }
            false
        }
    }

    suspend fun applyBackup(backupId: String): Boolean {
        val hubGen = hubGenerationProvider()
        val opsApi = opsApiProvider() ?: run {
            recordLocalError(hubGen, SpatialHubOpsBackupsPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        return runKeyedMutation(hubGen, SpatialHubOpsBackupsPolicy.busyApplyBackup(backupId)) {
            val status = withContext(ioDispatcher) { opsApi.applyBackup(backupId) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runKeyedMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                explorerSeq += 1L
                _state.value = SpatialHubOpsBackupsReducer.applyBackupApplied(_state.value, hubGen, backupId, status)
            }
            true
        }
    }

    suspend fun saveBackupSettings(directory: String?, retain: Int?): Boolean {
        val hubGen = hubGenerationProvider()
        if (!SpatialHubOpsBackupsPolicy.isValidRetain(retain)) {
            recordLocalError(hubGen, SpatialHubOpsBackupsPolicy.ERROR_INVALID_RETAIN)
            return false
        }
        if (SpatialHubOpsBackupsPolicy.hasInvalidDirectory(directory)) {
            recordLocalError(hubGen, SpatialHubOpsBackupsPolicy.ERROR_INVALID_DIRECTORY)
            return false
        }
        val opsApi = opsApiProvider() ?: run {
            recordLocalError(hubGen, SpatialHubOpsBackupsPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        val cleanDir = SpatialHubOpsBackupsPolicy.normalizeBackupDirectory(directory)
        return runKeyedMutation(hubGen, SpatialHubOpsBackupsPolicy.BUSY_BACKUPS_SETTINGS) {
            val status = withContext(ioDispatcher) { opsApi.saveBackupSettings(cleanDir, retain) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runKeyedMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                explorerSeq += 1L
                _state.value = _state.value.copy(
                    busyKeys = _state.value.busyKeys - SpatialHubOpsBackupsPolicy.BUSY_BACKUPS_SETTINGS,
                    lastApplyStatus = status,
                    lastSavedRetain = retain,
                    errorKey = null,
                    errorDetail = null,
                )
            }
            true
        }
    }

    suspend fun setChannelEnabled(channelId: String, enabled: Boolean): Boolean {
        val hubGen = hubGenerationProvider()
        val api = channelsApiProvider() ?: run {
            recordLocalError(hubGen, SpatialHubOpsBackupsPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        return runKeyedMutation(hubGen, SpatialHubOpsBackupsPolicy.busyChannel(channelId)) {
            val current = synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runKeyedMutation false
                _state.value.channels.firstOrNull { it.id == channelId }
            }
            if (current == null || !SpatialHubOpsBackupsPolicy.canToggleEnabled(current)) {
                val errKey = when {
                    current == null -> SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_NOT_FOUND
                    current.readOnly -> SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_READ_ONLY
                    else -> SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_UNAVAILABLE
                }
                synchronized(stateLock) {
                    if (hubGen == hubGenerationProvider()) {
                        _state.value = SpatialHubOpsBackupsReducer.applyError(
                            _state.value,
                            hubGen,
                            errKey,
                            null,
                            clearingBusyKey = SpatialHubOpsBackupsPolicy.busyChannel(channelId),
                        )
                    }
                }
                return@runKeyedMutation false
            }
            val detail = withContext(ioDispatcher) {
                api.update(
                    id = channelId,
                    change = ChannelChange(enabled = enabled, expectedRevision = current.revision),
                )
            }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runKeyedMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialHubOpsBackupsReducer.applyChannelUpdated(_state.value, hubGen, detail)
            }
            true
        }
    }

    suspend fun unbindChannel(channelId: String): Boolean {
        val hubGen = hubGenerationProvider()
        val api = channelsApiProvider() ?: run {
            recordLocalError(hubGen, SpatialHubOpsBackupsPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        return runKeyedMutation(hubGen, SpatialHubOpsBackupsPolicy.busyChannel(channelId)) {
            val current = synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runKeyedMutation false
                _state.value.channels.firstOrNull { it.id == channelId }
            }
            if (current == null || !SpatialHubOpsBackupsPolicy.canUnbind(current)) {
                val errKey = when {
                    current == null -> SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_NOT_FOUND
                    current.readOnly -> SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_READ_ONLY
                    else -> SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_UNAVAILABLE
                }
                synchronized(stateLock) {
                    if (hubGen == hubGenerationProvider()) {
                        _state.value = SpatialHubOpsBackupsReducer.applyError(
                            _state.value,
                            hubGen,
                            errKey,
                            null,
                            clearingBusyKey = SpatialHubOpsBackupsPolicy.busyChannel(channelId),
                        )
                    }
                }
                return@runKeyedMutation false
            }
            val detail = withContext(ioDispatcher) { api.unbind(channelId) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runKeyedMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialHubOpsBackupsReducer.applyChannelUpdated(_state.value, hubGen, detail)
            }
            true
        }
    }

    suspend fun testChannel(channelId: String): Boolean {
        val hubGen = hubGenerationProvider()
        val api = channelsApiProvider() ?: run {
            recordLocalError(hubGen, SpatialHubOpsBackupsPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        return runKeyedMutation(hubGen, SpatialHubOpsBackupsPolicy.busyChannel(channelId)) {
            val current = synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runKeyedMutation false
                _state.value.channels.firstOrNull { it.id == channelId }
            }
            if (current == null || !SpatialHubOpsBackupsPolicy.canSendTest(current)) {
                val errKey = if (current == null) {
                    SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_NOT_FOUND
                } else {
                    SpatialHubOpsBackupsPolicy.ERROR_CHANNEL_UNAVAILABLE
                }
                synchronized(stateLock) {
                    if (hubGen == hubGenerationProvider()) {
                        _state.value = SpatialHubOpsBackupsReducer.applyError(
                            _state.value,
                            hubGen,
                            errKey,
                            null,
                            clearingBusyKey = SpatialHubOpsBackupsPolicy.busyChannel(channelId),
                        )
                    }
                }
                return@runKeyedMutation false
            }
            withContext(ioDispatcher) { api.test(channelId) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runKeyedMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = _state.value.copy(
                    busyKeys = _state.value.busyKeys - SpatialHubOpsBackupsPolicy.busyChannel(channelId),
                    lastTestedChannelId = channelId,
                    errorKey = null,
                    errorDetail = null,
                )
            }
            true
        }
    }

    private suspend fun runKeyedMutation(
        hubGen: Long,
        busyKey: String,
        action: suspend () -> Boolean,
    ): Boolean {
        val claimed = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncGenLocked(hubGen)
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
            val (key, detail) = SpatialHubOpsBackupsPolicy.mapFailure(error)
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return false
                _state.value = SpatialHubOpsBackupsReducer.applyError(
                    _state.value,
                    hubGen,
                    key,
                    detail,
                    clearingBusyKey = busyKey,
                )
            }
            false
        }
    }

    private fun recordLocalError(hubGen: Long, errorKey: String) {
        synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return
            syncGenLocked(hubGen)
            _state.value = SpatialHubOpsBackupsReducer.applyError(_state.value, hubGen, errorKey, null)
        }
    }

    private fun syncGenLocked(currentGen: Long) {
        if (_state.value.hubGeneration != currentGen) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            explorerSeq += 1L
            _state.value = SpatialHubOpsBackupsReducer.resetForHub(currentGen)
        }
    }
}
