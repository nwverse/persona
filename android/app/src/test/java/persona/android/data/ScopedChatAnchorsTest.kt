package persona.android.data

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.chatlist.ChatReadingKey
import persona.core.chatlist.ChatReadingPosition
import java.io.IOException

class ScopedChatAnchorsTest {
    @Test fun slowDiskKeepsOnlyTheLatestPositionPerChatAndRecoversFromWriteFailure() = runTest {
        val release = CompletableDeferred<Unit>()
        val batches = mutableListOf<Map<String, ChatReadingPosition>>()
        val anchors = ScopedChatAnchors("hub", backgroundScope, emptyMap()) { batch ->
            batches += batch
            if (batches.size == 1) {
                release.await()
                throw IOException()
            }
        }
        val first = ChatReadingKey("hub", "first")
        val second = ChatReadingKey("hub", "second")
        anchors.write(first, ChatReadingPosition())
        testScheduler.runCurrent()
        repeat(1024) { anchors.write(first, ChatReadingPosition(offsetPx = it)) }
        anchors.write(second, ChatReadingPosition(offsetPx = 5))
        assertEquals(1023, anchors.read(first)?.offsetPx)
        release.complete(Unit)
        testScheduler.runCurrent()
        assertEquals(2, batches.size)
        assertEquals(mapOf("first" to anchors.read(first), "second" to anchors.read(second)), batches.last())
    }
}
