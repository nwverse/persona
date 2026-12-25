package persona.core.data

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.Question
import persona.core.contracts.Resolution
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.ItemsQuery

/**
 * Local snapshot backward compatibility and Inbox ask-line formatting for `terminal_only` / `answer_in` (#41220).
 */
@OptIn(ExperimentalCoroutinesApi::class)
class CardToReadSnapshotAndInboxTest {
    @get:Rule val temporary = TemporaryFolder()

    @Test fun restoresOldAndNewCachedInteractionSnapshotsWithoutLoss() = runTest {
        val store = ListSnapshotStore(temporary.newFolder())
        store.write(
            "interactions",
            """
                [
                  {
                    "id": "ix-old",
                    "machine_id": "box",
                    "session_id": "s1",
                    "kind": "permission",
                    "tool_name": "Bash",
                    "summary": "git status"
                  },
                  {
                    "id": "ix-orca",
                    "machine_id": "box",
                    "session_id": "s2",
                    "kind": "question",
                    "terminal_only": true,
                    "answer_in": "orca",
                    "questions": [{"question": "Which branch?", "options": [{"label": "main"}]}]
                  }
                ]
            """.trimIndent(),
        )
        val connection = IdleConnection()
        val center = HubInteractionCenter(EmptyTransport(), connection, backgroundScope, snapshots = store)
        runCurrent()
        // Wait for IO-dispatcher snapshot restore inside HubInteractionCenter.
        try {
            center.refresh()
        } catch (_: Exception) {
            // Expected: EmptyTransport simulates an offline hub during cold-start snapshot restore.
        }
        runCurrent()

        val restored = center.pending.value
        assertEquals(listOf("ix-old", "ix-orca"), restored.map { it.id })
        assertFalse(restored[0].isTerminalOnly)
        assertNull(restored[0].answerInApp)
        assertTrue(restored[1].isTerminalOnly)
        assertEquals("orca", restored[1].answerInApp)
    }

    @Test fun inboxAskLineExtractsFirstQuestionFromFlattenedOrcaMultiQuestionCard() {
        val flattened = Interaction(
            id = "ix-flat",
            machineId = "box",
            sessionId = "s2",
            kind = "question",
            terminalOnly = true,
            answerIn = "orca",
            questions = listOf(
                Question(
                    question = "1. Which branch?\n• main — production\n• dev\n\n2. Run tests?\n• Yes\n• No",
                    options = emptyList(),
                ),
            ),
        )
        assertEquals("Which branch?", inboxInteractionAskLine(flattened))
    }

    @Test fun inboxAskLineKeepsAllParagraphsOfOrdinaryThreeParagraphQuestion() {
        val threeParagraphs = "First paragraph sets the context.\n\nSecond paragraph explains the trade-off.\n\nThird paragraph asks what you prefer?"
        val ordinary = Interaction(
            id = "ix-ord-3p",
            machineId = "box",
            sessionId = "s2",
            kind = "question",
            questions = listOf(Question(question = threeParagraphs, options = emptyList())),
        )
        assertEquals(
            "First paragraph sets the context. Second paragraph explains the trade-off. Third paragraph asks what you prefer?",
            inboxInteractionAskLine(ordinary),
        )
    }

    private class IdleConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = true
    }

    private class EmptyTransport : ChatTransport {
        override suspend fun machines() = listOf(Machine("box"))
        override suspend fun sessions() = emptyList<Session>()
        override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = error("Unexpected items request")
        override suspend fun interactions() = error("offline during snapshot restore test")
        override suspend fun resolve(id: String, resolution: Resolution) = Unit
        override suspend fun image(session: SessionKey, itemId: String) = byteArrayOf()
        override suspend fun fullItem(session: SessionKey, itemId: String) = Item(itemId)
    }
}
