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
 * Round-4 GPT findings for PR #23066 (slice T13402-16). The round-3 all-groups union coordinator still let
 * deletion be authorized by a vacuous/featureless/stale authority:
 *  - an initial `emptyList()` key emission (startup / no groups) made `isAuthoritative()` vacuously true and the
 *    collector applied an empty union, so `sync` deleted every `ext.*` channel (hosted job 145464326553 saw the
 *    PR-owned union test receive the premature `[]` instead of `[ext.hub-b.alerts]`);
 *  - a featureless-only (old hub) set was treated as authoritative with an empty union and could delete channels;
 *  - a failed current refetch with a retained stale snapshot was authoritative and could delete a category a lazy
 *    alert had just created that the stale list lacks;
 *  - and the collector applied nothing until EVERY group settled, so one offline/first-contact-failing group blocked
 *    healthy hubs' create/rename/importance.
 *
 * The replacement design splits reconciliation: [ExtensionChannelUnionTracker.union] (retained last-good
 * snapshots) is applied NON-DESTRUCTIVELY via `applyUpsert` after each settled hub; deletion-grade
 * [ExtensionChannelUnionTracker.deletionUnionIfAuthorized] requires a non-empty live set, every hello known, every
 * feature-advertising group's CURRENT generation to have a SUCCESSFUL list, and at least one such source. These
 * tests hold that state machine and the collector's two-callback drive; the real NotificationManager consequences
 * (existing channels survive, P2 becomes LOW immediately) are in `ExtensionNotificationChannelsTest`.
 */
class ExtensionChannelUnionReconciliationTest {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)

    @After fun tearDown() {
        scope.cancel()
    }

    private fun category(extension: String, id: String = "cat", title: String = id, priority: ExtensionAlertPriority = ExtensionAlertPriority.P1) =
        ExtensionAlertCategory(
            extension = ExtensionID(extension),
            extensionName = extension,
            id = ExtensionAlertCategoryID(id),
            title = title,
            priority = priority,
        )

    private fun key(
        connectionId: String,
        generation: Long = 1,
        features: Set<String> = setOf(ExtensionNotificationChannels.FEATURE),
        helloKnown: Boolean = true,
    ) = ExtensionChannelConnection(connectionId, generation, features, helloKnown)

    private fun ids(categories: List<ExtensionAlertCategory>): List<String> =
        categories.map { ExtensionNotificationChannels.channelId(it.extension.raw, it.id.raw) }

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

        tracker.recordResult(key("hub-a"), listOf(category("ext-a", "a-cat")))
        assertNull("no deletion union before every live connection settles", tracker.deletionUnionIfAuthorized())
        tracker.recordResult(key("hub-b"), listOf(category("ext-b", "b-cat")))
        val union = requireNotNull(tracker.deletionUnionIfAuthorized())
        assertEquals(setOf("ext.ext-a.a-cat", "ext.ext-b.b-cat"), ids(union).toSet())
        assertTrue(tracker.isDeletionAuthorized())
    }

    @Test fun categoryEmptySuccessfulHubDoesNotDeleteOtherConnectedHubChannels() {
        // The exact multi-hub scenario: Hub A answers a successful EMPTY list; Hub B has its own categories. The
        // authorized union is B's list; A's own stale channel is deletable, B's channel survives.
        val tracker = ExtensionChannelUnionTracker()
        tracker.updateKeys(listOf(key("hub-a"), key("hub-b")))
        // A's empty 2xx list is a successful answer for A, but B has not reported yet.
        tracker.recordResult(key("hub-a"), emptyList())
        assertNull(tracker.deletionUnionIfAuthorized())
        tracker.recordResult(key("hub-b"), listOf(category("ext-b", "b-cat")))

        val union = requireNotNull(tracker.deletionUnionIfAuthorized())
        val existingDeviceChannels = listOf(
            "ext.ext-a.old-cat",   // A no longer lists any category: A's own channel is deletable.
            "ext.ext-b.b-cat",     // B still lists it: must survive.
            "alert",
        )
        val plan = ExtensionNotificationChannels.plan(existingDeviceChannels, union)
        assertEquals(listOf("ext.ext-a.old-cat"), plan.delete)
        assertEquals(listOf("ext.ext-b.b-cat"), plan.rename.map { it.id })
    }

    @Test fun successfulEmptyListFromTheOnlyFeatureHubIsAuthoritativeAndMayDelete() {
        // Contrast with the no-source cases below: a real successful empty 2xx answer from the sole feature
        // hub IS a complete current list, so deletion authority holds and plan deletes every ext.* channel.
        val tracker = ExtensionChannelUnionTracker()
        tracker.updateKeys(listOf(key("hub-a")))
        tracker.recordResult(key("hub-a"), emptyList())
        assertTrue(tracker.isDeletionAuthorized())
        val union = requireNotNull(tracker.deletionUnionIfAuthorized())
        assertTrue(union.isEmpty())
        val plan = ExtensionNotificationChannels.plan(listOf("ext.a.b", "alert"), union)
        assertEquals(listOf("ext.a.b"), plan.delete)
    }

    @Test fun emptyKeySetAtStartupIsNotAuthoritativeAndHasNoUnion() {
        // Finding 1 (hosted 145464326553): the flow's initial emptyList() emission (before groups load / no
        // groups) used to be vacuously authoritative and applied an empty union that deleted every ext.* channel.
        val tracker = ExtensionChannelUnionTracker()
        val toFetch = tracker.updateKeys(emptyList())
        assertTrue(toFetch.isEmpty())
        assertFalse(tracker.isDeletionAuthorized())
        assertNull(tracker.deletionUnionIfAuthorized())
        assertTrue(tracker.union().isEmpty())
    }

    @Test fun featurelessOnlyOldHubsAreANoOpEvenWhenHelloIsKnown() {
        // Finding 1: a set of only old/featureless hubs has no category list. The old `all { !supports -> true }`
        // rule made this authoritative with an empty union and could delete channels; it must be a complete no-op.
        val tracker = ExtensionChannelUnionTracker()
        val toFetch = tracker.updateKeys(listOf(key("old-hub", features = emptySet())))
        assertTrue(toFetch.isEmpty())
        assertFalse(tracker.isDeletionAuthorized())
        assertNull(tracker.deletionUnionIfAuthorized())
        assertTrue(tracker.union().isEmpty())
    }

    @Test fun featureLessOldHubAlongsideSuccessfulNewHubDoesNotBlockTheUnion() {
        // A featureless old hub is skipped (never fetched) but a successful feature hub still authorizes the union.
        val tracker = ExtensionChannelUnionTracker()
        val toFetch = tracker.updateKeys(listOf(
            key("old-hub", features = emptySet()),
            key("new-hub"),
        ))
        assertEquals(listOf("new-hub"), toFetch.map { it.connectionId })
        tracker.recordResult(key("new-hub"), listOf(category("ext-new", "c")))
        val union = requireNotNull(tracker.deletionUnionIfAuthorized())
        assertEquals(listOf("ext.ext-new.c"), ids(union))
        assertTrue(tracker.isDeletionAuthorized())
    }

    @Test fun failedRefetchWithRetainedSnapshotKeepsUnionForUpsertButWithholdsDeletion() {
        // Finding 1: gen 1 succeeded with [ext-a.a-cat]. A replacement socket's gen-2 fetch fails. The retained
        // snapshot is still safe to UPSERT (re-assert names), but deletion must wait for a successful CURRENT list:
        // the stale snapshot may miss a category a lazy alert created after gen 1.
        val tracker = ExtensionChannelUnionTracker()
        tracker.updateKeys(listOf(key("hub-a", generation = 1)))
        tracker.recordResult(key("hub-a", generation = 1), listOf(category("ext-a", "a-cat")))
        assertEquals(listOf("ext.ext-a.a-cat"), ids(requireNotNull(tracker.deletionUnionIfAuthorized())))

        tracker.updateKeys(listOf(key("hub-a", generation = 2)))
        tracker.recordResult(key("hub-a", generation = 2), null)

        // The retained union remains available for the non-destructive upsert...
        assertEquals(listOf("ext.ext-a.a-cat"), ids(tracker.union()))
        // ...but deletion authority is gone until gen 2 succeeds again.
        assertFalse(tracker.isDeletionAuthorized())
        assertNull(tracker.deletionUnionIfAuthorized())

        // A newly lazy-created category absent from the stale snapshot must not be deletable from this union:
        // the collector simply never runs sync/delete in this state.
        val stalePlan = ExtensionNotificationChannels.plan(
            existing = listOf("ext.ext-a.a-cat", "ext.ext-b.b-new", "alert"),
            categories = tracker.union(),
        )
        assertEquals(listOf("ext.ext-b.b-new"), stalePlan.delete)
        // The plan WOULD delete it only if applied destructively; the authority gate is what prevents that apply.
    }

    @Test fun firstContactFailureBlocksDeletionUntilThatHubSucceeds() {
        // Startup ordering: A fails its first fetch (no retained snapshot) while B succeeds. Applying deletion now
        // would reconcile against an incomplete union and could delete A's pre-existing channels from an earlier process.
        val tracker = ExtensionChannelUnionTracker()
        tracker.updateKeys(listOf(key("hub-a"), key("hub-b")))
        tracker.recordResult(key("hub-a"), null)
        tracker.recordResult(key("hub-b"), listOf(category("ext-b", "b-cat")))
        assertFalse(tracker.isDeletionAuthorized())
        assertNull(tracker.deletionUnionIfAuthorized())
        // B's snapshot is still available for immediate non-destructive upsert.
        assertEquals(listOf("ext.ext-b.b-cat"), ids(tracker.union()))

        // A later generation (reconnect/hello) retries and succeeds; the union becomes deletion-authoritative.
        tracker.updateKeys(listOf(key("hub-a", generation = 2), key("hub-b", generation = 1)))
        tracker.recordResult(key("hub-a", generation = 2), listOf(category("ext-a", "a-cat")))
        val union = requireNotNull(tracker.deletionUnionIfAuthorized())
        assertEquals(2, union.size)
    }

    @Test fun supersededGenerationResultIsFencedWithoutOverwritingTheSnapshot() {
        val tracker = ExtensionChannelUnionTracker()
        tracker.updateKeys(listOf(key("hub-a", generation = 1)))
        // A newer key set (socket replacement) supersedes generation 1 while its fetch is still in flight.
        tracker.updateKeys(listOf(key("hub-a", generation = 2)))
        // The stale gen-1 answer must be ignored entirely.
        tracker.recordResult(key("hub-a", generation = 1), listOf(category("stale", "old")))
        assertFalse(tracker.union().any { it.extension.raw == "stale" })
        // Gen 2 has not settled yet, so no deletion union even though the stale result was fenced.
        assertNull(tracker.deletionUnionIfAuthorized())
        tracker.recordResult(key("hub-a", generation = 2), listOf(category("ext-a", "fresh")))
        assertEquals(listOf("ext.ext-a.fresh"), ids(requireNotNull(tracker.deletionUnionIfAuthorized())))
    }

    @Test fun helloLessReconnectingConnectionBlocksDeletionUntilItsHelloReturns() {
        val tracker = ExtensionChannelUnionTracker()
        // A's socket is reopening: the app still lists the group but with helloKnown=false.
        tracker.updateKeys(listOf(key("hub-a", helloKnown = false), key("hub-b")))
        tracker.recordResult(key("hub-b"), listOf(category("ext-b", "b-cat")))
        assertFalse(tracker.isDeletionAuthorized())
        assertNull(tracker.deletionUnionIfAuthorized())

        tracker.updateKeys(listOf(key("hub-a", generation = 3), key("hub-b")))
        tracker.recordResult(key("hub-a", generation = 3), listOf(category("ext-a", "a-cat")))
        val union = requireNotNull(tracker.deletionUnionIfAuthorized())
        assertEquals(setOf("ext.ext-a.a-cat", "ext.ext-b.b-cat"), ids(union).toSet())
    }

    @Test fun removedGroupLeavesTheUnionAndItsChannelsBecomeDeletable() {
        val tracker = ExtensionChannelUnionTracker()
        tracker.updateKeys(listOf(key("hub-a"), key("hub-b")))
        tracker.recordResult(key("hub-a"), listOf(category("ext-a", "a-cat")))
        tracker.recordResult(key("hub-b"), listOf(category("ext-b", "b-cat")))
        assertEquals(2, tracker.union().size)

        // Hub B's group is forgotten/closed and leaves the live set; A's current generation stays succeeded.
        tracker.updateKeys(listOf(key("hub-a")))
        val union = requireNotNull(tracker.deletionUnionIfAuthorized())
        assertEquals(listOf("ext.ext-a.a-cat"), ids(union))
        val plan = ExtensionNotificationChannels.plan(listOf("ext.ext-a.a-cat", "ext.ext-b.b-cat"), union)
        assertEquals(listOf("ext.ext-b.b-cat"), plan.delete)
    }

    @Test fun unionCategoriesDedupsTheSameChannelIdAcrossHubsInFirstSnapshotOrder() {
        val union = ExtensionNotificationChannels.unionCategories(listOf(
            listOf(category("shared", "digest", title = "First name")),
            listOf(category("shared", "digest", title = "Second name")),
            listOf(category("other", "x")),
        ))
        assertEquals(listOf("ext.shared.digest", "ext.other.x"), ids(union))
        assertEquals("First name", union.first().title)
    }

    // --- Collector integration: split upsert / reconcile callbacks -------------------------------

    private class Recording {
        val upserts = CopyOnWriteArrayList<List<String>>()
        val reconciles = CopyOnWriteArrayList<List<String>>()
    }

    private fun startCollector(
        keys: MutableStateFlow<List<ExtensionChannelConnection>>,
        recording: Recording,
        fetch: suspend (ExtensionChannelConnection) -> ExtensionAlertCategories?,
    ) {
        scope.launch {
            collectExtensionChannelUnions(
                connections = keys,
                fetchCategories = { key -> fetch(key) },
                applyUpsert = { categories -> recording.upserts.add(ids(categories)) },
                applyReconcile = { union -> recording.reconciles.add(ids(union)) },
            )
        }
    }

    @Test fun collectorReconcilesTheUnionOfEveryLiveHubInOneReconcile() {
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(emptyList())
        val recording = Recording()
        startCollector(keys, recording) { key ->
            ExtensionAlertCategories(listOf(category(key.connectionId, "cat")))
        }

        keys.value = listOf(key("hub-a"), key("hub-b"))
        awaitUntil { recording.reconciles.size == 1 }
        assertEquals(
            setOf("ext.hub-a.cat", "ext.hub-b.cat"),
            recording.reconciles.single().toSet(),
        )
        // Each settled hub also produced a non-destructive upsert. The fetches run concurrently, so the first
        // settlement is whichever hub answers first: the incremental single-hub upsert may be either hub, while
        // the last upsert is always the complete union.
        assertTrue(
            recording.upserts.any { it.toSet() == setOf("ext.hub-a.cat") } ||
                recording.upserts.any { it.toSet() == setOf("ext.hub-b.cat") },
        )
        assertTrue(recording.upserts.any { it.toSet() == setOf("ext.hub-a.cat", "ext.hub-b.cat") })
    }

    @Test fun collectorEmptyInitialEmissionIsANoOpAndNeverAppliesAnEmptyReconcile() {
        // Deterministic hold for hosted job 145464326553: the StateFlow's initial empty value used to reach
        // applyUnion as `[]` and the test latched onto that premature apply. With the split gate the empty emission
        // invokes neither callback.
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(emptyList())
        val recording = Recording()
        startCollector(keys, recording) { key ->
            ExtensionAlertCategories(listOf(category(key.connectionId, "cat")))
        }
        Thread.sleep(300)
        assertTrue("empty startup emission must not upsert", recording.upserts.isEmpty())
        assertTrue("empty startup emission must not reconcile/delete", recording.reconciles.isEmpty())

        keys.value = listOf(key("hub-a"), key("hub-b"))
        awaitUntil { recording.reconciles.size == 1 }
        assertEquals(setOf("ext.hub-a.cat", "ext.hub-b.cat"), recording.reconciles.single().toSet())
        assertTrue(recording.reconciles.none { it.isEmpty() })
    }

    @Test fun collectorAppliesTheUnionThatKeepsTheConnectedNonSelectedHub() {
        // The exact PR-owned regression from the hosted failure: Hub A answers a successful EMPTY list, Hub B
        // answers its alerts category. The single reconcile payload is the union containing B; the initial empty
        // flow value no longer produces a premature `[]` reconcile.
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(emptyList())
        val recording = Recording()
        startCollector(keys, recording) { key ->
            when (key.connectionId) {
                "hub-a" -> ExtensionAlertCategories(emptyList())
                else -> ExtensionAlertCategories(listOf(category("hub-b", "alerts")))
            }
        }

        keys.value = listOf(key("hub-a"), key("hub-b"))
        awaitUntil { recording.reconciles.size == 1 }
        assertEquals(listOf("ext.hub-b.alerts"), recording.reconciles.single())
    }

    @Test fun collectorFailedRefetchReappliesRetainedUnionViaUpsertButWithholdsReconcile() {
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(listOf(key("hub-a", generation = 1)))
        val recording = Recording()
        val calls = CopyOnWriteArrayList<Long>()
        startCollector(keys, recording) { key ->
            calls.add(key.socketGeneration)
            if (key.socketGeneration == 1L) {
                ExtensionAlertCategories(listOf(category("ext-a", "a-cat")))
            } else {
                throw IOException("list unavailable")
            }
        }

        awaitUntil { recording.reconciles.size == 1 }
        assertEquals(listOf("ext.ext-a.a-cat"), recording.reconciles.first())

        // Generation 2's fetch fails; the tracker retains gen 1's snapshot and the collector re-upserts it, but the
        // deletion-grade reconcile is withheld for the failed current generation.
        keys.value = listOf(key("hub-a", generation = 2))
        awaitUntil { calls.contains(2L) }
        Thread.sleep(200)
        assertEquals(listOf(1L, 2L), calls)
        assertEquals("the failed refetch must not trigger a deleting reconcile", 1, recording.reconciles.size)
        assertTrue(
            "the retained snapshot must still be applied non-destructively after the failure",
            recording.upserts.count { it == listOf("ext.ext-a.a-cat") } >= 2,
        )
    }

    @Test fun collectorUpsertsHealthyHubImmediatelyWhileFirstContactFailingGroupBlocksOnlyDeletion() {
        // Finding 2: an online successful hub must get its create/rename/importance applied as soon as its own
        // fetch settles, even though the other group fails its first contact and keeps deletion authority false.
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(emptyList())
        val recording = Recording()
        val badCalls = CopyOnWriteArrayList<String>()
        startCollector(keys, recording) { key ->
            when (key.connectionId) {
                "good-hub" -> ExtensionAlertCategories(listOf(
                    category("good-ext", "p2", title = "P2 digest", priority = ExtensionAlertPriority.P2),
                ))
                "bad-hub" -> {
                    badCalls.add(key.connectionId)
                    throw IOException("offline")
                }
                else -> error("unexpected key $key")
            }
        }

        keys.value = listOf(key("good-hub"), key("bad-hub"))
        awaitUntil { recording.upserts.any { it == listOf("ext.good-ext.p2") } }
        awaitUntil { badCalls.contains("bad-hub") }
        Thread.sleep(200)
        assertTrue(
            "the healthy hub's channel is upserted immediately",
            recording.upserts.any { it == listOf("ext.good-ext.p2") },
        )
        assertTrue(
            "the failing first-contact group must withhold the deleting reconcile for every hub",
            recording.reconciles.isEmpty(),
        )
    }

    @Test fun collectorStalledFirstHubDoesNotBlockConcurrentHealthyLaterHubUpsert() {
        // Round-5 blocking finding on PR #23066: the sweep used to `for (key in toFetch)` and awaited each fetch
        // serially. With the stalled hub listed FIRST (production connect/read timeouts are 10/15 seconds), the
        // healthy hub after it never started fetching, so its naming/importance upsert was blocked behind the stall
        // and the PR/KDoc claim "an offline hub never blocks healthy hubs" was false. The two earlier
        // immediate-healthy tests order good first and their bad hub fails at once, so they never exercised a stall
        // ahead of a healthy hub. Fetches must start concurrently; the later healthy hub's upsert must land while
        // the first hub is still stalled and before the test releases it.
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(emptyList())
        val recording = Recording()
        val badEntered = CountDownLatch(1)
        val badRelease = CountDownLatch(1)
        startCollector(keys, recording) { key ->
            when (key.connectionId) {
                "bad-hub" -> {
                    badEntered.countDown()
                    // Hold the first hub's fetch open like a slow connect/read. The test releases this only after
                    // observing the later healthy hub's upsert, proving the healthy fetch ran concurrently.
                    assertTrue(badRelease.await(10, TimeUnit.SECONDS))
                    throw IOException("offline after stall")
                }
                "good-hub" -> ExtensionAlertCategories(listOf(
                    category("good-ext", "p2", title = "P2 digest", priority = ExtensionAlertPriority.P2),
                ))
                else -> error("unexpected key $key")
            }
        }

        // The stalled hub is deliberately FIRST in the live key set.
        keys.value = listOf(key("bad-hub"), key("good-hub"))

        // The first hub's fetch is in flight...
        assertTrue(badEntered.await(5, TimeUnit.SECONDS))
        // ...and the later healthy hub's union is upserted while bad-hub is still stalled (the release latch is
        // still closed). On the old serial loop this await times out because good-hub's fetch never starts.
        awaitUntil { recording.upserts.any { it == listOf("ext.good-ext.p2") } }
        // The first generation has not settled, so the complete picture is not authoritative: no deleting reconcile.
        Thread.sleep(150)
        assertTrue(recording.reconciles.isEmpty())

        // Release the stalled hub; its settled failure marks that current generation failed and withholds deletion,
        // while the collector keeps running and the healthy hub's upsert remains recorded.
        badRelease.countDown()
        awaitUntil { recording.upserts.any { it == listOf("ext.good-ext.p2") } }
        Thread.sleep(200)
        assertTrue(recording.reconciles.isEmpty())
    }

    @Test fun collectorWaitsForGlobalAuthorityBeforeAnyReconcile() {
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(emptyList())
        val recording = Recording()
        val releaseB = CountDownLatch(1)
        startCollector(keys, recording) { key ->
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
        // A's empty answer alone must not trigger a reconcile while B is in flight.
        Thread.sleep(300)
        assertTrue("no reconcile may run before every live hub settles", recording.reconciles.isEmpty())

        releaseB.countDown()
        awaitUntil { recording.reconciles.size == 1 }
        assertEquals(listOf("ext.hub-b.b-cat"), recording.reconciles.single())
    }

    @Test fun collectorFeaturelessOnlyEmitsNoCallbacksAndDoesNotFetch() {
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(
            listOf(ExtensionChannelConnection("old-hub", 1, emptySet())),
        )
        val recording = Recording()
        val fetches = CopyOnWriteArrayList<String>()
        startCollector(keys, recording) { key ->
            fetches.add(key.connectionId)
            ExtensionAlertCategories(emptyList())
        }
        Thread.sleep(300)
        assertTrue("a featureless hub must never be fetched", fetches.isEmpty())
        assertTrue(recording.upserts.isEmpty())
        assertTrue(recording.reconciles.isEmpty())
    }

    @Test fun collectorKeepsRunningAfterAnUnexpectedReconcileFailure() {
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(key("hub-a", generation = 1).let { listOf(it) })
        val recording = Recording()
        var failReconcile = true
        scope.launch {
            collectExtensionChannelUnions(
                connections = keys,
                fetchCategories = { ExtensionAlertCategories(listOf(category("ext-a", "a-cat"))) },
                applyUpsert = { },
                applyReconcile = {
                    if (failReconcile) {
                        failReconcile = false
                        throw RuntimeException("NotificationManager unavailable")
                    }
                    recording.reconciles.add(listOf("ext.ext-a.a-cat"))
                },
            )
        }
        // The first reconcile throws and is contained; a new generation retries and reconciles.
        Thread.sleep(300)
        assertTrue(recording.reconciles.isEmpty())
        keys.value = listOf(key("hub-a", generation = 2))
        awaitUntil { recording.reconciles.size == 1 }
        assertEquals(listOf("ext.ext-a.a-cat"), recording.reconciles.single())
    }
}
