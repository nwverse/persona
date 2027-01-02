package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class HandoffBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/handoff_manifest.json")

    private fun replay(kind: String, doc: JsonObject, count: Int, project: (String) -> String) {
        assertEquals(setOf("preview_handoff", "plan_continuation", "persona_cards"), manifest.keys)
        if (kind != "plan_continuation") assertEquals(JsonPrimitive(1), doc["version"])
        val rows = doc.getValue("cases").jsonArray.map { it.jsonObject }
        val names = rows.map { it.getValue("name") }
        assertEquals(count, names.size)
        assertEquals(count, names.distinct().size)
        assertEquals(manifest.getValue(kind).jsonArray, names)
        for (row in rows) {
            val input = if (kind == "plan_continuation") buildJsonObject {
                put("conversation", doc.getValue("conversation"))
                put("plans", row.getValue("plans"))
                put("todos", row.getValue("todos"))
            } else row.getValue("input")
            val name = row.getValue("name").jsonPrimitive.content
            assertEquals(name, row.getValue("expected"), Json.parseToJsonElement(project(input.toString())))
            assertEquals(name, "", project(row.toString()))
        }
    }

    @Test fun previewOffers() = replay(
        "preview_handoff", read("spec/fixtures/preview-handoff/cases.json"), 36, NativeBridge::projectPreviewHandoff,
    )

    @Test fun planLines() = replay(
        "plan_continuation", read("spec/fixtures/plan-continuation/cases.json"), 37, NativeBridge::projectPlanContinuation,
    )

    @Test fun pendingCards() = replay(
        "persona_cards", read("spec/fixtures/persona-cards/cases.json"), 4, NativeBridge::projectPersonaCards,
    )

    @Test fun checkedCallsRejectMalformedStringsAndRecover() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        for ((method, raw) in mapOf(
            "projectPreviewHandoff" to """{"kind":"page","url":"https://okta.com/🌿","allow_private":false}""",
            "projectPlanContinuation" to """{"conversation":"🌿","plans":[],"todos":[]}""",
            "projectPersonaCards" to """{"sessions":[],"interactions":[{"id":"🌿","kind":"question"}]}""",
        )) {
            val bridge = NativeBridge::class.java.getDeclaredMethod(method, String::class.java)
            val expected = bridge.invoke(null, raw) as String
            assertTrue(method, expected.isNotEmpty())
            val atLimit = raw + " ".repeat(512 * 1024 - raw.toByteArray().size)
            assertEquals(method, expected, bridge.invoke(null, atLimit))
            for (bad in listOf(null, "", "{", "null", "{}", "[]", "\uD800", "$raw{}", "$atLimit ")) {
                assertEquals(method, "", bridge.invoke(null, bad))
            }
            assertEquals(method, expected, bridge.invoke(null, raw))
        }
    }
}
