package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class SessionProviderInboxBindingFixtureTest {
    private val tests = File(System.getProperty("persona.repo.root"), "native/app-core/tests")
    private val counts = mapOf("detail" to 21, "errors" to 18, "server" to 14, "encode" to 7, "links" to 54,
        "presence" to 6, "options" to 1)

    private fun project(op: String, input: String) = when (op) {
        "detail", "errors", "server" -> NativeBridge.projectSessionInfo(input)
        "encode", "links" -> NativeBridge.projectProviderImportLink(input)
        "presence", "options" -> NativeBridge.projectInboxSources(input)
        else -> error("unknown suite")
    }

    // fixture-inputs: spec/fixtures/session-info spec/fixtures/provider-import-link spec/fixtures/inbox-sources
    @Test fun all121ProjectionsIncludingCompleteRowsFragmentsDraftsAndNotes() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        val manifest = Json.parseToJsonElement(tests.resolve("session_provider_inbox_manifest.json").readText()).jsonObject
        val process = ProcessBuilder("python3", "-I", tests.resolve("session_provider_inbox_cases.py").absolutePath)
            .redirectError(ProcessBuilder.Redirect.INHERIT).start()
        val json = process.inputStream.bufferedReader(Charsets.UTF_8).use { it.readText() }
        assertEquals(0, process.waitFor())
        val cases = Json.parseToJsonElement(json).jsonObject.getValue("cases").jsonObject
        assertEquals(counts.keys, cases.keys)
        assertEquals(counts.keys, manifest.keys)
        for ((op, count) in counts) {
            val rows = cases.getValue(op).jsonArray.map { it.jsonObject }
            val names = rows.map { it.getValue("name") }
            assertEquals(count, rows.size)
            assertEquals(count, names.distinct().size)
            assertEquals(manifest.getValue(op).jsonArray, names)
            if (count > 1) assertNotEquals(manifest.getValue(op).jsonArray, names.reversed())
            for ((index, row) in rows.withIndex()) {
                val label = "$op/$index"
                val input = row.getValue("input").jsonObject
                assertEquals(JsonPrimitive(op), input.getValue("operation"))
                val request = input.toString()
                val raw = project(op, request)
                assertTrue(label, raw.isNotEmpty())
                val result = Json.parseToJsonElement(raw)
                val expected = row.getValue("expected")
                assertTrue(label, result == expected)
                if (op == "encode") {
                    // Object equality alone ignores key order in the compact payload.
                    assertTrue(label, result.jsonObject.getValue("payload").toString() == expected.jsonObject.getValue("payload").toString())
                }
                if (index == 0) {
                    val padded = request + " ".repeat(512 * 1024 - request.encodeToByteArray().size)
                    assertTrue(label, raw == project(op, padded))
                    assertEquals(label, "", project(op, padded + " "))
                }
            }
        }
    }

    @Test fun badRequestsReturnNonNullEmptyStringsEvenForNullOrBrokenUtf16() {
        for (name in listOf("projectSessionInfo", "projectProviderImportLink", "projectInboxSources")) {
            val method = NativeBridge::class.java.getDeclaredMethod(name, String::class.java)
            for (bad in listOf(null, "", "[", "{}{}", "[]", "null", "{}", """{"operation":"unknown","input":{}}""")) {
                assertEquals(name, "", method.invoke(null, bad))
            }
        }
        assertEquals("", NativeBridge.projectSessionInfo("""{"operation":"detail","input":{"lookup":true}}"""))
        assertEquals("", NativeBridge.projectInboxSources("""{"operation":"options","input":[]}"""))
        fun paste(c: Char) = NativeBridge.projectProviderImportLink("""{"operation":"links","input":{"text":"$c"}}""")
        assertEquals("", paste('\uD800'))
        assertTrue(paste('\uFFFD').isNotEmpty())
    }
}
