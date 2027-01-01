package persona.core.rustcore

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/** Exercise the host JNI library using requests built independently from the shared tables. */
class DisplayBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject

    @Test fun allModelNamesThroughJni() {
        val doc = read("spec/fixtures/model-names/names.json")
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        val seen = mutableSetOf<String>()
        for ((operation, count) in listOf("display" to 56, "same" to 31, "compact" to 77)) {
            val rows = doc.getValue(operation).jsonArray
            assertEquals(operation, count, rows.size)
            for (row in rows) {
                val fields = row.jsonArray
                val request = buildJsonObject {
                    put("operation", operation)
                    when (operation) {
                        "display" -> put("id", fields[0])
                        "same" -> {
                            put("picked", fields[0])
                            put("answered", fields[1])
                        }
                        "compact" -> put("input", fields[0])
                    }
                }.toString()
                val expected = if (operation == "display") buildJsonObject {
                    put("name", fields[1])
                    put("context", fields[2])
                } else fields.last()
                assertTrue(request, seen.add(request))
                val result = NativeBridge.projectModelNames(request)
                assertTrue(request, result.isNotEmpty())
                assertEquals(request, expected, Json.parseToJsonElement(result))
            }
        }
        println("JNI model-names: ${seen.size}/164 results")
    }

    @Test fun allFileKindsThroughJni() {
        val doc = read("spec/fixtures/file-kinds/kinds.json")
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        val seen = mutableSetOf<String>()
        fun check(name: String, kind: JsonElement, color: JsonElement) {
            assertTrue(name, seen.add(name))
            val request = buildJsonObject { put("name", name) }
            val expected = buildJsonObject {
                put("kind", kind)
                put("color", color)
            }
            val result = NativeBridge.projectFileKinds(request.toString())
            assertTrue(name, result.isNotEmpty())
            assertEquals(name, expected, Json.parseToJsonElement(result))
        }
        val kinds = doc.getValue("kinds").jsonArray
        assertEquals(14, kinds.size)
        for (kind in kinds.map { it.jsonObject }) {
            for (extension in kind.getValue("extensions").jsonArray) {
                val ext = extension.jsonPrimitive.content
                for (name in listOf("a.$ext", "/work/Notes 2.${ext.uppercase()}")) {
                    check(name, kind.getValue("kind"), kind.getValue("color"))
                }
            }
        }
        assertEquals(2 * 208, seen.size)
        val other = doc.getValue("other").jsonArray
        assertEquals(10, other.size)
        for (name in other) check(name.jsonPrimitive.content, JsonPrimitive("other"), JsonNull)
        println("JNI file-kinds: ${seen.size}/426 results")
    }

    @Test fun malformedInputIsNotAnEmptyLabelOrAnUnknownFile() {
        for (bad in listOf("", "not JSON", "null", "{}", "[]")) {
            assertEquals(bad, "", NativeBridge.projectModelNames(bad))
            assertEquals(bad, "", NativeBridge.projectFileKinds(bad))
        }
        for (bad in listOf(
            """{"operation":"display","id":"x","name":"injected"}""",
            """{"operation":"same","picked":"x"}""", """{"operation":"compact","input":null}""",
        )) assertEquals(bad, "", NativeBridge.projectModelNames(bad))
        for (bad in listOf("""["x.rs"]""", """{"name":false}""", """{"name":"a.key","kind":"code"}""")) {
            assertEquals(bad, "", NativeBridge.projectFileKinds(bad))
        }
    }
}
