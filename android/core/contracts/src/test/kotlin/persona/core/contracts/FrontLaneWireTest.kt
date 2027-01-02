package persona.core.contracts

import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.add
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.AgentMessageHoldFeature
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.FrontLaneFeature
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.UiLabChoice
import persona.core.contracts.api.answeredBeside
import persona.core.contracts.api.expectedUiLab

/** What a message send and the assistant's settings say of the front lane on the wire (#52083). */
class FrontLaneWireTest {
    private val scope = HubScope("hub", "front-lane")
    private val session = SessionKey("mac", "main")

    private fun declared(request: MessageRequest) = request.headers.getValue("X-Persona-Features").split(',').map(String::trim)

    @Test fun aRequestDeclaresTheFrontLaneOnlyWhenItsAppShowsTheReceipt() {
        // A surface that builds its own request (the headset, a test transport) keeps today's header.
        assertEquals(listOf(AgentMessageHoldFeature), declared(MessageRequest(scope, session, "hello", "m1")))
        assertEquals(listOf(AgentMessageHoldFeature, FrontLaneFeature), declared(MessageRequest(scope, session, "hello", "m1", frontLane = true)))
        assertEquals("front_lane", FrontLaneFeature)
    }

    @Test fun anOrdinaryMessageAddsNoFrontLaneField() {
        assertTrue(MessageRequest(scope, session, "hello", "m1").frontLaneFields.isEmpty())
        assertTrue(MessageRequest(scope, session, "hello", "m1", frontLane = true).frontLaneFields.isEmpty())
        assertTrue(MessageRequest(scope, session, "hello", "m1", frontLaneFollows = " ").frontLaneFields.isEmpty())
        // A part names one request of a message: without the message there is nothing to name.
        assertTrue(MessageRequest(scope, session, "hello", "m1", frontLaneBackPart = 1).frontLaneFields.isEmpty())
    }

    @Test fun followsAndTakeBackGoUnderTheWebsFieldNames() {
        assertEquals(mapOf("front_lane_follows" to JsonPrimitive("m0")),
            MessageRequest(scope, session, "hello", "m1", frontLaneFollows = "m0").frontLaneFields)
        assertEquals(mapOf("front_lane_back" to JsonPrimitive("m0")),
            MessageRequest(scope, session, "hello", "m1", frontLaneBack = "m0").frontLaneFields)
        assertEquals(mapOf("front_lane_back" to JsonPrimitive("m0"), "front_lane_back_part" to JsonPrimitive(1)),
            MessageRequest(scope, session, "hello", "m1", frontLaneBack = "m0", frontLaneBackPart = 1).frontLaneFields)
    }

    @Test fun onlyTheExactAnswerValueSaysTheMessageWasTaken() {
        assertTrue(answeredBeside(buildJsonObject { put("ok", true); put("front_lane", "answer") }))
        // Any other value is an ordinary reply (server/internal/hub/send.go writes only "answer" for a taken message).
        for (other in listOf("lead", "route", "steer", "main", "Answer", "answer ", "answered", "true", "1")) {
            assertFalse(other, answeredBeside(buildJsonObject { put("ok", true); put("front_lane", other) }))
        }
        assertFalse(answeredBeside(buildJsonObject { put("front_lane", buildJsonArray { add("answer") }) }))
        // An ordinary bare receipt, an older hub's reply and a reply with no body are no such answer.
        assertFalse(answeredBeside(buildJsonObject { put("ok", true) }))
        assertFalse(answeredBeside(buildJsonObject { put("ok", true); put("session", buildJsonObject { put("session_id", "s2") }) }))
        assertFalse(answeredBeside(null))
        assertFalse(answeredBeside(buildJsonObject { put("front_lane", "") }))
        assertFalse(answeredBeside(buildJsonObject { put("front_lane", true) }))
        assertFalse(answeredBeside(buildJsonObject { put("front_lane", JsonNull) }))
        assertFalse(answeredBeside(buildJsonObject { put("front_lane", buildJsonObject { put("said", "hello") }) }))
    }

    @Test fun theSettingsTellAHubWithoutTheSwitchesFromOneWhereNobodyChose() {
        val older = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject { put("machine_id", "mac") })
        assertEquals(UiLabChoice.Unsupported, older.frontLane)
        assertEquals(UiLabChoice.Unsupported, older.frontLaneShadow)
        assertNull(older.frontLane.shown)

        val unchosen = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("front_lane", JsonNull)
            put("front_lane_shadow", JsonNull)
        })
        assertEquals(UiLabChoice(null), unchosen.frontLane)
        assertEquals(false, unchosen.frontLane.shown)
        assertEquals(false, unchosen.frontLaneShadow.shown)

        val chosen = JsonCodec.decodeFromJsonElement<AssistantConfig>(buildJsonObject {
            put("front_lane", true)
            put("front_lane_shadow", false)
        })
        assertEquals(UiLabChoice(true), chosen.frontLane)
        assertEquals(true, chosen.frontLane.shown)
        assertEquals(UiLabChoice(false), chosen.frontLaneShadow)
        assertEquals(false, chosen.frontLaneShadow.shown)
    }

    @Test fun aSwitchIsWrittenByNameAgainstItsStoredChoice() {
        val first = JsonCodec.encodeToJsonElement(AssistantConfigUpdate(frontLane = true, expectedUiLabs = expectedUiLab("front_lane", null))).jsonObject
        assertEquals(setOf("front_lane", "expected_ui_labs"), first.keys)
        assertEquals(JsonPrimitive(true), first["front_lane"])
        // Nobody chose yet: the hub compares against null, so the key is there with JSON null.
        assertEquals(buildJsonObject { put("front_lane", JsonNull) }, first["expected_ui_labs"])

        val off = JsonCodec.encodeToJsonElement(
            AssistantConfigUpdate(frontLaneShadow = false, expectedUiLabs = expectedUiLab("front_lane_shadow", true))).jsonObject
        assertEquals(setOf("front_lane_shadow", "expected_ui_labs"), off.keys)
        assertEquals(buildJsonObject { put("front_lane_shadow", true) }, off["expected_ui_labs"])

        assertEquals(AssistantConfigUpdate(frontLane = true, expectedUiLabs = expectedUiLab("front_lane", null)),
            JsonCodec.decodeFromJsonElement<AssistantConfigUpdate>(first))
    }
}
