package persona.spacepro.state

import persona.core.contracts.api.ReplyTranslationBlock
import persona.core.contracts.api.ReplyTranslationEvent
import persona.core.contracts.api.ReplyTranslationMode
import persona.core.contracts.api.TranslationPrefs
import persona.core.domain.translate.ReplyTranslationAssembler
import persona.core.domain.translate.ReplyTranslationBlockState
import persona.core.hub.HubFailure

/**
 * Lifecycle phase for an inline message translation entry.
 */
enum class SpatialTranslationPhase {
    Idle,
    Translating,
    Ready,
    Error,
}

/**
 * Per-message translation cache entry stored in [SpatialTranslationState.entries].
 */
data class SpatialTranslationEntry(
    val messageId: String,
    val targetLanguage: String,
    val sourceFingerprint: Long,
    val sourceText: String = "",
    val phase: SpatialTranslationPhase = SpatialTranslationPhase.Idle,
    val blocks: List<ReplyTranslationBlock>? = null,
    val suffix: String = "",
    val blockStates: Map<String, ReplyTranslationBlockState> = emptyMap(),
    val wholeTranslation: String? = null,
    val errorKey: String? = null,
    val errorDetail: String? = null,
) {
    val renderedTranslation: String
        get() {
            if (phase == SpatialTranslationPhase.Idle || phase == SpatialTranslationPhase.Error) return ""
            return ReplyTranslationAssembler.translatedMarkdown(
                blocks = blocks,
                suffix = suffix,
                states = blockStates,
                running = phase == SpatialTranslationPhase.Translating,
                whole = wholeTranslation?.takeIf { it.isNotBlank() },
            )
        }

    /**
     * Renders this entry according to [mode]: replacement translation for
     * [ReplyTranslationMode.Translation], or paired original + live/settled translation for
     * [ReplyTranslationMode.Bilingual]. Returns empty string while [SpatialTranslationPhase.Idle]
     * or [SpatialTranslationPhase.Error] so failed translations never masquerade as translated text.
     */
    fun renderForMode(mode: ReplyTranslationMode): String {
        if (phase == SpatialTranslationPhase.Idle || phase == SpatialTranslationPhase.Error) return ""
        return when (mode) {
            ReplyTranslationMode.Translation -> renderedTranslation
            ReplyTranslationMode.Bilingual -> {
                val whole = wholeTranslation?.takeIf { it.isNotBlank() }
                when {
                    whole != null -> {
                        val src = sourceText.trim()
                        if (src.isNotEmpty() && src != whole.trim()) {
                            "$src\n\n$whole"
                        } else {
                            whole
                        }
                    }
                    blocks != null -> buildBilingualPlainText(blocks, suffix, blockStates)
                    else -> ""
                }
            }
        }
    }

    private fun buildBilingualPlainText(
        blockList: List<ReplyTranslationBlock>,
        trailingSuffix: String,
        states: Map<String, ReplyTranslationBlockState>,
    ): String {
        val out = StringBuilder()
        for (b in blockList) {
            out.append(b.prefix)
            out.append(b.source)
            val st = states[b.id]
            if (st != null && !st.kept && st.text.isNotEmpty()) {
                out.append('\n')
                out.append(b.cont.orEmpty())
                out.append(ReplyTranslationAssembler.inPlace(b, st.text))
            }
        }
        out.append(trailingSuffix)
        return out.toString()
    }

    override fun toString(): String {
        val hasContent = phase != SpatialTranslationPhase.Idle &&
            phase != SpatialTranslationPhase.Error &&
            (!wholeTranslation.isNullOrBlank() || blockStates.values.any { it.text.isNotEmpty() || it.kept } || suffix.isNotBlank())
        return "SpatialTranslationEntry(messageId=$messageId, targetLanguage=$targetLanguage, " +
            "phase=$phase, blockCount=${blocks?.size ?: 0}, hasTranslation=$hasContent, " +
            "errorKey=$errorKey)"
    }
}

/**
 * Immutable snapshot for Space Pro's inline message translation panel and bounded LRU cache.
 */
data class SpatialTranslationState(
    val hubGeneration: Long = 0L,
    val targetLanguage: String = TranslationPrefs.DEFAULT_TARGET,
    val displayMode: ReplyTranslationMode = ReplyTranslationMode.Bilingual,
    val supported: Boolean = true,
    val entries: Map<String, SpatialTranslationEntry> = emptyMap(),
    val activeMessageId: String? = null,
    val errorKey: String? = null,
    val errorDetail: String? = null,
) {
    val activeEntry: SpatialTranslationEntry?
        get() = activeMessageId?.let { entries[it] }

    override fun toString(): String =
        "SpatialTranslationState(hubGeneration=$hubGeneration, targetLanguage=$targetLanguage, " +
            "displayMode=$displayMode, supported=$supported, cachedCount=${entries.size}, " +
            "hasActiveMessage=${activeMessageId != null}, errorKey=$errorKey)"
}

object SpatialTranslationPolicy {
    const val MAX_CACHE_ENTRIES = 64
    const val MAX_SOURCE_CODE_POINTS = 16_000
    const val MAX_REDACT_CODE_POINTS = 160

    const val ERROR_HUB_UNAVAILABLE = "hub_unavailable"
    const val ERROR_UNSUPPORTED = "unsupported"
    const val ERROR_EMPTY_SOURCE = "empty_source"
    const val ERROR_EMPTY_RESULT = "empty_result"
    const val ERROR_REQUEST_FAILED = "request_failed"

    private val CONTROL_CHARS_REGEX = Regex("[\\u0000-\\u001F\\u007F-\\u009F]")
    private val SECRET_REGEX = Regex(
        "(?i)(\\bbearer\\s+\\S+|\\bbasic\\s+[a-z0-9+/=]{12,}|\\b(?:authorization|cookie|set-cookie)[\"']?\\s*[:=]\\s*[^\\r\\n]+|\\b[a-z0-9_]*?(?:token|secret|password|passcode|auth[_-]?code|api[_-]?key)[\"']?\\s*[=:]\\s*[\"']?[^\"'\\s,;&]+|\\b(?:sk-[a-z0-9_-]{8,}|gh[pousr]_[a-z0-9_]{8,}|xox[baprs]-[a-z0-9-]{8,})\\b)",
    )

    fun normalizeTarget(code: String?): String = TranslationPrefs.knownTarget(code)

    fun normalizeSource(raw: String): String {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return ""
        return truncateCodePoints(trimmed, MAX_SOURCE_CODE_POINTS)
    }

    /** 64-bit FNV-1a fingerprint so cache lookups invalidate cleanly if reply text changes. */
    fun sourceFingerprint(text: String): Long {
        var hash = -3750763034362895579L // 0xcbf29ce484222325
        for (i in text.indices) {
            hash = hash xor text[i].code.toLong()
            hash *= 1099511628211L // 0x100000001b3
        }
        return hash
    }

    fun redact(raw: String?): String? {
        val cleaned = raw?.let { CONTROL_CHARS_REGEX.replace(it, " ") }?.trim()?.takeIf { it.isNotEmpty() } ?: return null
        val redacted = cleaned.replace(SECRET_REGEX, "[redacted]")
        return truncateCodePoints(redacted, MAX_REDACT_CODE_POINTS)
    }

    fun mapFailure(error: Throwable, fromStart: Boolean = false): Pair<String, String?> = when (error) {
        is UnsupportedOperationException -> ERROR_UNSUPPORTED to null
        is HubFailure -> when {
            fromStart &&
                (error.status == 404 || error.status == 405 || error.status == 501) &&
                error.code != "no_manager" &&
                error.code != "translation_gone" ->
                ERROR_UNSUPPORTED to null
            else -> {
                val detail = error.code?.takeIf { it.isNotBlank() }
                    ?: error.status?.let { "http_$it" }
                    ?: error.message
                ERROR_REQUEST_FAILED to redact(detail)
            }
        }
        else -> ERROR_REQUEST_FAILED to redact(error.message)
    }

    private fun truncateCodePoints(text: String, maxCodePoints: Int): String {
        val count = text.codePointCount(0, text.length)
        if (count <= maxCodePoints) return text
        return text.substring(0, text.offsetByCodePoints(0, maxCodePoints))
    }
}

object SpatialTranslationReducer {
    fun resetForHub(
        hubGeneration: Long,
        previous: SpatialTranslationState? = null,
    ): SpatialTranslationState = SpatialTranslationState(
        hubGeneration = hubGeneration,
        targetLanguage = SpatialTranslationPolicy.normalizeTarget(previous?.targetLanguage),
        displayMode = previous?.displayMode ?: ReplyTranslationMode.Bilingual,
        supported = true,
    )

    fun applyTargetLanguage(state: SpatialTranslationState, target: String): SpatialTranslationState =
        state.copy(targetLanguage = SpatialTranslationPolicy.normalizeTarget(target))

    fun applyDisplayMode(state: SpatialTranslationState, mode: ReplyTranslationMode): SpatialTranslationState =
        state.copy(displayMode = mode)

    fun applyCacheHit(
        state: SpatialTranslationState,
        hubGeneration: Long,
        messageId: String,
    ): SpatialTranslationState {
        if (state.hubGeneration != hubGeneration) return state
        val entry = state.entries[messageId] ?: return state
        return state.copy(
            entries = putBoundedLru(state.entries, messageId, entry, activeMessageId = messageId),
            activeMessageId = messageId,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyTranslating(
        state: SpatialTranslationState,
        hubGeneration: Long,
        messageId: String,
        targetLanguage: String,
        sourceFingerprint: Long,
        sourceText: String = "",
    ): SpatialTranslationState {
        if (state.hubGeneration != hubGeneration) return state
        val entry = SpatialTranslationEntry(
            messageId = messageId,
            targetLanguage = targetLanguage,
            sourceFingerprint = sourceFingerprint,
            sourceText = sourceText,
            phase = SpatialTranslationPhase.Translating,
        )
        return state.copy(
            supported = true,
            entries = putBoundedLru(state.entries, messageId, entry, activeMessageId = messageId),
            activeMessageId = messageId,
            errorKey = null,
            errorDetail = null,
        )
    }

    /**
     * Applies one batch of streaming reply-translation events and returns the first terminal event
     * (`"done"` or `"error"`), if present.
     */
    fun applyStreamEvents(
        state: SpatialTranslationState,
        hubGeneration: Long,
        messageId: String,
        events: List<ReplyTranslationEvent>,
    ): Pair<SpatialTranslationState, ReplyTranslationEvent?> {
        if (state.hubGeneration != hubGeneration || events.isEmpty()) return state to null
        val cur = state.entries[messageId] ?: return state to null
        var blocks = cur.blocks
        var suffix = cur.suffix
        val blockMap = LinkedHashMap(cur.blockStates)
        var terminal: ReplyTranslationEvent? = null

        for (ev in events) {
            when (ev.type) {
                "start" -> {
                    val nextBlocks = ev.blocks.orEmpty()
                    val nextSuffix = ev.suffix.orEmpty()
                    val validIds = nextBlocks.mapTo(HashSet()) { it.id }
                    blockMap.keys.retainAll(validIds)
                    blocks = nextBlocks
                    suffix = nextSuffix
                }
                "delta" -> {
                    val id = ev.id
                    if (!id.isNullOrEmpty()) {
                        val prev = blockMap[id] ?: ReplyTranslationBlockState()
                        if (!prev.ended) {
                            blockMap[id] = prev.copy(text = prev.text + ev.text.orEmpty())
                        }
                    }
                }
                "end" -> {
                    val id = ev.id
                    if (!id.isNullOrEmpty()) {
                        blockMap[id] = ReplyTranslationBlockState(
                            text = if (ev.kept) "" else ev.text.orEmpty(),
                            ended = true,
                            kept = ev.kept,
                        )
                    }
                }
                "done", "error" -> {
                    terminal = ev
                    break
                }
                else -> Unit // "wait" or unknown future heartbeat event
            }
        }

        val updated = cur.copy(
            phase = SpatialTranslationPhase.Translating,
            blocks = blocks,
            suffix = suffix,
            blockStates = blockMap,
        )
        val nextState = state.copy(
            entries = putBoundedLru(state.entries, messageId, updated, activeMessageId = state.activeMessageId),
        )
        return nextState to terminal
    }

    fun applyCompleted(
        state: SpatialTranslationState,
        hubGeneration: Long,
        messageId: String,
        wholeTranslation: String? = null,
    ): SpatialTranslationState {
        if (state.hubGeneration != hubGeneration) return state
        val cur = state.entries[messageId] ?: return state
        val candidate = cur.copy(
            phase = SpatialTranslationPhase.Ready,
            wholeTranslation = wholeTranslation ?: cur.wholeTranslation,
            errorKey = null,
            errorDetail = null,
        )
        if (candidate.renderedTranslation.isBlank()) {
            val failed = cur.copy(
                phase = SpatialTranslationPhase.Error,
                errorKey = SpatialTranslationPolicy.ERROR_EMPTY_RESULT,
                errorDetail = null,
            )
            return state.copy(
                entries = putBoundedLru(state.entries, messageId, failed, activeMessageId = state.activeMessageId),
                errorKey = SpatialTranslationPolicy.ERROR_EMPTY_RESULT,
                errorDetail = null,
            )
        }
        return state.copy(
            entries = putBoundedLru(state.entries, messageId, candidate, activeMessageId = state.activeMessageId),
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyEntryError(
        state: SpatialTranslationState,
        hubGeneration: Long,
        messageId: String,
        errorKey: String,
        errorDetail: String?,
    ): SpatialTranslationState {
        if (state.hubGeneration != hubGeneration) return state
        val redacted = SpatialTranslationPolicy.redact(errorDetail)
        val cur = state.entries[messageId]
        val nextEntries = if (cur != null) {
            val failed = cur.copy(
                phase = SpatialTranslationPhase.Error,
                errorKey = errorKey,
                errorDetail = redacted,
            )
            putBoundedLru(state.entries, messageId, failed, activeMessageId = state.activeMessageId)
        } else {
            state.entries
        }
        return state.copy(
            entries = nextEntries,
            errorKey = errorKey,
            errorDetail = redacted,
        )
    }

    fun applyUnsupported(
        state: SpatialTranslationState,
        hubGeneration: Long,
        messageId: String? = null,
    ): SpatialTranslationState {
        if (state.hubGeneration != hubGeneration) return state
        val nextEntries = if (messageId != null) {
            LinkedHashMap(state.entries).apply { remove(messageId) }
        } else {
            state.entries
        }
        return state.copy(
            supported = false,
            entries = nextEntries,
            activeMessageId = if (state.activeMessageId == messageId) null else state.activeMessageId,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyRemoveEntry(
        state: SpatialTranslationState,
        hubGeneration: Long,
        messageId: String,
    ): SpatialTranslationState {
        if (state.hubGeneration != hubGeneration) return state
        val removed = state.entries[messageId]
        if (removed == null && state.activeMessageId != messageId) return state
        val nextEntries = LinkedHashMap(state.entries).apply { remove(messageId) }
        val clearTopError = removed != null &&
            removed.phase == SpatialTranslationPhase.Error &&
            removed.errorKey == state.errorKey
        return state.copy(
            entries = nextEntries,
            activeMessageId = if (state.activeMessageId == messageId) null else state.activeMessageId,
            errorKey = if (clearTopError) null else state.errorKey,
            errorDetail = if (clearTopError) null else state.errorDetail,
        )
    }

    fun applyGlobalError(
        state: SpatialTranslationState,
        hubGeneration: Long,
        errorKey: String,
        errorDetail: String?,
    ): SpatialTranslationState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            errorKey = errorKey,
            errorDetail = SpatialTranslationPolicy.redact(errorDetail),
        )
    }

    private fun putBoundedLru(
        existing: Map<String, SpatialTranslationEntry>,
        key: String,
        value: SpatialTranslationEntry,
        activeMessageId: String?,
    ): Map<String, SpatialTranslationEntry> {
        val next = LinkedHashMap<String, SpatialTranslationEntry>(existing.size + 1)
        for ((k, v) in existing) {
            if (k != key) next[k] = v
        }
        next[key] = value
        while (next.size > SpatialTranslationPolicy.MAX_CACHE_ENTRIES) {
            val evictKey = next.entries.firstOrNull { (k, v) ->
                k != key && k != activeMessageId && v.phase != SpatialTranslationPhase.Translating
            }?.key
                ?: next.entries.firstOrNull { (k, _) -> k != key && k != activeMessageId }?.key
                ?: next.keys.firstOrNull { it != key }
                ?: break
            next.remove(evictKey)
        }
        return next
    }
}
