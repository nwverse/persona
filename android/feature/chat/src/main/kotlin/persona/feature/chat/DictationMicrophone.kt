package persona.feature.chat

import android.annotation.SuppressLint
import android.content.Context
import android.media.AudioAttributes
import android.media.AudioFocusRequest
import android.media.AudioFormat
import android.media.AudioManager
import android.media.AudioRecord
import android.media.MediaRecorder
import kotlin.concurrent.thread
import persona.core.contracts.api.HubDictation

/** The microphone for dictation the hub transcribes; the phone's recognizer opens its own. */
internal interface DictationMicrophone {
    /**
     * Records until [stop]. [onAudio] gets PCM16 little-endian at [HubDictation.SAMPLE_RATE], in order; then [onEnd] is
     * called once, the microphone released, with whether it broke. Both on a thread of the microphone's own.
     */
    fun start(onAudio: (ByteArray) -> Unit, onEnd: (broken: Boolean) -> Unit)
    fun stop()
}

internal class PhoneMicrophone(context: Context) : DictationMicrophone {
    private val audio = context.getSystemService(AudioManager::class.java)
    @Volatile private var stopped = false

    override fun start(onAudio: (ByteArray) -> Unit, onEnd: (broken: Boolean) -> Unit) {
        val _ = thread(name = "dictation-microphone") {
            // Music and videos pause while the microphone is on, as they do for the phone's recognizer.
            val focus = AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN_TRANSIENT).setAudioAttributes(
                AudioAttributes.Builder().setUsage(AudioAttributes.USAGE_ASSISTANT).setContentType(AudioAttributes.CONTENT_TYPE_SPEECH).build(),
            ).build()
            val _ = runCatching { audio?.requestAudioFocus(focus) }
            val worked = runCatching { record(onAudio) }.getOrDefault(false)
            val _ = runCatching { audio?.abandonAudioFocusRequest(focus) }
            onEnd(!worked)
        }
    }

    override fun stop() { stopped = true }

    /** False when the microphone could not be opened or stopped by itself. The session asked for the permission first. */
    @SuppressLint("MissingPermission")
    private fun record(onAudio: (ByteArray) -> Unit): Boolean {
        val smallest = AudioRecord.getMinBufferSize(HubDictation.SAMPLE_RATE, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT)
        if (smallest <= 0) return false
        val recorder = AudioRecord(MediaRecorder.AudioSource.VOICE_RECOGNITION, HubDictation.SAMPLE_RATE, AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT, maxOf(smallest, HubDictation.SAMPLE_RATE * 2))
        try {
            if (recorder.state != AudioRecord.STATE_INITIALIZED) return false
            recorder.startRecording()
            if (recorder.recordingState != AudioRecord.RECORDSTATE_RECORDING) return false
            // Android records in the phone's own byte order, little-endian on every ABI. A short read ends a stop within 50 ms.
            val buffer = ByteArray(HubDictation.SAMPLE_RATE * 2 / 20)
            while (!stopped) {
                val read = recorder.read(buffer, 0, buffer.size)
                if (read < 0) return false
                if (read > 0) onAudio(buffer.copyOf(read))
            }
            return true
        } finally {
            val _ = runCatching { recorder.stop() }
            recorder.release()
        }
    }
}
