package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import persona.core.contracts.api.ReplyTranslationEvent
import persona.core.contracts.api.ReplyTranslationMode
import persona.core.contracts.api.TranslationTransport

/**
 * Generation-fenced, per-message sequence-fenced coordinator over [TranslationTransport].
 *
 * Supports both streaming reply translation (`startReplyTranslation` + `pollReplyTranslation` +
 * `cancelReplyTranslation`) and legacy single-shot replies (`answer.text`), enforces a bounded
 * 64-entry LRU cache, and cancels superseded or dismissed hub jobs cleanly without holding
 * [stateLock] across IO calls.
 */
class SpatialTranslationCoordinator(
    private val apiProvider: () -> TranslationTransport?,
    private val hubGenerationProvider: () -> Long,
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    private val stateLock = Any()
    private val _state = MutableStateFlow(SpatialTranslationReducer.resetForHub(hubGenerationProvider()))
    val state: StateFlow<SpatialTranslationState> = _state.asStateFlow()

    private val messageSeq = HashMap<String, Long>()
    private val activeHubJobs = HashMap<String, Pair<Long, String>>()

    fun onHubChanged(newGeneration: Long) {
        synchronized(stateLock) {
            messageSeq.clear()
            activeHubJobs.clear()
            _state.value = SpatialTranslationReducer.resetForHub(newGeneration, _state.value)
        }
    }

    fun setTargetLanguage(code: String) {
        synchronized(stateLock) {
            _state.value = SpatialTranslationReducer.applyTargetLanguage(_state.value, code)
        }
    }

    fun setDisplayMode(mode: ReplyTranslationMode) {
        synchronized(stateLock) {
            _state.value = SpatialTranslationReducer.applyDisplayMode(_state.value, mode)
        }
    }

    fun dismissError() {
        synchronized(stateLock) {
            _state.value = _state.value.copy(errorKey = null, errorDetail = null)
        }
    }

    suspend fun dismissMessage(messageId: String) {
        val normalizedId = messageId.trim()
        if (normalizedId.isEmpty()) return
        val hubGen = hubGenerationProvider()
        val api = apiProvider()
        val jobToCancel: String? = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return
            syncGenLocked(hubGen)
            messageSeq[normalizedId] = (messageSeq[normalizedId] ?: 0L) + 1L
            val active = activeHubJobs.remove(normalizedId)?.second
            _state.value = SpatialTranslationReducer.applyRemoveEntry(_state.value, hubGen, normalizedId)
            pruneMessageSeqLocked()
            active
        }
        if (jobToCancel != null && api != null) {
            cancelRemoteQuietly(api, jobToCancel)
        }
    }

    private data class ClaimedTranslation(
        val seq: Long,
        val target: String,
        val previousJobId: String?,
    )

    private data class EventBatchOutcome(
        val terminal: ReplyTranslationEvent?,
        val superseded: Boolean,
        val completedReady: Boolean,
    )

    suspend fun translateMessage(
        messageId: String,
        rawSource: String,
        targetOverride: String? = null,
        forceRefresh: Boolean = false,
    ): Boolean {
        val hubGen = hubGenerationProvider()
        val normalizedId = messageId.trim()
        val source = SpatialTranslationPolicy.normalizeSource(rawSource)
        if (normalizedId.isEmpty() || source.isEmpty()) {
            synchronized(stateLock) {
                if (hubGen == hubGenerationProvider()) {
                    syncGenLocked(hubGen)
                    _state.value = SpatialTranslationReducer.applyGlobalError(
                        _state.value,
                        hubGen,
                        SpatialTranslationPolicy.ERROR_EMPTY_SOURCE,
                        null,
                    )
                }
            }
            return false
        }

        val fingerprint = SpatialTranslationPolicy.sourceFingerprint(source)
        val api = apiProvider()

        var cacheHit = false
        val claim: ClaimedTranslation? = synchronized(stateLock) {
            if (hubGen != hubGenerationProvider()) return false
            syncGenLocked(hubGen)
            val target = SpatialTranslationPolicy.normalizeTarget(targetOverride ?: _state.value.targetLanguage)
            val existing = _state.value.entries[normalizedId]
            if (!forceRefresh &&
                existing != null &&
                existing.phase == SpatialTranslationPhase.Ready &&
                existing.targetLanguage == target &&
                existing.sourceFingerprint == fingerprint &&
                existing.renderedTranslation.isNotBlank()
            ) {
                _state.value = SpatialTranslationReducer.applyCacheHit(_state.value, hubGen, normalizedId)
                cacheHit = true
                return@synchronized null
            }
            if (api == null) {
                _state.value = SpatialTranslationReducer.applyGlobalError(
                    _state.value,
                    hubGen,
                    SpatialTranslationPolicy.ERROR_HUB_UNAVAILABLE,
                    null,
                )
                return@synchronized null
            }
            val nextSeq = (messageSeq[normalizedId] ?: 0L) + 1L
            messageSeq[normalizedId] = nextSeq
            val prevJob = activeHubJobs.remove(normalizedId)?.second
            _state.value = SpatialTranslationReducer.applyTranslating(
                _state.value,
                hubGen,
                normalizedId,
                target,
                fingerprint,
                sourceText = source,
            )
            pruneMessageSeqLocked()
            ClaimedTranslation(seq = nextSeq, target = target, previousJobId = prevJob)
        }
        if (cacheHit) return true
        if (claim == null || api == null) return false

        var remoteJobId: String? = null
        var startedStreaming = false
        try {
            claim.previousJobId?.let { cancelRemoteQuietly(api, it) }
            if (!isLive(hubGen, normalizedId, claim.seq)) return false

            var answer = withContext(ioDispatcher) { api.startReplyTranslation(source, claim.target) }
            val jobId = answer.id?.takeIf { it.isNotBlank() }

            if (!isLive(hubGen, normalizedId, claim.seq)) {
                if (jobId != null) cancelRemoteQuietly(api, jobId)
                return false
            }

            if (jobId == null) {
                val whole = answer.text?.takeIf { it.isNotBlank() }
                return synchronized(stateLock) {
                    if (!isLiveLocked(hubGen, normalizedId, claim.seq)) return false
                    if (whole == null) {
                        _state.value = SpatialTranslationReducer.applyEntryError(
                            _state.value,
                            hubGen,
                            normalizedId,
                            SpatialTranslationPolicy.ERROR_EMPTY_RESULT,
                            null,
                        )
                        false
                    } else {
                        _state.value = SpatialTranslationReducer.applyCompleted(
                            _state.value,
                            hubGen,
                            normalizedId,
                            wholeTranslation = whole,
                        )
                        _state.value.entries[normalizedId]?.phase == SpatialTranslationPhase.Ready
                    }
                }
            }

            remoteJobId = jobId
            startedStreaming = true
            val registered = synchronized(stateLock) {
                if (!isLiveLocked(hubGen, normalizedId, claim.seq)) {
                    false
                } else {
                    activeHubJobs[normalizedId] = claim.seq to jobId
                    true
                }
            }
            if (!registered) {
                cancelRemoteQuietly(api, jobId)
                return false
            }

            var cursor = 0
            var totalPolls = 0
            var consecutiveEmptyPolls = 0
            while (true) {
                val outcome = synchronized(stateLock) {
                    if (!isLiveLocked(hubGen, normalizedId, claim.seq)) {
                        return@synchronized EventBatchOutcome(terminal = null, superseded = true, completedReady = false)
                    }
                    val (updated, term) = SpatialTranslationReducer.applyStreamEvents(
                        _state.value,
                        hubGen,
                        normalizedId,
                        answer.events,
                    )
                    _state.value = updated
                    var ready = false
                    if (term != null) {
                        clearActiveJobLocked(normalizedId, claim.seq)
                        if (term.type == "done") {
                            _state.value = SpatialTranslationReducer.applyCompleted(_state.value, hubGen, normalizedId)
                            ready = _state.value.entries[normalizedId]?.phase == SpatialTranslationPhase.Ready
                        } else {
                            val detail = term.error?.takeIf { it.isNotBlank() }
                                ?: term.code?.takeIf { it.isNotBlank() }
                            _state.value = SpatialTranslationReducer.applyEntryError(
                                _state.value,
                                hubGen,
                                normalizedId,
                                SpatialTranslationPolicy.ERROR_REQUEST_FAILED,
                                detail,
                            )
                        }
                    }
                    EventBatchOutcome(terminal = term, superseded = false, completedReady = ready)
                }
                if (outcome.superseded) {
                    cancelRemoteQuietly(api, jobId)
                    return false
                }
                val termEvent = outcome.terminal
                if (termEvent != null) {
                    return termEvent.type == "done" && outcome.completedReady
                }

                val prevCursor = cursor
                cursor = maxOf(cursor, answer.next)
                if (answer.events.isEmpty() && cursor == prevCursor) {
                    consecutiveEmptyPolls += 1
                } else {
                    consecutiveEmptyPolls = 0
                }
                if (totalPolls >= MAX_TOTAL_POLLS || consecutiveEmptyPolls >= MAX_CONSECUTIVE_EMPTY_POLLS) {
                    break
                }

                totalPolls += 1
                answer = withContext(ioDispatcher) { api.pollReplyTranslation(jobId, cursor) }
                if (!isLive(hubGen, normalizedId, claim.seq)) {
                    cancelRemoteQuietly(api, jobId)
                    return false
                }
            }

            // Bounded poll limit exceeded without terminal event.
            synchronized(stateLock) {
                clearActiveJobLocked(normalizedId, claim.seq)
                if (isLiveLocked(hubGen, normalizedId, claim.seq)) {
                    _state.value = SpatialTranslationReducer.applyEntryError(
                        _state.value,
                        hubGen,
                        normalizedId,
                        SpatialTranslationPolicy.ERROR_REQUEST_FAILED,
                        "poll_timeout",
                    )
                }
            }
            cancelRemoteQuietly(api, jobId)
            return false
        } catch (ce: CancellationException) {
            val jobToCancel = synchronized(stateLock) {
                val tracked = clearActiveJobLocked(normalizedId, claim.seq)
                if (isLiveLocked(hubGen, normalizedId, claim.seq)) {
                    _state.value = SpatialTranslationReducer.applyRemoveEntry(_state.value, hubGen, normalizedId)
                }
                tracked ?: remoteJobId
            }
            if (jobToCancel != null) {
                cancelRemoteQuietly(api, jobToCancel)
            }
            throw ce
        } catch (error: Throwable) {
            val jobToCancel = synchronized(stateLock) {
                val tracked = clearActiveJobLocked(normalizedId, claim.seq)
                if (isLiveLocked(hubGen, normalizedId, claim.seq)) {
                    val (key, detail) = SpatialTranslationPolicy.mapFailure(error, fromStart = !startedStreaming)
                    _state.value = if (key == SpatialTranslationPolicy.ERROR_UNSUPPORTED) {
                        SpatialTranslationReducer.applyUnsupported(_state.value, hubGen, messageId = normalizedId)
                    } else {
                        SpatialTranslationReducer.applyEntryError(_state.value, hubGen, normalizedId, key, detail)
                    }
                }
                tracked ?: remoteJobId
            }
            if (jobToCancel != null) {
                cancelRemoteQuietly(api, jobToCancel)
            }
            return false
        }
    }

    private suspend fun cancelRemoteQuietly(api: TranslationTransport, jobId: String) {
        withContext(NonCancellable + ioDispatcher) {
            try {
                api.cancelReplyTranslation(jobId)
            } catch (_: Throwable) {
                // Best-effort remote cancellation.
            }
        }
    }

    private fun isLive(hubGen: Long, messageId: String, seq: Long): Boolean =
        synchronized(stateLock) { isLiveLocked(hubGen, messageId, seq) }

    private fun isLiveLocked(hubGen: Long, messageId: String, seq: Long): Boolean =
        hubGen == hubGenerationProvider() &&
            _state.value.hubGeneration == hubGen &&
            messageSeq[messageId] == seq &&
            messageId in _state.value.entries

    private fun clearActiveJobLocked(messageId: String, seq: Long): String? {
        val current = activeHubJobs[messageId]
        return if (current != null && current.first == seq) {
            activeHubJobs.remove(messageId)?.second
        } else {
            null
        }
    }

    private fun pruneMessageSeqLocked() {
        if (messageSeq.size <= MAX_TRACKED_SEQ_KEYS) return
        val liveIds = _state.value.entries.keys
        val iter = messageSeq.entries.iterator()
        while (iter.hasNext() && messageSeq.size > MAX_TRACKED_SEQ_KEYS) {
            val k = iter.next().key
            if (k !in liveIds && k !in activeHubJobs) {
                iter.remove()
            }
        }
    }

    private fun syncGenLocked(currentGen: Long) {
        if (_state.value.hubGeneration != currentGen) {
            messageSeq.clear()
            activeHubJobs.clear()
            _state.value = SpatialTranslationReducer.resetForHub(currentGen, _state.value)
        }
    }

    private companion object {
        const val MAX_TOTAL_POLLS = 2_000
        const val MAX_CONSECUTIVE_EMPTY_POLLS = 240
        const val MAX_TRACKED_SEQ_KEYS = 256
    }
}
