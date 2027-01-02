package persona.core.data

import java.io.File
import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import persona.core.contracts.HubScope
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.domain.FixtureReader
import persona.core.rustcore.CoreHost
import persona.core.rustcore.RustCore
import persona.core.rustcore.wire.Config
import persona.core.rustcore.wire.ListOp

class ShadowStorageAdapterTest {
    @get:Rule val temporary = TemporaryFolder()
    private val owner = HubScope("hub", "generation")
    private val key = SessionKey("m/a", "b|c")
    private val reports = ConcurrentLinkedQueue<StorageDifference>()
    private val directory by lazy { temporary.newFolder() }
    private fun adapter() = ShadowStorageAdapter(owner, directory, reports::add)
    private fun row(id: String, seq: Int) = Item(id = id, seq = seq, role = "user", kind = "text", text = "private body")
    private fun chatPath() = "chats/${snapshotHash(key.machineId)}__${snapshotHash(key.sessionId)}.bin"
    private fun rows(items: List<Item>) = items.map { ItemRow(owner.path, key.machineId, key.sessionId, it.seq, 0, it.id, JsonCodec.encodeToString(it)) }

    private class MemoryChatCache : ChatItemsCache {
        val stored = mutableMapOf<SessionKey, CachedChat>()
        override suspend fun load(session: SessionKey): CachedChat = stored[session] ?: CachedChat()
        override suspend fun save(session: SessionKey, snapshot: CachedChat) { stored[session] = snapshot }
    }

    @Test fun realWorkerReopensEverySharedWindowAndKeepsRepeatedKeys() = runBlocking {
        val cases = FixtureReader.read("cache-window")
        assertEquals(7, cases.size)
        val first = adapter()
        for ((_, case) in cases) {
            val items = case.getValue("items").jsonArray
            val byId = items.associateBy { it.jsonObject.getValue("id").jsonPrimitive.content }
            val expected = case.getValue("expected_ids").jsonArray.mapIndexed { i, value ->
                val id = value.jsonPrimitive.content
                ListOp.Insert(i.toUInt(), id, byId.getValue(id).toString())
            }
            first.replay(key, items.toString(), "history", 12, expected, case.getValue("has_more").jsonPrimitive.boolean)
        }
        val duplicate = """{ "id":"first", "id":false, "seq":1, "kind":"text", "role":"assistant" }"""
        first.replay(key, "[$duplicate]", "rewound", 1, listOf(ListOp.Insert(0u, "first", duplicate)), false)
        first.close().await()
        assertEquals(8, first.comparisons)
        assertEquals(emptyList<StorageDifference>(), reports.toList())
    }

    @Test fun comparesActualRoomCutAndFreshReadsWithoutReplacingTheKotlinResult() = runBlocking {
        val items = (1..4).map { row("id-$it", it) }
        val result = CachedChat(items, "private-history", 4, false)
        val rows = items.map { ItemRow(owner.path, key.machineId, key.sessionId, it.seq, 0, it.id, JsonCodec.encodeToString(it)) }
        val first = adapter()
        first.saved(key, result, items, rows)
        first.close().await()
        assertEquals(listOf(StorageDifference.HasMore, StorageDifference.Window), reports.toList())
        reports.clear()
        val second = adapter()
        second.loaded(key, result.copy(items = items.takeLast(2), hasMore = true))
        second.cleared(key)
        second.loaded(key, CachedChat())
        second.close().await()
        assertEquals(3, second.comparisons)
        assertTrue(reports.toString(), reports.isEmpty())
        assertEquals(4, result.items.size)
    }

    @Test fun launchRoundTripComparesOnlyTheFirstPaintFieldsAndFencesClosedPairings() = runBlocking {
        val first = adapter()
        val other = ShadowStorageAdapter(HubScope("hub", "other"), temporary.newFolder(), reports::add)
        val value = """[ {"session_id":"one","title":"private title","title":"last"} ]"""
        first.list("sessions", value, true)
        first.list("machines", "[{\"id\":1}]", true)
        first.list("interactions", "[]", true)
        first.list("preferences", "private token", true)
        other.list("sessions", "[]", true)
        first.close().await()
        assertEquals(3, first.comparisons)
        assertTrue(File(directory, "snapshot.bin").isFile)
        first.list("sessions", "[]", true)
        other.list("sessions", "[]", false)
        other.close().await()
        assertEquals(2, other.comparisons)
        val restarted = adapter()
        restarted.list("sessions", value, false)
        restarted.list("machines", "[{\"id\":1}]", false)
        restarted.window(1, listOf(Session(sessionId = "one", title = "last")))
        restarted.list("sessions", "private token", false)
        restarted.close().await()
        assertEquals(4, restarted.comparisons)
        assertEquals(listOf(StorageDifference.Sessions), reports.toList())
        assertEquals(3, first.comparisons)
    }

    @Test fun failureAndBackpressureNeverPassMessagesOrExceptionsToTheSink() = runBlocking {
        val started = CountDownLatch(1)
        val resume = CountDownLatch(1)
        val threads = ConcurrentLinkedQueue<Thread>()
        val caller = Thread.currentThread()
        val adapter = ShadowStorageAdapter(owner, directory, { difference ->
            threads.add(Thread.currentThread())
            reports.add(difference)
            error("private sink failure")
        }) { _: CoreHost ->
            threads.add(Thread.currentThread())
            started.countDown()
            check(resume.await(10, TimeUnit.SECONDS))
            error("private path and credentials")
        }
        try {
            repeat(20) { adapter.list("sessions", "private body", true) }
            assertTrue(started.await(5, TimeUnit.SECONDS))
            assertFalse(adapter.close().isCompleted)
        } finally {
            resume.countDown()
            adapter.close().await()
        }
        assertEquals(1, threads.distinct().size)
        assertFalse(threads.contains(caller))
        assertEquals(listOf(StorageDifference.Unavailable, StorageDifference.Busy), reports.toList())
        assertEquals(0, adapter.comparisons)
    }

    @Test fun clearSurvivesAFullQueueAndNoPreClearTailReturnsAfterRestart() = runBlocking {
        val entered = CountDownLatch(1)
        val resume = CountDownLatch(1)
        val blocked = ShadowStorageAdapter(owner, directory, reports::add) { host ->
            entered.countDown()
            check(resume.await(10, TimeUnit.SECONDS))
            RustCore(Config(), host)
        }
        val item = """{"id":"item","seq":1,"kind":"text"}"""
        try {
            repeat(9) { blocked.replay(key, "[$item]", "rev", 1, listOf(ListOp.Insert(0u, "item", item)), false) }
            assertTrue(entered.await(5, TimeUnit.SECONDS))
            blocked.cleared(key)
        } finally {
            resume.countDown()
            blocked.close().await()
        }
        assertEquals(9, blocked.comparisons)
        val restarted = adapter()
        restarted.loaded(key, CachedChat())
        restarted.close().await()
        assertEquals(1, restarted.comparisons)
        assertEquals(listOf(StorageDifference.Busy), reports.toList())
    }

    @Test fun pairingBindingMirrorsListWritesAndFencesLateCallsBeforeErasure() = runBlocking {
        val items = object : ChatItemsCache {
            override suspend fun load(session: SessionKey) = CachedChat()
            override suspend fun save(session: SessionKey, snapshot: CachedChat) = Unit
        }
        val lists = ListSnapshotStore(temporary.newFolder())
        StorageAdapters.open(items, owner, directory)
        StorageAdapters.bind(items, lists)
        val observer = requireNotNull(StorageAdapters.observer(lists))
        assertNotNull(StorageAdapters.observer(items))
        try {
            val raw = """[{"session_id":"first"},{"session_id":"second"}]"""
            lists.write("sessions", raw)
            assertEquals(raw, lists.read("sessions"))
            assertEquals("first", lists.sessionWindow(1)!!.single().sessionId)
        } finally {
            StorageAdapters.close(items)
        }
        assertEquals(if (StorageAdapters.enabled) 3 else 0, observer.comparisons)
        assertEquals(null, StorageAdapters.observer(lists))
        assertEquals(null, StorageAdapters.observer(items))
        assertTrue(directory.deleteRecursively())
        observer.cleared(key)
        ShadowStorageDiagnostics.awaitIdle()
        assertFalse(directory.exists())
    }

    @Test fun corruptBinFilesAreQuarantinedWithEnumOnlyDifferencesAndRecoverOnNextWrite() = runBlocking {
        val chatItems = listOf(row("id-1", 1), row("id-2", 2))
        val snapshot = CachedChat(chatItems, "history", 2, false)
        val launch = """[{"session_id":"one","title":"private title"}]"""
        for (fault in listOf("magic", "crc", "truncated")) {
            for (target in listOf("chat", "launch")) {
                reports.clear()
                val shadow = temporary.newFolder()
                val nativeLists = ListSnapshotStore(temporary.newFolder())
                val nativeCache = MemoryChatCache()
                nativeCache.save(key, snapshot)
                nativeLists.write("sessions", launch)
                val first = ShadowStorageAdapter(owner, shadow, reports::add)
                first.saved(key, snapshot, chatItems, rows(chatItems))
                first.list("sessions", launch, true)
                first.close().await()
                assertTrue("$fault/$target seed reports=$reports", reports.isEmpty())
                val chatFile = File(shadow, chatPath())
                val launchFile = File(shadow, "snapshot.bin")
                assertTrue(chatFile.isFile)
                assertTrue(launchFile.isFile)
                assertTrue(File(shadow, "manifest.json").isFile)
                val file = if (target == "chat") chatFile else launchFile
                val good = file.readBytes()
                val damaged = when (fault) {
                    "magic" -> good.copyOf().also { it[0] = (it[0].toInt() xor 1).toByte() }
                    "crc" -> good.copyOf().also { it[it.lastIndex] = (it[it.lastIndex].toInt() xor 1).toByte() }
                    else -> good.copyOfRange(0, 5)
                }
                file.writeBytes(damaged)
                val quarantine = File(file.path + ".corrupt-1")
                reports.clear()
                val second = ShadowStorageAdapter(owner, shadow, reports::add)
                if (target == "chat") {
                    second.loaded(key, snapshot)
                    second.list("sessions", launch, false)
                    ShadowStorageDiagnostics.awaitIdle()
                    assertEquals(listOf(StorageDifference.MissingChat), reports.toList())
                } else {
                    second.list("sessions", launch, false)
                    second.loaded(key, snapshot)
                    ShadowStorageDiagnostics.awaitIdle()
                    assertEquals(listOf(StorageDifference.MissingLaunch), reports.toList())
                }
                assertFalse(file.exists())
                assertTrue(quarantine.isFile)
                assertTrue(damaged.contentEquals(quarantine.readBytes()))
                assertEquals(snapshot, nativeCache.load(key))
                assertEquals(launch, nativeLists.read("sessions"))
                reports.clear()
                if (target == "chat") second.saved(key, snapshot, chatItems, rows(chatItems))
                else second.list("sessions", launch, true)
                second.close().await()
                assertTrue("$fault/$target recovery reports=$reports", reports.isEmpty())
                assertFalse(quarantine.exists())
                val third = ShadowStorageAdapter(owner, shadow, reports::add)
                third.loaded(key, snapshot)
                third.list("sessions", launch, false)
                third.close().await()
                assertEquals(2, third.comparisons)
                assertTrue("$fault/$target restart reports=$reports", reports.isEmpty())
                assertEquals(snapshot, nativeCache.load(key))
                assertEquals(launch, nativeLists.read("sessions"))
            }
        }
    }

    @Test fun newerManifestVersionsAreRefusedWithoutRewritingFilesAndKeepNativeReadsIntact() = runBlocking {
        val chatItems = listOf(row("id-1", 1), row("id-2", 2))
        val snapshot = CachedChat(chatItems, "history", 2, false)
        val launch = """[{"session_id":"one","title":"private title"}]"""
        for (field in listOf("envelope_version", "content_version")) {
            reports.clear()
            val shadow = temporary.newFolder()
            val nativeLists = ListSnapshotStore(temporary.newFolder())
            val nativeCache = MemoryChatCache()
            nativeCache.save(key, snapshot)
            nativeLists.write("sessions", launch)
            val first = ShadowStorageAdapter(owner, shadow, reports::add)
            first.saved(key, snapshot, chatItems, rows(chatItems))
            first.list("sessions", launch, true)
            first.close().await()
            assertTrue("$field seed reports=$reports", reports.isEmpty())
            val manifest = File(shadow, "manifest.json")
            val launchFile = File(shadow, "snapshot.bin")
            val chatFile = File(shadow, chatPath())
            val parsed = Json.parseToJsonElement(manifest.readText()).jsonObject
            assertEquals(owner.path, parsed.getValue("scope").jsonPrimitive.content)
            assertEquals("1", parsed.getValue("envelope_version").jsonPrimitive.content)
            assertEquals("1", parsed.getValue("content_version").jsonPrimitive.content)
            val original = manifest.readText()
            assertTrue(original.contains("\"$field\":1"))
            manifest.writeText(original.replace("\"$field\":1", "\"$field\":2"))
            val manifestBytes = manifest.readBytes()
            val launchBytes = launchFile.readBytes()
            val chatBytes = chatFile.readBytes()
            reports.clear()
            val second = ShadowStorageAdapter(owner, shadow, reports::add)
            second.loaded(key, snapshot)
            second.list("sessions", launch, false)
            second.saved(key, snapshot, chatItems, rows(chatItems))
            second.list("sessions", launch, true)
            second.close().await()
            assertEquals(
                listOf(StorageDifference.MissingChat, StorageDifference.MissingLaunch,
                    StorageDifference.MissingChat, StorageDifference.MissingLaunch),
                reports.toList(),
            )
            assertTrue(manifestBytes.contentEquals(manifest.readBytes()))
            assertTrue(launchBytes.contentEquals(launchFile.readBytes()))
            assertTrue(chatBytes.contentEquals(chatFile.readBytes()))
            assertEquals(setOf("manifest.json", "snapshot.bin", "chats"), shadow.list()!!.toSet())
            assertEquals(listOf(chatFile.name), File(shadow, "chats").list()!!.toList())
            assertFalse(File(launchFile.path + ".corrupt-1").exists())
            assertFalse(File(chatFile.path + ".corrupt-1").exists())
            assertEquals(snapshot, nativeCache.load(key))
            assertEquals(launch, nativeLists.read("sessions"))
        }
    }

    @Test fun interruptedTemporaryFilesAreRemovedWithoutDisturbingCommittedFilesOrNativeReads() = runBlocking {
        reports.clear()
        val chatItems = listOf(row("id-1", 1), row("id-2", 2))
        val snapshot = CachedChat(chatItems, "history", 2, false)
        val launch = """[{"session_id":"one","title":"private title"}]"""
        val shadow = temporary.newFolder()
        val nativeLists = ListSnapshotStore(temporary.newFolder())
        val nativeCache = MemoryChatCache()
        nativeCache.save(key, snapshot)
        nativeLists.write("sessions", launch)
        val first = ShadowStorageAdapter(owner, shadow, reports::add)
        first.saved(key, snapshot, chatItems, rows(chatItems))
        first.list("sessions", launch, true)
        first.close().await()
        assertTrue(reports.isEmpty())
        val manifest = File(shadow, "manifest.json")
        val launchFile = File(shadow, "snapshot.bin")
        val chatFile = File(shadow, chatPath())
        val manifestBytes = manifest.readBytes()
        val launchBytes = launchFile.readBytes()
        val chatBytes = chatFile.readBytes()
        val temps = listOf(
            File(shadow, "manifest.json.tmp"),
            File(shadow, "snapshot.bin.tmp"),
            File(shadow, "${chatPath()}.tmp"),
        )
        for (file in temps) file.writeBytes("partial".toByteArray())
        val unrelated = listOf(File(shadow, "other.tmp"), File(shadow, "chats/unrelated.tmp"))
        for (file in unrelated) file.writeBytes("partial".toByteArray())
        reports.clear()
        val second = ShadowStorageAdapter(owner, shadow, reports::add)
        second.loaded(key, snapshot)
        second.list("sessions", launch, false)
        second.close().await()
        assertEquals(2, second.comparisons)
        assertTrue(reports.toString(), reports.isEmpty())
        for (file in temps) assertFalse(file.name, file.exists())
        for (file in unrelated) assertTrue(file.name, file.isFile)
        assertTrue(manifestBytes.contentEquals(manifest.readBytes()))
        assertTrue(launchBytes.contentEquals(launchFile.readBytes()))
        assertTrue(chatBytes.contentEquals(chatFile.readBytes()))
        assertEquals(snapshot, nativeCache.load(key))
        assertEquals(launch, nativeLists.read("sessions"))
    }
}
