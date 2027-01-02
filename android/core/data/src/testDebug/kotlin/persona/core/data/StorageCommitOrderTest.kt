package persona.core.data

import androidx.room.Room
import java.io.File
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import persona.core.contracts.HubScope
import persona.core.contracts.Item
import persona.core.contracts.SessionKey

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class StorageCommitOrderTest {
    @get:Rule val temporary = TemporaryFolder()

    @Test fun concurrentSavesAndClearsLeaveTheSameColdWindowAsRoom() = runBlocking {
        val database = Room.inMemoryDatabaseBuilder(RuntimeEnvironment.getApplication(), ItemsDatabase::class.java).build()
        val pairing = HubScope("owner", "first")
        val key = SessionKey("machine", "session")
        val directory = temporary.newFolder()
        val cache = SessionItemsCache(database, pairing)
        val enabled = StorageAdapters.enabled
        StorageAdapters.enabled = true
        StorageAdapters.open(cache, pairing, directory)
        val observer = requireNotNull(StorageAdapters.observer(cache))
        try {
            val input = CachedChat(listOf(Item("answer", 1, role = "assistant", kind = "text")), "rev", 1, false)
            repeat(12) { i ->
                val first = async(Dispatchers.IO) { if (i % 2 == 0) cache.save(key, input) else cache.clear(key) }
                val second = async(Dispatchers.IO) { if (i % 2 == 0) cache.clear(key) else cache.save(key, input) }
                first.await()
                second.await()
                val stored = cache.load(key)
                ShadowStorageDiagnostics.awaitIdle()
                val files = File(directory, "persona-core/chats").listFiles().orEmpty().filter { it.name.endsWith(".bin") }
                assertEquals("iteration $i", if (stored.items.isEmpty()) 0 else 1, files.size)
                assertTrue(stored == CachedChat() || stored == input)
            }
            assertEquals(36, observer.comparisons)
        } finally {
            StorageAdapters.close(cache)
            StorageAdapters.enabled = enabled
            database.close()
        }
    }
}
