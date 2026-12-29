package persona.feature.assistant

import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.AssistantSpace

/**
 * Neutral [SpaceHistory] extraction, [HealthEntry] compatibility delegation, and [AssistantPreparedSend]
 * identity/target invariants (#41744).
 */
class SpaceHistoryTest {
    @Before fun setup() = AssistantManagerChoice.choose("hub", null, "assistant")
    @After fun cleanup() = AssistantManagerChoice.reset()

    private fun session(
        id: String,
        updated: String?,
        space: String = "qa-finance",
        archived: Boolean = false,
        origin: String? = null,
    ) = Session(
        machineId = "mac",
        sessionId = id,
        updatedAt = updated,
        assistant = true,
        archived = archived,
        space = space,
        origin = origin,
    )

    @Test fun neutralSpaceHistorySortsDeduplicatesAndExcludesArchivedAndSideChats() {
        val chats = listOf(
            session("older", "2026-11-01T08:00:00Z"),
            session("tie-b", "2026-11-10T08:00:00Z"),
            session("tie-a", "2026-11-10T08:00:00Z"),
            session("tie-a", "2026-11-10T08:00:00Z"),
            session("archived", "2026-11-12T08:00:00Z", archived = true),
            session("aside", "2026-11-13T08:00:00Z", origin = "aside"),
            session("unknown-time", null),
        )
        val expected = listOf("tie-a", "tie-b", "older", "unknown-time")
        assertEquals(expected, SpaceHistory.conversations(chats).map { it.sessionId })
        assertEquals(expected, HealthEntry.history(chats).map { it.sessionId })
    }

    @Test fun healthEntryStartPreservesSpaceAndFromIdentity() {
        val from = SessionKey("mac", "existing")
        var cleared = false
        var shown: NewChatStart? = null
        HealthEntry.start(from, health = true, clear = { cleared = true }, show = { shown = it })
        assertTrue(cleared)
        assertEquals(NewChatStart(from, started = null, space = AssistantSpace.HEALTH), shown)

        var plainShown: NewChatStart? = null
        HealthEntry.start(from, health = false, clear = {}, show = { plainShown = it })
        assertEquals(from, plainShown?.from)
        assertNull(plainShown?.space)
        assertNull(plainShown?.started)
    }

    @Test fun preparedSendCapturesHealthAndSpaceIdentityTargetsDistinctly() {
        val from = SessionKey("mac", "main")
        val choice = AssistantManagerChoice.current.value
        val snapshot = AssistantSnapshot(mainSession = from)

        val healthSend = AssistantPreparedSend(
            text = "Log my sleep",
            operationId = "op-health-1",
            active = null,
            fresh = HealthEntry.newChat(from, health = true),
            launcher = null,
            startsOne = true,
            forwards = emptyList(),
            sentDraft = null,
            sentQuotes = emptyList(),
            manager = null,
            shownManager = choice.shown,
            choice = choice,
            snapshot = snapshot,
            page = "health",
            starterModel = null,
            starterEffort = null,
        )
        assertEquals(AssistantSpace.HEALTH, healthSend.fresh?.space)
        assertEquals(from, healthSend.fresh?.from)
        assertNull(healthSend.active)
        assertNull(healthSend.fresh?.started)

        val spaceSend = AssistantPreparedSend(
            text = "Check budget",
            operationId = "op-space-1",
            active = null,
            fresh = NewChatStart(from, space = "qa-finance"),
            launcher = null,
            startsOne = true,
            forwards = emptyList(),
            sentDraft = null,
            sentQuotes = emptyList(),
            manager = null,
            shownManager = choice.shown,
            choice = choice,
            snapshot = snapshot,
            page = "space:qa-finance",
            starterModel = null,
            starterEffort = null,
        )
        assertEquals("qa-finance", spaceSend.fresh?.space)
        assertEquals(from, spaceSend.fresh?.from)
        assertNull(spaceSend.active)
    }
}
