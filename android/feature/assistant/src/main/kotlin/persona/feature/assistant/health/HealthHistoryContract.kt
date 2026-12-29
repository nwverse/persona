package persona.feature.assistant.health

import java.io.InputStream
import java.io.OutputStream
import java.net.URLEncoder
import java.nio.charset.StandardCharsets
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.doubleOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.longOrNull
import persona.core.hub.ManagerHeader

/** Maximum page size accepted by `server/internal/healthhost/history/history.go`. */
const val MAX_HEALTH_HISTORY_LIMIT = 1000

/** Default page size for incremental read-only browsing. */
const val DEFAULT_HEALTH_HISTORY_LIMIT = 50

/** Maximum sample types accepted by `server/internal/healthhost/history/history.go`. */
const val MAX_HEALTH_HISTORY_SAMPLE_TYPES = 200

/** Permanent host-owned Health read-only history datasets (`/api/v1/assistant/health/history/<dataset>`). */
enum class HealthHistoryDataset(val slug: String) {
    Intake("intake"),
    Strength("strength"),
    Samples("samples"),
}

sealed interface HealthHistoryRow {
    val seq: Long
    val stableKey: String
}

/** Mirrors `assistantwire.HealthIntakeRow`. */
data class HealthIntakeHistoryRow(
    val id: String,
    val kind: String,
    val amount: Double,
    val at: String,
    val note: String,
    override val seq: Long,
    val createdAt: String,
    val deletedAt: String? = null,
) : HealthHistoryRow {
    override val stableKey: String get() = "$seq:$id"
}

/** Mirrors `assistantwire.HealthStrengthHistoryRow`. */
data class HealthStrengthHistoryRow(
    val id: String,
    val exercise: String,
    val exerciseName: String,
    val weight: Double,
    val reps: Int,
    val warmup: Boolean,
    val at: String,
    val workoutId: String? = null,
    val draftId: String? = null,
    val workoutStart: String? = null,
    val workoutEnd: String? = null,
    override val seq: Long,
    val createdAt: String,
    val deletedAt: String? = null,
) : HealthHistoryRow {
    override val stableKey: String get() = "$seq:$id"
}

/** Mirrors `assistantwire.HealthArchiveAssociation`. */
data class HealthArchiveAssociationRow(
    val uuid: String,
    val type: String,
)

/** Mirrors `assistantwire.HealthArchiveSample`. */
data class HealthArchiveSampleHistoryRow(
    override val seq: Long,
    val op: String,
    val uuid: String,
    val revision: Int,
    val type: String,
    val kind: String? = null,
    val start: String? = null,
    val end: String? = null,
    val tz: String? = null,
    val tzSource: String? = null,
    val value: Double? = null,
    val valueLabel: String? = null,
    val unit: String = "",
    val sourceBundleId: String = "",
    val sourceName: String = "",
    val sourceVersion: String = "",
    val associations: List<HealthArchiveAssociationRow> = emptyList(),
    val stream: String? = null,
    val generation: Int = 0,
    val receivedAt: String? = null,
    val deletedAt: String? = null,
    val reason: String? = null,
) : HealthHistoryRow {
    override val stableKey: String get() = "$seq:$uuid"
}

/** Mirrors `server/internal/healthhost/history/history.go` `pageBody[T]`. */
data class HealthHistoryPage<out T : HealthHistoryRow>(
    val changes: List<T>,
    val next: String,
    val hasMore: Boolean,
    val highWater: String? = null,
)

/** Query parameters for permanent Health read-only history reads and NDJSON exports. */
data class HealthHistoryQuery(
    /** Exclusive sequence cursor (`after >= 0`). */
    val after: String? = null,
    /** Maximum rows per page (`1..1000`). */
    val limit: Int? = null,
    /** Sample type filter for [HealthHistoryDataset.Samples] only (blank entries omitted). */
    val types: List<String> = emptyList(),
    /** Optional explicit Manager override; omitted or matching [defaultManager] targets the default Manager. */
    val manager: String? = null,
    /** Optional default Manager ID used to collapse explicit-default overrides to default-Manager routing. */
    val defaultManager: String? = null,
)

/**
 * Bounded metadata for a completed NDJSON export from `/api/v1/assistant/health/history/<dataset>/export`.
 * Full archive payloads are streamed directly to the caller's destination on `Dispatchers.IO` and are never
 * retained in UI or controller state.
 */
data class HealthHistoryExportResult(
    val dataset: HealthHistoryDataset,
    val filename: String,
    val recordCount: Int,
    val bytes: Long,
)

/** Permanent host-owned Health read-only history & export consumer contract. */
interface HealthReadOnlyHistoryApi {
    suspend fun readPage(
        dataset: HealthHistoryDataset,
        query: HealthHistoryQuery = HealthHistoryQuery(),
    ): HealthHistoryPage<HealthHistoryRow>

    /**
     * Streams `/api/v1/assistant/health/history/<dataset>/export` directly into [destination] on `Dispatchers.IO`
     * with a fixed-size buffer, returning only bounded summary metadata.
     */
    suspend fun exportNdjson(
        dataset: HealthHistoryDataset,
        query: HealthHistoryQuery = HealthHistoryQuery(),
        destination: OutputStream,
    ): HealthHistoryExportResult
}

internal object HealthHistoryContract {
    private val digitsOnly = Regex("^\\d+$")
    private val quotedFilename = Regex("filename=\"([^\"]+)\"", RegexOption.IGNORE_CASE)
    private val bareFilename = Regex("filename=([^\\s;]+)", RegexOption.IGNORE_CASE)
    private val lenientJson = Json { ignoreUnknownKeys = true; isLenient = true }

    fun normalizeCursor(after: String?): String? {
        val raw = after?.trim()?.takeIf { it.isNotEmpty() } ?: return null
        return raw.takeIf { digitsOnly.matches(it) }
    }

    fun normalizeLimit(limit: Int?): Int? = limit?.coerceIn(1, MAX_HEALTH_HISTORY_LIMIT)

    fun normalizeSampleTypes(types: List<String>): String? {
        if (types.isEmpty()) return null
        val cleaned = ArrayList<String>(minOf(types.size, MAX_HEALTH_HISTORY_SAMPLE_TYPES))
        for (raw in types) {
            if (cleaned.size >= MAX_HEALTH_HISTORY_SAMPLE_TYPES) break
            val trimmed = raw.trim()
            if (trimmed.isNotEmpty()) cleaned += trimmed
        }
        return cleaned.takeIf { it.isNotEmpty() }?.joinToString(",")
    }

    /**
     * Resolves the effective explicit Manager override, or `null` when targeting the default Manager.
     * Passing `null`, blank, or a value equal to [defaultManager] always collapses to `null` (default Manager).
     */
    fun effectiveManagerOverride(manager: String?, defaultManager: String? = null): String? {
        val cleanManager = manager?.trim().orEmpty()
        if (cleanManager.isEmpty()) return null
        val cleanDefault = defaultManager?.trim().orEmpty()
        if (cleanDefault.isNotEmpty() && cleanManager == cleanDefault) return null
        return cleanManager
    }

    /**
     * Builds strict Manager-isolation HTTP headers.
     * - Default Manager: empty map (paired with `space=health` and empty `RequestManager("")` pin so `HubHttpClient`
     *   never injects the sidebar's selected secondary assistant header).
     * - Explicit non-default Manager: `X-Persona-Manager: <manager>`.
     */
    fun managerHeaders(manager: String?, defaultManager: String? = null): Map<String, String> =
        effectiveManagerOverride(manager, defaultManager)?.let { mapOf(ManagerHeader to it) } ?: emptyMap()

    /** Builds the `/api/v1/assistant/health/history/<dataset>` path including `space=health`. */
    fun historyPath(dataset: HealthHistoryDataset, query: HealthHistoryQuery = HealthHistoryQuery()): String =
        buildPath(dataset, exportRoute = false, query = query)

    /** Builds the `/api/v1/assistant/health/history/<dataset>/export` path including `space=health`. */
    fun exportPath(dataset: HealthHistoryDataset, query: HealthHistoryQuery = HealthHistoryQuery()): String =
        buildPath(dataset, exportRoute = true, query = query)

    private fun buildPath(
        dataset: HealthHistoryDataset,
        exportRoute: Boolean,
        query: HealthHistoryQuery,
    ): String {
        val params = ArrayList<String>(4)
        // `space=health` ensures HubHttpClient treats this as a default-Manager Health route unless explicitly overridden.
        params += "space=health"
        val after = normalizeCursor(query.after)
        if (after != null && after != "0") {
            params += "after=${encodeQuery(after)}"
        }
        val limit = normalizeLimit(query.limit)
        if (limit != null) {
            params += "limit=$limit"
        }
        if (dataset == HealthHistoryDataset.Samples) {
            val types = normalizeSampleTypes(query.types)
            if (types != null) {
                params += "types=${encodeQuery(types)}"
            }
        }
        val suffix = if (exportRoute) "/export" else ""
        return "/api/v1/assistant/health/history/${dataset.slug}$suffix?${params.joinToString("&")}"
    }

    private fun encodeQuery(value: String): String =
        URLEncoder.encode(value, StandardCharsets.UTF_8.name()).replace("+", "%20")

    /** Parses a JSON page response from `/api/v1/assistant/health/history/<dataset>`. */
    fun parsePage(
        dataset: HealthHistoryDataset,
        rawJson: String,
        fallbackAfter: String? = null,
    ): HealthHistoryPage<HealthHistoryRow> {
        val root = runCatching { lenientJson.parseToJsonElement(rawJson) as? JsonObject }.getOrNull()
        val rawChanges = root?.get("changes") as? JsonArray
        val changes = ArrayList<HealthHistoryRow>(rawChanges?.size ?: 0)
        if (rawChanges != null) {
            for (element in rawChanges) {
                val obj = element as? JsonObject ?: continue
                changes += when (dataset) {
                    HealthHistoryDataset.Intake -> parseIntakeRow(obj)
                    HealthHistoryDataset.Strength -> parseStrengthRow(obj)
                    HealthHistoryDataset.Samples -> parseSampleRow(obj)
                }
            }
        }
        val next = root.string("next")?.trim()?.takeIf { it.isNotEmpty() }
            ?: normalizeCursor(fallbackAfter)
            ?: "0"
        val hasMore = root.bool("has_more")
        val highWater = root.string("high_water")?.trim()?.takeIf { it.isNotEmpty() }
        return HealthHistoryPage(changes = changes, next = next, hasMore = hasMore, highWater = highWater)
    }

    /** Default download filename for a dataset export (`health-<dataset>-history.ndjson`). */
    fun defaultExportFilename(dataset: HealthHistoryDataset): String = "health-${dataset.slug}-history.ndjson"

    /** Extracts a safe filename from `Content-Disposition`, falling back to `health-<dataset>-history.ndjson`. */
    fun parseExportFilename(contentDisposition: String?, dataset: HealthHistoryDataset): String {
        val fallback = defaultExportFilename(dataset)
        if (contentDisposition.isNullOrBlank()) return fallback
        val candidate = (quotedFilename.find(contentDisposition)?.groupValues?.getOrNull(1)
            ?: bareFilename.find(contentDisposition)?.groupValues?.getOrNull(1))
            ?.trim()
            ?: return fallback
        if (candidate.isEmpty() || candidate.length > 180 || candidate == "." || candidate == ".." ||
            '/' in candidate || '\\' in candidate || ".." in candidate ||
            candidate.any { it.code in 0x00..0x1f || it.code == 0x7f }
        ) {
            return fallback
        }
        return candidate
    }

    /** Appends subsequent page rows without duplicating previously loaded sequence keys. */
    fun appendUniqueRows(
        previous: List<HealthHistoryRow>,
        incoming: List<HealthHistoryRow>,
    ): List<HealthHistoryRow> {
        if (incoming.isEmpty()) return previous
        val seen = HashSet<String>(previous.size + incoming.size)
        val merged = ArrayList<HealthHistoryRow>(previous.size + incoming.size)
        for (row in previous) {
            if (seen.add(row.stableKey)) merged += row
        }
        for (row in incoming) {
            if (seen.add(row.stableKey)) merged += row
        }
        return merged
    }

    internal data class StreamedNdjsonStats(
        val bytes: Long,
        val recordCount: Int,
    )

    /**
     * Copies an NDJSON stream from [input] to [output] using a fixed buffer, counting total UTF-8 bytes and
     * non-blank NDJSON records in a single O(1)-memory pass without materializing the archive in heap memory.
     */
    fun copyAndCountNdjson(
        input: InputStream,
        output: OutputStream,
        bufferSize: Int = 8192,
        onChunk: () -> Unit = {},
    ): StreamedNdjsonStats {
        val buffer = ByteArray(bufferSize.coerceAtLeast(256))
        var totalBytes = 0L
        var recordCount = 0
        var lineHasContent = false
        while (true) {
            onChunk()
            val read = input.read(buffer)
            if (read < 0) break
            if (read == 0) continue
            output.write(buffer, 0, read)
            totalBytes += read
            for (i in 0 until read) {
                val b = buffer[i].toInt() and 0xFF
                if (b == '\n'.code) {
                    if (lineHasContent) {
                        recordCount++
                        lineHasContent = false
                    }
                } else if (b != '\r'.code && b != ' '.code && b != '\t'.code) {
                    lineHasContent = true
                }
            }
        }
        if (lineHasContent) {
            recordCount++
        }
        output.flush()
        return StreamedNdjsonStats(bytes = totalBytes, recordCount = recordCount)
    }

    /** Human-readable display label for a raw archive sample type slug. */
    fun formatSampleType(raw: String?): String {
        val cleaned = raw.orEmpty().replace('_', ' ').trim()
        if (cleaned.isEmpty()) return ""
        return cleaned.replaceFirstChar { if (it.isLowerCase()) it.titlecase() else it.toString() }
    }

    private fun parseIntakeRow(obj: JsonObject) = HealthIntakeHistoryRow(
        id = obj.string("id").orEmpty(),
        kind = obj.string("kind").orEmpty(),
        amount = obj.double("amount") ?: 0.0,
        at = obj.string("at").orEmpty(),
        note = obj.string("note").orEmpty(),
        seq = obj.long("seq") ?: 0L,
        createdAt = obj.string("created_at").orEmpty(),
        deletedAt = obj.string("deleted_at")?.takeIf { it.isNotEmpty() },
    )

    private fun parseStrengthRow(obj: JsonObject) = HealthStrengthHistoryRow(
        id = obj.string("id").orEmpty(),
        exercise = obj.string("exercise").orEmpty(),
        exerciseName = obj.string("exercise_name").orEmpty(),
        weight = obj.double("weight") ?: 0.0,
        reps = obj.int("reps") ?: 0,
        warmup = obj.bool("warmup"),
        at = obj.string("at").orEmpty(),
        workoutId = obj.string("workout_id")?.takeIf { it.isNotEmpty() },
        draftId = obj.string("draft_id")?.takeIf { it.isNotEmpty() },
        workoutStart = obj.string("workout_start")?.takeIf { it.isNotEmpty() },
        workoutEnd = obj.string("workout_end")?.takeIf { it.isNotEmpty() },
        seq = obj.long("seq") ?: 0L,
        createdAt = obj.string("created_at").orEmpty(),
        deletedAt = obj.string("deleted_at")?.takeIf { it.isNotEmpty() },
    )

    private fun parseSampleRow(obj: JsonObject): HealthArchiveSampleHistoryRow {
        val assoc = (obj["associations"] as? JsonArray).orEmpty().mapNotNull { item ->
            val rec = item as? JsonObject ?: return@mapNotNull null
            val uuid = rec.string("uuid").orEmpty()
            val type = rec.string("type").orEmpty()
            if (uuid.isEmpty() && type.isEmpty()) null else HealthArchiveAssociationRow(uuid = uuid, type = type)
        }
        return HealthArchiveSampleHistoryRow(
            seq = obj.long("seq") ?: 0L,
            op = obj.string("op")?.takeIf { it.isNotEmpty() } ?: "upsert",
            uuid = obj.string("uuid").orEmpty(),
            revision = obj.int("revision") ?: 0,
            type = obj.string("type").orEmpty(),
            kind = obj.string("kind")?.takeIf { it.isNotEmpty() },
            start = obj.string("start")?.takeIf { it.isNotEmpty() },
            end = obj.string("end")?.takeIf { it.isNotEmpty() },
            tz = obj.string("tz")?.takeIf { it.isNotEmpty() },
            tzSource = obj.string("tz_source")?.takeIf { it.isNotEmpty() },
            value = obj.double("value"),
            valueLabel = obj.string("value_label")?.takeIf { it.isNotEmpty() },
            unit = obj.string("unit").orEmpty(),
            sourceBundleId = obj.string("source_bundle_id").orEmpty(),
            sourceName = obj.string("source_name").orEmpty(),
            sourceVersion = obj.string("source_version").orEmpty(),
            associations = assoc,
            stream = obj.string("stream")?.takeIf { it.isNotEmpty() },
            generation = obj.int("generation") ?: 0,
            receivedAt = obj.string("received_at")?.takeIf { it.isNotEmpty() },
            deletedAt = obj.string("deleted_at")?.takeIf { it.isNotEmpty() },
            reason = obj.string("reason")?.takeIf { it.isNotEmpty() },
        )
    }

    private fun JsonObject?.string(key: String): String? =
        (this?.get(key) as? JsonPrimitive)?.takeIf { it !is JsonNull && it.isString }?.contentOrNull

    private fun JsonObject?.long(key: String): Long? =
        (this?.get(key) as? JsonPrimitive)?.takeIf { it !is JsonNull }?.longOrNull
            ?: (this?.get(key) as? JsonPrimitive)?.doubleOrNull?.takeIf { it.isFinite() }?.toLong()

    private fun JsonObject?.int(key: String): Int? =
        (this?.get(key) as? JsonPrimitive)?.takeIf { it !is JsonNull }?.intOrNull
            ?: (this?.get(key) as? JsonPrimitive)?.doubleOrNull?.takeIf { it.isFinite() }?.toInt()

    private fun JsonObject?.double(key: String): Double? =
        (this?.get(key) as? JsonPrimitive)?.takeIf { it !is JsonNull }?.doubleOrNull?.takeIf { it.isFinite() }

    private fun JsonObject?.bool(key: String): Boolean =
        (this?.get(key) as? JsonPrimitive)?.takeIf { it !is JsonNull }?.booleanOrNull == true
}
