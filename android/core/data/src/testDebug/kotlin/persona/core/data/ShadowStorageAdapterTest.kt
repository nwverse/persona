package persona.core.data

import java.io.File
import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.encodeToString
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
}
