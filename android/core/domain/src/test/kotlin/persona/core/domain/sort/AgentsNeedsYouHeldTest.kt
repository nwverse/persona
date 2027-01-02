package persona.core.domain.sort

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.generated.AgentView
import persona.core.contracts.generated.ReasonCards
import persona.core.contracts.withAgentViews

/**
 * The Agents tab's Needs you and supervisor-held cards (D11, `spec/fixtures/needs-you`): a card its task's supervisor
 * holds (`delegating` on any kind but `question`) is in no row and counts nowhere, and a session whose pending cards are
 * all so held is no row either, though its state says needs_you (the terminal dialog behind a held screen card included);
 * with a card not held the session is a row with that card alone. A `delegating` question stays listed.
 */
class AgentsNeedsYouHeldTest {
    private val mutes = AgentPreferences()

    private fun rowsOf(sessions: List<Session>, cards: List<Interaction>): List<NeedsYouRow> {
        val byKey = sessions.associateBy { it.key }
        return needsYouRows(needsYouCards(cards, byKey), needsYouWaiting(sessions))
    }

    @Test fun aSupervisorHeldCardBesideAnOpenOneLeavesTheRow() {
        val session = Session("studio", "p", state = "needs_you", stateSince = "2026-11-10T08:00:00Z")
        val cards = listOf(
            Interaction("ix-held-permission", "studio", "p", kind = "permission", delegating = true,
                createdAt = "2026-11-10T08:00:00Z", toolName = "Bash", summary = "rmdir build"),
            Interaction("ix-asked", "studio", "p", kind = "question", createdAt = "2026-11-10T08:01:00Z"),
        )
        val rows = rowsOf(listOf(session), cards)
        assertEquals(listOf("agent:studio/p" to listOf("ix-asked")), rows.map { it.id to it.cards.map(Interaction::id) })
        val viewed = withAgentViews(listOf(session), cards)
        assertEquals(1, needsYouBadge(rows, viewed.associateBy { it.key }, mutes))
    }

    @Test fun aSessionWithOnlySupervisorHeldCardsIsNoRow() {
        val terminal = Session("studio", "t", state = "needs_you", stateSince = "2026-11-10T08:00:00Z")
        // A manager's view says the session needs the owner, from the terminal dialog behind the held screen card.
        val dialog = Session("studio", "t2", state = "needs_you", stateSince = "2026-11-10T08:00:00Z",
            view = AgentView(AgentPhase.NeedsYou, ReasonCards(n = 1, held = true), counted = false, rank = 11))
        val sessions = listOf(terminal, dialog)
        val cards = listOf(
            Interaction("ix-terminal", "studio", "t", kind = "screen", delegating = true,
                createdAt = "2026-11-10T08:00:00Z"),
            Interaction("ix-dialog", "studio", "t2", kind = "screen", delegating = true,
                createdAt = "2026-11-10T08:01:00Z"),
        )
        val rows = rowsOf(sessions, cards)
        assertTrue(rows.isEmpty())
        assertEquals(0, needsYouBadge(rows, sessions.associateBy { it.key }, mutes))
    }

    @Test fun heldPermissionsAndPlansAreInNoRow() {
        val session = Session("studio", "h", state = "needs_you", stateSince = "2026-11-10T08:00:00Z")
        val cards = listOf(
            Interaction("ix-permission", "studio", "h", kind = "permission", delegating = true,
                createdAt = "2026-11-10T08:00:00Z"),
            Interaction("ix-plan", "studio", "h", kind = "plan", delegating = true,
                createdAt = "2026-11-10T08:01:00Z"),
        )
        assertTrue(rowsOf(listOf(session), cards).isEmpty())
    }

    @Test fun aDelegatingQuestionStaysListedButCountsNowhere() {
        val session = Session("studio", "d", state = "needs_you", stateSince = "2026-11-10T08:00:00Z")
        val cards = listOf(
            Interaction("ix-delegating", "studio", "d", kind = "question", delegating = true,
                createdAt = "2026-11-10T08:00:00Z"),
        )
        val rows = rowsOf(listOf(session), cards)
        assertEquals(listOf("agent:studio/d" to listOf("ix-delegating")),
            rows.map { it.id to it.cards.map(Interaction::id) })
        val viewed = withAgentViews(listOf(session), cards)
        assertEquals(0, needsYouBadge(rows, viewed.associateBy { it.key }, mutes))
        assertTrue(needsYouBadgeRows(rows, viewed.associateBy { it.key }, mutes).isEmpty())
    }

    @Test fun aSessionlessSupervisorHeldCardIsNoRow() {
        val cards = listOf(
            Interaction("ix-orphan", "studio", "", kind = "permission", delegating = true,
                createdAt = "2026-11-10T08:00:00Z"),
        )
        assertTrue(rowsOf(emptyList(), cards).isEmpty())
    }
}
