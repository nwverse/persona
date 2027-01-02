package persona.core.rustcore

import java.io.File
import kotlinx.serialization.json.Json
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

/** Real host library, with headings supplied independently of the cases and no fixture metadata in the call. */
class InboxBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject

    @Test fun completeInboxResultsThroughJni() {
        val manifest = read("native/app-core/tests/inbox_manifest.json")
        val files = manifest.getValue("files").jsonObject
        val counts = mapOf(
            "item_state.json" to 2, "hub_order.json" to 3, "sections.json" to 6, "filters.json" to 9,
            "agents.json" to 6, "ties.json" to 2, "status.json" to 3, "bar.json" to 23,
            "bar_landing.json" to 7, "bar_search.json" to 4,
        )
        assertEquals(counts.keys, files.keys)
        var matched = 0
        for ((file, count) in counts) {
            val doc = read("spec/fixtures/inbox/$file")
            val suite = files.getValue(file).jsonObject
            val operation = doc.getValue("operation")
            assertEquals(file, JsonPrimitive(1), doc.getValue("schema_version"))
            assertEquals(file, suite.getValue("operation"), operation)
            val cases = doc.getValue("cases").jsonArray.map { it.jsonObject }
            val names = suite.getValue("cases").jsonArray
            assertEquals(file, count, names.distinct().size)
            assertEquals(file, names.toList(), cases.map { it.getValue("name") })
            for (case in cases) {
                val name = "$file/${case.getValue("name").jsonPrimitive.content}"
                val request = buildJsonObject {
                    put("operation", operation)
                    put("input", case.getValue("input"))
                    if (operation.jsonPrimitive.content == "inbox_list") {
                        put("section_titles", manifest.getValue("section_titles"))
                    }
                }
                val raw = NativeBridge.projectInbox(request.toString())
                assertTrue("$name: JNI rejected valid input", raw.isNotEmpty())
                val actual = Json.parseToJsonElement(raw).jsonObject
                val expected = case.getValue("expected").jsonObject
                assertEquals(name, expected, actual)
                assertNotEquals(name, JsonObject(expected - expected.keys.first()), actual)
                matched++
            }
            println("JNI inbox/$file: ${cases.size}/$count complete results")
        }
        assertEquals(65, matched)
    }

    @Test fun rejectedOperationsAreNotEmptyInboxes() {
        for (bad in listOf(
            "not JSON", "[]", "{}", """["hub_inbox_order",{"items":[]}]""",
            """{"operation":"inbox_list","input":{}}""",
            """{"operation":"inbox_row","input":{}}""",
            """{"operation":"hub_inbox_order","input":{"items":[]},"expected":{}}""",
            """{"operation":"hub_inbox_order","input":{"items":[{"id":"i","account":"a","kind":"dm","title":"","preview":"","updated_at":"bad"}]}}""",
            """{"operation":"inbox_bar_search","input":{"start":{"chosen":"all","saved":null,"query":""},"steps":[{"query":"q","pick":"done"}]}}""",
        )) {
            assertEquals("malformed operation", "", NativeBridge.projectInbox(bad))
        }
        assertEquals("""{"ids":[]}""", NativeBridge.projectInbox("""{"operation":"hub_inbox_order","input":{"items":[]}}"""))
    }
}
