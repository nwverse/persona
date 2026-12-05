package persona.platform.notify

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.generated.ExtensionAlertCategory
import persona.core.contracts.generated.ExtensionAlertCategories
import persona.core.contracts.generated.ExtensionAlertCategoryID
import persona.core.contracts.generated.ExtensionAlertPriority
import persona.core.contracts.generated.ExtensionID
import java.io.IOException
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

/**
 * Round-3 GPT finding for PR #23066: alerts arrive from EVERY connected hub group (`ConnectionRuntime.events`
 * merges all groups), but the previous coordinator reconciled only the selected group's hello generation and the
 * selected hub's list; `ExtensionNotificationChannels.plan` then deleted every absent `ext.*` channel. Selecting a
 * category-empty Hub A deleted Hub B's channels even though B stayed connected and could alert.
 *
 * These tests hold the replacement design: [ExtensionChannelUnionTracker] keeps the last successful snapshot per
 * live connection, gates any union apply (and therefore any deletion) on global authority, retains snapshots on
 * fetch failure, fences superseded generations, and [collectExtensionChannelUnions] drives it from the full key
 * list. The tracker tests are pure JVM; the collector tests use the same StateFlow/latch style as the old trigger
 * test so a slow fetch can be driven deterministically.
 */
class ExtensionChannelUnionReconciliationTest {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)

    @After fun tearDown() {
        scope.cancel()
    }

    private fun category(extension: String, id: String = "cat", title: String = id) = ExtensionAlertCategory(
        extension = ExtensionID(extension),
        extensionName = extension,
        id = ExtensionAlertCategoryID(id),
        title = title,
        priority = ExtensionAlertPriority.P1,
    )

    private fun key(
        connectionId: String,
        generation: Long = 1,
        features: Set<String> = setOf(ExtensionNotificationChannels.FEATURE),
        helloKnown: Boolean = true,
    ) = ExtensionChannelConnection(connectionId, generation, features, helloKnown)

    private fun awaitUntil(timeoutMs: Long = 5_000, condition: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (condition()) return
            Thread.sleep(10)
        }
        throw AssertionError("condition not met within ${timeoutMs}ms")
    }

    // --- Pure tracker: the deletion-safety state machine -------------------------------------------

    @Test fun unionOfTwoLiveHubsKeepsBothSnapshotsAndDedupsSharedChannel() {
        val tracker = ExtensionChannelUnionTracker()
        val toFetch = tracker.updateKeys(listOf(key("hub-a"), key("hub-b")))
        assertEquals(setOf("hub-a", "hub-b"), toFetch.map { it.connectionId }.toSet())

        assertNull("no union before every live connection settles", tracker.recordResult(key("hub-a"), listOf(category("ext-a", "a-cat"))))
        val union = tracker.recordResult(key("hub-b"), listOf(category("ext-b", "b-cat")))
        requireNotNull(union)
        assertEquals(
            setOf("ext.ext-a.a-cat", "ext.ext-b.b-cat"),
            union.map { ExtensionNotificationChannels.channelId(it.extension.raw, it.id.raw) }.toSet(),
        )
        assertTrue(tracker.isAuthoritative())
    }

    @Test fun categoryEmptySelectedHubDoesNotDeleteOtherConnectedHubChannels() {
        // The exact blocking scenario: Hub A is selected and answers a successful EMPTY list; Hub B is connected
        // with its own categories. Reconciling A's list alone would delete B's channels; the union must keep them.
        val tracker = ExtensionChannelUnionTracker()
        tracker.updateKeys(listOf(key("hub-a"), key("hub-b")))
        // A's empty 2xx list is authoritative for A (its own stale channels may go), but B has not reported yet.
        assertNull(tracker.recordResult(key("hub-a"), emptyList()))
        val union = requireNotNull(tracker.recordResult(key("hub-b"), listOf(category("ext-b", "b-cat"))))

        val existingDeviceChannels = listOf(
            "ext.ext-a.old-cat",   // A no longer lists any category: A's own channel is deletable.
            "ext.ext-b.b-cat",     // B still lists it: must survive.
            "alert",
        )
        val plan = ExtensionNotificationChannels.plan(existingDeviceChannels, union)
        assertEquals(listOf("ext.ext-a.old-cat"), plan.delete)
        assertEquals(listOf("ext.ext-b.b-cat"), plan.rename.map { it.id })
    }

    @Test fun failedRefetchRetainsThePriorSnapshotAndStillReconcilesTheUnion() {
        val tracker = ExtensionChannelUnionTracker()
        tracker.updateKeys(listOf(key("hub-a", generation = 1)))
        val first = requireNotNull(tracker.recordResult(key("hub-a", generation = 1), listOf(category("ext-a", "a-cat"))))
        assertEquals(listOf("ext.ext-a.a-cat"), first.map { ExtensionNotificationChannels.channelId(it.extension.raw, it.id.raw) })

        // A replacement socket gets generation 2; its fetch fails (network/500). The generation is unsettled but
        // the last good snapshot is retained, so the union stays complete and reconciliation (incl. deletion) may run.
        tracker.updateKeys(listOf(key("hub-a", generation = 2)))
        val retained = tracker.recordResult(key("hub-a", generation = 2), null)
        requireNotNull(retained)
        assertEquals(listOf("ext.ext-a.a-cat"), retained.map { ExtensionNotificationChannels.channelId(it.extension.raw, it.id.raw) })
        assertTrue(tracker.isAuthoritative())
    }

    @Test fun firstContactFailureBlocksReconciliationUntilThatHubSucceeds() {
        // Startup ordering: A fails its first fetch (no retained snapshot) while B succeeds. Applying now would
        // reconcile against an incomplete union and could delete A's pre-existing channels from an earlier process.
        val tracker = ExtensionChannelUnionTracker()
        tracker.updateKeys(listOf(key("hub-a"), key("hub-b")))
        assertNull(tracker.recordResult(key("hub-a"), null))
        assertNull(tracker.recordResult(key("hub-b"), listOf(category("ext-b", "b-cat"))))
        assertFalse(tracker.isAuthoritative())
        assertNull(tracker.unionIfAuthoritative())

        // A later generation (reconnect/hello) retries and succeeds; the union becomes authoritative.
        tracker.updateKeys(listOf(key("hub-a", generation = 2), key("hub-b", generation = 1)))
        val union = requireNotNull(tracker.recordResult(key("hub-a", generation = 2), listOf(category("ext-a", "a-cat"))))
        assertEquals(2, union.size)
    }

    @Test fun supersededGenerationResultIsFencedWithoutOverwritingTheSnapshot() {
        val tracker = ExtensionChannelUnionTracker()
        tracker.updateKeys(listOf(key("hub-a", generation = 1)))
        // A newer key set (socket replacement) supersedes generation 1 while its fetch is still in flight.
        tracker.updateKeys(listOf(key("hub-a", generation = 2)))
        // The stale gen-1 answer must be ignored entirely.
        assertNull(tracker.recordResult(key("hub-a", generation = 1), listOf(category("stale", "old"))))
        assertFalse(tracker.union().any { it.extension.raw == "stale" })
        val union = requireNotNull(tracker.recordResult(key("hub-a", generation = 2), listOf(category("ext-a", "fresh"))))
        assertEquals(listOf("ext.ext-a.fresh"), union.map { ExtensionNotificationChannels.channelId(it.extension.raw, it.id.raw) })
    }

    @Test fun helloLessReconnectingConnectionBlocksAuthorityUntilItsHelloReturns() {
        val tracker = ExtensionChannelUnionTracker()
        // A's socket is reopening: the app still lists the group but with helloKnown=false.
        tracker.updateKeys(listOf(key("hub-a", helloKnown = false), key("hub-b")))
        assertNull(tracker.recordResult(key("hub-b"), listOf(category("ext-b", "b-cat"))))
        assertFalse(tracker.isAuthoritative())

        tracker.updateKeys(listOf(key("hub-a", generation = 3), key("hub-b")))
        val union = requireNotNull(tracker.recordResult(key("hub-a", generation = 3), listOf(category("ext-a", "a-cat"))))
        assertEquals(setOf("ext.ext-a.a-cat", "ext.ext-b.b-cat"), union.map { ExtensionNotificationChannels.channelId(it.extension.raw, it.id.raw) }.toSet())
    }

    @Test fun featureLessOldHubDoesNotBlockTheUnion() {
        val tracker = ExtensionChannelUnionTracker()
        val toFetch = tracker.updateKeys(listOf(
            key("old-hub", features = emptySet()),
            key("new-hub"),
        ))
        assertEquals(listOf("new-hub"), toFetch.map { it.connectionId })
        val union = requireNotNull(tracker.recordResult(key("new-hub"), listOf(category("ext-new", "c"))))
        assertEquals(listOf("ext.ext-new.c"), union.map { ExtensionNotificationChannels.channelId(it.extension.raw, it.id.raw) })
    }

    @Test fun removedGroupLeavesTheUnionAndItsChannelsBecomeDeletable() {
        val tracker = ExtensionChannelUnionTracker()
        tracker.updateKeys(listOf(key("hub-a"), key("hub-b")))
        tracker.recordResult(key("hub-a"), listOf(category("ext-a", "a-cat")))
        tracker.recordResult(key("hub-b"), listOf(category("ext-b", "b-cat")))
        assertEquals(2, tracker.union().size)

        // Hub B's group is forgotten/closed and leaves the live set.
        tracker.updateKeys(listOf(key("hub-a")))
        val union = requireNotNull(tracker.unionIfAuthoritative())
        assertEquals(listOf("ext.ext-a.a-cat"), union.map { ExtensionNotificationChannels.channelId(it.extension.raw, it.id.raw) })
        val plan = ExtensionNotificationChannels.plan(listOf("ext.ext-a.a-cat", "ext.ext-b.b-cat"), union)
        assertEquals(listOf("ext.ext-b.b-cat"), plan.delete)
    }

    @Test fun unionCategoriesDedupsTheSameChannelIdAcrossHubsInFirstSnapshotOrder() {
        val union = ExtensionNotificationChannels.unionCategories(listOf(
            listOf(category("shared", "digest", title = "First name")),
            listOf(category("shared", "digest", title = "Second name")),
            listOf(category("other", "x")),
        ))
        assertEquals(listOf("ext.shared.digest", "ext.other.x"),
            union.map { ExtensionNotificationChannels.channelId(it.extension.raw, it.id.raw) })
        assertEquals("First name", union.first().title)
    }

    // --- Collector integration ---------------------------------------------------------------

    private fun startCollector(
        keys: MutableStateFlow<List<ExtensionChannelConnection>>,
        appliedUnions: CopyOnWriteArrayList<List<String>> = CopyOnWriteArrayList(),
        fetch: suspend (ExtensionChannelConnection) -> ExtensionAlertCategories?,
    ) {
        scope.launch {
            collectExtensionChannelUnions(
                connections = keys,
                fetchCategories = { key -> fetch(key) },
                applyUnion = { union ->
                    appliedUnions.add(union.map { ExtensionNotificationChannels.channelId(it.extension.raw, it.id.raw) })
                },
            )
        }
    }

    @Test fun collectorReconcilesTheUnionOfEveryLiveHubInOneApply() {
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(emptyList())
        val applied = CopyOnWriteArrayList<List<String>>()
        startCollector(keys, applied) { key ->
            ExtensionAlertCategories(listOf(category(key.connectionId, "cat")))
        }

        keys.value = listOf(key("hub-a"), key("hub-b"))
        awaitUntil { applied.size == 1 }
        assertEquals(
            setOf("ext.hub-a.cat", "ext.hub-b.cat"),
            applied.single().toSet(),
        )
    }

    @Test fun collectorAppliesTheUnionThatKeepsTheConnectedNonSelectedHub() {
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(emptyList())
        val applied = CopyOnWriteArrayList<List<String>>()
        startCollector(keys, applied) { key ->
            when (key.connectionId) {
                // The selected hub in the finding's scenario answers a successful empty list.
                "hub-a" -> ExtensionAlertCategories(emptyList())
                else -> ExtensionAlertCategories(listOf(category("hub-b", "alerts")))
            }
        }

        keys.value = listOf(key("hub-a"), key("hub-b"))
        awaitUntil { applied.size == 1 }
        // The apply payload is the union: Hub B's channel id is present and Hub A contributes nothing.
        assertEquals(listOf("ext.hub-b.alerts"), applied.single())
    }

    @Test fun collectorFailureIsContainedAndARetryingGenerationAppliesTheRetainedUnion() {
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(listOf(key("hub-a", generation = 1)))
        val applied = CopyOnWriteArrayList<List<String>>()
        val calls = CopyOnWriteArrayList<Long>()
        startCollector(keys, applied) { key ->
            calls.add(key.socketGeneration)
            if (key.socketGeneration == 1L) {
                ExtensionAlertCategories(listOf(category("ext-a", "a-cat")))
            } else {
                throw IOException("list unavailable")
            }
        }

        awaitUntil { applied.size == 1 }
        assertEquals(listOf("ext.ext-a.a-cat"), applied.first())

        // Generation 2's fetch fails; the tracker retains gen 1's snapshot and the collector still reconciles it.
        keys.value = listOf(key("hub-a", generation = 2))
        awaitUntil { applied.size == 2 }
        assertEquals(listOf("ext.ext-a.a-cat"), applied.last())
        assertEquals(listOf(1L, 2L), calls)
    }

    @Test fun collectorWaitsForGlobalAuthorityBeforeAnyApply() {
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(emptyList())
        val applied = CopyOnWriteArrayList<List<String>>()
        val releaseB = CountDownLatch(1)
        startCollector(keys, applied) { key ->
            when (key.connectionId) {
                "hub-a" -> ExtensionAlertCategories(emptyList())
                "hub-b" -> {
                    assertTrue("hub-b fetch waited for the test release", releaseB.await(5, TimeUnit.SECONDS))
                    ExtensionAlertCategories(listOf(category("hub-b", "b-cat")))
                }
                else -> error("unexpected key $key")
            }
        }

        keys.value = listOf(key("hub-a"), key("hub-b"))
        // A's empty answer alone must not trigger an apply while B is in flight.
        Thread.sleep(300)
        assertTrue("no union may be applied before every live hub settles", applied.isEmpty())

        releaseB.countDown()
        awaitUntil { applied.size == 1 }
        assertEquals(listOf("ext.hub-b.b-cat"), applied.single())
    }

    @Test fun collectorKeepsRunningAfterAnUnexpectedApplyFailure() {
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(key("hub-a", generation = 1).let { listOf(it) })
        val applied = CopyOnWriteArrayList<Int>()
        var failApply = true
        scope.launch {
            collectExtensionChannelUnions(
                connections = keys,
                fetchCategories = { ExtensionAlertCategories(listOf(category("ext-a", "a-cat"))) },
                applyUnion = {
                    if (failApply) {
                        failApply = false
                        throw RuntimeException("NotificationManager unavailable")
                    }
                    applied.add(1)
                },
            )
        }
        // The first apply throws and is contained; a new generation retries and applies.
        Thread.sleep(300)
        assertTrue(applied.isEmpty())
        keys.value = listOf(key("hub-a", generation = 2))
        awaitUntil { applied.size == 1 }
    }
}
