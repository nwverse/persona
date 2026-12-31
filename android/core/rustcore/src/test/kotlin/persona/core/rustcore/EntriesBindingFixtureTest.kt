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
    private fun read(file: String): JsonObject {
        val dir = if (file == "entries_regressions.json") "native/app-core/tests" else "spec/fixtures/entries"
        return Json.parseToJsonElement(root.resolve("$dir/$file").readText()).jsonObject
    }

    @Test fun allRowsAndCountsThroughJni() {
        val manifest = Json.parseToJsonElement(root.resolve("native/app-core/tests/entries_manifest.json").readText()).jsonObject
        val suites = mapOf("cases.json" to 52, "tray/cases.json" to 10, "entries_regressions.json" to 10)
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
                val got = if (file == "tray/cases.json") JsonObject(mapOf("tray" to tray)) else result
                val expected = case.getValue("expected").jsonObject
                assertEquals("$file/$name: complete object", expected, got)
                val wrong = JsonObject(tray.getValue("running").jsonObject + ("n" to JsonPrimitive(-1)))
                assertNotEquals(name, expected, JsonObject(got + ("tray" to JsonObject(tray + ("running" to wrong)))))
            }
            println("JNI entries/$file: ${cases.size}/$count complete results")
        }
        assertEquals(72, seen.size)
    }

    @Test fun invalidSnapshotsReturnTheFailureString() {
        val sample = read("cases.json").getValue("cases").jsonArray.first().jsonObject.getValue("input").jsonObject
        for (bad in listOf(
            "not JSON", "[]", "{}", JsonObject(sample - "now").toString(),
            JsonObject(sample + ("now" to JsonPrimitive("not a date"))).toString(),
            JsonObject(sample + ("sessions" to JsonObject(emptyMap()))).toString(),
            JsonObject(sample + ("conversation" to JsonPrimitive(""))).toString(),
        )) {
            assertEquals("malformed snapshot", "", NativeBridge.projectEntries(bad))
        }
    }
}
