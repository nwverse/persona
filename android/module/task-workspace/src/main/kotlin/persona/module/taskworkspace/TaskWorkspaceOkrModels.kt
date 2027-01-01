package persona.module.taskworkspace

import java.text.NumberFormat
import java.time.Instant
import java.time.OffsetDateTime
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.DateTimeParseException
import java.util.Locale
import kotlin.math.abs
import kotlin.math.floor

/**
 * Lightweight, read-only OKR domain models for the new Direction OKR contract
 * (`GET /directions/{id}/okr` and `GET /okr/overview`, Refs #51120).
 *
 * The server owns every status, scale and value: the client never computes completion
 * percentages, scores or red/yellow/green direction health. These models only normalize the
 * wire payloads and merge paginated note/point pages.
 */

enum class OkrKrStatus(val wire: String) {
    Met("met"),
    Partial("partial"),
    NotMet("not_met"),
    Paused("paused"),
    Unknown("");

    companion object {
        fun parse(raw: String?): OkrKrStatus =
            entries.firstOrNull { it != Unknown && it.wire == raw?.trim() } ?: Unknown
    }
}

data class OkrKeyResult(
    val id: String,
    val title: String,
    val scale: String? = null,
    val status: OkrKrStatus = OkrKrStatus.Unknown,
    val criteria: List<String> = emptyList(),
    val linkedTaskIds: List<String> = emptyList(),
)

data class DirectionOkrContent(
    val directionId: String,
    val enabled: Boolean,
    val objective: String,
    val guardrails: List<String>,
    val outOfScope: List<String>,
    val keyResults: List<OkrKeyResult>,
    val updatedAt: String? = null,
)

data class OkrProgressNote(
    val id: String,
    val krId: String,
    val text: String,
    val at: String? = null,
)

data class OkrMetric(
    val id: String,
    val title: String,
    val unit: String? = null,
    val baseline: Double? = null,
    val target: Double? = null,
)

data class OkrMetricPoint(
    val id: String,
    val metricId: String,
    val value: Double,
    val at: String? = null,
    val order: Long? = null,
    val note: String? = null,
)

data class OkrMetricTable(
    val title: String? = null,
    val columns: List<String> = emptyList(),
    val rows: List<List<String>> = emptyList(),
)

data class DirectionMetricsContent(
    val directionId: String,
    val enabled: Boolean,
    val metrics: List<OkrMetric>,
    val table: OkrMetricTable? = null,
    val updatedAt: String? = null,
)

data class OkrNotePage(
    val items: List<OkrProgressNote>,
    val nextCursor: String? = null,
)

data class OkrPointPage(
    val items: List<OkrMetricPoint>,
    val nextCursor: String? = null,
)

data class DirectionOkrSnapshot(
    val directionId: String,
    val okr: DirectionOkrContent? = null,
    val notes: Map<String, OkrNotePage> = emptyMap(),
    val metrics: DirectionMetricsContent? = null,
    val points: Map<String, OkrPointPage> = emptyMap(),
    val legacyChanged: Boolean = false,
) {
    val okrVisible: Boolean get() = okr?.enabled == true
    val metricsVisible: Boolean get() = metrics?.enabled == true
    val hasAnyContent: Boolean get() = okrVisible || metricsVisible
}

data class OkrOverviewKeyResult(
    val id: String,
    val title: String,
    val scale: String? = null,
    val status: OkrKrStatus = OkrKrStatus.Unknown,
)

data class OkrOverviewItem(
    val directionId: String,
    val directionName: String,
    val objective: String,
    val keyResults: List<OkrOverviewKeyResult>,
    val updatedAt: String? = null,
    val legacyChanged: Boolean = false,
)

/** Cross-direction overview state. The overview and the single-direction snapshot are mutually exclusive. */
data class OkrOverviewState(
    val loading: Boolean = false,
    val refreshing: Boolean = false,
    val unavailable: Boolean = false,
    val items: List<OkrOverviewItem> = emptyList(),
)

/**
 * Single-direction OKR UI state. Page accumulators hold the embedded first pages plus any
 * pages loaded on demand; identities and cursors are keyed by KR/metric id.
 */
data class DirectionOkrUiState(
    val scopeKey: String = "",
    val directionId: String? = null,
    val loading: Boolean = false,
    val refreshing: Boolean = false,
    /** True for a legacy hub / disabled module (404/501/503): the panel must stay hidden. */
    val unavailable: Boolean = false,
    /** Initial or refresh load failed for a transient reason (offline/5xx/validation); retry is offered. */
    val loadError: Boolean = false,
    val snapshot: DirectionOkrSnapshot? = null,
    val expandedKrIds: Set<String> = emptySet(),
    val notesByKr: Map<String, List<OkrProgressNote>> = emptyMap(),
    val noteCursorsByKr: Map<String, String> = emptyMap(),
    val loadingNotesKrIds: Set<String> = emptySet(),
    val pointsByMetric: Map<String, List<OkrMetricPoint>> = emptyMap(),
    val pointCursorsByMetric: Map<String, String> = emptyMap(),
    val loadingPointsMetricIds: Set<String> = emptySet(),
    /** Live task details fetched on demand for KR-linked ids absent from the workspace map. */
    val linkedTaskDetails: Map<String, OkrLinkedTask> = emptyMap(),
    val loadingLinkedTaskIds: Set<String> = emptySet(),
    /** Monotonic snapshot generation; in-flight pages/details bind to this value. */
    val okrSnapshotGen: Long = 0L,
) {
    val visible: Boolean get() = snapshot?.hasAnyContent == true

    fun notesFor(krId: String): List<OkrProgressNote> =
        notesByKr[krId] ?: snapshot?.notes?.get(krId)?.items ?: emptyList()

    fun nextNoteCursor(krId: String): String? = noteCursorsByKr[krId]

    fun pointsFor(metricId: String): List<OkrMetricPoint> =
        pointsByMetric[metricId] ?: snapshot?.points?.get(metricId)?.items ?: emptyList()

    fun nextPointCursor(metricId: String): String? = pointCursorsByMetric[metricId]
}

/**
 * Defensive mapping from the wire contract to immutable UI models. Malformed individual
 * entries are dropped instead of failing the whole panel; unknown enum values collapse to
 * [OkrKrStatus.Unknown] and optional numbers are preserved verbatim, including zero.
 */
object OkrMapper {
    private val knownStatuses = OkrKrStatus.entries.filter { it != OkrKrStatus.Unknown }.associateBy { it.wire }

    private fun cleanStrings(raw: List<String>?): List<String> =
        raw?.mapNotNull { it.trim().takeIf(String::isNotEmpty) } ?: emptyList()

    private fun status(raw: String?): OkrKrStatus = knownStatuses[raw?.trim()] ?: OkrKrStatus.Unknown

    private fun optionalText(raw: String?): String? = raw?.trim()?.takeIf { it.isNotEmpty() }

    fun keyResult(wire: OkrKeyResultWire): OkrKeyResult? {
        val id = wire.id.trim()
        val title = wire.title.trim()
        if (id.isEmpty() || title.isEmpty()) return null
        return OkrKeyResult(
            id = id,
            title = title,
            scale = optionalText(wire.scale),
            status = status(wire.status),
            criteria = cleanStrings(wire.criteria),
            linkedTaskIds = cleanStrings(wire.linkedTaskIds),
        )
    }

    fun okr(wire: DirectionOkrWire?): DirectionOkrContent? {
        if (wire == null) return null
        return DirectionOkrContent(
            directionId = wire.directionId.trim(),
            enabled = wire.enabled,
            objective = wire.objective.trim(),
            guardrails = cleanStrings(wire.guardrails),
            outOfScope = cleanStrings(wire.outOfScope),
            keyResults = wire.keyResults.mapNotNull(::keyResult),
            updatedAt = optionalText(wire.updatedAt),
        )
    }

    fun note(wire: OkrProgressNoteWire): OkrProgressNote? {
        val id = wire.id.trim()
        val krId = wire.krId.trim()
        if (id.isEmpty() || krId.isEmpty()) return null
        return OkrProgressNote(
            id = id,
            krId = krId,
            text = wire.text.trim(),
            at = optionalText(wire.at),
        )
    }

    fun metric(wire: OkrMetricWire): OkrMetric? {
        val id = wire.id.trim()
        val title = wire.title.trim()
        if (id.isEmpty() || title.isEmpty()) return null
        return OkrMetric(
            id = id,
            title = title,
            unit = optionalText(wire.unit),
            baseline = wire.baseline?.takeIf { it.isFinite() },
            target = wire.target?.takeIf { it.isFinite() },
        )
    }

    fun point(wire: OkrMetricPointWire): OkrMetricPoint? {
        val id = wire.id.trim()
        val metricId = wire.metricId.trim()
        if (id.isEmpty() || metricId.isEmpty() || !wire.value.isFinite()) return null
        return OkrMetricPoint(
            id = id,
            metricId = metricId,
            value = wire.value,
            at = optionalText(wire.at),
            order = wire.order?.takeIf { it >= 0L },
            note = optionalText(wire.note),
        )
    }

    fun table(wire: OkrMetricTableWire?): OkrMetricTable? {
        if (wire == null) return null
        // Preserve column positions, including empty cells/headings: dropping blanks would shift
        // later values under the wrong heading. Only non-array rows are discarded.
        val columns = wire.columns.map { it.trim() }
        val rows = wire.rows
            .map { row -> row.map { it.trim() } }
            .filter { it.isNotEmpty() }
        if (columns.isEmpty() && rows.isEmpty()) return null
        return OkrMetricTable(
            title = optionalText(wire.title),
            columns = columns,
            rows = rows,
        )
    }

    fun metrics(wire: DirectionMetricsWire?): DirectionMetricsContent? {
        if (wire == null) return null
        return DirectionMetricsContent(
            directionId = wire.directionId.trim(),
            enabled = wire.enabled,
            metrics = wire.metrics.mapNotNull(::metric),
            table = table(wire.table),
            updatedAt = optionalText(wire.updatedAt),
        )
    }

    fun snapshot(wire: DirectionOkrSnapshotWire, fallbackDirectionId: String = ""): DirectionOkrSnapshot {
        val directionId = wire.directionId.trim().ifEmpty { fallbackDirectionId.trim() }
        val notes = wire.notes.mapNotNull { (krId, page) ->
            val key = krId.trim()
            if (key.isEmpty()) return@mapNotNull null
            val items = page.items.mapNotNull(::note)
            key to OkrNotePage(items, optionalText(page.nextCursor))
        }.toMap()
        val points = wire.points.mapNotNull { (metricId, page) ->
            val key = metricId.trim()
            if (key.isEmpty()) return@mapNotNull null
            val items = page.items.mapNotNull(::point)
            key to OkrPointPage(items, optionalText(page.nextCursor))
        }.toMap()
        return DirectionOkrSnapshot(
            directionId = directionId,
            okr = okr(wire.okr),
            notes = notes,
            metrics = metrics(wire.metrics),
            points = points,
            legacyChanged = wire.legacyChanged,
        )
    }

    fun overviewKeyResult(wire: OkrOverviewKeyResultWire): OkrOverviewKeyResult? {
        val id = wire.id.trim()
        val title = wire.title.trim()
        if (id.isEmpty() || title.isEmpty()) return null
        return OkrOverviewKeyResult(
            id = id,
            title = title,
            scale = optionalText(wire.scale),
            status = status(wire.status),
        )
    }

    fun overviewItem(wire: OkrOverviewItemWire): OkrOverviewItem? {
        val directionId = wire.directionId.trim()
        if (directionId.isEmpty()) return null
        return OkrOverviewItem(
            directionId = directionId,
            directionName = wire.directionName.trim().ifEmpty { directionId },
            objective = wire.objective.trim(),
            keyResults = wire.keyResults.mapNotNull(::overviewKeyResult),
            updatedAt = optionalText(wire.updatedAt),
            legacyChanged = wire.legacyChanged,
        )
    }

    fun overview(wire: OkrOverviewResponseWire): List<OkrOverviewItem> =
        wire.items.mapNotNull(::overviewItem)
}

/** Pagination merge helpers: pages arrive newest-first; duplicates by id keep the first occurrence. */
object OkrPageMerge {
    fun mergeNotes(existing: List<OkrProgressNote>, incoming: List<OkrProgressNote>): List<OkrProgressNote> {
        if (incoming.isEmpty()) return existing
        val seen = HashSet<String>(existing.size + incoming.size)
        val out = ArrayList<OkrProgressNote>(existing.size + incoming.size)
        for (note in existing) {
            if (seen.add(note.id)) out += note
        }
        for (note in incoming) {
            if (note.id.isNotEmpty() && seen.add(note.id)) out += note
        }
        return out
    }

    fun mergePoints(existing: List<OkrMetricPoint>, incoming: List<OkrMetricPoint>): List<OkrMetricPoint> {
        if (incoming.isEmpty()) return existing
        val seen = HashSet<String>(existing.size + incoming.size)
        val out = ArrayList<OkrMetricPoint>(existing.size + incoming.size)
        for (point in existing) {
            if (seen.add(point.id)) out += point
        }
        for (point in incoming) {
            if (point.id.isNotEmpty() && seen.add(point.id)) out += point
        }
        return out
    }
}

/** Display formatting that never treats a real `0` as a missing value. */
object OkrFormat {
    const val UNAVAILABLE_VALUE: String = "—"

    fun number(value: Double, locale: Locale = Locale.getDefault()): String {
        if (!value.isFinite()) return UNAVAILABLE_VALUE
        val absVal = abs(value)
        val isWhole = abs(value - floor(value)) < 1e-9
        val maxFractionDigits = when {
            absVal >= 100.0 || isWhole -> 0
            absVal >= 10.0 -> 1
            else -> 2
        }
        return NumberFormat.getNumberInstance(locale).apply {
            maximumFractionDigits = maxFractionDigits
            minimumFractionDigits = 0
        }.format(value)
    }

    fun value(value: Double?, unit: String?, locale: Locale = Locale.getDefault()): String {
        if (value == null || !value.isFinite()) return UNAVAILABLE_VALUE
        val formatted = number(value, locale)
        val cleanUnit = unit?.trim().orEmpty()
        return when {
            cleanUnit.isEmpty() -> formatted
            cleanUnit == "%" -> "$formatted%"
            else -> "$formatted $cleanUnit"
        }
    }

    private val dateTimeFormatter = DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm")

    /**
     * Formats an RFC3339 instant in the device time zone. UTC clock digits are never copied
     * verbatim; the calendar date rolls over with the zone (DESIGN_SYSTEM 5.8). Values without
     * an offset or that cannot be parsed fall back to their leading date/time digits.
     */
    fun timestamp(raw: String?, zone: ZoneId = ZoneId.systemDefault()): String? {
        val clean = raw?.trim().orEmpty()
        if (clean.length < 10) return null
        val instant = parseInstant(clean) ?: return legacyTimestamp(clean)
        return dateTimeFormatter.withZone(zone).format(instant)
    }

    private fun parseInstant(raw: String): Instant? = try {
        OffsetDateTime.parse(raw).toInstant()
    } catch (_: DateTimeParseException) {
        try {
            Instant.parse(raw)
        } catch (_: DateTimeParseException) {
            null
        }
    }

    private fun legacyTimestamp(clean: String): String? {
        val date = clean.substring(0, 10)
        if (date.length != 10 || date[4] != '-' || date[7] != '-') return null
        return if (clean.length >= 16 && (clean[10] == 'T' || clean[10] == ' ')) {
            "$date ${clean.substring(11, 16)}"
        } else {
            date
        }
    }
}
