package persona.core.contracts.api

import java.time.Duration
import java.time.Instant
import java.util.UUID
import kotlin.math.min

/**
 * Pure domain helpers for the Health space (`docs/assistant/health.md`):
 * item-order merging that preserves unknown & hidden IDs, intake input parsing,
 * goal ratios, and Health memory frontmatter parsing.
 */
object HealthDomain {
    const val WATER_MIN_ML = 1.0
    const val WATER_MAX_ML = 3000.0
    const val PROTEIN_MIN_G = 0.1
    const val PROTEIN_MAX_G = 200.0
    const val INTAKE_NOTE_MAX_BYTES = 4096
    const val MAX_REPORT_UPLOAD_BYTES = 25L * 1024L * 1024L
    const val MEMORY_INDEX = "MEMORY.md"

    const val WORKOUT_DEFAULT_TITLE = "Workout report"
    const val WORKOUT_MIN_DURATION_SECONDS = 600.0
    const val WORKOUT_MAX_SPAN_SECONDS = 7L * 24L * 3600L
    const val WORKOUT_MAX_TITLE_BYTES = 200
    const val WORKOUT_MAX_SOURCE_BYTES = 256
    const val WORKOUT_MAX_ACTIVITY_BYTES = 80
    const val WORKOUT_MAX_ELEVATION_METERS = 20000.0
    const val WORKOUT_MAX_HEART_RATE_BPM = 300.0
    const val WORKOUT_MAX_HEART_RATE_POINTS = 10080
    const val WORKOUT_MAX_SPLITS = 1000

    private val DECIMAL_ONE_PLACE = Regex("^\\d+(\\.\\d)?$")
    private val FRONTMATTER = Regex("^---\\r?\\n([\\s\\S]*?)\\r?\\n---\\r?\\n?")
    private val WORKOUT_UUID_REGEX = Regex("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

    /** Items from [state] that this client can display and that exist in the catalog, in stored order. */
    fun shownItems(
        state: HealthItemsState,
        supportedKinds: Set<HealthItemKind>,
    ): List<HealthItemId> {
        val catalogWire = state.catalog.map { it.id.wireValue }.toSet()
        return state.items.filter { it.kind in supportedKinds && it.wireValue in catalogWire }
    }

    /** Items offered by the editor, in catalog order. */
    fun offeredItems(
        state: HealthItemsState,
        supportedKinds: Set<HealthItemKind>,
    ): List<HealthItemId> = state.catalog.map { it.id }.filter { it.kind in supportedKinds }

    /**
     * Merges edited [shown] items back into [stored] while preserving every item outside [supportedKinds]
     * (including [HealthItemKind.UNKNOWN] future IDs and platform-only items such as `activity`)
     * in their exact original order and positions (mirrors Web `mergeItems`).
     */
    fun mergeItems(
        stored: List<HealthItemId>,
        shown: List<HealthItemId>,
        supportedKinds: Set<HealthItemKind>,
    ): List<HealthItemId> {
        val queue = ArrayDeque(shown.distinctBy { it.wireValue })
        val out = mutableListOf<HealthItemId>()
        var lastSupportedIndex = -1
        for (item in stored) {
            if (item.kind !in supportedKinds) {
                out += item
                continue
            }
            val fill = queue.removeFirstOrNull()
            if (fill != null) {
                out += fill
                lastSupportedIndex = out.lastIndex
            }
        }
        if (queue.isNotEmpty()) {
            out.addAll(lastSupportedIndex + 1, queue)
        }
        return out
    }

    /** Validates a typed intake amount: 1–3000 ml for water, 0.1–200 g for protein, at most one decimal place. */
    fun parseIntakeAmount(raw: String, kind: HealthIntakeKind): Double? {
        if (kind == HealthIntakeKind.UNKNOWN) return null
        val normalized = raw.trim().replace(',', '.')
        if (!DECIMAL_ONE_PLACE.matches(normalized)) return null
        val value = normalized.toDoubleOrNull() ?: return null
        val (minValue, maxValue) = when (kind) {
            HealthIntakeKind.WATER -> WATER_MIN_ML to WATER_MAX_ML
            HealthIntakeKind.PROTEIN -> PROTEIN_MIN_G to PROTEIN_MAX_G
            HealthIntakeKind.UNKNOWN -> return null
        }
        return value.takeIf { it in minValue..maxValue }
    }

    /** Goal completion ratio in `[0f, 1f]`. */
    fun goalRatio(today: Double, goal: Int): Float =
        if (goal > 0 && today > 0.0) min(1.0, today / goal.toDouble()).toFloat() else 0f

    /** Strips NUL bytes and trims surrounding whitespace from an intake note. */
    fun sanitizeIntakeNote(raw: String): String = raw.replace("\u0000", "").trim()

    /** UTF-8 byte count of a sanitized intake note (`server/internal/modules/health/health_intake.go` uses byte length). */
    fun intakeNoteByteCount(raw: String): Int = sanitizeIntakeNote(raw).toByteArray(Charsets.UTF_8).size

    /** True when [raw] contains no NUL byte and fits within [INTAKE_NOTE_MAX_BYTES] UTF-8 bytes. */
    fun isValidIntakeNote(raw: String): Boolean =
        !raw.contains('\u0000') && raw.toByteArray(Charsets.UTF_8).size <= INTAKE_NOTE_MAX_BYTES

    /**
     * Parses `GET /api/v1/assistant/memory?space=health` into displayable entries, newest first, mirroring Web
     * `memoryEntries` (web/src/lib/memory.ts) and the Android settings list: a file's server `card` wins; otherwise
     * the `MEMORY.md` index line's title takes precedence and its hook is the description fallback. The index
     * itself is not an entry.
     */
    fun parseMemoryEntries(files: List<MemoryFile>): List<HealthMemoryEntry> {
        val index = files.firstOrNull { it.name.equals(MEMORY_INDEX, ignoreCase = true) }
        val indexed = index?.let { memoryIndexLines(it.content) }.orEmpty()
        return files.filterNot { it.name.equals(MEMORY_INDEX, ignoreCase = true) }
            .sortedWith(
                compareByDescending<MemoryFile> { parseInstantOrNull(it.updatedAt.orEmpty()) ?: Instant.EPOCH }
                    .thenBy { it.name },
            )
            .map { file ->
                file.card?.let { card ->
                    HealthMemoryEntry(
                        name = file.name,
                        title = card.title,
                        detail = card.description.orEmpty(),
                        body = card.body,
                        updatedAt = file.updatedAt.orEmpty(),
                    )
                } ?: parseMemoryEntry(file.name, file.content, file.updatedAt.orEmpty(), indexed[file.name])
            }
    }

    /** The index's lines `- [title](file.md) — hook`, by file (Web `indexTitles`). */
    fun memoryIndexLines(content: String): Map<String, Pair<String, String?>> = buildMap {
        for (line in content.lines()) {
            val open = line.indexOf('[').takeIf { it >= 0 } ?: continue
            val close = line.indexOf("](", open).takeIf { it > open } ?: continue
            val paren = line.indexOf(')', close + 2).takeIf { it > close } ?: continue
            val title = line.substring(open + 1, close).trim()
            val file = line.substring(close + 2, paren).trim()
            val hook = line.substring(paren + 1).trimStart(' ', '\t', '\u2014', '\u2013', '-', ':', '\uFF1A').trim()
            if (title.isNotEmpty() && file.isNotEmpty() && !file.contains(' ')) put(file, title to hook.ifEmpty { null })
        }
    }

    fun parseMemoryEntry(
        name: String,
        content: String,
        updatedAt: String = "",
        indexed: Pair<String, String?>? = null,
    ): HealthMemoryEntry {
        var frontTitleKey: String? = null
        var frontNameKey: String? = null
        var frontDesc: String? = null
        var body = content
        val match = FRONTMATTER.find(content)
        if (match != null) {
            val header = match.groupValues[1]
            body = content.substring(match.range.last + 1).trimStart()
            for (line in header.lines()) {
                val sep = line.indexOf(':')
                if (sep <= 0) continue
                val key = line.substring(0, sep).trim().lowercase()
                val value = line.substring(sep + 1).trim().trim('"', '\'')
                if (value.isEmpty()) continue
                when (key) {
                    "title" -> if (frontTitleKey == null) frontTitleKey = value
                    "name" -> if (frontNameKey == null) frontNameKey = value
                    "description" -> if (frontDesc == null) frontDesc = value
                }
            }
        }
        // `title` wins over `name` wherever each sits, as in Web `memoryEntries` and the settings list.
        val frontTitle = frontTitleKey ?: frontNameKey
        val cleanBody = body.trim()
        val lines = cleanBody.lines().map { it.trim() }.filter { it.isNotEmpty() }
        val heading = lines.firstOrNull()?.takeIf { it.startsWith("#") }?.trimStart('#')?.trim()
        val fallbackTitle = name.substringBeforeLast('.').replace('-', ' ').replace('_', ' ').trim().ifEmpty { name }
        val title = indexed?.first ?: frontTitle ?: heading?.takeIf { it.isNotEmpty() } ?: fallbackTitle
        val detail = frontDesc ?: indexed?.second ?: lines.firstOrNull { !it.startsWith("#") }.orEmpty()
        return HealthMemoryEntry(
            name = name,
            title = title,
            detail = detail,
            body = cleanBody,
            updatedAt = updatedAt,
        )
    }

    /**
     * Normalizes a workout identifier to the strict 36-char lowercase UUID required by
     * `server/internal/assistant/workouts/workouts.go` (`workoutUUID`). Non-UUID Health Connect
     * record IDs are deterministically mapped via UUIDv3 so server-side deduplication receipts remain stable.
     */
    fun normalizeWorkoutUuid(rawId: String): String? {
        val trimmed = rawId.trim()
        if (trimmed.isEmpty()) return null
        if (WORKOUT_UUID_REGEX.matches(trimmed)) return trimmed.lowercase()
        return UUID.nameUUIDFromBytes("persona-health-workout:$trimmed".toByteArray(Charsets.UTF_8)).toString()
    }

    /** Truncates [text] cleanly on UTF-16 code-point boundaries so its UTF-8 byte length is at most [maxBytes]. */
    fun truncateUtf8(text: String, maxBytes: Int): String {
        if (maxBytes <= 0 || text.isEmpty()) return ""
        val trimmed = text.trim()
        if (trimmed.toByteArray(Charsets.UTF_8).size <= maxBytes) return trimmed
        val out = StringBuilder(trimmed.length)
        var used = 0
        var i = 0
        while (i < trimmed.length) {
            val cp = trimmed.codePointAt(i)
            val charCount = Character.charCount(cp)
            val cpBytes = when {
                cp <= 0x7F -> 1
                cp <= 0x7FF -> 2
                cp <= 0xFFFF -> 3
                else -> 4
            }
            if (used + cpBytes > maxBytes) break
            out.appendCodePoint(cp)
            used += cpBytes
            i += charCount
        }
        return out.toString()
    }

    /**
     * Mirrors `validate()` in `server/internal/assistant/workouts/workouts.go`, which stays the source of truth.
     * Returns `null` for a report the hub would reject outright: no strict-UUID-able `id`, unparsable timestamps,
     * `end <= start`, a span over 7 days, `duration` outside `[600, span + 1]`, or a missing `enabledAt` / one
     * after `start` (never rewritten here: the consent boundary is the caller's to state).
     * Otherwise it only adapts Health Connect data to the wire: the blank-title fallback, UTF-8 byte caps, and
     * dropping optional measurements the hub would refuse (elevation over 20000 m, heart rate outside
     * `(0, 300]` or `avg > max`, out-of-order HR points, splits after the first invalid one), so one bad reading
     * does not lose the whole report — as iOS sends no splits rather than no report.
     */
    fun sanitizeWorkoutUpload(report: HealthWorkoutUpload): HealthWorkoutUpload? {
        val normalizedId = normalizeWorkoutUuid(report.id) ?: return null
        val startInstant = parseInstantOrNull(report.start) ?: return null
        val endInstant = parseInstantOrNull(report.end) ?: return null
        if (!endInstant.isAfter(startInstant)) return null
        val spanSeconds = Duration.between(startInstant, endInstant).toMillis() / 1000.0
        if (spanSeconds > WORKOUT_MAX_SPAN_SECONDS.toDouble()) return null
        val duration = report.durationSeconds
        if (!duration.isFinite() || duration < WORKOUT_MIN_DURATION_SECONDS || duration > spanSeconds + 1.0) return null
        val enabledInstant = parseInstantOrNull(report.enabledAt) ?: return null
        if (startInstant.isBefore(enabledInstant)) return null

        val rawActivity = if (report.activity == HealthWorkoutActivity.UNKNOWN) {
            truncateUtf8(report.rawActivity?.takeIf(String::isNotBlank) ?: HealthWorkoutActivity.UNKNOWN.wireName, WORKOUT_MAX_ACTIVITY_BYTES)
        } else {
            null
        }
        val title = truncateUtf8(
            report.title.trim().ifEmpty { WORKOUT_DEFAULT_TITLE },
            WORKOUT_MAX_TITLE_BYTES,
        )
        val source = truncateUtf8(report.source, WORKOUT_MAX_SOURCE_BYTES)

        val distance = report.distanceMeters?.takeIf { it.isFinite() && it >= 0.0 }
        val energy = report.energyKcal?.takeIf { it.isFinite() && it >= 0.0 }
        val elevation = report.elevationGainMeters?.takeIf { it.isFinite() && it in 0.0..WORKOUT_MAX_ELEVATION_METERS }

        var hrAvg = report.heartRateAvg?.takeIf { it.isFinite() && it > 0.0 && it <= WORKOUT_MAX_HEART_RATE_BPM }
        val hrMax = report.heartRateMax?.takeIf { it.isFinite() && it > 0.0 && it <= WORKOUT_MAX_HEART_RATE_BPM }
        if (hrAvg != null && hrMax != null && hrAvg > hrMax) {
            hrAvg = null
        }

        val maxMinute = (spanSeconds / 60.0).toInt()
        val cleanHeartRate = buildList {
            var lastMinute = -1
            for (pt in report.heartRate.sortedBy { it.minute }) {
                if (size >= WORKOUT_MAX_HEART_RATE_POINTS) break
                if (pt.minute <= lastMinute || pt.minute < 0 || pt.minute > maxMinute) continue
                if (!pt.bpm.isFinite() || pt.bpm <= 0.0 || pt.bpm > WORKOUT_MAX_HEART_RATE_BPM) continue
                add(pt)
                lastMinute = pt.minute
            }
        }

        val cleanSplits = buildList {
            var totalSplitSeconds = 0.0
            for (sp in report.splits) {
                if (size >= WORKOUT_MAX_SPLITS) break
                val expectedKm = size + 1
                if (sp.km != expectedKm) break
                if (!sp.seconds.isFinite() || sp.seconds <= 0.0) break
                if (totalSplitSeconds + sp.seconds > spanSeconds + 1.0) break
                add(sp)
                totalSplitSeconds += sp.seconds
            }
        }

        return report.copy(
            id = normalizedId,
            title = title,
            rawActivity = rawActivity,
            source = source,
            start = startInstant.toString(),
            end = endInstant.toString(),
            enabledAt = enabledInstant.toString(),
            durationSeconds = duration,
            distanceMeters = distance,
            energyKcal = energy,
            elevationGainMeters = elevation,
            heartRateAvg = hrAvg,
            heartRateMax = hrMax,
            heartRate = cleanHeartRate,
            splits = cleanSplits,
        )
    }

    private fun parseInstantOrNull(raw: String): Instant? = try {
        Instant.parse(raw.trim())
    } catch (_: Exception) {
        null
    }
}
