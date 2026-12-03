package persona.spacepro.remote

import java.io.File
import java.util.concurrent.Executors
import javax.crypto.KeyGenerator
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assert.assertThrows
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class WorkspaceDraftStoreTest {
    @get:Rule val temporary = TemporaryFolder()
    private val secretKey = KeyGenerator.getInstance("AES").apply { init(256) }.generateKey()
    private fun open(hub: String = "A", credential: String = "test-device") =
        WorkspaceDraftStore.forKey(temporary.root, hub, credential, secretKey)
    private fun write(store: WorkspaceDraftStore, key: String, value: String?, time: Long) {
        store.applyChange(buildJsonObject {
            put("key", key)
            if (value == null) put("value", JsonNull) else put("value", value)
            put("changedAt", time)
        }.toString())
    }

    @Test fun reopenRestoresSamePairingButNeitherOtherHubsNorReplacementDevices() {
        val route = "draft:m/s"
        write(open(), route, "私人中文草稿", 10)
        assertEquals("私人中文草稿", Json.parseToJsonElement(open().snapshot()).jsonObject.getValue(route).jsonPrimitive.content)
        assertEquals("{}", open("B").snapshot())
        assertEquals("{}", open("A", "new-device").snapshot())
        val records = temporary.root.walk().filter(File::isFile).toList()
        assertEquals(1, records.size)
        assertFalse(records.single().readBytes().decodeToString().contains("私人中文草稿"))
        assertFalse(records.single().absolutePath.contains("test-device"))
    }

    @Test fun aLateSaveCannotBringBackASentDraftAndAnotherSessionIsUntouched() {
        val first = open()
        val second = open()
        write(first, "draft:m/first", "before send", 20)
        write(second, "draft:m/other", "independent", 21)
        write(first, "draft:m/first", null, 30)
        write(second, "draft:m/first", "arrived late", 25)
        val entries = Json.parseToJsonElement(open().snapshot()).jsonObject
        assertEquals(setOf("draft:m/other"), entries.keys)
        assertEquals("independent", entries.getValue("draft:m/other").jsonPrimitive.content)
    }

    @Test fun separateWritersDoNotReplaceAnEntirePairingsDraftMap() {
        val writers = Executors.newFixedThreadPool(4)
        try {
            val jobs = (1..8).map { n -> writers.submit { write(open(), "quote:m/s$n", "quoted $n", n.toLong()) } }
            jobs.forEach { it.get() }
        } finally {
            writers.shutdown()
        }
        assertEquals(8, Json.parseToJsonElement(open().snapshot()).jsonObject.size)
        assertThrows(IllegalArgumentException::class.java) { write(open(), "persona.token", "unrelated", 1) }
        assertTrue(temporary.root.walk().none { it.name.endsWith(".tmp") })
    }
}
