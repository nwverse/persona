package persona.core.data

import java.io.IOException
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
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.Hello
import persona.core.contracts.ServerEvent
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionsListEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.HubPreferenceSet
import persona.core.contracts.api.HubPreferencesTransport
import persona.core.contracts.api.SocketHello

/**
 * When the mutes are the hub's word of this run, and how often it is asked for them until they are (#52029): connections that come, go and
 * are replaced, hints, reads that fail or take their time, a mute set on another device, and the user's own. Seeded sequences drive the
 * real repository. Checked after every step: nothing the hub has not said counts as said, no reason to ask is lost, however it falls
 * together with a read that is under way, and no read is made without one.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class HubMutesReadinessModelTest {
    private enum class Op { Connect, Drop, Replace, Hint, Elsewhere, Answer, Fail, Own, Pins }

    private class Read(val mutes: HubPreferenceSet) { val answer = CompletableDeferred<HubPreferenceSet>() }

    private class Phone(private val test: TestScope, private val seen: MutableMap<String, Int>) {
        private val scope = CoroutineScope(test.backgroundScope.coroutineContext + Job())
        private var hub = mutes(0)
        private var changes = 0
        private val reads = ArrayList<Read>()
        private var asked = 0
        private val state = MutableStateFlow(ConnectionState.Connecting)
        private val hello = MutableStateFlow<SocketHello?>(null)
        private val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 16)
        private var generation = 0L
        private val transport = object : HubPreferencesTransport {
            override suspend fun pins() = HubPreferenceSet()
            override suspend fun mutes(): HubPreferenceSet {
                asked++; askedAt = step
                val read = Read(hub)
                reads += read
                try { return read.answer.await() } finally { reads -= read }
            }
            override suspend fun putPins(value: HubPreferenceSet) = error("must not write")
            override suspend fun putMutes(value: HubPreferenceSet) = error("must not write")
            override suspend fun seen(session: SessionKey) = error("must not write")
        }
        private val repository = HubPreferencesRepository(transport, scope)
        private val given = ArrayList<HubPreferenceSet?>()

        // What the phone was told, and why it had to ask, by the steps.
        private var step = 0
        private var askedAt = 0
        private var reasonAt = 0
        /** The repository reads once by itself as it begins. */
        private var reasons = 1
        private var hints = 0
        private val said = ArrayList<HubPreferenceSet>()

        init {
            val _ = scope.launch { repository.mutesGiven.collect(given::add) }
            val _ = scope.launch {
                repository.askUntilAnswered(object : HubConnection {
                    override val state = this@Phone.state
                    override val currentHello = hello
                    override val events = this@Phone.events
                    override fun reconnect() = Unit
                    override fun send(message: JsonObject) = error("must not send")
                })
            }
            test.runCurrent()
        }
        fun end() { scope.cancel(); test.runCurrent() }

        private fun mutes(number: Int) = HubPreferenceSet(sessions = listOf("box/$number"))
        private fun note(what: String) { seen.merge(what, 1, Int::plus) }
        private fun reason(reads: Int = 1) { if (said.isEmpty()) { reasons += reads; reasonAt = step; if (this.reads.isNotEmpty()) note("a reason during a read") } }

        fun play(op: Op) {
            step++
            val online = state.value == ConnectionState.Online
            when (op) {
                // The state and the hello are two words, which may be heard one after the other.
                Op.Connect -> if (!online) { hello.value = SocketHello(++generation, Hello()); state.value = ConnectionState.Online; hints = 0; reason(reads = 2) }
                Op.Drop -> { state.value = ConnectionState.Connecting; hello.value = null }
                // It is back at once: online all the while, and only the hello is another one.
                Op.Replace -> if (online) { hello.value = SocketHello(++generation, Hello()); hints = 0; note("replaced"); reason() }
                Op.Hint -> if (online) { check(events.tryEmit(SessionsListEvent("r"))); if (++hints in POWERS) reason() }
                Op.Elsewhere -> hub = mutes(++changes)
                Op.Answer -> for (read in reads.take(1)) { if (read.mutes != hub) note("an answer that is out of date"); said += read.mutes; val _ = read.answer.complete(read.mutes) }
                Op.Fail -> for (read in reads.take(1)) { note("a failed read"); val _ = read.answer.completeExceptionally(IOException("502")) }
                // The user's own change, once the hub has taken it. With a read under way it waits for that one, so it is left out here.
                Op.Own -> if (reads.isEmpty()) { hub = mutes(++changes); said += hub; val own = hub; val _ = scope.launch { repository.acceptAgentPreferences(mutes = own) }; note("the user's own") }
                Op.Pins -> if (reads.isEmpty()) { val _ = scope.launch { repository.acceptAgentPreferences(pins = mutes(++changes)) } }
            }
            test.runCurrent()
        }

        fun wrong(): String? {
            // A pin that is written passes the same mutes on again.
            val words = given.filterNotNull().fold(emptyList<HubPreferenceSet>()) { list, next -> if (list.lastOrNull() == next) list else list + next }
            return when {
                given.firstOrNull() != null || given.drop(1).any { it == null } -> "it begins with a word or takes one back: $given"
                words != said.toList() -> "taken for the hub's word: $words, said: $said"
                asked > reasons -> "asked $asked times for $reasons reasons"
                said.isEmpty() && reads.isEmpty() && askedAt < reasonAt -> "it has a reason to ask since step $reasonAt, and asked last at $askedAt"
                reads.size > 1 -> "${reads.size} reads at once"
                else -> null
            }
        }
        /** Whatever went before: one connection over which the hub answers is enough. */
        fun catchUp(): String? {
            play(Op.Drop); play(Op.Connect)
            while (reads.isNotEmpty()) play(Op.Answer)
            val before = asked
            play(Op.Drop); play(Op.Connect); repeat(8) { play(Op.Hint) }
            return wrong() ?: "no word in the end".takeIf { said.isEmpty() } ?: "it still asks".takeIf { asked != before }
        }
    }

    private fun TestScope.play(steps: List<Op>, seen: MutableMap<String, Int> = HashMap()): String? {
        val phone = Phone(this, seen)
        try {
            phone.wrong()?.let { return "at the start: $it" }
            steps.forEachIndexed { index, op -> phone.play(op); phone.wrong()?.let { return "after ${index + 1}, $op: $it" } }
            return phone.catchUp()?.let { "in the end: $it" }
        } finally { phone.end() }
    }

    @Test fun onlyWhatTheHubSaysCountsAndNoReasonToAskIsLost() = runTest(timeout = 5.minutes) {
        val seen = HashMap<String, Int>()
        val others = Op.entries.filter { it != Op.Answer && it != Op.Own }
        for (seed in 1..1_000) {
            val random = Random(seed)
            // What ends it is rare: an answer, and the user's own change.
            val steps = List(40) { when (random.nextInt(24)) { 0, 1 -> Op.Answer; 2 -> Op.Own; else -> others.random(random) } }
            val wrong = play(steps, seen) ?: continue
            var short = steps
            var at = 0
            while (at < short.size) { val without = short.filterIndexed { index, _ -> index != at }; if (play(without) != null) short = without else at++ }
            fail("seed $seed, $wrong\n$short: ${play(short)}")
        }
        for (what in listOf("a reason during a read", "replaced", "an answer that is out of date", "a failed read", "the user's own"))
            assertTrue("hardly ever: $what, of $seen", (seen[what] ?: 0) >= 20)
    }

    private companion object { val POWERS = setOf(1, 2, 4, 8, 16, 32) }
}
