package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlin.math.abs
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.double
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class TodoCommentsMapBindingFixtureTest {
    private val tests = File(System.getProperty("persona.repo.root"), "native/app-core/tests")
    private val counts = mapOf("outcome" to 24, "settle" to 3, "write" to 8, "read" to 6, "descriptor" to 9, "gcj02" to 11)

    private fun project(op: String, request: String): String = when (op) {
        "outcome", "settle" -> NativeBridge.projectTodoWrites(request)
        "write", "read" -> NativeBridge.projectComments(request)
        "descriptor", "gcj02" -> NativeBridge.projectMapTiles(request)
        else -> error("unknown operation")
    }

    private fun checkPoint(label: String, expected: JsonElement, actual: JsonElement) {
        assertEquals(label, setOf("lat", "lon"), actual.jsonObject.keys)
        for (key in listOf("lat", "lon")) {
            val value = actual.jsonObject.getValue(key).jsonPrimitive
            assertFalse(label, value.isString)
            assertTrue(label, abs(value.double - expected.jsonObject.getValue(key).jsonPrimitive.double) < 1e-8)
        }
    }

    // fixture-inputs: spec/fixtures/todo-writes spec/fixtures/comments spec/fixtures/map-tiles
    @Test fun all61CasesThroughHostJni() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        val names = Json.parseToJsonElement(tests.resolve("todo_comments_map_manifest.json").readText()).jsonObject
        val process = ProcessBuilder("python3", "-I", tests.resolve("todo_comments_map_cases.py").absolutePath)
            .redirectError(ProcessBuilder.Redirect.INHERIT).start()
        val json = process.inputStream.bufferedReader(Charsets.UTF_8).use { it.readText() }
        assertEquals(0, process.waitFor())
        val cases = Json.parseToJsonElement(json).jsonObject.getValue("cases").jsonObject
        assertEquals(counts.keys, names.keys)
        assertEquals(counts.keys, cases.keys)
        for ((op, count) in counts) {
            val rows = cases.getValue(op).jsonArray.map { it.jsonObject }
            val labels = rows.map { it.getValue("name") }
            assertEquals(count, rows.size)
            assertEquals(count, labels.distinct().size)
            assertEquals(names.getValue(op).jsonArray, labels)
            assertNotEquals(names.getValue(op).jsonArray, labels.reversed())
            for ((i, row) in rows.withIndex()) {
                val label = "$op/$i"
                val request = row.getValue("input").jsonObject
                assertEquals(JsonPrimitive(op), request.getValue("operation"))
                val input = request.toString()
                val raw = project(op, input)
                assertTrue(label, raw.isNotEmpty()) // A successful no-quote result is the four bytes of JSON null.
                val expected = row.getValue("expected")
                val actual = Json.parseToJsonElement(raw)
                if (op == "gcj02") checkPoint(label, expected, actual) else assertEquals(label, expected, actual)
                if (i == 0) {
                    val padded = input + " ".repeat(512 * 1024 - input.encodeToByteArray().size)
                    assertEquals(label, raw, project(op, padded))
                    assertEquals(label, "", project(op, padded + " "))
                }
            }
        }
    }

    @Test fun invalidCallsReturnNonNullEmptyStrings() {
        for (name in listOf("projectTodoWrites", "projectComments", "projectMapTiles")) {
            val method = NativeBridge::class.java.getDeclaredMethod(name, String::class.java)
            for (bad in listOf(null, "", "[", "[]", "null", "{}{}", "{}", """{"operation":"future","input":{}}""")) {
                assertEquals(name, "", method.invoke(null, bad))
            }
        }
        assertEquals("", NativeBridge.projectTodoWrites("""{"operation":"outcome","input":{"status":200}}"""))
        assertEquals("", NativeBridge.projectMapTiles("""{"operation":"gcj02","input":{"lat":30,"lon":"1"}}"""))
        fun read(text: String) = NativeBridge.projectComments("""{"operation":"read","input":{"message":"$text"}}""")
        assertEquals("", read("\uD800"))
        assertEquals("null", read("�"))
        assertEquals("😀", Json.parseToJsonElement(read("> 😀")).jsonObject.getValue("quote").jsonPrimitive.content)
    }
}
