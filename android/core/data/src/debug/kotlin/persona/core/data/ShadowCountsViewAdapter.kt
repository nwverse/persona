package persona.core.data

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import persona.core.contracts.CountsViewFeature
import persona.core.contracts.CountsWireJson
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.generated.CountsView
import persona.core.contracts.generated.CountsViewTotals
import persona.core.contracts.parseCountsView
import persona.core.domain.counts.CanonicalCountId
import persona.core.domain.counts.CountsViewEvent
import persona.core.domain.counts.countOf
import persona.core.domain.counts.KeptCountsViews
import persona.core.domain.counts.reduceCountsViews
import persona.core.domain.counts.sumKeptCountsTotals
import persona.core.rustcore.RustCoreProjections

/** One immutable before/event/after triple per job. Even a retained view (null or stale arrival) is a decision. */
internal class ShadowCountsViewAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::countsViews,
) {
    fun observe(before: KeptCountsViews, event: CountsViewEvent, after: KeptCountsViews) =
        worker.submit(ProjectionKind.CountsViews, { sourceCount(before) + 1 }) { compare(before, event, after) }

    private fun sourceCount(views: KeptCountsViews): Int {
        if (views.size > MAX_SOURCES) return MAX_PROJECTION_RECORDS + 1
        return views.values.sumOf { it.size.toLong() }.coerceAtMost(MAX_PROJECTION_RECORDS.toLong()).toInt()
    }

    // Only removed managers produce events. Retain the published maps, not a caller-owned roster
    // or feature set. Reconciliation itself runs on the repository thread, never on this worker.
    fun roster(before: KeptCountsViews, hub: String, features: Set<String>, roster: ManagerRoster, after: KeptCountsViews) {
        if (before === after) return
        if (roster.managers.size > MAX_SOURCES || before[hub].orEmpty().size > 16) {
            worker.submit(ProjectionKind.CountsRoster, { sourceCount(before) }) { ProjectionRule.Unsupported }
            return
        }
        val capable = CountsViewFeature in features
        val managers = roster.managers.toList()
        worker.submit(ProjectionKind.CountsRoster, { sourceCount(before) }) {
            val changes = mutableListOf<CountsViewEvent>()
            for (id in before[hub].orEmpty().keys) {
                val manager = managers.firstOrNull { it.id == id && !it.isInstalling }
                if (manager == null) changes.add(CountsViewEvent.LeftRoster(hub, id))
                else if (capable && manager.online && manager.countsView != true) changes.add(CountsViewEvent.Unavailable(hub, id))
            }
            var current = before
            var rule = ProjectionRule.Match
            for (event in changes) {
                val next = reduceCountsViews(current, event)
                if (rule == ProjectionRule.Match) rule = compare(current, event, next)
                current = next
            }
            when {
                current != after -> ProjectionRule.KeptViews
                changes.isEmpty() -> ProjectionRule.Unsupported
                else -> rule
            }
        }
    }

    private fun compare(before: KeptCountsViews, event: CountsViewEvent, after: KeptCountsViews): ProjectionRule {
        val kept = rows(before) ?: return ProjectionRule.Unsupported
        val expected = rows(after) ?: return ProjectionRule.Unsupported
        val delivery = delivery(event) ?: return ProjectionRule.Unsupported
        // The application sums Int fields. A valid u64 reply beyond that range isn't a JNI failure.
        for (id in CanonicalCountId.entries) {
            if (after.values.sumOf { managers -> managers.values.sumOf { (it.countOf(id) ?: 0).toLong() } } > Int.MAX_VALUE) {
                return ProjectionRule.Unsupported
            }
        }
        val request = buildJsonObject {
            put("given", buildJsonObject { put("kept", kept) })
            put("when", delivery)
        }
        return projectSnapshot(request, project, strict = true) { reply ->
            val result = reply.jsonObject
            check(result.keys == setOf("kept", "totals"))
            val actual = result.getValue("kept").jsonArray
            val sums = result.getValue("totals").jsonObject
            check(actual.size <= MAX_SOURCES && sums.values.all { value ->
                !value.jsonPrimitive.isString && (value.jsonPrimitive.intOrNull ?: -1) >= 0
            })
            val totals = CountsWireJson.decodeFromJsonElement(CountsViewTotals.serializer(), sums)
            check(sums == encodeTotals(totals))
            val seen = mutableSetOf<Pair<String, String>>()
            for (element in actual) {
                val row = element.jsonObject
                check(row.keys == setOf("hub", "manager", "view"))
                check(seen.add(row.source("hub") to row.source("manager")))
                val raw = row.getValue("view")
                check(raw == encode(checkNotNull(parseCountsView(raw))))
            }
            when {
                actual != expected -> ProjectionRule.KeptViews
                sums != encodeTotals(sumKeptCountsTotals(after)) -> ProjectionRule.CountTotals
                else -> ProjectionRule.Match
            }
        }
    }

    private fun JsonObject.source(key: String): String = getValue(key).jsonPrimitive.let {
        check(it.isString && it.content.isNotBlank())
        it.content
    }

    private fun encode(view: CountsView) = CountsWireJson.encodeToJsonElement(CountsView.serializer(), view)
    private fun encodeTotals(value: CountsViewTotals) = CountsWireJson.encodeToJsonElement(CountsViewTotals.serializer(), value)

    private fun view(value: CountsView): JsonElement? {
        val raw = encode(value)
        return raw.takeIf { it.toString().encodeToByteArray().size <= 16 * 1024 && parseCountsView(it) == value }
    }

    // Keep source IDs in the common UTF-8/UTF-16 ordering range; bound the array before encoding it.
    private fun rows(views: KeptCountsViews): JsonArray? {
        if (views.size > MAX_SOURCES || views.values.sumOf { it.size.toLong() } > MAX_SOURCES) return null
        val result = mutableListOf<JsonElement>()
        for ((hub, managers) in views.toSortedMap()) {
            if (!valid(hub) || managers.isEmpty()) return null
            for ((manager, value) in managers.toSortedMap()) {
                if (!valid(manager)) return null
                val raw = view(value) ?: return null
                result.add(buildJsonObject { put("hub", hub); put("manager", manager); put("view", raw) })
            }
        }
        return JsonArray(result)
    }

    private fun valid(id: String) = id.length <= 512 && id.isNotBlank() && id.none(Char::isSurrogate)

    private fun delivery(event: CountsViewEvent): JsonObject? {
        if (!valid(event.hub)) return null
        fun change(name: String, manager: String? = null, view: JsonElement? = null): JsonObject? {
            if (manager != null && !valid(manager)) return null
            return buildJsonObject {
                put("event", name)
                put("hub", event.hub)
                if (manager != null) put("manager", manager)
                if (view != null) put("view", view)
            }
        }
        return when (event) {
            is CountsViewEvent.Arrived -> change("arrived", event.manager, view(event.view) ?: return null)
            is CountsViewEvent.ArrivedEmpty -> change("arrivedEmpty", event.manager)
            is CountsViewEvent.WentOffline -> change("wentOffline", event.manager)
            is CountsViewEvent.LeftRoster -> change("leftRoster", event.manager)
            is CountsViewEvent.Unavailable -> change("unavailable", event.manager)
            is CountsViewEvent.Restarted -> change("restarted")
            is CountsViewEvent.SignedOut -> change("signedOut")
            is CountsViewEvent.Unsupported -> change("unsupported")
        }
    }

    private companion object { const val MAX_SOURCES = 128 }
}
