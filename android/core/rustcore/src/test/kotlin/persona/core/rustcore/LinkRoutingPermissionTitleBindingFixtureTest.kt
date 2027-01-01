package persona.core.rustcore

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class LinkRoutingPermissionTitleBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/link_routing_permission_title_manifest.json")

    private fun replay(
        domain: String,
        document: JsonObject,
        count: Int,
        project: (String) -> String,
        input: (JsonObject) -> JsonElement,
    ) {
        assertEquals(JsonPrimitive(1), document.getValue("version"))
        val names = manifest.getValue(domain).jsonArray.map { it.jsonPrimitive.content }
        assertEquals(count, names.size)
        assertTrue(names.none { it.isEmpty() })
        assertEquals(count, names.distinct().size)
        val rows = document.getValue("cases").jsonArray.map { it.jsonObject }
        assertEquals(names, rows.map { it.getValue("name").jsonPrimitive.content })
        for ((i, row) in rows.withIndex()) {
            val result = project(input(row).toString())
            assertTrue(names[i], result.isNotEmpty())
            val actual = Json.parseToJsonElement(result)
            assertEquals(names[i], row.getValue("expected"), actual)
            val wrong = if (actual is JsonObject) {
                JsonObject(actual + ("key" to JsonPrimitive("wrong")))
            } else {
                JsonPrimitive("wrong")
            }
            assertNotEquals(names[i], wrong, actual)
        }
        println("JNI $domain: ${rows.size}/$count complete results")
    }

    @Test fun orderedFixturesThroughHostJni() {
        assertEquals(2, manifest.size)
        replay("link-routing", read("spec/fixtures/link-routing/url-classification.json"), 50, NativeBridge::projectLinkRouting) {
            JsonObject(mapOf("url" to it.getValue("url")))
        }
        replay("permission-title", read("spec/fixtures/permission-title/cases.json"), 16, NativeBridge::projectPermissionTitle) {
            it.getValue("input")
        }
    }

    @Test fun aRejectedJniInputStillReturnsTheNonNullFailureString() {
        // Reflection reaches a JNI conversion error without raising a Java exception. Kotlin
        // callers must get the same non-null failure value as for a rejected JSON request.
        for (name in listOf("projectLinkRouting", "projectPermissionTitle", "projectModelNames", "projectFileKinds")) {
            val method = NativeBridge::class.java.getDeclaredMethod(name, String::class.java)
            assertEquals(name, "", method.invoke(null, null as Any?))
        }
    }

    @Test fun malformedRequestsAreNotRefusalsOrEmptyTitles() {
        for (bad in listOf("not JSON", "null", "[]", """{"expected":{}}""")) {
            assertEquals("", NativeBridge.projectLinkRouting(bad))
            assertEquals("", NativeBridge.projectPermissionTitle(bad))
        }
        for (bad in listOf("{}", """[""]""", """{"url":1}""", """{"url":"","url":"x"}""")) {
            assertEquals("", NativeBridge.projectLinkRouting(bad))
        }
        for (bad in listOf("""["","x"]""", """{"command":false}""", """{"tool_name":null}""")) {
            assertEquals("", NativeBridge.projectPermissionTitle(bad))
        }
        assertEquals("\"invalid\"", NativeBridge.projectLinkRouting("""{"url":""}"""))
        assertEquals("""{"key":""}""", NativeBridge.projectPermissionTitle("{}"))
    }
}
