package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import java.time.Instant
import java.time.ZoneId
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

class MessageProjectionBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private val tests = root.resolve("native/app-core/tests")
    private fun read(file: File) = Json.parseToJsonElement(file.readText()).jsonObject

    // Gradle tracks spec/fixtures/forward, spec/fixtures/time-rule and spec/fixtures/input-clip as test inputs.
    @Test fun completeHostReplay() {
        val manifest = read(tests.resolve("message_projection_manifest.json"))
        assertEquals(setOf("forward", "time_rule", "input_clip"), manifest.keys)
        val expand = ProcessBuilder("python3", "-I", tests.resolve("message_projection_cases.py").absolutePath)
            .redirectError(ProcessBuilder.Redirect.INHERIT).start()
        val data = expand.inputStream.bufferedReader(Charsets.UTF_8).use { it.readText() }
        assertEquals(0, expand.waitFor())
        val cases = Json.parseToJsonElement(data).jsonObject
        assertEquals(setOf("forward", "time_rule", "go", "sdk"), cases.keys)
        val timeRows = read(root.resolve("spec/fixtures/time-rule/cases.json")).getValue("cases").jsonArray
        for ((suite, entries) in cases) {
            val clip = suite == "go" || suite == "sdk"
            val names = manifest.getValue(if (clip) "input_clip" else suite).jsonArray
            val count = if (clip) 21 else 12
            assertEquals(count, names.distinct().size)
            assertEquals(count, entries.jsonArray.size)
            val actualNames = entries.jsonArray.map { it.jsonObject.getValue("name") }
            assertEquals(names, actualNames)
            assertNotEquals(names, actualNames.reversed())
            for ((i, entry) in entries.jsonArray.withIndex()) {
                val label = "$suite/${names[i].jsonPrimitive.content}"
                val input = entry.jsonObject.getValue("input").jsonObject
                val expected = entry.jsonObject.getValue("expected")
                val result = when (suite) {
                    "forward" -> NativeBridge.projectForward(input.toString())
                    "time_rule" -> {
                        val source = timeRows[i].jsonObject.getValue("input").jsonObject
                        val zone = ZoneId.of(source.getValue("time_zone").jsonPrimitive.content)
                        fun day(key: String): JsonArray {
                            val d = Instant.parse(source.getValue(key).jsonPrimitive.content).atZone(zone)
                            return JsonArray(listOf(d.year, d.monthValue, d.dayOfMonth).map { JsonPrimitive(it) })
                        }
                        val calendar = JsonObject(mapOf("source" to JsonPrimitive("local"), "at" to day("at"), "now" to day("now")))
                        val local = NativeBridge.projectTimeRule(JsonObject(input + ("calendar" to calendar)).toString())
                        assertEquals(label, expected, Json.parseToJsonElement(local))
                        NativeBridge.projectTimeRule(input.toString())
                    }
                    else -> {
                        assertEquals(label, JsonPrimitive(suite), input["encoding"])
                        NativeBridge.projectInputClip(input.toString())
                    }
                }
                assertTrue(label, result.isNotEmpty())
                if (clip) {
                    assertTrue(label, result.toByteArray(Charsets.UTF_8).size <= 24576)
                    assertEquals(label, expected.jsonPrimitive.content, result)
                } else {
                    assertEquals(label, expected, Json.parseToJsonElement(result))
                }
            }
            println("JNI $suite: $count/$count complete results")
        }
    }

    @Test fun failuresAreRealEmptyStringsUnderCheckJni() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        for (name in listOf("projectForward", "projectTimeRule", "projectInputClip")) {
            val method = NativeBridge::class.java.getDeclaredMethod(name, String::class.java)
            for (bad in listOf(null, "", "[", "[]", "null", "{}", "{}{}", "{\"expected\":{}}")) {
                assertEquals("$name: $bad", "", method.invoke(null, bad))
            }
        }
        assertEquals("", NativeBridge.projectForward("""{"operation":"budget","count":31}"""))
        assertEquals("", NativeBridge.projectTimeRule("""{"at":"now","now":"now","calendar":{"source":"timestamps"}}"""))
        assertEquals("", NativeBridge.projectInputClip("""{"encoding":"sdk","json":"{"}"""))
        assertEquals("{}", NativeBridge.projectInputClip("""{"encoding":"go","json":"{}"}"""))
        assertEquals("null", NativeBridge.projectInputClip("""{"encoding":"sdk","json":"null"}"""))
    }
}
