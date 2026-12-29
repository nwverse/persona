package persona.spacepro.voice.kws

import android.annotation.SuppressLint
import android.media.AudioFormat
import android.media.AudioManager
import android.media.AudioRecord
import android.media.AudioRecordingConfiguration
import android.media.MediaRecorder
import java.util.concurrent.Executor

/**
 * Owns the 16 kHz mono PCM capture thread for wake-word detection.
 *
 * Call [start] only while the headset is visible and microphone capture is allowed. Pause/resume
 * are counted leases so active dictation/PTT cannot be resumed by an overlapping caller. The
 * platform's `isClientSilenced` flag for this recorder's own audio session is a sticky circuit
 * breaker: it stops capture and calls [onSilenced] once, with no automatic reconnect.
 *
 * [onWakeDetected] runs on the capture thread. [onSilenced] and [onError] may run on the platform
 * recording-callback thread; integrations should post UI work to the main thread.
 */
class WakeWordAudioLoop(
    private val spotter: WakeWordSpotter,
    private val canListen: () -> Boolean,
    private val onWakeDetected: (WakeWordHit) -> Unit,
    private val onSilenced: () -> Unit,
    private val onError: (String) -> Unit,
    private val onListeningChanged: (Boolean) -> Unit = {},
    private val callbackExecutor: Executor = Executor { command -> command.run() },
) {
    private val lock = Any()
    private val stateMachine = WakeWordCaptureStateMachine()

    @Volatile
    private var audioRecord: AudioRecord? = null
    private var recordingCallback: RecordingCallback? = null
    private var captureThread: Thread? = null

    val state: WakeWordCaptureState get() = stateMachine.state
    val isListening: Boolean get() = stateMachine.isListening

    /** Starts an explicit capture attempt. Returns false when paused, silenced or not allowed. */
    fun start(): Boolean {
        val shouldLaunch = synchronized(lock) {
            if (!stateMachine.start(canListen())) return false
            captureThread?.isAlive != true
        }
        if (shouldLaunch) launchCapture()
        return true
    }

    /** Adds an active-capture lease and stops the wake recorder while it is held. */
    fun pauseForActiveCapture() {
        val shouldStop = synchronized(lock) { stateMachine.pauseForActiveCapture() }
        if (shouldStop) {
            spotter.reset()
            stopCurrentRecorder()
        }
    }

    /** Releases one active-capture lease and resumes only if this loop was listening before. */
    fun resumeAfterActiveCapture() {
        val shouldLaunch = synchronized(lock) {
            stateMachine.resumeAfterActiveCapture(canListen()) && captureThread?.isAlive != true
        }
        if (shouldLaunch) launchCapture()
    }

    /** Stops capture without closing the spotter. A later [start] is an explicit new attempt. */
    fun stop() {
        synchronized(lock) { stateMachine.stop() }
        spotter.reset()
        stopCurrentRecorder()
    }

    /** Clears the sticky silence fuse only after the user has acknowledged the explanation. */
    fun retryAfterSilence(): Boolean {
        val shouldLaunch = synchronized(lock) {
            stateMachine.retryAfterSilence(canListen()) && captureThread?.isAlive != true
        }
        if (shouldLaunch) launchCapture()
        return shouldLaunch
    }

    /** Stops the thread and releases both the recorder and the spotter. */
    fun close() {
        synchronized(lock) { stateMachine.close() }
        stopCurrentRecorder()
        spotter.close()
    }

    private fun launchCapture() {
        val thread = Thread(::captureLoop, "persona-kws-audio")
        synchronized(lock) {
            captureThread = thread
            thread.start()
        }
    }

    private fun captureLoop() {
        var record: AudioRecord? = null
        var callback: RecordingCallback? = null
        var listeningAnnounced = false

        try {
            if (!stateMachine.isListening) return
            record = createAudioRecord()
            if (record == null) {
                reportError("AudioRecord initialization failed")
                return
            }
            if (!stateMachine.isListening) return

            val sessionId = record.audioSessionId
            callback = RecordingCallback(record, sessionId)
            audioRecord = record
            recordingCallback = callback
            val _ = runCatching {
                record.registerAudioRecordingCallback(callbackExecutor, callback)
            }

            val initial = runCatching { record.activeRecordingConfiguration }.getOrNull()
            if (initial != null &&
                initial.clientAudioSessionId == sessionId &&
                initial.isClientSilenced
            ) {
                onClientSilenced(record)
                return
            }

            listeningAnnounced = true
            onListeningChanged(true)
            val buffer = ShortArray(READ_SAMPLES)
            while (stateMachine.isListening) {
                if (!canListen()) {
                    synchronized(lock) { stateMachine.onCanListenChanged(false) }
                    break
                }

                val read = record.read(buffer, 0, buffer.size)
                when {
                    read > 0 -> {
                        val hit = spotter.feedPcm16(buffer, read)
                        if (hit != null && stateMachine.isListening) onWakeDetected(hit)
                    }
                    read == 0 -> Unit
                    stateMachine.isListening &&
                        record.recordingState == AudioRecord.RECORDSTATE_RECORDING -> {
                        reportError("AudioRecord.read failed with code $read")
                        return
                    }
                    else -> break
                }
            }
        } catch (error: Throwable) {
            if (stateMachine.isListening &&
                (record == null || record.recordingState == AudioRecord.RECORDSTATE_RECORDING)
            ) {
                reportError("Wake capture failed: ${error.message ?: error.javaClass.simpleName}")
            }
        } finally {
            callback?.let { callback ->
                val _ = runCatching { record?.unregisterAudioRecordingCallback(callback) }
            }
            val _ = runCatching { record?.stop() }
            val _ = runCatching { record?.release() }
            synchronized(lock) {
                if (audioRecord === record) audioRecord = null
                if (recordingCallback === callback) recordingCallback = null
                captureThread = null
            }
            if (listeningAnnounced) onListeningChanged(false)
            // A quick stop/start or pause/resume can mark LISTENING before this old recorder
            // exits. Only the old thread clears captureThread, so relaunch after cleanup instead
            // of letting its read failure tear down the new attempt.
            if (stateMachine.isListening) launchCapture()
        }
    }

    @SuppressLint("MissingPermission")
    private fun createAudioRecord(): AudioRecord? {
        val minBufferBytes = AudioRecord.getMinBufferSize(
            SAMPLE_RATE_HZ,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT,
        )
        if (minBufferBytes <= 0) return null

        val format = AudioFormat.Builder()
            .setSampleRate(SAMPLE_RATE_HZ)
            .setChannelMask(AudioFormat.CHANNEL_IN_MONO)
            .setEncoding(AudioFormat.ENCODING_PCM_16BIT)
            .build()
        val bufferBytes = maxOf(minBufferBytes * 2, READ_SAMPLES * 2 * 2)
        val record = runCatching {
            AudioRecord.Builder()
                .setAudioSource(MediaRecorder.AudioSource.VOICE_RECOGNITION)
                .setAudioFormat(format)
                .setBufferSizeInBytes(bufferBytes)
                .build()
        }.getOrNull() ?: return null

        if (record.state != AudioRecord.STATE_INITIALIZED) {
            record.release()
            return null
        }
        return record
    }

    private fun onClientSilenced(record: AudioRecord) {
        if (!stateMachine.onClientSilenced()) return
        val _ = runCatching { record.stop() }
        onSilenced()
    }

    private fun reportError(message: String) {
        if (stateMachine.onCaptureError()) onError(message)
        stopCurrentRecorder()
    }

    private fun stopCurrentRecorder() {
        val record = audioRecord ?: return
        val _ = runCatching { record.stop() }
    }

    private inner class RecordingCallback(
        private val record: AudioRecord,
        private val sessionId: Int,
    ) : AudioManager.AudioRecordingCallback() {
        override fun onRecordingConfigChanged(configs: MutableList<AudioRecordingConfiguration>) {
            val configuration = configs.firstOrNull {
                it.clientAudioSessionId == sessionId
            } ?: return
            if (configuration.isClientSilenced) onClientSilenced(record)
        }
    }

    private companion object {
        const val SAMPLE_RATE_HZ = 16_000
        const val READ_SAMPLES = 1_600 // 100 ms of PCM-16 mono
    }
}
