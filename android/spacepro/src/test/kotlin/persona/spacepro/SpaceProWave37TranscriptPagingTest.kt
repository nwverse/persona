package persona.spacepro

import java.io.File
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.InboxFolderMove
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.InboxActionsTransport
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.InboxBulkAction
import persona.core.contracts.api.InboxCreateTaskRequest
import persona.core.contracts.api.InboxCreatedTask
import persona.core.contracts.api.InboxDoneTarget
import persona.core.contracts.api.InboxItemContext
import persona.core.contracts.api.InboxPersonalTodoCreated
import persona.core.contracts.api.InboxPersonalTodoRequest
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.RequestManager
import persona.spacepro.state.HubParitySnapshot
import persona.spacepro.state.InboxItemSummary
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.ScrollTailFingerprint
import persona.spacepro.state.SessionItemsLoadState
import persona.spacepro.state.SpatialFollowBottomPolicy
import persona.spacepro.state.SpatialHubRuntime
import persona.spacepro.state.SpatialInboxCoordinator
import persona.spacepro.state.SpatialInboxModel
import persona.spacepro.state.SpatialInboxUndoToken
import persona.spacepro.state.SpatialInboxWorkbenchState
import persona.spacepro.state.SpatialOlderPageMergeResult
import persona.spacepro.state.SpatialParityCodecs
import persona.spacepro.state.SpatialSessionStreamCoordinator
import persona.spacepro.state.SpatialTranscriptPagingModel
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.SpatialUnreadTailTracker
import persona.spacepro.state.TranscriptRow

class SpaceProWave37TranscriptPagingTest {

    private fun awaitCondition(timeoutMs: Long = 3_000L, predicate: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (predicate()) return
            Thread.sleep(10L)
        }
        assertTrue("Condition not met within ${timeoutMs}ms", predicate())
    }

    private open class FakeChatTransport(
        var onItems: suspend (SessionKey, ItemsQuery) -> ItemsResponse = { _, _ -> ItemsResponse() },
        var onFullItem: suspend (SessionKey, String) -> Item = { _, id -> Item(id = id, seq = 1, kind = "text", text = "full") },
    ) : ChatTransport {
        override suspend fun machines(): List<Machine> = emptyList()
        override suspend fun sessions(): List<Session> = emptyList()
        override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = onItems(session, query)
        override suspend fun interactions(): List<Interaction> = emptyList()
        override suspend fun resolve(id: String, resolution: Resolution) = Unit
        override suspend fun image(session: SessionKey, itemId: String): ByteArray = ByteArray(0)
        override suspend fun fullItem(session: SessionKey, itemId: String): Item = onFullItem(session, itemId)
    }

    private class FakeInboxTransport(
        var onInboxManagers: suspend () -> List<String>? = { listOf("assistant") },
        var onBulk: suspend (List<InboxDoneTarget>, InboxBulkAction) -> JsonObject = { items, _ ->
            buildJsonObject {
                put("changed", buildJsonArray { items.forEach { add(buildJsonObject { put("id", it.id) }) } })
            }
        },
        var onMutes: suspend () -> JsonObject = { buildJsonObject { put("mutes", buildJsonArray {}) } },
    ) : InboxAssistantTransport {
        override val scope: String = "test"
        override suspend fun inbox(): JsonObject = JsonObject(emptyMap())
        override suspend fun setDone(itemId: String, done: Boolean): JsonObject = JsonObject(emptyMap())
        override suspend fun reply(itemId: String?, feedId: String?, text: String, clientId: String): JsonObject = JsonObject(emptyMap())
        override suspend fun messages(feedId: String, around: Long?, before: String?, after: String?): JsonObject = JsonObject(emptyMap())
        override suspend fun assistant(): JsonObject = JsonObject(emptyMap())
        override suspend fun createConversation(main: Boolean): JsonObject = JsonObject(emptyMap())
        override suspend fun pins(): JsonObject = JsonObject(emptyMap())
        override suspend fun mutes(): JsonObject = JsonObject(emptyMap())
        override suspend fun media(ref: String): ByteArray = ByteArray(0)
        override suspend fun inboxManagers(): List<String>? = onInboxManagers()
        override suspend fun inboxFolders(sources: String?): JsonObject = JsonObject(emptyMap())
        override suspend fun moveInboxItemFolder(itemId: String, move: InboxFolderMove): JsonObject = JsonObject(emptyMap())
        override suspend fun suggestion(itemId: String, version: Long, action: String, text: String?, clientId: String): JsonObject = JsonObject(emptyMap())
        override suspend fun bulk(items: List<InboxDoneTarget>, action: InboxBulkAction): JsonObject = onBulk(items, action)
        override suspend fun inboxMutes(): JsonObject = onMutes()
        override suspend fun muteInbox(itemId: String, tag: String): JsonObject = JsonObject(emptyMap())
        override suspend fun unmuteInbox(id: String) = Unit
        override suspend fun handOff(itemId: String, text: String, clientId: String): JsonObject = JsonObject(emptyMap())
    }

    private class FakeInboxActions(
        var onListSections: suspend (String?) -> List<String> = { listOf("Today") },
    ) : InboxActionsTransport {
        override suspend fun collectNow() = Unit
        override suspend fun context(itemId: String): InboxItemContext = InboxItemContext("")
        override suspend fun draft(itemId: String, instruction: String): String = "draft"
        override suspend fun createTaskFromInbox(request: InboxCreateTaskRequest, manager: String?): InboxCreatedTask =
            InboxCreatedTask(id = "t1", title = request.title)
        override suspend fun listPersonalTodoSections(manager: String?): List<String> = onListSections(manager)
        override suspend fun createPersonalTodoFromInbox(
            request: InboxPersonalTodoRequest,
            manager: String?,
        ): InboxPersonalTodoCreated = InboxPersonalTodoCreated(todoId = "pt1", title = request.title ?: "todo")
    }

    private fun buildStreamHarness(
        chat: ChatTransport,
        hubGen: Long = 10L,
    ): Triple<SpatialHubRuntime, MutableStateFlow<SpatialUiState>, SpatialSessionStreamCoordinator> {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val state = MutableStateFlow(SpatialUiState())
        val runtime = SpatialHubRuntime().apply {
            synchronized(hubStorageLock) {
                lifecycleGen = hubGen
                hubCoroutineScope = scope
                activeChatTransport = chat
                activeHubScope = HubScope("hub-1", "gen-$hubGen")
            }
        }
        val coordinator = SpatialSessionStreamCoordinator(
            runtime = runtime,
            state = state,
            defaultScope = scope,
            onSubscribeTerminalAtCurrentSize = { _, _, _ -> false },
            onApplyTerminalEvent = { _, _ -> },
            onEnsureTerminalPreview = { _, _, _ -> },
            onRefreshSessionFiles = {},
            onRefreshSessionReview = {},
            onRefreshLiveSnapshot = { _, _, _, _, _, _, _, _ -> },
            onRefreshHubParity = { _, _, _ -> },
        )
        return Triple(runtime, state, coordinator)
    }

    // =========================================================================
    // 1. Pure SpatialTranscriptPagingModel & mergeSessionItems Invariants
    // =========================================================================

    @Test
    fun pureModelTailMergePreservesOlderProgressHandlesStarGapAndResetsOnEpochChange() {
        // Starred jump inserted seq=5 while contiguous tail starts at seq=50.
        val starredJumpItem = Item(id = "star-5", seq = 5, role = "assistant", kind = "text", text = "Older star")
        val tailResp = ItemsResponse(
            items = listOf(
                Item(id = "i-50", seq = 50, role = "user", kind = "text", text = "Hi"),
                Item(id = "i-51", seq = 51, role = "assistant", kind = "text", text = "Hello"),
            ),
            hasMore = true,
            fromSeq = 50,
            toSeq = 51,
            history = "epoch-A",
        )
        val initial = SpatialTranscriptPagingModel.mergeTailLoadState(
            prev = null,
            existingItems = listOf(starredJumpItem),
            response = tailResp,
            fallbackRetryArmed = false,
        )
        assertFalse(initial.historyEpochChanged)
        assertTrue(initial.loadState.anchored)
        assertTrue(initial.loadState.hasOlder)
        assertEquals("Contiguous oldestSeq must stay at 50 rather than skipping gap to star-5", 50, initial.loadState.oldestSeq)
        assertEquals("epoch-A", initial.loadState.historyToken)

        // User pages all the way to seq=1 (hasOlder becomes false), then a reconnect tail reload returns fromSeq=50, hasMore=true.
        val pagedToStart = initial.loadState.copy(hasOlder = false, oldestSeq = 1)
        val afterReconnect = SpatialTranscriptPagingModel.mergeTailLoadState(
            prev = pagedToStart,
            existingItems = initial.items,
            response = tailResp,
            fallbackRetryArmed = false,
        )
        assertFalse(afterReconnect.historyEpochChanged)
        assertEquals(1, afterReconnect.loadState.oldestSeq)
        assertFalse("Reconnect tail must NOT resurrect hasOlder after user paged to beginning", afterReconnect.loadState.hasOlder)

        // History epoch changes (compaction/rewind) -> resets items, oldestSeq, and flags historyEpochChanged.
        val rewoundResp = ItemsResponse(
            items = listOf(Item(id = "r-10", seq = 10, role = "assistant", kind = "text", text = "Compacted")),
            hasMore = false,
            fromSeq = 10,
            toSeq = 10,
            history = "epoch-B",
        )
        val afterRewind = SpatialTranscriptPagingModel.mergeTailLoadState(
            prev = afterReconnect.loadState.copy(olderError = "stale"),
            existingItems = afterReconnect.items,
            response = rewoundResp,
            fallbackRetryArmed = false,
        )
        assertTrue(afterRewind.historyEpochChanged)
        assertEquals(listOf("r-10"), afterRewind.items.map { it.id })
        assertEquals(10, afterRewind.loadState.oldestSeq)
        assertFalse(afterRewind.loadState.hasOlder)
        assertNull(afterRewind.loadState.olderError)
        assertEquals("epoch-B", afterRewind.loadState.historyToken)
    }

    @Test
    fun pureModelOlderPageGuardsZeroProgressLoopAndEpochMismatch() {
        val prev = SessionItemsLoadState(anchored = true, hasOlder = true, oldestSeq = 20, historyToken = "h1", loadingOlder = true)
        val existing = listOf(Item(id = "i-20", seq = 20, role = "user", kind = "text", text = "now"))

        // Buggy server returns hasMore=true with empty items and unchanged fromSeq -> must break loop.
        val stalled = SpatialTranscriptPagingModel.mergeOlderPageState(
            prev = prev,
            existingItems = existing,
            response = ItemsResponse(items = emptyList(), hasMore = true, fromSeq = 20, history = "h1"),
            expectedHistory = "h1",
        )
        assertTrue(stalled is SpatialOlderPageMergeResult.Applied)
        val applied = stalled as SpatialOlderPageMergeResult.Applied
        assertFalse("Zero-progress older page must clear hasOlder to prevent infinite loops", applied.loadState.hasOlder)
        assertFalse(applied.loadState.loadingOlder)

        // Mismatched history epoch returns EpochChanged.
        val mismatch = SpatialTranscriptPagingModel.mergeOlderPageState(
            prev = prev,
            existingItems = existing,
            response = ItemsResponse(items = listOf(Item(id = "x", seq = 15, text = "x")), hasMore = false, history = "h2"),
            expectedHistory = "h1",
        )
        assertEquals(SpatialOlderPageMergeResult.EpochChanged, mismatch)
    }

    @Test
    fun mergeSessionItemsNeverReTruncatesAlreadyExpandedFullItem() {
        val expanded = Item(
            id = "big-1",
            seq = 42,
            role = "assistant",
            kind = "text",
            text = "A".repeat(4000),
            fullSize = null,
            clientMsgId = "cid-1",
        )
        val truncatedSummary = Item(
            id = "big-1",
            seq = 42,
            role = "assistant",
            kind = "text",
            text = "A".repeat(200) + "…",
            fullSize = 4000,
        )
        val merged = SpatialParityCodecs.mergeSessionItems(listOf(expanded), listOf(truncatedSummary))
        assertEquals(1, merged.size)
        assertNull("Expanded fullSize=null must not be overwritten by truncated summary", merged[0].fullSize)
        assertEquals(4000, merged[0].text.orEmpty().length)
        assertEquals("cid-1", merged[0].clientMsgId)

        // Conversely, expanding a truncated item MUST replace it with full text.
        val expandedFromTruncated = SpatialParityCodecs.mergeSessionItems(listOf(truncatedSummary), listOf(expanded))
        assertNull(expandedFromTruncated[0].fullSize)
        assertEquals(4000, expandedFromTruncated[0].text.orEmpty().length)
    }

    @Test
    fun pureFormattingTruncationCheckAndCredentialRedaction() {
        assertEquals("512 B", SpatialTranscriptPagingModel.formatByteSize(512))
        assertEquals("2.5 KB", SpatialTranscriptPagingModel.formatByteSize(2560))
        assertEquals("21 KB", SpatialTranscriptPagingModel.formatByteSize(21_702))
        assertEquals("1.5 MB", SpatialTranscriptPagingModel.formatByteSize(1_572_864))

        val truncatedRow = TranscriptRow.MessageRow(
            stableId = "m1",
            isUser = false,
            text = "preview…",
            itemId = "m1",
            fullSize = 21_702,
        )
        assertTrue(SpatialTranscriptPagingModel.isRowTruncated(truncatedRow))
        assertFalse(SpatialTranscriptPagingModel.isRowTruncated(truncatedRow.copy(fullSize = null)))
        assertFalse(SpatialTranscriptPagingModel.isRowTruncated(truncatedRow.copy(optimisticStatus = OptimisticStatus.Processing)))

        val err = IllegalStateException("Failed GET https://alice:s3cr3t@hub.example.test/api with Bearer topsecret-tok-99")
        val redacted = SpatialTranscriptPagingModel.redactError(err, "en")
        assertFalse("Must redact Bearer tokens", redacted.contains("topsecret-tok-99"))
        assertFalse("Must redact URL userinfo credentials", redacted.contains("s3cr3t"))
    }

    // =========================================================================
    // 2. Scroll Prepend Protection & Unread Tail Tracker
    // =========================================================================

    @Test
    fun followBottomSkipsPureHeadPrependAndUnreadTrackerIgnoresOlderRows() {
        val key = SessionKey("m1", "s1")
        val beforePrepend = ScrollTailFingerprint(
            sessionKey = key,
            itemCount = 8,
            tailLength = 40,
            tailId = "msg-43",
            tailRevision = 2,
            headId = "msg-36",
        )
        val afterPrepend = beforePrepend.copy(
            itemCount = 10,
            headId = "demo-older-user-1",
        )
        assertFalse(
            "Pure older-history prepend must NEVER yank viewport down to bottom even when wasPinnedToBottom=true",
            SpatialFollowBottomPolicy.shouldAutoScroll(wasPinnedToBottom = true, previous = beforePrepend, current = afterPrepend),
        )
        val afterNewTail = afterPrepend.copy(itemCount = 11, tailId = "msg-44", tailLength = 18)
        assertTrue(
            "New tail arrival while pinned must auto-scroll",
            SpatialFollowBottomPolicy.shouldAutoScroll(wasPinnedToBottom = true, previous = afterPrepend, current = afterNewTail),
        )

        val tracker = SpatialUnreadTailTracker()
        val r36 = TranscriptRow.MessageRow(stableId = "36", isUser = true, text = "Q1")
        val r37 = TranscriptRow.MessageRow(stableId = "37", isUser = false, text = "A1", fullSize = 2000, itemId = "37")
        val initialRows = listOf(r36, r37)
        assertEquals(0, tracker.onUpdate(key, initialRows, isPinnedToBottom = true))

        // User scrolls up.
        assertEquals(0, tracker.onUpdate(key, initialRows, isPinnedToBottom = false))

        // Prepending 2 older messages at the top while scrolled up must keep unreadCount == 0.
        val r34 = TranscriptRow.MessageRow(stableId = "34", isUser = true, text = "Earlier Q")
        val r35 = TranscriptRow.MessageRow(stableId = "35", isUser = false, text = "Earlier A")
        val withOlder = listOf(r34, r35, r36, r37)
        assertEquals(0, tracker.onUpdate(key, withOlder, isPinnedToBottom = false))

        // Expanding truncated middle row r37 must keep unreadCount == 0.
        val withExpanded = listOf(r34, r35, r36, r37.copy(text = "A1 full text", fullSize = null))
        assertEquals(0, tracker.onUpdate(key, withExpanded, isPinnedToBottom = false))

        // New assistant reply arrives at tail -> unreadCount == 1; streaming token growth keeps unreadCount == 1.
        val r38 = TranscriptRow.MessageRow(stableId = "38", isUser = false, text = "Streaming…")
        assertEquals(1, tracker.onUpdate(key, withExpanded + r38, isPinnedToBottom = false))
        assertEquals(1, tracker.onUpdate(key, withExpanded + r38.copy(text = "Streaming… more tokens"), isPinnedToBottom = false))

        // Optimistic local row is NOT counted; second committed tail message bumps unreadCount to 2.
        val opt = TranscriptRow.MessageRow(stableId = "opt-1", isUser = true, text = "local", optimisticStatus = OptimisticStatus.Processing)
        assertEquals(1, tracker.onUpdate(key, withExpanded + r38 + opt, isPinnedToBottom = false))
        val r39 = TranscriptRow.MessageRow(stableId = "39", isUser = false, text = "Follow-up")
        assertEquals(2, tracker.onUpdate(key, withExpanded + r38 + r39, isPinnedToBottom = false))

        // Scrolling back to bottom resets unreadCount to 0.
        assertEquals(0, tracker.onUpdate(key, withExpanded + r38 + r39, isPinnedToBottom = true))
    }

    // =========================================================================
    // 3. Live SpatialSessionStreamCoordinator Paging, fullItem, Fencing & Backlog
    // =========================================================================

    @Test
    fun streamCoordinatorLoadsOlderPagesExpandsFullItemAndPreservesAcrossLiveBacklog() {
        val key = SessionKey("m1", "s1")
        val seenQueries = CopyOnWriteArrayList<ItemsQuery>()
        val failNextOlder = AtomicInteger(1)
        val failNextFull = AtomicInteger(1)
        val fakeChat = FakeChatTransport(
            onItems = { _, query ->
                seenQueries += query
                if (query.beforeSeq == null) {
                    ItemsResponse(
                        items = listOf(
                            Item(id = "i-20", seq = 20, role = "user", kind = "text", text = "Latest question"),
                            Item(id = "i-21", seq = 21, role = "assistant", kind = "text", text = "Cut preview…", fullSize = 8192),
                        ),
                        hasMore = true,
                        fromSeq = 20,
                        toSeq = 21,
                        history = "h1",
                    )
                } else {
                    if (failNextOlder.getAndDecrement() > 0) {
                        throw IllegalStateException("Timeout Bearer secret-older-token")
                    }
                    assertEquals(20, query.beforeSeq)
                    ItemsResponse(
                        items = listOf(
                            Item(id = "i-18", seq = 18, role = "user", kind = "text", text = "Earlier Q"),
                            Item(id = "i-19", seq = 19, role = "assistant", kind = "text", text = "Earlier A"),
                        ),
                        hasMore = false,
                        fromSeq = 18,
                        toSeq = 19,
                        history = "h1",
                    )
                }
            },
            onFullItem = { _, itemId ->
                if (failNextFull.getAndDecrement() > 0) {
                    throw IllegalStateException("502 https://u:pass99@hub.example.test/full")
                }
                Item(
                    id = itemId,
                    seq = 21,
                    role = "assistant",
                    kind = "text",
                    text = "Complete uncut report body for $itemId",
                    fullSize = 8192, // Coordinator must clear fullSize even if server forgets.
                )
            },
        )
        val (runtime, state, coordinator) = buildStreamHarness(fakeChat)
        try {
            coordinator.loadSessionItems(key, expectedHubGen = 10L)
            awaitCondition { state.value.itemsLoadBySession[key]?.anchored == true }
            assertTrue(state.value.itemsLoadBySession[key]?.hasOlder == true)
            assertEquals(20, state.value.itemsLoadBySession[key]?.oldestSeq)

            // 1. First loadOlder fails with redacted error, then retry succeeds.
            coordinator.loadOlderSessionItems(key, expectedHubGen = 10L)
            awaitCondition { state.value.itemsLoadBySession[key]?.olderError != null }
            val olderErr = state.value.itemsLoadBySession[key]?.olderError.orEmpty()
            assertFalse("olderError must redact Bearer tokens", olderErr.contains("secret-older-token"))
            assertFalse(state.value.itemsLoadBySession[key]?.loadingOlder == true)

            coordinator.loadOlderSessionItems(key, expectedHubGen = 10L)
            awaitCondition { state.value.itemsBySession[key].orEmpty().size == 4 }
            assertEquals(listOf(18, 19, 20, 21), state.value.itemsBySession[key].orEmpty().map { it.seq })
            assertFalse(state.value.itemsLoadBySession[key]?.hasOlder == true)
            assertEquals(18, state.value.itemsLoadBySession[key]?.oldestSeq)
            assertNull(state.value.itemsLoadBySession[key]?.olderError)

            // 2. First expandFullItem fails with redacted error, then retry expands full text & clears fullSize.
            coordinator.expandFullItem(key, "i-21", expectedHubGen = 10L)
            awaitCondition { state.value.itemsLoadBySession[key]?.itemExpandErrorsById?.containsKey("i-21") == true }
            val expandErr = state.value.itemsLoadBySession[key]?.itemExpandErrorsById?.get("i-21").orEmpty()
            assertFalse("expandError must redact URL credentials", expandErr.contains("pass99"))

            coordinator.expandFullItem(key, "i-21", expectedHubGen = 10L)
            awaitCondition {
                state.value.itemsBySession[key].orEmpty().firstOrNull { it.id == "i-21" }?.fullSize == null
            }
            val expandedItem = state.value.itemsBySession[key].orEmpty().first { it.id == "i-21" }
            assertEquals("Complete uncut report body for i-21", expandedItem.text)
            assertTrue(state.value.itemsLoadBySession[key]?.expandingItemIds.orEmpty().isEmpty())
            assertTrue(state.value.itemsLoadBySession[key]?.itemExpandErrorsById.orEmpty().isEmpty())

            // 3. Live ItemsEvent(backlog = true) carrying truncated i-21 must preserve expanded text AND oldestSeq/hasOlder!
            coordinator.applyServerEventForTest(
                ItemsEvent(
                    machineId = "m1",
                    sessionId = "s1",
                    items = listOf(Item(id = "i-21", seq = 21, role = "assistant", kind = "text", text = "Cut preview…", fullSize = 8192)),
                    backlog = true,
                    fallback = false,
                ),
                expectedHubGen = 10L,
            )
            val postBacklogItem = state.value.itemsBySession[key].orEmpty().first { it.id == "i-21" }
            assertNull(postBacklogItem.fullSize)
            assertEquals("Complete uncut report body for i-21", postBacklogItem.text)
            assertEquals(18, state.value.itemsLoadBySession[key]?.oldestSeq)
            assertFalse(state.value.itemsLoadBySession[key]?.hasOlder == true)
        } finally {
            synchronized(runtime.hubStorageLock) {
                runtime.hubCoroutineScope?.cancel()
            }
        }
    }

    @Test
    fun streamCoordinatorFencesStaleHubGenAndReloadsOnOlderEpochMismatch() {
        val key = SessionKey("m1", "s1")
        val olderGate = CompletableDeferred<Unit>()
        val olderStarted = CountDownLatch(1)
        val tailCalls = AtomicInteger(0)
        val fakeChat = FakeChatTransport(
            onItems = { _, query ->
                if (query.beforeSeq == null) {
                    val call = tailCalls.incrementAndGet()
                    if (call == 1) {
                        ItemsResponse(
                            items = listOf(Item(id = "i-10", seq = 10, role = "user", kind = "text", text = "old epoch")),
                            hasMore = true,
                            fromSeq = 10,
                            history = "epoch-1",
                        )
                    } else {
                        ItemsResponse(
                            items = listOf(Item(id = "i-1", seq = 1, role = "assistant", kind = "text", text = "new epoch")),
                            hasMore = false,
                            fromSeq = 1,
                            history = "epoch-2",
                        )
                    }
                } else {
                    olderStarted.countDown()
                    olderGate.await()
                    ItemsResponse(
                        items = listOf(Item(id = "stale-5", seq = 5, role = "user", kind = "text", text = "mismatched")),
                        hasMore = false,
                        fromSeq = 5,
                        history = "epoch-2",
                    )
                }
            },
        )
        val (runtime, state, coordinator) = buildStreamHarness(fakeChat)
        try {
            coordinator.loadSessionItems(key, expectedHubGen = 10L)
            awaitCondition { state.value.itemsLoadBySession[key]?.anchored == true }

            // Launch loadOlder, let it hit epoch mismatch -> must discard stale-5 and re-anchor tail on epoch-2!
            coordinator.loadOlderSessionItems(key, expectedHubGen = 10L)
            assertTrue(olderStarted.await(2, TimeUnit.SECONDS))
            olderGate.complete(Unit)
            awaitCondition { state.value.itemsLoadBySession[key]?.historyToken == "epoch-2" }
            assertEquals(listOf("i-1"), state.value.itemsBySession[key].orEmpty().map { it.id })
            assertFalse(state.value.itemsLoadBySession[key]?.loadingOlder == true)

            // Hub gen bump must fence stale fullItem / loadOlder invocations cleanly.
            synchronized(runtime.hubStorageLock) {
                runtime.lifecycleGen = 11L
            }
            coordinator.expandFullItem(key, "i-1", expectedHubGen = 10L)
            assertTrue(state.value.itemsLoadBySession[key]?.expandingItemIds.orEmpty().isEmpty())
        } finally {
            synchronized(runtime.hubStorageLock) {
                runtime.hubCoroutineScope?.cancel()
            }
        }
    }

    // =========================================================================
    // 4. Wave 36 PR #36261 Non-Blocking P2 Inbox Coordinator Follow-Ups
    // =========================================================================

    @Test
    fun wave36FollowUpUndoPreservesPartialHttpFailedIdsAndRefreshesOnUnchangedOutcomes() {
        val lock = Any()
        val gen = AtomicLong(1L)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val refreshCount = AtomicInteger(0)
        val undoCallNum = AtomicInteger(0)
        val undoTargetsSeen = CopyOnWriteArrayList<List<String>>()
        val item1 = InboxItemSummary(id = "i1", hubId = "i1", source = "mail", title = "One", preview = "Preview one", done = true)
        val item2 = InboxItemSummary(id = "i2", hubId = "i2", source = "mail", title = "Two", preview = "Preview two", done = true)
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(inboxItems = listOf(item1, item2)),
                inboxWorkbench = SpatialInboxWorkbenchState(
                    pendingBulkUndo = SpatialInboxUndoToken(
                        action = InboxBulkAction.Done,
                        targets = listOf(InboxDoneTarget("i1", null, null), InboxDoneTarget("i2", null, null)),
                        appIds = setOf("i1", "i2"),
                    ),
                ),
            ),
        )
        val fakeTransport = FakeInboxTransport(
            onBulk = { targets, action ->
                if (action == InboxBulkAction.Reopen) {
                    undoTargetsSeen += targets.map { it.id }
                    if (undoCallNum.incrementAndGet() == 1) {
                        // HTTP 200 partial failure: i1 changed, i2 returned in `failed` -> MUST remain retryable!
                        buildJsonObject {
                            put("changed", buildJsonArray { add(buildJsonObject { put("id", "i1") }) })
                            put("failed", buildJsonArray { add(buildJsonObject { put("id", "i2"); put("error", "busy") }) })
                        }
                    } else {
                        // Retry succeeds with wholly `unchanged` (already reopened on another device) -> MUST still refresh!
                        buildJsonObject {
                            put("changed", buildJsonArray {})
                            put("unchanged", buildJsonArray { add(buildJsonObject { put("id", "i2") }) })
                        }
                    }
                } else {
                    // Wholly unchanged bulk action -> MUST still trigger onInboxChanged refresh!
                    buildJsonObject {
                        put("changed", buildJsonArray {})
                        put("unchanged", buildJsonArray { targets.forEach { add(buildJsonObject { put("id", it.id) }) } })
                    }
                }
            },
        )
        val coord = SpatialInboxCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { gen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeInboxTransportLocked = { fakeTransport },
            activeInboxActionsLocked = { FakeInboxActions() },
            onInboxChanged = { refreshCount.incrementAndGet() },
            transportProvider = { fakeTransport },
        )
        try {
            // 1. Partial HTTP-200 failed reopen preserves i2 in pendingBulkUndo.
            coord.undoLastBulk(expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.bulkRunning && undoCallNum.get() == 1 }
            val remaining = state.value.inboxWorkbench.pendingBulkUndo
            assertNotNull("Failed reopen IDs must stay in pendingBulkUndo for retry", remaining)
            assertEquals(listOf("i2"), remaining!!.targets.map { it.id })
            assertEquals(setOf("i2"), remaining.appIds)
            assertEquals(1, refreshCount.get())

            // 2. Retry Undo sends ONLY i2, gets wholly `unchanged`, clears pendingBulkUndo, and STILL refreshes!
            coord.undoLastBulk(expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.bulkRunning && undoCallNum.get() == 2 }
            assertEquals(listOf(listOf("i1", "i2"), listOf("i2")), undoTargetsSeen.toList())
            assertNull(state.value.inboxWorkbench.pendingBulkUndo)
            assertEquals("Wholly unchanged reopen must still refresh local rows", 2, refreshCount.get())

            // 3. Wholly unchanged forward bulkActOnItems must ALSO refresh!
            val openItem = InboxItemSummary(id = "i3", hubId = "i3", source = "mail", title = "Three", preview = "Preview three", done = false)
            state.value = state.value.copy(hubParity = HubParitySnapshot(inboxItems = listOf(openItem)))
            coord.bulkActOnItems(listOf(openItem.id), InboxBulkAction.Done, expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.bulkRunning && refreshCount.get() >= 3 }
            assertEquals("Wholly unchanged bulk done must still trigger refresh", 3, refreshCount.get())
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun wave36FollowUpCachesPersonalTodoSectionsPerManagerAndLoadsMutesForEmptyOpenManagers() {
        val lock = Any()
        val gen = AtomicLong(1L)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val defaultGate = CompletableDeferred<Unit>()
        val defaultStarted = CountDownLatch(1)
        val mutesQueriedManagers = CopyOnWriteArrayList<String>()

        // Notice hubParity.inboxItems has NO open items for manager "ops"!
        val state = MutableStateFlow(
            SpatialUiState(
                hubParity = HubParitySnapshot(
                    inboxItems = listOf(
                        InboxItemSummary(id = "i-default", hubId = "i-default", source = "mail", title = "Default", preview = "Default preview", done = false),
                    ),
                ),
            ),
        )
        val fakeTransport = FakeInboxTransport(
            onInboxManagers = { listOf("assistant", "ops") },
            onMutes = {
                val mgr = currentCoroutineContext()[RequestManager]?.id.orEmpty()
                mutesQueriedManagers += mgr
                if (mgr == "ops") {
                    buildJsonObject {
                        put("mutes", buildJsonArray {
                            add(buildJsonObject {
                                put("id", "mute-ops-1")
                                put("source", "github")
                                put("tag", "repo")
                                put("value", "nwverse/ops")
                            })
                        })
                    }
                } else {
                    buildJsonObject { put("mutes", buildJsonArray {}) }
                }
            },
        )
        val fakeActions = FakeInboxActions(
            onListSections = { mgr ->
                if (mgr == null) {
                    defaultStarted.countDown()
                    defaultGate.await()
                    listOf("DefaultToday", "DefaultLater")
                } else {
                    listOf("WorkSprint", "WorkReview")
                }
            },
        )
        val coord = SpatialInboxCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { gen.get() },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            activeInboxTransportLocked = { fakeTransport },
            activeInboxActionsLocked = { fakeActions },
            transportProvider = { fakeTransport },
            actionsProvider = { fakeActions },
        )
        try {
            // 1. Concurrent per-manager personal-to-do sections: default in-flight must NOT block "work"!
            coord.loadPersonalTodoSections(manager = null, expectedHubGen = 1L)
            assertTrue(defaultStarted.await(2, TimeUnit.SECONDS))
            coord.loadPersonalTodoSections(manager = "work", expectedHubGen = 1L)
            awaitCondition { "work" in state.value.inboxWorkbench.personalTodoSectionsLoadedManagers }
            assertEquals(listOf("WorkSprint", "WorkReview"), state.value.inboxWorkbench.personalTodoSectionsFor("work"))
            assertTrue(state.value.inboxWorkbench.personalTodoSectionsFor(null).isEmpty())

            defaultGate.complete(Unit)
            awaitCondition { "" in state.value.inboxWorkbench.personalTodoSectionsLoadedManagers }
            assertEquals(listOf("DefaultToday", "DefaultLater"), state.value.inboxWorkbench.personalTodoSectionsFor(null))
            assertEquals(listOf("DefaultToday", "DefaultLater"), state.value.inboxWorkbench.personalTodoSectionsFor("assistant"))
            assertEquals(listOf("WorkSprint", "WorkReview"), state.value.inboxWorkbench.personalTodoSectionsFor("work"))

            // 2. loadMutes must query manager "ops" from inboxManagers() even though "ops" has 0 open inbox items!
            coord.loadMutes(force = true, expectedHubGen = 1L)
            awaitCondition { !state.value.inboxWorkbench.mutesLoading && state.value.inboxWorkbench.mutes.isNotEmpty() }
            assertTrue("Must query default manager", "" in mutesQueriedManagers)
            assertTrue("Must query zero-open-row manager 'ops'", "ops" in mutesQueriedManagers)
            assertEquals(listOf("mute-ops-1"), state.value.inboxWorkbench.mutes.map { it.id })
            assertEquals("ops", state.value.inboxWorkbench.mutes.first().manager)
        } finally {
            scope.cancel()
        }
    }

    // =========================================================================
    // 5. Three-Locale String & Plurals Parity
    // =========================================================================

    @Test
    fun wave37StringsAndPluralsExistAcrossEnZhJa() {
        val candidates = listOf(
            File("src/main/res"),
            File("spacepro/src/main/res"),
            File("android/spacepro/src/main/res"),
        )
        val resDir = candidates.firstOrNull { it.isDirectory }
            ?: error("Could not locate spacepro res directory from ${File(".").absolutePath}")

        val requiredStrings = listOf(
            "spacepro_transcript_load_older",
            "spacepro_transcript_loading_older",
            "spacepro_transcript_show_full",
            "spacepro_transcript_expanding_full",
            "spacepro_transcript_retry_full",
            "spacepro_transcript_jump_to_latest",
            "spacepro_demo_older_user_prompt",
            "spacepro_demo_older_report_preview",
            "spacepro_demo_older_report_full",
        )
        val requiredPlurals = listOf(
            "spacepro_transcript_new_messages",
        )
        for (folder in listOf("values", "values-zh", "values-ja")) {
            val xml = File(resDir, "$folder/strings.xml").readText()
            for (key in requiredStrings) {
                assertTrue("Missing string $key in $folder/strings.xml", xml.contains("name=\"$key\""))
            }
            for (key in requiredPlurals) {
                assertTrue("Missing plurals $key in $folder/strings.xml", xml.contains("<plurals name=\"$key\">"))
            }
        }
    }
}
