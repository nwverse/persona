package persona.spacepro.voice.greeting

import android.content.Context
import android.media.AudioAttributes
import android.media.AudioFormat
import android.media.AudioTrack
import android.media.MediaPlayer
import android.speech.tts.TextToSpeech
import android.speech.tts.UtteranceProgressListener
import android.util.Log
import com.k2fsa.sherpa.onnx.GeneratedAudio
import com.k2fsa.sherpa.onnx.OfflineTts
import com.k2fsa.sherpa.onnx.OfflineTtsConfig
import com.k2fsa.sherpa.onnx.OfflineTtsModelConfig
import com.k2fsa.sherpa.onnx.OfflineTtsVitsModelConfig
import java.io.File
import java.io.IOException
import java.util.Locale
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

/** All blocking native calls run on IO; completion listeners only update the state machine. */
internal class MediaPlayerGreetingEngine(
    private val scope: CoroutineScope,
) : CachedGreetingEngine {
    private val lock = Any()
    private val finished = AtomicBoolean(false)
    @Volatile
    private var stopped = false
    private var player: MediaPlayer? = null
    private var completion: ((Boolean) -> Unit)? = null

    override fun start(file: File, onFinished: (Boolean) -> Unit): Boolean {
        completion = onFinished
        scope.launch(Dispatchers.IO) {
            val mediaPlayer = try {
                MediaPlayer()
            } catch (_: Exception) {
                complete(false)
                return@launch
            }
            val accepted = synchronized(lock) {
                if (stopped || finished.get()) return@synchronized false
                player = mediaPlayer
                true
            }
            if (!accepted) {
                releaseAsync(mediaPlayer)
                return@launch
            }
            try {
                mediaPlayer.setAudioAttributes(speechAudioAttributes())
                mediaPlayer.setDataSource(file.absolutePath)
                mediaPlayer.setOnPreparedListener { prepared ->
                    scope.launch(Dispatchers.IO) {
                        val canStart = synchronized(lock) {
                            !stopped && !finished.get() && player === prepared
                        }
                        if (!canStart) return@launch
                        try {
                            prepared.start()
                        } catch (_: Exception) {
                            complete(false)
                        }
                    }
                }
                mediaPlayer.setOnCompletionListener { complete(true) }
                mediaPlayer.setOnErrorListener { _, _, _ ->
                    complete(false)
                    true
                }
                mediaPlayer.prepareAsync()
            } catch (_: Exception) {
                complete(false)
            }
        }
        return true
    }

    override fun stop() {
        stopped = true
        if (!finished.compareAndSet(false, true)) return
        val mediaPlayer = synchronized(lock) { player.also { player = null } }
        mediaPlayer?.let(::releaseAsync)
    }

    private fun complete(success: Boolean) {
        if (!finished.compareAndSet(false, true)) return
        val mediaPlayer = synchronized(lock) { player.also { player = null } }
        mediaPlayer?.let(::releaseAsync)
        completion?.invoke(success)
    }

    private fun releaseAsync(mediaPlayer: MediaPlayer) {
        scope.launch(Dispatchers.IO) {
            val _ = runCatching { mediaPlayer.release() }
        }
    }
}

/** TTS construction, configuration, speak, stop and shutdown all stay off the caller's thread. */
internal class AndroidTextToSpeechGreetingEngine(
    context: Context,
    private val scope: CoroutineScope,
) : OfflineGreetingEngine {
    private val applicationContext = context.applicationContext
    private val lock = Any()
    private val finished = AtomicBoolean(false)
    private val ready = AtomicBoolean(false)
    private val configureStarted = AtomicBoolean(false)
    private val initializationStatus = AtomicInteger(INITIALIZATION_PENDING)
    @Volatile
    private var stopped = false
    private var textToSpeech: TextToSpeech? = null
    private var utteranceText: String = ""
    private var onReadyCallback: (() -> Unit)? = null
    private var completion: ((Boolean) -> Unit)? = null

    override fun start(text: String, onReady: () -> Unit, onFinished: (Boolean) -> Unit): Boolean {
        utteranceText = text
        onReadyCallback = onReady
        completion = onFinished
        scope.launch(Dispatchers.IO) {
            if (stopped) return@launch
            val engine = try {
                TextToSpeech(
                    applicationContext,
                    TextToSpeech.OnInitListener { status ->
                        initializationStatus.set(status)
                        scope.launch(Dispatchers.IO) { configureIfReady() }
                    },
                )
            } catch (_: Exception) {
                complete(false)
                return@launch
            }
            val accepted = synchronized(lock) {
                if (stopped || finished.get()) return@synchronized false
                textToSpeech = engine
                true
            }
            if (!accepted) {
                shutdownAsync(engine)
            } else {
                configureIfReady()
            }
        }
        return true
    }

    override fun stop() {
        stopped = true
        if (!finished.compareAndSet(false, true)) return
        val engine = synchronized(lock) { textToSpeech.also { textToSpeech = null } }
        engine?.let(::shutdownAsync)
    }

    private fun configureIfReady() {
        if (stopped || finished.get() || initializationStatus.get() == INITIALIZATION_PENDING) return
        val engine = synchronized(lock) { textToSpeech } ?: return
        if (!configureStarted.compareAndSet(false, true)) return
        if (initializationStatus.get() != TextToSpeech.SUCCESS) {
            complete(false)
            return
        }
        try {
            engine.setAudioAttributes(speechAudioAttributes())
            if (engine.isLanguageAvailable(Locale.SIMPLIFIED_CHINESE) >= TextToSpeech.LANG_AVAILABLE) {
                engine.setLanguage(Locale.SIMPLIFIED_CHINESE)
            }
            engine.setOnUtteranceProgressListener(object : UtteranceProgressListener() {
                override fun onStart(utteranceId: String?) = Unit

                override fun onDone(utteranceId: String?) = complete(true)

                @Deprecated("Deprecated Android callback retained for older TTS engines")
                override fun onError(utteranceId: String?) = complete(false)

                override fun onError(utteranceId: String?, errorCode: Int) = complete(false)
            })
            val result = engine.speak(
                utteranceText,
                TextToSpeech.QUEUE_FLUSH,
                null,
                UTTERANCE_ID,
            )
            if (result != TextToSpeech.SUCCESS) {
                complete(false)
            } else if (!stopped && ready.compareAndSet(false, true)) {
                onReadyCallback?.invoke()
            }
        } catch (_: Exception) {
            complete(false)
        }
    }

    private fun complete(success: Boolean) {
        if (!finished.compareAndSet(false, true)) return
        val engine = synchronized(lock) { textToSpeech.also { textToSpeech = null } }
        engine?.let(::shutdownAsync)
        completion?.invoke(success)
    }

    private fun shutdownAsync(engine: TextToSpeech) {
        scope.launch(Dispatchers.IO) {
            val _ = runCatching { engine.stop() }
            val _ = runCatching { engine.shutdown() }
        }
    }

    private companion object {
        const val INITIALIZATION_PENDING = Int.MIN_VALUE
        const val UTTERANCE_ID = "persona-wake-greeting"
    }
}

private fun speechAudioAttributes(): AudioAttributes = AudioAttributes.Builder()
    .setUsage(AudioAttributes.USAGE_MEDIA)
    .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
    .build()

/**
 * On-device Chinese TTS backed by the bundled sherpa-onnx VITS model, for headsets like PICO Space Pro
 * that ship without an Android system TTS engine. Falls back to Android TextToSpeech if assets are absent.
 */
internal class SherpaOnnxOfflineGreetingEngine(
    context: Context,
    private val scope: CoroutineScope,
) : OfflineGreetingEngine {
    private val applicationContext = context.applicationContext
    private val lock = Any()
    private val finished = AtomicBoolean(false)
    @Volatile
    private var stopped = false
    private var track: AudioTrack? = null
    private var fallbackTts: AndroidTextToSpeechGreetingEngine? = null
    private var completion: ((Boolean) -> Unit)? = null

    override fun start(text: String, onReady: () -> Unit, onFinished: (Boolean) -> Unit): Boolean {
        completion = onFinished
        val _ = scope.launch(Dispatchers.IO) {
            if (stopped || finished.get()) return@launch
            val generated = runCatching {
                SherpaOnnxTtsRuntime.synthesize(applicationContext, text)
            }.onFailure { error ->
                val _ = runCatching { Log.w(TAG, "sherpa_tts_failed: ${error.message ?: error.javaClass.simpleName}") }
            }.getOrNull()

            if (stopped || finished.get()) return@launch
            if (generated == null || generated.samples.isEmpty() || generated.sampleRate <= 0) {
                startAndroidFallback(text, onReady, onFinished)
                return@launch
            }

            val pcm = floatToPcm16(generated.samples)
            val byteSize = pcm.size * 2
            val audioTrack = runCatching {
                AudioTrack.Builder()
                    .setAudioAttributes(speechAudioAttributes())
                    .setAudioFormat(
                        AudioFormat.Builder()
                            .setEncoding(AudioFormat.ENCODING_PCM_16BIT)
                            .setSampleRate(generated.sampleRate)
                            .setChannelMask(AudioFormat.CHANNEL_OUT_MONO)
                            .build(),
                    )
                    .setBufferSizeInBytes(byteSize.coerceAtLeast(4_096))
                    .setTransferMode(AudioTrack.MODE_STATIC)
                    .build()
            }.getOrNull()
            if (audioTrack == null || audioTrack.state != AudioTrack.STATE_INITIALIZED) {
                val _ = runCatching { audioTrack?.release() }
                complete(false)
                return@launch
            }

            val accepted = synchronized(lock) {
                if (stopped || finished.get()) return@synchronized false
                track = audioTrack
                true
            }
            if (!accepted) {
                releaseAsync(audioTrack)
                return@launch
            }

            val written = runCatching { audioTrack.write(pcm, 0, pcm.size) }.getOrDefault(-1)
            if (written <= 0) {
                complete(false)
                return@launch
            }
            onReady()
            val started = runCatching {
                audioTrack.play()
                true
            }.getOrDefault(false)
            if (!started) {
                complete(false)
                return@launch
            }

            val durationMs = ((pcm.size * 1_000L) / generated.sampleRate).coerceIn(200L, 7_500L) + 180L
            delay(durationMs)
            complete(true)
        }
        return true
    }

    private fun startAndroidFallback(
        text: String,
        onReady: () -> Unit,
        onFinished: (Boolean) -> Unit,
    ) {
        val delegate = AndroidTextToSpeechGreetingEngine(applicationContext, scope)
        val accepted = synchronized(lock) {
            if (stopped || finished.get()) return@synchronized false
            fallbackTts = delegate
            true
        }
        if (!accepted) {
            delegate.stop()
            return
        }
        val ok = delegate.start(text, onReady) { success ->
            synchronized(lock) { fallbackTts = null }
            if (finished.compareAndSet(false, true)) onFinished(success)
        }
        if (!ok) complete(false)
    }

    override fun stop() {
        stopped = true
        if (!finished.compareAndSet(false, true)) return
        val (activeTrack, activeFallback) = synchronized(lock) {
            val t = track.also { track = null }
            val f = fallbackTts.also { fallbackTts = null }
            t to f
        }
        activeTrack?.let(::releaseAsync)
        activeFallback?.stop()
    }

    private fun complete(success: Boolean) {
        if (!finished.compareAndSet(false, true)) return
        val activeTrack = synchronized(lock) { track.also { track = null } }
        activeTrack?.let(::releaseAsync)
        completion?.invoke(success)
    }

    private fun releaseAsync(audioTrack: AudioTrack) {
        val _ = scope.launch(Dispatchers.IO) {
            val _ = runCatching { audioTrack.stop() }
            val _ = runCatching { audioTrack.release() }
        }
    }

    private fun floatToPcm16(samples: FloatArray): ShortArray = ShortArray(samples.size) { index ->
        val clamped = samples[index].coerceIn(-1.0f, 1.0f)
        (clamped * Short.MAX_VALUE).toInt().toShort()
    }

    private companion object {
        const val TAG = "PersonaResident"
    }
}

private object SherpaOnnxTtsRuntime {
    private const val ASSET_DIR = "tts/vits-icefall-zh-aishell3" // i18n-ignore: asset path
    private const val CACHE_DIR = "tts/vits-icefall-zh-aishell3-v1" // i18n-ignore: asset path
    private const val DEFAULT_SPEAKER_ID = 10
    private const val DEFAULT_SPEED = 1.05f
    private const val MAX_CACHE_ENTRIES = 16

    private val initLock = Any()
    private val genLock = Any()
    @Volatile
    private var tts: OfflineTts? = null
    private val audioCache = ConcurrentHashMap<String, GeneratedAudio>()

    fun synthesize(context: Context, text: String): GeneratedAudio? {
        audioCache[text]?.let { return it }
        val engine = getOrCreate(context) ?: return null
        val generated = synchronized(genLock) {
            audioCache[text]?.let { return@synchronized it }
            engine.generate(text = text, sid = DEFAULT_SPEAKER_ID, speed = DEFAULT_SPEED)
        }
        if (generated.samples.isNotEmpty() && generated.sampleRate > 0) {
            if (audioCache.size >= MAX_CACHE_ENTRIES) audioCache.clear()
            audioCache[text] = generated
            return generated
        }
        return null
    }

    private fun getOrCreate(context: Context): OfflineTts? {
        tts?.let { return it }
        return synchronized(initLock) {
            tts?.let { return@synchronized it }
            val dir = prepareModelDir(context) ?: return@synchronized null
            val config = OfflineTtsConfig(
                model = OfflineTtsModelConfig(
                    vits = OfflineTtsVitsModelConfig(
                        model = File(dir, "model.onnx").absolutePath,
                        lexicon = File(dir, "lexicon.txt").absolutePath,
                        tokens = File(dir, "tokens.txt").absolutePath,
                    ),
                    numThreads = 2,
                    debug = false,
                    provider = "cpu",
                ),
            )
            OfflineTts(null, config).also { tts = it }
        }
    }

    private fun prepareModelDir(context: Context): File? {
        val names = context.assets.list(ASSET_DIR)?.toSet().orEmpty()
        val required = listOf("model.onnx", "lexicon.txt", "tokens.txt") // i18n-ignore: asset names
        if (!required.all { it in names }) return null
        val destination = File(context.filesDir, CACHE_DIR).apply { val _ = mkdirs() }
        for (name in required) {
            val target = File(destination, name)
            if (target.isFile && target.length() > 0L) continue
            val temp = File(destination, "$name.tmp")
            context.assets.open("$ASSET_DIR/$name").use { input ->
                temp.outputStream().use { output ->
                    val _ = input.copyTo(output)
                }
            }
            if (!temp.renameTo(target)) {
                val _ = target.delete()
                if (!temp.renameTo(target)) {
                    throw IOException("Could not install TTS asset $name")
                }
            }
        }
        return destination
    }
}
