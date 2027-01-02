package persona.core.rustcore

import java.io.File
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

/** One caller-timed snapshot per real JNI call. No expected result or case name enters the library. */
class SessionSearchBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText())
    private val corpus = read("spec/fixtures/session-search/cases.json").jsonObject
    private val context = corpus - "cases"

    @Test fun allRankedHitsThroughJni() {
        val names = read("native/app-core/tests/session_search_manifest.json").jsonArray
        val cases = corpus.getValue("cases").jsonArray.map { it.jsonObject }
        assertEquals(32, cases.size)
        assertEquals(32, names.distinct().size)
        assertEquals("ordered manifest", names.toList(), cases.map { it.getValue("name") })
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            val query = case.getValue("input").jsonObject.getValue("query")
            assertEquals(name, case.getValue("query"), query)
            val input = JsonObject(context + ("query" to query))
            val raw = NativeBridge.projectSessionSearch(input.toString())
            assertTrue("$name: JNI rejected valid input", raw.isNotEmpty())
            val actual = Json.parseToJsonElement(raw).jsonArray
            val expected = case.getValue("expected").jsonArray
            assertEquals("$name: complete ranked hits", expected, actual)
            if (expected.isNotEmpty()) {
                val wrong = JsonObject(expected.first().jsonObject + ("score" to JsonPrimitive(-1)))
                assertNotEquals(name, JsonArray(listOf(wrong) + expected.drop(1)), actual)
            } else {
                assertEquals("$name: not a failure string", "[]", raw)
            }
        }
        println("JNI session-search: ${cases.size}/32 complete ordered results")
    }

    @Test fun webCompatibilityThroughJni() {
        val cases = read("spec/fixtures/session-search/web-compat.json").jsonObject.getValue("cases").jsonArray.map { it.jsonObject }
        val names = listOf("legacy_offline_errors", "herdr_display_titles")
        assertEquals(names, cases.map { it.getValue("name").jsonPrimitive.content })
        for (case in cases) {
            val raw = NativeBridge.projectSessionSearch(case.getValue("input").toString())
            val actual = Json.parseToJsonElement(raw).jsonArray
            assertEquals(case.getValue("name").jsonPrimitive.content, case.getValue("expected"), actual)
        }
    }

    @Test fun malformedSnapshotsAreNotEmptySearchResults() {
        val input = context + ("query" to JsonPrimitive("parser"))
        val first = input.getValue("sessions").jsonArray.first()
        for (bad in listOf(
            "not JSON", "[]", "{}", JsonObject(input - "query").toString(),
            """["q","2026-01-01T00:00:00Z",[],{"sessions":[]},[],[]]""",
            JsonObject(input - "pins").toString(),
            JsonObject(input + ("now" to JsonPrimitive("not a date"))).toString(),
            JsonObject(input + ("sessions" to JsonArray(listOf(first, first)))).toString(),
            JsonObject(input + ("expected" to JsonArray(emptyList()))).toString(),
        )) {
            assertEquals("malformed snapshot", "", NativeBridge.projectSessionSearch(bad))
        }
    }
}
