package persona.spacepro.state

import persona.core.contracts.WorkspaceBoardActivityPage
import persona.core.contracts.WorkspaceBoardCard
import persona.core.contracts.WorkspaceBoardColumn
import persona.core.contracts.WorkspaceBoardSettings
import persona.core.contracts.WorkspaceBoardState
import persona.core.contracts.api.WorkspaceBoardMutateResult
import persona.core.contracts.api.WorkspaceBoardReadResult
import persona.core.contracts.api.WorkspaceBoardSettingResult

/**
 * Immutable snapshot for Space Pro's native Workspace Kanban Board workbench.
 */
data class SpatialWorkspaceBoardState(
    val hubGeneration: Long = 0L,
    val loaded: Boolean = false,
    val loading: Boolean = false,
    val supported: Boolean = true,
    val settings: WorkspaceBoardSettings? = null,
    val board: WorkspaceBoardState? = null,
    val selectedColumnId: String? = null,
    val showArchived: Boolean = false,
    val activityPage: WorkspaceBoardActivityPage? = null,
    val conflictPending: Boolean = false,
    val busyKeys: Set<String> = emptySet(),
    val errorKey: String? = null,
    val errorDetail: String? = null,
) {
    val isBoardEnabled: Boolean get() = settings?.enabled != false
    val canWrite: Boolean get() = isBoardEnabled && board?.canWrite == true
    val revision: Long get() = board?.revision ?: 0L
    val columns: List<WorkspaceBoardColumn> get() = board?.columns.orEmpty()

    override fun toString(): String =
        "SpatialWorkspaceBoardState(hubGeneration=$hubGeneration, loaded=$loaded, loading=$loading, " +
            "supported=$supported, revision=$revision, columnCount=${columns.size}, " +
            "cardCount=${board?.cards?.size ?: 0}, conflictPending=$conflictPending, " +
            "busyCount=${busyKeys.size}, errorKey=$errorKey)"
}

object SpatialWorkspaceBoardPolicy {
    const val BUSY_SETTINGS = "settings"
    const val BUSY_BOARD = "board"

    const val ERROR_HUB_UNAVAILABLE = "hub_unavailable"
    const val ERROR_UNSUPPORTED = "unsupported"
    const val ERROR_READ_ONLY = "read_only"
    const val ERROR_CONFLICT = "conflict"
    const val ERROR_INVALID_TITLE = "invalid_title"
    const val ERROR_REQUEST_FAILED = "request_failed"

    // Matches server workspaceboard MaxTitleRunes = 200.
    const val MAX_TITLE_CODE_POINTS = 200

    private val CONTROL_CHARS_REGEX = Regex("[\\u0000-\\u001F\\u007F-\\u009F]")
    private val SECRET_REGEX = Regex(
        "(?i)(bearer\\s+\\S+|basic\\s+\\S+|(?:authorization|cookie|set-cookie)[\"']?\\s*[:=]\\s*[^\\r\\n]+|(?:token|secret|password|code|api[_-]?key|apikey)[\"']?\\s*[=:]\\s*[\"']?[^\"'\\s,;&]+)",
    )

    /** Rejects control characters and trims; limits to [MAX_TITLE_CODE_POINTS] Unicode code points without splitting surrogates. */
    fun normalizeTitle(raw: String): String {
        val trimmed = raw.trim()
        if (trimmed.isEmpty() || CONTROL_CHARS_REGEX.containsMatchIn(trimmed)) return ""
        val count = trimmed.codePointCount(0, trimmed.length)
        if (count <= MAX_TITLE_CODE_POINTS) return trimmed
        val endIndex = trimmed.offsetByCodePoints(0, MAX_TITLE_CODE_POINTS)
        return trimmed.substring(0, endIndex)
    }

    /** Preserves authoritative Hub card order within pinned and unpinned groups. */
    fun cardsForColumn(
        cards: List<WorkspaceBoardCard>,
        columnId: String,
        showArchived: Boolean,
    ): List<WorkspaceBoardCard> =
        cards
            .filter { it.columnId == columnId && (showArchived || !it.archived) }
            .sortedByDescending { it.pinned }

    fun redact(raw: String?): String? =
        raw?.trim()?.takeIf { it.isNotEmpty() }?.replace(SECRET_REGEX, "[redacted]")?.take(160)
}

object SpatialWorkspaceBoardReducer {
    fun resetForHub(hubGeneration: Long): SpatialWorkspaceBoardState =
        SpatialWorkspaceBoardState(hubGeneration = hubGeneration)

    fun applyLoaded(
        state: SpatialWorkspaceBoardState,
        hubGeneration: Long,
        settingsResult: WorkspaceBoardSettingResult,
        boardResult: WorkspaceBoardReadResult,
    ): SpatialWorkspaceBoardState {
        if (state.hubGeneration != hubGeneration) return state
        val nextSettings = (settingsResult as? WorkspaceBoardSettingResult.Loaded)?.settings ?: state.settings
        return when (boardResult) {
            is WorkspaceBoardReadResult.Unsupported -> state.copy(
                loaded = true,
                loading = false,
                supported = false,
                settings = nextSettings,
                board = null,
                conflictPending = false,
                errorKey = null,
                errorDetail = null,
            )
            is WorkspaceBoardReadResult.ReadOnly -> state.copy(
                loaded = true,
                loading = false,
                supported = true,
                settings = nextSettings,
                board = state.board?.copy(canWrite = false),
                conflictPending = false,
                errorKey = SpatialWorkspaceBoardPolicy.ERROR_READ_ONLY,
                errorDetail = SpatialWorkspaceBoardPolicy.redact(boardResult.message),
            )
            is WorkspaceBoardReadResult.Failed -> state.copy(
                loading = false,
                settings = nextSettings,
                errorKey = SpatialWorkspaceBoardPolicy.ERROR_REQUEST_FAILED,
                errorDetail = SpatialWorkspaceBoardPolicy.redact(boardResult.message),
            )
            is WorkspaceBoardReadResult.Loaded -> {
                val distinctCols = boardResult.board.columns.distinctBy { it.id }
                val distinctCards = boardResult.board.cards.distinctBy { it.id }
                val cleanBoard = boardResult.board.copy(columns = distinctCols, cards = distinctCards)
                val keepCol = state.selectedColumnId?.takeIf { id -> distinctCols.any { it.id == id } }
                    ?: distinctCols.firstOrNull()?.id
                state.copy(
                    loaded = true,
                    loading = false,
                    supported = true,
                    settings = nextSettings,
                    board = cleanBoard,
                    selectedColumnId = keepCol,
                    conflictPending = false,
                    errorKey = null,
                    errorDetail = null,
                )
            }
        }
    }

    fun applyMutateResult(
        state: SpatialWorkspaceBoardState,
        hubGeneration: Long,
        result: WorkspaceBoardMutateResult,
    ): SpatialWorkspaceBoardState {
        if (state.hubGeneration != hubGeneration) return state
        val nextBusy = state.busyKeys - SpatialWorkspaceBoardPolicy.BUSY_BOARD
        return when (result) {
            is WorkspaceBoardMutateResult.Saved -> {
                val cleanBoard = result.board.copy(
                    columns = result.board.columns.distinctBy { it.id },
                    cards = result.board.cards.distinctBy { it.id },
                )
                val keepCol = state.selectedColumnId?.takeIf { id -> cleanBoard.columns.any { it.id == id } }
                    ?: cleanBoard.columns.firstOrNull()?.id
                state.copy(
                    busyKeys = nextBusy,
                    board = cleanBoard,
                    selectedColumnId = keepCol,
                    conflictPending = false,
                    errorKey = null,
                    errorDetail = null,
                )
            }
            is WorkspaceBoardMutateResult.Conflict -> state.copy(
                busyKeys = nextBusy,
                conflictPending = true,
                errorKey = SpatialWorkspaceBoardPolicy.ERROR_CONFLICT,
                errorDetail = SpatialWorkspaceBoardPolicy.redact(result.message),
            )
            is WorkspaceBoardMutateResult.ReadOnly -> state.copy(
                busyKeys = nextBusy,
                board = state.board?.copy(canWrite = false),
                errorKey = SpatialWorkspaceBoardPolicy.ERROR_READ_ONLY,
                errorDetail = SpatialWorkspaceBoardPolicy.redact(result.message),
            )
            is WorkspaceBoardMutateResult.Unsupported -> state.copy(
                busyKeys = nextBusy,
                supported = false,
                errorKey = SpatialWorkspaceBoardPolicy.ERROR_UNSUPPORTED,
                errorDetail = null,
            )
            is WorkspaceBoardMutateResult.Failed -> state.copy(
                busyKeys = nextBusy,
                errorKey = SpatialWorkspaceBoardPolicy.ERROR_REQUEST_FAILED,
                errorDetail = SpatialWorkspaceBoardPolicy.redact(result.message),
            )
        }
    }
}
