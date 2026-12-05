package persona.platform.notify

import android.app.Application
import android.app.NotificationManager
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.generated.ExtensionAlertCategory
import persona.core.contracts.generated.ExtensionAlertCategories
import persona.core.contracts.generated.ExtensionAlertCategoryID
import persona.core.contracts.generated.ExtensionAlertPriority
import persona.core.contracts.generated.ExtensionID
import java.io.IOException
import java.util.concurrent.CopyOnWriteArrayList

/** Pure mapping and reconciliation rules for per-extension channels (#13402). No Android framework calls. */
class ExtensionNotificationChannelsPlanTest {
    private fun category(
        extension: String = "example-gateway",
        id: String = "digest",
        title: String = "Digest",
        priority: ExtensionAlertPriority = ExtensionAlertPriority.P1,
        extensionName: String = "Example Gateway",
    ) = ExtensionAlertCategory(
        extension = ExtensionID(extension),
        extensionName = extensionName,
        id = ExtensionAlertCategoryID(id),
        title = title,
        priority = priority,
    )

    @Test fun idsFollowTheExtNamespace() {
        assertEquals("ext.example-gateway.digest", ExtensionNotificationChannels.channelId("example-gateway", "digest"))
        assertEquals("ext.example-gateway", ExtensionNotificationChannels.groupId("example-gateway"))
        assertTrue(ExtensionNotificationChannels.isSafeSegment("example-gateway"))
        assertTrue(ExtensionNotificationChannels.isSafeSegment("a_b-1"))
        assertFalse(ExtensionNotificationChannels.isSafeSegment(""))
        assertFalse(ExtensionNotificationChannels.isSafeSegment("a/b"))
        assertFalse(ExtensionNotificationChannels.isSafeSegment(".."))
    }

    @Test fun importanceMapsP2ToLowAndEveryOtherPriorityToHigh() {
        assertEquals(NotificationManager.IMPORTANCE_LOW, ExtensionNotificationChannels.importance(ExtensionAlertPriority.P2))
        assertEquals(NotificationManager.IMPORTANCE_HIGH, ExtensionNotificationChannels.importance(ExtensionAlertPriority.P0))
        assertEquals(NotificationManager.IMPORTANCE_HIGH, ExtensionNotificationChannels.importance(ExtensionAlertPriority.P1))
        // A newer priority this build does not know keeps the alert channel's HIGH default.
        assertEquals(NotificationManager.IMPORTANCE_HIGH, ExtensionNotificationChannels.importance(ExtensionAlertPriority.Unknown("P9")))
    }

    @Test fun planCreatesMissingChannelsAndGroupsFromTheServerList() {
        val plan = ExtensionNotificationChannels.plan(emptyList(), listOf(category(priority = ExtensionAlertPriority.P2)))
        assertEquals(listOf("ext.example-gateway.digest"), plan.create.map { it.id })
        assertTrue(plan.rename.isEmpty())
        assertEquals(1, plan.groups.size)
        assertEquals("ext.example-gateway", plan.groups.single().id)
        assertEquals("Example Gateway", plan.groups.single().name)
        val spec = plan.create.single()
        assertEquals("Digest", spec.name)
        assertEquals(NotificationManager.IMPORTANCE_LOW, spec.importance)
        assertEquals("ext.example-gateway", spec.groupId)
        assertTrue(plan.delete.isEmpty())
    }

    @Test fun planRenamesExistingChannelsAndAppliesTheirPriority() {
        val existing = listOf("ext.example-gateway.digest", Notifier.CH_ALERT, Notifier.CH_INPUT)
        val plan = ExtensionNotificationChannels.plan(existing, listOf(category(priority = ExtensionAlertPriority.P2)))
        assertTrue(plan.create.isEmpty())
        val rename = plan.rename.single()
        assertEquals("ext.example-gateway.digest", rename.id)
        assertEquals("Digest", rename.name)
        assertEquals(NotificationManager.IMPORTANCE_LOW, rename.importance)
        // The built-in channels share no ext. prefix and are never candidates for deletion.
        assertTrue(plan.delete.isEmpty())
    }

    @Test fun planDeletesOnlyExtChannelsNoLongerListed() {
        val existing = listOf(
            "ext.old-ext.old-cat",
            "ext.example-gateway.digest",
            "ext.removed-ext.something",
            Notifier.CH_ALERT,
            Notifier.CH_INPUT,
            Notifier.CH_DONE,
        )
        val plan = ExtensionNotificationChannels.plan(existing, listOf(category()))
        assertEquals(setOf("ext.old-ext.old-cat", "ext.removed-ext.something"), plan.delete.toSet())
        assertEquals(listOf("ext.example-gateway.digest"), plan.rename.map { it.id })
    }

    @Test fun aSuccessfulEmptyListDeletesEveryExtChannelButKeepsBuiltIns() {
        val plan = ExtensionNotificationChannels.plan(listOf("ext.a.b", Notifier.CH_ALERT), emptyList())
        assertEquals(listOf("ext.a.b"), plan.delete)
        assertTrue(plan.create.isEmpty())
        assertTrue(plan.rename.isEmpty())
        assertTrue(plan.groups.isEmpty())
    }

    @Test fun aNullListIsANoOpThatDeletesNothing() {
        val plan = ExtensionNotificationChannels.plan(listOf("ext.a.b", Notifier.CH_ALERT), null)
        assertTrue(plan.delete.isEmpty())
        assertTrue(plan.upsert.isEmpty())
        assertTrue(plan.groups.isEmpty())
        assertTrue(plan.create.isEmpty())
        assertTrue(plan.rename.isEmpty())
    }

    @Test fun planGroupsChannelsByExtensionAndKeepsTheListOrder() {
        val categories = listOf(
            category(extension = "zeta", id = "z1", extensionName = "Zeta"),
            category(extension = "alpha", id = "a1", extensionName = "Alpha"),
            category(extension = "alpha", id = "a2", title = "A2", extensionName = "Alpha"),
        )
        val plan = ExtensionNotificationChannels.plan(emptyList(), categories)
        assertEquals(listOf("ext.zeta.z1", "ext.alpha.a1", "ext.alpha.a2"), plan.create.map { it.id })
        assertEquals(listOf("ext.zeta", "ext.alpha"), plan.groups.map { it.id })
        assertEquals("Alpha", plan.groups[1].name)
    }
}

/** The thin NotificationManager appliers and the connect coordinator, under Robolectric. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class ExtensionNotificationChannelsAndroidTest {
    private val app = ApplicationProvider.getApplicationContext<Application>()
    private val manager = app.getSystemService(NotificationManager::class.java)

    private fun category(
        extension: String = "example-gateway",
        id: String = "digest",
        title: String = "Digest",
        priority: ExtensionAlertPriority = ExtensionAlertPriority.P1,
        extensionName: String = "Example Gateway",
    ) = ExtensionAlertCategory(
        extension = ExtensionID(extension),
        extensionName = extensionName,
        id = ExtensionAlertCategoryID(id),
        title = title,
        priority = priority,
    )

    @Test fun syncCreatesGroupsAndChannelsWithServerNamesAndImportance() {
        ExtensionNotificationChannels.sync(app, listOf(
            category(priority = ExtensionAlertPriority.P2),
            category(id = "urgent", title = "Urgent", priority = ExtensionAlertPriority.P0),
        ))

        val digest = manager.getNotificationChannel("ext.example-gateway.digest")
        assertNotNull(digest)
        assertEquals("Digest", digest!!.name.toString())
        assertEquals(NotificationManager.IMPORTANCE_LOW, digest.importance)
        assertEquals("ext.example-gateway", digest.group)

        val urgent = manager.getNotificationChannel("ext.example-gateway.urgent")
        assertNotNull(urgent)
        assertEquals("Urgent", urgent!!.name.toString())
        assertEquals(NotificationManager.IMPORTANCE_HIGH, urgent.importance)
        assertNotNull(manager.getNotificationChannelGroup("ext.example-gateway"))

        // A second sync is the rename/upsert path and stays idempotent.
        ExtensionNotificationChannels.sync(app, listOf(
            category(priority = ExtensionAlertPriority.P2),
            category(id = "urgent", title = "Urgent", priority = ExtensionAlertPriority.P0),
        ))
        assertEquals(2, manager.notificationChannels.count { it.id.startsWith(ExtensionNotificationChannels.ID_PREFIX) })
    }

    @Test fun syncRenamesTheLazyTempChannelAndDeletesDroppedCategories() {
        val id = ExtensionNotificationChannels.ensure(app, "example-gateway", "digest")
        assertEquals("ext.example-gateway.digest", id)
        val lazy = manager.getNotificationChannel(id)
        assertNotNull(lazy)
        assertEquals("example-gateway · digest", lazy!!.name.toString())
        assertEquals(NotificationManager.IMPORTANCE_HIGH, lazy.importance)
        assertEquals("ext.example-gateway", lazy.group)
        // ensure is idempotent: a second call does not recreate or rename.
        assertEquals(id, ExtensionNotificationChannels.ensure(app, "example-gateway", "digest"))

        ExtensionNotificationChannels.sync(app, listOf(category(id = "news", title = "News")))

        assertNull(manager.getNotificationChannel("ext.example-gateway.digest"))
        val news = manager.getNotificationChannel("ext.example-gateway.news")
        assertNotNull(news)
        assertEquals("News", news!!.name.toString())
        assertEquals(NotificationManager.IMPORTANCE_HIGH, news.importance)
    }

    @Test fun syncWithANullListLeavesExistingChannelsUntouched() {
        ExtensionNotificationChannels.ensure(app, "old-ext", "old-cat")
        ExtensionNotificationChannels.sync(app, null)
        assertNotNull(manager.getNotificationChannel("ext.old-ext.old-cat"))
    }

    @Test fun unionCoordinatorIsFeatureGatedContainsFailuresAndReconcilesAllHubs() = runBlocking {
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(emptyList())
        var fetches = 0
        val job = launch {
            collectExtensionChannelUnions(
                connections = keys,
                fetchCategories = { key ->
                    fetches++
                    when (key.connectionId) {
                        "fail-hub" -> throw IOException("list unavailable")
                        "ok-hub" -> ExtensionAlertCategories(listOf(
                            category(extension = "keep-ext", id = "keep-cat", title = "Keep", extensionName = "Keep"),
                        ))
                        else -> ExtensionAlertCategories(emptyList())
                    }
                },
                applyUpsert = { categories -> ExtensionNotificationChannels.upsert(app, categories) },
                applyReconcile = { union -> ExtensionNotificationChannels.sync(app, union) },
            )
        }

        // A hello without the feature is listed but never fetched and does not block authority.
        keys.value = listOf(ExtensionChannelConnection("featureless", 1, emptySet()))
        delay(150)
        assertEquals(0, fetches)

        // A failed first fetch (older hub 404 simulated as an exception) must not throw and must not delete: the
        // pre-existing lazy channel stays with its temporary name because the set is not globally authoritative.
        ExtensionNotificationChannels.ensure(app, "keep-ext", "keep-cat")
        keys.value = listOf(ExtensionChannelConnection("fail-hub", 1, setOf(ExtensionNotificationChannels.FEATURE)))
        withTimeout(5_000) { while (fetches < 1) delay(5) }
        delay(150)
        val failedChannel = manager.getNotificationChannel("ext.keep-ext.keep-cat")
        assertNotNull(failedChannel)
        assertEquals("keep-ext · keep-cat", failedChannel!!.name.toString())

        // A successful generation on another (or retried) hub reconciles the union and renames the lazy channel.
        keys.value = listOf(ExtensionChannelConnection("ok-hub", 2, setOf(ExtensionNotificationChannels.FEATURE)))
        withTimeout(5_000) {
            while (manager.getNotificationChannel("ext.keep-ext.keep-cat")?.name?.toString() != "Keep") delay(5)
        }
        val kept = manager.getNotificationChannel("ext.keep-ext.keep-cat")
        assertNotNull(kept)
        assertEquals("Keep", kept!!.name.toString())

        job.cancel()
    }

    @Test fun unionSyncKeepsAnotherConnectedHubsChannelsWhenSelectedHubListIsEmpty() {
        // End-to-end holding of the multi-hub deletion finding through the real NotificationManager applier:
        // Hub A's successful empty list plus Hub B's categories reconcile as a union; B's channel survives while
        // A's stale ext channel is deleted.
        ExtensionNotificationChannels.ensure(app, "hub-a-ext", "old-cat")
        ExtensionNotificationChannels.ensure(app, "hub-b-ext", "b-cat")

        val union = ExtensionNotificationChannels.unionCategories(listOf(
            emptyList(),
            listOf(category(extension = "hub-b-ext", id = "b-cat", title = "B alerts", extensionName = "Hub B")),
        ))
        ExtensionNotificationChannels.sync(app, union)

        assertNull(manager.getNotificationChannel("ext.hub-a-ext.old-cat"))
        val b = manager.getNotificationChannel("ext.hub-b-ext.b-cat")
        assertNotNull(b)
        assertEquals("B alerts", b!!.name.toString())
    }

    // --- Round-4 deletion-safety findings (#23066): existing channels must survive the unsafe sources ----------

    @Test fun upsertCreatesAndRenamesButNeverDeletesExistingChannels() {
        ExtensionNotificationChannels.ensure(app, "keep-ext", "keep-cat")
        ExtensionNotificationChannels.ensure(app, "drop-ext", "drop-cat")

        // An empty list through the non-destructive applier is a no-op for deletion.
        ExtensionNotificationChannels.upsert(app, emptyList())
        assertNotNull(manager.getNotificationChannel("ext.keep-ext.keep-cat"))
        assertNotNull(manager.getNotificationChannel("ext.drop-ext.drop-cat"))

        // A list naming only keep renames/importance-updates it but leaves drop in place.
        ExtensionNotificationChannels.upsert(app, listOf(
            category(extension = "keep-ext", id = "keep-cat", title = "Keep", priority = ExtensionAlertPriority.P2),
        ))
        val keep = manager.getNotificationChannel("ext.keep-ext.keep-cat")
        assertNotNull(keep)
        assertEquals("Keep", keep!!.name.toString())
        assertEquals(NotificationManager.IMPORTANCE_LOW, keep.importance)
        assertNotNull("upsert must never delete a channel absent from the list",
            manager.getNotificationChannel("ext.drop-ext.drop-cat"))
    }

    @Test fun collectorEmptyAndFeaturelessOnlySourcesLeaveExistingChannelsUntouched() = runBlocking {
        ExtensionNotificationChannels.ensure(app, "existing-ext", "existing-cat")
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(emptyList())
        var fetches = 0
        val job = launch {
            collectExtensionChannelUnions(
                connections = keys,
                fetchCategories = { key ->
                    fetches++
                    ExtensionAlertCategories(listOf(category(key.connectionId, "cat")))
                },
                applyUpsert = { cats -> ExtensionNotificationChannels.upsert(app, cats) },
                applyReconcile = { union -> ExtensionNotificationChannels.sync(app, union) },
            )
        }

        // Startup / no-group empty emission: no callback may delete the pre-existing channel.
        delay(300)
        assertNotNull(manager.getNotificationChannel("ext.existing-ext.existing-cat"))
        assertEquals("existing-ext · existing-cat",
            manager.getNotificationChannel("ext.existing-ext.existing-cat")!!.name.toString())

        // A set of only featureless old hubs is likewise a complete no-op and is never fetched.
        keys.value = listOf(ExtensionChannelConnection("old-hub", 1, emptySet()))
        delay(300)
        assertEquals(0, fetches)
        assertNotNull(manager.getNotificationChannel("ext.existing-ext.existing-cat"))
        assertEquals("existing-ext · existing-cat",
            manager.getNotificationChannel("ext.existing-ext.existing-cat")!!.name.toString())

        job.cancel()
    }

    @Test fun collectorFailedRefetchWithStaleSnapshotDoesNotDeleteLazyNewCategory() = runBlocking {
        val generations = CopyOnWriteArrayList<Long>()
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(
            listOf(ExtensionChannelConnection("hub-a", socketGeneration = 1, setOf(ExtensionNotificationChannels.FEATURE))),
        )
        val job = launch {
            collectExtensionChannelUnions(
                connections = keys,
                fetchCategories = { key ->
                    generations.add(key.socketGeneration)
                    if (key.socketGeneration == 1L) {
                        ExtensionAlertCategories(listOf(
                            category(extension = "ext-a", id = "a-cat", title = "A cat", priority = ExtensionAlertPriority.P1),
                        ))
                    } else {
                        throw IOException("refetch unavailable")
                    }
                },
                applyUpsert = { cats -> ExtensionNotificationChannels.upsert(app, cats) },
                applyReconcile = { union -> ExtensionNotificationChannels.sync(app, union) },
            )
        }

        // Gen 1 succeeds and fully reconciles: A is named from the server list.
        withTimeout(5_000) {
            while (manager.getNotificationChannel("ext.ext-a.a-cat")?.name?.toString() != "A cat") delay(5)
        }

        // A new category B appears after the last good list: an alert lazily creates its temp HIGH channel.
        val lazyB = ExtensionNotificationChannels.ensure(app, "ext-b", "b-new")
        assertEquals("ext.ext-b.b-new", lazyB)
        assertNotNull(manager.getNotificationChannel("ext.ext-b.b-new"))

        // The replacement socket's gen-2 refetch fails. The stale gen-1 union is upserted but deletion is withheld.
        keys.value = listOf(ExtensionChannelConnection("hub-a", socketGeneration = 2, setOf(ExtensionNotificationChannels.FEATURE)))
        withTimeout(5_000) { while (!generations.contains(2L)) delay(5) }
        delay(300)

        val a = manager.getNotificationChannel("ext.ext-a.a-cat")
        assertNotNull("retained snapshot channel stays named", a)
        assertEquals("A cat", a!!.name.toString())
        val b = manager.getNotificationChannel("ext.ext-b.b-new")
        assertNotNull("the lazy category absent from the stale snapshot must survive the failed refetch", b)
        assertEquals("ext-b · b-new", b!!.name.toString())

        job.cancel()
    }

    @Test fun collectorHealthyHubUpsertsP2ImmediatelyWhileFailingGroupBlocksDeletion() = runBlocking {
        // A pre-existing channel that only a deleting reconcile could remove.
        ExtensionNotificationChannels.ensure(app, "stale-ext", "old-cat")
        val badCalls = CopyOnWriteArrayList<String>()
        val keys = MutableStateFlow<List<ExtensionChannelConnection>>(emptyList())
        val job = launch {
            collectExtensionChannelUnions(
                connections = keys,
                fetchCategories = { key ->
                    when (key.connectionId) {
                        "good-hub" -> ExtensionAlertCategories(listOf(
                            category(extension = "good-ext", id = "p2", title = "P2 digest",
                                priority = ExtensionAlertPriority.P2, extensionName = "Good"),
                        ))
                        "bad-hub" -> {
                            badCalls.add(key.connectionId)
                            throw IOException("offline")
                        }
                        else -> ExtensionAlertCategories(emptyList())
                    }
                },
                applyUpsert = { cats -> ExtensionNotificationChannels.upsert(app, cats) },
                applyReconcile = { union -> ExtensionNotificationChannels.sync(app, union) },
            )
        }

        keys.value = listOf(
            ExtensionChannelConnection("good-hub", 1, setOf(ExtensionNotificationChannels.FEATURE)),
            ExtensionChannelConnection("bad-hub", 1, setOf(ExtensionNotificationChannels.FEATURE)),
        )

        // The healthy hub's P2 channel is created with the server name and LOW importance immediately, without
        // waiting for the failing group or any deleting reconcile.
        withTimeout(5_000) {
            while (true) {
                val channel = manager.getNotificationChannel("ext.good-ext.p2")
                if (channel?.name?.toString() == "P2 digest" &&
                    channel.importance == NotificationManager.IMPORTANCE_LOW
                ) break
                delay(10)
            }
        }
        awaitBadCall(badCalls)
        delay(300)

        val good = manager.getNotificationChannel("ext.good-ext.p2")
        assertNotNull(good)
        assertEquals("P2 digest", good!!.name.toString())
        assertEquals(NotificationManager.IMPORTANCE_LOW, good.importance)
        assertEquals("ext.good-ext", good.group)
        // The first-contact failure on bad-hub withholds the deleting sync, so the pre-existing stale channel lives.
        assertNotNull(manager.getNotificationChannel("ext.stale-ext.old-cat"))

        job.cancel()
    }

    private suspend fun awaitBadCall(calls: CopyOnWriteArrayList<String>) {
        withTimeout(5_000) { while (!calls.contains("bad-hub")) delay(5) }
    }
}
