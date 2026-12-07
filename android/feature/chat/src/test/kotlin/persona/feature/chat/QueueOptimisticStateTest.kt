package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.SessionKey

class QueueOptimisticStateTest {
    private val baseKey = QueueSnapshotKey(
        sessionKey = SessionKey("box", "s1"),
        own = 3,
        queued = listOf("first", "second", "third"),
    )

    @Test fun deleteAndEditHideTargetRowImmediatelyAndRollbackOnFailure() {
        val initial = QueueOptimisticState()
        val (held, holdId) = initial.begin(baseKey, queueKeep(baseKey.own, 1))
        assertTrue(held.isActiveFor(baseKey))
        assertEquals(listOf(0, 2), held.visibleOwnIndices(baseKey))

        val rolledBack = held.release(holdId)
        assertFalse(rolledBack.isActiveFor(baseKey))
        assertNull(rolledBack.hold)
        assertEquals(listOf(0, 1, 2), rolledBack.visibleOwnIndices(baseKey))
    }

    @Test fun deletingLastOwnItemHidesAllOwnRowsAndRollsBackCleanly() {
        val single = QueueSnapshotKey(SessionKey("box", "s1"), own = 1, queued = listOf("only"))
        val (held, holdId) = QueueOptimisticState().begin(single, queueKeep(1, 0))
        assertTrue(held.isActiveFor(single))
        assertEquals(emptyList<Int>(), held.visibleOwnIndices(single))

        val rolledBack = held.release(holdId)
        assertEquals(listOf(0), rolledBack.visibleOwnIndices(single))
    }

    @Test fun ownCountShrinkReleasesHoldEvenWhenQueuedStringsStayIdentical() {
        val twoOwn = QueueSnapshotKey(SessionKey("box", "s1"), own = 2, queued = listOf("alpha", "beta"))
        val (held, _) = QueueOptimisticState().begin(twoOwn, queueKeep(2, 0))
        assertEquals(listOf(1), held.visibleOwnIndices(twoOwn))

        // Relayed count rises (or agent consumes an item) shrinking own from 2 to 1 with identical strings.
        val shrunk = twoOwn.copy(own = 1)
        assertFalse(held.isActiveFor(shrunk))
        assertEquals(listOf(0), held.visibleOwnIndices(shrunk))

        val reconciled = held.reconcile(shrunk)
        assertNull(reconciled.hold)
        assertEquals(listOf(0), reconciled.visibleOwnIndices(shrunk))
    }

    @Test fun sessionKeyChangeReleasesHoldEvenWithIdenticalQueueAndOwnCount() {
        val (held, _) = QueueOptimisticState().begin(baseKey, queueKeep(3, 0))
        val otherSession = baseKey.copy(sessionKey = SessionKey("box", "s2"))

        assertFalse(held.isActiveFor(otherSession))
        assertEquals(listOf(0, 1, 2), held.visibleOwnIndices(otherSession))
        assertNull(held.reconcile(otherSession).hold)
    }

    @Test fun staleReleaseIdDoesNotClearNewerHold() {
        val (first, firstId) = QueueOptimisticState().begin(baseKey, queueKeep(3, 0))
        val (second, secondId) = first.begin(baseKey, queueKeep(3, 2))

        val afterStaleRelease = second.release(firstId)
        assertTrue(afterStaleRelease.isActiveFor(baseKey))
        assertEquals(listOf(0, 1), afterStaleRelease.visibleOwnIndices(baseKey))

        val afterCurrentRelease = afterStaleRelease.release(secondId)
        assertFalse(afterCurrentRelease.isActiveFor(baseKey))
        assertEquals(listOf(0, 1, 2), afterCurrentRelease.visibleOwnIndices(baseKey))
    }

    @Test fun outOfBoundsIndicesAreFilteredAndNeverExposeInvalidIndices() {
        val twoOwn = QueueSnapshotKey(SessionKey("box", "s1"), own = 2, queued = listOf("a", "b"))
        val (held, _) = QueueOptimisticState().begin(twoOwn, listOf(-1, 0, 2, 5))
        assertEquals(listOf(0), held.visibleOwnIndices(twoOwn))
    }

    @Test fun sendNowOptimisticOrderMatchesRuntimeAndTerminalSemantics() {
        assertEquals(emptyList<Int>(), sendNowOptimisticOrder(own = 3, isRuntime = false))
        assertEquals(listOf(1, 2), sendNowOptimisticOrder(own = 3, isRuntime = true))
        assertEquals(emptyList<Int>(), sendNowOptimisticOrder(own = 1, isRuntime = true))
        assertEquals(emptyList<Int>(), sendNowOptimisticOrder(own = 0, isRuntime = true))
    }
}
