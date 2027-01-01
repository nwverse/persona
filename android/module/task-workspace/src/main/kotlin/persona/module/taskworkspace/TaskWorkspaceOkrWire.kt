package persona.module.taskworkspace

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * Query parameters for the lightweight Direction OKR read contract.
 *
 * `GET /api/v1/modules/task-workspace/directions/{id}/okr` supports an optional
 * [krId] or [metricId] sub-resource page; the two are mutually exclusive on the server.
 * [cursor] is the opaque `next_cursor` from the previous page and [limit] is clamped by the
 * server to its default/maximum bounds.
 */
data class OkrPageQuery(
    val krId: String? = null,
    val metricId: String? = null,
    val cursor: String? = null,
    val limit: Int? = null,
)

@Serializable
data class OkrKeyResultWire(
    val id: String = "",
    val title: String = "",
    /** Optional free-form scale, e.g. "0–100%". */
    val scale: String? = null,
    /** One of met|partial|not_met|paused; unknown values are ignored by the domain mapper. */
    val status: String? = null,
    val criteria: List<String> = emptyList(),
    @SerialName("linked_task_ids") val linkedTaskIds: List<String> = emptyList(),
)

@Serializable
data class DirectionOkrWire(
    @SerialName("direction_id") val directionId: String = "",
    val revision: Long = 0L,
    val enabled: Boolean = false,
    val objective: String = "",
    val guardrails: List<String> = emptyList(),
    @SerialName("out_of_scope") val outOfScope: List<String> = emptyList(),
    @SerialName("key_results") val keyResults: List<OkrKeyResultWire> = emptyList(),
    @SerialName("updated_at") val updatedAt: String? = null,
)

@Serializable
data class OkrProgressNoteWire(
    val id: String = "",
    @SerialName("direction_id") val directionId: String = "",
    @SerialName("kr_id") val krId: String = "",
    val text: String = "",
    /** RFC3339 timestamp; absent for legacy imported notes without a recorded time. */
    val at: String? = null,
)

@Serializable
data class OkrMetricWire(
    val id: String = "",
    val title: String = "",
    val unit: String? = null,
    /** Optional baseline; an explicit `0` is a real value and must be preserved. */
    val baseline: Double? = null,
    /** Optional target; an explicit `0` is a real value and must be preserved. */
    val target: Double? = null,
)

@Serializable
data class OkrMetricPointWire(
    val id: String = "",
    @SerialName("direction_id") val directionId: String = "",
    @SerialName("metric_id") val metricId: String = "",
    /** Read value; `0.0` is a real reading. */
    val value: Double = 0.0,
    /** RFC3339 timestamp; absent for order-only legacy readings. */
    val at: String? = null,
    /** Legacy mainline order used for sorting when `at` is absent. */
    val order: Long? = null,
    val note: String? = null,
)

@Serializable
data class OkrMetricTableWire(
    val title: String? = null,
    val columns: List<String> = emptyList(),
    val rows: List<List<String>> = emptyList(),
)

@Serializable
data class DirectionMetricsWire(
    @SerialName("direction_id") val directionId: String = "",
    val revision: Long = 0L,
    val enabled: Boolean = false,
    val metrics: List<OkrMetricWire> = emptyList(),
    val table: OkrMetricTableWire? = null,
    @SerialName("updated_at") val updatedAt: String? = null,
)

@Serializable
data class OkrNotePageWire(
    val items: List<OkrProgressNoteWire> = emptyList(),
    @SerialName("next_cursor") val nextCursor: String? = null,
)

@Serializable
data class OkrPointPageWire(
    val items: List<OkrMetricPointWire> = emptyList(),
    @SerialName("next_cursor") val nextCursor: String? = null,
)

/**
 * Full direction snapshot. `okr` and `metrics` are independent and either may be absent
 * (or disabled) for a direction; `notes`/`points` hold the embedded first pages keyed by
 * KR/metric id.
 */
@Serializable
data class DirectionOkrSnapshotWire(
    @SerialName("direction_id") val directionId: String = "",
    val okr: DirectionOkrWire? = null,
    val notes: Map<String, OkrNotePageWire> = emptyMap(),
    val metrics: DirectionMetricsWire? = null,
    val points: Map<String, OkrPointPageWire> = emptyMap(),
    @SerialName("legacy_changed") val legacyChanged: Boolean = false,
)

@Serializable
data class OkrOverviewKeyResultWire(
    val id: String = "",
    val title: String = "",
    val scale: String? = null,
    val status: String? = null,
)

@Serializable
data class OkrOverviewItemWire(
    @SerialName("direction_id") val directionId: String = "",
    @SerialName("direction_name") val directionName: String = "",
    val objective: String = "",
    @SerialName("key_results") val keyResults: List<OkrOverviewKeyResultWire> = emptyList(),
    @SerialName("updated_at") val updatedAt: String? = null,
    @SerialName("legacy_changed") val legacyChanged: Boolean = false,
)

@Serializable
data class OkrOverviewResponseWire(
    val items: List<OkrOverviewItemWire> = emptyList(),
)

internal fun decodeOkrSnapshot(body: String, fallbackDirectionId: String = ""): DirectionOkrSnapshotWire =
    TaskWorkspaceJson.decodeFromString(DirectionOkrSnapshotWire.serializer(), body)
        .let { raw ->
            if (raw.directionId.isBlank()) raw.copy(directionId = fallbackDirectionId.trim()) else raw
        }

internal fun decodeOkrNotePage(body: String): OkrNotePageWire =
    TaskWorkspaceJson.decodeFromString(OkrNotePageWire.serializer(), body)

internal fun decodeOkrPointPage(body: String): OkrPointPageWire =
    TaskWorkspaceJson.decodeFromString(OkrPointPageWire.serializer(), body)

internal fun decodeOkrOverview(body: String): OkrOverviewResponseWire =
    TaskWorkspaceJson.decodeFromString(OkrOverviewResponseWire.serializer(), body)
