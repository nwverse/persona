package persona.core.data

import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import persona.core.rustcore.RustCoreProjections

/** The readers supply the selected unit and count, not translated strings. Seconds denotes "just now";
 * chat has a month/day form (no unit) and yesterday, while the Agents list counts elapsed days. */
internal class ShadowTimeRuleAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::timeRule,
) {
    fun observe(reader: ProjectionKind, time: Instant, now: Instant, zone: ZoneId, unit: TimeUnit?, count: Long) =
        worker.submit(reader, 1) {
            if (!supported(time) || !supported(now)) return@submit ProjectionRule.Unsupported
            val day = time.atZone(zone).toLocalDate()
            val today = now.atZone(zone).toLocalDate()
            if (day.year !in 1..9999 || today.year !in 1..9999) return@submit ProjectionRule.Unsupported
            val request = buildJsonObject {
                put("at", time.toString())
                put("now", now.toString())
                put("calendar", buildJsonObject {
                    put("source", "local")
                    put("at", day.parts())
                    put("now", today.parts())
                })
            }
            projectSnapshot(request, project, strict = true) { reply ->
                val result = reply.jsonObject
                when (val form = result.getValue("form").strictText()) {
                    "just_now" -> {
                        check(result.size == 1)
                        if (unit == TimeUnit.SECONDS) ProjectionRule.Match else ProjectionRule.TimeForm
                    }
                    "minutes", "hours" -> {
                        val minutes = form == "minutes"
                        val n = result.getValue("count").jsonPrimitive.int
                        check(result.size == 2 && result["count"] == JsonPrimitive(n) && n in 1..(if (minutes) 59 else 23))
                        when {
                            unit != (if (minutes) TimeUnit.MINUTES else TimeUnit.HOURS) -> ProjectionRule.TimeForm
                            n.toLong() != count -> ProjectionRule.TimeCount
                            else -> ProjectionRule.Match
                        }
                    }
                    "date" -> {
                        val date = LocalDate.parse(result.getValue("date").strictText())
                        val year = result.getValue("shows_year")
                        check(result.size == 3 && (year == JsonPrimitive(true) || year == JsonPrimitive(false)))
                        when {
                            unit != null -> ProjectionRule.TimeForm
                            date != day || year != JsonPrimitive(false) -> ProjectionRule.TimeCalendar
                            else -> ProjectionRule.Match
                        }
                    }
                    else -> ProjectionRule.Failure
                }
            }
        }

    private fun supported(value: Instant) = value.epochSecond in -62_135_596_800L..253_402_300_799L
    private fun LocalDate.parts() = buildJsonArray {
        add(JsonPrimitive(year))
        add(JsonPrimitive(monthValue))
        add(JsonPrimitive(dayOfMonth))
    }
}
