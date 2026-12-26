package persona.core.contracts

import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File

/**
 * Wire round-trip and backwards-compatibility tests for `terminal_only` and `answer_in` (#41220).
 */
class CardToReadContractTest {
    @Test fun roundTripsTerminalOnlyWithAnswerInOrca() {
        val raw = """
            {
              "id": "ix-orca-1",
              "machine_id": "box",
              "session_id": "s-orca",
              "kind": "question",
              "created_at": "2026-12-01T09:00:00Z",
              "terminal_only": true,
              "answer_in": "orca",
              "can_cancel": true,
              "questions": [
                {
                  "question": "Which branch?",
                  "options": [
                    {"label": "main"},
                    {"label": "release"}
                  ]
                }
              ]
            }
        """.trimIndent()

        val decoded = JsonCodec.decodeFromString<Interaction>(raw)
        assertEquals(true, decoded.terminalOnly)
        assertTrue(decoded.isTerminalOnly)
        assertEquals("orca", decoded.answerIn)
        assertEquals("orca", decoded.answerInApp)
        assertEquals(true, decoded.canCancel)
        assertEquals(listOf("main", "release"), decoded.questions?.single()?.options?.map { it.label })

        val reencoded = JsonCodec.encodeToString(decoded)
        val roundTripped = JsonCodec.decodeFromString<Interaction>(reencoded)
        assertEquals(decoded, roundTripped)
        assertTrue(roundTripped.isTerminalOnly)
        assertEquals("orca", roundTripped.answerInApp)
    }

    @Test fun decodesInteractionEventAndInteractionsResponseWithCardToReadFields() {
        val eventRaw = """
            {
              "type": "interaction",
              "interaction": {
                "id": "ix-ev-1",
                "machine_id": "box",
                "session_id": "s1",
                "kind": "permission",
                "tool_name": "Bash",
                "terminal_only": true,
                "answer_in": "orca"
              }
            }
        """.trimIndent()
        val event = ServerEvent.decode(eventRaw) as InteractionEvent
        assertTrue(event.interaction.isTerminalOnly)
        assertEquals("orca", event.interaction.answerInApp)

        val listRaw = """
            {
              "interactions": [
                {
                  "id": "ix-ev-2",
                  "machine_id": "box",
                  "session_id": "s1",
                  "kind": "plan",
                  "plan": "1. Do the thing",
                  "terminal_only": true
                }
              ]
            }
        """.trimIndent()
        val list = JsonCodec.decodeFromString<InteractionsResponse>(listRaw)
        val only = list.interactions.single()
        assertTrue(only.isTerminalOnly)
        assertNull(only.answerIn)
        assertNull(only.answerInApp)
    }

    @Test fun olderHubPayloadAndCachedSnapshotWithoutFieldsDecodeUnchanged() {
        val raw = """
            {
              "id": "ix-legacy",
              "machine_id": "box",
              "session_id": "s1",
              "kind": "permission",
              "tool_name": "Bash",
              "summary": "git status"
            }
        """.trimIndent()
        val decoded = JsonCodec.decodeFromString<Interaction>(raw)
        assertNull(decoded.terminalOnly)
        assertFalse(decoded.isTerminalOnly)
        assertNull(decoded.answerIn)
        assertNull(decoded.answerInApp)
        assertEquals("git status", decoded.summary)
    }

    @Test fun answerInWithoutTerminalOnlyIsIgnoredByAnswerInApp() {
        val stray = JsonCodec.decodeFromString<Interaction>(
            """{"id":"ix-stray","machine_id":"box","session_id":"s1","kind":"permission","terminal_only":false,"answer_in":"orca"}""",
        )
        assertFalse(stray.isTerminalOnly)
        assertNull(stray.answerInApp)

        val mixedCase = JsonCodec.decodeFromString<Interaction>(
            """{"id":"ix-case","machine_id":"box","session_id":"s1","kind":"permission","terminal_only":true,"answer_in":"  Orca  "}""",
        )
        assertTrue(mixedCase.isTerminalOnly)
        assertEquals("orca", mixedCase.answerInApp)
    }

    @Test fun roundTripsEveryInteractionCaseInCardActionsFixture() {
        val root = System.getProperty("persona.repo.root") ?: return
        val file = File(root, "spec/fixtures/card-actions/cases.json")
        if (!file.isFile) return
        val cases = Json.parseToJsonElement(file.readText()).jsonObject.getValue("cases").jsonArray
        var interactionCases = 0
        for (entry in cases) {
            val obj = entry.jsonObject
            val input = obj.getValue("input").jsonObject
            if (input["shape"]?.jsonPrimitive?.content != "interaction") continue
            interactionCases++
            val rawInteraction = input.getValue("interaction")
            val decoded = JsonCodec.decodeFromJsonElement(Interaction.serializer(), rawInteraction)
            val again = JsonCodec.decodeFromString<Interaction>(JsonCodec.encodeToString(decoded))
            assertEquals("round-trip failed for fixture ${obj["name"]}", decoded, again)
            if (obj["name"]?.jsonPrimitive?.content == "answered-in-another-app") {
                assertTrue(decoded.isTerminalOnly)
                assertEquals("orca", decoded.answerInApp)
            }
        }
        assertTrue("expected interaction cases in card-actions fixture", interactionCases > 0)
    }
}
