package persona.core.domain.tasks

import java.io.IOException
import java.time.Instant
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Delegate
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.SessionsListEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.HubPreferenceSet
import persona.core.contracts.api.SessionChanges
import persona.core.contracts.api.SessionListExpired
import persona.core.contracts.api.TasksApi
import persona.core.contracts.inOrcaOnly
import persona.core.domain.sort.AgentPreferences

/**
 * A card that was passed up to the owner, and the row of the session that asked it (#51926): only that row says whether the
 * session is hidden, and the hub can answer an exact read without one while the session is still there.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class AskerWithoutRowTest {
    private val at = "2026-11-10T08:00:00Z"
    private val now = Instant.parse("2026-11-10T09:30:00Z").toEpochMilli()
    private val h = SessionKey("box", "h")
    private val hidden = Session("box", "h", title = "SECRET", hiddenByDirectory = true)
    private val muted = AgentPreferences(spaces = listOf("box/yard"))

    /** As the hub answers: its list first, then the session's manager, and an empty 200 when that one is away. */
    private class SimHub : TasksApi {
        val listed = LinkedHashMap<SessionKey, Session>()
        val manager = LinkedHashMap<SessionKey, Session>()
        var managerUp = true
        var fails = false
        var gate: CompletableDeferred<Unit>? = null
        private var epoch = 1
        private var revision = 0
        private val log = mutableListOf<Pair<Int, SessionKey>>()
        val exact = mutableListOf<SessionKey>()
        fun put(row: Session) { listed[row.key] = row; manager[row.key] = row; log += ++revision to row.key }
        fun drop(key: SessionKey) { listed.remove(key); log += ++revision to key }
        fun other() { log += ++revision to SessionKey("box", "busy") }
        fun restart() { epoch++; revision = 0; log.clear(); listed.clear() }
        override suspend fun taskAgent(key: SessionKey): Session? {
            exact += key
            if (fails) throw IOException("502")
            val row = listed[key] ?: if (managerUp) manager[key] else null
            gate?.await()
            return row
        }
        override suspend fun sessionChanges(since: String?): SessionChanges? {
            if (since == null) return SessionChanges("$epoch.$revision", emptySet())
            val (e, r) = since.split('.').map(String::toInt)
            if (e != epoch) throw SessionListExpired()
            return SessionChanges("$epoch.$revision", log.filter { it.first > r }.mapTo(HashSet()) { it.second })
        }
        override suspend fun todos() = emptyList<Todo>()
        override suspend fun feed(conversation: String, since: String?) = FeedResponse(emptyList())
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("must not start")
        override suspend fun dismissPlan(id: String): TaskPlan = error("must not act")
        override suspend fun retryTask(todoId: String): Todo = error("must not start")
        override suspend fun removeTask(todoId: String) = error("must not act")
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("must not send")
        override suspend fun today(conversation: String): FeedItem = error("must not send")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = error("must not send")
    }

    private class Disk : AskerCache {
        var kept: List<KeptAsker>? = null
        var gate: CompletableDeferred<Unit>? = null
        override suspend fun read(): List<KeptAsker>? { gate?.await(); return kept }
        override suspend fun write(askers: List<KeptAsker>) { kept = askers }
    }

    /** The main chat of one pairing, as its page and its widget ask what to show. */
    private inner class Phone(val test: TestScope, val hub: SimHub = SimHub(), disk: Disk? = null, val group: String = "",
        listed: Flow<List<Session>>? = null, given: Flow<HubPreferenceSet?>? = null) {
        val main = SessionKey(if (group.isEmpty()) "hub" else "hub~$group", "main")
        val state = MutableStateFlow(ConnectionState.Online)
        val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 16)
        private val scope = CoroutineScope(test.backgroundScope.coroutineContext + Job())
        val store = TasksStore(hub, object : HubConnection {
            override val state = this@Phone.state
            override val events = this@Phone.events
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = error("must not send")
        }, scope, askerCache = disk, listed = listed, mutes = given)
        var mutes = AgentPreferences()
        var window = listOf<Session>()
        private var following: Job? = null
        val cards = mutableListOf<Interaction>()

        fun card(session: String, machine: String = "box") = Interaction("$machine-$session", if (group.isEmpty()) machine else "$machine~$group", session,
            sessionTitle = "SECRET title", taskTitle = "SECRET task", cwd = "/SECRET", kind = "question", summary = "SECRET summary", foldedUnder = "trip",
            delegate = Delegate(reason = "SECRET reason"), createdAt = at).also { cards += it }

        fun open() {
            following?.cancel()
            following = scope.launch(UnconfinedTestDispatcher(test.testScheduler)) { store.follow(passedUpAskers(cards, main, setOf("trip"))).collect { } }
            test.runCurrent()
        }
        fun close() { scope.coroutineContext[Job]!!.cancel(); test.runCurrent() }
        fun hint() { events.tryEmit(SessionsListEvent("r")); test.runCurrent() }
        fun reconnects() { state.value = ConnectionState.Connecting; test.runCurrent(); state.value = ConnectionState.Online; test.runCurrent() }
        fun from(opened: Set<String> = emptySet()) =
            passedUpFrom(setOf("trip"), window, main, mutes, store.askers.value, passedUpAskers(cards, main, setOf("trip")), opened,
                rowsDecide = !store.hearsList)
        fun tray(opened: Set<String> = emptySet()): TrayNeedsYou {
            val from = from(opened)
            val requests = trayRequests(main, cards, window, emptySet(), "assistant", "assistant", includeSessionlessOwnerCards = true, passedUpFrom = from)
            return trayNeedsYou("main", assistantEntries("main", "main", emptyList(), window, requests, emptyList(), emptyList(), now), requests,
                emptyList(), groupByOrigin = true, includeSessionlessOwnerCards = true, passedUpFrom = from)
        }
        /** Each card the tray lists; in brackets one without its words. They are all counted. */
        val shown: List<String> get() = tray().let { tray ->
            assertEquals(tray.own.size + tray.asking.size, tray.count)
            (tray.own + tray.asking.flatMap { (it as NeedsYouEntry.Agent).asks }).map { if (it.toString().contains("SECRET")) it.id else "(${it.id})" }
        }
    }

    /** [row] was read; then it leaves the hub's list while its manager is away. */
    private fun TestScope.lost(row: Session, mutes: AgentPreferences = AgentPreferences(), disk: Disk? = null) = Phone(this, disk = disk).apply {
        hub.put(row); this.mutes = mutes; card(row.sessionId); open()
        hub.managerUp = false; hub.drop(row.key); hint()
    }

    @Test fun whatKeepsACardOutOutlastsAnAnswerWithoutARow() = runTest {
        assertEquals("by its folder", emptyList<String>(), lost(hidden).shown)
        assertEquals("by hand", emptyList<String>(), lost(Session("box", "h", sessionHidden = true)).shown)
        assertEquals("by its space", emptyList<String>(), lost(Session("box", "h", spaceName = "yard"), muted).shown)
        assertEquals("by itself, as before", emptyList<String>(), lost(Session("box", "h"), AgentPreferences(sessions = listOf("box/h"))).shown)
        assertEquals("an ordinary one is still the ordinary card", listOf("box-h"), lost(Session("box", "h")).shown)
    }

    @Test fun andAFailedReadAReconnectAndAHubThatStartsAgain() = runTest {
        val phone = Phone(this).apply { hub.put(hidden); card("h"); open() }
        phone.hub.fails = true; phone.hub.put(hidden); phone.hint()
        assertEquals("502", emptyList<String>(), phone.shown)
        phone.reconnects()
        assertEquals(emptyList<String>(), phone.shown)
        phone.hub.fails = false; phone.hub.managerUp = false; phone.hub.restart(); phone.reconnects()
        assertEquals("the hub has no list yet", emptyList<String>(), phone.shown)
    }

    @Test fun beforeTheFirstAnswerItSaysOnlyThatSomethingWaits() = runTest {
        val phone = Phone(this).apply { hub.put(hidden); hub.gate = CompletableDeferred(); card("h"); open() }
        assertEquals(listOf("(box-h)"), phone.shown)
        val row = phone.tray().own.single()
        assertEquals(listOf("box-h", "box", "h", "question", at), listOf(row.id, row.machineId, row.sessionId, row.kind, row.createdAt))
        assertFalse(JsonCodec.encodeToString(Interaction.serializer(), row), JsonCodec.encodeToString(Interaction.serializer(), row).contains("SECRET"))
        phone.hub.gate!!.complete(Unit); runCurrent()
        assertEquals(emptyList<String>(), phone.shown)
    }

    @Test fun anOrdinaryOneIsTheOrdinaryCardAsSoonAsItsRowSaysSo() = runTest {
        val phone = Phone(this).apply { hub.put(Session("box", "h")); hub.gate = CompletableDeferred(); card("h"); open() }
        assertEquals(listOf("(box-h)"), phone.shown)
        phone.hub.gate!!.complete(Unit); runCurrent()
        assertEquals(listOf("box-h"), phone.shown)
        assertEquals("nothing is withheld of one the user opened", listOf("box-h"), Phone(this).run { card("h"); tray(opened = setOf("box-h")).own.map { it.id } })
    }

    /** No row ever: a hub without exact reads, or one that never finds it. It stays counted and can be opened; time proves nothing. */
    @Test fun oneThatIsNeverFoundStaysCountedAndClosed() = runTest {
        val phone = Phone(this).apply { hub.managerUp = false; card("h"); open() }
        repeat(100) { phone.hub.other(); phone.hint() }
        assertEquals(listOf("(box-h)"), phone.shown)
        assertTrue(phone.tray(opened = setOf("box-h")).own.single().toString().contains("SECRET summary"))
    }

    /** 1, 2, 4, ... hints apart: a session that is gone for good costs a handful of reads. */
    @Test fun aLostRowIsReadAgainEverMoreRarelyAndAtOnceWhereThereIsNews() = runTest {
        val phone = lost(hidden)
        val before = phone.hub.exact.size
        repeat(100) { phone.hub.other(); phone.hint() }
        assertEquals("after 1, 3, 7, 15, 31 and 63 of 100 hints", 6, phone.hub.exact.size - before)
        phone.hub.managerUp = true
        phone.reconnects()
        assertEquals("a new connection", 7, phone.hub.exact.size - before)
        repeat(50) { phone.hub.other(); phone.hint() }
        assertEquals("found: it is followed like the others again", 7, phone.hub.exact.size - before)
        phone.hub.put(Session("box", "h")); phone.hint()
        assertEquals("shown again for real", listOf("box-h"), phone.shown)
        assertEquals(8, phone.hub.exact.size - before)
    }

    @Test fun aReturnThatTheListDoesNotNameIsNoticed() = runTest {
        val phone = lost(Session("box", "h")).apply { hub.manager[h] = hidden; hub.managerUp = true }
        phone.hub.other(); phone.hint()
        assertEquals(emptyList<String>(), phone.shown)
    }

    /** The answer that was asked for first arrives last. */
    @Test fun anOlderVisibleRowThatArrivesLateChangesNothing() = runTest {
        val phone = Phone(this).apply { hub.put(Session("box", "h")); hub.gate = CompletableDeferred(); card("h"); open() }
        val late = phone.hub.gate!!
        phone.hub.gate = null
        phone.hub.put(hidden)
        backgroundScope.launch { phone.store.follow(setOf(h)).collect { } }; runCurrent()
        assertEquals(emptyList<String>(), phone.shown)
        late.complete(Unit); runCurrent()
        assertEquals(emptyList<String>(), phone.shown)
        phone.window = listOf(Session("box", "h"))
        assertEquals("nor does one in the list", emptyList<String>(), phone.shown)
    }

    @Test fun aRestartKeepsWhatKeepsACardOutAndAsksAnewWhatLetsOneIn() = runTest {
        for ((row, mutes) in listOf(hidden to AgentPreferences(), Session("box", "h", sessionHidden = true) to AgentPreferences(), Session("box", "h", spaceName = "yard") to muted)) {
            val disk = Disk()
            lost(row, mutes, disk).close()
            assertFalse("no words on the disk", disk.kept.toString().contains("SECRET") || disk.kept.toString().contains("yard"))
            val next = Phone(this, SimHub().apply { managerUp = false }, disk).apply { this.mutes = mutes; card("h") }
            runCurrent()
            assertEquals("before anything is read", emptyList<String>(), next.shown)
            next.window = listOf(Session("box", "h"))
            next.open()
            assertEquals("an empty answer, and an older row in the kept list", emptyList<String>(), next.shown)
            next.hub.managerUp = true; next.hub.put(Session("box", "h")); next.hint()
            assertEquals(listOf("box-h"), next.shown)
        }
        for ((space, kept) in listOf(null to null, "yard" to 1)) {
            val disk = Disk()
            lost(Session("box", "h", spaceName = space), disk = disk).close()
            assertEquals("only what could keep one out", kept, disk.kept?.size)
            val next = Phone(this, SimHub().apply { managerUp = false }, disk).apply { card("h"); open() }
            assertEquals("it was shown before; whether it still may be is asked", listOf("(box-h)"), next.shown)
        }
    }

    /** For the moment it takes to read the disk nothing is listed: one of them may be known to be hidden. */
    @Test fun nothingIsListedBeforeWhatWasKeptIsRead() = runTest {
        val disk = Disk().apply { kept = listOf(KeptAsker("box", "h", hidden = true)); gate = CompletableDeferred() }
        val phone = Phone(this, SimHub().apply { managerUp = false }, disk).apply { card("h"); card("plain"); window = listOf(Session("box", "h")); open() }
        assertEquals(emptyList<String>(), phone.shown)
        disk.gate!!.complete(Unit); runCurrent()
        assertEquals(listOf("(box-plain)"), phone.shown)
    }

    @Test fun aMuteOfItsSpaceGoesByTheMutesAsTheyAreNow() = runTest {
        val phone = lost(Session("box", "h", spaceName = "yard"))
        assertEquals(listOf("box-h"), phone.shown)
        phone.mutes = muted
        assertEquals("muted while its row cannot be read", emptyList<String>(), phone.shown)
        phone.mutes = muted.copy(allowed = setOf("box/h"))
        assertEquals("but for this one", listOf("box-h"), phone.shown)
        phone.mutes = AgentPreferences(spaces = listOf("laptop/yard", "box/orchard"))
        assertEquals("other spaces", listOf("box-h"), phone.shown)
    }

    @Test fun theSameIdElsewhereIsAnotherSession() = runTest {
        val phone = Phone(this).apply { hub.put(Session("box", "same", hiddenByDirectory = true)); hub.put(Session("laptop", "same")); card("same"); card("same", "laptop"); open() }
        assertEquals(listOf("laptop-same"), phone.shown)
        phone.hub.managerUp = false; phone.hub.drop(SessionKey("laptop", "same")); phone.hub.drop(SessionKey("box", "same")); phone.hint()
        assertEquals(listOf("laptop-same"), phone.shown)
        // another account's hub with the same ids: its own store, its own reads, its own disk
        val other = Phone(this, group = "g0123abcd").apply { hub.put(Session("box", "same")); card("same"); mutes = AgentPreferences(spaces = listOf("box~g0123abcd/yard")); open() }
        assertEquals(listOf("box-same") to listOf("laptop-same"), other.shown to phone.shown)
        assertEquals(1, other.hub.exact.size)
        other.hub.put(Session("box", "same", spaceName = "yard")); other.hint()
        assertEquals("by that account's mutes", emptyList<String>(), other.shown)
    }

    /** Put away is a row, not the lack of one: it says whether it is hidden. */
    @Test fun anArchivedAskersRowCounts() = runTest {
        assertEquals(emptyList<String>(), Phone(this).apply { hub.put(hidden.copy(archived = true)); card("h"); open() }.shown)
        assertEquals(listOf("box-h"), Phone(this).apply { hub.put(Session("box", "h", archived = true)); card("h"); open() }.shown)
    }

    /** The page has the rows the phone kept until the hub gives its list: nothing in them says what was hidden or muted since. */
    @Test fun aKeptVisibleRowLetsNothingInUntilTheHubGivesItsList() = runTest {
        val solo = Session("box", "solo", title = "SECRET", state = "needs_you", status = "blocked", spaceName = "yard")
        val helper = Session("box", "h", title = "SECRET", spaceName = "yard")
        fun phone(list: Flow<List<Session>>, given: Flow<HubPreferenceSet?>) = Phone(this, SimHub().apply { managerUp = false }, listed = list, given = given).apply {
            card("h"); cards += card("solo").also { cards.removeLast() }.copy(foldedUnder = null, delegate = null)
            window = listOf(Session("hub", "trip", assistant = true), helper, solo)
            open()
        }
        val none = HubPreferenceSet()
        for ((hides, after) in listOf(emptyList<Session>() to listOf("(box-h)"), listOf(helper, solo) to listOf("box-h", "box-solo"))) {
            val list = MutableSharedFlow<List<Session>>(replay = 1); val mutes = MutableStateFlow<HubPreferenceSet?>(null)
            val phone = phone(list, mutes)
            assertEquals("listed and counted, without a word", listOf("(box-h)", "(box-solo)"), phone.shown.sorted())
            assertTrue("the user opens one", phone.tray(opened = setOf("box-solo")).asking.toString().contains("SECRET summary"))
            mutes.value = none; runCurrent()
            assertEquals("the mutes alone say nothing of being hidden", listOf("(box-h)", "(box-solo)"), phone.shown.sorted())
            list.emit(hides); runCurrent()
            if (hides.isEmpty()) phone.window = phone.window.take(1) // the page's list follows
            assertEquals(after, phone.shown.sorted())
        }
        // a direction that passed up a card of its own, whose row is kept as well
        val list = MutableSharedFlow<List<Session>>(replay = 1)
        val direction = phone(list, flowOf(none)).apply { cards.clear(); cards += card("trip", "hub").also { cards.clear() }.copy(foldedUnder = null) }
        assertEquals(listOf("(hub-trip)"), direction.shown)
        list.emit(direction.window); runCurrent()
        assertEquals(listOf("hub-trip"), direction.shown)
        // the list is there and the mutes are not: an Agent's own card goes by its being hidden alone, as before
        val mutes = MutableStateFlow<HubPreferenceSet?>(null)
        val phone = phone(flowOf(listOf(helper, solo)), mutes)
        assertEquals(listOf("(box-h)", "box-solo"), phone.shown.sorted())
        mutes.value = HubPreferenceSet(spaces = listOf("box/yard")); runCurrent()
        assertEquals("muted elsewhere, which the kept mutes of the page do not know", listOf("box-solo"), phone.shown)
        mutes.value = none; runCurrent()
        assertEquals(listOf("box-h", "box-solo"), phone.shown.sorted())
    }

    /** What an earlier run knew to be hidden gives way to the hub's list of this one, not to a kept row. */
    @Test fun aKnownHiddenOneStaysOutUntilTheHubsListHasItAgain() = runTest {
        val solo = Session("box", "h", title = "SECRET", state = "needs_you", status = "blocked")
        val disk = Disk().apply { kept = listOf(KeptAsker("box", "h", hidden = true)) }
        val list = MutableSharedFlow<List<Session>>(replay = 1)
        val phone = Phone(this, SimHub().apply { managerUp = false }, disk, listed = list, given = flowOf(HubPreferenceSet())).apply { window = listOf(solo) }
        phone.card("h"); phone.open()
        assertEquals("passed up", emptyList<String>(), phone.shown)
        phone.cards[0] = phone.cards[0].copy(foldedUnder = null, delegate = null)
        assertEquals("its own", emptyList<String>(), phone.shown)
        list.emit(listOf(solo)); runCurrent()
        assertEquals(listOf("box-h"), phone.shown)
        list.emit(listOf(solo.copy(sessionHidden = true))); runCurrent()
        assertEquals("the page's list is a moment behind", emptyList<String>(), phone.shown)
    }

    @Test fun aSessionThatIsDeletedForGoodIsForgotten() = runTest {
        val disk = Disk()
        val phone = lost(hidden, disk = disk)
        assertEquals(1, disk.kept?.size)
        phone.events.tryEmit(SessionRowEvent(hidden.copy(deleted = true))); runCurrent()
        assertEquals(emptyList<KeptAsker>(), disk.kept)
        assertEquals(emptyMap<SessionKey, Asker>(), phone.store.askers.value)
    }

    @Test fun aBlockedBotsCardNeedsNoRow() = runTest {
        val phone = Phone(this).apply { hub.managerUp = false }
        phone.cards += phone.card("bot").also { phone.cards.clear() }.copy(bot = SessionBot(id = "b1", name = "Helper")).inOrcaOnly()
        phone.open()
        assertEquals(emptyList<String>(), phone.shown)
        assertEquals("nothing to ask for either", emptyList<SessionKey>(), phone.hub.exact)
    }
}
