package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.spacepro.state.SpatialSpeechController
import persona.spacepro.state.SpatialSpeechPolicy
import persona.spacepro.state.SpatialSpeechReducer
import persona.spacepro.state.SpatialSpeechState
import persona.spacepro.state.SpatialSpeechStatus
import persona.spacepro.state.SpatialTtsEngine
import kotlin.random.Random

class SpaceProWave58SpeechTtsTest {

    private class FakeTtsEngine : SpatialTtsEngine {
        var available = true
        var nextSpeakReturns = true
        var stopCount = 0
        var shutdownCount = 0
        val spokenTexts = mutableListOf<String>()
        val spokenRates = mutableListOf<Float>()
        val spokenIds = mutableListOf<String>()
        var lastOnStart: (() -> Unit)? = null
        var lastOnDone: (() -> Unit)? = null
        var lastOnError: ((String?) -> Unit)? = null
        var onSpeakHook: (() -> Unit)? = null

        override fun isAvailable(): Boolean = available

        override fun speak(
            utteranceId: String,
            text: String,
            speechRate: Float,
            onStart: () -> Unit,
            onDone: () -> Unit,
            onError: (String?) -> Unit,
        ): Boolean {
            spokenIds += utteranceId
            spokenTexts += text
            spokenRates += speechRate
            lastOnStart = onStart
            lastOnDone = onDone
            lastOnError = onError
            onSpeakHook?.invoke()
            return nextSpeakReturns
        }

        override fun stop() {
            stopCount += 1
        }

        override fun shutdown() {
            shutdownCount += 1
        }
    }

    @Test
    fun sanitizerStripsCodeBlocksUrlsSecretsAndPreservesSurrogatePairs() {
        val raw = """
            ## Summary
            Check [the report](https://example.com/secret?token=abc) and ignore:
            ```kotlin
            val apiKey = "super-secret"
            ```
            Bearer TOP_SECRET_JWT **Password**: SuperSecret123 **Cookie**: sid=COOKIE_VAL; other=COOKIE_VAL2
            `api_key`: `RAW_KEY` sk-live123456789 https://internal.example/path
            This is a basic example with exit code: 404.
            **Done**!
            ```kotlin
            val unclosedFenceSecret = "NEVER_READ"
        """.trimIndent()
        val sanitized = SpatialSpeechPolicy.sanitizeForSpeech(raw)
        assertTrue(sanitized.contains("Summary"))
        assertTrue(sanitized.contains("the report"))
        assertTrue(sanitized.contains("basic example"))
        assertTrue(sanitized.contains("exit code: 404"))
        assertTrue(sanitized.contains("Done"))
        assertFalse(sanitized.contains("super-secret"))
        assertFalse(sanitized.contains("SuperSecret123"))
        assertFalse(sanitized.contains("TOP_SECRET_JWT"))
        assertFalse(sanitized.contains("COOKIE_VAL"))
        assertFalse(sanitized.contains("COOKIE_VAL2"))
        assertFalse(sanitized.contains("RAW_KEY"))
        assertFalse(sanitized.contains("sk-live123456789"))
        assertFalse(sanitized.contains("NEVER_READ"))
        assertFalse(sanitized.contains("https://"))

        // Code-point truncation must never produce an unpaired surrogate.
        val emojiRepeat = "😀".repeat(SpatialSpeechPolicy.MAX_SPOKEN_CODE_POINTS + 50)
        val truncated = SpatialSpeechPolicy.sanitizeForSpeech(emojiRepeat)
        assertEquals(SpatialSpeechPolicy.MAX_SPOKEN_CODE_POINTS, truncated.codePointCount(0, truncated.length))
        assertFalse(Character.isHighSurrogate(truncated.last()))

        // Speech rate clamping handles NaN/Inf and out-of-range bounds.
        assertEquals(SpatialSpeechPolicy.DEFAULT_SPEECH_RATE, SpatialSpeechPolicy.clampSpeechRate(Float.NaN), 0.001f)
        assertEquals(SpatialSpeechPolicy.MIN_SPEECH_RATE, SpatialSpeechPolicy.clampSpeechRate(0.1f), 0.001f)
        assertEquals(SpatialSpeechPolicy.MAX_SPEECH_RATE, SpatialSpeechPolicy.clampSpeechRate(9.9f), 0.001f)
    }

    @Test
    fun controllerEnforcesDictationInterlockUtteranceFencingAndHubIsolation() {
        var hubGen = 1L
        val engine = FakeTtsEngine()
        val controller = SpatialSpeechController({ engine }, { hubGen })

        // Auto-speak ignored while disabled.
        assertFalse(controller.speakReply("m1", "Hello world", isAutoTriggered = true))
        assertEquals(SpatialSpeechStatus.Idle, controller.state.value.status)

        // Manual speak transitions Preparing -> Speaking -> Idle.
        controller.setSpeechRate(1.25f)
        assertTrue(controller.speakReply("m1", "Hello **PICO**!"))
        assertEquals(SpatialSpeechStatus.Preparing, controller.state.value.status)
        assertEquals("Hello PICO!", engine.spokenTexts.last())
        assertEquals(1.25f, engine.spokenRates.last(), 0.001f)
        val firstStart = engine.lastOnStart!!
        val firstDone = engine.lastOnDone!!
        firstStart()
        assertEquals(SpatialSpeechStatus.Speaking, controller.state.value.status)

        // Starting a newer utterance fences stale callbacks from the first utterance.
        assertTrue(controller.speakReply("m2", "Second reply"))
        val secondStart = engine.lastOnStart!!
        val secondDone = engine.lastOnDone!!
        firstDone()
        assertEquals("m2", controller.state.value.activeMessageId)
        assertEquals(SpatialSpeechStatus.Preparing, controller.state.value.status)
        secondStart()
        assertEquals(SpatialSpeechStatus.Speaking, controller.state.value.status)

        // Dictation start immediately preempts playback and blocks new speak calls.
        val stopsBefore = engine.stopCount
        controller.onDictationStarted()
        assertEquals(stopsBefore + 1, engine.stopCount)
        assertEquals(SpatialSpeechStatus.Idle, controller.state.value.status)
        assertTrue(controller.state.value.dictationActive)
        assertNull(controller.state.value.activeMessageId)
        assertFalse(controller.speakReply("m3", "Blocked while dictating"))
        assertEquals(SpatialSpeechPolicy.ERROR_DICTATION_ACTIVE, controller.state.value.errorKey)

        // Stale completion callback after dictation preemption cannot perturb state.
        secondDone()
        assertEquals(SpatialSpeechStatus.Idle, controller.state.value.status)

        // Ending dictation clears the dictation error and restores playback.
        controller.onDictationEnded()
        assertNull(controller.state.value.errorKey)
        controller.setAutoSpeakReplies(true)
        assertTrue(controller.speakReply("m4", "Auto spoken reply", isAutoTriggered = true))

        // Post-call fence: synchronous onDone() succeeds without calling stop().
        val stopsBeforeSyncDone = engine.stopCount
        engine.onSpeakHook = { engine.lastOnDone?.invoke() }
        assertTrue(controller.speakReply("m4b", "Synchronous short reply"))
        assertEquals(stopsBeforeSyncDone, engine.stopCount)
        assertEquals(SpatialSpeechStatus.Idle, controller.state.value.status)

        // Post-call fence: overlapping newer speak() is NOT killed by the older call returning.
        val stopsBeforeOverlap = engine.stopCount
        var overlapped = false
        engine.onSpeakHook = {
            if (!overlapped) {
                overlapped = true
                controller.speakReply("m4d", "Newer overlapping reply")
            }
        }
        assertTrue(controller.speakReply("m4c", "Older overlapping reply"))
        assertEquals(stopsBeforeOverlap, engine.stopCount)
        assertEquals("m4d", controller.state.value.activeMessageId)
        engine.onSpeakHook = null

        // Post-call fence: dictation starting mid-engine.speak immediately calls engine.stop().
        val stopsBeforeRace = engine.stopCount
        engine.onSpeakHook = { controller.onDictationStarted() }
        assertFalse(controller.speakReply("m5", "Racing reply"))
        assertTrue(engine.stopCount >= stopsBeforeRace + 2)
        engine.onSpeakHook = null
        controller.onDictationEnded()

        // Hub change stops active playback, isolates stale hub callbacks, and preserves preferences.
        assertTrue(controller.speakReply("m6", "Old hub reply"))
        val oldHubStart = engine.lastOnStart!!
        hubGen = 2L
        controller.onHubChanged(2L)
        assertEquals(2L, controller.state.value.hubGeneration)
        assertEquals(SpatialSpeechStatus.Idle, controller.state.value.status)
        assertTrue(controller.state.value.autoSpeakReplies)
        assertEquals(1.25f, controller.state.value.speechRate, 0.001f)
        oldHubStart()
        assertEquals(SpatialSpeechStatus.Idle, controller.state.value.status)

        // Release shuts down engine and prevents subsequent speech.
        controller.release()
        assertEquals(1, engine.shutdownCount)
        assertFalse(controller.speakReply("m7", "After release"))
    }

    @Test
    fun seededPropertyTestPreservesRateBoundsRedactionAndGenerationIsolation() {
        val rng = Random(58058)
        var state = SpatialSpeechState(hubGeneration = 7L)
        repeat(200) { step ->
            val candidateRate = rng.nextFloat() * 4f - 1f
            state = SpatialSpeechReducer.applySpeechRate(state, candidateRate)
            assertTrue(state.speechRate in SpatialSpeechPolicy.MIN_SPEECH_RATE..SpatialSpeechPolicy.MAX_SPEECH_RATE)

            val uid = "u-$step"
            state = SpatialSpeechReducer.applySpeakRequested(state, 7L, "msg-$step", uid)
            // Wrong generation never mutates state.
            assertEquals(state, SpatialSpeechReducer.applyStopped(state, 999L))
            assertEquals(state, SpatialSpeechReducer.applyUtteranceCompleted(state, 999L, uid))
            // Wrong utteranceId never completes active utterance.
            assertEquals(state, SpatialSpeechReducer.applyUtteranceCompleted(state, 7L, "stale-$step"))
            // Error detail never leaks in toString().
            state = SpatialSpeechReducer.applyError(state, 7L, SpatialSpeechPolicy.ERROR_PLAYBACK_FAILED, "Bearer SECRET_$step", uid)
            assertFalse(state.errorDetail.orEmpty().contains("SECRET_$step"))
            assertFalse(state.toString().contains("SECRET_$step"))
        }
    }
}
