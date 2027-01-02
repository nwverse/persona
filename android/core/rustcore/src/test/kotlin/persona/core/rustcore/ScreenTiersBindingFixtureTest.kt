package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.doubleOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ScreenTiersBindingFixtureTest {
    private val repo = File(System.getProperty("persona.repo.root"))
    private val fixtures = repo.resolve("spec/fixtures/screen-tiers")
    private val manifest = read(repo.resolve("native/app-core/tests/screen_tiers_manifest.json"))

    private fun read(file: File) = Json.parseToJsonElement(file.readText()).jsonObject

    private fun compare(path: String, want: JsonElement, got: JsonElement) {
        when (want) {
            is JsonObject -> {
                assertEquals(path, want.keys, got.jsonObject.keys)
                want.forEach { (key, value) -> compare("$path.$key", value, got.jsonObject.getValue(key)) }
            }
            is JsonArray -> {
                assertEquals(path, want.size, got.jsonArray.size)
                want.forEachIndexed { i, value -> compare("$path[$i]", value, got.jsonArray[i]) }
            }
            is JsonPrimitive -> {
                val number = want.doubleOrNull.takeUnless { want.isString }
                if (number == null) {
                    assertEquals(path, want, got)
                } else {
                    assertFalse(path, got.jsonPrimitive.isString)
                    assertEquals(path, number, requireNotNull(got.jsonPrimitive.doubleOrNull), 1e-6)
                }
            }
        }
    }

    private fun replay(kind: String, count: Int, project: (String) -> String) {
        assertEquals(setOf("ladder", "signals", "policy"), manifest.keys)
        val directory = fixtures.resolve(kind)
        val names = directory.listFiles()!!.filter { it.extension == "json" }.map { it.nameWithoutExtension }.sorted()
        assertEquals(count, names.size)
        assertEquals(names, manifest.getValue(kind).jsonArray.map { it.jsonPrimitive.content })
        var replies = 0
        var unchanged = 0
        for (name in names) {
            val row = read(directory.resolve("$name.json"))
            assertEquals(JsonPrimitive(name), row.getValue("name"))
            val input: JsonElement
            val expected: JsonElement
            if (kind == "ladder") {
                input = row.getValue("input")
                expected = row.getValue("expected")
            } else {
                val steps = row.getValue("steps").jsonArray.map { it.jsonObject }
                val answers = steps.mapNotNull { step ->
                    val responds = if (kind == "policy") "helper" !in step else "take" in step
                    assertEquals(name, responds, "expected" in step)
                    assertEquals(name, if (responds) 2 else 1, step.size)
                    step["expected"] // JsonNull is an answer; a missing key has no reply.
                }
                replies += answers.size
                unchanged += answers.count { it == JsonNull }
                input = buildJsonObject {
                    if (kind == "policy") put("init", row.getValue("init"))
                    put("steps", JsonArray(steps.map { JsonObject(it - "expected") }))
                }
                expected = if (kind == "policy") {
                    buildJsonObject {
                        put("start", row.getValue("start"))
                        put("changes", JsonArray(answers))
                    }
                } else {
                    assertTrue(name, answers.isNotEmpty())
                    JsonArray(answers)
                }
            }
            val request = input.toString()
            if (name == names.first()) {
                // All request fields in this contract are ASCII, so these are also byte limits.
                val atLimit = request.padEnd(512 * 1024)
                assertEquals(name, "", project("$atLimit "))
                compare(name, expected, Json.parseToJsonElement(project(atLimit)))
            }
            assertEquals(name, "", project(row.toString()))
            val raw = project(request)
            assertTrue(name, raw.isNotEmpty())
            compare(name, expected, Json.parseToJsonElement(raw))
        }
        if (kind == "signals") assertEquals(16, replies)
        if (kind == "policy") {
            assertEquals(358, replies)
            assertEquals(333, unchanged)
        }
    }

    @Test fun completeLadders() = replay("ladder", 13, NativeBridge::projectScreenTierLadder)

    @Test fun everyReceiverTake() = replay("signals", 14, NativeBridge::projectScreenTierSignals)

    @Test fun startsAndAllDecisions() = replay("policy", 29, NativeBridge::projectScreenTierPolicy)

    @Test fun checkJniRefusesMalformedRequestsButAllowsAnEmptyTimeline() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        for (method in listOf("projectScreenTierLadder", "projectScreenTierSignals", "projectScreenTierPolicy")) {
            val bridge = NativeBridge::class.java.getDeclaredMethod(method, String::class.java)
            for (bad in listOf(null, "", "{", "null", "{}", "[]", "\uD800", "{}{}", """{"steps":[{"take":[0]}]}""")) {
                assertEquals(method, "", bridge.invoke(null, bad))
            }
        }
        assertEquals("[]", NativeBridge.projectScreenTierSignals("""{"steps":[]}"""))
    }
}
