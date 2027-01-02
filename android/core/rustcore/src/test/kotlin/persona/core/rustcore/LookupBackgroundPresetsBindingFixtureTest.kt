package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

private object NativeLookupReplay {
    init {
        System.load(checkNotNull(System.getProperty("persona.core.library")))
    }

    @JvmStatic external fun projectPeopleLookupBounds(input: String?): String
    @JvmStatic external fun projectMainChatBackground(input: String?): String
    @JvmStatic external fun projectOnboardPresets(input: String?): String
}

class LookupBackgroundPresetsBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/lookup_background_presets_manifest.json")

    private fun expand(value: JsonElement): JsonElement = when (value) {
        is JsonArray -> JsonArray(value.map(::expand))
        is JsonObject -> if ("repeat" in value) {
            val unit = value.getValue("repeat").jsonPrimitive.content
            JsonPrimitive(value.getValue("prefix").jsonPrimitive.content + unit.repeat(value.getValue("count").jsonPrimitive.int))
        } else {
            JsonObject(value.mapValues { expand(it.value) })
        }
        else -> value
    }

    private fun replay(
        rows: JsonElement,
        names: JsonElement,
        count: Int,
        project: (String?) -> String,
        request: (JsonObject) -> Pair<JsonElement, JsonElement>,
    ) {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        val cases = rows.jsonArray.map { it.jsonObject }
        assertEquals(count, cases.size)
        assertEquals(count, names.jsonArray.distinct().size)
        assertEquals(names.jsonArray, cases.map { it.getValue("name") })
        for ((i, row) in cases.withIndex()) {
            val label = names.jsonArray[i].jsonPrimitive.content
            val (input, expected) = request(row)
            val raw = input.toString()
            val result = project(raw)
            assertTrue(label, result.isNotEmpty())
            assertEquals(label, expected, Json.parseToJsonElement(result))
            assertEquals(label, result, project(raw))
            if (i == 0) {
                val padded = raw + " ".repeat(512 * 1024 - raw.encodeToByteArray().size)
                assertEquals(label, result, project(padded))
                assertEquals(label, "", project(padded + " "))
                assertEquals(label, "", project(row.toString()))
            }
        }
        for (bad in listOf(null, "", "{", "{}", "[]", "null", "{}{}")) assertEquals("", project(bad))
    }

    @Test fun lookupBounds() {
        assertEquals(setOf("people_lookup_bounds", "main_chat_background", "onboard_presets"), manifest.keys)
        val doc = read("spec/fixtures/people-lookup-bounds/cases.json")
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        val names = manifest.getValue("people_lookup_bounds").jsonObject
        val counts = mapOf("parse_href" to 17, "client_wire" to 6, "provider_wire" to 7)
        assertEquals(counts.keys, names.keys)
        for ((operation, count) in counts) {
            replay(doc.getValue("${operation}_cases"), names.getValue(operation), count, NativeLookupReplay::projectPeopleLookupBounds) {
                val input = JsonObject(mapOf("operation" to JsonPrimitive(operation), "input" to expand(it.getValue("input"))))
                input to expand(it.getValue("expected"))
            }
        }
        fun parse(id: String) = NativeLookupReplay.projectPeopleLookupBounds(
            """{"operation":"parse_href","input":{"href":"persona://person/$id"}}""",
        )
        assertEquals("null", parse("%ff"))
        assertEquals("", parse("\uD800"))
    }

    @Test fun backgroundDetachment() {
        val doc = read("spec/fixtures/main-chat-background/cases.json")
        replay(doc.getValue("cases"), manifest.getValue("main_chat_background"), 46, NativeLookupReplay::projectMainChatBackground) {
            it.getValue("evidence") to it.getValue("expect")
        }
    }

    @Test fun presetPreviews() {
        val doc = read("spec/fixtures/onboard-presets/cases.json")
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        replay(doc.getValue("cases"), manifest.getValue("onboard_presets"), 7, NativeLookupReplay::projectOnboardPresets) { row ->
            val input = JsonObject(row.filterKeys { it in setOf("preset", "enabled", "before", "request_changes") })
            val error = row["expected_error"]
            val expected = if (error != null) "error" to error else "changes" to row.getValue("expected")
            input to JsonObject(mapOf(expected))
        }
    }
}
