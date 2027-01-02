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
import org.junit.Assert.assertTrue
import org.junit.Test

/** Only the input reaches the real host library. Empty sections are valid JSON, not a refusal. */
class SidebarChatsBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText())
    private val corpus = read("spec/fixtures/sidebar-chats/cases.json").jsonObject
    private val cases = corpus.getValue("cases").jsonArray.map { it.jsonObject }

    @Test fun allSectionsThroughJni() {
        assertEquals(JsonPrimitive(1), corpus["schema_version"])
        assertEquals(JsonPrimitive("sidebar_chats"), corpus["operation"])
        val names = read("native/app-core/tests/sidebar_chats_manifest.json").jsonArray
        assertEquals(39, cases.size)
        assertEquals(39, names.distinct().size)
        assertEquals("ordered manifest", names.toList(), cases.map { it.getValue("name") })
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            val raw = NativeBridge.projectSidebarChats(case.getValue("input").toString())
            assertTrue("$name: JNI rejected valid input", raw.isNotEmpty())
            val actual = Json.parseToJsonElement(raw).jsonObject
            val expected = case.getValue("expected").jsonObject
            assertEquals(name, expected, actual)
            val extra = JsonArray(expected.getValue("recent").jsonArray + JsonPrimitive("extra"))
            assertNotEquals(name, JsonObject(expected + ("recent" to extra)), actual)
        }
        println("JNI sidebar-chats: ${cases.size}/39 complete ordered sections")
    }

    @Test fun malformedSnapshotsReturnTheFailureString() {
        val input = cases.first().getValue("input").jsonObject
        val row = input.getValue("conversations").jsonArray.first().jsonObject
        val badTime = JsonObject(row + ("updated_at" to JsonPrimitive("not a timestamp")))
        for (bad in listOf(
            "not JSON", "[]", "{}", JsonObject(input - "assistant").toString(),
            JsonObject(input + ("recent_limit" to JsonPrimitive(-1))).toString(),
            JsonObject(input + ("conversations" to JsonArray(listOf(row, row)))).toString(),
            JsonObject(input + ("conversations" to JsonArray(listOf(badTime)))).toString(),
            JsonObject(input + ("expected" to cases.first().getValue("expected"))).toString(),
        )) {
            assertEquals("malformed snapshot", "", NativeBridge.projectSidebarChats(bad))
        }
    }
}
