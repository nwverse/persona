package persona.spacepro.state

import java.util.Locale

/**
 * Lifecycle status for Space Pro's spoken-reply TTS playback.
 */
enum class SpatialSpeechStatus {
    Idle,
    Preparing,
    Speaking,
    Unavailable,
}

/**
 * Immutable snapshot for Space Pro's spoken-reply TTS playback & dictation AudioFocus interlock.
 */
data class SpatialSpeechState(
    val hubGeneration: Long = 0L,
    val status: SpatialSpeechStatus = SpatialSpeechStatus.Idle,
    val activeMessageId: String? = null,
    val activeUtteranceId: String? = null,
    val speechRate: Float = SpatialSpeechPolicy.DEFAULT_SPEECH_RATE,
    val autoSpeakReplies: Boolean = false,
    val dictationActive: Boolean = false,
    val errorKey: String? = null,
    val errorDetail: String? = null,
) {
    val isSpeaking: Boolean
        get() = status == SpatialSpeechStatus.Preparing || status == SpatialSpeechStatus.Speaking

    override fun toString(): String =
        "SpatialSpeechState(hubGeneration=$hubGeneration, status=$status, " +
            "hasActiveMessage=${activeMessageId != null}, speechRate=$speechRate, " +
            "autoSpeakReplies=$autoSpeakReplies, dictationActive=$dictationActive, errorKey=$errorKey)"
}

object SpatialSpeechPolicy {
    const val MIN_SPEECH_RATE = 0.75f
    const val DEFAULT_SPEECH_RATE = 1.0f
    const val MAX_SPEECH_RATE = 1.75f
    const val MAX_SPOKEN_CODE_POINTS = 1_600
    const val MAX_REDACT_CODE_POINTS = 160

    val SPEECH_RATE_PRESETS: List<Float> = listOf(0.85f, 1.0f, 1.25f, 1.5f)

    const val ERROR_UNAVAILABLE = "tts_unavailable"
    const val ERROR_EMPTY_CONTENT = "empty_content"
    const val ERROR_DICTATION_ACTIVE = "dictation_active"
    const val ERROR_PLAYBACK_FAILED = "playback_failed"

    private val FENCED_CODE_REGEX = Regex("```[\\s\\S]*?(?:```|$)|~~~[\\s\\S]*?(?:~~~|$)")
    private val MARKDOWN_LINK_REGEX = Regex("\\[([^\\]]+)]\\([^)]+\\)")
    private val INLINE_EMPHASIS_NO_UNDERSCORE_REGEX = Regex("[`*~]+")
    private val UNDERSCORE_EMPHASIS_REGEX = Regex("(?<!\\w)_+|_+(?!\\w)")
    private val SECRET_REGEX = Regex(
        "(?i)(\\bbearer\\s+\\S+|\\bbasic\\s+[a-z0-9+/=]{12,}|\\b(?:authorization|cookie|set-cookie)[\"']?\\s*[:=]\\s*[^\\r\\n]+|\\b(?:token|secret|password|passcode|auth[_-]?code|api[_-]?key)[\"']?\\s*[=:]\\s*[\"']?[^\"'\\s,;&]+|\\b(?:sk-[a-z0-9_-]{8,}|gh[pousr]_[a-z0-9_]{8,}|xox[baprs]-[a-z0-9-]{8,})\\b)",
    )
    private val URL_REGEX = Regex("(?i)\\b(?:https?|wss?)://\\S+")
    private val CONTROL_CHARS_REGEX = Regex("[\\u0000-\\u001F\\u007F-\\u009F]")
    private val BLOCK_MARKDOWN_REGEX = Regex("(?m)^\\s*[#>]+\\s*")
    private val WHITESPACE_REGEX = Regex("\\s+")

    fun clampSpeechRate(rate: Float): Float =
        if (!rate.isFinite()) DEFAULT_SPEECH_RATE else rate.coerceIn(MIN_SPEECH_RATE, MAX_SPEECH_RATE)

    fun formatRateBadge(rate: Float): String {
        val clamped = clampSpeechRate(rate)
        val raw = String.format(Locale.US, "%.2f", clamped)
            .trimEnd('0')
            .let { if (it.endsWith('.')) "${it}0" else it }
        return "${raw}x"
    }

    /**
     * Converts an assistant reply into safe plain speech text: strips closed and unclosed fenced
     * code blocks, unwraps markdown emphasis before redacting secrets/credentials, removes raw
     * URLs and control characters, collapses whitespace, and truncates cleanly on a Unicode
     * code-point boundary.
     */
    fun sanitizeForSpeech(raw: String): String {
        if (raw.isBlank()) return ""
        val withoutCode = FENCED_CODE_REGEX.replace(raw, " ")
        val withoutLinks = MARKDOWN_LINK_REGEX.replace(withoutCode) { it.groupValues[1] }
        val withoutInlineStars = INLINE_EMPHASIS_NO_UNDERSCORE_REGEX.replace(withoutLinks, "")
        val withoutSecrets = SECRET_REGEX.replace(withoutInlineStars, " ")
        val withoutUrls = URL_REGEX.replace(withoutSecrets, " ")
        val withoutBlocks = BLOCK_MARKDOWN_REGEX.replace(withoutUrls, " ")
        val withoutUnderscores = UNDERSCORE_EMPHASIS_REGEX.replace(withoutBlocks, "")
        val withoutControls = CONTROL_CHARS_REGEX.replace(withoutUnderscores, " ")
        val collapsed = WHITESPACE_REGEX.replace(withoutControls, " ").trim()
        if (collapsed.isEmpty()) return ""
        return truncateCodePoints(collapsed, MAX_SPOKEN_CODE_POINTS).trimEnd()
    }

    fun redact(raw: String?): String? {
        val cleaned = raw?.let { CONTROL_CHARS_REGEX.replace(it, " ") }?.trim()?.takeIf { it.isNotEmpty() } ?: return null
        val redacted = cleaned.replace(SECRET_REGEX, "[redacted]")
        return truncateCodePoints(redacted, MAX_REDACT_CODE_POINTS)
    }

    private fun truncateCodePoints(text: String, maxCodePoints: Int): String {
        val count = text.codePointCount(0, text.length)
        if (count <= maxCodePoints) return text
        return text.substring(0, text.offsetByCodePoints(0, maxCodePoints))
    }
}

object SpatialSpeechReducer {
    fun resetForHub(
        hubGeneration: Long,
        previous: SpatialSpeechState? = null,
    ): SpatialSpeechState = SpatialSpeechState(
        hubGeneration = hubGeneration,
        status = if (previous?.status == SpatialSpeechStatus.Unavailable) {
            SpatialSpeechStatus.Unavailable
        } else {
            SpatialSpeechStatus.Idle
        },
        speechRate = SpatialSpeechPolicy.clampSpeechRate(
            previous?.speechRate ?: SpatialSpeechPolicy.DEFAULT_SPEECH_RATE,
        ),
        autoSpeakReplies = previous?.autoSpeakReplies ?: false,
        dictationActive = previous?.dictationActive ?: false,
    )

    fun applySpeechRate(state: SpatialSpeechState, rate: Float): SpatialSpeechState =
        state.copy(speechRate = SpatialSpeechPolicy.clampSpeechRate(rate))

    fun applyAutoSpeak(state: SpatialSpeechState, enabled: Boolean): SpatialSpeechState =
        state.copy(autoSpeakReplies = enabled)

    fun applyDictationState(state: SpatialSpeechState, active: Boolean): SpatialSpeechState {
        if (active) {
            val nextStatus = if (state.status == SpatialSpeechStatus.Unavailable) {
                SpatialSpeechStatus.Unavailable
            } else {
                SpatialSpeechStatus.Idle
            }
            return state.copy(
                status = nextStatus,
                activeMessageId = null,
                activeUtteranceId = null,
                dictationActive = true,
            )
        }
        val clearDictationErr = state.errorKey == SpatialSpeechPolicy.ERROR_DICTATION_ACTIVE
        return state.copy(
            dictationActive = false,
            errorKey = if (clearDictationErr) null else state.errorKey,
            errorDetail = if (clearDictationErr) null else state.errorDetail,
        )
    }

    fun applySpeakRequested(
        state: SpatialSpeechState,
        hubGeneration: Long,
        messageId: String,
        utteranceId: String,
    ): SpatialSpeechState {
        if (state.hubGeneration != hubGeneration || state.dictationActive) return state
        return state.copy(
            status = SpatialSpeechStatus.Preparing,
            activeMessageId = messageId,
            activeUtteranceId = utteranceId,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyUtteranceStarted(
        state: SpatialSpeechState,
        hubGeneration: Long,
        utteranceId: String,
    ): SpatialSpeechState {
        if (state.hubGeneration != hubGeneration || state.activeUtteranceId != utteranceId) return state
        return state.copy(status = SpatialSpeechStatus.Speaking)
    }

    fun applyUtteranceCompleted(
        state: SpatialSpeechState,
        hubGeneration: Long,
        utteranceId: String,
    ): SpatialSpeechState {
        if (state.hubGeneration != hubGeneration || state.activeUtteranceId != utteranceId) return state
        return state.copy(
            status = SpatialSpeechStatus.Idle,
            activeMessageId = null,
            activeUtteranceId = null,
        )
    }

    fun applyStopped(
        state: SpatialSpeechState,
        hubGeneration: Long,
    ): SpatialSpeechState {
        if (state.hubGeneration != hubGeneration) return state
        val nextStatus = if (state.status == SpatialSpeechStatus.Unavailable) {
            SpatialSpeechStatus.Unavailable
        } else {
            SpatialSpeechStatus.Idle
        }
        return state.copy(
            status = nextStatus,
            activeMessageId = null,
            activeUtteranceId = null,
        )
    }

    fun applyUnavailable(
        state: SpatialSpeechState,
        hubGeneration: Long,
        surfaceError: Boolean,
        detail: String? = null,
    ): SpatialSpeechState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            status = SpatialSpeechStatus.Unavailable,
            activeMessageId = null,
            activeUtteranceId = null,
            errorKey = if (surfaceError) SpatialSpeechPolicy.ERROR_UNAVAILABLE else state.errorKey,
            errorDetail = if (surfaceError) SpatialSpeechPolicy.redact(detail) else state.errorDetail,
        )
    }

    fun applyError(
        state: SpatialSpeechState,
        hubGeneration: Long,
        errorKey: String,
        errorDetail: String?,
        utteranceId: String? = null,
    ): SpatialSpeechState {
        if (state.hubGeneration != hubGeneration) return state
        if (utteranceId != null && state.activeUtteranceId != utteranceId) return state
        val nextStatus = if (utteranceId != null && state.status != SpatialSpeechStatus.Unavailable) {
            SpatialSpeechStatus.Idle
        } else {
            state.status
        }
        return state.copy(
            status = nextStatus,
            activeMessageId = if (utteranceId != null) null else state.activeMessageId,
            activeUtteranceId = if (utteranceId != null) null else state.activeUtteranceId,
            errorKey = errorKey,
            errorDetail = SpatialSpeechPolicy.redact(errorDetail),
        )
    }
}
