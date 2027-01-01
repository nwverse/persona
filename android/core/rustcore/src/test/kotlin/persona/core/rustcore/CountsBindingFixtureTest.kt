package persona.core.rustcore

import java.io.File
import java.util.IdentityHashMap
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.long
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.CountsWireJson
import persona.core.contracts.TokenFormat
import persona.core.contracts.generated.CountsView
import persona.core.contracts.generated.CountsViewTotals
import persona.core.contracts.parseCountsView
import persona.core.domain.counts.CountsViewEvent
import persona.core.domain.counts.reduceCountsViews
import persona.core.domain.counts.sumKeptCountsTotals

class CountsBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(file: File) = Json.parseToJsonElement(file.readText()).jsonObject
    private val manifest = read(root.resolve("native/app-core/tests/counts_manifest.json"))
    private fun cases(domain: String, path: String, size: Int): List<JsonObject> {
        val doc = read(root.resolve(path))
        val rows = doc.getValue("cases").jsonArray.map { it.jsonObject }
        assertEquals(JsonPrimitive(1), doc["version"])
        assertEquals(size, rows.size)
        val names = rows.map { it.getValue("name") }
        assertEquals(size, names.toSet().size)
        assertEquals(manifest.getValue(domain).jsonArray, names)
        return rows
    }

    private fun JsonObject.text(key: String) = getValue(key).jsonPrimitive.content
    private fun kotlinViews(input: JsonObject): JsonObject {
        // The generated decoder ignores future IDs. Preserve the exact payload of the object
        // chosen by the real reducer even when two different inputs decode to equal Kotlin values.
        val payloads = IdentityHashMap<CountsView, JsonObject>()
        fun decode(raw: JsonElement) = requireNotNull(parseCountsView(raw)).also { payloads[it] = raw.jsonObject }
        val before = mutableMapOf<String, MutableMap<String, CountsView>>()
        for (entry in input.getValue("given").jsonObject.getValue("kept").jsonArray) {
            val row = entry.jsonObject
            before.getOrPut(row.text("hub")) { mutableMapOf() }[row.text("manager")] = decode(row.getValue("view"))
        }
        val change = input.getValue("when").jsonObject
        val hub = change.text("hub")
        val event = when (val name = change.text("event")) {
            "arrived" -> when (val view = change.getValue("view")) {
                JsonNull -> CountsViewEvent.ArrivedEmpty(hub, change.text("manager"))
                else -> CountsViewEvent.Arrived(hub, change.text("manager"), decode(view))
            }
            "arrivedEmpty" -> CountsViewEvent.ArrivedEmpty(hub, change.text("manager"))
            "wentOffline" -> CountsViewEvent.WentOffline(hub, change.text("manager"))
            "restarted" -> CountsViewEvent.Restarted(hub)
            "leftRoster" -> CountsViewEvent.LeftRoster(hub, change.text("manager"))
            "unavailable" -> CountsViewEvent.Unavailable(hub, change.text("manager"))
            "unsupported" -> CountsViewEvent.Unsupported(hub)
            "signedOut" -> CountsViewEvent.SignedOut(hub)
            else -> error("Unexpected event: $name")
        }
        val kept = reduceCountsViews(before, event)
        val allTotals = mutableMapOf<String, Long>()
        val rows = kept.toSortedMap().flatMap { (key, managers) ->
            managers.toSortedMap().map { (id, view) ->
                val raw = payloads.getValue(view)
                for ((metric, value) in raw.getValue("counts").jsonObject) {
                    val n = value.jsonObject.getValue("n").jsonPrimitive.long
                    allTotals[metric] = allTotals.getOrDefault(metric, 0L) + n
                }
                buildJsonObject {
                    put("hub", key)
                    put("manager", id)
                    put("view", raw)
                }
            }
        }
        val totals = JsonObject(allTotals.mapValues { JsonPrimitive(it.value) })
        val known = CountsWireJson.decodeFromJsonElement(CountsViewTotals.serializer(), totals)
        assertEquals(known, sumKeptCountsTotals(kept))
        return buildJsonObject {
            put("kept", JsonArray(rows))
            put("totals", totals)
        }
    }

    private fun views(input: JsonObject): JsonElement {
        val result = Json.parseToJsonElement(NativeBridge.projectCountsViews(input.toString()))
        assertEquals(input.toString(), kotlinViews(input), result)
        return result
    }

    private fun label(tokens: Long): JsonElement {
        val result = Json.parseToJsonElement(NativeBridge.projectTokenCount("""{"tokens":$tokens}"""))
        assertEquals("$tokens", buildJsonObject { put("text", TokenFormat.count(tokens)) }, result)
        return result
    }

    @Test fun allViewsAndLabelsMatchBothTheManifestAndKotlin() {
        for (c in cases("counts_views", "spec/fixtures/counts/views.json", 14)) {
            val input = buildJsonObject {
                put("given", c.getValue("given"))
                put("when", c.getValue("when"))
            }
            assertEquals(c.text("name"), c.getValue("then"), views(input))
        }
        for (c in cases("token_count", "spec/fixtures/token-count/cases.json", 26)) {
            val n = c.getValue("input").jsonObject.getValue("tokens").jsonPrimitive.long
            assertEquals(c.text("name"), c.getValue("expected"), label(n))
        }
        println("JNI and Kotlin: 14 kept views, 26 labels")
        System.getProperty("persona.counts.trace")?.let { path ->
            val trace = read(File(path))
            val snapshots = trace.getValue("views").jsonArray
            val tokens = trace.getValue("tokens").jsonArray
            assertEquals(14 + 800 + 13 + 32, snapshots.size)
            assertEquals(26 + 320, tokens.size)
            snapshots.forEach { views(it.jsonObject) }
            tokens.forEach { label(it.jsonPrimitive.long) }
            println("JNI and Kotlin differential: ${snapshots.size} transitions, ${tokens.size} labels")
        }
    }

    @Test fun signedLimitsAndDecimalTiesReachTheNativeFormatterIntact() {
        for (n in listOf(Long.MIN_VALUE, Long.MAX_VALUE, 9_214_999_999_999_999_999L, -1005L, 9995L, 0L)) label(n)
        assertEquals("""{"text":"1K"}""", NativeBridge.projectTokenCount("""{"tokens":1005,"rounding":"binary64"}"""))
    }

    @Test fun aDuplicateRevisionKeepsTheOriginalOpenPayload() {
        val view = """{"epoch":"e","rev":0,"as_of":0,"build":"","counts":{"future":{"n":0,"extra":[1]}}}"""
        val row = """{"hub":"a","manager":"m","view":$view}"""
        val change = """{"event":"arrived","hub":"a","manager":"m","view":${view.replace("[1]", "[2]")}}"""
        val input = Json.parseToJsonElement("""{"given":{"kept":[$row]},"when":$change}""").jsonObject
        assertEquals(Json.parseToJsonElement("""{"kept":[$row],"totals":{"future":0}}"""), views(input))
    }

    @Test fun malformedRequestsReturnOnlyTheFailureSentinel() {
        for (bad in listOf("", "not JSON", "{}", "null", "[]")) {
            assertEquals("", NativeBridge.projectCountsViews(bad))
            assertEquals("", NativeBridge.projectTokenCount(bad))
        }
        for (bad in listOf("""{"event":"future","hub":"h"}""", """{"event":"arrived","hub":"h","manager":"m"}""",
            """{"event":"restarted","hub":"h","hub":"other"}""", """{"event":"leftRoster","hub":"h"}""")) {
            assertEquals("", NativeBridge.projectCountsViews("""{"given":{"kept":[]},"when":$bad}"""))
        }
        for (bad in listOf("[1]", """{"tokens":"1"}""", """{"tokens":1.5}""", """{"tokens":9223372036854775808}""",
            """{"tokens":1,"tokens":2}""", """{"tokens":1,"text":"x"}""")) {
            assertTrue(bad, NativeBridge.projectTokenCount(bad).isEmpty())
        }
    }
}
