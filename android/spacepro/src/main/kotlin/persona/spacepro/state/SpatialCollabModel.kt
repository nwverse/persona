package persona.spacepro.state

import persona.core.contracts.api.CollabDetail
import persona.core.contracts.api.CollabSettings
import persona.core.contracts.generated.ExtensionMessagingConversation
import persona.core.contracts.generated.GroupID
import persona.core.contracts.generated.GroupRun
import persona.core.contracts.generated.GroupRunStatus
import persona.core.hub.HubFailure

/**
 * Immutable snapshot for Space Pro's Multi-Agent Collab & Roundtable Monitor.
 */
data class SpatialCollabState(
    val hubGeneration: Long = 0L,
    val loaded: Boolean = false,
    val loading: Boolean = false,
    val supported: Boolean = true,
    val settings: CollabSettings? = null,
    val conversations: List<ExtensionMessagingConversation> = emptyList(),
    val selectedGroupId: GroupID? = null,
    val activeDetail: CollabDetail? = null,
    val busyKeys: Set<String> = emptySet(),
    val errorKey: String? = null,
    val errorDetail: String? = null,
) {
    val isEnabled: Boolean get() = settings?.enabled != false
    val activeRun: GroupRun? get() = activeDetail?.activeRun

    override fun toString(): String =
        "SpatialCollabState(hubGeneration=$hubGeneration, loaded=$loaded, loading=$loading, " +
            "supported=$supported, enabled=$isEnabled, groupCount=${conversations.size}, " +
            "selectedGroupId=${selectedGroupId?.raw}, hasActiveRun=${activeRun != null}, " +
            "busyCount=${busyKeys.size}, errorKey=$errorKey)"
}

object SpatialCollabPolicy {
    const val BUSY_SETTINGS = "collab_settings"
    const val MAX_TOPIC_CODE_POINTS = 240

    const val ERROR_HUB_UNAVAILABLE = "hub_unavailable"
    const val ERROR_UNSUPPORTED = "unsupported"
    const val ERROR_READ_ONLY = "read_only"
    const val ERROR_INVALID_TOPIC = "invalid_topic"
    const val ERROR_REQUEST_FAILED = "request_failed"

    private val CONTROL_CHARS_REGEX = Regex("[\\u0000-\\u001F\\u007F-\\u009F]")
    private val SECRET_REGEX = Regex(
        "(?i)(bearer\\s+\\S+|basic\\s+\\S+|(?:authorization|cookie|set-cookie)[\"']?\\s*[:=]\\s*[^\\r\\n]+|(?:token|secret|password|code|api[_-]?key)[\"']?\\s*[=:]\\s*[\"']?[^\"'\\s,;&]+)",
    )

    fun busyGroup(group: GroupID): String = "group:${group.raw}"

    fun normalizeTopic(raw: String): String {
        if (CONTROL_CHARS_REGEX.containsMatchIn(raw)) return ""
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return ""
        val count = trimmed.codePointCount(0, trimmed.length)
        if (count <= MAX_TOPIC_CODE_POINTS) return trimmed
        return trimmed.substring(0, trimmed.offsetByCodePoints(0, MAX_TOPIC_CODE_POINTS))
    }

    fun isRunActive(run: GroupRun?): Boolean = when (run?.status) {
        GroupRunStatus.Queued,
        GroupRunStatus.Running,
        GroupRunStatus.Paused,
        GroupRunStatus.WaitingDecision,
        -> true
        else -> false
    }

    fun canStartRoundtable(detail: CollabDetail?): Boolean = detail != null && !isRunActive(detail.activeRun)
    fun canStopRun(detail: CollabDetail?): Boolean = detail != null && isRunActive(detail.activeRun)

    fun redact(raw: String?): String? =
        raw?.trim()?.takeIf { it.isNotEmpty() }?.replace(SECRET_REGEX, "[redacted]")?.take(160)

    fun mapFailure(error: Throwable, fromSettings: Boolean = false): Pair<String, String?> = when (error) {
        is HubFailure -> when {
            error.code == "messaging_write_needs_device" -> ERROR_READ_ONLY to null
            fromSettings &&
                (error.status == 404 || error.status == 405 || error.status == 501) &&
                error.code != "no_manager" &&
                error.code != "collab_off" ->
                ERROR_UNSUPPORTED to null
            else -> ERROR_REQUEST_FAILED to redact(error.code ?: error.status?.let { "http_$it" } ?: error.message)
        }
        else -> ERROR_REQUEST_FAILED to redact(error.message)
    }
}

object SpatialCollabReducer {
    fun resetForHub(hubGeneration: Long): SpatialCollabState =
        SpatialCollabState(hubGeneration = hubGeneration)

    fun applyLoaded(
        state: SpatialCollabState,
        hubGeneration: Long,
        settings: CollabSettings,
        conversations: List<ExtensionMessagingConversation>,
        refreshedDetail: CollabDetail? = null,
        replaceDetail: Boolean = false,
    ): SpatialCollabState {
        if (state.hubGeneration != hubGeneration) return state
        val unique = conversations.distinctBy { it.id }
        val keepGroup = state.selectedGroupId?.takeIf { g -> unique.any { it.id == g.raw } }
        val nextSelected = when {
            !settings.enabled -> null
            replaceDetail && refreshedDetail == null -> null
            replaceDetail && refreshedDetail != null -> refreshedDetail.group.id.takeIf { g -> unique.any { it.id == g.raw } }
            else -> keepGroup
        }
        val nextDetail = when {
            !settings.enabled || nextSelected == null -> null
            replaceDetail -> refreshedDetail
            else -> state.activeDetail?.takeIf { it.group.id == nextSelected }
        }
        return state.copy(
            loaded = true,
            loading = false,
            supported = true,
            settings = settings,
            conversations = if (settings.enabled) unique else emptyList(),
            selectedGroupId = nextSelected,
            activeDetail = nextDetail,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyDetail(
        state: SpatialCollabState,
        hubGeneration: Long,
        detail: CollabDetail,
    ): SpatialCollabState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            selectedGroupId = detail.group.id,
            activeDetail = detail,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyRunUpdated(
        state: SpatialCollabState,
        hubGeneration: Long,
        group: GroupID,
        run: GroupRun,
    ): SpatialCollabState {
        if (state.hubGeneration != hubGeneration) return state
        val nextBusy = state.busyKeys - SpatialCollabPolicy.busyGroup(group)
        val detail = state.activeDetail?.takeIf { it.group.id == group }?.let { cur ->
            val updatedRuns = cur.runs.filterNot { it.id == run.id } + run
            cur.copy(
                activeRun = if (SpatialCollabPolicy.isRunActive(run)) run else null,
                runs = updatedRuns,
            )
        }
        return state.copy(
            busyKeys = nextBusy,
            activeDetail = detail ?: state.activeDetail,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyError(
        state: SpatialCollabState,
        hubGeneration: Long,
        errorKey: String,
        errorDetail: String?,
        clearingBusyKey: String? = null,
        clearLoading: Boolean = false,
    ): SpatialCollabState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            loading = if (clearLoading) false else state.loading,
            busyKeys = if (clearingBusyKey != null) state.busyKeys - clearingBusyKey else state.busyKeys,
            errorKey = errorKey,
            errorDetail = errorDetail,
        )
    }
}
