package persona.core.data

import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Fold
import persona.core.contracts.FoldCategoryCount
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.ItemsQuery

/** #35466: the session background-fold policy reaches latest reads and the dedicated range expansion sends fold_work. */
class HubChatRepositoryBackgroundFoldTest {
    private val key = SessionKey("computer-a", "session-bg-fold")

    private suspend fun awaitUntil(predicate: () -> Boolean) = withTimeout(5_000) {
        while (!predicate()) delay(5)
    }

    @Test
    fun policyFlagsLatestReadAndBackgroundPageUsesFoldWork() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Default)
        val queries = CopyOnWriteArrayList<ItemsQuery>()
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                queries += query
                if (query.fromSeq != null) {
                    ItemsResponse(items = listOf(Item("r1", 11, role = "assistant", kind = "text", text = "inner")),
                        more = false, toSeq = query.throughSeq)
                } else {
                    ItemsResponse(items = listOf(Item("u1", 1, role = "user", kind = "text", text = "hi")),
                        hasMore = false, toSeq = 1)
                }
            }
        }
        val connection = FakeConnection()
        val cache = FakeItemsCache(CachedChat())
        val repo = HubChatRepository(
            transport = transport,
            connection = connection,
            cache = cache,
            sessions = FakeSessions(),
            scope = scope,
        )
        // Policy set before the cold open: the first latest read must already carry fold_background.
        repo.setBackgroundFoldRequest(key, true)

        val observer: Job = scope.launch { repo.observe(key).collect { } }
        try {
            awaitUntil { queries.any { it.fromSeq == null && it.afterSeq == null && it.beforeSeq == null } }
            assertTrue(
                "latest query should carry foldBackground, got $queries",
                queries.any { it.foldBackground && it.fromSeq == null && it.afterSeq == null },
            )

            val page = repo.loadBackgroundFoldPage(key, fromSeq = 2, throughSeq = 9)
            assertTrue(page.items.isNotEmpty())
            assertTrue(
                "background range query should carry foldWork, got $queries",
                queries.any { it.fromSeq == 2 && it.throughSeq == 9 && it.foldWork && !it.foldBackground },
            )
        } finally {
            observer.cancelAndJoin()
            job.cancel()
        }
    }

    @Test
    fun withoutPolicyLatestReadOmitsFoldBackground() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Default)
        val queries = CopyOnWriteArrayList<ItemsQuery>()
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                queries += query
                ItemsResponse(items = listOf(Item("u1", 1, role = "user", kind = "text", text = "hi")),
                    hasMore = false, toSeq = 1)
            }
        }
        val connection = FakeConnection()
        val repo = HubChatRepository(
            transport = transport,
            connection = connection,
            cache = FakeItemsCache(CachedChat()),
            sessions = FakeSessions(),
            scope = scope,
        )
        val observer: Job = scope.launch { repo.observe(key).collect { } }
        try {
            awaitUntil { queries.any { it.fromSeq == null && it.afterSeq == null && it.beforeSeq == null } }
            assertTrue(queries.none { it.foldBackground })
        } finally {
            observer.cancelAndJoin()
            job.cancel()
        }
    }

    // #35946 follow-up P2: turning the hint off must refetch with fold_background=0 and rebuild the snapshot,
    // otherwise the still-projected server fold placeholder rows stay stuck after the switch (web reloadForFoldMode
    // reloads in both directions).
    @Test
    fun turningPolicyOffRefetchesAndReplacesFoldPlaceholderSnapshot() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Default)
        val queries = CopyOnWriteArrayList<ItemsQuery>()
        // Both policy answers describe the same tail (seq 10); only the on answer replaces the folded range with a
        // placeholder, while the off answer carries the unfolded rounds. Keeping toSeq aligned avoids gap fills.
        val tailSeq = 10
        val foldItem = Item(
            "bgfold1#0", tailSeq, role = "assistant", kind = "fold",
            fold = Fold(
                throughSeq = tailSeq, scope = "background", rounds = 2,
                categories = listOf(FoldCategoryCount("patrol", 2)),
            ),
        )
        val unfolded = listOf(
            Item("u1", 1, role = "user", kind = "text", text = "hi"),
            Item("a2", 2, role = "assistant", kind = "text", text = "done"),
            Item("bg-3", 3, role = "user", kind = "text", text = "background run one"),
            Item("bg-4", 4, role = "assistant", kind = "text", text = "quiet one"),
            Item("bg-5", 5, role = "user", kind = "text", text = "background run two"),
            Item("bg-6", 6, role = "assistant", kind = "text", text = "quiet two"),
            Item("bg-7", 7, role = "user", kind = "text", text = "background run three"),
            Item("bg-8", 8, role = "assistant", kind = "text", text = "quiet three"),
            Item("bg-9", 9, role = "tool_result", kind = "tool_result", text = "ok"),
            Item("bg-10", 10, role = "assistant", kind = "text", text = "all background work done"),
        )
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                queries += query
                when {
                    query.fromSeq != null -> ItemsResponse(
                        items = listOf(Item("inner", 11, role = "assistant", kind = "text", text = "inner")),
                        more = false, toSeq = query.throughSeq,
                    )
                    query.foldBackground -> ItemsResponse(
                        items = listOf(foldItem), hasMore = false, toSeq = tailSeq,
                    )
                    else -> ItemsResponse(items = unfolded, hasMore = false, toSeq = tailSeq)
                }
            }
        }
        val repo = HubChatRepository(
            transport = transport,
            connection = FakeConnection(),
            cache = FakeItemsCache(CachedChat()),
            sessions = FakeSessions(),
            scope = scope,
        )
        repo.setBackgroundFoldRequest(key, true)
        val snapshots = CopyOnWriteArrayList<ChatSnapshot>()
        val observer: Job = scope.launch { repo.observe(key).collect { snapshots += it } }
        try {
            // Cold open with the hint on lands the server placeholder.
            awaitUntil { queries.any { it.fromSeq == null && it.foldBackground } }
            awaitUntil { snapshots.any { it.items.any { item -> item.id == foldItem.id } } }

            // on -> off must refetch with fold_background=0 and replace the placeholder window.
            repo.setBackgroundFoldRequest(key, false)
            awaitUntil { queries.any { it.fromSeq == null && !it.foldBackground } }
            awaitUntil {
                snapshots.lastOrNull()?.let { snap ->
                    snap.items.any { it.id == "bg-6" } && snap.items.none { it.id == foldItem.id }
                } == true
            }
            val offLatest = queries.filter { it.fromSeq == null && !it.foldBackground }
            assertEquals(1, offLatest.size)
            assertFalse(offLatest.single().foldBackground)

            // Re-asserting the same value is a no-op and must not trigger another reload.
            repo.setBackgroundFoldRequest(key, false)
            delay(150)
            assertEquals(1, queries.count { it.fromSeq == null && !it.foldBackground })
        } finally {
            observer.cancelAndJoin()
            job.cancel()
        }
    }

    @Test
    fun timelinePolicyUsesFoldClassesOnLatestAndOlderPagingWhileKeepingIncrementalClean() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Default)
        val queries = CopyOnWriteArrayList<ItemsQuery>()
        val latestMeta = persona.core.contracts.generated.TimelineEntryMeta(
            id = persona.core.contracts.generated.TimelineEntryID("transcript:round:bg-20"),
            classId = persona.core.contracts.generated.TimelineEntryClass.PatrolFollowup,
            eligibility = persona.core.contracts.generated.TimelineEligibility.Movable,
            anchor = persona.core.contracts.generated.TimelineAnchor(
                sourceKind = persona.core.contracts.generated.TimelineSourceKind.Transcript,
                seq = 20L,
                throughSeq = 21L,
            ),
        )
        val olderMeta = persona.core.contracts.generated.TimelineEntryMeta(
            id = persona.core.contracts.generated.TimelineEntryID("transcript:round:bg-5"),
            classId = persona.core.contracts.generated.TimelineEntryClass.Supervision,
            eligibility = persona.core.contracts.generated.TimelineEligibility.LockedOutside,
            lockReason = persona.core.contracts.generated.TimelineLockReason.FailureOrAlert,
            anchor = persona.core.contracts.generated.TimelineAnchor(
                sourceKind = persona.core.contracts.generated.TimelineSourceKind.Transcript,
                seq = 5L,
                throughSeq = 6L,
            ),
        )
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                queries += query
                when {
                    query.afterSeq != null -> ItemsResponse(
                        items = listOf(Item("inc-22", 22, role = "assistant", kind = "text", text = "delta")),
                        fromSeq = 22, toSeq = 22, moreAfter = false,
                    )
                    query.beforeSeq != null -> ItemsResponse(
                        items = listOf(
                            Item("bg-5", 5, role = "user", kind = "text", text = "older"),
                            Item("bg-6", 6, role = "assistant", kind = "text", text = "older reply"),
                        ),
                        hasMore = false, fromSeq = 5, toSeq = 6,
                        timelineEntries = listOf(olderMeta),
                    )
                    else -> ItemsResponse(
                        items = listOf(
                            Item("bg-20", 20, role = "user", kind = "text", text = "latest"),
                            Item("bg-21", 21, role = "assistant", kind = "text", text = "latest reply"),
                        ),
                        hasMore = true, fromSeq = 20, toSeq = 21,
                        timelineEntries = listOf(latestMeta),
                    )
                }
            }
        }
        val connection = FakeConnection()
        val repo = HubChatRepository(
            transport = transport,
            connection = connection,
            cache = FakeItemsCache(CachedChat()),
            sessions = FakeSessions(),
            scope = scope,
        )
        repo.setBackgroundFoldPolicy(
            key,
            persona.core.contracts.api.BackgroundFoldRequest.Timeline("patrol_followup,supervision"),
        )
        val snapshots = CopyOnWriteArrayList<ChatSnapshot>()
        val observer: Job = scope.launch { repo.observe(key).collect { snapshots += it } }
        try {
            awaitUntil { snapshots.any { it.items.any { item -> item.seq == 20 } && it.timelineEntries.isNotEmpty() } }
            val latestQuery = queries.first { it.beforeSeq == null && it.afterSeq == null && it.fromSeq == null }
            assertTrue(latestQuery.timelineMeta)
            assertEquals("patrol_followup,supervision", latestQuery.foldClasses)
            assertFalse(latestQuery.foldBackground)

            // Older pagination must preserve the exact before_seq anchor (20) and keep timeline fold_classes.
            repo.loadOlder(key)
            awaitUntil { snapshots.any { it.items.any { item -> item.seq == 5 } } }
            val olderQuery = queries.first { it.beforeSeq != null }
            assertEquals(20, olderQuery.beforeSeq)
            assertTrue(olderQuery.timelineMeta)
            assertEquals("patrol_followup,supervision", olderQuery.foldClasses)
            assertFalse(olderQuery.foldBackground)
            val mergedMetaIds = snapshots.last().timelineEntries.map { it.id.raw }.toSet()
            assertEquals(setOf("transcript:round:bg-20", "transcript:round:bg-5"), mergedMetaIds)

            // Switching to all-outside adopted timeline triggers reload with foldClasses="" and no foldBackground.
            repo.setBackgroundFoldPolicy(key, persona.core.contracts.api.BackgroundFoldRequest.Timeline(""))
            awaitUntil { queries.any { it.beforeSeq == null && it.timelineMeta && it.foldClasses == "" } }
            assertTrue(queries.none { it.afterSeq != null && (it.timelineMeta || it.foldClasses != null) })
        } finally {
            observer.cancelAndJoin()
            job.cancel()
        }
    }

    @Test
    fun coldOpenOfflineShowsCachedSnapshotAndFirstNetworkPageReplacesOldFoldGroupingWithoutMerging() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Default)
        val cachedLegacyFold = Item(
            "bgfold-legacy-old#0", 3, role = "assistant", kind = "fold",
            fold = Fold(
                throughSeq = 10, scope = "background", rounds = 2,
                categories = listOf(FoldCategoryCount("patrol", 2)),
            ),
        )
        val cachedItems = listOf(
            Item("u1", 1, role = "user", kind = "text", text = "hi"),
            cachedLegacyFold,
            Item("a11", 11, role = "assistant", kind = "text", text = "latest"),
        )
        val newTimelineFold = Item(
            "bgfold-timeline-new#0", 3, role = "assistant", kind = "fold",
            fold = Fold(
                throughSeq = 10, scope = "background", rounds = 1,
                categories = listOf(FoldCategoryCount("patrol", 1)),
            ),
        )
        val networkGate = kotlinx.coroutines.CompletableDeferred<Boolean>()
        var failNetwork = true
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                if (failNetwork) throw java.io.IOException("offline")
                ItemsResponse(
                    items = listOf(
                        Item("u1", 1, role = "user", kind = "text", text = "hi"),
                        newTimelineFold,
                        Item("a11", 11, role = "assistant", kind = "text", text = "latest"),
                    ),
                    hasMore = false,
                    toSeq = 11,
                )
            }
        }
        val repo = HubChatRepository(
            transport = transport,
            connection = FakeConnection(),
            cache = FakeItemsCache(CachedChat(items = cachedItems, covered = 11, hasMore = false)),
            sessions = FakeSessions(),
            scope = scope,
        )
        val snapshots = CopyOnWriteArrayList<ChatSnapshot>()
        val observer: Job = scope.launch { repo.observe(key).collect { snapshots += it } }
        try {
            // Cold open while offline must display the cached snapshot immediately (never blank).
            awaitUntil { snapshots.any { it.items.any { item -> item.id == cachedLegacyFold.id } } }
            assertFalse(snapshots.last().items.isEmpty())

            // Switching fold policy while still offline keeps the cached snapshot visible (never blank).
            repo.setBackgroundFoldPolicy(
                key,
                persona.core.contracts.api.BackgroundFoldRequest.Timeline("patrol_followup"),
            )
            delay(100)
            assertTrue(snapshots.last().items.any { it.id == cachedLegacyFold.id })
            assertTrue(snapshots.none { it.items.isEmpty() && snapshots.indexOf(it) > 0 })

            // Once network returns, the first authoritative page replaces the whole cached grouping cleanly:
            // old legacy fold placeholder is gone and never merged alongside the new timeline fold placeholder.
            failNetwork = false
            networkGate.complete(true)
            repo.retryLatest(key)
            awaitUntil {
                snapshots.lastOrNull()?.let { snap ->
                    snap.items.any { it.id == newTimelineFold.id } &&
                        snap.items.none { it.id == cachedLegacyFold.id }
                } == true
            }
            assertEquals(listOf("u1", newTimelineFold.id, "a11"), snapshots.last().items.map { it.id })
        } finally {
            observer.cancelAndJoin()
            job.cancel()
        }
    }

    @Test
    fun coldOpenCachedUnfoldedUserItemsAreReplacedWholeWhenTimelinePageFoldsThem() = runBlocking {
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Default)
        val cachedUnfolded = listOf(
            Item("u1", 1, role = "user", kind = "text", text = "hi"),
            Item("bg-user-3", 3, role = "user", kind = "text", text = "patrol prompt"),
            Item("bg-assistant-4", 4, role = "assistant", kind = "text", text = "patrol ok"),
            Item("a5", 5, role = "assistant", kind = "text", text = "summary"),
        )
        val foldedPlaceholder = Item(
            "bgfold-timeline#0", 3, role = "assistant", kind = "fold",
            fold = Fold(throughSeq = 4, scope = "background", rounds = 1),
        )
        val transport = FakeChatTransport().apply {
            fetch = {
                ItemsResponse(
                    items = listOf(
                        Item("u1", 1, role = "user", kind = "text", text = "hi"),
                        foldedPlaceholder,
                        Item("a5", 5, role = "assistant", kind = "text", text = "summary"),
                    ),
                    hasMore = false,
                    toSeq = 5,
                )
            }
        }
        val repo = HubChatRepository(
            transport = transport,
            connection = FakeConnection(),
            cache = FakeItemsCache(CachedChat(items = cachedUnfolded, covered = 5, hasMore = false)),
            sessions = FakeSessions(),
            scope = scope,
        )
        repo.setBackgroundFoldPolicy(
            key,
            persona.core.contracts.api.BackgroundFoldRequest.Timeline("patrol_followup"),
        )
        val snapshots = CopyOnWriteArrayList<ChatSnapshot>()
        val observer: Job = scope.launch { repo.observe(key).collect { snapshots += it } }
        try {
            awaitUntil {
                snapshots.lastOrNull()?.let { snap ->
                    snap.items.any { it.id == foldedPlaceholder.id }
                } == true
            }
            // Cached unfolded background user item must NOT remain merged beside the new fold placeholder.
            assertEquals(listOf("u1", foldedPlaceholder.id, "a5"), snapshots.last().items.map { it.id })
        } finally {
            observer.cancelAndJoin()
            job.cancel()
        }
    }
}
