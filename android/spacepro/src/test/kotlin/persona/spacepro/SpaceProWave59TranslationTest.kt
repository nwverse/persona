package persona.spacepro

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.MailTranslation
import persona.core.contracts.api.ReplyTranslationAnswer
import persona.core.contracts.api.ReplyTranslationBlock
import persona.core.contracts.api.ReplyTranslationEvent
import persona.core.contracts.api.ReplyTranslationMode
import persona.core.contracts.api.TranslationPrefs
import persona.core.contracts.api.TranslationTransport
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.SpatialTranslationCoordinator
import persona.spacepro.state.SpatialTranslationPhase
import persona.spacepro.state.SpatialTranslationPolicy
import persona.spacepro.state.SpatialTranslationReducer
import persona.spacepro.state.SpatialTranslationState

class SpaceProWave59TranslationTest {

    private class FakeTranslationTransport : TranslationTransport {
        val cancelledIds = mutableListOf<String>()
        var startCalls = 0
        var startHandler: suspend (String, String) -> ReplyTranslationAnswer = { _, _ ->
            ReplyTranslationAnswer(text = "Default")
        }
        var pollHandler: suspend (String, Int) -> ReplyTranslationAnswer = { id, after ->
            ReplyTranslationAnswer(id = id, events = listOf(ReplyTranslationEvent(type = "done")), next = after)
        }

        override suspend fun translate(texts: List<String>, target: String) = texts
        override suspend fun translateMail(account: String, uid: Long, mailbox: String, target: String) =
            MailTranslation("", "", false)

        override suspend fun startReplyTranslation(text: String, target: String): ReplyTranslationAnswer {
            startCalls += 1
            return startHandler(text, target)
        }

        override suspend fun pollReplyTranslation(id: String, after: Int): ReplyTranslationAnswer =
            pollHandler(id, after)

        override suspend fun cancelReplyTranslation(id: String) {
            cancelledIds += id
        }
    }

    @Test
    fun streamingLegacyCacheHitCancellationAndUnsupportedFlowsWorkEndToEnd() = runBlocking {
        var hubGen = 1L
        val fake = FakeTranslationTransport()
        val coordinator = SpatialTranslationCoordinator({ fake }, { hubGen })

        // Empty source rejected without RPC.
        assertFalse(coordinator.translateMessage("m0", "   "))
        assertEquals(SpatialTranslationPolicy.ERROR_EMPTY_SOURCE, coordinator.state.value.errorKey)
        assertEquals(0, fake.startCalls)

        // Streaming translation: start + delta + multiline block.cont + kept + empty-end fallback + done.
        fake.startHandler = { _, target ->
            assertEquals("ja", target)
            ReplyTranslationAnswer(
                id = "job-1",
                next = 2,
                events = listOf(
                    ReplyTranslationEvent(
                        type = "start",
                        blocks = listOf(
                            ReplyTranslationBlock(id = "b1", prefix = "> ", source = "Line1\nLine2", cont = "> "),
                            ReplyTranslationBlock(id = "b2", prefix = "\n", source = "`code()`"),
                            ReplyTranslationBlock(id = "b3", prefix = "\n", source = "FallbackSource"),
                        ),
                        suffix = "!",
                    ),
                    ReplyTranslationEvent(type = "delta", id = "b1", text = "行1"),
                ),
            )
        }
        var polls = 0
        fake.pollHandler = { id, after ->
            polls += 1
            when (polls) {
                1 -> {
                    assertEquals("job-1", id)
                    assertEquals(2, after)
                    // Intentionally regress next=0 to verify monotonic cursor protection.
                    ReplyTranslationAnswer(
                        id = id,
                        next = 0,
                        events = listOf(
                            ReplyTranslationEvent(type = "end", id = "b1", text = "行1\n行2"),
                            ReplyTranslationEvent(type = "end", id = "b2", kept = true),
                        ),
                    )
                }
                else -> {
                    assertEquals(2, after)
                    ReplyTranslationAnswer(
                        id = id,
                        next = 6,
                        events = listOf(
                            ReplyTranslationEvent(type = "end", id = "b3", kept = false, text = ""),
                            ReplyTranslationEvent(type = "done"),
                        ),
                    )
                }
            }
        }

        coordinator.setTargetLanguage("ja")
        coordinator.setDisplayMode(ReplyTranslationMode.Translation)
        assertTrue(coordinator.translateMessage("m1", "> Line1\n> Line2\n`code()`\nFallbackSource!"))
        val m1Entry = coordinator.state.value.activeEntry!!
        assertEquals(SpatialTranslationPhase.Ready, m1Entry.phase)
        assertEquals(
            "> 行1\n> 行2\n`code()`\nFallbackSource!",
            m1Entry.renderForMode(ReplyTranslationMode.Translation),
        )
        // Bilingual mode pairs original source with translated blocks via ReplyTranslationAssembler.
        val bilingual = m1Entry.renderForMode(ReplyTranslationMode.Bilingual)
        assertTrue(bilingual.contains("Line1\nLine2"))
        assertTrue(bilingual.contains("> 行1\n> 行2"))
        assertFalse(m1Entry.toString().contains("FallbackSource"))
        assertEquals(1, fake.startCalls)

        // Identical request hits bounded LRU cache with zero extra RPCs.
        assertTrue(coordinator.translateMessage("m1", "> Line1\n> Line2\n`code()`\nFallbackSource!"))
        assertEquals(1, fake.startCalls)

        // Code-only reply with empty blocks and verbatim suffix succeeds in both modes.
        fake.startHandler = { _, _ ->
            ReplyTranslationAnswer(
                id = "job-suffix",
                next = 2,
                events = listOf(
                    ReplyTranslationEvent(type = "start", blocks = emptyList(), suffix = "```kotlin\nval x = 1\n```"),
                    ReplyTranslationEvent(type = "done"),
                ),
            )
        }
        assertTrue(coordinator.translateMessage("m-code", "```kotlin\nval x = 1\n```"))
        val codeEntry = coordinator.state.value.activeEntry!!
        assertEquals("```kotlin\nval x = 1\n```", codeEntry.renderForMode(ReplyTranslationMode.Translation))
        assertEquals("```kotlin\nval x = 1\n```", codeEntry.renderForMode(ReplyTranslationMode.Bilingual))

        // Streaming Bilingual mode surfaces partial deltas live, and Error phase renders empty.
        var streamState = SpatialTranslationReducer.applyTranslating(
            SpatialTranslationState(hubGeneration = 1L),
            hubGeneration = 1L,
            messageId = "m-live",
            targetLanguage = "ja",
            sourceFingerprint = 1L,
            sourceText = "Hello",
        )
        streamState = SpatialTranslationReducer.applyStreamEvents(
            streamState,
            hubGeneration = 1L,
            messageId = "m-live",
            events = listOf(
                ReplyTranslationEvent(type = "start", blocks = listOf(ReplyTranslationBlock(id = "b1", source = "Hello"))),
                ReplyTranslationEvent(type = "delta", id = "b1", text = "こん"),
            ),
        ).first
        val liveBilingual = streamState.entries["m-live"]!!.renderForMode(ReplyTranslationMode.Bilingual)
        assertTrue(liveBilingual.contains("Hello"))
        assertTrue(liveBilingual.contains("こん"))
        val failedState = SpatialTranslationReducer.applyEntryError(
            streamState,
            hubGeneration = 1L,
            messageId = "m-live",
            errorKey = SpatialTranslationPolicy.ERROR_REQUEST_FAILED,
            errorDetail = "boom",
        )
        assertEquals("", failedState.entries["m-live"]!!.renderForMode(ReplyTranslationMode.Translation))
        assertEquals("", failedState.entries["m-live"]!!.renderForMode(ReplyTranslationMode.Bilingual))

        // Legacy whole-text response honors both Translation-only and Bilingual modes.
        fake.startHandler = { _, _ -> ReplyTranslationAnswer(id = null, text = "你好世界") }
        assertTrue(coordinator.translateMessage("m2", "Hello world", targetOverride = "zh-Hans"))
        val m2Entry = coordinator.state.value.activeEntry!!
        assertEquals("你好世界", m2Entry.renderForMode(ReplyTranslationMode.Translation))
        assertEquals("Hello world\n\n你好世界", m2Entry.renderForMode(ReplyTranslationMode.Bilingual))
        // Identical source and wholeTranslation with trailing whitespace must not duplicate.
        fake.startHandler = { _, _ -> ReplyTranslationAnswer(id = null, text = "Same text\n") }
        assertTrue(coordinator.translateMessage("m2b", "Same text"))
        assertEquals("Same text\n", coordinator.state.value.activeEntry!!.renderForMode(ReplyTranslationMode.Bilingual))

        // Dismiss with untrimmed ID cancels remote job cleanly.
        val pollStarted = CompletableDeferred<Unit>()
        val pollGate = CompletableDeferred<Unit>()
        fake.startHandler = { _, _ ->
            ReplyTranslationAnswer(
                id = "job-cancel",
                next = 1,
                events = listOf(ReplyTranslationEvent(type = "wait")),
            )
        }
        fake.pollHandler = { id, after ->
            pollStarted.complete(Unit)
            pollGate.await()
            ReplyTranslationAnswer(id = id, events = listOf(ReplyTranslationEvent(type = "done")), next = after)
        }
        val runningJob = async { coordinator.translateMessage(" m3 ", "Long text") }
        pollStarted.await()
        coordinator.dismissMessage("  m3  ")
        pollGate.complete(Unit)
        assertFalse(runningJob.await())
        assertTrue("job-cancel" in fake.cancelledIds)
        assertNull(coordinator.state.value.entries["m3"])

        // Supersede cancels prior in-flight remote job.
        val supStarted = CompletableDeferred<Unit>()
        val supGate = CompletableDeferred<Unit>()
        var supStarts = 0
        fake.startHandler = { _, _ ->
            supStarts += 1
            if (supStarts == 1) {
                ReplyTranslationAnswer(id = "job-old", next = 1, events = emptyList())
            } else {
                ReplyTranslationAnswer(id = null, text = "Superseding translation")
            }
        }
        fake.pollHandler = { id, after ->
            supStarted.complete(Unit)
            supGate.await()
            ReplyTranslationAnswer(id = id, events = emptyList(), next = after)
        }
        val oldJob = async { coordinator.translateMessage("m-sup", "Text", targetOverride = "en") }
        supStarted.await()
        assertTrue(coordinator.translateMessage("m-sup", "Text", targetOverride = "fr"))
        supGate.complete(Unit)
        assertFalse(oldJob.await())
        assertTrue("job-old" in fake.cancelledIds)
        assertEquals("Superseding translation", coordinator.state.value.entries["m-sup"]?.renderedTranslation)

        // Coroutine cancellation propagates CancellationException AND cancels remote job.
        val cancelStarted = CompletableDeferred<Unit>()
        val cancelGate = CompletableDeferred<Unit>()
        fake.startHandler = { _, _ ->
            ReplyTranslationAnswer(id = "job-coro-cancel", next = 1, events = emptyList())
        }
        fake.pollHandler = { id, after ->
            cancelStarted.complete(Unit)
            cancelGate.await()
            ReplyTranslationAnswer(id = id, events = emptyList(), next = after)
        }
        var caughtCancel = false
        val coroJob = launch {
            try {
                coordinator.translateMessage("m4", "Cancel me")
            } catch (_: CancellationException) {
                caughtCancel = true
            }
        }
        cancelStarted.await()
        coroJob.cancel()
        coroJob.join()
        assertTrue(caughtCancel)
        assertTrue("job-coro-cancel" in fake.cancelledIds)

        // 150 progressing delta polls complete cleanly without premature poll_timeout.
        var deltaStep = 0
        fake.startHandler = { _, _ ->
            ReplyTranslationAnswer(
                id = "job-long",
                next = 1,
                events = listOf(
                    ReplyTranslationEvent(
                        type = "start",
                        blocks = listOf(ReplyTranslationBlock(id = "b1", source = "Long")),
                    ),
                ),
            )
        }
        fake.pollHandler = { id, after ->
            deltaStep += 1
            if (deltaStep < 150) {
                ReplyTranslationAnswer(
                    id = id,
                    next = after + 1,
                    events = listOf(ReplyTranslationEvent(type = "delta", id = "b1", text = "a")),
                )
            } else {
                ReplyTranslationAnswer(
                    id = id,
                    next = after + 1,
                    events = listOf(
                        ReplyTranslationEvent(type = "end", id = "b1", text = "final-long"),
                        ReplyTranslationEvent(type = "done"),
                    ),
                )
            }
        }
        assertTrue(coordinator.translateMessage("m-long", "Long"))
        assertEquals("final-long", coordinator.state.value.entries["m-long"]?.renderedTranslation)

        // 404 translation_gone during poll and 404 no_manager on start keep supported=true.
        fake.startHandler = { _, _ -> ReplyTranslationAnswer(id = "job-gone", next = 1, events = emptyList()) }
        fake.pollHandler = { _, _ -> throw HubFailure(HubError.Server, status = 404, code = "translation_gone") }
        assertFalse(coordinator.translateMessage("m-gone", "Text"))
        assertTrue(coordinator.state.value.supported)

        fake.startHandler = { _, _ -> throw HubFailure(HubError.Server, status = 404, code = "no_manager") }
        assertFalse(coordinator.translateMessage("m5", "Text"))
        assertTrue(coordinator.state.value.supported)

        // Route-level 404 on start degrades cleanly to unsupported with no duplicate errorKey banner.
        fake.startHandler = { _, _ -> throw HubFailure(HubError.Server, status = 404) }
        assertFalse(coordinator.translateMessage("m6", "Text"))
        assertFalse(coordinator.state.value.supported)
        assertNull(coordinator.state.value.errorKey)

        // Hub switch resets cache & supported state while preserving language/display mode.
        hubGen = 2L
        coordinator.onHubChanged(2L)
        assertTrue(coordinator.state.value.supported)
        assertTrue(coordinator.state.value.entries.isEmpty())
        assertEquals("ja", coordinator.state.value.targetLanguage)
        assertEquals(ReplyTranslationMode.Translation, coordinator.state.value.displayMode)
    }

    @Test
    fun lruBoundProtectsTranslatingEntriesAndRedactsSecretsAndSurrogates() {
        var state = SpatialTranslationState(hubGeneration = 5L)
        state = SpatialTranslationReducer.applyTranslating(
            state,
            hubGeneration = 5L,
            messageId = "in-flight",
            targetLanguage = TranslationPrefs.DEFAULT_TARGET,
            sourceFingerprint = SpatialTranslationPolicy.sourceFingerprint("live"),
        )
        repeat(100) { i ->
            val id = "msg-$i"
            state = SpatialTranslationReducer.applyTranslating(
                state,
                hubGeneration = 5L,
                messageId = id,
                targetLanguage = TranslationPrefs.DEFAULT_TARGET,
                sourceFingerprint = SpatialTranslationPolicy.sourceFingerprint("src-$i"),
            )
            state = SpatialTranslationReducer.applyCompleted(state, 5L, id, wholeTranslation = "translated-$i")
            assertTrue(state.entries.size <= SpatialTranslationPolicy.MAX_CACHE_ENTRIES)
            assertEquals(state, SpatialTranslationReducer.applyRemoveEntry(state, 999L, id))
            assertEquals(state, SpatialTranslationReducer.applyGlobalError(state, 999L, "err", null))
        }
        assertEquals(SpatialTranslationPolicy.MAX_CACHE_ENTRIES, state.entries.size)
        // Protected in-flight Translating entry survives eviction of older Ready entries.
        assertTrue("in-flight" in state.entries)
        assertFalse("msg-0" in state.entries)
        assertTrue("msg-99" in state.entries)

        // Independent secret redaction checks (Cookie, Bearer, snake_case access_token/client_secret).
        assertFalse(SpatialTranslationPolicy.redact("Cookie: sid=COOKIE_1; k=COOKIE_2").orEmpty().contains("COOKIE_2"))
        assertFalse(SpatialTranslationPolicy.redact("Bearer JWT_TOP_SECRET").orEmpty().contains("JWT_TOP_SECRET"))
        assertFalse(SpatialTranslationPolicy.redact("access_token=ACC_SECRET client_secret=CLI_SECRET").orEmpty().contains("ACC_SECRET"))
        assertFalse(SpatialTranslationPolicy.redact("access_token=ACC_SECRET client_secret=CLI_SECRET").orEmpty().contains("CLI_SECRET"))
        assertFalse(state.toString().contains("translated-99"))

        // Surrogate-safe truncation on source normalization.
        val longEmoji = "😀".repeat(SpatialTranslationPolicy.MAX_SOURCE_CODE_POINTS + 10)
        val normalized = SpatialTranslationPolicy.normalizeSource(longEmoji)
        assertEquals(SpatialTranslationPolicy.MAX_SOURCE_CODE_POINTS, normalized.codePointCount(0, normalized.length))
        assertFalse(Character.isHighSurrogate(normalized.last()))
    }
}
