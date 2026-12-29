package persona.spacepro.state

import persona.core.contracts.api.ChannelDetail
import persona.core.contracts.api.ChannelNotFound
import persona.core.contracts.api.ChannelReadOnly
import persona.core.contracts.api.ChannelRejected
import persona.core.contracts.api.ChannelSettingsMoved
import persona.core.contracts.api.ChannelsUnsupported
import persona.core.contracts.api.HubBackupBrowseEntry
import persona.core.contracts.api.HubBackupEntriesResponse
import persona.core.contracts.api.HubBackupScopeResponse
import persona.core.contracts.api.HubChannel
import persona.core.contracts.api.HubUpdateBackup
import persona.core.contracts.api.HubUpdateStatus
import persona.core.hub.HubFailure
import java.util.Locale

/**
 * Immutable snapshot for Space Pro's Hub backups explorer and channel bindings panel.
 */
data class SpatialHubOpsBackupsState(
    val hubGeneration: Long = 0L,
    val loaded: Boolean = false,
    val loading: Boolean = false,
    val backups: List<HubUpdateBackup> = emptyList(),
    val backupScope: HubBackupScopeResponse? = null,
    val activeBackupId: String? = null,
    val activeBackupEntries: HubBackupEntriesResponse? = null,
    val lastApplyStatus: HubUpdateStatus? = null,
    val restoreInProgressBackupId: String? = null,
    val lastSavedRetain: Int? = null,
    val channelsSupported: Boolean = true,
    val channels: List<HubChannel> = emptyList(),
    val selectedChannelDetail: ChannelDetail? = null,
    val lastTestedChannelId: String? = null,
    val busyKeys: Set<String> = emptySet(),
    val errorKey: String? = null,
    val errorDetail: String? = null,
) {
    override fun toString(): String =
        "SpatialHubOpsBackupsState(hubGeneration=$hubGeneration, loaded=$loaded, loading=$loading, " +
            "backupCount=${backups.size}, activeBackupId=$activeBackupId, " +
            "channelsSupported=$channelsSupported, channelCount=${channels.size}, " +
            "busyCount=${busyKeys.size}, errorKey=$errorKey)"
}

/**
 * Pure validation, sorting, redaction, and error-mapping rules for backups and channel bindings.
 */
object SpatialHubOpsBackupsPolicy {
    const val MIN_RETAIN = 1
    // Matches server updateprogram.MaxDevelopmentBackupRetain = 50.
    const val MAX_RETAIN = 50
    const val BUSY_BACKUPS_SETTINGS = "backups_settings"

    const val ERROR_HUB_UNAVAILABLE = "hub_unavailable"
    const val ERROR_CHANNELS_UNSUPPORTED = "channels_unsupported"
    const val ERROR_CHANNEL_NOT_FOUND = "channel_not_found"
    const val ERROR_CHANNEL_READ_ONLY = "channel_read_only"
    const val ERROR_CHANNEL_UNAVAILABLE = "channel_unavailable"
    const val ERROR_CHANNEL_CONFLICT = "channel_conflict"
    const val ERROR_CHANNEL_REJECTED = "channel_rejected"
    const val ERROR_INVALID_RETAIN = "invalid_retain"
    const val ERROR_INVALID_DIRECTORY = "invalid_directory"
    const val ERROR_REQUEST_FAILED = "request_failed"

    private val SECRET_REGEX = Regex(
        "(?i)(bearer\\s+\\S+|basic\\s+\\S+|(?:authorization|cookie|set-cookie)[\"']?\\s*[:=]\\s*[^\\r\\n]+|(?:token|secret|password|code|api[_-]?key|apikey)[\"']?\\s*[=:]\\s*[\"']?[^\"'\\s,;&]+)",
    )

    fun busyApplyBackup(backupId: String): String = "apply_backup:$backupId"
    fun busyChannel(channelId: String): String = "channel:$channelId"

    fun isValidRetain(retain: Int?): Boolean = retain == null || retain in MIN_RETAIN..MAX_RETAIN

    /**
     * Preserves `""` so callers can reset to the Hub's recommended backup directory
     * (`{"development_backup_directory":""}`). Callers must reject NUL via [hasInvalidDirectory].
     */
    fun hasInvalidDirectory(raw: String?): Boolean = raw != null && raw.contains('\u0000')

    fun normalizeBackupDirectory(raw: String?): String? = raw?.trim()

    fun sortedBackups(items: List<HubUpdateBackup>): List<HubUpdateBackup> =
        items
            .distinctBy { it.id }
            .sortedWith(
                compareByDescending<HubUpdateBackup> { it.updatedAt.ifBlank { it.createdAt } }
                    .thenByDescending { it.build }
                    .thenBy { it.id },
            )

    fun sortedChannels(items: List<HubChannel>): List<HubChannel> =
        items
            .distinctBy { it.id }
            .sortedWith(
                compareBy<HubChannel>(
                    {
                        when (it.state) {
                            "connected" -> 0
                            "error" -> 1
                            "not_connected" -> 2
                            "disabled" -> 3
                            else -> 4
                        }
                    },
                    { it.label.lowercase(Locale.ROOT) },
                    { it.id },
                ),
            )

    fun sortedEntries(entries: List<HubBackupBrowseEntry>): List<HubBackupBrowseEntry> =
        entries.sortedWith(
            compareBy<HubBackupBrowseEntry>(
                { if (it.kind == "dir") 0 else 1 },
                { it.name.lowercase(Locale.ROOT) },
            ),
        )

    fun canUnbind(channel: HubChannel): Boolean =
        !channel.readOnly && channel.bind != "none" && channel.bind != "config" &&
            (channel.account != null || channel.state == "connected")
    fun canToggleEnabled(channel: HubChannel): Boolean = !channel.readOnly && channel.installed
    fun canSendTest(channel: HubChannel): Boolean = channel.installed && channel.enabled && channel.state == "connected"

    fun redactMessage(raw: String?): String? {
        val trimmed = raw?.trim()?.takeIf { it.isNotEmpty() } ?: return null
        return trimmed.replace(SECRET_REGEX, "[redacted]").take(160)
    }

    fun mapFailure(error: Throwable): Pair<String, String?> = when (error) {
        is ChannelsUnsupported -> ERROR_REQUEST_FAILED to "unsupported"
        is ChannelNotFound -> ERROR_CHANNEL_NOT_FOUND to null
        is ChannelReadOnly -> ERROR_CHANNEL_READ_ONLY to redactMessage(error.message)
        is ChannelSettingsMoved -> ERROR_CHANNEL_CONFLICT to redactMessage(error.message)
        is ChannelRejected -> ERROR_CHANNEL_REJECTED to redactMessage(error.message)
        is HubFailure -> ERROR_REQUEST_FAILED to redactMessage(
            error.code ?: error.status?.let { "http_$it" } ?: error.message,
        )
        else -> ERROR_REQUEST_FAILED to redactMessage(error.message)
    }
}

/**
 * Pure generation-scoped reducer for [SpatialHubOpsBackupsState].
 */
object SpatialHubOpsBackupsReducer {
    fun resetForHub(hubGeneration: Long): SpatialHubOpsBackupsState =
        SpatialHubOpsBackupsState(hubGeneration = hubGeneration)

    fun applyLoaded(
        state: SpatialHubOpsBackupsState,
        hubGeneration: Long,
        backups: List<HubUpdateBackup>,
        channels: List<HubChannel>?,
        channelsSupported: Boolean,
    ): SpatialHubOpsBackupsState {
        if (state.hubGeneration != hubGeneration) return state
        val sortedBackups = SpatialHubOpsBackupsPolicy.sortedBackups(backups)
        val sortedChannels = channels?.let { SpatialHubOpsBackupsPolicy.sortedChannels(it) } ?: emptyList()
        val keepBackupId = state.activeBackupId?.takeIf { id -> sortedBackups.any { it.id == id } }
        val keepDetail = state.selectedChannelDetail?.takeIf { d -> sortedChannels.any { it.id == d.channel.id } }
        return state.copy(
            loaded = true,
            loading = false,
            backups = sortedBackups,
            activeBackupId = keepBackupId,
            activeBackupEntries = if (keepBackupId != null) state.activeBackupEntries else null,
            channelsSupported = channelsSupported,
            channels = sortedChannels,
            selectedChannelDetail = keepDetail,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyChannelUpdated(
        state: SpatialHubOpsBackupsState,
        hubGeneration: Long,
        detail: ChannelDetail,
    ): SpatialHubOpsBackupsState {
        if (state.hubGeneration != hubGeneration) return state
        val updated = detail.channel
        val nextList = state.channels.filterNot { it.id == updated.id } + updated
        return state.copy(
            busyKeys = state.busyKeys - SpatialHubOpsBackupsPolicy.busyChannel(updated.id),
            channels = SpatialHubOpsBackupsPolicy.sortedChannels(nextList),
            selectedChannelDetail = detail,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyBackupApplied(
        state: SpatialHubOpsBackupsState,
        hubGeneration: Long,
        backupId: String,
        status: HubUpdateStatus,
    ): SpatialHubOpsBackupsState {
        if (state.hubGeneration != hubGeneration) return state
        val prevRestoreKey = state.restoreInProgressBackupId?.let { SpatialHubOpsBackupsPolicy.busyApplyBackup(it) }
        val clearedPrev = if (prevRestoreKey != null && prevRestoreKey != SpatialHubOpsBackupsPolicy.busyApplyBackup(backupId)) {
            state.busyKeys - prevRestoreKey
        } else {
            state.busyKeys
        }
        return state.copy(
            busyKeys = if (status.working) {
                clearedPrev + SpatialHubOpsBackupsPolicy.busyApplyBackup(backupId)
            } else {
                clearedPrev - SpatialHubOpsBackupsPolicy.busyApplyBackup(backupId)
            },
            lastApplyStatus = status,
            restoreInProgressBackupId = if (status.working) backupId else null,
            errorKey = null,
            errorDetail = null,
        )
    }

    fun applyUpdateStatus(
        state: SpatialHubOpsBackupsState,
        hubGeneration: Long,
        status: HubUpdateStatus,
    ): SpatialHubOpsBackupsState {
        if (state.hubGeneration != hubGeneration) return state
        if (status.working) return state.copy(lastApplyStatus = status)
        // Clear pending restore only on terminal outcomes, not unrelated idle/checking/available broadcasts.
        if (status.state !in setOf("updated", "rolled_back", "failed")) {
            return state
        }
        val prevKey = state.restoreInProgressBackupId?.let { SpatialHubOpsBackupsPolicy.busyApplyBackup(it) }
        return state.copy(
            busyKeys = if (prevKey != null) state.busyKeys - prevKey else state.busyKeys,
            lastApplyStatus = status,
            restoreInProgressBackupId = null,
        )
    }

    fun applyError(
        state: SpatialHubOpsBackupsState,
        hubGeneration: Long,
        errorKey: String,
        errorDetail: String?,
        clearingBusyKey: String? = null,
        clearLoading: Boolean = false,
    ): SpatialHubOpsBackupsState {
        if (state.hubGeneration != hubGeneration) return state
        return state.copy(
            loading = if (clearLoading) false else state.loading,
            busyKeys = if (clearingBusyKey != null) state.busyKeys - clearingBusyKey else state.busyKeys,
            errorKey = errorKey,
            errorDetail = errorDetail,
        )
    }
}
