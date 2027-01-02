package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/** Exercise the real host library, including returned inverses and the distinction between JSON null and refusal. */
class MeetingProjectionsBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/meeting_projections_manifest.json")

    private fun request(row: JsonObject) = if ("kind" in row) {
        buildJsonObject {
            put("kind", row.getValue("kind"))
            put("input", row.getValue("input"))
        }
    } else row.getValue("input").jsonObject

    private fun checkInverse(row: JsonObject, result: JsonObject) {
        val input = row.getValue("input").jsonObject
        val reverse = input.toMutableMap().apply {
            put("ops", result.getValue("undo"))
            put("edits", result.getValue("edits"))
            put("people", result.getValue("people"))
        }
        val body = buildJsonObject {
            put("kind", row.getValue("kind"))
            put("input", JsonObject(reverse))
        }
        val restored = Json.parseToJsonElement(NativeBridge.projectSpeakersNames(body.toString())).jsonObject
        assertEquals(input.getValue("people"), restored.getValue("people"))
    }

    private fun replay(suite: String, count: Int, method: String, project: (String) -> String) {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        assertEquals(setOf("speakers_names", "minutes_overview", "minutes_debates"), manifest.keys)
        val doc = read("spec/fixtures/${suite.replace('_', '-')}/cases.json")
        assertEquals(JsonPrimitive(1), doc["version"])
        val rows = doc.getValue("cases").jsonArray.map { it.jsonObject }
        val names = rows.map { it.getValue("name").jsonPrimitive.content }
        assertEquals(count, names.size)
        assertEquals(count, names.distinct().size)
        assertEquals(names, manifest.getValue(suite).jsonArray.map { it.jsonPrimitive.content })
        val bridge = NativeBridge::class.java.getDeclaredMethod(method, String::class.java)
        for (bad in listOf(null, "", "[", "{}", "[]", "null", "\uD800", "{\"minutes\":[]}", " ".repeat(512 * 1024 + 1))) {
            assertEquals(method, "", bridge.invoke(null, bad))
        }
        for (row in rows) {
            val name = row.getValue("name").jsonPrimitive.content
            assertEquals(name, "", project(row.toString()))
            val result = Json.parseToJsonElement(project(request(row).toString())).jsonObject
            assertEquals(name, row.getValue("expected"), result)
            assertNotEquals(name, row.getValue("expected"), JsonObject(result - result.keys.first()))
            if (result["verify_undo_roundtrip"]?.jsonPrimitive?.booleanOrNull == true) checkInverse(row, result)
        }
    }

    @Test fun speakerLabelsAndEditBatches() =
        replay("speakers_names", 20, "projectSpeakersNames", NativeBridge::projectSpeakersNames)

    @Test fun overviewRunsAndMarkdown() =
        replay("minutes_overview", 15, "projectMinutesOverview", NativeBridge::projectMinutesOverview)

    @Test fun disagreementsAndMarkdown() =
        replay("minutes_debates", 15, "projectMinutesDebates", NativeBridge::projectMinutesDebates)
}
