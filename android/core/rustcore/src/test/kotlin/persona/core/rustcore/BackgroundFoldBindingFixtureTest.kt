package persona.core.rustcore

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class BackgroundFoldBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val corpus = read("spec/fixtures/background-fold/cases.json")
    private val cases = corpus.getValue("cases").jsonArray.map { it.jsonObject }

    @Test fun settledRoundsThroughJni() {
        val manifest = read("native/app-core/tests/background_fold_manifest.json")
        val names = manifest.getValue("names").jsonArray
        val extra = manifest.getValue("additional_settled_locks").jsonObject
        assertEquals(JsonPrimitive(1), corpus["version"])
        assertEquals(20, cases.size)
        assertEquals(20, names.distinct().size)
        assertEquals(names.toList(), cases.map { it.getValue("name") })
        val unspecified = cases.filter { !it.getValue("folds").jsonPrimitive.boolean && "lock" !in it }
        assertEquals(unspecified.map { it.getValue("name").jsonPrimitive.content }.toSet(), extra.keys)
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            val input = JsonObject(mapOf("items" to case.getValue("items")))
            val raw = NativeBridge.projectBackgroundFold(input.toString())
            assertTrue("$name: JNI rejected a round", raw.isNotEmpty())
            val actual = Json.parseToJsonElement(raw).jsonObject
            val expected = case.filterKeys { it == "folds" || it == "lock" || it == "marked" }.toMutableMap()
            extra[name]?.let { expected["lock"] = it }
            assertEquals(name, JsonObject(expected), actual)
            val inverted = JsonPrimitive(!case.getValue("folds").jsonPrimitive.boolean)
            assertNotEquals(name, JsonObject(expected + ("folds" to inverted)), actual)
        }
        println("JNI background-fold: ${cases.size}/20 fold, lock and mark")
    }

    @Test fun rejectsMalformedRoundsAndFixtureAnswers() {
        val bad = listOf("not JSON", "[]", "{}", """{"items":[]}""", """{"items":[[]]}""", cases.first().toString())
        for (input in bad) assertEquals("", NativeBridge.projectBackgroundFold(input))
    }
}
