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

class CardActionsBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText())

    private fun replay(document: JsonObject, names: List<String>) {
        assertEquals(JsonPrimitive(1), document.getValue("schema_version"))
        val cases = document.getValue("cases").jsonArray.map { it.jsonObject }
        assertEquals(names, cases.map { it.getValue("name").jsonPrimitive.content })
        assertEquals(names.size, names.distinct().size)
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            val result = NativeBridge.projectCardActions(case.getValue("input").toString())
            assertTrue(name, result.isNotEmpty())
            val card = Json.parseToJsonElement(result).jsonObject
            val expected = case.getValue("expected").jsonObject
            assertEquals(name, expected, card)
            assertNotEquals(name, JsonObject(expected + ("card_class" to JsonPrimitive("wrong"))), card)
        }
        println("JNI card-actions: ${cases.size}/${names.size} complete results")
    }

    @Test fun completeCardsThroughHostJni() {
        val names = read("native/app-core/tests/card_actions_manifest.json").jsonArray.map { it.jsonPrimitive.content }
        assertEquals(33, names.size)
        replay(read("spec/fixtures/card-actions/cases.json").jsonObject, names)
        replay(
            read("spec/fixtures/card-actions/leader-and-review.json").jsonObject,
            listOf("supervisor-is-current", "expired-owner-does-not-fall-through", "dismissal-is-the-same-instant", "review-required-without-secondary-actions"),
        )
    }

    @Test fun invalidRequestsDoNotLookLikeAbsentCards() {
        for (input in listOf(
            "not JSON", "null", "[]", "{}", """{"shape":"future"}""", """{"shape":"write_back","expected":{}}""",
            """{"shape":"decision","facts":[],"expired":false}""", """{"shape":"interaction","interaction":{}}""",
        )) assertEquals("", NativeBridge.projectCardActions(input))
        assertEquals("{}", NativeBridge.projectCardActions("""{"shape":"interaction","interaction":{"kind":"future"}}"""))
    }
}
