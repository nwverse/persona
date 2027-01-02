package persona.core.domain.tasks

import java.lang.management.ManagementFactory
import java.lang.ref.WeakReference
import java.time.Clock
import java.time.Instant
import java.time.ZoneOffset
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AssistantFeedEvent
import persona.core.contracts.AssistantTaskCard
import persona.core.contracts.AssistantTrayEvent
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.JsonCodec
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.SessionsEvent
import persona.core.contracts.TaskPlanEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodosEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.FeedPageReader
import persona.core.contracts.api.FeedTail
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.ConversationTray
import persona.core.contracts.generated.ConversationTrayEpoch
import persona.core.contracts.generated.TimelineAnchor
import persona.core.contracts.generated.TimelineEligibility
import persona.core.contracts.generated.TimelineEntryClass
import persona.core.contracts.generated.TimelineEntryID
import persona.core.contracts.generated.TimelineEntryMeta
import persona.core.contracts.generated.TimelineItemID
import persona.core.contracts.generated.TimelineLockReason
import persona.core.contracts.generated.TimelineSourceKind

/** Reading a large feed: one read at a time, the latest cards first, and never more of it held than the text budget. */
class FeedTailTest {
    /** A hub with [cards], oldest first: ordinary reads page through them, a tail read has the newest and the open ones. */
    private class Hub(
        cards: List<FeedItem>, private val tail: Int? = 3, private val page: Int = 500, private val pendingPage: Int = 100,
    ) : TasksApi {
        /** When each card was last written: reads after a time have those too, at their old place. */
        private val written = HashMap<String, Instant>()
        private var clock = after(cards)
        var cards = cards
            set(value) {
                val old = field.associateBy { it.id }
                clock = maxOf(clock.plusSeconds(1), after(value))
                // `filed_at` is worked out as a card is read: nothing is written for it.
                for (item in value) if (old[item.id] != item && item.filedAt == null) written[item.id] = clock
                field = value
            }

        /** The `since` of every ordinary read's first page; "tail" for a tail read. */
        val asked = mutableListOf<String?>()
        var pages = 0
        /** Reads that were asked for and not answered yet. */
        var waiting = 0
        /** Holds back every answer, as it was when it was asked for. */
        var gate: CompletableDeferred<Unit>? = null
        /** What happens at the hub right after it answered a tail read. */
        var afterTail: () -> Unit = {}
        var fail = false
        var failure: () -> Throwable = { IllegalStateException("offline") }
        var plans = emptyMap<String, TaskPlan>()
        /** On the main conversation: what it says of all open plans. */
        var pendingPlans: List<String>? = null
        var tray: ConversationTray? = null
        var todos = emptyList<Todo>()
        /** Holds back the to-dos. */
        var todoGate: CompletableDeferred<Unit>? = null
        var owner = "assistant"
        /** The cursor whose page does not come. */
        var refused: String? = null

        /** Another hub behind the same address. */
        var replacedBy: Hub? = null

        override fun feedPages(conversation: String): FeedPageReader {
            replacedBy?.let { return it.feedPages(conversation) }
            val captured = owner
            return object : FeedPageReader {
                override val owner = captured
                override suspend fun read(since: String?, cursor: String?) = answer { range(since, cursor) }
                override suspend fun tail(cursor: String?) = latest(cursor)
            }
        }

        private fun range(since: String?, cursor: String?): FeedResponse {
            if (cursor == null) asked += since else check(cursor != refused) { "page refused" }
            pages++
            val range = cards.filter { since == null || maxOf(time(it), written[it.id] ?: Instant.MIN) > Instant.parse(since) }
            val next = (cursor?.toInt() ?: 0) + page
            return FeedResponse(range.drop(next - page).take(page), plans = plans, tray = tray,
                pendingPlanIds = pendingPlans.takeIf { cursor == null },
                watermark = clock.toString().takeIf { tail != null && since != null && cursor == null },
                nextCursor = if (next < range.size) "$next" else "")
        }

        private suspend fun latest(cursor: String?): FeedTail? {
            if (tail == null) return null
            if (cursor == null) asked += "tail"
            return answer {
                val open = todos.filter { it.done == null }.map { it.id }
                val timeline = cards.filter { it.kind !in setOf("receipt", "report", "review") }
                val page = timeline.takeLast(tail)
                val pending = cards.filter { it !in page && (it.isOpenDraft() || plans[it.ref]?.isPendingStart == true || it.ref in open) }
                val next = (cursor?.toInt() ?: 0) + pendingPage
                val shown = pending.drop(next - pendingPage).take(pendingPage)
                val more = if (next < pending.size) "$next" else ""
                if (cursor != null) FeedTail(FeedResponse(plans = plans, pendingItems = shown, pendingCursor = more), null)
                else FeedTail(FeedResponse(page, plans = plans, watermark = clock.toString(), pendingItems = shown, pendingCursor = more,
                    pendingPlanIds = pendingPlans),
                    page.firstOrNull()?.at.takeIf { page.size < timeline.size }).also { afterTail() }
            }
        }

        private suspend fun <T> answer(ask: () -> T): T {
            val answer = ask()
            waiting++
            try {
                assertEquals("reads at once", 1, waiting)
                gate?.await()
            } finally {
                waiting--
            }
            if (fail) throw failure()
            return answer
        }

        private fun FeedItem.isOpenDraft() = kind == "message" && canSend
        override suspend fun feed(conversation: String, since: String?): FeedResponse = error("unused")
        override suspend fun todos(): List<Todo> {
            todoGate?.await()
            return todos
        }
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
            assertEquals(if (tail == null) listOf(null, day(10).at) else listOf("tail", before(8), day(10).let { time(it).plusSeconds(1).toString() }), hub.asked)
        }
    }

    /** A refresh, a whole read and older cards, asked for in any order. */
    @Test fun aWholeReadWaitsForTheOneOnItsWayAndTakesTheOthersAlong() {
        for (tail in listOf(null, 3)) {
            val hub = Hub(days(1..10), tail)
            val store = store(hub)
            store.open()
            val gate = CompletableDeferred<Unit>()
            hub.gate = gate
            val before = hub.asked.size
            store.load("c", whole = true)
            assertEquals(before + 1, hub.asked.size)
            store.load("c")
            store.load("c", whole = true)
            store.loadEarlierFeed("c", null)
            store.load("c")
            assertEquals(before + 1, hub.asked.size)
            assertEquals(1, hub.waiting)
            gate.complete(Unit)
            assertEquals(if (tail == null) listOf(null, null) else listOf("tail", before(8), "tail", before(8), null), hub.asked.drop(before))
            assertEquals((1..10).map { "d$it" }, store.ids())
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
        assertEquals(time(day(10)).plusSeconds(1).toString(), hub.asked.last())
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
        store.load("c", whole = true)
        hub.fail = false
        hub.plans = mapOf("p" to TaskPlan("p", state = "dismissed")) // while the app was away
        hub.cards = hub.cards + days(6..20)
        store.load("c")
        assertEquals((4..20).map { "d$it" }, store.ids())
        assertFalse(store.plans.value.getValue("p").isPendingStart)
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
        assertFalse("d1" in store.feeds.value["c"].orEmpty().filter { it.kind == "message" && it.canSend }.map { it.id })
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

    /** The range is read after the tail: a plan dismissed in between is open in the one and dismissed in the other. */
    @Test fun whatChangesBetweenTheTailAndTheRangeIsKeptAsTheRangeHasIt() {
        for (plan in listOf(9, 2)) {
            val hub = Hub(days(1..10).map { if (it.id == "d$plan") it.copy(kind = "plan", ref = "p") else it })
            hub.plans = mapOf("p" to TaskPlan("p", state = "open"))
            hub.afterTail = {
                hub.plans = mapOf("p" to TaskPlan("p", state = "dismissed"))
                hub.cards = hub.cards.map { if (it.id == "d$plan") it.copy(body = JsonPrimitive("dismissed")) else it }
            }
            val store = store(hub)
            store.open()
            assertFalse(store.plans.value.getValue("p").isPendingStart)
            // The older one is no longer open: it comes with its neighbours, as the page gets there.
            assertEquals(listOfNotNull(JsonPrimitive("dismissed").takeIf { plan == 9 }),
                store.feeds.value["c"].orEmpty().filter { it.id == "d$plan" }.map { it.body })
        }
    }

    /** An answer for older cards that was on its way when a plan was dismissed must not open it again. */
    @Test fun olderCardsAndARefreshAreReadOneAfterTheOther() {
        val hub = Hub(days(1..10).map { if (it.id == "d2") it.copy(kind = "plan", ref = "p") else it })
        hub.plans = mapOf("p" to TaskPlan("p", state = "open"))
        val store = store(hub)
        store.open()
        val gate = CompletableDeferred<Unit>()
        hub.gate = gate
        store.loadEarlierFeed("c", null)
        assertEquals(1, hub.waiting)
        hub.plans = mapOf("p" to TaskPlan("p", state = "dismissed"))
        val asked = hub.asked.size
        store.load("c", whole = true)
        store.load("c")
        assertEquals(asked, hub.asked.size)
        gate.complete(Unit)
        assertEquals(listOf("tail", before(8)), hub.asked.drop(asked))
        assertFalse(store.plans.value.getValue("p").isPendingStart)
        assertEquals((1..10).map { "d$it" }, store.ids())
    }

    /** The answer was worked out before the event that arrived ahead of it. */
    @Test fun anEventIsNotUndoneByAnAnswerFromBeforeIt() = runBlocking {
        val hub = Hub(days(1..10).map { if (it.id == "d2") it.copy(kind = "plan", ref = "p") else it })
        hub.plans = mapOf("p" to TaskPlan("p", state = "open"))
        hub.tray = tray("before", 9)
        val store = store(hub)
        store.open()
        hub.gate = CompletableDeferred()
        store.load("c", whole = true)
        connection.events.emit(TaskPlanEvent(TaskPlan("p", state = "dismissed")))
        connection.events.emit(AssistantTrayEvent("c", tray("after", 1)))
        hub.gate?.complete(Unit)
        assertFalse(store.plans.value.getValue("p").isPendingStart)
        assertEquals(tray("after", 1), store.trays.value["c"])
    }

    /** Asked for before the connection was lost: whatever was missed meanwhile, nothing of it is kept. */
    @Test fun anAnswerFromAnEarlierConnectionIsAskedForAgain() {
        for (earlier in listOf(false, true)) {
            connection.state.value = ConnectionState.WaitingForNetwork
            val hub = Hub(days(1..10).map { if (it.id == "d2") it.copy(kind = "plan", ref = "p") else it })
            hub.plans = mapOf("p" to TaskPlan("p", state = "open"))
            hub.tray = tray("before", 9)
            val store = store(hub)
            connection.state.value = ConnectionState.Online
            store.open()
            val gate = CompletableDeferred<Unit>()
            hub.gate = gate
            if (earlier) store.loadEarlierFeed("c", null) else store.load("c", whole = true)
            connection.state.value = ConnectionState.WaitingForNetwork
            hub.plans = mapOf("p" to TaskPlan("p", state = "dismissed"))
            hub.tray = tray("after", 1)
            val shown = mutableListOf<Boolean>()
            val watching = CoroutineScope(Dispatchers.Unconfined).launch { store.plans.collect { shown += it.getValue("p").isPendingStart } }
            hub.gate = null
            val asked = hub.asked.size
            gate.complete(Unit)
            assertTrue(hub.asked.size > asked)
            connection.state.value = ConnectionState.Online
            watching.cancel()
            assertEquals(listOf(true, false), shown.distinct())
            assertEquals(tray("after", 1), store.trays.value["c"])
        }
    }

    /** `filed_at` comes with no event and with no change to the card: only a read of the card itself tells. */
    @Test fun aDraftDealtWithWhileTheConnectionWasDownIsAskedAboutWhereverItIs() {
        // Older than what fits, from a manager without tail reads; also as one of two cards of the same time.
        for (twin in listOf(false, true)) {
            val rest = days(2..60, textChars = 900) + listOfNotNull(day(1).copy(id = "d0").takeIf { twin })
            val hub = Hub((listOf(draft(1)) + rest).sortedWith(compareBy({ time(it) }, { it.id })), tail = null, page = 7)
            val store = store(hub, chars = 10_000)
            store.open()
            assertEquals("d1", store.ids().first { it != "d0" })
            hub.cards = hub.cards.map { if (it.id == "d1") draft(1, "filed_at") else it }
            store.load("c")
            assertEquals(emptyList<String>(), store.feeds.value["c"].orEmpty().filter { it.kind == "message" && it.canSend }.map { it.id })
            assertTrue(store.feeds.value["c"].orEmpty().sumOf(::feedTextChars) <= 10_000)
        }
        // Asked for while the first read, which still has it open, is on its way.
        for (tail in listOf(null, 3)) {
            val hub = Hub(listOf(draft(1)) + days(2..10), tail).apply { gate = CompletableDeferred() }
            val store = store(hub)
            store.open()
            hub.cards = hub.cards.map { if (it.id == "d1") draft(1, "filed_at") else it }
            store.load("c")
            hub.gate?.complete(Unit)
            assertEquals(emptyList<String>(), store.feeds.value["c"].orEmpty().filter { it.kind == "message" && it.canSend }.map { it.id })
        }
    }

    /** A card an event brought says nothing about the ones before it: the next read goes on from the hub's own time. */
    @Test fun aCardAnEventBroughtDoesNotHideOnesMissedBeforeIt() = runBlocking {
        for (tail in listOf(null, 3)) {
            val hub = Hub(days(1..10), tail)
            val store = store(hub)
            store.open()
            hub.cards = days(1..12)
            connection.events.emit(AssistantFeedEvent("c", day(12)))
            store.load("c")
            assertEquals(listOf("d10", "d11", "d12"), store.ids().takeLast(3))
            assertEquals(if (tail == null) day(10).at else time(day(10)).plusSeconds(1).toString(), hub.asked.last())
        }
    }

    @Test fun theHubsTimeCountsOnlyOnceEveryPageOfItsRangeIsIn() {
        val hub = Hub(days(1..10), page = 2)
        val store = store(hub)
        store.open()
        hub.cards = days(1..15)
        val asked = hub.asked.size
        hub.refused = "2"
        store.load("c")
        assertEquals(listOf("d8", "d9", "d10"), store.ids())
        hub.refused = null
        store.load("c")
        assertEquals((8..15).map { "d$it" }, store.ids())
        store.load("c")
        val times = listOf(10, 10, 15).map { time(day(it)).plusSeconds(1).toString() }
        assertEquals(times, hub.asked.drop(asked))
    }

    /** The time of one manager's feed says nothing about another's. */
    @Test fun aConversationThatMovedToAnotherManagerIsReadAnew() {
        val hub = Hub(days(1..10))
        val store = store(hub)
        store.open()
        hub.owner = "other"
        store.load("c")
        assertEquals("tail", hub.asked[2])
        hub.gate = CompletableDeferred()
        store.load("c")
        hub.owner = "assistant"
        val asked = hub.asked.size
        hub.gate?.complete(Unit)
        assertEquals("tail", hub.asked[asked])
        assertEquals(listOf("d8", "d9", "d10"), store.ids())
    }

    /** At a start the feed is often there before the to-dos: that a task runs is not known yet as its card is weighed. */
    @Test fun aRunningTasksCardIsKeptThoughTheToDosComeLater() {
        for (tail in listOf(null, 3)) for (kind in listOf("task", "start_remedy")) {
            val cards = listOf(task(1, "running").copy(kind = kind), task(2, "finished")) + days(3..60, textChars = 900)
            val hub = Hub(cards, tail, page = 7).apply {
                todos = listOf(Todo(id = "running", title = "t"), Todo(id = "finished", title = "t", doneAt = day(4).at))
                todoGate = CompletableDeferred()
            }
            val store = store(hub, chars = 10_000)
            store.open()
            if (tail != null) assertEquals("d1", store.ids().first())
            hub.todoGate?.complete(Unit)
            store.reloadTodos()
            assertEquals(listOf("d1", "d51"), store.ids().take(2))
            store.load("c")
            assertEquals(listOf("d1", "d51"), store.ids().take(2))
            // It is over: now it goes like any other.
            hub.todos = hub.todos.map { it.copy(doneAt = day(5).at) }
            store.reloadTodos()
            store.load("c", whole = true)
            assertFalse("d1" in store.ids())
        }
    }

    /** The hub has a newer copy of every card held, and not all of them fit: the older copies must not stay on. */
    @Test fun cardsThatGrewStayWithinTheBudgetWhileTheyAreRead() {
        val before = (0 until 4_000).map { card("n$it", now.plusSeconds(it.toLong()), textChars = 900) }
        val after = before.map { card(it.id, time(it), textChars = 10_000) }
        val read = FeedPages(4_000_000, 10, OpenWork(true, emptySet(), emptySet(), emptySet()) { null }, before.mapTo(HashSet()) { it.id })
        for (page in after.chunked(500)) {
            read.add(FeedResponse(page))
            assertTrue("${read.chars}", read.chars <= 4_000_000)
            assertEquals(read.chars, read.items.sumOf(::feedTextChars))
        }
        assertEquals(before.map { it.id }.toSet(), read.outdated + read.items.map { it.id })

        val hub = Hub(before, tail = null)
        val store = store(hub)
        store.open()
        assertEquals(4_000, store.ids().size)
        hub.cards = after
        store.load("c", whole = true)
        assertEquals(after.takeLast(store.ids().size), store.feeds.value["c"])
        assertTrue(store.feeds.value["c"].orEmpty().sumOf(::feedTextChars) in 3_900_000..4_000_000)
    }

    /** Drafts alone can be over the budget too. The newest card stays, however large. */
    @Test fun openCardsAreBoundedTooOldestFirst() {
        fun large(n: Int) = draft(n).let { it.copy(body = JsonObject((it.body as JsonObject) + ("text" to JsonPrimitive("x".repeat(3_000))))) }
        for (tail in listOf(null, 3)) {
            val hub = Hub((1..8).map(::large) + day(9), tail, page = 2)
            val store = store(hub, chars = 10_000)
            store.open()
            assertEquals(listOf("d6", "d7", "d8", "d9"), store.ids())
            hub.cards = hub.cards + day(10, textChars = 20_000)
            store.load("c")
            assertEquals(listOf("d10"), store.ids())
        }
    }

    /** 207 days, a card each: the whole feed fits, although little room is left beside its latest cards. */
    @Test fun olderCardsComeAsLongAsThereIsRoomForThem() {
        val start = now.minusSeconds(208 * 86_400L)
        val cards = (1..207).map { card("n$it", start.plusSeconds(it * 86_400L), textChars = if (it <= 7) 0 else 17_700) }
        val store = store(Hub(cards, tail = 200))
        store.open()
        assertEquals(200, store.ids().size)
        store.loadEarlierFeed("c", null)
        assertEquals(cards, store.feeds.value["c"])
        // One card more than fits: the older ones that do not go, and are not asked for over and over.
        val full = Hub(cards.mapIndexed { n, card -> if (n == 3) card.copy(body = JsonPrimitive("x".repeat(500_000))) else card }, tail = 200)
        val other = store(full)
        other.open()
        repeat(3) { other.loadEarlierFeed("c", null) }
        assertEquals((5..207).map { "n$it" }, other.ids())
        assertEquals(3, full.asked.size)
    }

    /** The next older card may be larger than the room left: it does not take the place of what is still open further back. */
    @Test fun anOlderCardThatDoesNotFitLeavesTheOpenOnes() {
        val hub = Hub(listOf(draft(1)) + day(9, textChars = 9_500) + days(10..20, textChars = 100))
        val store = store(hub, chars = 10_000)
        store.open()
        store.loadEarlierFeed("c", null)
        assertEquals(listOf("d1") + (10..20).map { "d$it" }, store.ids())
    }

    /** Drafts of 10 million characters on 20 pages: each page is weighed, and what does not fit let go of, before the next is asked for. */
    @Test fun openCardsAreWeighedPageByPage() {
        val drafts = (0 until 2_000).map { n -> largeDraft("w$n", now.minusSeconds(200_000L - n)) }
        val latest = days(19..20)
        val read = FeedPages(4_000_000, 10, OpenWork(true, emptySet(), emptySet(), emptySet()) { null })
        read.addTail(FeedResponse(latest), 1)
        for (page in drafts.chunked(100)) {
            read.addTail(FeedResponse(pendingItems = page), 1)
            assertTrue("${read.chars}", read.chars <= 4_000_000)
        }
        assertEquals(2_000, read.pending.size)

        // Made as they are asked for, and seen here only by weak references.
        val alive = ArrayList<WeakReference<FeedItem>>()
        var most = 0
        val hub = object : TasksApi by Hub(latest) {
            override fun feedPages(conversation: String) = object : FeedPageReader {
                override val owner = "assistant"
                override suspend fun read(since: String?, cursor: String?) = FeedResponse(latest, watermark = now.toString(), nextCursor = "")
                override suspend fun tail(cursor: String?): FeedTail {
                    val page = cursor?.toInt() ?: 0
                    if (page > 10) {
                        System.gc()
                        most = maxOf(most, alive.count { it.get() != null })
                    }
                    val open = drafts(page)
                    open.mapTo(alive) { WeakReference(it) }
                    return FeedTail(FeedResponse(if (page == 0) latest else emptyList(), watermark = now.toString(), pendingItems = open,
                        pendingCursor = if (page < 19) "${page + 1}" else ""), day(19).at)
                }

                private fun drafts(page: Int) = (0 until 100).map { n -> largeDraft("w${page * 100 + n}", now.minusSeconds(200_000L - page * 100 - n)) }
            }
        }
        val store = store(hub)
        store.open()
        val held = store.feeds.value.getValue("c")
        assertTrue("${held.sumOf(::feedTextChars)}", held.sumOf(::feedTextChars) in 3_900_000..4_000_000)
        assertEquals("w1999", held.last { it.kind == "message" }.id)
        // What fits, and no more than the pages just read beside it.
        assertTrue("$most drafts of 5,000 characters", most in 700..1_000)
    }

    /** A page the hub could not work the task cards out for says nothing of those on others. */
    @Test fun taskCardsOfAnyTailPageAreKept() {
        val hub = object : TasksApi by Hub(days(1..3)) {
            override fun feedPages(conversation: String) = object : FeedPageReader {
                override suspend fun read(since: String?, cursor: String?) = FeedResponse(nextCursor = "")
                override suspend fun tail(cursor: String?) = FeedTail(when (cursor) {
                    null -> FeedResponse(days(1..3), watermark = now.toString(), pendingCursor = "two")
                    "two" -> FeedResponse(pendingCursor = "three", taskCards = listOf(AssistantTaskCard("p2")))
                    else -> FeedResponse(pendingCursor = "")
                }, null)
            }
        }
        val store = store(hub)
        store.open()
        assertEquals(listOf("p2"), store.taskCards.value["c"]?.map { it.id })
    }

    /** What another manager had said of a conversation is not part of it any more, however old or open it is. */
    @Test fun aConversationThatMovedHoldsNothingOfTheManagerBefore() = runBlocking {
        for (tail in listOf(null, 3)) {
            val plan = day(9).copy(kind = "plan", ref = "p")
            val hub = Hub(listOf(plan, draft(10), day(11)), tail).apply { plans = mapOf("p" to TaskPlan("p", "c", state = "open")) }
            hub.tray = tray("before", 9)
            val store = store(hub)
            store.open()
            assertEquals(listOf("d9", "d10", "d11"), store.ids())
            hub.owner = "other"
            hub.cards = listOf(day(12))
            hub.plans = emptyMap()
            hub.tray = null
            // Until that one answers there is nothing else to show; a failed answer says nothing.
            hub.fail = true
            store.load("c")
            assertEquals(listOf("d9", "d10", "d11"), store.ids())
            hub.fail = false
            // An event of the new one tells, without anything else asking.
            hub.gate = CompletableDeferred()
            connection.events.emit(AssistantFeedEvent("c", day(12)))
            assertEquals(1, hub.waiting)
            connection.events.emit(AssistantFeedEvent("c", day(13)))
            hub.gate?.complete(Unit)
            assertEquals(listOf("d12", "d13"), store.ids())
            assertEquals(emptySet<String>(), store.plans.value.keys)
            assertEquals(null, store.trays.value["c"])
        }
    }

    /** The other manager may have the same cards, by the same ids: they are its own copies then. */
    @Test fun aConversationThatMovedWithItsCardsShowsTheNewManagersCopies() {
        val hub = Hub(listOf(draft(9), day(10)))
        val store = store(hub)
        store.open()
        hub.owner = "other"
        hub.cards = listOf(draft(9, "sent_at"), day(10))
        hub.plans = mapOf("p" to TaskPlan("p", "c", state = "open"))
        store.load("c")
        assertEquals(listOf("d9", "d10"), store.ids())
        assertFalse(store.feeds.value.getValue("c").first().canSend)
        assertEquals(setOf("p"), store.plans.value.keys)
    }

    /** Two conversations tell of one plan, and their answers overtake each other. */
    @Test fun anAnswerForOneConversationDoesNotOpenAPlanAnotherSaysIsSettled() {
        fun plan(state: String) = mapOf("p" to TaskPlan("p", "c", state = state))
        for (first in listOf("main", "c")) {
            val hubs = listOf("main", "c").associateWith { Hub(listOf(day(2).copy(kind = "plan", ref = "p")), tail = null) }
            val api = object : TasksApi by hubs.getValue("c") {
                override fun feedPages(conversation: String) = hubs.getValue(conversation).feedPages(conversation)
            }
            val store = store(api)
            val (early, late) = hubs.getValue(first) to hubs.getValue(if (first == "main") "c" else "main")
            early.plans = plan("open")
            early.gate = CompletableDeferred()
            store.load(first)
            assertEquals(1, early.waiting)
            late.plans = plan("dismissed")
            store.load(if (first == "main") "c" else "main")
            assertEquals("dismissed", store.plans.value["p"]?.state)
            early.gate?.complete(Unit)
            assertEquals("dismissed", store.plans.value["p"]?.state)
            // Asked for first and worked out last: a settled plan counts whenever it comes.
            val other = store(api)
            hubs.values.forEach { it.plans = plan("dismissed") }
            early.gate = CompletableDeferred()
            other.load(first)
            late.plans = plan("open")
            other.load(if (first == "main") "c" else "main")
            assertEquals("open", other.plans.value["p"]?.state)
            early.gate?.complete(Unit)
            assertEquals("dismissed", other.plans.value["p"]?.state)
        }
    }

    /** The main conversation names every open plan of its manager: none is something else than not saying. */
    @Test fun aPlanTheHubNoLongerNamesIsNotOpenAnyMore() {
        fun decode(raw: String) = JsonCodec.decodeFromString(FeedResponse.streamingSerializer(), raw)
        val tail = decode("""{"items":[],"pending_plan_ids":["p"],"plans":{"p":{"id":"p","conversation":"side","state":"open"}},"watermark":"2026-11-11T10:00:00Z"}""")
        val none = decode("""{"items":[],"plans":{},"pending_plan_ids":[]}""")
        val unsaid = decode("""{"items":[],"plans":{}}""")
        assertEquals(emptyList<String>(), none.pendingPlanIds)
        assertEquals(null, unsaid.pendingPlanIds)
        for ((range, expected) in listOf(none to emptySet(), unsaid to setOf("p"))) {
            var answer = unsaid
            var gate: CompletableDeferred<Unit>? = null
            val hub = object : TasksApi by Hub(emptyList()) {
                override fun feedPages(conversation: String) = object : FeedPageReader {
                    override val owner = if (conversation == "elsewhere") "other" else "assistant"
                    override suspend fun tail(cursor: String?) = FeedTail(if (conversation == "c") tail else unsaid.copy(watermark = tail.watermark), null)
                    override suspend fun read(since: String?, cursor: String?): FeedResponse {
                        if (conversation == "c") return answer
                        val state = tail.plans.getValue("p")
                        gate?.await()
                        return if (conversation == "side") tail else tail.copy(plans = mapOf("theirs" to state.copy(id = "theirs", conversation = "elsewhere")))
                    }
                }
            }
            // Within one read the range is the later answer.
            answer = range
            val fresh = store(hub)
            fresh.open()
            assertEquals(expected, fresh.plans.value.keys)
            // And in a later one. What another manager said is not this one's to take back.
            answer = unsaid
            val store = store(hub)
            store.load("elsewhere")
            store.open()
            assertEquals(setOf("theirs", "p"), store.plans.value.keys)
            gate = CompletableDeferred()
            store.load("side") // on its way with the plan still open
            answer = range
            store.load("c")
            assertEquals(expected + "theirs", store.plans.value.keys)
            gate.complete(Unit)
            assertEquals(expected + "theirs", store.plans.value.keys)
        }
    }

    /**
     * Main's `pending_plan_ids` excludes visibility-filtered spaces such as Health (`pending_plans.go`), so a same-manager
     * Main read must not prune Health's open plans or break its live pending signal (`activePendingSignals`).
     */
    @Test fun mainPendingPlanPruningPreservesHealthPlansAndPrunesCoveredOnes() = runBlocking {
        for (manager in listOf("assistant", null)) {
            val healthPlan = TaskPlan("hp", "health", state = "open")
            val mainPlan = TaskPlan("mp", "main", state = "open")
            val sidePlan = TaskPlan("sp", "side", state = "open")
            val healthWsPlan = TaskPlan("health-ws", "health", state = "open")
            val mainWsPlan = TaskPlan("main-ws", "main", state = "open")
            var mainPending = listOf("mp", "sp")
            var mainPlans: Map<String, TaskPlan> = mapOf("mp" to mainPlan, "sp" to sidePlan)
            var healthPlans: Map<String, TaskPlan> = mapOf("hp" to healthPlan)
            val hub = object : TasksApi by Hub(emptyList()) {
                override fun feedPages(conversation: String) = object : FeedPageReader {
                    override val owner = manager
                    override suspend fun tail(cursor: String?) = FeedTail(
                        when (conversation) {
                            "main" -> FeedResponse(plans = mainPlans, pendingPlanIds = mainPending, watermark = now.toString())
                            "health" -> FeedResponse(plans = healthPlans, watermark = now.toString())
                            else -> FeedResponse(watermark = now.toString())
                        },
                        oldest = null,
                    )
                    override suspend fun read(since: String?, cursor: String?) = when (conversation) {
                        "main" -> FeedResponse(plans = mainPlans, pendingPlanIds = mainPending, watermark = now.toString())
                        "health" -> FeedResponse(plans = healthPlans, watermark = now.toString())
                        else -> FeedResponse(watermark = now.toString())
                    }
                }
            }
            val store = store(hub)
            // 1. Health feed loads its still-open plan (no pending_plan_ids on non-Main feeds).
            store.load("health")
            assertEquals(setOf("hp"), store.plans.value.keys)
            assertEquals(setOf("hp"), activePendingSignals("health", emptyList(), store.plans.value).activePlanIds)
            // 2. Same-manager Main read excludes Health from pending_plan_ids: Health plan stays live.
            store.load("main")
            assertEquals(setOf("hp", "mp", "sp"), store.plans.value.keys)
            assertEquals(setOf("hp"), activePendingSignals("health", emptyList(), store.plans.value).activePlanIds)
            // 3. WS delivers a Health plan and a Main plan; a later Main read with empty pending_plan_ids prunes Main's
            //    own plans and previously Main-indexed plans, while preserving both Health plans.
            connection.events.emit(TaskPlanEvent(healthWsPlan))
            connection.events.emit(TaskPlanEvent(mainWsPlan))
            assertEquals(setOf("hp", "mp", "sp", "health-ws", "main-ws"), store.plans.value.keys)
            mainPending = emptyList()
            mainPlans = emptyMap()
            store.load("main")
            assertEquals(setOf("hp", "health-ws"), store.plans.value.keys)
            assertEquals(setOf("hp", "health-ws"), activePendingSignals("health", emptyList(), store.plans.value).activePlanIds)
            // 4. Health's own tail read settles Health plans once they are no longer open.
            healthPlans = emptyMap()
            store.load("health", whole = true)
            assertEquals(emptySet<String>(), store.plans.value.keys)
            assertEquals(emptySet<String>(), activePendingSignals("health", emptyList(), store.plans.value).activePlanIds)
        }
    }

    /**
     * A side conversation with an empty initial space can later be reclassified to Health (`conversation_spaces.go:38-42`).
     * Once reclassified, Main's `pending_plan_ids` drops its plan while Health keeps it open. Neither a stale Main index
     * entry nor a late Main refresh may prune the still-open Health plan — whether Health's own feed/plan update arrived
     * first or the space reclassification arrived via session updates before Health's feed was re-read.
     */
    @Test fun staleMainIndexDoesNotPrunePlanReclassifiedToHealth() = runBlocking {
        fun decode(raw: String) = JsonCodec.decodeFromString(FeedResponse.streamingSerializer(), raw)
        val initialMain = decode(
            """{"items":[],"pending_plan_ids":["sp","plain","domain"],"plans":{""" +
                """"sp":{"id":"sp","conversation":"side","state":"open"},""" +
                """"plain":{"id":"plain","conversation":"ordinary","state":"open"},""" +
                """"domain":{"id":"domain","conversation":"trip","state":"open","space":"travel"}},""" +
                """"watermark":"$now"}""",
        )
        val emptyMain = decode("""{"items":[],"plans":{},"pending_plan_ids":[],"watermark":"$now"}""")
        val reclassifiedSide = decode(
            """{"items":[],"plans":{"sp":{"id":"sp","conversation":"side","state":"open","space":"health"}},"watermark":"$now"}""",
        )
        val emptySide = decode("""{"items":[],"plans":{},"watermark":"$now"}""")
        val reclassifiedEvent = ServerEvent.decode(
            """{"type":"task_plan","plan":{"id":"sp","conversation":"side","state":"open","space":"health"}}""",
        ) as TaskPlanEvent
        val reclassifiedFeedEvent = ServerEvent.decode(
            """{"type":"assistant_feed","conversation":"side","item":{"id":"f-sp","conversation":"side",""" +
                """"at":"$now","kind":"plan","ref":"sp","body":{"plan":{"id":"sp","conversation":"side",""" +
                """"state":"open","space":"health"}}}}""",
        ) as AssistantFeedEvent
        val modes = listOf("health_feed", "plan_event", "feed_event", "session_row", "sessions_event", "sessions_flow")
        for (manager in listOf("assistant", null)) for (mode in modes) {
            var mainResponse = initialMain
            var sideResponse = reclassifiedSide
            var mainGate: CompletableDeferred<Unit>? = null
            val hub = object : TasksApi by Hub(emptyList()) {
                override fun feedPages(conversation: String) = object : FeedPageReader {
                    override val owner = manager
                    override suspend fun tail(cursor: String?) = FeedTail(
                        when (conversation) {
                            "main" -> {
                                mainGate?.await()
                                mainResponse
                            }
                            "side" -> sideResponse
                            else -> FeedResponse(watermark = now.toString())
                        },
                        oldest = null,
                    )
                    override suspend fun read(since: String?, cursor: String?) = when (conversation) {
                        "main" -> mainResponse
                        "side" -> sideResponse
                        else -> FeedResponse(watermark = now.toString())
                    }
                }
            }
            val liveSessions = MutableStateFlow<List<Session>>(emptyList())
            val store = TasksStore(
                hub,
                connection,
                CoroutineScope(Dispatchers.Unconfined),
                clock = Clock.fixed(now, ZoneOffset.UTC),
                sessions = if (mode == "sessions_flow") liveSessions else null,
            )
            // 1. Before reclassification, Main's pending_plan_ids indexes "sp", "plain", and domain-space "domain".
            store.load("main")
            assertEquals("$manager/$mode", setOf("sp", "plain", "domain"), store.plans.value.keys)
            // 2. "side" is reclassified to Health and observed through one of the six paths.
            when (mode) {
                "health_feed" -> store.load("side")
                "plan_event" -> connection.events.emit(reclassifiedEvent)
                "feed_event" -> connection.events.emit(reclassifiedFeedEvent)
                "session_row" -> connection.events.emit(SessionRowEvent(Session("m1", "side", space = "health")))
                "sessions_event" -> connection.events.emit(SessionsEvent("m1", listOf(Session("m1", "side", space = "health"))))
                "sessions_flow" -> liveSessions.value = listOf(Session("m1", "side", space = "health"))
            }
            // 2b. A late pre-reclassification Main response carrying "sp" must not re-poison Main's index.
            val gate = CompletableDeferred<Unit>()
            mainGate = gate
            store.load("main", whole = true)
            mainGate = null
            gate.complete(Unit)
            // 3. Main refreshes without "sp" (excluded as Health), "plain", or "domain": non-Health plans prune, "sp" survives.
            mainResponse = emptyMain
            store.load("main")
            assertEquals("$manager/$mode", setOf("sp"), store.plans.value.keys)
            assertEquals("$manager/$mode", setOf("sp"), activePendingSignals("side", emptyList(), store.plans.value).activePlanIds)
            // 4. Health's own tail read still settles "sp" once it is no longer open.
            sideResponse = emptySide
            store.load("side", whole = true)
            assertEquals("$manager/$mode", emptySet<String>(), store.plans.value.keys)
            assertEquals("$manager/$mode", emptySet<String>(), activePendingSignals("side", emptyList(), store.plans.value).activePlanIds)
        }
    }

    /** The to-dos were read once, and are asked for again as the feed is read: only that answer tells of the new task. */
    @Test fun aRunningTasksCardIsKeptThoughTheToDosReadBeforeDoNotHaveIt() {
        for (tail in listOf(null, 3)) for (kind in listOf("task", "start_remedy")) for (asked in listOf(true, false)) {
            val cards = listOf(task(1, "running").copy(kind = kind)) + days(2..20, textChars = 900)
            val hub = Hub(cards, tail, page = 7)
            val store = store(hub, chars = 10_000)
            store.reloadTodos()
            assertTrue(store.todosReady.value)
            hub.todos = listOf(Todo(id = "running", title = "t"))
            hub.todoGate = CompletableDeferred()
            if (asked) store.reloadTodos()
            store.open()
            hub.todoGate?.complete(Unit)
            val expected = listOf("d1", if (tail == null) "d11" else "d18")
            assertEquals(expected, store.ids().take(2))
            store.load("c")
            assertEquals(expected, store.ids().take(2))
        }
    }

    /** The newest card was large and is not any more: the older ones that did not fit do now. */
    @Test fun olderCardsComeOnceThereIsRoomForThem() = runBlocking {
        for (event in listOf(false, true)) {
            val before = (-186..20).map { day(it, textChars = if (it < -179) 900 else 19_900) }
            val hub = Hub(before, tail = 200)
            val store = store(hub)
            store.open()
            store.loadEarlierFeed("c", null)
            assertEquals(204, store.ids().size)
            val asked = hub.asked.size
            store.loadEarlierFeed("c", null)
            assertEquals(asked, hub.asked.size)
            val small = day(20, textChars = 100)
            hub.cards = before.dropLast(1) + small
            if (event) connection.events.emit(AssistantFeedEvent("c", small)) else store.load("c")
            assertEquals(hub.cards, store.feeds.value["c"])
            assertTrue(store.feeds.value.getValue("c").sumOf(::feedTextChars) <= 4_000_000)
        }
    }

    /** The time of a hub's answer counts over the connection it came by: another one may reach a hub that has other cards. */
    @Test fun aNewConnectionDoesNotGoOnFromTheTimeOfTheOneBefore() {
        val hub = Hub(days(1..10))
        val store = store(hub)
        connection.state.value = ConnectionState.Online
        store.open()
        store.loadEarlierFeed("c", null)
        connection.state.value = ConnectionState.WaitingForNetwork
        val other = Hub(days(1..10) + day(10).copy(id = "replacement"))
        hub.replacedBy = other
        connection.state.value = ConnectionState.Online
        assertEquals(listOf<String?>("tail", before(9)), other.asked)
        // What was held from before the new range goes on from it.
        assertEquals((1..10).map { "d$it" } + "replacement", store.ids())
        store.load("c")
        assertEquals(time(day(10)).plusSeconds(1).toString(), other.asked.last())
    }

    /** The page calls this on the thread it draws with, however many cards there are. */
    @Test fun askingForAReadLooksAtNoCards() {
        val hub = Hub((0 until 30_000).map { card("n$it", now.minusSeconds(40_000L - it)) } + draft(21), tail = null)
        val later = StandardTestDispatcher()
        val store = TasksStore(hub, connection, CoroutineScope(later), clock = Clock.fixed(now, ZoneOffset.UTC))
        store.open()
        later.scheduler.advanceUntilIdle()
        val asked = hub.asked.size
        val threads = ManagementFactory.getThreadMXBean() as com.sun.management.ThreadMXBean
        val id = Thread.currentThread().id
        repeat(50) { store.load("c"); later.scheduler.advanceUntilIdle() } // classes loaded
        val from = hub.asked.size
        val before = threads.getThreadAllocatedBytes(id)
        store.load("c")
        val allocated = threads.getThreadAllocatedBytes(id) - before
        assertEquals(from, hub.asked.size)
        assertTrue(asked > 0)
        // One pass over the cards before the draft copies them: 120,000 bytes.
        assertTrue("$allocated bytes", allocated < 20_000)
    }

    /** 58 pages of 500 cards, as one busy conversation had: the pages add up to far more than what is ever held. */
    @Test fun aFeedOfManyPagesIsNeverHeldWhole() {
        var kept = 0
        val read = FeedPages(maxChars = 1_000_000, maxPlans = 10, OpenWork(true, emptySet(), emptySet(), emptySet()) { null })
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

    /**
     * When a linked todo changes (e.g. edited to `audience=human` or `owner_requested` on another device),
     * `TodosEvent` must immediately fail-closed cached movable todo-dependent feed verdicts (`inbox_auto_forward` /
     * `settled_dispatch`), trigger a whole-feed reprojection for open conversations, keep unaffected `supervision`
     * verdicts intact, and prevent an in-flight pre-event read from re-poisoning the store with a stale movable verdict.
     */
    @Test fun todosEventInvalidatesStaleRoutedReceiptTimelineVerdictsAndReprojects() = runBlocking {
        val fwdItem = FeedItem(
            id = "r-fwd",
            conversation = "c",
            at = now.minusSeconds(30).toString(),
            kind = "routed",
            ref = "todo-1",
            body = buildJsonObject {
                put("from", "assistant")
                put("inbox_item", "inbox-1")
                put("todo_forward_status", "forwarded")
                put("text", "Inbox auto-forward (forwarded): owner follow-up")
            },
        )
        val supItem = FeedItem(
            id = "r-sup",
            conversation = "c",
            at = now.minusSeconds(20).toString(),
            kind = "routed",
            ref = "todo-1",
            body = buildJsonObject {
                put("from", "assistant")
                put("text", "PR event: CI passed")
            },
        )
        fun meta(
            id: String,
            classId: TimelineEntryClass,
            eligibility: TimelineEligibility = TimelineEligibility.Movable,
            lockReason: TimelineLockReason? = null,
        ) = TimelineEntryMeta(
            id = TimelineEntryID("feed:$id"),
            classId = classId,
            eligibility = eligibility,
            lockReason = lockReason,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Feed, itemId = TimelineItemID(id)),
        )

        val movableFwd = meta("r-fwd", TimelineEntryClass.InboxAutoForward)
        val lockedFwd = meta("r-fwd", TimelineEntryClass.InboxAutoForward, TimelineEligibility.LockedOutside, TimelineLockReason.OwnerContent)
        val movableSup = meta("r-sup", TimelineEntryClass.Supervision)

        var serverMeta = listOf(movableFwd, movableSup)
        var readGate: CompletableDeferred<Unit>? = null
        val askedSince = mutableListOf<String?>()
        val hub = object : TasksApi by Hub(emptyList()) {
            override fun feedPages(conversation: String) = object : FeedPageReader {
                override val owner = "assistant"
                override suspend fun tail(cursor: String?): FeedTail? = null
                override suspend fun read(since: String?, cursor: String?): FeedResponse {
                    askedSince += since
                    val snapshot = serverMeta
                    readGate?.await()
                    val items = if (since == null) listOf(fwdItem, supItem) else emptyList()
                    val entries = if (since == null) snapshot else emptyList()
                    return FeedResponse(items = items, timelineEntries = entries, watermark = now.toString())
                }
            }
        }
        val store = store(hub)
        store.open()
        assertEquals(listOf(movableFwd, movableSup), store.feedTimelineEntries.value["c"])
        assertEquals(listOf<String?>(null), askedSince)

        // Todo is edited on another device to audience=human / owner_requested; server now locks r-fwd outside.
        // Hold the reprojection read so we observe the immediate fail-closed state before the server answers.
        serverMeta = listOf(lockedFwd, movableSup)
        val reprojectGate = CompletableDeferred<Unit>()
        readGate = reprojectGate
        connection.events.emit(TodosEvent())

        val duringRefresh = store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }
        assertEquals(TimelineEligibility.LockedOutside, duringRefresh["r-fwd"]?.eligibility)
        assertEquals(TimelineLockReason.UnknownValue, duringRefresh["r-fwd"]?.lockReason)
        assertEquals(movableSup, duringRefresh["r-sup"])
        // Open conversation scheduled a whole-feed reread (since == null), not an empty incremental read.
        assertEquals(listOf<String?>(null, null), askedSince)

        // Completing the whole-feed reprojection installs the fresh authoritative owner_content lock.
        readGate = null
        reprojectGate.complete(Unit)
        assertEquals(listOf(lockedFwd, movableSup), store.feedTimelineEntries.value["c"])

        // A stale in-flight feed read that started before a TodosEvent must not overwrite the invalidated verdict
        // back to movable when its response arrives after the event.
        serverMeta = listOf(movableFwd, movableSup)
        store.load("c", whole = true)
        assertEquals(listOf(movableFwd, movableSup), store.feedTimelineEntries.value["c"])

        val staleGate = CompletableDeferred<Unit>()
        readGate = staleGate
        store.load("c", whole = true) // captured movableFwd before TodosEvent
        serverMeta = listOf(lockedFwd, movableSup)
        connection.events.emit(TodosEvent()) // invalidates immediately and queues a fresh whole read
        val afterEventBeforeStaleCompletes = store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }
        assertEquals(TimelineEligibility.LockedOutside, afterEventBeforeStaleCompletes["r-fwd"]?.eligibility)

        // Release the stale response; its movableFwd must be fenced out and the queued whole read brings lockedFwd.
        readGate = null
        staleGate.complete(Unit)
        assertEquals(listOf(lockedFwd, movableSup), store.feedTimelineEntries.value["c"])

        // 3. A cold initial feed read that was in flight before TodosEvent must also fail closed and re-read
        // when its pre-event movable verdict lands after the event (nothing was cached yet when TodosEvent fired).
        store.releaseConversation("c")
        val coldStore = store(hub)
        serverMeta = listOf(movableFwd, movableSup)
        val coldGate = CompletableDeferred<Unit>()
        readGate = coldGate
        val coldAskedBefore = askedSince.size
        coldStore.open() // starts initial read capturing movableFwd
        serverMeta = listOf(lockedFwd, movableSup)
        connection.events.emit(TodosEvent()) // arrives before coldStore has any cached timelineEntries
        readGate = null
        coldGate.complete(Unit) // pre-event read lands, gets fenced to locked_outside, and triggers fresh whole read
        assertEquals(listOf(lockedFwd, movableSup), coldStore.feedTimelineEntries.value["c"])
        assertEquals(listOf<String?>(null, null), askedSince.drop(coldAskedBefore))
    }

    @Test fun todosEventMarksClosedConversationForWholeFeedRereadOnReopen() = runBlocking {
        val fwdItem = FeedItem(
            id = "r-fwd-closed",
            conversation = "c",
            at = now.minusSeconds(30).toString(),
            kind = "routed",
            ref = "todo-2",
            body = buildJsonObject {
                put("from", "assistant")
                put("inbox_item", "inbox-2")
                put("todo_forward_status", "forwarded")
                put("text", "Inbox auto-forward (forwarded): closed chat")
            },
        )
        val movableFwd = TimelineEntryMeta(
            id = TimelineEntryID("feed:r-fwd-closed"),
            classId = TimelineEntryClass.InboxAutoForward,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Feed, itemId = TimelineItemID("r-fwd-closed")),
        )
        val lockedFwd = movableFwd.copy(
            eligibility = TimelineEligibility.LockedOutside,
            lockReason = TimelineLockReason.OwnerContent,
        )
        var serverMeta = listOf(movableFwd)
        val askedSince = mutableListOf<String?>()
        val hub = object : TasksApi by Hub(emptyList()) {
            override fun feedPages(conversation: String) = object : FeedPageReader {
                override val owner = "assistant"
                override suspend fun tail(cursor: String?): FeedTail? = null
                override suspend fun read(since: String?, cursor: String?): FeedResponse {
                    askedSince += since
                    return if (since == null) {
                        FeedResponse(items = listOf(fwdItem), timelineEntries = serverMeta, watermark = now.toString())
                    } else {
                        FeedResponse(watermark = now.toString())
                    }
                }
            }
        }
        val store = store(hub)
        store.retainConversation("c")
        store.load("c")
        store.releaseConversation("c")
        assertEquals(listOf(movableFwd), store.feedTimelineEntries.value["c"])

        // TodosEvent while conversation is closed fails closed immediately without triggering an eager background fetch.
        serverMeta = listOf(lockedFwd)
        connection.events.emit(TodosEvent())
        assertEquals(TimelineEligibility.LockedOutside, store.feedTimelineEntries.value["c"]?.single()?.eligibility)
        assertEquals(1, askedSince.size)

        // Reopening performs a full read (since == null) and reconciles to the authoritative server verdict.
        store.retainConversation("c")
        store.load("c")
        assertEquals(listOf<String?>(null, null), askedSince)
        assertEquals(listOf(lockedFwd), store.feedTimelineEntries.value["c"])
    }

    /**
     * Once a todo-dependent feed verdict is locked (`locked_outside`) or transitions to `active_task_card`,
     * a later `TodosEvent` (e.g. audience changed back to autonomous or task completed again) must still retrigger
     * a whole-feed reprojection, and a delayed live `AssistantFeedEvent` push carrying a pre-change `movable` verdict
     * after a `TodosEvent` must be fenced to `locked_outside` and trigger authoritative whole-feed reprojection.
     */
    @Test fun lockedAndActiveTaskCardVerdictsRetriggerReprojectionAndFenceLivePushes() = runBlocking {
        val fwdItem = FeedItem(
            id = "r-fwd-cycle",
            conversation = "c",
            at = now.minusSeconds(40).toString(),
            kind = "routed",
            ref = "todo-cycle",
            body = buildJsonObject {
                put("from", "assistant")
                put("inbox_item", "inbox-cycle")
                put("todo_forward_status", "forwarded")
                put("text", "Inbox auto-forward (forwarded): lifecycle")
            },
        )
        val dispatchItem = FeedItem(
            id = "r-dispatch-cycle",
            conversation = "c",
            at = now.minusSeconds(30).toString(),
            kind = "routed",
            ref = "todo-cycle",
            body = buildJsonObject {
                put("new_agent", "sess-2")
                put("new_agent_machine", "mac-1")
                put("text", "Dispatched successor run")
            },
        )
        fun meta(
            id: String,
            classId: TimelineEntryClass,
            eligibility: TimelineEligibility = TimelineEligibility.Movable,
            lockReason: TimelineLockReason? = null,
        ) = TimelineEntryMeta(
            id = TimelineEntryID("feed:$id"),
            classId = classId,
            eligibility = eligibility,
            lockReason = lockReason,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Feed, itemId = TimelineItemID(id)),
        )

        val lockedFwd = meta("r-fwd-cycle", TimelineEntryClass.InboxAutoForward, TimelineEligibility.LockedOutside, TimelineLockReason.OwnerContent)
        val movableFwd = meta("r-fwd-cycle", TimelineEntryClass.InboxAutoForward, TimelineEligibility.Movable)
        val activeDispatch = meta("r-dispatch-cycle", TimelineEntryClass.ActiveTaskCard, TimelineEligibility.LockedOutside, TimelineLockReason.Pending)
        val settledDispatch = meta("r-dispatch-cycle", TimelineEntryClass.SettledDispatch, TimelineEligibility.Movable)

        var serverMeta = listOf(lockedFwd, activeDispatch)
        var readGate: CompletableDeferred<Unit>? = null
        val askedSince = mutableListOf<String?>()
        val hub = object : TasksApi by Hub(emptyList()) {
            override fun feedPages(conversation: String) = object : FeedPageReader {
                override val owner = "assistant"
                override suspend fun tail(cursor: String?): FeedTail? = null
                override suspend fun read(since: String?, cursor: String?): FeedResponse {
                    askedSince += since
                    val snapshot = serverMeta
                    readGate?.await()
                    val items = if (since == null) listOf(fwdItem, dispatchItem) else emptyList()
                    val entries = if (since == null) snapshot else emptyList()
                    return FeedResponse(items = items, timelineEntries = entries, watermark = now.toString())
                }
            }
        }
        val store = store(hub)
        store.open()
        assertEquals(listOf(lockedFwd, activeDispatch), store.feedTimelineEntries.value["c"])
        assertEquals(listOf<String?>(null), askedSince)

        // 1. Task completes / audience switches back to autonomous: even though both cached entries are currently
        // locked_outside (one inbox_auto_forward, one active_task_card), TodosEvent must trigger a whole-feed reread.
        serverMeta = listOf(movableFwd, settledDispatch)
        connection.events.emit(TodosEvent())
        assertEquals(listOf<String?>(null, null), askedSince)
        assertEquals(listOf(movableFwd, settledDispatch), store.feedTimelineEntries.value["c"])

        // 2. Task is edited back to audience=human, emitting TodosEvent, and a delayed pre-change AssistantFeedEvent
        // live push arrives carrying movable settled_dispatch metadata while the reprojection is still in flight.
        serverMeta = listOf(lockedFwd, activeDispatch)
        val pushGate = CompletableDeferred<Unit>()
        readGate = pushGate
        connection.events.emit(TodosEvent())
        // Delayed live push with stale movable verdict arrives before the whole read completes.
        connection.events.emit(
            AssistantFeedEvent(
                conversation = "c",
                item = dispatchItem,
                manager = "assistant",
                timelineEntries = listOf(settledDispatch),
            ),
        )
        val duringPush = store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }
        assertEquals(TimelineEligibility.LockedOutside, duringPush["r-dispatch-cycle"]?.eligibility)
        assertEquals(TimelineLockReason.UnknownValue, duringPush["r-dispatch-cycle"]?.lockReason)

        // Completing the authoritative whole-feed read reconciles back to server locks.
        readGate = null
        pushGate.complete(Unit)
        assertEquals(listOf(lockedFwd, activeDispatch), store.feedTimelineEntries.value["c"])

        // 3. While a TodosEvent reprojection to movable is still in flight, a delayed pre-change live push
        // carrying a stale locked active_task_card verdict must ALSO trigger/preserve whole-feed reprojection
        // so the stale lock converges cleanly once the authoritative read lands.
        serverMeta = listOf(movableFwd, settledDispatch)
        val lockedPushGate = CompletableDeferred<Unit>()
        readGate = lockedPushGate
        connection.events.emit(TodosEvent())
        connection.events.emit(
            AssistantFeedEvent(
                conversation = "c",
                item = dispatchItem,
                manager = "assistant",
                timelineEntries = listOf(activeDispatch),
            ),
        )
        readGate = null
        lockedPushGate.complete(Unit)
        assertEquals(listOf(movableFwd, settledDispatch), store.feedTimelineEntries.value["c"])

        // 4. Once reprojection has cleanly settled, an ordinary fresh live push carrying a movable verdict
        // must NOT be misclassified as locked_outside or trigger a redundant whole-feed reread.
        val freshItem = FeedItem(
            id = "r-fresh-fwd",
            conversation = "c",
            at = now.minusSeconds(10).toString(),
            kind = "routed",
            ref = "todo-fresh",
            body = buildJsonObject {
                put("from", "assistant")
                put("inbox_item", "inbox-fresh")
                put("todo_forward_status", "forwarded")
                put("text", "Inbox auto-forward (forwarded): fresh post-reconcile")
            },
        )
        val freshMovable = meta("r-fresh-fwd", TimelineEntryClass.InboxAutoForward, TimelineEligibility.Movable)
        val askedBeforeFreshPush = askedSince.size
        connection.events.emit(
            AssistantFeedEvent(
                conversation = "c",
                item = freshItem,
                manager = "assistant",
                timelineEntries = listOf(freshMovable),
            ),
        )
        assertEquals(emptyList<String?>(), askedSince.drop(askedBeforeFreshPush))
        val afterFresh = store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }
        assertEquals(freshMovable, afterFresh["r-fresh-fwd"])
    }

    /**
     * On tail-supported managers, a whole feed read only fetches the tail and pending pages; any retained
     * todo-dependent timeline verdict from an older page not covered by that tail read must be evicted and its
     * earlier range re-read so older receipts also converge after a `TodosEvent`.
     */
    @Test fun tailWholeReprojectionEvictsAndReprojectsOlderRetainedTodoDependentVerdicts() = runBlocking {
        val oldItem = FeedItem(
            id = "r-old-fwd",
            conversation = "c",
            at = now.minusSeconds(3 * 86_400L).toString(),
            kind = "routed",
            ref = "todo-old",
            body = buildJsonObject {
                put("from", "assistant")
                put("inbox_item", "inbox-old")
                put("todo_forward_status", "forwarded")
                put("text", "Inbox auto-forward (forwarded): older history")
            },
        )
        val recentItem = FeedItem(
            id = "r-recent-sup",
            conversation = "c",
            at = now.minusSeconds(30).toString(),
            kind = "routed",
            ref = "todo-recent",
            body = buildJsonObject {
                put("from", "assistant")
                put("text", "Recent supervision update")
            },
        )
        val oldMovable = TimelineEntryMeta(
            id = TimelineEntryID("feed:r-old-fwd"),
            classId = TimelineEntryClass.InboxAutoForward,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Feed, itemId = TimelineItemID("r-old-fwd")),
        )
        val oldLocked = oldMovable.copy(
            eligibility = TimelineEligibility.LockedOutside,
            lockReason = TimelineLockReason.OwnerContent,
        )
        val recentSup = TimelineEntryMeta(
            id = TimelineEntryID("feed:r-recent-sup"),
            classId = TimelineEntryClass.Supervision,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Feed, itemId = TimelineItemID("r-recent-sup")),
        )

        var oldServerMeta = oldMovable
        var earlierGate: CompletableDeferred<Unit>? = null
        val tailCalls = mutableListOf<String?>()
        val rangeCalls = mutableListOf<String?>()
        val hub = object : TasksApi by Hub(emptyList()) {
            override fun feedPages(conversation: String) = object : FeedPageReader {
                override val owner = "assistant"
                override suspend fun tail(cursor: String?): FeedTail {
                    tailCalls += cursor
                    return FeedTail(
                        page = FeedResponse(
                            items = listOf(recentItem),
                            timelineEntries = listOf(recentSup),
                            watermark = now.toString(),
                        ),
                        oldest = recentItem.at,
                    )
                }
                override suspend fun read(since: String?, cursor: String?): FeedResponse {
                    rangeCalls += since
                    if (since == null) {
                        earlierGate?.await()
                        return FeedResponse(
                            items = listOf(oldItem, recentItem),
                            timelineEntries = listOf(oldServerMeta, recentSup),
                            watermark = now.toString(),
                        )
                    }
                    return FeedResponse(
                        items = listOf(recentItem),
                        timelineEntries = listOf(recentSup),
                        watermark = now.toString(),
                    )
                }
            }
        }
        val store = store(hub)
        store.open()
        store.loadEarlierFeed("c", null)
        assertEquals(
            setOf("r-old-fwd", "r-recent-sup"),
            store.feedTimelineEntries.value["c"].orEmpty().mapNotNull { it.anchor.itemId?.raw }.toSet(),
        )

        // Todo changes on another device: server now locks r-old-fwd outside.
        // Hold the earlier-range re-read so we verify the stale older verdict stays as a fail-closed
        // locked_outside/unknown tombstone (never deleted into missing metadata, which legacy timelinePolicy==null
        // mode would re-fold), keeps push fencing active during the gap, and then converges to oldLocked once the
        // earlier pass lands.
        oldServerMeta = oldLocked
        val gate = CompletableDeferred<Unit>()
        earlierGate = gate
        connection.events.emit(TodosEvent())

        val afterTailBeforeEarlier = store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }
        assertEquals(TimelineEligibility.LockedOutside, afterTailBeforeEarlier["r-old-fwd"]?.eligibility)
        assertEquals(TimelineLockReason.UnknownValue, afterTailBeforeEarlier["r-old-fwd"]?.lockReason)
        assertEquals(recentSup, afterTailBeforeEarlier["r-recent-sup"])

        // A delayed pre-change live push arriving in the gap between the tail read and readEarlier must still
        // be fenced to locked_outside/unknown rather than restoring movable metadata.
        connection.events.emit(
            AssistantFeedEvent(
                conversation = "c",
                item = oldItem,
                manager = "assistant",
                timelineEntries = listOf(oldMovable),
            ),
        )
        val afterGapPush = store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }
        assertEquals(TimelineEligibility.LockedOutside, afterGapPush["r-old-fwd"]?.eligibility)
        assertEquals(TimelineLockReason.UnknownValue, afterGapPush["r-old-fwd"]?.lockReason)

        earlierGate = null
        gate.complete(Unit)
        val afterEarlier = store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }
        assertEquals(oldLocked, afterEarlier["r-old-fwd"])
        assertEquals(recentSup, afterEarlier["r-recent-sup"])
    }

    /**
     * Bounded seeded FSM property test (`REVIEW.md` New-FSM anti-rot): explores randomized interleavings of
     * todo-audience/owner_requested edits (`TodosEvent`), delayed whole/tail/earlier HTTP responses, out-of-order
     * live `AssistantFeedEvent` pushes (both movable and locked/active_task_card), and close/reopen cycles across
     * 60 seeds (tail-supported and legacy non-tail managers).
     *
     * Invariants checked after every step and at quiescence:
     * 1. Fail-closed safety: whenever the authoritative hub verdict for a retained todo-dependent item is locked
     *    (`locked_outside`), the store never holds a stale `movable` verdict for it after the corresponding
     *    `TodosEvent` has been delivered (including in legacy `timelinePolicy == null` mode, where missing metadata
     *    would otherwise permit folding).
     * 2. Quiescent convergence: once all queued reads and delayed events drain, every retained feed item's cached
     *    `TimelineEntryMeta` equals the hub's authoritative verdict (both locked and unlocked/settled transitions).
     * 3. No permanent push fencing: after convergence, a fresh post-reconciliation `movable` push is accepted
     *    verbatim without triggering a redundant whole-feed reread.
     */
    @Test fun seededTodoTimelineReprojectionStateMachineMaintainsFailClosedSafetyAndConvergence() = runBlocking {
        for (tailMode in listOf(false, true)) {
            for (seed in 1..30) {
                val rng = kotlin.random.Random(seed * 997 + if (tailMode) 17 else 0)
                val oldItem = FeedItem(
                    id = "r-old",
                    conversation = "c",
                    at = now.minusSeconds(3 * 86_400L).toString(),
                    kind = "routed",
                    ref = "todo-old",
                    body = buildJsonObject {
                        put("from", "assistant")
                        put("inbox_item", "inbox-old")
                        put("todo_forward_status", "forwarded")
                        put("text", "Inbox auto-forward (forwarded): old")
                    },
                )
                val recentFwd = FeedItem(
                    id = "r-recent-fwd",
                    conversation = "c",
                    at = now.minusSeconds(30).toString(),
                    kind = "routed",
                    ref = "todo-recent",
                    body = buildJsonObject {
                        put("from", "assistant")
                        put("inbox_item", "inbox-recent")
                        put("todo_forward_status", "forwarded")
                        put("text", "Inbox auto-forward (forwarded): recent")
                    },
                )
                val recentDispatch = FeedItem(
                    id = "r-recent-disp",
                    conversation = "c",
                    at = now.minusSeconds(20).toString(),
                    kind = "routed",
                    ref = "todo-disp",
                    body = buildJsonObject {
                        put("new_agent", "sess-fsm")
                        put("new_agent_machine", "mac-1")
                        put("text", "Successor dispatch")
                    },
                )
                val recentSup = FeedItem(
                    id = "r-recent-sup",
                    conversation = "c",
                    at = now.minusSeconds(10).toString(),
                    kind = "routed",
                    ref = "todo-recent",
                    body = buildJsonObject {
                        put("from", "assistant")
                        put("text", "PR event: routine update")
                    },
                )
                fun entry(
                    id: String,
                    cls: TimelineEntryClass,
                    elig: TimelineEligibility,
                    reason: TimelineLockReason? = null,
                ) = TimelineEntryMeta(
                    id = TimelineEntryID("feed:$id"),
                    classId = cls,
                    eligibility = elig,
                    lockReason = reason,
                    anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Feed, itemId = TimelineItemID(id)),
                )

                var oldLocked = false
                var recentFwdLocked = false
                var dispatchActive = false
                fun authoritative(): Map<String, TimelineEntryMeta> = linkedMapOf(
                    "r-old" to if (oldLocked) entry("r-old", TimelineEntryClass.InboxAutoForward, TimelineEligibility.LockedOutside, TimelineLockReason.OwnerContent)
                    else entry("r-old", TimelineEntryClass.InboxAutoForward, TimelineEligibility.Movable),
                    "r-recent-fwd" to if (recentFwdLocked) entry("r-recent-fwd", TimelineEntryClass.InboxAutoForward, TimelineEligibility.LockedOutside, TimelineLockReason.OwnerContent)
                    else entry("r-recent-fwd", TimelineEntryClass.InboxAutoForward, TimelineEligibility.Movable),
                    "r-recent-disp" to if (dispatchActive) entry("r-recent-disp", TimelineEntryClass.ActiveTaskCard, TimelineEligibility.LockedOutside, TimelineLockReason.Pending)
                    else entry("r-recent-disp", TimelineEntryClass.SettledDispatch, TimelineEligibility.Movable),
                    "r-recent-sup" to entry("r-recent-sup", TimelineEntryClass.Supervision, TimelineEligibility.Movable),
                )

                val inFlight = ArrayDeque<CompletableDeferred<Unit>>()
                val delayedPushes = ArrayDeque<AssistantFeedEvent>()
                var readCount = 0
                val hub = object : TasksApi by Hub(emptyList()) {
                    override fun feedPages(conversation: String) = object : FeedPageReader {
                        override val owner = "assistant"
                        override suspend fun tail(cursor: String?): FeedTail? {
                            if (!tailMode) return null
                            readCount++
                            val snap = authoritative()
                            val gate = CompletableDeferred<Unit>()
                            inFlight.addLast(gate)
                            gate.await()
                            return FeedTail(
                                page = FeedResponse(
                                    items = listOf(recentFwd, recentDispatch, recentSup),
                                    timelineEntries = listOf(snap.getValue("r-recent-fwd"), snap.getValue("r-recent-disp"), snap.getValue("r-recent-sup")),
                                    watermark = now.toString(),
                                ),
                                oldest = recentFwd.at,
                            )
                        }

                        override suspend fun read(since: String?, cursor: String?): FeedResponse {
                            readCount++
                            val snap = authoritative()
                            val gate = CompletableDeferred<Unit>()
                            inFlight.addLast(gate)
                            gate.await()
                            val allItems = listOf(oldItem, recentFwd, recentDispatch, recentSup)
                            val sinceInstant = since?.let(Instant::parse)
                            val matched = allItems.filter { sinceInstant == null || Instant.parse(it.at).isAfter(sinceInstant) }
                            return FeedResponse(
                                items = matched,
                                timelineEntries = matched.map { snap.getValue(it.id) },
                                watermark = now.toString(),
                            )
                        }
                    }
                }
                val conn = Connection()
                val store = TasksStore(hub, conn, CoroutineScope(Dispatchers.Unconfined), clock = Clock.fixed(now, ZoneOffset.UTC))
                store.retainConversation("c")
                store.load("c")
                while (inFlight.isNotEmpty()) inFlight.removeFirst().complete(Unit)
                if (tailMode) {
                    store.loadEarlierFeed("c", null)
                    while (inFlight.isNotEmpty()) inFlight.removeFirst().complete(Unit)
                }

                var chatOpen = true
                var todosPendingSinceChange = false
                fun assertSafety(step: Int) {
                    val auth = authoritative()
                    val heldItems = store.feeds.value["c"].orEmpty().mapTo(HashSet()) { it.id }
                    val cached = store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }
                    if (!todosPendingSinceChange) {
                        for ((id, want) in auth) {
                            if (id !in heldItems) continue
                            if (want.eligibility == TimelineEligibility.LockedOutside) {
                                val got = cached[id]
                                assertTrue(
                                    "seed=$seed tail=$tailMode step=$step: item $id must fail closed (locked tombstone, not movable or missing) but was $got",
                                    got != null && got.eligibility == TimelineEligibility.LockedOutside,
                                )
                            }
                        }
                    }
                }

                repeat(24) { step ->
                    when (rng.nextInt(6)) {
                        0 -> { // Flip a todo-dependent authoritative state and emit TodosEvent (sometimes delayed)
                            when (rng.nextInt(3)) {
                                0 -> oldLocked = !oldLocked
                                1 -> recentFwdLocked = !recentFwdLocked
                                else -> dispatchActive = !dispatchActive
                            }
                            if (rng.nextBoolean()) {
                                conn.events.emit(TodosEvent())
                                todosPendingSinceChange = false
                            } else {
                                todosPendingSinceChange = true
                            }
                        }
                        1 -> { // Capture a live push with current authoritative metadata (to deliver later out-of-order)
                            val snap = authoritative()
                            val pick = listOf(oldItem, recentFwd, recentDispatch)[rng.nextInt(3)]
                            delayedPushes.addLast(
                                AssistantFeedEvent("c", pick, "assistant", listOf(snap.getValue(pick.id))),
                            )
                        }
                        2 -> { // Deliver a delayed push (only valid after TodosEvent has caught up or while pending)
                            if (delayedPushes.isNotEmpty()) {
                                val ev = delayedPushes.removeFirst()
                                conn.events.emit(ev)
                            }
                        }
                        3 -> { // Release one in-flight HTTP response
                            if (inFlight.isNotEmpty()) inFlight.removeFirst().complete(Unit)
                        }
                        4 -> { // Flush any deferred TodosEvent
                            if (todosPendingSinceChange) {
                                conn.events.emit(TodosEvent())
                                todosPendingSinceChange = false
                            }
                        }
                        else -> { // Toggle chat open/closed
                            if (chatOpen) {
                                store.releaseConversation("c")
                                chatOpen = false
                            } else {
                                store.retainConversation("c")
                                store.load("c")
                                chatOpen = true
                            }
                        }
                    }
                    assertSafety(step)
                }

                // Quiescence: ensure chat is open, deliver any pending TodosEvent, drain all in-flight reads.
                if (!chatOpen) {
                    store.retainConversation("c")
                    store.load("c")
                }
                if (todosPendingSinceChange) {
                    conn.events.emit(TodosEvent())
                    todosPendingSinceChange = false
                }
                var drainGuard = 0
                while (inFlight.isNotEmpty()) {
                    check(drainGuard++ < 64) { "seed=$seed tail=$tailMode: reprojection did not terminate" }
                    inFlight.removeFirst().complete(Unit)
                }
                // After quiescence, every retained item matches the hub's authoritative verdict.
                val finalAuth = authoritative()
                val finalHeld = store.feeds.value["c"].orEmpty().mapTo(HashSet()) { it.id }
                val finalCached = store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }
                for ((id, want) in finalAuth) {
                    if (id !in finalHeld) continue
                    assertEquals("seed=$seed tail=$tailMode: quiescent mismatch for $id", want, finalCached[id])
                }
                // No permanent push fencing: a fresh movable push after quiescence is accepted without redundant reread.
                val fresh = FeedItem(
                    id = "r-fresh-$seed",
                    conversation = "c",
                    at = now.minusSeconds(5).toString(),
                    kind = "routed",
                    ref = "todo-fresh-$seed",
                    body = buildJsonObject {
                        put("from", "assistant")
                        put("inbox_item", "inbox-fresh-$seed")
                        put("todo_forward_status", "forwarded")
                        put("text", "Inbox auto-forward (forwarded): fresh")
                    },
                )
                val freshMeta = entry(fresh.id, TimelineEntryClass.InboxAutoForward, TimelineEligibility.Movable)
                val readsBefore = readCount
                conn.events.emit(AssistantFeedEvent("c", fresh, "assistant", listOf(freshMeta)))
                assertEquals("seed=$seed tail=$tailMode: fresh post-quiescence push must not trigger reread", readsBefore, readCount)
                assertEquals(
                    freshMeta,
                    store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }[fresh.id],
                )
            }
        }
    }

    @Test fun livePushBodyUpdateWithoutVerdictInvalidatesCachedBriefingAndNoticeVerdicts() = runBlocking {
        val cleanToday = FeedItem(
            id = "today-1",
            conversation = "c",
            at = now.minusSeconds(20).toString(),
            kind = "today",
            ref = "2026-11-20",
            body = buildJsonObject { put("date", "2026-11-20") },
        )
        val cleanNotice = FeedItem(
            id = "notice-1",
            conversation = "c",
            at = now.minusSeconds(10).toString(),
            kind = "notice",
            body = buildJsonObject { put("text", "Build verified"); put("state", "done") },
        )
        val todayMeta = TimelineEntryMeta(
            id = TimelineEntryID("feed:today-1"),
            classId = TimelineEntryClass.TodayBriefing,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Feed, itemId = TimelineItemID("today-1")),
        )
        val noticeMeta = TimelineEntryMeta(
            id = TimelineEntryID("feed:notice-1"),
            classId = TimelineEntryClass.TaskDoneNotice,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Feed, itemId = TimelineItemID("notice-1")),
        )
        val hub = object : TasksApi by Hub(emptyList()) {
            override fun feedPages(conversation: String) = object : FeedPageReader {
                override val owner = "assistant"
                override suspend fun tail(cursor: String?): FeedTail? = null
                override suspend fun read(since: String?, cursor: String?) = FeedResponse(
                    items = listOf(cleanToday, cleanNotice),
                    timelineEntries = listOf(todayMeta, noticeMeta),
                    watermark = now.toString(),
                )
            }
        }
        val store = store(hub)
        store.open()

        val initialById = store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }
        assertEquals(todayMeta, initialById["today-1"])
        assertEquals(noticeMeta, initialById["notice-1"])

        // Idempotent replay with identical body preserves cached verdict.
        connection.events.emit(AssistantFeedEvent("c", cleanNotice, "assistant", emptyList()))
        assertEquals(
            noticeMeta,
            store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }["notice-1"],
        )

        // Live body update without timeline_entries clears the stale movable verdict immediately (fail-closed).
        val failedNotice = cleanNotice.copy(body = buildJsonObject { put("text", "Build corrupt"); put("state", "failed") })
        connection.events.emit(AssistantFeedEvent("c", failedNotice, "assistant", emptyList()))
        val afterNoticeFail = store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }
        assertNull(afterNoticeFail["notice-1"])
        assertEquals(todayMeta, afterNoticeFail["today-1"])

        // Same for Today briefing when a failure is pushed live without timeline_entries.
        val failedToday = cleanToday.copy(body = buildJsonObject { put("date", "2026-11-20"); put("failed_total", 1) })
        connection.events.emit(AssistantFeedEvent("c", failedToday, "assistant", emptyList()))
        assertTrue(store.feedTimelineEntries.value["c"].isNullOrEmpty())

        // Pushing a fresh locked verdict alongside the update stores the authoritative locked entry.
        val lockedNoticeMeta = noticeMeta.copy(
            eligibility = TimelineEligibility.LockedOutside,
            lockReason = TimelineLockReason.FailureOrAlert,
        )
        connection.events.emit(AssistantFeedEvent("c", failedNotice, "assistant", listOf(lockedNoticeMeta)))
        assertEquals(
            lockedNoticeMeta,
            store.feedTimelineEntries.value["c"].orEmpty().associateBy { it.anchor.itemId?.raw }["notice-1"],
        )
    }

    private companion object {
        val now: Instant = Instant.parse("2026-11-20T12:00:00Z")
        fun after(cards: List<FeedItem>): Instant = (cards.maxOfOrNull(::time) ?: now).plusSeconds(1)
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
        fun tray(epoch: String, rev: Int) = ConversationTray(epoch = ConversationTrayEpoch(epoch), rev = rev)
        fun largeDraft(id: String, at: Instant) = FeedItem(id, "c", at.toString(), "message", "example:$id",
            body = buildJsonObject { put("draft", "x".repeat(5_000)) })
        fun task(n: Int, id: String) = day(n).copy(kind = "task", ref = id)
    }
}
