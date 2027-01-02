package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.doubleOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class GraphLayoutMinutesWaitPromptCacheBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/graph_layout_minutes_wait_prompt_cache_manifest.json")

    private fun cases(kind: String, path: String, count: Int): List<JsonObject> {
        assertEquals(setOf("graph_layout", "minutes_wait", "prompt_cache"), manifest.keys)
        val doc = read(path)
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        val rows = doc.getValue("cases").jsonArray.map { it.jsonObject }
        val names = rows.map { it.getValue("name") }
        assertEquals(count, rows.size)
        assertEquals(count, names.distinct().size)
        assertEquals(names, manifest.getValue(kind))
        assertNotEquals(names.reversed(), manifest.getValue(kind))
        return rows
    }

    // JsonPrimitive distinguishes 2 and 2.0. Accept only numeric values within the slot tolerance,
    // preserving object membership, array order, literal nulls and every string (including numeric ids).
    private fun compare(path: String, expected: JsonElement, actual: JsonElement) {
        when (expected) {
            is JsonObject -> {
                assertEquals(path, expected.keys, actual.jsonObject.keys)
                expected.forEach { (key, value) -> compare("$path.$key", value, actual.jsonObject.getValue(key)) }
            }
            is JsonArray -> {
                assertEquals(path, expected.size, actual.jsonArray.size)
                expected.forEachIndexed { i, value -> compare("$path[$i]", value, actual.jsonArray[i]) }
            }
            is JsonPrimitive -> {
                val number = expected.doubleOrNull.takeUnless { expected.isString }
                if (number == null) {
                    assertEquals(path, expected, actual)
                } else {
                    assertTrue(path, !actual.jsonPrimitive.isString)
                    assertEquals(path, number, requireNotNull(actual.jsonPrimitive.doubleOrNull), 1e-9)
                }
            }
        }
    }

    private fun checkResult(name: String, raw: String, expected: JsonElement): JsonObject {
        assertTrue(name, raw.isNotEmpty())
        val actual = Json.parseToJsonElement(raw).jsonObject
        compare(name, expected, actual)
        return actual
    }

    @Test fun everyVisibleNodeEdgeAndFrameMatchesInSlotCoordinates() {
        for (row in cases("graph_layout", "spec/fixtures/graph-layout/cases.json", 19)) {
            val input = row.getValue("graph").toString()
            checkResult(row.getValue("name").jsonPrimitive.content, NativeBridge.projectGraphLayout(input), row.getValue("expected"))
        }
    }

    @Test fun publicationAndDisplayedMinutesAreSeparateReplays() {
        var published = 0
        for (row in cases("minutes_wait", "spec/fixtures/minutes-wait/cases.json", 17)) {
            val name = row.getValue("name").jsonPrimitive.content
            val input = buildJsonObject {
                for (key in listOf("transcription", "minutes_state", "has_minutes")) put(key, row.getValue(key))
            }
            val expected = row.getValue("expected")
            checkResult(name, NativeBridge.projectMinutesWait(input.toString()), expected)
            row["hub"]?.let { hub ->
                val request = buildJsonObject { put("hub", hub) }
                val want = JsonObject(row.getValue("transcription").jsonObject - "gaps")
                val view = checkResult("$name/hub", NativeBridge.projectMinutesWait(request.toString()), want)
                val withView = JsonObject(input + ("transcription" to view))
                checkResult("$name/roundtrip", NativeBridge.projectMinutesWait(withView.toString()), expected)
                published++
            }
        }
        assertEquals(10, published)
        assertEquals("null", NativeBridge.projectMinutesWait("""{"hub":{"mode":""}}"""))
    }

    @Test fun aMissingRateIsAnExplicitNullNotAJniFailure() {
        var unpriced = 0
        for (row in cases("prompt_cache", "spec/fixtures/prompt-cache/cases.json", 6)) {
            val raw = NativeBridge.projectPromptCache(row.getValue("input").toString())
            val got = checkResult(row.getValue("name").jsonPrimitive.content, raw, row.getValue("expected"))
            if (got.getValue("extra_usd") == JsonNull) unpriced++
        }
        assertEquals(2, unpriced)
    }

    @Test fun checkJniFailuresAreNonNullEmptyStringsAndTheNextCallStillWorks() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        for ((method, valid) in listOf(
            "projectGraphLayout" to """{"nodes":[{"id":"🌱"}]}""",
            "projectMinutesWait" to """{"minutes_state":"🌱","has_minutes":false}""",
            "projectPromptCache" to """{"prompt_cache":{"ttl":"🌱","expires_at":"2027-01-01T00:00:00Z","rewrite_tokens":1},"now":"2027-01-01T00:00:00Z"}""",
        )) {
            val bridge = NativeBridge::class.java.getDeclaredMethod(method, String::class.java)
            for (bad in listOf(null, "", "[", "{}", "[]", "null", "$valid{}", valid.replace("🌱", "\uD800"))) {
                assertEquals(method, "", bridge.invoke(null, bad))
            }
            val result = bridge.invoke(null, valid) as String
            assertTrue(method, Json.parseToJsonElement(result).jsonObject.isNotEmpty())
        }
    }
}
