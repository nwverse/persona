package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

private object NativeHandoffReplay {
    init {
        System.load(checkNotNull(System.getProperty("persona.core.library")))
    }

    @JvmStatic external fun projectPortHalfclose(input: String?): String
    @JvmStatic external fun projectHandoffTodoSync(input: String?): String
    @JvmStatic external fun projectPlanSnapshot(input: String?): String
}

class HalfcloseHandoffPlanBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/halfclose_handoff_plan_manifest.json")

    private fun replay(
        rows: JsonElement,
        names: JsonElement,
        count: Int,
        project: (String?) -> String,
        input: (JsonObject) -> JsonElement = { it.getValue("input") },
    ) {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        val cases = rows.jsonArray.map { it.jsonObject }
        assertEquals(count, cases.size)
        assertEquals(count, names.jsonArray.distinct().size)
        assertEquals(names.jsonArray, cases.map { it.getValue("name") })
        for ((i, row) in cases.withIndex()) {
            val name = row.getValue("name").jsonPrimitive.content
            val raw = input(row).toString()
            val result = project(raw)
            assertTrue(name, result.isNotEmpty())
            assertEquals(name, row.getValue("expected"), Json.parseToJsonElement(result))
            if (i == 0) {
                val padded = raw + " ".repeat(512 * 1024 - raw.encodeToByteArray().size)
                assertEquals(name, result, project(padded))
                assertEquals(name, "", project(padded + " "))
                assertEquals(name, "", project(row.toString()))
            }
        }
        for (bad in listOf(null, "", "{", "{}", "[]", "null", "{}{}")) assertEquals("", project(bad))
    }

    @Test fun halfCloseFrames() {
        assertEquals(setOf("port_halfclose", "handoff_todo_sync", "plan_snapshot"), manifest.keys)
        val doc = read("spec/fixtures/port-halfclose/control_frames.json")
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        assertEquals(JsonPrimitive(256), doc.getValue("max_bytes"))
        assertEquals(JsonPrimitive("persona-port-halfclose.1"), doc.getValue("subprotocol"))
        val names = manifest.getValue("port_halfclose").jsonObject
        assertEquals(setOf("control", "sequence"), names.keys)
        for ((op, count) in mapOf("control" to 20, "sequence" to 5)) {
            replay(doc.getValue("${op}_cases"), names.getValue(op), count, NativeHandoffReplay::projectPortHalfclose) { row ->
                val input = row.getValue(if (op == "control") "input" else "frames")
                JsonObject(mapOf("operation" to JsonPrimitive(op), "input" to input))
            }
        }
        assertEquals("", NativeHandoffReplay.projectPortHalfclose("""{"operation":"control","input":"${'\uD800'}"}"""))
    }

    @Test fun handoffEvidence() {
        val doc = read("spec/fixtures/handoff-todo-sync/cases.json")
        assertEquals(JsonPrimitive(2000), doc.getValue("grace_ms"))
        replay(doc.getValue("cases"), manifest.getValue("handoff_todo_sync"), 11, NativeHandoffReplay::projectHandoffTodoSync)
    }

    @Test fun rawPlanReceipts() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        val cases = read("native/app-core/tests/plan_receipts_manifest.json").getValue("cases").jsonArray
        assertEquals(9, cases.size)
        for (entry in cases) {
            val row = entry.jsonObject
            val name = row.getValue("name").jsonPrimitive.content
            // Preserve duplicate keys; only the output is decoded as an object.
            val result = NativeHandoffReplay.projectPlanSnapshot(row.getValue("raw").jsonPrimitive.content)
            assertTrue(name, result.isNotEmpty())
            assertEquals(name, row.getValue("expected"), Json.parseToJsonElement(result))
        }
    }

    @Test fun revisions() {
        val doc = read("spec/fixtures/plan-snapshot/cases.json")
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        replay(doc.getValue("cases"), manifest.getValue("plan_snapshot"), 7, NativeHandoffReplay::projectPlanSnapshot)
        val call = """{"tool_use_id":"p","tool":"update_plan","input":{"plan":[]},"result":"Plan updated"}"""
        assertEquals(
            Json.parseToJsonElement("""{"plan_snapshots":[{"items":[],"done":0,"total":0},null]}"""),
            Json.parseToJsonElement(NativeHandoffReplay.projectPlanSnapshot("""{"calls":[$call,$call]}""")),
        )
    }
}
