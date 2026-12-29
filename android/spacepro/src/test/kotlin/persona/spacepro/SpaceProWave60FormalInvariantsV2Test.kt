package persona.spacepro

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.w3c.dom.Element
import persona.core.contracts.WorkspaceBoardSettings
import persona.core.contracts.api.ReplyTranslationMode
import persona.core.contracts.api.TranslationPrefs
import persona.core.contracts.api.WorkspaceBoardReadResult
import persona.core.contracts.api.WorkspaceBoardSettingResult
import persona.spacepro.state.RedactedInstallCode
import persona.spacepro.state.SpatialAgentArchivesPolicy
import persona.spacepro.state.SpatialAgentArchivesReducer
import persona.spacepro.state.SpatialAgentArchivesState
import persona.spacepro.state.SpatialArtifactsPolicy
import persona.spacepro.state.SpatialArtifactsReducer
import persona.spacepro.state.SpatialArtifactsState
import persona.spacepro.state.SpatialCollabPolicy
import persona.spacepro.state.SpatialCollabReducer
import persona.spacepro.state.SpatialCollabState
import persona.spacepro.state.SpatialHubManagersPolicy
import persona.spacepro.state.SpatialHubManagersReducer
import persona.spacepro.state.SpatialHubManagersState
import persona.spacepro.state.SpatialHubOpsBackupsPolicy
import persona.spacepro.state.SpatialHubOpsBackupsReducer
import persona.spacepro.state.SpatialHubOpsBackupsState
import persona.spacepro.state.SpatialHubRosterPolicy
import persona.spacepro.state.SpatialPushGradingPolicy
import persona.spacepro.state.SpatialPushGradingReducer
import persona.spacepro.state.SpatialPushGradingState
import persona.spacepro.state.SpatialShortcutCatalog
import persona.spacepro.state.SpatialShortcutV2Resolver
import persona.spacepro.state.SpatialSpeechPolicy
import persona.spacepro.state.SpatialSpeechReducer
import persona.spacepro.state.SpatialSpeechState
import persona.spacepro.state.SpatialTranslationEntry
import persona.spacepro.state.SpatialTranslationPhase
import persona.spacepro.state.SpatialTranslationPolicy
import persona.spacepro.state.SpatialTranslationReducer
import persona.spacepro.state.SpatialTranslationState
import persona.spacepro.state.SpatialWorkspaceBoardPolicy
import persona.spacepro.state.SpatialWorkspaceBoardReducer
import persona.spacepro.state.SpatialWorkspaceBoardState
import java.io.File
import javax.xml.parsers.DocumentBuilderFactory
import kotlin.random.Random

/**
 * Wave 60 cross-wave formal invariants & resource audit suite spanning Waves 49–59.
 */
class SpaceProWave60FormalInvariantsV2Test {

    @Test
    fun wave50To59RedactionAndStateToStringNeverLeakSecrets() {
        val secretSamples = listOf(
            "Authorization: Bearer SECRET_BEARER_TOKEN_60" to "SECRET_BEARER_TOKEN_60",
            "Cookie: sid=COOKIE_ALPHA_60; refresh=COOKIE_BETA_60" to "COOKIE_BETA_60",
            "api_key=RAW_API_KEY_60" to "RAW_API_KEY_60",
            "password=SUPER_PASS_60" to "SUPER_PASS_60",
            "token=OPAQUE_TOKEN_60" to "OPAQUE_TOKEN_60",
        )
        for ((input, secret) in secretSamples) {
            assertFalse(SpatialHubManagersPolicy.redactMessage(input).orEmpty().contains(secret))
            assertFalse(SpatialPushGradingPolicy.redactMessage(input).orEmpty().contains(secret))
            assertFalse(SpatialHubOpsBackupsPolicy.redactMessage(input).orEmpty().contains(secret))
            assertFalse(SpatialWorkspaceBoardPolicy.redact(input).orEmpty().contains(secret))
            assertFalse(SpatialArtifactsPolicy.redact(input).orEmpty().contains(secret))
            assertFalse(SpatialAgentArchivesPolicy.redact(input).orEmpty().contains(secret))
            assertFalse(SpatialCollabPolicy.redact(input).orEmpty().contains(secret))
            assertFalse(SpatialSpeechPolicy.redact(input).orEmpty().contains(secret))
            assertFalse(SpatialTranslationPolicy.redact(input).orEmpty().contains(secret))
        }

        val leakMarker = "NEVER_IN_TO_STRING_60"
        val states: List<Any> = listOf(
            RedactedInstallCode(
                issuedSeq = 1L,
                managerId = "m1",
                managerName = "Main",
                code = leakMarker,
                expiresAt = "2026-12-31T00:00:00Z",
            ),
            SpatialHubManagersState(errorDetail = leakMarker),
            SpatialPushGradingState(errorDetail = leakMarker),
            SpatialHubOpsBackupsState(errorDetail = leakMarker),
            SpatialWorkspaceBoardState(errorDetail = leakMarker),
            SpatialArtifactsState(errorDetail = leakMarker),
            SpatialAgentArchivesState(errorDetail = leakMarker),
            SpatialCollabState(errorDetail = leakMarker),
            SpatialSpeechState(errorDetail = leakMarker),
            SpatialTranslationState(errorDetail = leakMarker),
            SpatialTranslationEntry(
                messageId = "m1",
                targetLanguage = "ja",
                sourceFingerprint = 1L,
                sourceText = leakMarker,
                phase = SpatialTranslationPhase.Ready,
                wholeTranslation = leakMarker,
                errorDetail = leakMarker,
            ),
        )
        for (state in states) {
            assertFalse("${state::class.simpleName}.toString leaked secret", state.toString().contains(leakMarker))
        }
    }

    @Test
    fun wave50To59ReducersStrictlyIsolateForeignHubGenerations() {
        val rng = Random(60060)
        repeat(100) {
            val activeGen = rng.nextLong(1L, 1_000L)
            val foreignGen = activeGen + rng.nextLong(1L, 500L)

            val managers = SpatialHubManagersReducer.resetForHub(activeGen)
            assertEquals(managers, SpatialHubManagersReducer.applyError(managers, foreignGen, "e", "d"))

            val push = SpatialPushGradingReducer.resetForScope(activeGen, "mgr-1")
            assertEquals(push, SpatialPushGradingReducer.applyError(push, foreignGen, "mgr-1", "e", "d"))
            assertEquals(push, SpatialPushGradingReducer.applyError(push, activeGen, "mgr-2", "e", "d"))

            val ops = SpatialHubOpsBackupsReducer.resetForHub(activeGen)
            assertEquals(ops, SpatialHubOpsBackupsReducer.applyError(ops, foreignGen, "e", "d"))

            val artifacts = SpatialArtifactsReducer.resetForHub(activeGen)
            assertEquals(artifacts, SpatialArtifactsReducer.applyError(artifacts, foreignGen, "e", "d"))

            val archives = SpatialAgentArchivesReducer.resetForHub(activeGen)
            assertEquals(archives, SpatialAgentArchivesReducer.applyError(archives, foreignGen, "e", "d"))

            val collab = SpatialCollabReducer.resetForHub(activeGen)
            assertEquals(collab, SpatialCollabReducer.applyError(collab, foreignGen, "e", "d"))

            val speech = SpatialSpeechReducer.resetForHub(activeGen)
            assertEquals(speech, SpatialSpeechReducer.applyError(speech, foreignGen, "e", "d"))
            assertEquals(speech, SpatialSpeechReducer.applyStopped(speech, foreignGen))

            val translation = SpatialTranslationReducer.resetForHub(activeGen)
            assertEquals(translation, SpatialTranslationReducer.applyGlobalError(translation, foreignGen, "e", "d"))
            assertEquals(translation, SpatialTranslationReducer.applyRemoveEntry(translation, foreignGen, "m1"))

            // Workspace board rejects foreign hub generations cleanly.
            val board = SpatialWorkspaceBoardReducer.resetForHub(activeGen)
            assertEquals(
                board,
                SpatialWorkspaceBoardReducer.applyLoaded(
                    state = board,
                    hubGeneration = foreignGen,
                    settingsResult = WorkspaceBoardSettingResult.Loaded(WorkspaceBoardSettings(enabled = true)),
                    boardResult = WorkspaceBoardReadResult.Unsupported,
                ),
            )
        }
    }

    @Test
    fun wave49To59BoundsSurrogateSafetyShortcutConflictsAndBilingualRenderingHold() {
        // Wave 49: route deduplication & cap.
        val rawRoutes = (1..20).flatMap { i ->
            listOf("https://hub$i.example.com/", "https://hub$i.example.com")
        }
        val normalizedRoutes = SpatialHubRosterPolicy.normalizeRoutes(rawRoutes)
        assertEquals(SpatialHubRosterPolicy.MAX_ROUTES_PER_HUB, normalizedRoutes.size)
        assertEquals(normalizedRoutes.size, normalizedRoutes.toSet().size)
        assertTrue(SpatialHubRosterPolicy.sanitizeLabel("a".repeat(200)).length <= SpatialHubRosterPolicy.MAX_LABEL_CHARS)

        // Wave 52: V2 shortcut catalog has unique IDs and every active V2 chord resolves without V1 conflict.
        val entries = SpatialShortcutCatalog.entriesFor(null)
        assertTrue(entries.isNotEmpty())
        assertEquals(entries.size, entries.map { it.id }.toSet().size)
        val activeV2Chords = listOf(
            SpatialShortcutV2Resolver.KEYCODE_SLASH to true,
            SpatialShortcutV2Resolver.KEYCODE_S to true,
            SpatialShortcutV2Resolver.KEYCODE_M to true,
            SpatialShortcutV2Resolver.KEYCODE_SLASH to false,
            SpatialShortcutV2Resolver.KEYCODE_LEFT_BRACKET to false,
            SpatialShortcutV2Resolver.KEYCODE_RIGHT_BRACKET to false,
        )
        for ((keyCode, shift) in activeV2Chords) {
            for ((meta, ctrl) in listOf(true to false, false to true)) {
                assertNotNull(
                    "V2 chord key=$keyCode shift=$shift meta=$meta ctrl=$ctrl must resolve",
                    SpatialShortcutV2Resolver.resolveV2(
                        keyCode = keyCode,
                        metaPressed = meta,
                        ctrlPressed = ctrl,
                        altPressed = false,
                        shiftPressed = shift,
                    ),
                )
                assertFalse(
                    "V2 chord key=$keyCode shift=$shift meta=$meta ctrl=$ctrl conflicts with V1",
                    SpatialShortcutV2Resolver.hasV1Conflict(
                        keyCode = keyCode,
                        metaPressed = meta,
                        ctrlPressed = ctrl,
                        altPressed = false,
                        shiftPressed = shift,
                    ),
                )
            }
        }

        // Wave 53: backup retain bounds & NUL directory rejection.
        assertFalse(SpatialHubOpsBackupsPolicy.isValidRetain(0))
        assertTrue(SpatialHubOpsBackupsPolicy.isValidRetain(1))
        assertTrue(SpatialHubOpsBackupsPolicy.isValidRetain(50))
        assertFalse(SpatialHubOpsBackupsPolicy.isValidRetain(51))
        assertTrue(SpatialHubOpsBackupsPolicy.hasInvalidDirectory("/tmp/bad\u0000path"))

        // Wave 54 / 57 / 58 / 59: surrogate-safe Unicode code-point truncation.
        val longBoardTitle = SpatialWorkspaceBoardPolicy.normalizeTitle("🚀".repeat(SpatialWorkspaceBoardPolicy.MAX_TITLE_CODE_POINTS + 15))
        assertEquals(SpatialWorkspaceBoardPolicy.MAX_TITLE_CODE_POINTS, longBoardTitle.codePointCount(0, longBoardTitle.length))
        assertFalse(Character.isHighSurrogate(longBoardTitle.last()))

        val longTopic = SpatialCollabPolicy.normalizeTopic("🌐".repeat(SpatialCollabPolicy.MAX_TOPIC_CODE_POINTS + 15))
        assertEquals(SpatialCollabPolicy.MAX_TOPIC_CODE_POINTS, longTopic.codePointCount(0, longTopic.length))
        assertFalse(Character.isHighSurrogate(longTopic.last()))

        val longSpeech = SpatialSpeechPolicy.sanitizeForSpeech("🎙".repeat(SpatialSpeechPolicy.MAX_SPOKEN_CODE_POINTS + 15))
        assertEquals(SpatialSpeechPolicy.MAX_SPOKEN_CODE_POINTS, longSpeech.codePointCount(0, longSpeech.length))
        assertFalse(Character.isHighSurrogate(longSpeech.last()))

        val longSource = SpatialTranslationPolicy.normalizeSource("🌍".repeat(SpatialTranslationPolicy.MAX_SOURCE_CODE_POINTS + 15))
        assertEquals(SpatialTranslationPolicy.MAX_SOURCE_CODE_POINTS, longSource.codePointCount(0, longSource.length))
        assertFalse(Character.isHighSurrogate(longSource.last()))

        // Wave 55: sharing origin validation.
        assertTrue(SpatialArtifactsPolicy.isValidSharingOrigin("https://share.example.com"))
        assertTrue(SpatialArtifactsPolicy.isValidSharingOrigin("http://localhost:8080"))
        assertFalse(SpatialArtifactsPolicy.isValidSharingOrigin("https://share.example.com/path"))
        assertFalse(SpatialArtifactsPolicy.isValidSharingOrigin("http://share.example.com"))

        // Wave 58: speech rate clamping.
        for (candidate in listOf(Float.NaN, Float.POSITIVE_INFINITY, Float.NEGATIVE_INFINITY, -5f, 0.5f, 1.0f, 5.0f)) {
            val clamped = SpatialSpeechPolicy.clampSpeechRate(candidate)
            assertTrue(clamped in SpatialSpeechPolicy.MIN_SPEECH_RATE..SpatialSpeechPolicy.MAX_SPEECH_RATE)
        }

        // Wave 59: bounded LRU and distinct Bilingual vs Translation-only output.
        var tState = SpatialTranslationState(hubGeneration = 1L)
        repeat(80) { i ->
            tState = SpatialTranslationReducer.applyTranslating(
                tState,
                hubGeneration = 1L,
                messageId = "m-$i",
                targetLanguage = TranslationPrefs.DEFAULT_TARGET,
                sourceFingerprint = i.toLong(),
                sourceText = "Source $i",
            )
            tState = SpatialTranslationReducer.applyCompleted(tState, 1L, "m-$i", wholeTranslation = "译文 $i")
        }
        assertEquals(SpatialTranslationPolicy.MAX_CACHE_ENTRIES, tState.entries.size)
        val latest = tState.entries["m-79"]!!
        assertEquals("译文 79", latest.renderForMode(ReplyTranslationMode.Translation))
        assertEquals("Source 79\n\n译文 79", latest.renderForMode(ReplyTranslationMode.Bilingual))
    }

    @Test
    fun trilingualStringResourcesMaintainExactParityFormatSpecifiersAndTerminology() {
        val resDir = listOf(
            File("src/main/res"),
            File("spacepro/src/main/res"),
            File("android/spacepro/src/main/res"),
        ).firstOrNull { File(it, "values/strings.xml").isFile }
            ?: error("Could not locate spacepro src/main/res from cwd=${File(".").absolutePath}")

        val formatSpecifierRegex = Regex("%(?:\\d+\\$)?[-#+ 0,(]*\\d*(?:\\.\\d+)?[a-zA-Z%]")

        fun parseLocale(folder: String): Map<String, String> {
            val file = File(resDir, "$folder/strings.xml")
            assertTrue("Missing $file", file.isFile)
            val doc = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(file)
            val nodes = doc.getElementsByTagName("string")
            val result = LinkedHashMap<String, String>(nodes.length)
            for (i in 0 until nodes.length) {
                val el = nodes.item(i) as? Element ?: continue
                if (el.getAttribute("translatable") == "false") continue
                val name = el.getAttribute("name")
                assertFalse("Duplicate translatable string '$name' in $folder", name in result)
                result[name] = el.textContent.orEmpty()
            }
            return result
        }

        val en = parseLocale("values")
        val zh = parseLocale("values-zh")
        val ja = parseLocale("values-ja")

        assertTrue("Expected > 2000 translatable strings", en.size > 2_000)
        assertEquals("values-zh keys must match values", en.keys, zh.keys)
        assertEquals("values-ja keys must match values", en.keys, ja.keys)

        for ((key, enValue) in en) {
            val enSpecs = formatSpecifierRegex.findAll(enValue).map { it.value }.sorted().toList()
            val zhSpecs = formatSpecifierRegex.findAll(zh.getValue(key)).map { it.value }.sorted().toList()
            val jaSpecs = formatSpecifierRegex.findAll(ja.getValue(key)).map { it.value }.sorted().toList()
            assertEquals("Format specifier mismatch in values-zh for $key", enSpecs, zhSpecs)
            assertEquals("Format specifier mismatch in values-ja for $key", enSpecs, jaSpecs)
        }

        val zhForbidden = zh.filterValues { it.contains("智能体") }.keys
        assertTrue("Chinese strings must use 'Agent', not '智能体': $zhForbidden", zhForbidden.isEmpty())
    }
}
