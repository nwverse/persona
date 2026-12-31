package persona.spacepro.state

import android.content.Context
import android.media.AudioAttributes
import android.media.AudioFocusRequest
import android.media.AudioManager
import android.speech.tts.TextToSpeech
import android.speech.tts.UtteranceProgressListener
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/**
 * Injectable speech synthesis backend enabling deterministic unit tests and Android TTS playback.
 */
interface SpatialTtsEngine {
    fun isAvailable(): Boolean
    fun speak(
        utteranceId: String,
        text: String,
        speechRate: Float,
        onStart: () -> Unit,
        onDone: () -> Unit,
        onError: (String?) -> Unit,
    ): Boolean
    fun stop()
    fun shutdown()
}

/**
 * Android [TextToSpeech] + [AudioManager] transient-duck audio-focus backend for PICO Space Pro.
 *
 * Uses a monotonic [dispatchEpoch] to serialize deferred-init dispatch, replacement utterances,
 * explicit [stop]/[shutdown], and asynchronous [AudioManager.AUDIOFOCUS_LOSS] callbacks without
 * holding [lock] across Binder IPC calls.
 */
class AndroidSpatialTtsEngine(context: Context) : SpatialTtsEngine {
    private data class UtteranceCallbacks(
        val onStart: () -> Unit,
        val onDone: () -> Unit,
        val onError: (String?) -> Unit,
    )

    private data class PendingSpeech(
        val utteranceId: String,
        val text: String,
        val speechRate: Float,
        val epoch: Long,
        val callbacks: UtteranceCallbacks,
    )

    private enum class DispatchOutcome {
        Started,
        Superseded,
        FocusDenied,
        Failed,
    }

    private val appContext = context.applicationContext
    private val audioManager = appContext.getSystemService(AudioManager::class.java)
    private val lock = Any()
    private val callbacks = LinkedHashMap<String, UtteranceCallbacks>()

    private var tts: TextToSpeech? = null
    private var initStatus: Int? = null
    private var ready: Boolean = false
    private var initFailed: Boolean = false
    private var released: Boolean = false
    private var pending: PendingSpeech? = null
    private var focusHeld: Boolean = false
    private var dispatchEpoch: Long = 0L

    private val audioAttributes = AudioAttributes.Builder()
        .setUsage(AudioAttributes.USAGE_ASSISTANT)
        .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
        .build()

    private val focusChangeListener = AudioManager.OnAudioFocusChangeListener { change ->
        if (change == AudioManager.AUDIOFOCUS_LOSS || change == AudioManager.AUDIOFOCUS_LOSS_TRANSIENT) {
            stopInternal(notifyActiveDone = true)
        }
    }

    private val focusRequest: AudioFocusRequest = AudioFocusRequest.Builder(
        AudioManager.AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK,
    )
        .setAudioAttributes(audioAttributes)
        .setOnAudioFocusChangeListener(focusChangeListener)
        .build()

    init {
        val created = try {
            val engine = TextToSpeech(appContext) { status -> handleInit(status) }
            engine.setAudioAttributes(audioAttributes)
            engine.setOnUtteranceProgressListener(
                object : UtteranceProgressListener() {
                    override fun onStart(utteranceId: String?) {
                        val cb = synchronized(lock) { utteranceId?.let { callbacks[it] } }
                        cb?.onStart?.invoke()
                    }

                    override fun onDone(utteranceId: String?) {
                        val (cb, shouldAbandon) = synchronized(lock) {
                            val removed = utteranceId?.let { callbacks.remove(it) }
                            val abandon = callbacks.isEmpty() && takeFocusHeldLocked()
                            removed to abandon
                        }
                        if (shouldAbandon) abandonFocusBinder()
                        cb?.onDone?.invoke()
                    }

                    @Deprecated("Required by UtteranceProgressListener")
                    override fun onError(utteranceId: String?) {
                        notifyUtteranceError(utteranceId, "tts_error")
                    }

                    override fun onError(utteranceId: String?, errorCode: Int) {
                        notifyUtteranceError(utteranceId, "tts_error_$errorCode")
                    }

                    override fun onStop(utteranceId: String?, interrupted: Boolean) {
                        val shouldAbandon = synchronized(lock) {
                            utteranceId?.let { callbacks.remove(it) }
                            callbacks.isEmpty() && takeFocusHeldLocked()
                        }
                        if (shouldAbandon) abandonFocusBinder()
                    }
                },
            )
            engine
        } catch (_: Throwable) {
            synchronized(lock) { initFailed = true }
            null
        }
        if (created != null) {
            var shutdownCreated = false
            var deferredStatus: Int? = null
            synchronized(lock) {
                if (released) {
                    shutdownCreated = true
                } else {
                    tts = created
                    deferredStatus = initStatus
                }
            }
            if (shutdownCreated) {
                try {
                    created.shutdown()
                } catch (_: Throwable) {
                    // Ignore teardown errors on already-released engine.
                }
            } else {
                deferredStatus?.let { applyInitStatus(it) }
            }
        }
    }

    override fun isAvailable(): Boolean = synchronized(lock) { !released && !initFailed }

    override fun speak(
        utteranceId: String,
        text: String,
        speechRate: Float,
        onStart: () -> Unit,
        onDone: () -> Unit,
        onError: (String?) -> Unit,
    ): Boolean {
        val cb = UtteranceCallbacks(onStart = onStart, onDone = onDone, onError = onError)
        val dispatchNow: Pair<TextToSpeech, PendingSpeech>? = synchronized(lock) {
            if (released || initFailed) return false
            dispatchEpoch += 1L
            val epoch = dispatchEpoch
            val req = PendingSpeech(utteranceId, text, speechRate, epoch, cb)
            if (!ready || tts == null) {
                pending = req
                return true
            }
            pending = null
            tts!! to req
        }
        return if (dispatchNow != null) {
            when (dispatchSpeech(dispatchNow.first, dispatchNow.second)) {
                DispatchOutcome.Started -> true
                DispatchOutcome.Superseded -> false
                DispatchOutcome.FocusDenied -> {
                    dispatchNow.second.callbacks.onError("audio_focus_denied")
                    false
                }
                DispatchOutcome.Failed -> false
            }
        } else {
            true
        }
    }

    override fun stop() {
        stopInternal(notifyActiveDone = false)
    }

    override fun shutdown() {
        val (toShutdown, shouldAbandon) = synchronized(lock) {
            if (released) return
            released = true
            ready = false
            dispatchEpoch += 1L
            pending = null
            callbacks.clear()
            val abandon = takeFocusHeldLocked()
            val cur = tts
            tts = null
            cur to abandon
        }
        if (shouldAbandon) abandonFocusBinder()
        try {
            toShutdown?.stop()
            toShutdown?.shutdown()
        } catch (_: Throwable) {
            // Best-effort native TTS cleanup on teardown.
        }
    }

    private fun handleInit(status: Int) {
        val canApplyNow = synchronized(lock) {
            if (released) return
            initStatus = status
            tts != null
        }
        if (canApplyNow) {
            applyInitStatus(status)
        }
    }

    private fun applyInitStatus(status: Int) {
        var failedPending: PendingSpeech? = null
        var readyDispatch: Pair<TextToSpeech, PendingSpeech>? = null
        synchronized(lock) {
            if (released || ready || initFailed) return
            val engine = tts ?: return
            if (status == TextToSpeech.SUCCESS) {
                ready = true
                val p = pending
                pending = null
                if (p != null && p.epoch == dispatchEpoch) {
                    readyDispatch = engine to p
                }
            } else {
                initFailed = true
                failedPending = pending
                pending = null
            }
        }
        failedPending?.callbacks?.onError?.invoke("tts_init_failed")
        readyDispatch?.let { (engine, req) ->
            when (dispatchSpeech(engine, req)) {
                DispatchOutcome.Started, DispatchOutcome.Superseded -> Unit
                DispatchOutcome.FocusDenied -> req.callbacks.onError("audio_focus_denied")
                DispatchOutcome.Failed -> req.callbacks.onError("tts_dispatch_failed")
            }
        }
    }

    private fun dispatchSpeech(engine: TextToSpeech, req: PendingSpeech): DispatchOutcome {
        val stillCurrent = synchronized(lock) {
            !released && !initFailed && req.epoch == dispatchEpoch
        }
        if (!stillCurrent) return DispatchOutcome.Superseded

        val granted = requestFocusBinder()
        if (!granted) {
            // Ensure any prior speaking utterance does not linger when a replacement fails focus.
            val shouldAbandon = synchronized(lock) {
                if (req.epoch == dispatchEpoch) {
                    callbacks.clear()
                    takeFocusHeldLocked()
                } else {
                    false
                }
            }
            if (shouldAbandon) abandonFocusBinder()
            if (synchronized(lock) { req.epoch == dispatchEpoch }) {
                try {
                    engine.stop()
                } catch (_: Throwable) {
                    // Ignore native stop errors.
                }
                return DispatchOutcome.FocusDenied
            }
            return DispatchOutcome.Superseded
        }

        val registered = synchronized(lock) {
            if (released || initFailed || req.epoch != dispatchEpoch) {
                false
            } else {
                focusHeld = true
                callbacks.clear()
                callbacks[req.utteranceId] = req.callbacks
                true
            }
        }
        if (!registered) {
            abandonFocusBinder()
            return DispatchOutcome.Superseded
        }

        val rc = try {
            engine.setSpeechRate(SpatialSpeechPolicy.clampSpeechRate(req.speechRate))
            engine.speak(req.text, TextToSpeech.QUEUE_FLUSH, null, req.utteranceId)
        } catch (_: Throwable) {
            TextToSpeech.ERROR
        }

        if (rc != TextToSpeech.SUCCESS) {
            val shouldAbandon = synchronized(lock) {
                callbacks.remove(req.utteranceId)
                callbacks.isEmpty() && takeFocusHeldLocked()
            }
            if (shouldAbandon) abandonFocusBinder()
            if (synchronized(lock) { req.epoch == dispatchEpoch }) {
                try {
                    engine.stop()
                } catch (_: Throwable) {
                    // Ignore native stop errors.
                }
            }
            return DispatchOutcome.Failed
        }

        val supersededAfterSpeak = synchronized(lock) {
            if (released || req.epoch != dispatchEpoch) {
                callbacks.remove(req.utteranceId)
                val abandon = callbacks.isEmpty() && takeFocusHeldLocked()
                true to abandon
            } else {
                false to false
            }
        }
        if (supersededAfterSpeak.first) {
            if (supersededAfterSpeak.second) abandonFocusBinder()
            val shouldStopNative = synchronized(lock) { released || callbacks.isEmpty() }
            if (shouldStopNative) {
                try {
                    engine.stop()
                } catch (_: Throwable) {
                    // Ignore native stop errors.
                }
            }
            return DispatchOutcome.Superseded
        }
        return DispatchOutcome.Started
    }

    private fun stopInternal(notifyActiveDone: Boolean) {
        val (engine, active, shouldAbandon) = synchronized(lock) {
            dispatchEpoch += 1L
            pending = null
            val snapshot = if (notifyActiveDone) callbacks.values.toList() else emptyList()
            callbacks.clear()
            val abandon = takeFocusHeldLocked()
            Triple(tts, snapshot, abandon)
        }
        if (shouldAbandon) abandonFocusBinder()
        try {
            engine?.stop()
        } catch (_: Throwable) {
            // Ignore binder errors during stop.
        }
        active.forEach { it.onDone() }
    }

    private fun notifyUtteranceError(utteranceId: String?, detail: String) {
        val (cb, shouldAbandon) = synchronized(lock) {
            val removed = utteranceId?.let { callbacks.remove(it) }
            val abandon = callbacks.isEmpty() && takeFocusHeldLocked()
            removed to abandon
        }
        if (shouldAbandon) abandonFocusBinder()
        cb?.onError?.invoke(detail)
    }

    private fun requestFocusBinder(): Boolean {
        val am = audioManager ?: return true
        return try {
            am.requestAudioFocus(focusRequest) == AudioManager.AUDIOFOCUS_REQUEST_GRANTED
        } catch (_: Throwable) {
            false
        }
    }

    private fun takeFocusHeldLocked(): Boolean {
        if (!focusHeld) return false
        focusHeld = false
        return true
    }

    private fun abandonFocusBinder() {
        try {
            audioManager?.abandonAudioFocusRequest(focusRequest)
        } catch (_: Throwable) {
            // Ignore AudioManager teardown races.
        }
    }
}

/**
 * Generation-fenced and utterance-ID-fenced coordinator for spoken replies with instant
 * dictation preemption. Never holds [stateLock] across any [SpatialTtsEngine] calls so
 * synchronous engine callbacks cannot deadlock.
 */
class SpatialSpeechController(
    private val engineProvider: () -> SpatialTtsEngine?,
    private val hubGenerationProvider: () -> Long,
) {
    private val stateLock = Any()
    private val _state = MutableStateFlow(SpatialSpeechReducer.resetForHub(hubGenerationProvider()))
    val state: StateFlow<SpatialSpeechState> = _state.asStateFlow()

    private var utteranceSeq: Long = 0L
    private var stopEpoch: Long = 0L
    private var released: Boolean = false

    fun onHubChanged(newGeneration: Long) {
        val shouldStop = synchronized(stateLock) {
            if (released) return
            utteranceSeq += 1L
            stopEpoch += 1L
            _state.value = SpatialSpeechReducer.resetForHub(newGeneration, _state.value)
            true
        }
        if (shouldStop) {
            engineProvider()?.stop()
        }
    }

    fun setSpeechRate(rate: Float) {
        synchronized(stateLock) {
            if (released) return
            _state.value = SpatialSpeechReducer.applySpeechRate(_state.value, rate)
        }
    }

    fun setAutoSpeakReplies(enabled: Boolean) {
        synchronized(stateLock) {
            if (released) return
            _state.value = SpatialSpeechReducer.applyAutoSpeak(_state.value, enabled)
        }
    }

    fun dismissError() {
        synchronized(stateLock) {
            if (released) return
            _state.value = _state.value.copy(errorKey = null, errorDetail = null)
        }
    }

    /**
     * Immediately preempts any active TTS playback whenever inline or orb dictation starts so
     * TTS output never bleeds into the microphone capture path.
     */
    fun onDictationStarted() {
        synchronized(stateLock) {
            if (released) return
            utteranceSeq += 1L
            stopEpoch += 1L
            _state.value = SpatialSpeechReducer.applyDictationState(_state.value, active = true)
        }
        engineProvider()?.stop()
    }

    fun onDictationEnded() {
        synchronized(stateLock) {
            if (released) return
            _state.value = SpatialSpeechReducer.applyDictationState(_state.value, active = false)
        }
    }

    fun stop() {
        val hubGen = hubGenerationProvider()
        synchronized(stateLock) {
            if (released) return
            syncGenLocked(hubGen)
            utteranceSeq += 1L
            stopEpoch += 1L
            _state.value = SpatialSpeechReducer.applyStopped(_state.value, hubGen)
        }
        engineProvider()?.stop()
    }

    private data class SpeakClaim(
        val utteranceId: String,
        val rate: Float,
        val claimStopEpoch: Long,
    )

    fun speakReply(
        messageId: String,
        rawText: String,
        isAutoTriggered: Boolean = false,
    ): Boolean {
        val hubGen = hubGenerationProvider()
        val sanitized = SpatialSpeechPolicy.sanitizeForSpeech(rawText)
        val engine = engineProvider()
        // Check engine availability outside stateLock to preserve strict lock-free engine calls.
        val engineAvailable = engine?.isAvailable() == true

        var stopPriorHubAudio = false
        val claim: SpeakClaim? = synchronized(stateLock) {
            if (released || hubGen != hubGenerationProvider()) return false
            if (syncGenLocked(hubGen)) {
                stopPriorHubAudio = true
            }
            val cur = _state.value
            if (isAutoTriggered && !cur.autoSpeakReplies) return@synchronized null
            if (cur.dictationActive) {
                if (!isAutoTriggered) {
                    _state.value = SpatialSpeechReducer.applyError(
                        cur,
                        hubGen,
                        SpatialSpeechPolicy.ERROR_DICTATION_ACTIVE,
                        null,
                    )
                }
                return@synchronized null
            }
            if (sanitized.isEmpty()) {
                if (!isAutoTriggered) {
                    _state.value = SpatialSpeechReducer.applyError(
                        cur,
                        hubGen,
                        SpatialSpeechPolicy.ERROR_EMPTY_CONTENT,
                        null,
                    )
                }
                return@synchronized null
            }
            if (engine == null || !engineAvailable) {
                _state.value = SpatialSpeechReducer.applyUnavailable(
                    cur,
                    hubGen,
                    surfaceError = !isAutoTriggered,
                )
                return@synchronized null
            }
            utteranceSeq += 1L
            val uid = "spacepro-tts-$hubGen-$utteranceSeq"
            _state.value = SpatialSpeechReducer.applySpeakRequested(cur, hubGen, messageId, uid)
            SpeakClaim(utteranceId = uid, rate = _state.value.speechRate, claimStopEpoch = stopEpoch)
        }
        if (claim == null || engine == null) {
            if (stopPriorHubAudio) engine?.stop()
            return false
        }

        val utteranceId = claim.utteranceId
        val started = try {
            engine.speak(
                utteranceId = utteranceId,
                text = sanitized,
                speechRate = claim.rate,
                onStart = {
                    synchronized(stateLock) {
                        if (!released && hubGen == hubGenerationProvider()) {
                            _state.value = SpatialSpeechReducer.applyUtteranceStarted(_state.value, hubGen, utteranceId)
                        }
                    }
                },
                onDone = {
                    synchronized(stateLock) {
                        if (!released && hubGen == hubGenerationProvider()) {
                            _state.value = SpatialSpeechReducer.applyUtteranceCompleted(_state.value, hubGen, utteranceId)
                        }
                    }
                },
                onError = { detail ->
                    synchronized(stateLock) {
                        if (!released && hubGen == hubGenerationProvider()) {
                            val isInitFailure = detail == "tts_init_failed"
                            if (isInitFailure) {
                                _state.value = SpatialSpeechReducer.applyUnavailable(
                                    _state.value,
                                    hubGen,
                                    surfaceError = !isAutoTriggered,
                                    detail = detail,
                                )
                            } else {
                                _state.value = SpatialSpeechReducer.applyError(
                                    _state.value,
                                    hubGen,
                                    SpatialSpeechPolicy.ERROR_PLAYBACK_FAILED,
                                    detail,
                                    utteranceId = utteranceId,
                                )
                            }
                        }
                    }
                },
            )
        } catch (error: Throwable) {
            val stopOnFail = synchronized(stateLock) {
                val stillActive = !released && hubGen == hubGenerationProvider() && _state.value.activeUtteranceId == utteranceId
                if (!released && hubGen == hubGenerationProvider()) {
                    _state.value = SpatialSpeechReducer.applyError(
                        _state.value,
                        hubGen,
                        SpatialSpeechPolicy.ERROR_PLAYBACK_FAILED,
                        error.message,
                        utteranceId = utteranceId,
                    )
                }
                stillActive
            }
            if (stopOnFail) engine.stop()
            return false
        }

        if (!started) {
            val stopOnFail = synchronized(stateLock) {
                val stillActive = !released && hubGen == hubGenerationProvider() && _state.value.activeUtteranceId == utteranceId
                if (stillActive) {
                    _state.value = SpatialSpeechReducer.applyError(
                        _state.value,
                        hubGen,
                        SpatialSpeechPolicy.ERROR_PLAYBACK_FAILED,
                        null,
                        utteranceId = utteranceId,
                    )
                }
                stillActive
            }
            if (stopOnFail) engine.stop()
            return false
        }

        // Post-call fence checks ONLY explicit preemption (stop/dictation/hub-change/release) so a
        // concurrent newer speak() or synchronous onDone() is never mistakenly silenced.
        val preempted = synchronized(stateLock) {
            released ||
                hubGen != hubGenerationProvider() ||
                _state.value.dictationActive ||
                stopEpoch != claim.claimStopEpoch
        }
        if (preempted) {
            engine.stop()
            return false
        }
        return true
    }

    fun release() {
        synchronized(stateLock) {
            if (released) return
            released = true
            utteranceSeq += 1L
            stopEpoch += 1L
            _state.value = SpatialSpeechReducer.applyStopped(_state.value, _state.value.hubGeneration)
        }
        engineProvider()?.shutdown()
    }

    private fun syncGenLocked(currentGen: Long): Boolean {
        if (_state.value.hubGeneration != currentGen) {
            utteranceSeq += 1L
            stopEpoch += 1L
            _state.value = SpatialSpeechReducer.resetForHub(currentGen, _state.value)
            return true
        }
        return false
    }
}
