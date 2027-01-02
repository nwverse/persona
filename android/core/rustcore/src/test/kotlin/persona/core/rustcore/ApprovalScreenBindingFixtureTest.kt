package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class ApprovalScreenBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private fun read(path: String) = Json.parseToJsonElement(root.resolve(path).readText()).jsonObject
    private val manifest = read("native/app-core/tests/approval_screen_manifest.json")

    private fun cases(suite: String, count: Int): List<JsonObject> {
        assertEquals(setOf("ios_current", "unified", "screen_link", "screen_video"), manifest.keys)
        val policy = suite == "ios_current" || suite == "unified"
        val doc = when (suite) {
            "ios_current" -> read("spec/fixtures/approval/ios_current.json")
            "unified" -> read("spec/fixtures/approval/unified.json")
            "screen_link" -> read("spec/fixtures/screen-link/messages.json")
            "screen_video" -> read("spec/fixtures/screen-video/messages.json")
            else -> error("Unknown suite: $suite")
        }
        assertEquals(JsonPrimitive(1), doc[if (policy) "schema_version" else "version"])
        val rows = doc.getValue("cases").jsonArray.map { it.jsonObject }
        val names = rows.map { it.getValue("name") }
        assertEquals(count, names.size)
        assertEquals(count, names.distinct().size)
        assertEquals(manifest.getValue(suite).jsonArray, names)
        return rows
    }

    @Test fun bothApprovalProfilesKeepNullDistinctFromFalseAndOmission() {
        for (profile in listOf("ios_current", "unified")) {
            for (row in cases(profile, 40)) {
                val raw = NativeBridge.projectApprovalPolicy(row.getValue("input").toString())
                assertEquals(row["name"].toString(), row["expected"], Json.parseToJsonElement(raw))
                assertEquals("", NativeBridge.projectApprovalPolicy(row.toString()))
            }
        }
    }

    private fun frames(suite: String, count: Int, exactCount: Int, project: (String) -> String) {
        val rows = cases(suite, count)
        assertEquals(exactCount, rows.count { it.getValue("exact").jsonPrimitive.boolean })
        for (row in rows) {
            val name = row.getValue("name").jsonPrimitive.content
            val input = row.getValue("input").jsonObject
            val expected = row.getValue("expected").jsonObject
            assertEquals(name, expected, Json.parseToJsonElement(project(input.toString())))
            val hex = input.getValue("frame_hex").jsonPrimitive.content
            val message = buildJsonObject {
                for ((key, value) in expected) put(key, value)
                if (suite == "screen_link" && expected["type"] == JsonPrimitive("unknown")) {
                    put("body_hex", hex.drop(10))
                }
            }
            val encoded = project(buildJsonObject { put("encode", message) }.toString())
            if (row.getValue("exact").jsonPrimitive.boolean) {
                assertEquals(name, input, Json.parseToJsonElement(encoded))
            }
            assertEquals(name, expected, Json.parseToJsonElement(project(encoded)))
            for (bad in listOf(hex.dropLast(2), hex + "00", "00000000")) {
                assertEquals(name, "", project(buildJsonObject { put("frame_hex", bad) }.toString()))
            }
        }
    }

    @Test fun linkFramesInBothDirections() = frames("screen_link", 17, 14, NativeBridge::projectScreenLink)

    @Test fun videoFramesInBothDirections() = frames("screen_video", 20, 8, NativeBridge::projectScreenVideo)

    @Test fun checkJniRefusalsDoNotPoisonTheNextCallOrRoundUnsignedOffsets() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        for ((method, suite) in mapOf(
            "projectApprovalPolicy" to "ios_current",
            "projectScreenLink" to "screen_link",
            "projectScreenVideo" to "screen_video",
        )) {
            val bridge = NativeBridge::class.java.getDeclaredMethod(method, String::class.java)
            val row = cases(suite, manifest.getValue(suite).jsonArray.size).first()
            val raw = row.getValue("input").toString()
            for (bad in listOf(null, "", "[", "null", "{}", "[]", "\uD800", "$raw{}", "{\"expected\":$raw}")) {
                assertEquals(method, "", bridge.invoke(null, bad))
            }
            assertEquals(row["expected"], Json.parseToJsonElement(bridge.invoke(null, raw) as String))
        }
        assertEquals("", NativeBridge.projectScreenVideo("""{"encode":{"type":"update","pause":true}}"""))
        assertEquals("", NativeBridge.projectScreenLink("""{"encode":{"type":"attach","token":"t","extra":1}}"""))
        val ping = """{"frame_hex":"0000000906ffffffffffffffff"}"""
        val max = """{"type":"ping","value":18446744073709551615}"""
        assertEquals(Json.parseToJsonElement(max), Json.parseToJsonElement(NativeBridge.projectScreenLink(ping)))
        assertEquals(ping, NativeBridge.projectScreenLink("""{"encode":$max}"""))
        assertEquals("", NativeBridge.projectScreenLink("""{"encode":{"type":"ping","value":18446744073709551616}}"""))
    }
}
