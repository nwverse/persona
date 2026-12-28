package persona.spacepro.state

import java.net.URI
import persona.core.contracts.Artifact
import persona.core.contracts.ArtifactStatus
import persona.core.contracts.ArtifactsApiException
import persona.core.contracts.api.AgentShareFailure
import persona.core.contracts.api.SharingSite
import persona.core.hub.HubFailure

/**
 * Immutable snapshot for Space Pro's native Artifacts browser & Sharing Site settings.
 */
data class SpatialArtifactsState(
    val hubGeneration: Long = 0L,
    val loaded: Boolean = false,
    val loading: Boolean = false,
    val supported: Boolean = true,
    val globallyPaused: Boolean = false,
    val artifacts: List<Artifact> = emptyList(),
    val sharingSite: SharingSite? = null,
    val sharingSupported: Boolean = true,
    val busyKeys: Set<String> = emptySet(),
    val errorKey: String? = null,
    val errorDetail: String? = null,
) {
    override fun toString(): String =
        "SpatialArtifactsState(hubGeneration=$hubGeneration, loaded=$loaded, loading=$loading, " +
            "supported=$supported, globallyPaused=$globallyPaused, count=${artifacts.size}, " +
            "hasSharingSite=${sharingSite != null}, busyCount=${busyKeys.size}, errorKey=$errorKey)"
}

object SpatialArtifactsPolicy {
    const val BUSY_SHARING_SITE = "sharing_site"

    const val ERROR_HUB_UNAVAILABLE = "hub_unavailable"
    const val ERROR_UNSUPPORTED = "unsupported"
    const val ERROR_CONFLICT = "conflict"
    const val ERROR_NOT_REVOKED = "not_revoked"
    const val ERROR_INVALID_ORIGIN = "invalid_origin"
    const val ERROR_SHARING_READ_ONLY = "sharing_read_only"
    const val ERROR_REQUEST_FAILED = "request_failed"

    private val SECRET_REGEX = Regex(
        "(?i)(bearer\\s+\\S+|basic\\s+\\S+|(?:authorization|cookie|set-cookie)[\"']?\\s*[:=]\\s*[^\\r\\n]+|(?:token|secret|password|code|api[_-]?key)[\"']?\\s*[=:]\\s*[\"']?[^\"'\\s,;&]+)",
    )

    fun busyArtifact(id: String): String = "artifact:$id"

    /**
     * Validates a custom sharing site origin (`""` clears to hub default). Non-empty values must be
     * `https://` or localhost `http://` with no path, query, fragment, or userinfo.
     */
    fun isValidSharingOrigin(raw: String): Boolean {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return true
        val uri = runCatching { URI(trimmed) }.getOrNull() ?: return false
        val scheme = uri.scheme?.lowercase() ?: return false
        val host = uri.host?.lowercase() ?: return false
        if (uri.userInfo != null || uri.rawQuery != null || uri.rawFragment != null) return false
        if (!uri.rawPath.isNullOrEmpty() && uri.rawPath != "/") return false
        if (uri.port != -1 && uri.port !in 1..65535) return false
        val isLocal = host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "[::1]"
        return scheme == "https" || (scheme == "http" && isLocal)
    }

    fun canRevoke(artifact: Artifact): Boolean = artifact.status == ArtifactStatus.Active && !artifact.expired
    fun canRepublish(artifact: Artifact): Boolean = artifact.status == ArtifactStatus.Revoked || artifact.expired
    // Hub permanent deletion accepts only revoked artifacts (docs/server/web-publishing.md:348).
    fun canDelete(artifact: Artifact): Boolean = artifact.status == ArtifactStatus.Revoked

    fun sortedArtifacts(items: List<Artifact>): List<Artifact> =
        items
            .distinctBy { it.artifactId }
            .sortedWith(
                compareBy<Artifact> {
                    when {
                        it.status == ArtifactStatus.Active && !it.expired -> 0
                        it.status == ArtifactStatus.Revoked -> 1
                        else -> 2
                    }
                }.thenByDescending { it.updatedAt ?: it.createdAt.orEmpty() }
                    .thenBy { it.artifactId },
            )

    fun redact(raw: String?): String? =
        raw?.trim()?.takeIf { it.isNotEmpty() }?.replace(SECRET_REGEX, "[redacted]")?.take(160)

    fun mapFailure(error: Throwable, fromList: Boolean = false): Pair<String, String?> = when (error) {
        is ArtifactsApiException -> when {
            fromList && (error.httpStatus == 404 || error.httpStatus == 405) -> ERROR_UNSUPPORTED to null
            error.httpStatus == 409 -> ERROR_CONFLICT to redact(error.message)
            else -> ERROR_REQUEST_FAILED to redact(error.code?.ifBlank { null } ?: error.message)
        }
        is AgentShareFailure -> when {
            error.status == 409 -> ERROR_CONFLICT to redact(error.code)
            error.status == 403 -> ERROR_SHARING_READ_ONLY to redact(error.code)
            else -> ERROR_REQUEST_FAILED to redact(error.code.ifBlank { error.status?.let { "http_$it" } ?: error.message })
        }
        is HubFailure -> when {
            fromList && (error.status == 404 || error.status == 405) -> ERROR_UNSUPPORTED to null
            error.status == 409 -> ERROR_CONFLICT to redact(error.code ?: error.message)
            else -> ERROR_REQUEST_FAILED to redact(error.code ?: error.status?.let { "http_$it" } ?: error.message)
        }
        else -> ERROR_REQUEST_FAILED to redact(error.message)
    }
}

object SpatialArtifactsReducer {
    fun resetForHub(hubGeneration: Long): SpatialArtifactsState =
        SpatialArtifactsState(hubGeneration = hubGeneration)

    fun applyLoaded(
        state: SpatialArtifactsState,
        hubGeneration: Long,
        artifacts: List<Artifact>,
        globallyPaused: Boolean,
        sharingSite: SharingSite?,
        sharingSupported: Boolean,
    ): SpatialArtifactsState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            loaded = true,
            loading = false,
            supported = true,
            globallyPaused = globallyPaused,
            artifacts = SpatialArtifactsPolicy.sortedArtifacts(artifacts),
            sharingSite = sharingSite,
            sharingSupported = sharingSupported,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyUpdated(
        state: SpatialArtifactsState,
        hubGeneration: Long,
        artifact: Artifact,
    ): SpatialArtifactsState {
        if (state.hubGeneration != hubGeneration) return state
        val next = state.artifacts.filterNot { it.artifactId == artifact.artifactId } + artifact
        return state.copy(
            busyKeys = state.busyKeys - SpatialArtifactsPolicy.busyArtifact(artifact.artifactId),
            artifacts = SpatialArtifactsPolicy.sortedArtifacts(next),
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyDeleted(
        state: SpatialArtifactsState,
        hubGeneration: Long,
        artifactId: String,
    ): SpatialArtifactsState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            busyKeys = state.busyKeys - SpatialArtifactsPolicy.busyArtifact(artifactId),
            artifacts = state.artifacts.filterNot { it.artifactId == artifactId },
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyError(
        state: SpatialArtifactsState,
        hubGeneration: Long,
        errorKey: String,
        errorDetail: String?,
        clearingBusyKey: String? = null,
        clearLoading: Boolean = false,
    ): SpatialArtifactsState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            loading = if (clearLoading) false else state.loading,
            busyKeys = if (clearingBusyKey != null) state.busyKeys - clearingBusyKey else state.busyKeys,
            errorKey = errorKey,
            errorDetail = errorDetail,
        )
    }
}
