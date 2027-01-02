package persona.feature.chat

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.doubleOrNull
import kotlin.math.abs
import kotlin.math.roundToInt

/** The "Today" card shows at most this many failed items and counts the rest (matching Web SECTION_ROWS = 3). */
internal const val TODAY_FAILED_MAX = 3

internal enum class TodayFailureKind { Task, Routine, Skipped }

internal data class TodayFailedEntry(
    val id: String,
    val title: String,
    val kind: String,
    val at: String?,
    val why: String?,
    val skipped: Boolean,
) {
    val failureKind: TodayFailureKind
        get() = when {
            skipped -> TodayFailureKind.Skipped
            kind == "routine" -> TodayFailureKind.Routine
            else -> TodayFailureKind.Task
        }

    val isTask: Boolean get() = kind == "task" && id.isNotBlank()
}

internal data class TodayFailedSummary(
    val shown: List<TodayFailedEntry>,
    val total: Int,
) {
    val more: Int get() = (total - shown.size).coerceAtLeast(0)
    val isEmpty: Boolean get() = total == 0 && shown.isEmpty()
}

/** Parse the `failed` and `failed_total` fields of a `today` feed item without discarding older or partial payloads. */
internal fun parseTodayFailed(body: JsonObject): TodayFailedSummary {
    val entries = (body["failed"] as? JsonArray).orEmpty().mapNotNull { element ->
        val obj = element as? JsonObject ?: return@mapNotNull null
        val id = (obj["id"] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull?.trim().orEmpty()
        val title = (obj["title"] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull?.trim().orEmpty()
        if (id.isEmpty() && title.isEmpty()) return@mapNotNull null
        val kind = (obj["kind"] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull?.trim().orEmpty()
        val at = (obj["at"] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
        val why = (obj["why"] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
        val skipped = (obj["skipped"] as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull == true
        TodayFailedEntry(id = id, title = title, kind = kind, at = at, why = why, skipped = skipped)
    }
    val rawTotal = (body["failed_total"] as? JsonPrimitive)
        ?.takeIf { !it.isString }
        ?.doubleOrNull
        ?.takeIf { it.isFinite() && it >= 0.0 && abs(it) < 1e12 }
        ?.roundToInt()
        ?: 0
    val total = maxOf(rawTotal, entries.size)
    return TodayFailedSummary(shown = entries.take(TODAY_FAILED_MAX), total = total)
}
