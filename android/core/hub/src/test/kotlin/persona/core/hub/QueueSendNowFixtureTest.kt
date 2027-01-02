package persona.core.hub

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.junit.runners.Parameterized
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.domain.FixtureReader
import persona.core.domain.models.keepingDetails

/**
 * Send now names the queue on screen (spec/fixtures/queue-send-now): the rows as the session list keeps them, and the
 * request made with the last one. What the screens offer is `QueueSendNowOfferTest` in feature:chat.
 */
@RunWith(Parameterized::class)
class QueueSendNowFixtureTest(private val name: String, private val fixture: FixtureReader.Case) {
    @Test fun asksForTheQueueOnScreen() = runBlocking {
        val expected = fixture.value.getValue("expected").jsonObject
        val shown = fixture.value.getValue("input").jsonObject.getValue("rows").jsonArray.map { JsonCodec.decodeFromJsonElement<Session>(it) }
            .reduce { held, row -> row.keepingDetails(held) }
        assertEquals(name, expected.getValue("shows").jsonArray.map { it.jsonPrimitive.content }, shown.queued)
        assertEquals(name, !expected.getValue("offered").jsonPrimitive.boolean, shown.capabilities?.queueUnverified == true)
        val request = expected["request"] ?: return@runBlocking
        MockWebServer().use { server ->
            val http = OkHttpClient()
            val actions = HttpChatActions({ path, method, body ->
                http.newCall(Request.Builder().url(server.url(path)).method(method, body).build()).execute()
            }) { _, _, _ -> error("send-now waits for the node: the slow client") }
            server.enqueue(MockResponse().setBody("""{"sent":true}"""))
            actions.sendQueuedNow(shown)
            val sent = server.takeRequest()
            assertEquals(name, "/api/v1/sessions/m1/s1/queue/send-now", sent.path)
            val body = sent.body.readUtf8()
            if (request == JsonNull) assertEquals(name, "", body)
            else assertEquals(name, request, JsonCodec.parseToJsonElement(body))
        }
    }

    companion object {
        @JvmStatic @Parameterized.Parameters(name = "{0}")
        fun cases(): List<Array<Any>> = FixtureReader.read("queue-send-now").map {
            arrayOf(it.value.getValue("name").jsonPrimitive.content, it)
        }
    }
}
