package persona.core.rustcore

import java.io.File
import java.lang.management.ManagementFactory
import javax.imageio.ImageIO
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.domain.translate.ReplyLanguage

class ReplyLanguageLookColorsBindingFixtureTest {
    private val root = File(System.getProperty("persona.repo.root"))
    private val images = root.resolve("spec/fixtures/look-colors")
    private fun read(file: File) = Json.parseToJsonElement(file.readText()).jsonObject
    private val manifest = read(root.resolve("native/app-core/tests/reply_language_look_colors_manifest.json"))

    private fun cases(domain: String, file: File, count: Int): List<JsonObject> {
        assertEquals(setOf("reply-language", "look-colors"), manifest.keys)
        val names = manifest.getValue(domain).jsonArray.map { it.jsonPrimitive.content }
        assertEquals(count, names.distinct().size)
        assertEquals(count, names.size)
        assertTrue(names.none(String::isEmpty))
        val doc = read(file)
        assertEquals(JsonPrimitive(1), doc.getValue("version"))
        val rows = doc.getValue("cases").jsonArray.map { it.jsonObject }
        assertEquals(names, rows.map { it.getValue("name").jsonPrimitive.content })
        return rows
    }

    private fun result(text: String): JsonElement {
        assertTrue(text.isNotEmpty())
        return Json.parseToJsonElement(text)
    }

    @Test fun repliesMatchEveryOfferAndTheExistingKotlinReader() {
        val rows = cases("reply-language", root.resolve("spec/fixtures/reply-language/cases.json"), 22)
        for (row in rows) {
            val name = row.getValue("name").jsonPrimitive.content
            val actual = result(NativeBridge.projectReplyLanguage(row.getValue("input").toString())).jsonObject
            assertEquals(name, row.getValue("expected"), actual)
            assertNotEquals(name, JsonObject(actual + ("lang" to JsonPrimitive("wrong"))), actual)
            val language = actual.getValue("lang").jsonPrimitive.contentOrNull
            for ((tag, offer) in actual.getValue("offer").jsonObject) {
                assertEquals("$name: $tag", ReplyLanguage.offersTranslation(language, tag), offer.jsonPrimitive.boolean)
            }
        }
        println("JNI reply-language: ${rows.size}/22 complete results and 66 Kotlin offers")
    }

    @Test fun pngsReplayAsStraightRgbaNotArgb() {
        val rows = cases("look-colors", images.resolve("cases.json"), 5)
        for (row in rows) {
            val name = row.getValue("name").jsonPrimitive.content
            val image = ImageIO.read(images.resolve(row.getValue("file").jsonPrimitive.content))
            assertEquals(16, image.width)
            assertEquals(16, image.height)
            // BufferedImage.getRGB returns straight sRGB in the default ARGB model.
            val rgba = ByteArray(16 * 16 * 4)
            var offset = 0
            for (argb in image.getRGB(0, 0, 16, 16, null, 0, 16)) {
                rgba[offset++] = (argb ushr 16).toByte()
                rgba[offset++] = (argb ushr 8).toByte()
                rgba[offset++] = argb.toByte()
                rgba[offset++] = (argb ushr 24).toByte()
            }
            val actual = result(NativeBridge.projectLookColors(rgba))
            assertEquals(name, row.getValue("expected_seed"), actual)
            assertNotEquals(name, JsonPrimitive("#000000"), actual)
        }
        println("JNI look-colors: ${rows.size}/5 decoded PNGs")
    }

    @Test fun failedConversionsAndInvalidBuffersReturnRealEmptyStringsUnderCheckJni() {
        assertTrue(ManagementFactory.getRuntimeMXBean().inputArguments.contains("-Xcheck:jni"))
        for ((name, type) in listOf("projectReplyLanguage" to String::class.java, "projectLookColors" to ByteArray::class.java)) {
            val method = NativeBridge::class.java.getDeclaredMethod(name, type)
            assertEquals(name, "", method.invoke(null, null as Any?))
        }
        for (bad in listOf("{", "null", "{}", "[\"text\"]", """{"text":1}""", """{"text":"","text":""}""",
            """{"text":"","full_size":-1}""", """{"text":"","expected":{}}""")) {
            assertEquals(bad, "", NativeBridge.projectReplyLanguage(bad))
        }
        for (size in listOf(0, 1, 2, 3, 5, 4 * 1024 * 1024 + 4)) {
            assertEquals("size=$size", "", NativeBridge.projectLookColors(ByteArray(size)))
        }
        assertEquals(JsonPrimitive("#787878"), result(NativeBridge.projectLookColors(ByteArray(4))))
        val highBit = byteArrayOf(-1, 42, 7, -55)
        assertEquals(JsonPrimitive("#FF2A07"), result(NativeBridge.projectLookColors(ByteArray(200) { highBit[it % 4] })))
        assertEquals(null, result(NativeBridge.projectReplyLanguage("""{"text":""}""")).jsonObject.getValue("lang").jsonPrimitive.contentOrNull)
    }
}
