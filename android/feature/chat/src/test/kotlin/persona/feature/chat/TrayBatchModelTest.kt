package persona.feature.chat

import androidx.compose.runtime.mutableStateOf
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Instant
import kotlin.random.Random
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Delegate
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.tasks.Asker
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.conversationTaskKeys
import persona.core.domain.tasks.passedUpAskers
import persona.core.domain.tasks.passedUpFrom
import persona.core.domain.tasks.trayRequests

/**
 * Approve all over a list that changes while it goes (#52029). Seeded steps put cards in and take them away, change them, hide who asks
 * and give the hub's word on it, before the tap and between one card and the next, on two hubs whose machines, sessions and cards have the
 * very same ids. What may go is worked out from the cards alone. A failure prints its seed and the steps that matter.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class TrayBatchModelTest {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
    @After fun stop() = scope.cancel()

    private enum class Op { Permission, Question, Held, Changed, Answered, Hidden, Heard }
    /** [before]: the card of the batch it comes before; 0: it is there before the tap. */
    private data class Step(val op: Op, val pick: Int, val before: Int) { override fun toString() = "$op($pick)@$before" }

    /** What is asked before each card. The rule, and two that fall short of it: whether the card is still listed, and what was drawn at the tap. */
    private enum class Rule { Offered, Listed, Drawn }

    private val at = Instant.now().minusSeconds(3_600)
    /** Two Agents of one task, one by itself, and one whose cards were passed up to the owner and have a row each. */
    private val askers = listOf("w1", "w2", "solo", "up")
    /** How a row has its cards: a task's go by its Agents in turn, and each Agent's by age. */
    private val inRow = compareBy<Interaction>({ askers.indexOf(it.sessionId) }, { Instant.parse(it.createdAt!!) }, { it.id })
    private val rowOf = mapOf("w1" to "task", "w2" to "task", "solo" to "solo")
    private val rows = listOf(Session("hub", "main", assistant = true, manager = "assistant")) + askers.map {
        Session("box", it, title = "Title of $it", state = if (it == "up") "idle" else "needs_you", status = if (it == "up") "idle" else "blocked", manager = "assistant") }
    private val todo = Todo("t", "Plant the beds", origin = "main", agents = listOf(TodoAgent("box", "w1"), TodoAgent("box", "w2")), createdAt = "$at", updatedAt = "$at")

    private val host by lazy {
        val api = object : TasksApi {
            override suspend fun todos() = listOf(todo)
            override suspend fun feed(conversation: String, since: String?) = FeedResponse(emptyList())
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("must not start")
            override suspend fun dismissPlan(id: String): TaskPlan = error("must not act")
            override suspend fun retryTask(todoId: String): Todo = error("must not start")
            override suspend fun removeTask(todoId: String) = error("must not act")
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("must not send")
            override suspend fun today(conversation: String): FeedItem = error("must not send")
            override suspend fun mainConversation(): String = "main"
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = error("must not send")
        }
        val connection = object : HubConnection {
            override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
            override val events = MutableSharedFlow<ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = error("must not send")
        }
        val tasks = TasksStore(api, connection, scope).also { it.mainConversation.value = "main"; it.reloadTodos() }
        assertEquals("the task is there", listOf("t"), tasks.todos.value.map { it.id })
        AssistantTaskHost(tasks, "main", rows, { "Computer" }, {}, {}, {}, sheet = mutableStateOf(null))
    }

    /** The main chat of the hub [group], with the cards of both hubs on the phone. */
    private inner class Batch(private val group: String?, private val other: String?, private val seen: MutableMap<String, Int>) {
        private val main = SessionKey(GroupKeys.machine("hub", group), "main")
        private val box = GroupKeys.machine("box", group)
        private val heard = hashSetOf("w1", "solo")
        private val hidden = HashSet<String>()
        private val made = HashMap<String?, Int>()
        private val pending = ArrayList<Interaction>()
        init { for ((session, minute) in listOf("w1" to 20, "solo" to 25, "w2" to 30, "up" to 35)) pending += card(group, session, minute, "permission") }

        private fun card(group: String?, session: String, minute: Int, kind: String): Interaction {
            val number = (made[group] ?: 0) + 1
            made[group] = number
            val card = Interaction("card-$number", GroupKeys.machine("box", group), session, kind = kind, toolName = "Bash".takeIf { kind == "permission" },
                summary = "Words of $number", manager = "assistant", createdAt = at.plusSeconds(minute * 60L).toString())
            return if (session == "up") card.copy(foldedUnder = "trip", delegate = Delegate(reason = "Only the owner knows.")) else card
        }

        /** Every third step is the other hub's: nothing of it may matter here. */
        private fun happen(step: Step) {
            val group = if (step.pick % 3 == 0) other else this.group
            val session = askers[step.pick / 3 % askers.size]
            val minute = step.pick / 12 % 50
            val mine = pending.filter { it.machineId == GroupKeys.machine("box", group) }
            when (step.op) {
                Op.Permission -> pending += card(group, session, minute, "permission")
                Op.Question -> pending += card(group, session, minute, "question")
                Op.Held -> pending += card(group, session, minute, "permission").copy(delegating = true)
                Op.Changed -> if (mine.isNotEmpty()) mine[minute % mine.size].let { pending[pending.indexOf(it)] = it.copy(summary = it.summary + ", and more") }
                Op.Answered -> if (mine.isNotEmpty()) pending -= mine[minute % mine.size]
                Op.Hidden -> if (group == this.group && !hidden.add(session)) hidden -= session
                Op.Heard -> if (group == this.group) heard += session
            }
        }

        private fun from() = passedUpFrom(setOf("trip"), rows.map { it.copy(machineId = GroupKeys.machine(it.machineId, group)) }, main, AgentPreferences(),
            heard.associate { SessionKey("box", it) to Asker(hidden = it in hidden) }, passedUpAskers(pending, main, setOf("trip")), rowsDecide = false)
        private fun requests() = trayRequests(main, pending, rows, conversationTaskKeys(host.tasks.todos.value, main), "assistant", "assistant",
            includeSessionlessOwnerCards = true, passedUpFrom = from())
        private fun offers() = host.trayApprovalsNow(requests(), from())

        /** Why [card] may not go now; null when it may. */
        private fun held(card: Interaction): String? {
            val row = rowOf[card.sessionId]
            return when {
                card.machineId != box -> "another hub's"
                pending.none { it.id == card.id && it.machineId == box } -> "answered elsewhere"
                card !in pending -> "changed"
                card.sessionId !in heard -> "not the hub's word"
                row != "task" && card.sessionId in hidden -> "hidden by now"
                card.kind != "permission" || card.delegating -> "not to be approved"
                row != null && pending.any { it.machineId == box && rowOf[it.sessionId] == row && !it.delegating && inRow.compare(it, card) < 0 } -> "behind another one"
                else -> null
            }
        }
        private fun unlike(): String? {
            val offered = offers().map { it.first }
            val may = pending.filter { held(it) == null }
            return "the rows offer ${offered.map { it.id }} and may offer ${may.map { it.id }}".takeIf { offered.toSet() != may.toSet() || offered.size != may.size }
        }

        /** What goes that may not, or stays that may go; null when nothing does. */
        fun run(steps: List<Step>, rule: Rule): String? {
            steps.filter { it.before == 0 }.forEach(::happen)
            unlike()?.let { return "at the tap $it" }
            val captured = offers()
            for ((index, offer) in captured.withIndex()) {
                steps.filter { it.before == index + 1 }.forEach(::happen)
                val (card, _) = offer
                val goes = card in pending && when (rule) {
                    Rule.Offered -> offer in offers()
                    Rule.Listed -> from().vouchesFor(card, task = rowOf[card.sessionId] == "task") && requests().any { it.id == card.id }
                    Rule.Drawn -> true
                }
                val why = held(card)
                seen.merge(why ?: "goes", 1, Int::plus)
                if (goes != (why == null)) return "${card.id} of ${card.sessionId} ${if (goes) "goes" else "stays"}: ${why ?: "nothing holds it"}"
                if (goes) pending -= card
                unlike()?.let { return "after ${index + 1} $it" }
            }
            return null
        }
    }

    private fun Random.steps() = List(14) { Step(Op.entries.random(this), nextInt(1_200), nextInt(5)) }
    private fun play(seed: Int, steps: List<Step>, rule: Rule = Rule.Offered, seen: MutableMap<String, Int> = HashMap()): String? {
        val groups = if (seed % 2 == 0) null to "g0123abcd" else "g0123abcd" to null
        return Batch(groups.first, groups.second, seen).run(steps, rule)
    }
    private fun cutDown(seed: Int, steps: List<Step>, rule: Rule): List<Step> {
        var left = steps
        var at = 0
        while (at < left.size) {
            val without = left.filterIndexed { index, _ -> index != at }
            if (play(seed, without, rule) != null) left = without else at++
        }
        return left
    }

    @Test fun onlyWhatItsRowOffersByThenGoes() {
        val seen = HashMap<String, Int>()
        for (seed in 1..SEEDS) {
            val steps = Random(seed).steps()
            val wrong = play(seed, steps, seen = seen) ?: continue
            val short = cutDown(seed, steps, Rule.Offered)
            fail("seed $seed, $wrong\n$short: ${play(seed, short)}")
        }
        for (what in listOf("goes", "behind another one", "hidden by now", "changed", "answered elsewhere"))
            assertTrue("hardly ever: $what, of $seen", (seen[what] ?: 0) >= 20)
    }

    /** That a card is still listed, or was drawn with Approve, is not enough: one step is, for either to send a card that its row no longer offers. */
    @Test fun aWeakerRuleIsNoticed() {
        for (rule in listOf(Rule.Listed, Rule.Drawn)) {
            val short = (1..SEEDS).asSequence().filter { play(it, Random(it).steps(), rule) != null }.take(10)
                .map { cutDown(it, Random(it).steps(), rule) }.minByOrNull { it.size }
            assertEquals("$rule: $short", 1, short?.size)
        }
    }

    private companion object { const val SEEDS = 600 }
}
