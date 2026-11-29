package persona.core.contracts

import java.io.File
import kotlinx.serialization.json.*
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.generated.AgentView
import persona.core.contracts.generated.ReasonAsks
import persona.core.contracts.generated.ReasonHostUnknown
import persona.core.contracts.generated.ReasonJustFinished
import persona.core.contracts.generated.ReasonSeen
import persona.core.contracts.generated.ReasonTurn
import persona.core.contracts.generated.ReasonUnseen

/**
 * An older manager's rows get the view the manager would send (legacyAgentViews, #15397 P5c): every case of
 * spec/fixtures/agent-view replayed, as the manager (fleetcountadapt) and the web (legacy-agent-view.test.ts) replay it.
 */
class LegacyAgentViewTest {
    private val codec = Json { explicitNulls = false; ignoreUnknownKeys = true }

    @Test fun replaysEverySharedCase() {
        val root = File(System.getProperty("persona.repo.root"))
        val cases = Json.parseToJsonElement(File(root, "spec/fixtures/agent-view/cases.json").readText())
            .jsonObject.getValue("cases").jsonArray
        var n = 0
        for (case in cases.map { it.jsonObject }) {
            val name = case.getValue("name").jsonPrimitive.content
            val input = case.getValue("input").jsonObject
            fun strings(o: JsonObject, key: String) = o[key]?.jsonArray.orEmpty().map { it.jsonPrimitive.content }
            val quiet = strings(input, "quiet").toSet()
            val mutes = input.getValue("mutes").jsonObject
            val sessions = input.getValue("sessions").jsonArray.map { codec.decodeFromJsonElement(Session.serializer(), it) }
                .map { if (it.key.path in quiet) it.copy(quiet = true) else it }
            val cards = input.getValue("interactions").jsonArray.map { codec.decodeFromJsonElement(Interaction.serializer(), it) }
            val muted = { s: Session ->
                s.key.path in strings(mutes, "sessions") || (s.key.path !in strings(mutes, "allowed") &&
                    s.spaceName?.let { "${s.machineId}/$it" } in strings(mutes, "spaces"))
            }
            val views = legacyAgentViews(sessions, cards, muted)
            val resolved = withAgentViews(sessions, cards, muted)
            for (entry in case.getValue("expected").jsonObject.getValue("views").jsonArray.map { it.jsonObject }) {
                val id = entry.getValue("id").jsonPrimitive.content
                val expected = codec.decodeFromJsonElement(AgentView.serializer(), entry.getValue("view"))
                assertEquals("$name $id", expected, views.entries.single { it.key.path == id }.value)
                assertEquals("$name $id (withAgentViews)", expected, resolved.single { it.key.path == id }.view)
                n++
            }
        }
        assertTrue(n >= 23)
    }

    @Test fun aManagersViewWinsOverTheFrozenFields() {
        val sent = AgentView(AgentPhase.Done, ReasonAsks(question = "Does Tuesday work?"), rank = 31)
        val row = Session("m", "s", state = "needs_you", pendingInteractions = 2, view = sent)
        assertSame(sent, row.agentView)
        assertFalse(row.countsAsNeedsYou)
        assertEquals(AgentState.Idle, row.agentState)
        assertEquals(listOf(row), withAgentViews(listOf(row), emptyList()))
    }

    @Test fun aPhaseThisBuildDoesNotKnowIsIdleWithTheHostUnknown() {
        val row = Session("m", "s", view = codec.decodeFromString(AgentView.serializer(), """{"phase":"paused","rank":45,"counted":true}"""))
        assertEquals(AgentView(AgentPhase.Idle, ReasonHostUnknown(), counted = true, rank = 45), row.agentView)
        assertEquals(AgentState.Unknown, row.agentState)
    }

    @Test fun seeingAndAnsweringHereMoveTheViewAtOnce() {
        val unseen = Session("m", "s", state = "unread", view = AgentView(AgentPhase.Done, ReasonUnseen(), rank = 30))
        assertEquals(AgentView(AgentPhase.Idle, ReasonSeen(), rank = 40), unseen.seenHere().view)
        assertEquals(AgentState.Idle, unseen.seenHere().agentState)
        val finished = unseen.copy(view = AgentView(AgentPhase.Done, ReasonJustFinished(), rank = 32))
        assertEquals(AgentPhase.Idle, finished.seenHere().agentPhase)
        val waiting = Session("m", "s", state = "needs_you", view = AgentView(AgentPhase.NeedsYou, counted = true, rank = 0))
        assertEquals(AgentView(AgentPhase.Working, ReasonTurn(), rank = 20), waiting.answeredHere().view)
        // an older manager's row has no view to move: its frozen fields still say it
        assertEquals(Session("m", "s", state = "unread"), Session("m", "s", state = "unread").seenHere())
    }
}
