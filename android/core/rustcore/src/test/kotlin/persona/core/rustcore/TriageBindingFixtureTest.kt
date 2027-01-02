package persona.core.rustcore

import java.io.File
import java.time.Instant
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/** The actual host JNI library, including the parked-PR case. No platform-specific skips. */
class TriageBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(file: String) = Json.parseToJsonElement(root.resolve("spec/fixtures/triage/$file").readText()).jsonObject
    private fun request(operation: String, input: JsonElement) =
        JsonObject(mapOf("operation" to JsonPrimitive(operation), "input" to input))

    @Test fun allThreeOperationsThroughJni() {
        val manifest = Json.parseToJsonElement(root.resolve("native/app-core/tests/triage_manifest.json").readText()).jsonObject
        val suites = mapOf("triage.json" to 75, "groups.json" to 14, "related.json" to 3)
        assertEquals(suites.keys, manifest.keys)
        val seen = mutableSetOf<String>()
        for ((file, count) in suites) {
            val doc = read(file)
            assertEquals(JsonPrimitive(1), doc.getValue("version"))
            val cases = doc.getValue("cases").jsonArray.map { it.jsonObject }
            assertEquals(count, cases.size)
            assertEquals("$file: ordered manifest", manifest.getValue(file).jsonArray.toList(), cases.map { it.getValue("name") })
            for (case in cases) {
                val name = case.getValue("name").jsonPrimitive.content
                assertTrue("invalid or duplicate case: $name", name.isNotBlank() && seen.add(name))
                val request = request(file.removeSuffix(".json"), case.getValue("input"))
                val raw = NativeBridge.projectTriage(request.toString())
                assertTrue("$file/$name: missing JNI result", raw.isNotEmpty())
                val result = Json.parseToJsonElement(raw).jsonObject
                val expected = case.getValue("expected").jsonObject
                if (file == "triage.json") Instant.parse(result.getValue("last").jsonPrimitive.content)
                val got = if (file == "triage.json" && "last" !in expected) JsonObject(result - "last") else result
                val want = if (file == "groups.json") JsonObject(mapOf("cancelled" to JsonPrimitive(0)) + expected) else expected
                assertEquals("$file/$name", want, got)
                val field = when (file) {
                    "triage.json" -> "rule"
                    "groups.json" -> "open"
                    else -> "keys"
                }
                assertNotEquals(name, JsonObject(want + (field to JsonPrimitive(-1))), got)
            }
            println("JNI triage/$file: ${cases.size}/$count results")
        }
        assertEquals(92, seen.size)
    }

    @Test fun malformedInputsAreNotValidEmptyResults() {
        val sample = read("triage.json").getValue("cases").jsonArray.first().jsonObject.getValue("input").jsonObject
        val empty = """{"operation":"groups","input":{"now":"2026-11-10T12:00:00Z","sessions":[],"todos":[],"include_quiet":false}}"""
        assertEquals(
            Json.parseToJsonElement("""{"sections":{},"open":0,"shelved":0,"finished":0,"cancelled":0}"""),
            Json.parseToJsonElement(NativeBridge.projectTriage(empty)),
        )
        for (bad in listOf(
            "not JSON", "[]", "{}", request("groups", sample).toString(), request("unknown", sample).toString(),
            request("triage", JsonObject(sample - "now")).toString(),
            request("triage", JsonObject(sample + ("now" to JsonPrimitive("bad")))).toString(),
            request("triage", JsonObject(sample + ("sessions" to JsonObject(emptyMap())))).toString(),
            JsonObject(request("triage", sample) + ("expected" to JsonPrimitive(0))).toString(),
        )) {
            assertEquals("malformed request", "", NativeBridge.projectTriage(bad))
        }
    }
}
