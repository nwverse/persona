package persona.core.domain.tasks

import java.io.IOException
import java.time.Instant
import kotlin.random.Random
import kotlin.time.Duration.Companion.minutes
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.Job
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.Delegate
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionsListEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.HubPreferenceSet
import persona.core.contracts.api.SessionChanges
import persona.core.contracts.api.SessionListExpired
import persona.core.contracts.api.TasksApi
import persona.core.domain.sort.AgentPreferences

/**
 * Which cards the main chat shows, and which of them one tap may approve, over a cold start (#51926, #52029): what the phone kept, the
 * list and the mutes the hub gives in this run, rows that are read one by one, and the user's own hand. Seeded sequences drive the real
 * store, lookups, book and tray of two hubs whose sessions have the very same ids. What is expected is worked out from what was said to
 * the phone, and from nothing the code under test keeps. A failure prints its seed and a sequence cut down to the steps that matter.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class AskerReadinessModelTest {
    private val at = "2026-11-10T08:00:00Z"
    private val now = Instant.parse("2026-11-10T09:30:00Z").toEpochMilli()

    private enum class Op {
        /** On the hub: a session is hidden or shown again, or muted or not, by another device. */
        Hide, Mute,
        /** The hub's words arrive: its list, that list on the page (a moment later), its mutes. */
        List, Page, Mutes,
        /** One of the reads under way is answered, in any order: with the row as it was when it was asked for, without one, or not at all. */
        Row, Empty, Fail,
        /** The hub says that its list changed; it or its answers go away; it starts again; the connection is another one. */
        Hint, Away, Anew, Reconnect,
        /** The user opens a card; leaves the page and comes back; the app starts again. */
        Open, Enter, Restart,
    }
    private data class Step(val op: Op, val pick: Int) { override fun toString() = "$op($pick)" }

    /** One rule of the code under test turned off, to see that the sequences notice. */
    private enum class Tamper { RowsDecide, KeptRowsAreTheList, KeptMutesAreTheHubs }

    private enum class Shown { Out, Wordless, Words }

    /** A read that is under way: [row] is the hub's as it was asked. */
    private class Call(val number: Int, val row: Session) { val answer = CompletableDeferred<Session?>() }

    /** The main chat over one hub: "h" passed a card up, "s" is an Agent that asks by itself, twice, "w" one that works for a task. */
    private inner class Phone(private val test: TestScope, private val group: String?, private val tamper: Tamper?, private val seen: MutableMap<String, Int>) {
        // What is true on the hub.
        private val hidden = HashSet<String>()
        private var muted = HubPreferenceSet()
        private var away = false
        private var epoch = 1
        private var revision = 0
        private val log = ArrayList<Pair<Int, SessionKey>>()
        private val calls = ArrayList<Call>()
        private var asked = 0

        // What was said to the phone in this run, and what it has from the runs before.
        private val words = HashMap<String, Pair<Int, Boolean>>()
        private var listed: Set<String>? = null
        private var given = false
        private val kept = HashMap<String, Boolean>()
        private var window: Set<String> = setOf("h", "s", "w")
        private var mutes = HubPreferenceSet()
        private val opened = HashSet<String>()

        private fun row(session: String) = Session("box", session, title = "SECRET", spaceName = "yard", hiddenByDirectory = session in hidden,
            state = if (session == "h") "idle" else "needs_you", status = if (session == "h") "idle" else "blocked")
        private fun card(session: String, later: Int = 0) = Interaction("$session$later${group.orEmpty()}", GroupKeys.machine("box", group), session, sessionTitle = "SECRET",
            kind = "permission", toolName = "Bash", summary = "SECRET", createdAt = Instant.parse(at).plusSeconds(later * 60L).toString())
        /** Those the user may open come first. */
        val cards = listOf(card("h").copy(foldedUnder = "trip", delegate = Delegate(reason = "SECRET")), card("s"), card("s", later = 1), card("w"))
        private val main = SessionKey(GroupKeys.machine("hub", group), "main")
        private val todo = Todo("t", "Plant the beds", origin = "main", agents = listOf(TodoAgent("box", "w")), createdAt = at, updatedAt = at)

        private val api = object : TasksApi {
            override suspend fun taskAgent(key: SessionKey): Session? {
                val call = Call(++asked, row(key.sessionId))
                calls += call
                try { return call.answer.await() } finally { calls -= call }
            }
            override suspend fun sessionChanges(since: String?): SessionChanges? {
                if (away) throw IOException("502")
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
        private val disk = object : AskerCache {
            private var stored: List<KeptAsker>? = null
            override suspend fun read() = stored
            override suspend fun write(askers: List<KeptAsker>) { stored = askers }
        }

        private lateinit var scope: CoroutineScope
        private lateinit var state: MutableStateFlow<ConnectionState>
        private lateinit var events: MutableSharedFlow<ServerEvent>
        private lateinit var list: MutableSharedFlow<List<Session>>
        private lateinit var preferences: MutableStateFlow<HubPreferenceSet?>
        private lateinit var store: TasksStore
        private var page: Job? = null

        /** A run of the app begins, with nothing of this one said yet. */
        fun begin() {
            scope = CoroutineScope(test.backgroundScope.coroutineContext + Job())
            state = MutableStateFlow(ConnectionState.Online)
            events = MutableSharedFlow(extraBufferCapacity = 16)
            list = MutableSharedFlow(replay = 1)
            preferences = MutableStateFlow(mutes.takeIf { tamper == Tamper.KeptMutesAreTheHubs })
            if (tamper == Tamper.KeptRowsAreTheList) check(list.tryEmit(window.map(::keptRow)))
            store = TasksStore(api, object : HubConnection {
                override val state = this@Phone.state
                override val events = this@Phone.events
                override fun reconnect() = Unit
                override fun send(message: JsonObject) = error("must not send")
            }, scope, askerCache = disk, listed = list, mutes = preferences)
            store.watchAgents(setOf(SessionKey("box", "w")))
            enter()
            // The widget has its own reads, so that two answers about one session can overtake each other.
            val _ = scope.launch(UnconfinedTestDispatcher(test.testScheduler)) { store.follow(setOf(SessionKey("box", "h"), SessionKey("box", "s"))).collect { } }
            test.runCurrent()
        }
        fun end() { scope.cancel(); test.runCurrent() }
        private fun enter() {
            page?.cancel()
            opened.clear()
            page = scope.launch(UnconfinedTestDispatcher(test.testScheduler)) { store.follow(passedUpAskers(cards, main, setOf("trip"))).collect { } }
        }

        fun play(op: Op, pick: Int) {
            when (op) {
                Op.Hide -> listOf("h", "s")[pick % 2].let { if (!hidden.add(it)) hidden -= it; log += ++revision to SessionKey("box", it) }
                Op.Mute -> muted = if (pick % 2 == 0) muted.copy(spaces = listOf("box/yard") - muted.spaces.toSet()) else muted.copy(sessions = listOf("box/h") - muted.sessions.toSet())
                Op.List -> listed = (setOf("h", "s", "w") - hidden).also { shown -> check(list.tryEmit(shown.map(::row))) }
                Op.Page -> window = listed ?: window
                Op.Mutes -> { mutes = muted; given = true; preferences.value = muted }
                Op.Row, Op.Empty, Op.Fail -> if (calls.isNotEmpty()) answer(calls[pick % calls.size], op)
                Op.Hint -> check(events.tryEmit(SessionsListEvent("r")))
                Op.Away -> away = !away
                Op.Anew -> { epoch++; revision = 0; log.clear() }
                Op.Reconnect -> { state.value = ConnectionState.Connecting; test.runCurrent(); state.value = ConnectionState.Online }
                Op.Open -> opened += cards[pick % 3].id
                Op.Enter -> enter()
                Op.Restart -> {
                    end()
                    window = listed ?: window
                    listed = null; given = false; words.clear()
                    if (kept["h"] == true) note("a start that knows it was hidden")
                    begin()
                }
            }
            test.runCurrent()
        }
        private fun answer(call: Call, op: Op) {
            val session = call.row.sessionId
            when (op) {
                Op.Row -> {
                    // The last word on a session is the one that was asked for last, whenever it arrives.
                    if (call.number > (words[session]?.first ?: 0)) {
                        words[session] = call.number to call.row.hiddenByDirectory
                        kept[session] = call.row.hiddenByDirectory
                    } else note("an older answer after a newer one")
                    val _ = call.answer.complete(call.row)
                }
                Op.Empty -> { note("an answer without a row"); val _ = call.answer.complete(null) }
                else -> { note("a failed read"); val _ = call.answer.completeExceptionally(IOException("502")) }
            }
        }
        private fun note(what: String) { seen.merge(what, 1, Int::plus) }

        /** Whether the hub's row of [session] in this run says it is hidden: by a read of its own, else by the list. Null: no word yet. */
        private fun word(session: String): Boolean? = words[session]?.second ?: if (session in listed.orEmpty()) false else null
        private fun expected(session: String): Shown {
            val hides = word(session)
            // For the time it takes the page to follow the list, that one is what it draws an Agent's own row from.
            if (session == "s" && session !in window) return Shown.Out
            if (hides ?: (kept[session] == true)) return Shown.Out
            if (session == "h") {
                val space = word("h") != null || "h" in window || "h" in kept
                if ("box/h" in mutes.sessions || space && "box/yard" in mutes.spaces) return Shown.Out
                if (!given) return Shown.Wordless
            }
            return if (hides == null) Shown.Wordless else Shown.Words
        }

        private fun keptRow(session: String) = row(session).copy(hiddenByDirectory = false)
        /** What it adds to the lists the page has of all hubs, under the ids those use. */
        private val pageRows get() = window.map { keptRow(it).copy(machineId = GroupKeys.machine("box", group)) }
        private val pageSpaces get() = mutes.spaces.map { GroupKeys.path(it, group) }
        private val pageSessions get() = mutes.sessions.map { GroupKeys.path(it, group) }

        /** What is wrong with what the main chat shows now; null when nothing is. */
        fun wrong(all: List<Phone>): String? {
            val pending = all.flatMap { it.cards }
            val from = passedUpFrom(setOf("trip"), all.flatMap { it.pageRows }, main, AgentPreferences(all.flatMap { it.pageSpaces }, all.flatMap { it.pageSessions }),
                store.askers.value, passedUpAskers(pending, main, setOf("trip")), opened, rowsDecide = tamper == Tamper.RowsDecide || !store.hearsList)
            val rows = window.map(::keptRow)
            val requests = trayRequests(main, pending, rows, conversationTaskKeys(listOf(todo), main), "assistant", "assistant", includeSessionlessOwnerCards = true, passedUpFrom = from)
            val tray = trayNeedsYou("main", assistantEntries("main", "main", listOf(todo), rows, requests, emptyList(), emptyList(), now), requests,
                emptyList(), groupByOrigin = true, includeSessionlessOwnerCards = true, passedUpFrom = from)
            val there = (tray.own + tray.asking.flatMap { (it as? NeedsYouEntry.Task)?.asks ?: (it as NeedsYouEntry.Agent).asks }).associateBy { it.id }
            val rowsThere = there.values.distinctBy { it.sessionId }.size
            if (tray.count != rowsThere) return "$rowsThere rows are listed and ${tray.count} counted"
            if (!cards.map { it.id }.containsAll(there.keys)) return "it lists ${there.keys}, which are not all of this hub"
            if (expected("s") == Shown.Wordless && cards.count { it.sessionId == "s" && it.id in opened } == 1) note("one of two cards opened")
            for (card in cards) {
                val session = card.sessionId
                val task = session == "w"
                val settled = if (task) Shown.Words else expected(session)
                val wants = if (settled == Shown.Wordless && card.id in opened) Shown.Words else settled
                val shows = there[card.id].let { if (it == null) Shown.Out else if ("SECRET" in it.toString()) Shown.Words else Shown.Wordless }
                if (!task) note("$session ${if (wants == settled) "$wants" else "opened by hand"}")
                if (shows != wants) return "$session is $shows and should be $wants"
                // One tap approves by the hub's word of this run alone: neither a kept row, nor a task, nor having opened the card is one.
                val may = from.vouchesFor(card, task)
                val should = if (task) word(session) != null else settled == Shown.Words
                if (shows != Shown.Out && may != should) return "one tap ${if (may) "approves" else "does not approve"} $session, which is $shows"
                if (task) note(if (may) "a task's card one tap approves" else "a task's card to be opened first")
            }
            return null
        }

        /** The hub is there again, answers everything and has the last word. */
        fun catchUp() {
            away = false
            play(Op.Reconnect, 0)
            repeat(3) {
                play(Op.Hint, 0)
                while (calls.isNotEmpty()) play(Op.Row, 0)
            }
            for (op in listOf(Op.Mutes, Op.List, Op.Page)) play(op, 0)
        }
        /** In the end the phone and its hub agree, whatever went before. */
        fun unlikeItsHub(): String? {
            val h = if ("h" in hidden || muted.sessions.isNotEmpty() || muted.spaces.isNotEmpty()) Shown.Out else Shown.Words
            val s = if ("s" in hidden) Shown.Out else Shown.Words
            return "h is ${expected("h")} and on the hub $h, s is ${expected("s")} and on the hub $s".takeIf { expected("h") != h || expected("s") != s }
        }
    }

    /** Answers a little more often than the rest, or most reads would never see one. */
    private val ops = Op.entries + listOf(Op.Row, Op.Row, Op.Hint)
    private fun Random.steps() = List(40) { Step(ops.random(this), nextInt(1_000)) }

    /** What goes wrong when [steps] are played, or null. */
    private fun TestScope.play(steps: List<Step>, tamper: Tamper? = null, seen: MutableMap<String, Int> = HashMap()): String? {
        val phones = listOf(null, "g0123abcd").map { Phone(this, it, tamper, seen) }
        fun wrong(moment: String) = phones.firstNotNullOfOrNull { it.wrong(phones) }?.let { "$moment: $it" }
        phones.forEach(Phone::begin)
        try {
            wrong("at the start")?.let { return it }
            for ((index, step) in steps.withIndex()) {
                phones[step.pick % 2].play(step.op, step.pick / 2)
                wrong("after ${index + 1}, $step")?.let { return it }
            }
            phones.forEach(Phone::catchUp)
            return wrong("in the end") ?: phones.firstNotNullOfOrNull(Phone::unlikeItsHub)
        } finally { phones.forEach(Phone::end) }
    }

    /** [steps] without those it fails without as well. */
    private fun TestScope.cutDown(steps: List<Step>, tamper: Tamper? = null): List<Step> {
        var left = steps
        var at = 0
        while (at < left.size) {
            val without = left.filterIndexed { index, _ -> index != at }
            if (play(without, tamper) != null) left = without else at++
        }
        return left
    }

    @Test fun whateverIsSaidInWhateverOrderOnlyWhatMayBeShownIsShown() = runTest(timeout = 5.minutes) {
        val seen = HashMap<String, Int>()
        for (seed in 1..SEEDS) {
            val steps = Random(seed).steps()
            val wrong = play(steps, seen = seen) ?: continue
            val short = cutDown(steps)
            fail("seed $seed, $wrong\n$short: ${play(short)}")
        }
        for (what in listOf("h Out", "h Wordless", "h Words", "h opened by hand", "s Out", "s Wordless", "s Words", "s opened by hand", "an older answer after a newer one",
            "an answer without a row", "a failed read", "a start that knows it was hidden", "one of two cards opened", "a task's card one tap approves", "a task's card to be opened first"))
            assertTrue("hardly ever: $what, of $seen", (seen[what] ?: 0) >= 10)
    }

    /** With a rule turned off there is a sequence that fails: the kept rows or the kept mutes would let a card in. */
    @Test fun aRuleThatIsTurnedOffIsNoticed() = runTest(timeout = 5.minutes) {
        for (tamper in Tamper.entries) {
            val steps = (1..SEEDS).asSequence().map { Random(it).steps() }.firstOrNull { play(it, tamper) != null }
            assertTrue("$tamper goes unnoticed", steps != null)
            // The kept rows alone let one in at the start; with the mutes it takes a word on the session too, of the list or of its own row.
            val short = cutDown(steps!!, tamper)
            assertEquals("$tamper: $short", tamper == Tamper.KeptMutesAreTheHubs, short.isNotEmpty())
            assertTrue("$tamper: $short", short.size <= 3)
        }
    }

    private companion object { const val SEEDS = 600 }
}
