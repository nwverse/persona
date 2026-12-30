package persona.core.domain.tasks

import java.lang.management.ManagementFactory
import java.time.Clock
import java.time.Instant
import java.time.ZoneOffset
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AssistantFeedEvent
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.FeedPageReader
import persona.core.contracts.api.FeedTail
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi

/** Reading a large feed: one read at a time, the latest cards first, and never more of it held than the text budget. */
class FeedTailTest {
    /** A hub with [cards], oldest first: ordinary reads page through them, a tail read has the newest and the open ones. */
    private class Hub(var cards: List<FeedItem>, private val tail: Int? = 3, private val page: Int = 500) : TasksApi {
        /** The `since` of every ordinary read's first page; "tail" for a tail read. */
        val asked = mutableListOf<String?>()
        var pages = 0
        var gate: CompletableDeferred<Unit>? = null
        var fail = false
        var failure: () -> Throwable = { IllegalStateException("offline") }
        var plans = emptyMap<String, TaskPlan>()
        var todos = emptyList<Todo>()

        override fun feedPages(conversation: String) = FeedPageReader { since, cursor ->
            if (cursor == null) asked += since
            pages++
            val range = cards.filter { since == null || time(it) > Instant.parse(since) }
            val from = cursor?.toInt() ?: 0
            gate?.await()
            if (fail) throw failure()
            val next = from + page
            FeedResponse(range.drop(from).take(page), plans = plans, nextCursor = if (next < range.size) "$next" else "")
        }

        override suspend fun feedTail(conversation: String): FeedTail? {
            if (tail == null) return null
            asked += "tail"
            val timeline = cards.filter { it.kind !in setOf("receipt", "report", "review") }
            val page = timeline.takeLast(tail)
            val pending = cards.filter { it !in page && (it.isOpenDraft() || plans[it.ref]?.isPendingStart == true) }
            gate?.await()
            if (fail) throw failure()
            return FeedTail(FeedResponse(page, plans = plans, watermark = "now", pendingItems = pending),
                page.firstOrNull()?.at.takeIf { page.size < timeline.size })
        }

        private fun FeedItem.isOpenDraft() = kind == "message" && canSend
        override suspend fun feed(conversation: String, since: String?): FeedResponse = error("unused")
        override suspend fun todos() = todos
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    private class Connection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = true
    }

    private val connection = Connection()

    private fun store(api: TasksApi, chars: Long = 4_000_000) = TasksStore(api, connection, CoroutineScope(Dispatchers.Unconfined),
        clock = Clock.fixed(now, ZoneOffset.UTC), maxFeedTextChars = chars)

    private fun TasksStore.open() {
        retainConversation("c")
        load("c")
    }

    private fun TasksStore.ids() = feeds.value["c"].orEmpty().map { it.id }

    @Test fun whoeverAsksWhileAFeedIsReadSharesOneMoreReadOfWhatCameSince() {
        for (tail in listOf(null, 3)) {
            val hub = Hub(days(1..10), tail).apply { gate = CompletableDeferred() }
            val store = store(hub)
            store.retainConversation("c")
            // The page, the tray, the overlay and the reconnect of one start.
            repeat(4) { store.load("c") }
            assertEquals(1, hub.asked.size)
            hub.gate?.complete(Unit)
            assertEquals(day(10).at, hub.asked.last())
            assertEquals(if (tail == null) listOf(null, day(10).at) else listOf("tail", before(8), day(10).at), hub.asked)
        }
    }

    @Test fun aReadThatFailedIsTriedAgainForWhoAskedMeanwhileAndNotOtherwise() {
        val gate = CompletableDeferred<Unit>()
        val hub = Hub(days(1..3), tail = null).apply { this.gate = gate; fail = true }
        val store = store(hub)
        store.retainConversation("c")
        store.load("c")
        store.load("c")
        hub.gate = CompletableDeferred()
        gate.complete(Unit)
        assertEquals(listOf<String?>(null, null), hub.asked)
        hub.fail = false
        hub.gate?.complete(Unit)
        assertEquals(listOf("d1", "d2", "d3"), store.ids())
        assertEquals(2, hub.asked.size)
        // The read has ended: the next one starts.
        store.load("c")
        assertEquals(3, hub.asked.size)
    }

    /** A manager or a proxy that gives up, and a page the heap has no room for, are both a read to try again. */
    @Test fun aReadThatRanOutOfTimeOrMemoryDoesNotStopTheNextOne() {
        for (failure in listOf<() -> Throwable>({ OutOfMemoryError("page") }, { java.util.concurrent.CancellationException("timeout") })) {
            val hub = Hub(days(1..3), tail = null).apply { fail = true; this.failure = failure }
            val store = store(hub)
            store.open()
            hub.fail = false
            store.load("c")
            assertEquals(listOf("d1", "d2", "d3"), store.ids())
        }
    }

    @Test fun aFeedThatStartsWithADraftKeepsTheCardsAfterIt() {
        val hub = Hub(listOf(draft(1)) + days(2..10))
        val store = store(hub)
        store.open()
        store.loadEarlierFeed("c", null)
        assertEquals((1..10).map { "d$it" }, store.ids())
        store.releaseConversation("c") // nobody asks for the older ones again
        hub.cards = hub.cards + day(11)
        store.load("c")
        assertEquals((1..11).map { "d$it" }, store.ids())
    }

    @Test fun aFirstReadHasTheLatestCardsAndEverythingStillOpen() {
        val receipt = day(9).copy(id = "receipt", kind = "receipt", ref = "t")
        val cards = days(1..10).map { if (it.id == "d2") it.copy(kind = "plan", ref = "open") else if (it.id == "d3") draft(3) else it }
        val hub = Hub((cards + receipt).sortedBy(::time)).apply { plans = mapOf("open" to TaskPlan("open", state = "open")) }
        val store = store(hub)
        store.open()
        // The receipt is not in the tail's timeline; the range read after it has it.
        assertEquals(listOf("d2", "d3", "d8", "d9", "receipt", "d10"), store.ids())
        assertEquals(setOf("open"), store.plans.value.keys)
        assertEquals(2, hub.pages + hub.asked.count { it == "tail" })
        store.load("c")
        assertEquals("tail", hub.asked[2]) // for the draft from before what is held whole
        assertEquals(day(10).at, hub.asked.last())
    }

    @Test fun aFirstReadGoesBackADayHoweverManyCardsItHad() {
        val hours = (0..40).map { card("h$it", now.minusSeconds(3_600L * (40 - it))) }
        val store = store(Hub(hours))
        store.open()
        assertEquals((16..40).map { "h$it" }, store.ids())
    }

    @Test fun olderCardsComeAsThePageGetsToTheirMessages() {
        val hub = Hub(days(1..20))
        val store = store(hub)
        store.open()
        assertEquals((18..20).map { "d$it" }, store.ids())
        store.loadEarlierFeed("c", time(day(18)))
        assertEquals(2, hub.asked.size)
        store.loadEarlierFeed("c", time(day(10)))
        assertEquals((10..20).map { "d$it" }, store.ids())
        store.loadEarlierFeed("c", time(day(12)))
        assertEquals(3, hub.asked.size)
        store.loadEarlierFeed("c", null)
        assertEquals((1..20).map { "d$it" }, store.ids())
        store.loadEarlierFeed("c", null)
        assertEquals(4, hub.asked.size)
    }

    @Test fun olderCardsAskedForBeforeTheFirstReadArrivedComeAfterIt() {
        val hub = Hub(days(1..20)).apply { gate = CompletableDeferred() }
        val store = store(hub)
        store.open()
        store.loadEarlierFeed("c", time(day(15)))
        assertEquals(listOf<String?>("tail"), hub.asked)
        hub.gate?.complete(Unit)
        assertEquals((15..20).map { "d$it" }, store.ids())
    }

    @Test fun olderCardsStayAwayFromAConversationNobodyHasOpen() {
        val hub = Hub(days(1..20))
        val store = store(hub)
        store.load("c")
        store.loadEarlierFeed("c", null)
        assertEquals((18..20).map { "d$it" }, store.ids())
    }

    @Test fun anOldDraftDealtWithElsewhereLeavesAndANewerCardDoesNot() {
        val hub = Hub(days(1..10).map { if (it.id == "d2") draft(2) else it })
        val store = store(hub)
        store.open()
        assertEquals(listOf("d2", "d8", "d9", "d10"), store.ids())
        hub.cards = days(1..11).map { if (it.id == "d2") draft(2, "filed_at") else it }
        store.load("c")
        assertEquals(listOf("d8", "d9", "d10", "d11"), store.ids())
    }

    /** What happened to the cards held while the range between was not read is not known: they go, and come back with the page. */
    @Test fun aFirstReadThatDoesNotReachTheCardsHeldReplacesThem() {
        val hub = Hub(days(1..5)).apply { plans = mapOf("p" to TaskPlan("p", state = "open")) }
        hub.cards = hub.cards.map { if (it.id == "d4") it.copy(kind = "plan", ref = "p") else it }
        val store = store(hub)
        store.open()
        store.loadEarlierFeed("c", time(day(4)))
        hub.fail = true
        store.load("c")
        hub.fail = false
        hub.plans = emptyMap() // dismissed while the app was away
        hub.cards = days(1..20)
        store.load("c")
        assertEquals((4..20).map { "d$it" }, store.ids())
        assertEquals("note", store.feeds.value["c"]?.first()?.kind)
        assertEquals(emptySet<String>(), store.plans.value.keys)
    }

    @Test fun aWholeReloadKeepsTheOlderCardsItReaches() {
        val hub = Hub(days(1..20))
        val store = store(hub)
        store.open()
        store.loadEarlierFeed("c", time(day(10)))
        store.load("c", whole = true)
        assertEquals((10..20).map { "d$it" }, store.ids())
        // Still held whole from there on: nothing to read for the page's oldest message.
        val asked = hub.asked.size
        store.loadEarlierFeed("c", time(day(10)))
        assertEquals(asked, hub.asked.size)
    }

    /** A manager without tail reads sends everything, oldest first. */
    @Test fun aWholeFeedOverTheBudgetKeepsItsNewestCardsAndWhatIsOpen() {
        val cards = days(1..60, textChars = 900).map { if (it.id == "d5") draft(5) else it }
        val hub = Hub(cards, tail = null, page = 7)
        val store = store(hub, chars = 10_000)
        store.open()
        assertEquals(listOf("d5") + (51..60).map { "d$it" }, store.ids())
        // The cut leaves no hole and is not read again and again.
        store.loadEarlierFeed("c", null)
        assertEquals(1, hub.asked.size)
        store.load("c")
        assertEquals(listOf("d5") + (51..60).map { "d$it" }, store.ids())
    }

    /** The hub names a card sent elsewhere again, at its old place: first in a range that is over the budget. */
    @Test fun anOldDraftSentElsewhereIsNotCutFromTheReadThatSaysSo() {
        val hub = Hub(listOf(draft(1)) + days(2..5), tail = null, page = 7)
        val store = store(hub, chars = 10_000)
        store.open()
        val sent = draft(1, "sent_at")
        hub.cards = listOf(sent) + days(2..40, textChars = 900)
        store.load("c", whole = true)
        assertFalse("d1" in store.feeds.value["c"].orEmpty().filter { it.canSend }.map { it.id })
        assertEquals("d40", store.ids().last())
    }

    @Test fun anOpenConversationStaysWithinTheTextBudgetAsCardsArrive() = runBlocking {
        val hub = Hub(listOf(draft(1), task(2, "running"), task(3, "finished")), tail = null).apply {
            todos = listOf(Todo(id = "running", title = "t"), Todo(id = "finished", title = "t", doneAt = day(4).at))
        }
        val store = store(hub, chars = 10_000)
        store.reloadTodos()
        store.open()
        for (n in 4..40) connection.events.emit(AssistantFeedEvent("c", day(n, textChars = 900)))
        val held = store.feeds.value["c"].orEmpty()
        assertEquals(listOf("d1", "d2"), held.take(2).map { it.id })
        assertEquals((31..40).map { "d$it" }, held.drop(2).map { it.id })
        assertTrue(held.sumOf(::feedTextChars) <= 10_000)
    }

    /** 58 pages of 500 cards, as one busy conversation had: the pages add up to far more than what is ever held. */
    @Test fun aFeedOfManyPagesIsNeverHeldWhole() {
        var kept = 0
        val read = FeedPages(maxChars = 1_000_000, maxPlans = 10) { _, _ -> false }
        var total = 0L
        for (page in 0 until 58) {
            val cards = (0 until 500).map { card("p$page-$it", now.plusSeconds(page * 500L + it), textChars = 900) }
            total += cards.sumOf(::feedTextChars)
            read.add(FeedResponse(cards, plans = mapOf("p$page" to TaskPlan("p$page", state = "started"))))
            kept = maxOf(kept, read.items.size)
        }
        assertTrue(total > 25_000_000)
        assertTrue("$kept cards", kept < 1_100)
        assertEquals("p57-499", read.items.last().id)
        assertEquals(time(read.items.first()), read.cut?.plusSeconds(1))
        assertEquals(10, read.plans.size)
    }

    @Test fun aCardsTextIsCountedWithoutWritingItsJson() {
        val part = JsonObject((0 until 200).associate { "key$it" to JsonPrimitive("v".repeat(1_000)) })
        val body = JsonObject(mapOf("parts" to JsonArray(List(20) { part }), "n" to JsonPrimitive(7), "none" to JsonNull))
        val item = FeedItem("i", "c", now.toString(), "note", ref = "ref", body = body)
        val exact = 64L + 3 + body.toString().length
        repeat(50) { feedTextChars(item) } // classes loaded, code compiled
        val threads = ManagementFactory.getThreadMXBean() as com.sun.management.ThreadMXBean
        val id = Thread.currentThread().id
        val before = threads.getThreadAllocatedBytes(id)
        val counted = feedTextChars(item)
        val allocated = threads.getThreadAllocatedBytes(id) - before
        assertTrue("$counted for $exact", counted in exact..exact + 200)
        // Its JSON is four million characters.
        assertTrue("$allocated bytes", allocated < 500_000)
    }

    @Test fun aSmallCardCostsAboutItsJson() {
        for (body in listOf<JsonElement?>(null, buildJsonObject { put("a", "b"); put("n", 12) }, JsonObject(emptyMap()))) {
            val exact = 64L + (body?.toString()?.length ?: 0)
            val counted = feedTextChars(FeedItem("i", "c", body = body))
            assertTrue("$counted for $exact", counted in exact..exact + 2)
        }
    }

    private companion object {
        val now: Instant = Instant.parse("2026-11-20T12:00:00Z")
        fun time(item: FeedItem): Instant = Instant.parse(item.at)
        fun card(id: String, at: Instant, textChars: Int = 0) = FeedItem(id, "c", at.toString(), "note",
            body = buildJsonObject { if (textChars > 0) put("text", "x".repeat(textChars)) })
        /** The card of a day, the twentieth the last before [now]. */
        fun day(n: Int, textChars: Int = 0) = card("d$n", now.plusSeconds((n - 21) * 86_400L), textChars)
        fun days(range: IntRange, textChars: Int = 0) = range.map { day(it, textChars) }
        fun before(n: Int) = time(day(n)).minusMillis(1).toString()
        fun draft(n: Int, field: String? = null) = day(n).copy(kind = "message", ref = "example:$n", body = buildJsonObject {
            put("draft", "Reply")
            if (field != null) put(field, now.toString())
        })
        fun task(n: Int, id: String) = day(n).copy(kind = "task", ref = id)
    }
}
