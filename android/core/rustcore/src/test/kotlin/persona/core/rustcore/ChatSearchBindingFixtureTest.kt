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

/** Only the item crosses the real host JNI boundary, never the fixture name or expected result. */
class ChatSearchBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText())

    @Test fun allFieldsAndIndexThroughJni() {
        val corpus = read("spec/fixtures/chat-search/cases.json").jsonObject
        val names = read("native/app-core/tests/chat_search_manifest.json").jsonArray
        val cases = corpus.getValue("cases").jsonArray.map { it.jsonObject }
        assertEquals(JsonPrimitive(1), corpus.getValue("version"))
        assertEquals(20, cases.size)
        assertEquals(20, names.distinct().size)
        assertEquals("ordered manifest", names.toList(), cases.map { it.getValue("name") })
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            val raw = NativeBridge.projectChatSearch(case.getValue("item").toString())
            assertTrue("$name: JNI rejected a valid item", raw.isNotEmpty())
            val actual = Json.parseToJsonElement(raw).jsonObject
            val expected = JsonObject(mapOf("fields" to case.getValue("fields"), "index" to case.getValue("index")))
            assertEquals(name, expected, actual)
            assertNotEquals(name, JsonObject(expected + ("index" to JsonPrimitive("wrong index"))), actual)
            assertNotEquals(name, JsonObject(expected - "index"), actual)
        }
        println("JNI chat-search: ${cases.size}/20 ordered fields and nullable index")
    }

    @Test fun oldPromptsAndManagerNoticesAreNotOwnerWords() {
        val prompt = """{"id":"m","seq":1,"kind":"text","role":"user","text":"<persona-answer-again />\nask again"}"""
        assertEquals(Json.parseToJsonElement("""{"fields":[],"index":null}"""),
            Json.parseToJsonElement(NativeBridge.projectChatSearch(prompt)))
        val wake = """{"id":"m","seq":2,"kind":"text","role":"user","text":"resume","client_msg_id":"wait-until:check"}"""
        assertEquals(Json.parseToJsonElement("""{"fields":[["text","resume"]],"index":null}"""),
            Json.parseToJsonElement(NativeBridge.projectChatSearch(wake)))
    }

    @Test fun wireOrderAndRefusalsAreDistinctFromAnEmptyProjection() {
        val ordered = """{"id":"m","seq":1,"kind":"tool_use","role":"assistant","tool_input":{"z":"first","a":[false,"last"]}}"""
        assertEquals(Json.parseToJsonElement("""{"fields":[["tool_input","first\nlast"]],"index":null}"""),
            Json.parseToJsonElement(NativeBridge.projectChatSearch(ordered)))
        val image = """{"id":"m","seq":1,"kind":"image","role":"user"}"""
        assertEquals(Json.parseToJsonElement("""{"fields":[],"index":null}"""),
            Json.parseToJsonElement(NativeBridge.projectChatSearch(image)))
        val legacy = """{"id":"m","seq":1,"kind":"text","role":"user","text":"raw","injected":{"kind":"notice"}}"""
        assertEquals(Json.parseToJsonElement("""{"fields":[],"index":null}"""),
            Json.parseToJsonElement(NativeBridge.projectChatSearch(legacy)))
        for (bad in listOf("not JSON", "[]", "{}", """{"item":$image}""",
            """{"id":"m","seq":1,"kind":"text","role":"user","injected":["system","hidden",null]}""",
            """{"id":"m","seq":1,"kind":"text","role":"user","text":1}""",
            """{"id":" ","seq":1,"kind":"text","role":"user"}""",
        )) {
            assertEquals("invalid item", "", NativeBridge.projectChatSearch(bad))
        }
    }
}
