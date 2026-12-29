package persona.spacepro.voice.greeting

import android.content.Context
import android.media.AudioAttributes
import android.media.MediaPlayer
import android.speech.tts.TextToSpeech
import android.speech.tts.UtteranceProgressListener
import java.io.File
import java.util.Locale
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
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
    .setUsage(AudioAttributes.USAGE_ASSISTANT)
    .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
    .build()
