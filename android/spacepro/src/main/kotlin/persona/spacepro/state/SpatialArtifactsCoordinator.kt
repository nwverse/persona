package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import persona.core.contracts.api.AgentShareFailure
import persona.core.contracts.api.ArtifactsApi
import persona.core.contracts.api.SharingSiteApi
import persona.core.hub.HubFailure

/**
 * Generation-fenced and `mutationCommitSeq`-fenced async coordinator over [ArtifactsApi] and
 * [SharingSiteApi].
 */
class SpatialArtifactsCoordinator(
    private val artifactsApiProvider: () -> ArtifactsApi?,
    private val sharingSiteApiProvider: () -> SharingSiteApi?,
    private val hubGenerationProvider: () -> Long,
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    private val stateLock = Any()
    private val _state = MutableStateFlow(SpatialArtifactsReducer.resetForHub(hubGenerationProvider()))
    val state: StateFlow<SpatialArtifactsState> = _state.asStateFlow()

    private var refreshSeq: Long = 0L
    private var mutationCommitSeq: Long = 0L

    fun onHubChanged(newGeneration: Long) {
        synchronized(stateLock) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            _state.value = SpatialArtifactsReducer.resetForHub(newGeneration)
        }
    }

    fun dismissError() {
        synchronized(stateLock) {
            _state.value = _state.value.copy(errorKey = null, errorDetail = null)
        }
    }

    suspend fun refresh() {
        val hubGen = hubGenerationProvider()
        val artifactsApi = artifactsApiProvider()
        if (artifactsApi == null) {
            recordError(hubGen, SpatialArtifactsPolicy.ERROR_HUB_UNAVAILABLE, clearLoading = true)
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
            val response = withContext(ioDispatcher) { artifactsApi.listArtifacts() }
            val sharingApi = sharingSiteApiProvider()
            var sharingSupported = sharingApi != null
            val site = if (sharingApi != null) {
                try {
                    withContext(ioDispatcher) { sharingApi.site() }
                } catch (ce: CancellationException) {
                    throw ce
                } catch (e: AgentShareFailure) {
                    if (e.status == 404 || e.status == 405 || e.status == 501 ||
                        e.code in setOf("route_not_found", "method_not_allowed", "not_implemented", "hub_outdated")
                    ) {
                        sharingSupported = false
                        null
                    } else {
                        null
                    }
                } catch (e: HubFailure) {
                    if (e.status == 404 || e.status == 405 || e.status == 501) {
                        sharingSupported = false
                        null
                    } else {
                        null
                    }
                }
            } else {
                null
            }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != refreshSeq || startCommitSeq != mutationCommitSeq) {
                    if (hubGen == hubGenerationProvider() && seq == refreshSeq) {
                        _state.value = _state.value.copy(loading = false)
                    }
                    return
                }
                _state.value = SpatialArtifactsReducer.applyLoaded(
                    _state.value,
                    hubGen,
                    response.artifacts,
                    response.globallyPaused,
                    site,
                    sharingSupported,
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
            val (key, detail) = SpatialArtifactsPolicy.mapFailure(error, fromList = true)
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider() || seq != refreshSeq) return
                _state.value = if (key == SpatialArtifactsPolicy.ERROR_UNSUPPORTED) {
                    _state.value.copy(
                        loaded = true,
                        loading = false,
                        supported = false,
                        errorKey = null,
                        errorDetail = null,
                    )
                } else {
                    SpatialArtifactsReducer.applyError(_state.value, hubGen, key, detail, clearLoading = true)
                }
            }
        }
    }

    suspend fun revokeArtifact(artifactId: String): Boolean {
        val hubGen = hubGenerationProvider()
        val api = artifactsApiProvider() ?: run {
            recordError(hubGen, SpatialArtifactsPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        return runKeyedMutation(hubGen, SpatialArtifactsPolicy.busyArtifact(artifactId)) {
            val current = synchronized(stateLock) { _state.value.artifacts.firstOrNull { it.artifactId == artifactId } }
                ?: return@runKeyedMutation false
            val updated = withContext(ioDispatcher) { api.revokeArtifact(artifactId, current.revision) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runKeyedMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialArtifactsReducer.applyUpdated(_state.value, hubGen, updated)
            }
            true
        }
    }

    suspend fun republishArtifact(artifactId: String, expiresInDays: Int = 7): Boolean {
        val hubGen = hubGenerationProvider()
        val api = artifactsApiProvider() ?: run {
            recordError(hubGen, SpatialArtifactsPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        return runKeyedMutation(hubGen, SpatialArtifactsPolicy.busyArtifact(artifactId)) {
            val current = synchronized(stateLock) { _state.value.artifacts.firstOrNull { it.artifactId == artifactId } }
                ?: return@runKeyedMutation false
            val updated = withContext(ioDispatcher) { api.republishArtifact(artifactId, current.revision, expiresInDays) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runKeyedMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialArtifactsReducer.applyUpdated(_state.value, hubGen, updated)
            }
            true
        }
    }

    suspend fun deleteArtifact(artifactId: String): Boolean {
        val hubGen = hubGenerationProvider()
        val api = artifactsApiProvider() ?: run {
            recordError(hubGen, SpatialArtifactsPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        return runKeyedMutation(hubGen, SpatialArtifactsPolicy.busyArtifact(artifactId)) {
            val current = synchronized(stateLock) { _state.value.artifacts.firstOrNull { it.artifactId == artifactId } }
                ?: return@runKeyedMutation false
            if (!SpatialArtifactsPolicy.canDelete(current)) {
                synchronized(stateLock) {
                    if (hubGen == hubGenerationProvider()) {
                        _state.value = SpatialArtifactsReducer.applyError(
                            _state.value,
                            hubGen,
                            SpatialArtifactsPolicy.ERROR_NOT_REVOKED,
                            null,
                            clearingBusyKey = SpatialArtifactsPolicy.busyArtifact(artifactId),
                        )
                    }
                }
                return@runKeyedMutation false
            }
            withContext(ioDispatcher) { api.permanentDeleteArtifact(artifactId, current.revision) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runKeyedMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = SpatialArtifactsReducer.applyDeleted(_state.value, hubGen, artifactId)
            }
            true
        }
    }

    suspend fun updateSharingOrigin(rawOrigin: String): Boolean {
        val hubGen = hubGenerationProvider()
        if (!SpatialArtifactsPolicy.isValidSharingOrigin(rawOrigin)) {
            recordError(hubGen, SpatialArtifactsPolicy.ERROR_INVALID_ORIGIN)
            return false
        }
        val api = sharingSiteApiProvider() ?: run {
            recordError(hubGen, SpatialArtifactsPolicy.ERROR_HUB_UNAVAILABLE)
            return false
        }
        return runKeyedMutation(hubGen, SpatialArtifactsPolicy.BUSY_SHARING_SITE) {
            val site = synchronized(stateLock) { _state.value.sharingSite }
            if (site != null && !site.canEdit) {
                synchronized(stateLock) {
                    if (hubGen == hubGenerationProvider()) {
                        _state.value = SpatialArtifactsReducer.applyError(
                            _state.value,
                            hubGen,
                            SpatialArtifactsPolicy.ERROR_SHARING_READ_ONLY,
                            null,
                            clearingBusyKey = SpatialArtifactsPolicy.BUSY_SHARING_SITE,
                        )
                    }
                }
                return@runKeyedMutation false
            }
            val updated = withContext(ioDispatcher) { api.setSite(rawOrigin.trim()) }
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return@runKeyedMutation false
                mutationCommitSeq += 1L
                refreshSeq += 1L
                _state.value = _state.value.copy(
                    busyKeys = _state.value.busyKeys - SpatialArtifactsPolicy.BUSY_SHARING_SITE,
                    sharingSite = updated,
                    sharingSupported = true,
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
            val ok = action()
            if (!ok) {
                synchronized(stateLock) {
                    if (hubGen == hubGenerationProvider()) {
                        _state.value = _state.value.copy(busyKeys = _state.value.busyKeys - busyKey)
                    }
                }
            }
            ok
        } catch (ce: CancellationException) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider()) {
                    _state.value = _state.value.copy(busyKeys = _state.value.busyKeys - busyKey)
                }
            }
            throw ce
        } catch (error: Throwable) {
            val (key, detail) = SpatialArtifactsPolicy.mapFailure(error, fromList = false)
            synchronized(stateLock) {
                if (hubGen != hubGenerationProvider()) return false
                _state.value = SpatialArtifactsReducer.applyError(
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

    private fun recordError(hubGen: Long, key: String, clearLoading: Boolean = false) {
        synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return
            syncGenLocked(hubGen)
            if (clearLoading) refreshSeq += 1L
            _state.value = SpatialArtifactsReducer.applyError(_state.value, hubGen, key, null, clearLoading = clearLoading)
        }
    }

    private fun syncGenLocked(currentGen: Long) {
        if (_state.value.hubGeneration != currentGen) {
            refreshSeq += 1L
            mutationCommitSeq += 1L
            _state.value = SpatialArtifactsReducer.resetForHub(currentGen)
        }
    }
}
