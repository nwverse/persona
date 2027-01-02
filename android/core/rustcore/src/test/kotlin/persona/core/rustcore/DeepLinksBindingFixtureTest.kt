package persona.core.rustcore

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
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

/** Exercise the host JNI library, not Android navigation. Only decoded pages or URL + paired profiles cross JNI. */
class DeepLinksBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject

    private fun project(request: JsonObject): JsonObject {
        val result = NativeBridge.projectDeepLinks(request.toString())
        assertTrue("JNI rejected a valid deep link request", result.isNotEmpty())
        return Json.parseToJsonElement(result).jsonObject
    }

    @Test fun exactManifestAndAllPagesThroughJni() {
        val doc = read("spec/fixtures/deep-links/cases.json")
        val hubs = doc.getValue("hubs").jsonObject
        val manifest = read("native/app-core/tests/deep_links_manifest.json")
        val counts = mapOf("build" to 28, "links" to 4, "parse" to 78)
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        assertEquals(counts.keys, manifest.keys)
        var routes = 0
        var matched = 0
        for ((op, count) in counts) {
            val cases = doc.getValue(op).jsonArray.map { it.jsonObject }
            val names = manifest.getValue(op).jsonArray
            assertEquals(op, count, cases.size)
            assertEquals(op, count, names.distinct().size)
            assertEquals(op, names.toList(), cases.map { it.getValue("name") })
            for (case in cases) {
                val name = "$op/${case.getValue("name").jsonPrimitive.content}"
                val request = buildJsonObject {
                    put("operation", JsonPrimitive(op))
                    if (op == "parse") {
                        put("url", case.getValue("url"))
                        put("hubs", JsonArray(case.getValue("hubs").jsonArray.map { hubs.getValue(it.jsonPrimitive.content) }))
                    } else {
                        put("page", case.getValue("page"))
                        if (op == "links") put("base", case.getValue("base"))
                    }
                }
                val expected = when (op) {
                    "build" -> JsonObject(mapOf("path" to case.getValue("path")))
                    "links" -> JsonObject(mapOf("web" to case.getValue("web"), "app" to case.getValue("app")))
                    else -> JsonObject(case.filterKeys { it == "page" || it == "reason" })
                }
                val actual = project(request)
                assertEquals(name, expected, actual)
                assertNotEquals(name, JsonObject(expected - expected.keys.first()), actual)
                if ("route" in case || "reason" in case) {
                    val desktop = project(JsonObject(request + ("desktop" to JsonPrimitive(true))))
                    assertEquals(name, JsonObject(expected + case.filterKeys { it == "route" }), desktop)
                    if ("route" in case) routes++
                }
                matched++
            }
            println("JNI deep-links/$op: ${cases.size}/$count complete results")
        }
        assertEquals(110, matched)
        assertEquals(14, routes)
    }

    @Test fun settingsOwnersUsePathAndQueryOrder() {
        val extra = read("spec/fixtures/deep-links/owner-paths.json")
        assertEquals(JsonPrimitive(1), extra.getValue("version"))
        val owners = extra.getValue("parse").jsonArray
        assertEquals(12, owners.size)
        for (row in owners) {
            val case = row.jsonObject
            val request = buildJsonObject {
                put("operation", JsonPrimitive("parse"))
                put("url", case.getValue("url"))
                put("hubs", JsonArray(emptyList()))
            }
            val expected = JsonObject(case.filterKeys { it == "page" || it == "reason" })
            assertEquals(case.getValue("name").jsonPrimitive.content, expected, project(request))
        }
        val unknown = """{"operation":"build","page":{"page":"knowledge-entry","kind":"future","id":"x"}}"""
        assertEquals("", NativeBridge.projectDeepLinks(unknown))
    }

    @Test fun malformedRequestsAreNotRefusedLinks() {
        for (bad in listOf(
            "not JSON", "null", "[]", "{}", """["build",{"page":"inbox"}]""",
            """{"operation":"build","page":{"page":"todo","id":""}}""",
            """{"operation":"links","page":{"page":"agents"}}""",
            """{"operation":"parse","url":"x","hubs":[["id",[]]]}""",
            """{"operation":"parse","url":"x","hubs":[],"reason":"unsafe"}""",
        )) assertEquals("malformed operation", "", NativeBridge.projectDeepLinks(bad))
        val request = """{"operation":"parse","url":"persona://open/%252e%252e/todos","hubs":[],"desktop":true}"""
        assertEquals(Json.parseToJsonElement("""{"page":null,"reason":"unsafe"}"""), project(Json.parseToJsonElement(request).jsonObject))
    }
}
