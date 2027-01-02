package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.generated.TodoWait
import persona.core.contracts.generated.TodoWaitKind

class TimelineWaitOnboardingBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/timeline_wait_onboarding_manifest.json")

    private fun cases(key: String, path: String, count: Int): List<JsonObject> {
        assertEquals(setOf("timeline_highlights", "star_seq", "todo_wait", "onboarding"), manifest.keys)
        val doc = read(path)
        if (key != "onboarding") assertEquals(JsonPrimitive(1), doc["version"])
        val cases = doc.getValue("cases").jsonArray.map { it.jsonObject }
        val names = cases.map { it.getValue("name").jsonPrimitive.content }
        assertEquals(count, cases.size)
        assertEquals(count, names.distinct().size)
        assertTrue(names.none(String::isEmpty))
        val ordered = manifest.getValue(key).jsonArray.map { it.jsonPrimitive.content }
        assertEquals(ordered, names)
        assertNotEquals(ordered, names.reversed())
        return cases
    }

    private fun result(label: String, text: String): JsonElement {
        assertTrue("$label: native failure", text.isNotEmpty())
        return Json.parseToJsonElement(text)
    }

    @Test fun turnMetadataAndColdStars() {
        val turns = cases("timeline_highlights", "spec/fixtures/timeline-highlights/cases.json", 7)
        val stars = cases("star_seq", "spec/fixtures/timeline-highlights/star-seq-cases.json", 3)
        for (row in turns + stars) {
            val name = row.getValue("name").jsonPrimitive.content
            val projected = NativeBridge.projectTimelineHighlights(row.getValue("input").toString())
            assertEquals(name, row.getValue("expected"), result(name, projected))
        }
        val old = """{"inputs":[{"id":"a","seq":1,"marks":["conclusion","error","decision","needs_you"],"origin":"conversation","changed_files":4}],"stars":[{"item_id":"a"}]}"""
        val canonical = """{"inputs":[{"id":"a","seq":1,"marks":["needs_you","starred","decision","conclusion"],"origin":"relay"}]}"""
        assertEquals(Json.parseToJsonElement(canonical), result("old node", NativeBridge.projectTimelineHighlights(old)))
        println("JNI timeline_highlights: 7/7 transcripts and 3/3 cold overlays")
    }

    @Test fun waitMatchesTheGeneratedReaderIncludingNull() {
        val kinds = mutableSetOf<TodoWaitKind>()
        for (row in cases("todo_wait", "spec/fixtures/todo-wait/todo_wait.json", 14)) {
            val name = row.getValue("name").jsonPrimitive.content
            val text = NativeBridge.projectTodoWait(row.getValue("input").toString())
            val got = result(name, text)
            assertEquals(name, row.getValue("expected").jsonObject.getValue("wait"), got)
            if (got == JsonNull) {
                assertEquals(name, "null", text)
            } else {
                val wait = Json.decodeFromString(TodoWait.serializer(), text)
                assertEquals(name, got, Json.parseToJsonElement(Json.encodeToString(TodoWait.serializer(), wait)))
                kinds += wait.kind
            }
        }
        assertEquals(TodoWaitKind.ALL.toSet(), kinds)
        println("JNI todo_wait: 14/14, including nine kinds and a successful null")
    }

    @Test fun ownerScopedTraces() {
        var commands = 0
        var replies = 0
        for (row in cases("onboarding", "spec/fixtures/onboarding/cases.json", 8)) {
            val name = row.getValue("name").jsonPrimitive.content
            val ops = row.getValue("operations").jsonArray.map { it.jsonObject }
            val input = buildJsonObject {
                put("enabled", row.getValue("enabled"))
                put("operations", JsonArray(ops.map { op -> JsonObject(op.filterKeys { !it.startsWith("want_") }) }))
            }
            val got = result(name, NativeBridge.projectOnboarding(input.toString()))
            val owners = mutableMapOf<String, MutableMap<String, JsonPrimitive>>()
            val expected = ops.filter { it.getValue("op") != JsonPrimitive("restart") }.map { op ->
                val steps = owners.getOrPut(op.getValue("owner").jsonPrimitive.content) {
                    listOf("computer", "claude", "model", "first_message").associateWith { JsonPrimitive("pending") }.toMutableMap()
                }
                if (op.getValue("want_enabled").jsonPrimitive.boolean && !op.getValue("want_duplicate").jsonPrimitive.boolean) {
                    op["step"]?.let {
                        steps[it.jsonPrimitive.content] = JsonPrimitive(if (op["op"] == JsonPrimitive("skip")) "skipped" else "completed")
                    }
                }
                op["want_step"]?.let { assertEquals(name, op.getValue("want_step_status"), steps[it.jsonPrimitive.content]) }
                buildJsonObject {
                    put("steps", JsonObject(steps.toMap()))
                    for (key in listOf("enabled", "status", "next", "writes", "duplicate")) put(key, op.getValue("want_$key"))
                    op["want_receipt"]?.let { put("receipt", it) }
                }
            }
            assertEquals(name, JsonArray(expected), got)
            commands += ops.size
            replies += expected.size
        }
        assertEquals(34, commands)
        assertEquals(31, replies)
        println("JNI onboarding: 8/8 traces, 31 replies and three restarts")
    }

    @Test fun checkJniFailureSentinels() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        for (name in listOf("projectTimelineHighlights", "projectTodoWait", "projectOnboarding")) {
            val method = NativeBridge::class.java.getDeclaredMethod(name, String::class.java)
            for (bad in listOf(null, "", "[", "[]", "null", "{}", "{}{}", "{\"expected\":{}}")) {
                assertEquals("$name: $bad", "", method.invoke(null, bad))
            }
        }
        assertEquals("", NativeBridge.projectTimelineHighlights("""{"items":[],"items":[]}"""))
        assertEquals("", NativeBridge.projectTodoWait("""{"now":"local","todo":{"id":"t","title":"T"}}"""))
        assertEquals("", NativeBridge.projectOnboarding("""{"enabled":true,"operations":[{"op":"restart","want_writes":0}]}"""))
        assertEquals("[]", NativeBridge.projectOnboarding("""{"enabled":false,"operations":[]}"""))
    }
}
