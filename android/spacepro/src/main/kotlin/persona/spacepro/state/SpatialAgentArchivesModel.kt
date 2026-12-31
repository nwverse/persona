package persona.spacepro.state

import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.hub.HubFailure
import java.util.Locale

/**
 * Immutable snapshot for Space Pro's recoverable Agent Session Archives panel.
 * Archives never delete transcripts on the computer and never archive Assistant conversations.
 */
data class SpatialAgentArchivesState(
    val hubGeneration: Long = 0L,
    val loaded: Boolean = false,
    val loading: Boolean = false,
    val supported: Boolean = true,
    val machineFilter: String? = null,
    val sessions: List<Session> = emptyList(),
    val busySessionKeys: Set<SessionKey> = emptySet(),
    val errorKey: String? = null,
    val errorDetail: String? = null,
) {
    val visibleSessions: List<Session>
        get() = SpatialAgentArchivesPolicy.filterAndSort(sessions, machineFilter)

    override fun toString(): String =
        "SpatialAgentArchivesState(hubGeneration=$hubGeneration, loaded=$loaded, loading=$loading, " +
            "supported=$supported, machineFilter=$machineFilter, count=${sessions.size}, " +
            "busyCount=${busySessionKeys.size}, errorKey=$errorKey)"
}

object SpatialAgentArchivesPolicy {
    const val ERROR_HUB_UNAVAILABLE = "hub_unavailable"
    const val ERROR_UNSUPPORTED = "unsupported"
    const val ERROR_REQUEST_FAILED = "request_failed"

    private val SECRET_REGEX = Regex(
        "(?i)(bearer\\s+\\S+|basic\\s+\\S+|(?:authorization|cookie|set-cookie)[\"']?\\s*[:=]\\s*[^\\r\\n]+|(?:token|secret|password|code|api[_-]?key)[\"']?\\s*[=:]\\s*[\"']?[^\"'\\s,;&]+)",
    )

    fun filterAndSort(items: List<Session>, machineFilter: String?): List<Session> {
        val cleanFilter = machineFilter?.trim()?.takeIf { it.isNotEmpty() }
        return items
            .distinctBy { it.key }
            .filter { cleanFilter == null || it.machineId == cleanFilter }
            .sortedWith(
                compareByDescending<Session> { it.updatedAt ?: it.stateSince.orEmpty() }
                    .thenBy { it.title.lowercase(Locale.ROOT) }
                    .thenBy { it.sessionId },
            )
    }

    fun redact(raw: String?): String? =
        raw?.trim()?.takeIf { it.isNotEmpty() }?.replace(SECRET_REGEX, "[redacted]")?.take(160)

    fun mapFailure(error: Throwable, fromList: Boolean = false): Pair<String, String?> = when (error) {
        is HubFailure -> when {
            fromList && (error.status == 404 || error.status == 405) -> ERROR_UNSUPPORTED to null
            else -> ERROR_REQUEST_FAILED to redact(error.code ?: error.status?.let { "http_$it" } ?: error.message)
        }
        else -> ERROR_REQUEST_FAILED to redact(error.message)
    }
}

object SpatialAgentArchivesReducer {
    fun resetForHub(hubGeneration: Long): SpatialAgentArchivesState =
        SpatialAgentArchivesState(hubGeneration = hubGeneration)

    fun applyLoaded(
        state: SpatialAgentArchivesState,
        hubGeneration: Long,
        sessions: List<Session>,
        supported: Boolean,
    ): SpatialAgentArchivesState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            loaded = true,
            loading = false,
            supported = supported,
            sessions = sessions.distinctBy { it.key },
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyRestored(
        state: SpatialAgentArchivesState,
        hubGeneration: Long,
        key: SessionKey,
    ): SpatialAgentArchivesState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            busySessionKeys = state.busySessionKeys - key,
            sessions = state.sessions.filterNot { it.key == key },
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyError(
        state: SpatialAgentArchivesState,
        hubGeneration: Long,
        errorKey: String,
        errorDetail: String?,
        clearingKey: SessionKey? = null,
        clearLoading: Boolean = false,
    ): SpatialAgentArchivesState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            loading = if (clearLoading) false else state.loading,
            busySessionKeys = if (clearingKey != null) state.busySessionKeys - clearingKey else state.busySessionKeys,
            errorKey = errorKey,
            errorDetail = errorDetail,
        )
    }
}
