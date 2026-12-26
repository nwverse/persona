package persona.spacepro.state

import persona.core.contracts.api.HubManager
import persona.core.contracts.api.MANAGER_NAME_MAX
import persona.core.contracts.api.ManagerCode
import persona.core.contracts.api.ManagerRestartResult
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.ManagersUnsupported
import persona.core.contracts.api.validManagerName
import persona.core.hub.HubFailure
import java.util.Locale

/**
 * Redacted wrapper for a one-time manager install code so logs, stack traces, and debug snapshots
 * never disclose the raw code. [issuedSeq] is a monotonic non-secret counter so rotating a code
 * for the same manager (even within the same RFC 3339 second) re-masks the UI.
 */
data class RedactedInstallCode(
    val issuedSeq: Long,
    val managerId: String,
    val managerName: String,
    val code: String,
    val expiresAt: String,
) {
    override fun toString(): String =
        "RedactedInstallCode(issuedSeq=$issuedSeq, managerId=$managerId, managerName=$managerName, " +
            "expiresAt=$expiresAt, hasCode=${code.isNotBlank()})"
}

/**
 * Immutable snapshot for Space Pro's Hub Managers panel (`/api/v1/managers`).
 * Scoped strictly to [hubGeneration]; callers must reset via [SpatialHubManagersReducer.resetForHub]
 * whenever the active Hub pairing changes.
 */
data class SpatialHubManagersState(
    val hubGeneration: Long = 0L,
    val loaded: Boolean = false,
    val loading: Boolean = false,
    val creating: Boolean = false,
    val supported: Boolean = true,
    val managers: List<HubManager> = emptyList(),
    val defaultId: String = "",
    val busyManagerIds: Set<String> = emptySet(),
    val nextInstallCodeSeq: Long = 1L,
    val lastCreatedSeq: Long = 0L,
    val activeInstallCode: RedactedInstallCode? = null,
    val lastRestartResult: ManagerRestartResult? = null,
    val errorKey: String? = null,
    val errorDetail: String? = null,
) {
    val effectiveDefaultId: String
        get() = defaultId.ifBlank {
            managers.firstOrNull { it.isDefault }?.id ?: ManagerRoster.ASSISTANT_MANAGER
        }

    val sortedManagers: List<HubManager>
        get() = SpatialHubManagersPolicy.sortedRows(managers, effectiveDefaultId)

    override fun toString(): String =
        "SpatialHubManagersState(hubGeneration=$hubGeneration, loaded=$loaded, loading=$loading, " +
            "creating=$creating, supported=$supported, count=${managers.size}, defaultId=$defaultId, " +
            "busyCount=${busyManagerIds.size}, hasInstallCode=${activeInstallCode != null}, " +
            "errorKey=$errorKey)"
}

/**
 * Pure validation, authorization predicate, ordering, and error-mapping rules for Hub Managers.
 */
object SpatialHubManagersPolicy {
    const val ERROR_UNSUPPORTED = "unsupported"
    const val ERROR_RESTART_UNAVAILABLE = "restart_unavailable"
    const val ERROR_RESTART_UNSUPPORTED_CODE = "restart_unsupported"
    const val ERROR_BUILTIN_IN_USE = "builtin_in_use"
    const val ERROR_INVALID_NAME = "invalid_name"
    const val ERROR_REQUEST_FAILED = "request_failed"
    const val ERROR_HUB_UNAVAILABLE = "hub_unavailable"

    private val CONTROL_CHARS_REGEX = Regex("[\\u0000-\\u001F\\u007F-\\u009F]")
    private val BEARER_OR_TOKEN_REGEX = Regex(
        "(?i)(bearer\\s+\\S+|basic\\s+\\S+|(?:authorization|cookie|set-cookie)[\"']?\\s*[:=]\\s*[^\\r\\n]+|(?:token|code|secret|password|api[_-]?key|apikey)[\"']?\\s*[=:]\\s*[\"']?[^\"'\\s,;&]+|(?:token|code|secret|password)\\s+[A-Za-z0-9._~+/=-]{4,})",
    )

    /** Strips control characters and unpaired UTF-16 surrogates, then trims surrounding whitespace. */
    fun normalizeName(raw: String): String {
        val cleaned = buildString(raw.length) {
            var i = 0
            while (i < raw.length) {
                val ch = raw[i]
                if (ch.isHighSurrogate()) {
                    if (i + 1 < raw.length && raw[i + 1].isLowSurrogate()) {
                        append(ch)
                        append(raw[i + 1])
                        i += 2
                        continue
                    }
                    i += 1
                    continue
                }
                if (ch.isLowSurrogate()) {
                    i += 1
                    continue
                }
                append(ch)
                i += 1
            }
        }
        return cleaned.replace(CONTROL_CHARS_REGEX, "").trim()
    }

    /** Returns normalized name when valid under the Hub contract (1..[MANAGER_NAME_MAX] code points), else null. */
    fun validateName(raw: String): String? {
        val normalized = normalizeName(raw)
        return normalized.takeIf { validManagerName(it) }
    }

    fun isDefaultManager(manager: HubManager, defaultId: String): Boolean =
        manager.isDefault || manager.id == defaultId

    /** Only non-built-in, non-default managers may be deleted. */
    fun canDelete(manager: HubManager, defaultId: String): Boolean =
        !manager.builtin && !isDefaultManager(manager, defaultId)

    /** Only installed, non-default managers may become default. */
    fun canMakeDefault(manager: HubManager, defaultId: String): Boolean =
        !manager.isInstalling && !isDefaultManager(manager, defaultId)

    /** Only the built-in assistant may be hidden while it is not the default. */
    fun canToggleHide(manager: HubManager, defaultId: String): Boolean =
        manager.builtin && !isDefaultManager(manager, defaultId)

    /** Installed managers accept restart requests. */
    fun canRestart(manager: HubManager): Boolean = !manager.isInstalling

    /** Non-built-in managers may receive a new one-time install code. */
    fun canIssueNewCode(manager: HubManager): Boolean = !manager.builtin

    /** Default first, then other installed managers (locale-stable name then id), then installing managers last. */
    fun sortedRows(managers: List<HubManager>, defaultId: String): List<HubManager> =
        managers.sortedWith(
            compareBy<HubManager>(
                {
                    when {
                        it.isInstalling -> 2
                        it.id == defaultId || it.isDefault -> 0
                        else -> 1
                    }
                },
                { it.name.lowercase(Locale.ROOT) },
                { it.id },
            ),
        )

    /** Redacts secret-like substrings and an optional active install code before storing in UI state. */
    fun redactMessage(raw: String?, knownSecret: String? = null): String? {
        val trimmed = raw?.trim()?.takeIf { it.isNotEmpty() } ?: return null
        val afterKnown = knownSecret?.takeIf { it.length >= 4 }?.let { secret ->
            trimmed.replace(secret, "[redacted]")
        } ?: trimmed
        return afterKnown.replace(BEARER_OR_TOKEN_REGEX, "[redacted]").take(160)
    }

    /**
     * Maps a thrown failure into a stable `(errorKey, redactedDetail)` pair.
     * Codeless 404 is treated as [ERROR_UNSUPPORTED] ONLY for the roster endpoint ([fromRoster] = true),
     * matching `HttpHubManagers.roster()`.
     */
    fun mapFailure(
        error: Throwable,
        fromRoster: Boolean = false,
        fromRestart: Boolean = false,
        knownSecret: String? = null,
    ): Pair<String, String?> = when (error) {
        is ManagersUnsupported -> if (fromRoster) {
            ERROR_UNSUPPORTED to null
        } else {
            ERROR_REQUEST_FAILED to "unsupported"
        }
        is UnsupportedOperationException -> ERROR_RESTART_UNAVAILABLE to null
        is HubFailure -> when {
            fromRoster && error.status == 404 && error.code == null -> ERROR_UNSUPPORTED to null
            fromRestart && (
                (error.status == 409 && error.code == ERROR_RESTART_UNSUPPORTED_CODE) ||
                    (error.status == 404 && error.code == null)
                ) -> ERROR_RESTART_UNAVAILABLE to null
            error.status == 409 && error.code == ERROR_BUILTIN_IN_USE -> ERROR_BUILTIN_IN_USE to null
            else -> ERROR_REQUEST_FAILED to redactMessage(
                error.code ?: error.status?.let { "http_$it" } ?: error.message,
                knownSecret = knownSecret,
            )
        }
        else -> ERROR_REQUEST_FAILED to redactMessage(error.message, knownSecret = knownSecret)
    }

    /** Converts a wire [ManagerCode] into a [RedactedInstallCode]. */
    fun toInstallCode(
        issuedSeq: Long,
        managerId: String,
        managerName: String,
        wire: ManagerCode,
    ): RedactedInstallCode = RedactedInstallCode(
        issuedSeq = issuedSeq,
        managerId = managerId,
        managerName = managerName,
        code = wire.code,
        expiresAt = wire.expiresAt,
    )
}

/**
 * Deterministic pure state transitions for [SpatialHubManagersState].
 * Every mutation preserves generation isolation and clears secrets when a manager is deleted
 * or when a code response is incomplete.
 */
object SpatialHubManagersReducer {
    fun resetForHub(hubGeneration: Long): SpatialHubManagersState =
        SpatialHubManagersState(hubGeneration = hubGeneration)

    fun applyRoster(
        state: SpatialHubManagersState,
        hubGeneration: Long,
        roster: ManagerRoster,
    ): SpatialHubManagersState {
        if (state.hubGeneration != hubGeneration) return state
        val resolvedDefault = roster.defaultManagerId
        val normalized = roster.managers.map { row ->
            row.copy(isDefault = row.id == resolvedDefault)
        }
        val activeCode = state.activeInstallCode?.takeIf { code ->
            code.managerId.isBlank() || normalized.any { it.id == code.managerId }
        }
        return state.copy(
            loaded = true,
            loading = false,
            supported = true,
            managers = SpatialHubManagersPolicy.sortedRows(normalized, resolvedDefault),
            defaultId = resolvedDefault,
            activeInstallCode = activeCode,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyCreated(
        state: SpatialHubManagersState,
        hubGeneration: Long,
        code: ManagerCode,
        requestedName: String,
    ): SpatialHubManagersState {
        if (state.hubGeneration != hubGeneration) return state
        val created = code.manager
        val managerId = created?.id.orEmpty()
        val managerName = created?.name?.ifBlank { requestedName } ?: requestedName
        val updatedList = if (created != null && created.id.isNotBlank()) {
            val withoutDuplicate = state.managers.filterNot { it.id == created.id }
            SpatialHubManagersPolicy.sortedRows(withoutDuplicate + created, state.effectiveDefaultId)
        } else {
            state.managers
        }
        // Always surface a non-blank install code even if ManagerCode.manager is null; clear stale code if blank.
        val redacted = if (code.code.isNotBlank()) {
            SpatialHubManagersPolicy.toInstallCode(
                issuedSeq = state.nextInstallCodeSeq,
                managerId = managerId,
                managerName = managerName,
                wire = code,
            )
        } else {
            null
        }
        return state.copy(
            creating = false,
            supported = true,
            managers = updatedList,
            nextInstallCodeSeq = if (redacted != null) state.nextInstallCodeSeq + 1L else state.nextInstallCodeSeq,
            lastCreatedSeq = state.lastCreatedSeq + 1L,
            activeInstallCode = redacted,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyNewCode(
        state: SpatialHubManagersState,
        hubGeneration: Long,
        managerId: String,
        code: ManagerCode,
    ): SpatialHubManagersState {
        if (state.hubGeneration != hubGeneration) return state
        val managerName = state.managers.firstOrNull { it.id == managerId }?.name.orEmpty()
        val redacted = if (code.code.isNotBlank()) {
            SpatialHubManagersPolicy.toInstallCode(
                issuedSeq = state.nextInstallCodeSeq,
                managerId = managerId,
                managerName = managerName,
                wire = code,
            )
        } else {
            null
        }
        return state.copy(
            busyManagerIds = state.busyManagerIds - managerId,
            nextInstallCodeSeq = if (redacted != null) state.nextInstallCodeSeq + 1L else state.nextInstallCodeSeq,
            activeInstallCode = redacted,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyUpdated(
        state: SpatialHubManagersState,
        hubGeneration: Long,
        updated: HubManager,
    ): SpatialHubManagersState {
        if (state.hubGeneration != hubGeneration) return state
        val nextDefaultId = if (updated.isDefault && !updated.isInstalling) {
            updated.id
        } else {
            state.effectiveDefaultId
        }
        val nextManagers = state.managers.map { row ->
            when {
                row.id == updated.id -> updated.copy(isDefault = updated.id == nextDefaultId)
                updated.isDefault && !updated.isInstalling -> row.copy(isDefault = false)
                else -> row
            }
        }.let { list ->
            if (list.any { it.id == updated.id }) list
            else list + updated.copy(isDefault = updated.id == nextDefaultId)
        }
        val nextCode = state.activeInstallCode?.let { current ->
            if (current.managerId == updated.id && updated.name.isNotBlank()) {
                current.copy(managerName = updated.name)
            } else {
                current
            }
        }
        return state.copy(
            busyManagerIds = state.busyManagerIds - updated.id,
            managers = SpatialHubManagersPolicy.sortedRows(nextManagers, nextDefaultId),
            defaultId = nextDefaultId,
            activeInstallCode = nextCode,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyHideUpdated(
        state: SpatialHubManagersState,
        hubGeneration: Long,
        managerId: String,
        hide: Boolean,
    ): SpatialHubManagersState {
        if (state.hubGeneration != hubGeneration) return state
        val nextManagers = state.managers.map { row ->
            if (row.id == managerId) row.copy(hide = hide) else row
        }
        return state.copy(
            busyManagerIds = state.busyManagerIds - managerId,
            managers = nextManagers,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyDeleted(
        state: SpatialHubManagersState,
        hubGeneration: Long,
        managerId: String,
    ): SpatialHubManagersState {
        if (state.hubGeneration != hubGeneration) return state
        val remaining = state.managers.filterNot { it.id == managerId }
        val nextCode = state.activeInstallCode?.takeIf { it.managerId != managerId }
        val nextRestart = state.lastRestartResult?.takeIf { it.manager != managerId }
        return state.copy(
            busyManagerIds = state.busyManagerIds - managerId,
            managers = remaining,
            activeInstallCode = nextCode,
            lastRestartResult = nextRestart,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyRestarted(
        state: SpatialHubManagersState,
        hubGeneration: Long,
        managerId: String,
        result: ManagerRestartResult,
    ): SpatialHubManagersState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            busyManagerIds = state.busyManagerIds - managerId,
            lastRestartResult = result,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyUnsupported(
        state: SpatialHubManagersState,
        hubGeneration: Long,
    ): SpatialHubManagersState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            loaded = true,
            loading = false,
            creating = false,
            supported = false,
            busyManagerIds = emptySet(),
            activeInstallCode = null,
            errorKey = SpatialHubManagersPolicy.ERROR_UNSUPPORTED,
            errorDetail = null,
        )
    }

    fun applyError(
        state: SpatialHubManagersState,
        hubGeneration: Long,
        errorKey: String,
        errorDetail: String?,
        clearingManagerId: String? = null,
        clearLoading: Boolean = false,
        clearCreating: Boolean = false,
    ): SpatialHubManagersState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            loading = if (clearLoading) false else state.loading,
            creating = if (clearCreating) false else state.creating,
            busyManagerIds = if (clearingManagerId != null) {
                state.busyManagerIds - clearingManagerId
            } else {
                state.busyManagerIds
            },
            errorKey = errorKey,
            errorDetail = errorDetail,
        )
    }
}
