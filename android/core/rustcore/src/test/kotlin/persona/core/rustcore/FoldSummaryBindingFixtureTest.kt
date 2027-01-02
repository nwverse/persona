package persona.core.rustcore

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Test

class FoldSummaryBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val names = read("native/app-core/tests/fold_summary_manifest.json")

    @Test fun changedFiles() = replay(
        "changes", 13, read("spec/fixtures/fold-changes/cases.json"), NativeBridge::projectFoldChanges,
    )

    @Test fun webSources() = replay(
        "sources", 11, read("spec/fixtures/fold-sources/cases.json"), NativeBridge::projectFoldSources,
    )

    private fun replay(key: String, count: Int, corpus: JsonObject, project: (String) -> String) {
        assertEquals(JsonPrimitive(1), corpus["version"])
        val cases = corpus.getValue("cases").jsonArray.map { it.jsonObject }
        val manifest = names.getValue("fold-$key").jsonArray
        assertEquals(count, cases.size)
        assertEquals(count, manifest.distinct().size)
        assertEquals("ordered manifest", manifest.toList(), cases.map { it.getValue("name") })
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            val actual = Json.parseToJsonElement(project(case.getValue("input").toString()))
            val expected = case.getValue("expected").jsonObject
            assertEquals(name, expected, actual)
            val extra = JsonArray(expected.getValue(key).jsonArray + JsonObject(emptyMap()))
            assertNotEquals(name, JsonObject(expected + (key to extra)), actual)
        }
        assertEquals("{\"$key\":[]}", project("""{"items":[]}"""))
        for (bad in listOf(
            "not JSON", "{}", "[[]]", """{"items":[[]]}""", """{"items":[],"expected":{}}""",
            """{"items":[{"kind":"tool_result","tool_use_id":"a","is_error":1}]}""",
        )) {
            assertEquals("malformed run", "", project(bad))
        }
        println("JNI fold-$key: ${cases.size}/$count complete summaries")
    }
}
