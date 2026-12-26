package persona.spacepro.state

import persona.core.contracts.PushIntercept
import persona.core.contracts.api.AttentionMode
import persona.core.contracts.api.AttentionStatusResponse
import persona.core.contracts.api.TodosV2AttentionPrefsPolicy
import persona.core.contracts.api.UrgentCallRingStatus
import persona.core.contracts.api.WorkspaceAttentionPrefsResponse
import persona.core.hub.HubFailure

/**
 * Immutable snapshot for Space Pro's Push Grading, Held Pushes, Attention Mode, Urgent Call Ring,
 * and Task Workspace Digest Window controls.
 */
data class SpatialPushGradingState(
    val hubGeneration: Long = 0L,
    val managerScope: String? = null,
    val loaded: Boolean = false,
    val loading: Boolean = false,
    val busyKeys: Set<String> = emptySet(),
    val pushGradingSupported: Boolean = true,
    val pushGradingEnabled: Boolean? = null,
    val heldPushesSupported: Boolean = true,
    val heldPushes: List<PushIntercept> = emptyList(),
    val totalHeldPushes: Int = 0,
    val attentionSupported: Boolean = true,
    val attentionStatus: AttentionStatusResponse? = null,
    val urgentCallSupported: Boolean = true,
    val urgentCallStatus: UrgentCallRingStatus? = null,
    val workspacePrefsSupported: Boolean = true,
    val digestWindowMinutes: Int? = null,
    val errorKey: String? = null,
    val errorDetail: String? = null,
) {
    val activeAttentionMode: String
        get() = attentionStatus?.attention?.mode ?: AttentionMode.NORMAL

    val canWriteAttention: Boolean
        get() = attentionStatus?.canWrite == true

    override fun toString(): String =
        "SpatialPushGradingState(hubGeneration=$hubGeneration, managerScope=$managerScope, " +
            "loaded=$loaded, loading=$loading, busyCount=${busyKeys.size}, " +
            "pushGradingEnabled=$pushGradingEnabled, heldCount=${heldPushes.size}, totalHeldPushes=$totalHeldPushes, " +
            "attentionMode=$activeAttentionMode, ringComputers=${urgentCallStatus?.ringComputers}, " +
            "digestWindowMinutes=$digestWindowMinutes, errorKey=$errorKey)"
}

/**
 * Pure validation, redaction, and error-mapping rules for Push Grading & Attention Mode.
 */
object SpatialPushGradingPolicy {
    const val BUSY_PUSH_GRADING = "push_grading"
    const val BUSY_ATTENTION = "attention"
    const val BUSY_URGENT_CALL = "urgent_call"
    const val BUSY_DIGEST_WINDOW = "digest_window"

    const val ERROR_HUB_UNAVAILABLE = "hub_unavailable"
    const val ERROR_INVALID_MODE = "invalid_mode"
    const val ERROR_INVALID_MINUTES = "invalid_minutes"
    const val ERROR_INVALID_DIGEST = "invalid_digest"
    const val ERROR_DIGEST_UNAVAILABLE = "digest_unavailable"
    const val ERROR_ATTENTION_UNAVAILABLE = "attention_unavailable"
    const val ERROR_ATTENTION_READ_ONLY = "attention_read_only"
    const val ERROR_URGENT_UNAVAILABLE = "urgent_unavailable"
    const val ERROR_REQUEST_FAILED = "request_failed"

    const val DEFAULT_TIMED_ATTENTION_MINUTES = 60

    val VALID_MODES: Set<String> = AttentionMode.ORDERED.toSet()
    val VALID_DIGEST_OPTIONS: List<Int> = TodosV2AttentionPrefsPolicy.DIGEST_WINDOW_OPTIONS

    private val SECRET_REGEX = Regex(
        "(?i)(bearer\\s+\\S+|basic\\s+\\S+|(?:authorization|cookie|set-cookie)[\"']?\\s*[:=]\\s*[^\\r\\n]+|(?:token|secret|password|code|api[_-]?key|apikey)[\"']?\\s*[=:]\\s*[\"']?[^\"'\\s,;&]+|(?:token|secret|password|code)\\s+[A-Za-z0-9._~+/=-]{4,})",
    )

    fun isValidMode(mode: String): Boolean = mode in VALID_MODES

    /**
     * Validates duration minutes for attention mode: `normal` accepts `null` (no timer), while
     * timed modes (`fragment`, `immersive`, `quiet`) require a positive value in `1..maxMinutes`.
     */
    fun isValidAttentionMinutes(minutes: Int?, maxMinutes: Int, mode: String = AttentionMode.IMMERSIVE): Boolean =
        if (mode == AttentionMode.NORMAL) {
            minutes == null
        } else {
            minutes != null && maxMinutes > 0 && minutes in 1..maxMinutes
        }

    /** Returns the effective duration to send to the Hub (`null` for `normal`, positive default for timed modes). */
    fun resolveAttentionMinutes(mode: String, requestedMinutes: Int?, maxMinutes: Int): Int? =
        if (mode == AttentionMode.NORMAL) {
            null
        } else {
            requestedMinutes ?: DEFAULT_TIMED_ATTENTION_MINUTES.coerceAtMost(maxMinutes.coerceAtLeast(1))
        }

    fun isValidDigestWindow(minutes: Int): Boolean = minutes in VALID_DIGEST_OPTIONS

    fun redactMessage(raw: String?): String? {
        val trimmed = raw?.trim()?.takeIf { it.isNotEmpty() } ?: return null
        return trimmed.replace(SECRET_REGEX, "[redacted]").take(160)
    }

    /** Caps and orders held pushes newest-first by parsed RFC 3339 instant (fallback to string). */
    fun normalizeHeldPushes(items: List<PushIntercept>, maxItems: Int = 50): List<PushIntercept> =
        items
            .sortedWith(
                compareByDescending<PushIntercept> { parseInstantEpochMillis(it.at) ?: Long.MIN_VALUE }
                    .thenByDescending { it.at },
            )
            .take(maxItems.coerceAtLeast(1))

    private fun parseInstantEpochMillis(raw: String): Long? =
        runCatching { java.time.OffsetDateTime.parse(raw.trim()).toInstant().toEpochMilli() }.getOrNull()

    fun mapFailure(error: Throwable): Pair<String, String?> = when (error) {
        is UnsupportedOperationException -> ERROR_REQUEST_FAILED to "unsupported"
        is HubFailure -> ERROR_REQUEST_FAILED to redactMessage(
            error.code ?: error.status?.let { "http_$it" } ?: error.message,
        )
        else -> ERROR_REQUEST_FAILED to redactMessage(error.message)
    }
}

/**
 * Pure deterministic reducer for [SpatialPushGradingState].
 */
object SpatialPushGradingReducer {
    fun resetForScope(hubGeneration: Long, managerScope: String?): SpatialPushGradingState =
        SpatialPushGradingState(
            hubGeneration = hubGeneration,
            managerScope = managerScope?.takeIf { it.isNotBlank() },
        )

    fun applySnapshot(
        state: SpatialPushGradingState,
        hubGeneration: Long,
        managerScope: String?,
        pushGradingEnabled: Boolean?,
        heldPushes: List<PushIntercept>?,
        attentionStatus: AttentionStatusResponse?,
        urgentCallStatus: UrgentCallRingStatus?,
        workspacePrefs: WorkspaceAttentionPrefsResponse?,
    ): SpatialPushGradingState {
        if (!matchesScope(state, hubGeneration, managerScope)) return state
        return state.copy(
            loaded = true,
            loading = false,
            pushGradingSupported = pushGradingEnabled != null,
            pushGradingEnabled = pushGradingEnabled,
            heldPushesSupported = heldPushes != null,
            heldPushes = heldPushes?.let { SpatialPushGradingPolicy.normalizeHeldPushes(it) } ?: emptyList(),
            totalHeldPushes = heldPushes?.size ?: 0,
            attentionSupported = attentionStatus != null,
            attentionStatus = attentionStatus,
            urgentCallSupported = urgentCallStatus != null,
            urgentCallStatus = urgentCallStatus,
            workspacePrefsSupported = workspacePrefs != null,
            digestWindowMinutes = workspacePrefs?.digestWindowMinutes,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyPushGrading(
        state: SpatialPushGradingState,
        hubGeneration: Long,
        managerScope: String?,
        enabled: Boolean,
    ): SpatialPushGradingState {
        if (!matchesScope(state, hubGeneration, managerScope)) return state
        return state.copy(
            busyKeys = state.busyKeys - SpatialPushGradingPolicy.BUSY_PUSH_GRADING,
            pushGradingSupported = true,
            pushGradingEnabled = enabled,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyAttention(
        state: SpatialPushGradingState,
        hubGeneration: Long,
        managerScope: String?,
        status: AttentionStatusResponse,
    ): SpatialPushGradingState {
        if (!matchesScope(state, hubGeneration, managerScope)) return state
        return state.copy(
            busyKeys = state.busyKeys - SpatialPushGradingPolicy.BUSY_ATTENTION,
            attentionSupported = true,
            attentionStatus = status,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyUrgentCall(
        state: SpatialPushGradingState,
        hubGeneration: Long,
        managerScope: String?,
        status: UrgentCallRingStatus,
    ): SpatialPushGradingState {
        if (!matchesScope(state, hubGeneration, managerScope)) return state
        return state.copy(
            busyKeys = state.busyKeys - SpatialPushGradingPolicy.BUSY_URGENT_CALL,
            urgentCallSupported = true,
            urgentCallStatus = status,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyDigestWindow(
        state: SpatialPushGradingState,
        hubGeneration: Long,
        managerScope: String?,
        minutes: Int,
    ): SpatialPushGradingState {
        if (!matchesScope(state, hubGeneration, managerScope)) return state
        return state.copy(
            busyKeys = state.busyKeys - SpatialPushGradingPolicy.BUSY_DIGEST_WINDOW,
            workspacePrefsSupported = true,
            digestWindowMinutes = minutes,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyError(
        state: SpatialPushGradingState,
        hubGeneration: Long,
        managerScope: String?,
        errorKey: String,
        errorDetail: String?,
        clearingBusyKey: String? = null,
        clearLoading: Boolean = false,
    ): SpatialPushGradingState {
        if (!matchesScope(state, hubGeneration, managerScope)) return state
        return state.copy(
            loading = if (clearLoading) false else state.loading,
            busyKeys = if (clearingBusyKey != null) state.busyKeys - clearingBusyKey else state.busyKeys,
            errorKey = errorKey,
            errorDetail = errorDetail,
        )
    }

    private fun matchesScope(
        state: SpatialPushGradingState,
        hubGeneration: Long,
        managerScope: String?,
    ): Boolean =
        state.hubGeneration == hubGeneration &&
            state.managerScope == managerScope?.takeIf { it.isNotBlank() }
}
