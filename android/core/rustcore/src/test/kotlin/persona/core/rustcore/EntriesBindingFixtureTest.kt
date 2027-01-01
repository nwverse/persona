package persona.core.rustcore

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/** Host JVM -> the real debug JNI export. No Android overlay is applied by the test: compare it too. */
class EntriesBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(file: String) = Json.parseToJsonElement(root.resolve("spec/fixtures/entries/$file").readText()).jsonObject

    @Test fun allRowsAndCountsThroughJni() {
        val manifest = Json.parseToJsonElement(root.resolve("native/app-core/tests/entries_manifest.json").readText()).jsonObject
        val suites = mapOf("cases.json" to 64, "tray/cases.json" to 13)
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
                assertTrue("duplicate case: $name", seen.add(name))
                val raw = NativeBridge.projectEntries(case.getValue("input").toString())
                assertTrue("$name: missing JNI result", raw.isNotEmpty())
                val result = Json.parseToJsonElement(raw).jsonObject
                val tray = result.getValue("tray").jsonObject
                val got = if (file == "cases.json") result else JsonObject(mapOf("tray" to tray))
                val expected = case.getValue("expected").jsonObject
                assertEquals("$file/$name: complete object", expected, got)
                val wrong = JsonObject(tray.getValue("running").jsonObject + ("n" to JsonPrimitive(-1)))
                assertNotEquals(name, expected, JsonObject(got + ("tray" to JsonObject(tray + ("running" to wrong)))))
            }
            println("JNI entries/$file: ${cases.size}/$count complete results")
        }
        assertEquals(77, seen.size)
    }

    @Test fun invalidSnapshotsReturnTheFailureString() {
        val sample = read("cases.json").getValue("cases").jsonArray.first().jsonObject.getValue("input").jsonObject
        for (bad in listOf(
            "not JSON", "[]", "{}", JsonObject(sample - "now").toString(),
            JsonObject(sample + ("now" to JsonPrimitive("not a date"))).toString(),
            JsonObject(sample + ("sessions" to JsonObject(emptyMap()))).toString(),
            JsonObject(sample + ("conversation" to JsonPrimitive(""))).toString(),
            JsonObject(sample + ("excluded_cross_chat_spaces" to JsonPrimitive("local"))).toString(),
        )) {
            assertEquals("malformed snapshot", "", NativeBridge.projectEntries(bad))
        }
    }
}
