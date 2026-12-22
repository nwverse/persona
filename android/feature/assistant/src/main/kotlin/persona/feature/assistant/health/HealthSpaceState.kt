package persona.feature.assistant.health

import persona.core.contracts.Session
import persona.core.contracts.api.HealthDeviceWorkout
import persona.core.contracts.api.HealthIntakeDraft
import persona.core.contracts.api.HealthIntakeEntry
import persona.core.contracts.api.HealthIntakeKind
import persona.core.contracts.api.HealthIntakeSnapshot
import persona.core.contracts.api.HealthItemId
import persona.core.contracts.api.HealthItemKind
import persona.core.contracts.api.HealthItemsState
import persona.core.contracts.api.HealthMemoryEntry
import persona.core.contracts.api.HealthReport
import persona.core.contracts.api.HealthTrendsSnapshot

/**
 * Scope identity for all remote Health requests: the Health space always belongs to the hub's default manager,
 * so switching hubs or changing the hub's default manager resets all remote state (`HealthManagerFence.test.tsx`).
 */
data class HealthSpaceScope(
    val hubId: String = "",
    val defaultManagerId: String = "",
)

/** One toggleable + reorderable row inside the Health items editor dialog. */
data class HealthItemsEditorRow(
    val id: HealthItemId,
    val enabled: Boolean,
)

/** Undo payload fenced to the [scopeGeneration] that recorded it so cross-manager/cross-hub undos never fire. */
data class HealthIntakeUndoAction(
    val scopeGeneration: Long,
    val entry: HealthIntakeEntry,
)

/** Retry payload preserving the caller UUID and fenced to [scopeGeneration]. */
data class HealthIntakeRetryAction(
    val scopeGeneration: Long,
    val draft: HealthIntakeDraft,
)

enum class HealthFeedbackTone { Success, Info, Error }

enum class HealthFeedbackKind {
    WATER_LOGGED,
    PROTEIN_LOGGED,
    INTAKE_UNDONE,
    INTAKE_LOG_FAILED,
    INTAKE_NOTE_TOO_LONG,
    INTAKE_UNDO_FAILED,
    REPORT_DELETED,
    REPORT_UPLOAD_FAILED,
    REPORT_READ_FAILED,
    REPORT_TOO_LARGE,
    /** The Health list moved to another computer while a picked report was being read; nothing was sent. */
    REPORT_TARGET_MOVED,
    WORKOUT_SUBMITTED,
    WORKOUT_SUBMIT_FAILED,
    WORKOUT_TOO_SHORT,
    MEMORY_DELETED,
    MEMORY_DELETE_FAILED,
}

data class HealthFeedback(
    val tone: HealthFeedbackTone,
    val kind: HealthFeedbackKind,
    val amount: Double? = null,
    val detail: String? = null,
    val undo: HealthIntakeUndoAction? = null,
    val retry: HealthIntakeRetryAction? = null,
)

/** Immutable state snapshot rendered by the Android Health space UI. */
data class HealthSpaceState(
    val scope: HealthSpaceScope = HealthSpaceScope(),
    val scopeGeneration: Long = 0L,
    val offline: Boolean = false,
    val machineId: String? = null,
    val chats: List<Session>? = null,

    val itemsFeatureEnabled: Boolean = false,
    val strengthFeatureEnabled: Boolean = false,
    val itemsSupported: Boolean = true,
    val itemsLoading: Boolean = false,
    val itemsState: HealthItemsState? = null,
    val itemsError: String? = null,

    val intakeFeatureEnabled: Boolean = false,
    val intakeSupported: Boolean = true,
    val intakeLoading: Boolean = false,
    val intake: HealthIntakeSnapshot? = null,
    val intakeError: String? = null,
    val intakeBusy: Boolean = false,

    val reportsSupported: Boolean = true,
    val reportsOutdated: Boolean = false,
    val reportsLoading: Boolean = false,
    val reports: List<HealthReport>? = null,
    val reportsError: String? = null,
    /** The default manager's Health list named no computer (or the hub has no list): reports cannot be reached. */
    val reportsMachineMissing: Boolean = false,
    val uploadingReport: Boolean = false,
    val openReport: HealthReport? = null,
    val openReportRecord: String? = null,
    val openReportLoading: Boolean = false,
    val openReportError: String? = null,
    val deletingReport: Boolean = false,
    /** Why the last delete of [openReport] failed, shown in the delete confirmation (where it was asked for). */
    val reportDeleteError: String? = null,

    val submittingWorkoutId: String? = null,
    val submittedWorkoutIds: Set<String> = emptySet(),

    val trendsLoading: Boolean = false,
    val trendsDays: Int = 7,
    val trends: HealthTrendsSnapshot? = null,

    val memorySupported: Boolean = true,
    val memoryLoading: Boolean = false,
    val memory: List<HealthMemoryEntry>? = null,
    val memoryError: String? = null,
    val openMemory: HealthMemoryEntry? = null,
    val deletingMemory: Boolean = false,
    /** Why the last delete of [openMemory] failed, shown in its dialog. */
    val memoryDeleteError: String? = null,

    val editingItems: Boolean = false,
    val editorRows: List<HealthItemsEditorRow> = emptyList(),
    val editorBase: HealthItemsState? = null,
    val editorSaving: Boolean = false,
    val editorConflict: Boolean = false,
    val editorError: String? = null,

    val customIntakeKind: HealthIntakeKind? = null,
    val feedback: HealthFeedback? = null,
) {
    /**
     * Kinds editable and rendered on Android. Hidden/platform-only items (`strength`, `activity`)
     * and unknown future server IDs are excluded from the editor and preserved losslessly on save via `HealthDomain.mergeItems`.
     */
    val supportedItemKinds: Set<HealthItemKind>
        get() = setOf(HealthItemKind.WATER, HealthItemKind.PROTEIN, HealthItemKind.TRENDS)

    /** Whether the on-device Trends section should be visible based on the owner's Health items preference. */
    val showTrendsSection: Boolean
        get() {
            if (!itemsFeatureEnabled) return true
            val loaded = itemsState ?: return true
            return persona.core.contracts.api.HealthDomain.shownItems(loaded, supportedItemKinds)
                .any { it.kind == HealthItemKind.TRENDS }
        }

    /** True when the server lacks Health intake/items routes or features so the UI can show a gentle upgrade hint. */
    val degraded: Boolean
        get() = !offline && (!itemsSupported || !intakeSupported || (!intakeFeatureEnabled && !itemsFeatureEnabled))

    /** Recent device workouts from Health Connect, if available. */
    val deviceWorkouts: List<HealthDeviceWorkout>
        get() = trends?.workouts.orEmpty()
}

/**
 * Resolves the hub's default manager ID for Health-space fencing (`HealthManagerFence.test.tsx`).
 * Never uses the sidebar's selected secondary manager.
 */
/**
 * The Health chats to list, fenced to the default manager the space belongs to (docs/assistant/managers.md): the
 * store's list once it has answered for the current (hub, default manager) scope, else the caller's cached list only
 * when it was read for this same default manager. A list cached for an earlier default is never shown.
 */
internal fun healthHistorySource(
    callerChats: List<Session>?,
    callerDefaultManagerId: String?,
    storeChats: List<Session>?,
    defaultManagerId: String,
): List<Session> {
    if (storeChats != null) return storeChats
    val callerDefault = callerDefaultManagerId?.trim()?.takeIf(String::isNotEmpty) ?: return emptyList()
    return if (callerDefault == defaultManagerId.trim()) callerChats.orEmpty() else emptyList()
}

internal fun resolveHealthDefaultManagerId(
    roster: persona.core.contracts.api.ManagerRoster?,
    choiceDefaultId: String,
): String = roster?.defaultId?.takeIf(String::isNotBlank)
    ?: choiceDefaultId.takeIf(String::isNotBlank)
    ?: persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER

/**
 * Determines whether the Health space is offline.
 * Because Health always belongs to the hub's default manager, an offline secondary manager
 * never marks the Health space offline; only hub disconnect or default-manager offline does.
 */
internal fun isHealthSpaceOffline(
    hubOnline: Boolean,
    connection: persona.core.contracts.api.ConnectionState?,
    roster: persona.core.contracts.api.ManagerRoster?,
    defaultManagerId: String,
): Boolean {
    if (!hubOnline) return true
    if (connection != null && connection != persona.core.contracts.api.ConnectionState.Online) return true
    val defaultOffline = roster?.let { r -> r.isMulti && r.manager(defaultManagerId)?.online == false } == true
    return defaultOffline
}
