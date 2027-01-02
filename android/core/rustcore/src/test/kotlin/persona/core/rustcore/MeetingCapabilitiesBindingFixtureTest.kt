package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

// No production declaration. Load the exact library provided by the host test task, even in isolation.
private object NativeMeetingReplay {
    init {
        System.load(checkNotNull(System.getProperty("persona.core.library")))
    }

    @JvmStatic external fun projectMeetingEcho(input: String?): String
    @JvmStatic external fun projectMeetingTranscriptionProblems(input: String?): String
    @JvmStatic external fun projectCapabilityMatrix(input: String?): String
}

class MeetingCapabilitiesBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/meeting_capabilities_manifest.json")

    private fun replay(suite: String, doc: JsonObject, count: Int, project: (String?) -> String) {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        val rows = doc.getValue("cases").jsonArray.map { it.jsonObject }
        val names = rows.map { it.getValue("name") }
        assertEquals(count, names.size)
        assertEquals(count, names.distinct().size)
        assertEquals(manifest.getValue(suite).jsonArray, names)
        for ((index, row) in rows.withIndex()) {
            val label = "$suite/${names[index]}"
            val problems = suite == "meeting_transcription_problems"
            val input = if (problems) {
                val key = if ("extension_code" in row) "extension_code" else "problem"
                JsonObject(mapOf(key to row.getValue(key)))
            } else row.getValue("input")
            val expected = if (problems) {
                JsonObject(mapOf("problem" to row.getValue("problem"), "kind" to row.getValue("kind")))
            } else row.getValue("expected")
            val request = input.toString()
            val raw = project(request)
            assertTrue(label, raw.isNotEmpty())
            assertEquals(label, expected, Json.parseToJsonElement(raw))
            if (index == 0) {
                val padded = request + " ".repeat(512 * 1024 - request.encodeToByteArray().size)
                assertEquals(label, raw, project(padded))
                assertEquals(label, "", project(padded + " "))
            }
        }
        for (bad in listOf(null, "", "{", "{}", "[]", "null", "{}{}")) {
            assertEquals(suite, "", project(bad))
        }
    }

    @Test fun all40CasesThroughHostJni() {
        assertEquals(setOf("meeting_echo", "meeting_transcription_problems", "capability_matrix"), manifest.keys)
        replay("meeting_echo", read("spec/fixtures/meeting-echo/cases.json"), 25, NativeMeetingReplay::projectMeetingEcho)
        replay(
            "meeting_transcription_problems", read("spec/fixtures/meeting-transcription-problems/cases.json"), 9,
            NativeMeetingReplay::projectMeetingTranscriptionProblems,
        )
        replay(
            "capability_matrix", read("spec/fixtures/capability-matrix/cases.json"), 6,
            NativeMeetingReplay::projectCapabilityMatrix,
        )
    }

    @Test fun scalarsSurviveJniButInvalidInputDoesNot() {
        fun echo(text: String) = NativeMeetingReplay.projectMeetingEcho(
            """{"line":{"start":0,"end":0,"text":"$text"},"spans":[{"start":0.5,"end":1,"text":"𐐨"}]}""",
        )
        assertEquals("""{"echo":true}""", echo("𐐀"))
        assertEquals("", echo("\uD800"))
        assertEquals("", NativeMeetingReplay.projectMeetingTranscriptionProblems("""{"problem":"x","extension_code":"y"}"""))
        assertEquals("", NativeMeetingReplay.projectCapabilityMatrix("[true,true,true,true,true,true]"))
    }
}
