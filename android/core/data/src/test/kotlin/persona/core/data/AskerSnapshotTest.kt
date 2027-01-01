package persona.core.data

import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import persona.core.domain.tasks.KeptAsker

/** Which sessions keep their cards out of the main chat, as a pairing keeps it on the phone (#51926). */
class AskerSnapshotTest {
    @get:Rule val folder = TemporaryFolder()

    @Test fun itIsReadBackByItsPairingAlone() = runBlocking {
        val mine = ListSnapshotStore(folder.newFolder("a")).askerCache()
        assertNull(mine.read())
        val kept = listOf(KeptAsker("box", "h", hidden = true), KeptAsker("box", "s", space = "0f"))
        mine.write(kept)
        assertEquals(kept, mine.read())
        assertNull(ListSnapshotStore(folder.newFolder("b")).askerCache().read())
        folder.root.resolve("a").deleteRecursively()
        assertNull("gone with the pairing's folder", mine.read())
    }

    @Test fun whatCannotBeReadIsNothing() = runBlocking {
        val store = ListSnapshotStore(folder.root)
        store.write("main-chat-askers", "{")
        assertNull(store.askerCache().read())
    }
}
