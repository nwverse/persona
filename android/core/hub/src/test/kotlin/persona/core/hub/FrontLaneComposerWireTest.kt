package persona.core.hub

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonObject
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult

/** The phone's own send path (the composer service over the pairing's transport) and the front lane (#52083). */
class FrontLaneComposerWireTest {
    private val scope = HubScope("hub-1", "p-1")
    private val session = SessionKey("box", "main")

    private class Wire(private val reply: String, private val refusal: String? = null) {
        val headers = mutableListOf<Map<String, String>>()
        val bodies = mutableListOf<JsonObject>()
        val started = mutableListOf<JsonObject?>()
        val transport = object : MessageTransport {
            override val readyToSend = MutableStateFlow(true)
            override val supportsClientOps = true
            override suspend fun send(request: MessageRequest) = MessageTransportResult.Accepted
            override suspend fun onAccepted(session: SessionKey, reply: JsonObject?) { started += reply }
        }
        fun service(scope: HubScope) = HttpChatComposerService(
            hubScope = scope,
            transport = transport,
            request = { path, body, sent ->
                headers += sent
                bodies += Buffer().also(body::writeTo).readUtf8().let { JsonCodec.parseToJsonElement(it).jsonObject }
                // The first request meets [refusal], when there is one.
                val refused = refusal?.takeIf { bodies.size == 1 }
                Response.Builder().request(Request.Builder().url("https://example.com$path").build())
                    .protocol(Protocol.HTTP_1_1).code(if (refused == null) 200 else 409).message("test")
                    .body((refused ?: reply).toResponseBody("application/json".toMediaType())).build()
            },
        )
    }

    @Test fun aMessageTakenBesideTheConversationIsNeitherDeliveredNorFailed() = runBlocking {
        val wire = Wire("""{"ok":true,"front_lane":"answer"}""")
        val service = wire.service(scope)
        assertEquals(MessageTransportResult.AnsweredBeside,
            service.send(MessageRequest(scope, session, "When is the dentist?", "m1", frontLane = true)))
        // No delivery is recorded for the composer's overlay, and no started session is read from the reply.
        assertNull(service.deliveries.value["m1"])
        assertTrue(wire.started.isEmpty())
    }

    @Test fun anOrdinaryBareReceiptStaysAnOrdinaryAcceptance() = runBlocking {
        val wire = Wire("""{"ok":true}""")
        assertEquals(MessageTransportResult.Accepted,
            wire.service(scope).send(MessageRequest(scope, session, "hello", "m1", frontLane = true)))
        assertEquals(1, wire.started.size)
    }

    @Test fun anyOtherFrontLaneValueIsAnOrdinaryAcceptance() = runBlocking {
        // Only the exact "answer" says the message was taken; a value this app does not know is an ordinary reply.
        for (value in listOf("\"lead\"", "\"\"", "true", "{\"said\":\"hello\"}")) {
            val wire = Wire("""{"ok":true,"front_lane":$value}""")
            assertEquals(value, MessageTransportResult.Accepted,
                wire.service(scope).send(MessageRequest(scope, session, "hello", "m1", frontLane = true)))
            assertEquals(value, 1, wire.started.size)
        }
    }

    @Test fun theLaneIsDeclaredAndNamedOnlyForARequestThatAsks() = runBlocking {
        val wire = Wire("""{"ok":true}""")
        val service = wire.service(scope)
        service.send(MessageRequest(scope, session, "plain", "m1"))
        service.send(MessageRequest(scope, session, "second thought", "m2", frontLane = true, frontLaneFollows = "m1"))
        service.send(MessageRequest(scope, session, "book the dentist", "m3", frontLane = true, frontLaneBack = "m0", frontLaneBackPart = 1))

        assertEquals("agent_message_hold", wire.headers[0]["X-Persona-Features"])
        assertTrue(wire.bodies[0].keys.none { it.startsWith("front_lane") })

        assertEquals("agent_message_hold, front_lane", wire.headers[1]["X-Persona-Features"])
        assertEquals(JsonPrimitive("m1"), wire.bodies[1]["front_lane_follows"])
        assertFalse("front_lane_back" in wire.bodies[1])

        assertEquals(JsonPrimitive("m0"), wire.bodies[2]["front_lane_back"])
        assertEquals(JsonPrimitive(1), wire.bodies[2]["front_lane_back_part"])
        assertFalse("front_lane_follows" in wire.bodies[2])
    }

    @Test fun aRefusedMessageSentAgainUnderANewIdFollowsNone() = runBlocking {
        val wire = Wire("""{"ok":true}""", refusal = """{"error":"draft","code":"input_draft","delivered":"none","draft":"draft","clearable":"draft"}""")
        val service = wire.service(scope)
        assertTrue(service.send(MessageRequest(scope, session, "second thought", "m2", frontLane = true, frontLaneFollows = "m1"))
            is MessageTransportResult.HubError)
        assertEquals(DeliveryState.Sent, service.retryRefused("m2", clearDraft = true).state)

        assertEquals(JsonPrimitive("m1"), wire.bodies[0]["front_lane_follows"])
        assertFalse("front_lane_follows" in wire.bodies[1])
        // It still declares the lane: the front lane may answer it.
        assertEquals("agent_message_hold, front_lane", wire.headers[1]["X-Persona-Features"])
    }
}
