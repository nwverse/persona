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

/** The host loads the real debug JNI library. Only the node snapshot crosses the boundary. */
class SideFoldBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText())

    @Test fun allSideFoldCasesThroughJni() {
        val manifest = read("native/app-core/tests/side_fold_manifest.json").jsonArray
        val doc = read("spec/fixtures/side-fold/cases.json").jsonObject
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        val cases = doc.getValue("cases").jsonArray.map { it.jsonObject }
        assertEquals(15, cases.size)
        assertEquals(manifest.toList(), cases.map { it.getValue("name") })
        val seen = mutableSetOf<String>()
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            assertTrue("invalid or duplicate case: $name", name.isNotBlank() && seen.add(name))
            val raw = NativeBridge.projectSideFold(case.getValue("input").toString())
            assertTrue("$name: missing JNI result", raw.isNotEmpty())
            val got = Json.parseToJsonElement(raw)
            val expected = case.getValue("expected").jsonObject
            assertEquals(name, expected, got)
            assertNotEquals(name, JsonObject(expected - "cards"), got)
        }
        println("JNI side-fold: ${seen.size}/15 results")
    }

    @Test fun invalidSnapshotsAreNotEmptyInventories() {
        val empty = """{"sessions":[],"interactions":[]}"""
        assertEquals(
            Json.parseToJsonElement("""{"fold":{},"rows":[],"cards":[]}"""),
            Json.parseToJsonElement(NativeBridge.projectSideFold(empty)),
        )
        for (bad in listOf(
            "not JSON", "{}", "[[],[],false]", """{"sessions":[[]],"interactions":[]}""",
            """{"sessions":[],"interactions":[],"expected":{}}""",
            """{"sessions":[],"interactions":[{"id":"x","machine_id":"m","session_id":""}]}""",
        )) {
            assertEquals("rejected snapshot", "", NativeBridge.projectSideFold(bad))
        }
    }
}
