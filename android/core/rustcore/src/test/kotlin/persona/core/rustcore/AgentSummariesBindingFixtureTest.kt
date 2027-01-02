package persona.core.rustcore

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class AgentSummariesBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText())
    private val manifest = read("native/app-core/tests/agent_summaries_manifest.json").jsonObject

    private fun cases(suite: String, rows: JsonArray, count: Int): List<JsonObject> {
        val names = manifest.getValue(suite).jsonArray
        val cases = rows.map { it.jsonObject }
        assertEquals(4, manifest.size)
        assertEquals(count, cases.size)
        assertEquals(count, names.distinct().size)
        assertEquals(names.toList(), cases.map { it.getValue("name") })
        return cases
    }

    private fun check(name: String, expected: JsonElement, raw: String, key: String) {
        assertTrue("$name: JNI rejected a valid snapshot", raw.isNotEmpty())
        val actual = Json.parseToJsonElement(raw)
        assertEquals(name, expected, actual)
        assertNotEquals(name, JsonObject(expected.jsonObject - key), actual)
    }

    @Test fun allBotProjectionsThroughJni() {
        for ((op, file, count) in listOf(Triple("row", "rows", 8), Triple("order", "order", 2), Triple("chats", "chats", 3))) {
            val rows = read("spec/fixtures/agent-bots/$file.json").jsonArray
            for (c in cases(op, rows, count)) {
                val input = buildJsonObject {
                    put("operation", JsonPrimitive(op))
                    when (op) {
                        "row" -> {
                            put("computer", c.getValue("computer"))
                            put("roster", c.getValue("roster"))
                        }
                        "order" -> {
                            put("rows", c.getValue("rows"))
                            put("pins", c.getValue("pins"))
                        }
                        "chats" -> {
                            put("machineId", JsonPrimitive("studio"))
                            put("node", c.getValue("node"))
                            put("mayCreate", c.getValue("mayCreate"))
                        }
                    }
                }
                val expected = when (op) {
                    "row" -> c.getValue("row")
                    "order" -> JsonObject(c.filterKeys { it == "order" || it == "needsYou" })
                    else -> c.getValue("response")
                }
                check(c.getValue("name").jsonPrimitive.content, expected, NativeBridge.projectAgentBots(input.toString()),
                    when (op) { "row" -> "bot"; "order" -> "order"; else -> "chats" })
            }
            println("JNI agent-bots/$file: $count/$count complete results")
        }
    }

    @Test fun allAttentionSummariesThroughJni() {
        val doc = read("spec/fixtures/attention/cases.json").jsonObject
        assertEquals(JsonPrimitive(1), doc["version"])
        for (c in cases("attention", doc.getValue("cases").jsonArray, 6)) {
            check(c.getValue("name").jsonPrimitive.content, c.getValue("expected"),
                NativeBridge.projectAttention(c.getValue("input").toString()), "items")
        }
        println("JNI attention: 6/6 complete summaries")
    }

    @Test fun rejectionIsNotAnEmptyList() {
        for (bad in listOf("", "not JSON", "[]", "{}")) {
            assertEquals("", NativeBridge.projectAgentBots(bad))
            assertEquals("", NativeBridge.projectAttention(bad))
        }
        assertEquals("", NativeBridge.projectAgentBots("""{"operation":"order","rows":[[]],"pins":[]}"""))
        val empty = """{"sessions":[],"interactions":[],"mutes":{"sessions":[],"spaces":[]}}"""
        assertEquals("", NativeBridge.projectAttention(empty.dropLast(1) + """, "cap":-1}"""))
        assertEquals(JsonPrimitive(0), Json.parseToJsonElement(NativeBridge.projectAttention(empty)).jsonObject["needs_you"])
    }
}
