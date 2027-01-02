package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.doubleOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class AlignmentHighlightsPushBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/alignment_highlights_push_manifest.json")

    private fun compare(path: String, expected: JsonElement, actual: JsonElement) {
        when (expected) {
            is JsonObject -> {
                assertEquals(path, expected.keys, actual.jsonObject.keys)
                expected.forEach { (key, v) -> compare("$path.$key", v, actual.jsonObject.getValue(key)) }
            }
            is JsonArray -> {
                assertEquals(path, expected.size, actual.jsonArray.size)
                expected.forEachIndexed { i, v -> compare("$path[$i]", v, actual.jsonArray[i]) }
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

    private fun replay(kind: String, doc: JsonObject, count: Int, project: (String) -> String) {
        assertEquals(setOf("speakers_align", "agent_highlights", "todo_push"), manifest.keys)
        assertEquals(JsonPrimitive(1), doc["version"])
        val rows = doc.getValue("cases").jsonArray.map { it.jsonObject }
        val names = rows.map { it.getValue("name") }
        assertEquals(count, names.size)
        assertEquals(count, names.distinct().size)
        assertEquals(manifest.getValue(kind).jsonArray, names)
        for (row in rows) {
            val input = if (kind == "speakers_align") buildJsonObject {
                put("operation", row.getValue("kind"))
                put("input", row.getValue("input"))
            } else row.getValue("input")
            val name = row.getValue("name").jsonPrimitive.content
            val raw = project(input.toString())
            assertTrue(name, raw.isNotEmpty())
            compare(name, row.getValue("expected"), Json.parseToJsonElement(raw))
            assertEquals(name, "", project(row.toString()))
        }
    }

    @Test fun speakerTimelines() = replay(
        "speakers_align", read("spec/fixtures/speakers-align/cases.json"), 23, NativeBridge::projectSpeakersAlign,
    )

    @Test fun rankedGroups() = replay(
        "agent_highlights", read("spec/fixtures/agent-highlights/ranking.json"), 4, NativeBridge::projectAgentHighlights,
    )

    @Test fun decisionEnvelopes() = replay(
        "todo_push", read("spec/fixtures/todo-push/todo_decide_push.json"), 8, NativeBridge::projectTodoPush,
    )

    @Test fun checkJniRefusalsAndUtf8LimitsLeaveTheNextCallUsable() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        for ((method, raw) in mapOf(
            "projectSpeakersAlign" to """{"operation":"number","input":{"raw_turns":[[0,1,"🌿"]]}}""",
            "projectAgentHighlights" to """{"now":"2026-01-01T00:00:00Z","records":[]}""",
            "projectTodoPush" to """{"owner":"m","todo":{"id":"t","asked_at":"2026-01-01T00:00:00Z","recommend":"🌿"}}""",
        )) {
            val bridge = NativeBridge::class.java.getDeclaredMethod(method, String::class.java)
            val expected = bridge.invoke(null, raw) as String
            assertTrue(method, expected.isNotEmpty())
            val atLimit = raw + " ".repeat(512 * 1024 - raw.toByteArray().size)
            assertEquals(method, expected, bridge.invoke(null, atLimit))
            for (bad in listOf(null, "", "[", "null", "{}", "[]", "\uD800", "$raw{}", "$atLimit ")) {
                assertEquals(method, "", bridge.invoke(null, bad))
            }
            assertEquals(method, expected, bridge.invoke(null, raw))
        }
    }
}
