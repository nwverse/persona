package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class DueDecayScrollBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private val tests = root.resolve("native/app-core/tests")
    private val due = Json.parseToJsonElement(root.resolve("spec/fixtures/due-groups/cases.json").readText())
        .jsonObject.getValue("cases").jsonArray

    // The Gradle fixture scanner also tracks spec/fixtures/attention-decay,
    // spec/fixtures/attention-decay-policy and spec/fixtures/screen-input through these references.
    @Test fun completeResultsWithResolvedLocalMidnights() {
        val expand = ProcessBuilder("python3", "-I", tests.resolve("due_decay_scroll_cases.py").absolutePath)
            .redirectError(ProcessBuilder.Redirect.INHERIT).start()
        val data = expand.inputStream.bufferedReader(Charsets.UTF_8).use { it.readText() }
        assertEquals(0, expand.waitFor())
        val doc = Json.parseToJsonElement(data).jsonObject
        val manifest = doc.getValue("manifest").jsonObject
        assertEquals(setOf("due", "wait", "stats", "policy", "valid", "invalid"), manifest.keys)
        val counts = mapOf("due" to 9, "wait" to 9, "stats" to 4, "policy" to 11, "valid" to 9, "invalid" to 6)
        val suites = mapOf(
            "due_board" to "due", "due_personal" to "due", "due_calendar" to "due", "due_join" to "due",
            "due_fallback" to "due", "due_wait" to "wait", "stats" to "stats", "policy" to "policy",
            "decode" to "valid", "encode" to "valid", "invalid" to "invalid",
        )
        val rows = doc.getValue("cases").jsonObject
        assertEquals(suites.keys, rows.keys)
        for ((suite, key) in suites) {
            val cases = rows.getValue(suite).jsonArray
            val names = manifest.getValue(key).jsonArray
            assertEquals(counts.getValue(key), cases.size)
            assertEquals(cases.size, names.distinct().size)
            assertEquals(names, cases.map { it.jsonObject.getValue("name") })
            assertNotEquals(names, names.reversed())
            for ((index, row) in cases.withIndex()) {
                val input = row.jsonObject.getValue("input").jsonObject
                val expected = row.jsonObject.getValue("expected")
                val label = "$suite/${names[index]}"
                if (suite == "due_board") checkCalendar(due[index].jsonObject, input)
                val result = when (key) {
                    "due", "wait" -> NativeBridge.projectDueGroups(input.toString())
                    "stats", "policy" -> NativeBridge.projectAttentionDecay(input.toString())
                    else -> NativeBridge.projectScreenInput(input.toString())
                }
                assertTrue(label, result.isNotEmpty())
                assertEquals(label, expected, Json.parseToJsonElement(result))
            }
            println("JNI $suite: ${cases.size}/${counts.getValue(key)} complete results")
        }
    }

    private fun checkCalendar(source: JsonObject, input: JsonObject) {
        fun JsonObject.text(key: String) = getValue(key).jsonPrimitive.content
        val name = source.text("zone")
        val zone = ZoneId.of(if (name == "Local") "UTC" else name)
        val day = Instant.parse(source.text("now")).atZone(zone).toLocalDate()
        assertEquals(day.atStartOfDay(zone).toInstant(), Instant.parse(input.text("today")))
        val resolved = input.getValue("items").jsonArray
        val original = source.getValue("items").jsonArray
        assertEquals(original.size, resolved.size)
        for ((i, raw) in original.withIndex()) {
            val item = raw.jsonObject
            assertEquals(item.text("id"), resolved[i].jsonObject.text("id"))
            val timed = item["due_at"]?.let { Instant.parse(it.jsonPrimitive.content) }
            val date = timed?.atZone(zone)?.toLocalDate() ?: item["due_date"]?.let { LocalDate.parse(it.jsonPrimitive.content) }
            val due = resolved[i].jsonObject["due"]?.jsonObject
            if (date == null) {
                assertEquals(null, due)
                continue
            }
            requireNotNull(due)
            assertEquals(date.atStartOfDay(zone).toInstant(), Instant.parse(due.text("due_day")))
            assertEquals(timed ?: date.plusDays(1).atStartOfDay(zone).toInstant(), Instant.parse(due.text("due_at")))
            assertEquals((timed == null).toString(), due.text("all_day"))
        }
    }

    @Test fun failureIsNeverANullReferenceOrARecordDiagnostic() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        for (name in listOf("projectDueGroups", "projectAttentionDecay", "projectScreenInput")) {
            val method = NativeBridge::class.java.getDeclaredMethod(name, String::class.java)
            for (bad in listOf(null, "", "[", "[]", "null", "{}", "{}{}", "\uD800", "{\"expected\":{}}")) {
                assertEquals("$name: $bad", "", method.invoke(null, bad))
            }
        }
        assertEquals("", NativeBridge.projectDueGroups("""{"operation":"wait","tried":1}"""))
        assertEquals("null", NativeBridge.projectDueGroups("""{"operation":"wait","now_ms":1,"tried":0}"""))
        assertEquals("", NativeBridge.projectAttentionDecay("""{"policy":{"config":{},"stats":[]}}"""))
        assertEquals("", NativeBridge.projectScreenInput("""{"operation":"decode","hex":"gg"}"""))
        for (delta in listOf("7fc00000", "7f800000", "ff800000")) {
            val input = """{"operation":"decode","hex":"c80101020000000000000000$delta"}"""
            assertEquals("""{"error":"delta"}""", NativeBridge.projectScreenInput(input))
        }
        val encoded = NativeBridge.projectScreenInput("""{"operation":"encode","kind":1,"phase":2,"momentum":0,"dy":-0.0,"dx":0.0}""")
        assertEquals("\"c8010102000000008000000000000000\"", encoded)
    }
}
