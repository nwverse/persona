package persona.feature.chat

import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Instant
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Delegate
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.tasks.Asker
import persona.core.domain.tasks.NeedsYouEntry
import persona.core.domain.tasks.TrayNeedsYou
import persona.core.domain.tasks.TrayNeedsYouRow
import persona.core.domain.tasks.assistantEntries
import persona.core.domain.tasks.conversationTaskKeys
import persona.core.domain.tasks.passedUpAskers
import persona.core.domain.tasks.passedUpFrom
import persona.core.domain.tasks.trayNeedsYou
import persona.core.domain.tasks.trayRequests

/**
 * What Needs you approves in one tap, by a row or by Approve all (#52029): the card a row shows, and only on the hub's word of this run
 * about the Agent that asks. The list has every kind of card at once, after a start with the rows the last run kept.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class TrayApprovalsTest {
    private val at = "2026-11-10T08:00:00Z"
    private val now = Instant.parse("2026-11-10T09:30:00Z").toEpochMilli()
    private val main = SessionKey("hub", "main")

    private fun row(id: String, state: String = "needs_you") =
        Session("box", id, title = "Title of $id", state = state, status = if (state == "idle") "idle" else "blocked", manager = "assistant")
    private val rows = listOf(Session("hub", "main", assistant = true, manager = "assistant"), row("worker"), row("planner"), row("asker"), row("solo"), row("careful"), row("helper", "idle"), row("aide", "idle"))
    private val todos = listOf("worker", "planner", "asker").map { Todo("task-$it", "Task of $it", origin = "main", agents = listOf(TodoAgent("box", it)), createdAt = at, updatedAt = at) }

    private var minute = 0
    private fun card(id: String, session: String, kind: String = "permission") = Interaction(id, if (session == "main") "hub" else "box", session, kind = kind,
        toolName = "Bash".takeIf { kind == "permission" }, summary = "Words of $id", plan = "1. Words of $id".takeIf { kind == "plan" }, manager = "assistant",
        createdAt = "2026-11-10T08:${10 + minute++}:00Z")
    private val cards = listOf(
        card("own", "main"),
        card("up", "helper").copy(foldedUnder = "trip", delegate = Delegate(reason = "Only the owner knows.")),
        card("task", "worker"), card("behind it", "worker"),
        card("plan", "planner", "plan"),
        card("question", "asker", "question"), card("behind the question", "asker"),
        card("solo", "solo"),
        card("careful", "careful").copy(requiresReview = true),
    )

    private fun heard(vararg sessions: String) = sessions.associate { id -> SessionKey("box", id) to Asker.of(rows.first { it.sessionId == id }) }
    private val everyone = heard("worker", "planner", "asker", "solo", "careful", "helper")

    /** The tray as the page makes it, and the ids of what it approves in one tap. */
    private fun tray(askers: Map<SessionKey, Asker>?, opened: Set<String> = emptySet(), pending: List<Interaction> = cards): Pair<TrayNeedsYou, List<String>> {
        val from = passedUpFrom(setOf("trip"), rows, main, AgentPreferences(), askers, passedUpAskers(pending, main, setOf("trip")), opened, rowsDecide = false)
        val requests = trayRequests(main, pending, rows, conversationTaskKeys(todos, main), "assistant", "assistant", includeSessionlessOwnerCards = true, passedUpFrom = from)
        val needs = trayNeedsYou("main", assistantEntries("main", "main", todos, rows, requests, emptyList(), emptyList(), now), requests, emptyList(),
            groupByOrigin = false, includeSessionlessOwnerCards = true, passedUpFrom = from)
        val approvals = trayApprovals(needs.own, needs.asking, rows.associateBy { it.key }, from)
        assertEquals("each is a card a row shows", emptySet<String>(), approvals.map { it.first.id }.toSet() - needs.rows.mapNotNull { (it as? TrayNeedsYouRow.Card)?.request?.id }.toSet())
        assertTrue("nothing without its words", approvals.all { (card, _) -> "Words of" in card.toString() })
        return needs to approvals.map { it.first.id }
    }

    @Test fun onAKeptRowNothingIsApprovedInOneTap() {
        val (needs, approvals) = tray(emptyMap())
        assertEquals("only what this conversation asks itself", listOf("own"), approvals)
        assertEquals("all are listed and counted", 7 to 7, needs.count to needs.rows.size)
        val task = needs.asking.filterIsInstance<NeedsYouEntry.Task>().first { it.todo.id == "task-worker" }
        assertTrue("a task's card keeps its words, to be opened and read", "Words of task" in task.asks.first().toString())
        val (before, none) = tray(null)
        assertEquals("nor before it is read what the last run knew", listOf("own") to 4, none to before.count)
    }

    @Test fun onTheHubsWordEachRowAndApproveAllOfferTheSame() {
        val (needs, approvals) = tray(everyone)
        assertEquals(setOf("own", "up", "task", "plan", "solo"), approvals.toSet())
        assertEquals("the count is the same as before", 7, needs.count)
        // What is behind a card has its turn in a row of its own first; the question and the careful one are never approved in one tap.
        assertEquals(setOf("own", "up", "behind it", "plan", "solo"), tray(everyone, pending = cards.filter { it.id != "task" }).second.toSet())
        assertEquals(setOf("own", "up", "task", "plan", "solo", "behind the question"), tray(everyone, pending = cards.filter { it.id != "question" }).second.toSet())
    }

    @Test fun theHubsWordOnSomeOfThemIsNoneOnTheOthers() {
        assertEquals(setOf("own", "task", "solo"), tray(heard("worker", "solo")).second.toSet())
        assertEquals("whether the other one is muted is not known yet", setOf("own", "plan"),
            tray(heard("planner") + heard("helper").mapValues { it.value.copy(muted = null) }).second.toSet())
        val earlier = everyone.mapValues { it.value.copy(current = false) }
        assertEquals("what the last run knew", listOf("own"), tray(earlier).second)
    }

    @Test fun openingACardIsNotTheHubsWord() {
        val (needs, approvals) = tray(emptyMap(), opened = cards.mapTo(HashSet()) { it.id })
        assertTrue("it is there to read", needs.asking.filterIsInstance<NeedsYouEntry.Agent>().all { "Words of" in it.asks.first().toString() })
        assertEquals(listOf("own"), approvals)
    }

    /** A row offers the card it shows: one that has come in front since takes the row, and the offer of the one behind it is gone. */
    @Test fun whatComesInFrontTakesTheRowsOffer() {
        val offered = tray(everyone).second.toSet()
        fun now(arrived: Interaction) = tray(everyone, pending = cards + arrived).second.toSet()
        fun older(session: String, kind: String = "permission") = card("older", session, kind).copy(createdAt = "2026-11-10T07:00:00Z")
        for ((session, first) in listOf("worker" to "task", "planner" to "plan", "solo" to "solo")) {
            assertEquals("the row has another card to approve", offered - first + "older", now(older(session)))
            assertEquals("the row has a question to answer", offered - first, now(older(session, "question")))
            assertEquals("one behind it changes nothing", offered, now(card("newer", session)))
            assertEquals("nor one its supervisor holds", offered, now(older(session).copy(delegating = true)))
            assertEquals("nor the same session of another computer", offered, now(older(session).copy(machineId = "attic")))
        }
        // A conversation's own cards and those passed up to the owner have a row each.
        assertEquals(offered + "older", now(older("main")))
        assertEquals(offered + "older", now(older("helper").copy(foldedUnder = "trip", delegate = Delegate(reason = "Only the owner knows."))))
    }

    /** Each card by itself: what one tap approves is there to read, though another Agent's card behind it in the row is still closed. */
    @Test fun aClosedCardBehindItDoesNotCloseTheOneThatIsOffered() {
        val folded = card("folded", "aide").copy(foldedUnder = "solo")
        assertEquals(listOf("own", "solo"), tray(heard("solo"), pending = cards + folded).second)
        assertEquals("opening that one does not offer it", listOf("own"), tray(emptyMap(), opened = setOf("folded"), pending = cards + folded).second)
    }

    @Test fun oneThatIsHiddenByNowIsNeitherListedNorApproved() {
        val (needs, approvals) = tray(everyone + (SessionKey("box", "solo") to Asker(hidden = true)))
        assertEquals(setOf("own", "up", "task", "plan"), approvals.toSet())
        assertFalse(needs.toString().contains("Words of solo"))
    }
}
