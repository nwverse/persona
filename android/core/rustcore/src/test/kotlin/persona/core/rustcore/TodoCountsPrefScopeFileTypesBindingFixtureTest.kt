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
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.generated.TodoPlaces

class TodoCountsPrefScopeFileTypesBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/todo_counts_pref_scope_file_types_manifest.json")

    private fun cases(domain: String, path: String, count: Int): List<JsonObject> {
        assertEquals(setOf("todo-counts", "pref-scope", "file-types"), manifest.keys)
        val doc = read(path)
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        val cases = doc.getValue("cases").jsonArray.map { it.jsonObject }
        val names = cases.map { it.getValue("name").jsonPrimitive.content }
        assertEquals(count, cases.size)
        assertEquals(count, names.distinct().size)
        assertTrue(names.none(String::isEmpty))
        assertEquals(names, manifest.getValue(domain).jsonArray.map { it.jsonPrimitive.content })
        return cases
    }

    private fun result(text: String): JsonElement {
        assertTrue("unexpected failure sentinel", text.isNotEmpty())
        return Json.parseToJsonElement(text)
    }

    // Match TodoCountsFallbackTests.filed: order supplies only the section, never a count or a rank.
    private fun filed(input: JsonObject, order: JsonObject): JsonObject {
        val sections = mutableMapOf<String, String>()
        for ((section, ids) in order) for (id in ids.jsonArray) {
            check(sections.put(id.jsonPrimitive.content, section) == null)
        }
        val rows = input.getValue("todos").jsonArray.map { item ->
            val t = item.jsonObject
            val id = t.getValue("id")
            val section = checkNotNull(sections.remove(id.jsonPrimitive.content))
            val done = t.getValue("done_at") != JsonNull
            val ask = t["ask"]?.jsonObject
            val delivery = t["delivery"]?.jsonObject
            val deferred = ask?.get("outcome") == JsonPrimitive("decide") && ask["for_briefing"] == JsonPrimitive(true)
            buildJsonObject {
                put("id", id)
                put("section", section)
                put("closed", done && (section == "just_finished" || section == "done"))
                put("quiet", t.getValue("quiet"))
                t["part_of"]?.let { put("part_of", it) }
                t["project"]?.let { put("project", it) }
                put("reason", if (deferred) "can_wait" else if (ask != null) "owner_decides" else "rest")
                ask?.get("for_briefing")?.let { put("for_briefing", it) }
                put("ask_present", !done && !ask?.get("asked_at")?.jsonPrimitive?.content.isNullOrEmpty())
                put("supervision_needs_user", t["supervision"]?.jsonObject?.get("state") == JsonPrimitive("needs_user"))
                put("delivery_owner", delivery?.get("unblock") == JsonPrimitive("user") &&
                    delivery["state"]?.jsonPrimitive?.content in listOf("pr", "merged", "off"))
            }
        }
        assertTrue(sections.isEmpty())
        return buildJsonObject {
            put("rows", JsonArray(rows))
            input["projects"]?.let { put("projects", it) }
        }
    }

    @Test fun filedRowsMatchBothCountsAndTheEntirePlacesAnswer() {
        val cases = cases("todo-counts", "spec/fixtures/todo-counts/todo_counts.json", 11)
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            val expected = case.getValue("expected").jsonObject
            val input = filed(case.getValue("input").jsonObject, expected["order"]?.jsonObject ?: JsonObject(emptyMap()))
            val text = NativeBridge.projectTodoCounts(input.toString())
            val actual = result(text).jsonObject
            assertEquals(name, expected.getValue("counts"), actual.getValue("counts"))
            assertEquals(name, expected.getValue("places"), actual)
            val decoded = Json.decodeFromString<TodoPlaces>(text)
            assertEquals(name, decoded.counts.needsYou, decoded.places.first().needsYou)
            assertNotEquals(name, JsonObject(actual + ("places" to JsonArray(emptyList()))), actual)
        }
        println("JNI todo-counts: ${cases.size}/11 complete counts and ordered places")
    }

    @Test fun anImmediateStepAlertsItsHeldParentAndParentProjectOnce() {
        val rows = """[
            {"id":"s","part_of":"p","section":"needs_you","closed":false,"quiet":false,"project":"child"},
            {"id":"p","section":"needs_you","closed":false,"quiet":false,"reason":"can_wait","ask_present":true,"project":"book"},
            {"id":"t","part_of":"p","section":"needs_you","closed":false,"quiet":false,"project":"child"}
        ]"""
        val hub = Json.decodeFromString<TodoPlaces>(NativeBridge.projectTodoCounts("""{"rows":$rows}"""))
        assertEquals(1, hub.counts.needsYou)
        assertEquals(1, hub.counts.sections.needsYou)
        assertEquals(listOf("all", "today", "upcoming", "project:book"), hub.places.map { it.id })
        assertEquals(listOf(1, 0, 0, 1), hub.places.map { it.needsYou })
        val fallback = NativeBridge.projectTodoCounts("""{"reader":"apple_fallback","rows":$rows}""")
        assertEquals(0, Json.decodeFromString<TodoPlaces>(fallback).counts.needsYou)
    }

    @Test fun mergingScopesCarriedStepsAndKeepsBothProjects() {
        val text = NativeBridge.projectTodoCounts(
            """{"managers":[
                {"manager":"one","rows":[
                    {"id":"p","section":"working","closed":false,"quiet":false,"project":"book"},
                    {"id":"s","part_of":"p","section":"needs_you","closed":false,"quiet":false},
                    {"id":"todo_od_s","part_of":"p","section":"needs_you","closed":false,"quiet":false,"project":"book"}]},
                {"manager":"two","rows":[
                    {"id":"s","part_of":"p","section":"needs_you","closed":false,"quiet":false,"project":"book"}]}
            ]}""",
        )
        val actual = Json.decodeFromString<TodoPlaces>(text)
        assertEquals(3, actual.counts.open)
        assertEquals(2, actual.counts.needsYou)
        assertEquals(1, actual.counts.inProgress)
        assertEquals(listOf(null, null, null, "one", "two"), actual.places.map { it.manager })
        assertEquals(listOf(2, 0, 0, 1, 1), actual.places.map { it.needsYou })
    }

    @Test fun snapshotsReplayResolutionOrderedBatchAndCompleteDrift() {
        val cases = cases("pref-scope", "spec/fixtures/pref-scope/cases.json", 9)
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            val input = case.getValue("input").jsonObject
            val expected = case.getValue("expected").jsonObject
            val pref = input.getValue("preference").jsonObject
            assertEquals(name, expected, result(NativeBridge.projectPrefScope(input.toString())))
            for (op in listOf("resolve_all", "drift")) {
                val request = buildJsonObject {
                    put("enabled", input.getValue("enabled"))
                    put("operation", op)
                    put("preferences", JsonArray(listOf(pref)))
                }
                val items = when {
                    op == "resolve_all" -> listOf(expected)
                    !case.getValue("expected_drift").jsonPrimitive.boolean -> emptyList()
                    else -> listOf(JsonObject(expected + pref.filterKeys { it == "account_value" || it == "device_value" }))
                }
                val actual = result(NativeBridge.projectPrefScope(request.toString()))
                assertEquals("$name: $op", buildJsonObject { put("items", JsonArray(items)) }, actual)
                assertNotEquals(name, JsonNull, actual)
            }
        }
        println("JNI pref-scope: ${cases.size}/9 single, list and drift results")
    }

    @Test fun probesAreRawBytesAndEmptyIsText() {
        val names = manifest.getValue("file-types").jsonArray.map { it.jsonPrimitive.content }
        assertEquals(listOf("typescript.ts", "segment.ts"), names)
        for ((i, file) in names.withIndex()) {
            val bytes = root.resolve("spec/fixtures/file-types/$file").readBytes()
            assertTrue(bytes.size >= 576)
            for (n in listOf(512, 576, bytes.size)) {
                assertEquals(file, JsonPrimitive(if (i == 0) "text/typescript" else "video/mp2t"),
                    result(NativeBridge.projectFileTypes(bytes.copyOf(n))))
            }
        }
        val m2ts = ByteArray(197).also { it[4] = 0x47; it[196] = 0x47 }
        assertEquals(JsonPrimitive("video/mp2t"), result(NativeBridge.projectFileTypes(m2ts)))
        assertEquals(JsonPrimitive(""), result(NativeBridge.projectFileTypes(m2ts.copyOf(196))))
        assertEquals(JsonPrimitive("text/typescript"), result(NativeBridge.projectFileTypes(byteArrayOf())))
        assertEquals(JsonPrimitive("text/typescript"), result(NativeBridge.projectFileTypes(byteArrayOf(-16, -112))))
        assertEquals(JsonPrimitive(""), result(NativeBridge.projectFileTypes(byteArrayOf(-19, -96))))
        for ((i, ext) in listOf(".ts", ".mts", ".cts", ".TS", "x.ts", "ts", ".tsx", ".m2ts").withIndex()) {
            assertEquals(ext, JsonPrimitive(i < 3), result(NativeBridge.projectFileTypesExt("""{"ext":"$ext"}""")))
        }
        println("JNI file-types: ${names.size}/2 whole files, both probe sizes, 8 extensions")
    }

    @Test fun checkJniRejectsNullAndMalformedInputsWithNonNullEmptyStrings() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        for (name in listOf("projectTodoCounts", "projectPrefScope", "projectFileTypesExt", "projectFileTypes")) {
            val type = if (name == "projectFileTypes") ByteArray::class.java else String::class.java
            val method = NativeBridge::class.java.getDeclaredMethod(name, type)
            assertEquals(name, "", method.invoke(null, null as Any?))
            if (type == String::class.java) for (bad in listOf("", "null", "{}", "[]", "{", "{}{}")) {
                assertEquals("$name: $bad", "", method.invoke(null, bad))
            }
        }
        assertEquals("", NativeBridge.projectTodoCounts("""{"rows":[],"rows":[]}"""))
        assertEquals("", NativeBridge.projectTodoCounts("""{"rows":[],"expected":{}}"""))
        val future = """{"key":"device.theme","policy":"future","account_value":"future","device_value":"light"}"""
        assertEquals("", NativeBridge.projectPrefScope("""{"enabled":true,"preference":$future}"""))
        val off = result(NativeBridge.projectPrefScope("""{"preference":$future}""")).jsonObject
        assertEquals(JsonPrimitive("light"), off.getValue("effective_value"))
        assertEquals("", NativeBridge.projectFileTypesExt("""{"ext":[]}"""))
        assertEquals("", NativeBridge.projectFileTypes(ByteArray(65537)))
        assertEquals("\"\"", NativeBridge.projectFileTypes(byteArrayOf(0)))
    }
}
