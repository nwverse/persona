package persona.core.hub

import java.io.File
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.mockwebserver.MockResponse
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.RequestManager
import persona.core.contracts.generated.MeetingBookingID
import persona.core.contracts.generated.MeetingBookingSource
import persona.core.contracts.generated.MeetingCalendarAccess
import persona.core.contracts.generated.MeetingRuleKind
import persona.core.contracts.generated.MeetingRuleSet
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer

class HttpMeetingRulesTest {
    private val timeouts = mutableListOf<Long?>()

    private fun withHub(block: suspend (MockWebServer, HttpMeetingRules) -> Unit) = runBlocking {
        MockWebServer().use { server ->
            val http = OkHttpClient()
            block(server, HttpMeetingRules { path, method, body, timeout ->
                timeouts += timeout
                http.newCall(Request.Builder().url(server.url(path)).method(method, body).apply {
                    currentCoroutineContext()[RequestManager]?.id?.let { header("X-Persona-Manager", it) }
                }.build()).execute()
            })
        }
    }

    /** A value of the fixtures every client and the hub share. */
    private fun fixture(name: String): JsonElement =
        Json.parseToJsonElement(File(System.getProperty("persona.repo.root"), "spec/fixtures/meetings/values.json").readText())
            .jsonObject["cases"]!!.jsonArray.map { it.jsonObject }.first { it["name"]!!.jsonPrimitive.content == name }
            .getValue("expected").jsonObject.getValue("value")

    private fun refusal(status: Int, code: String) =
        MockResponse().setResponseCode(status).setBody("""{"error":"The hub's words","code":"$code"}""")

    @Test fun readsTheRulesOfEveryProvider() = withHub { server, api ->
        server.enqueue(MockResponse().setBody(fixture("rules").toString()))
        val set = api.rules()!!.sets.single()
        assertEquals("feishu", set.provider.raw)
        assertEquals(listOf(MeetingRuleKind.Organizer, MeetingRuleKind.Title, MeetingRuleKind.Accepted), set.rules.map { it.kind })
        assertEquals(listOf("review", "weekly sync"), set.rules[1].keywords)
        assertEquals(listOf("1:1"), set.excludeKeywords)
        val request = server.takeRequest()
        assertEquals("GET /api/v1/meetings/rules", "${request.method} ${request.path}")
        assertEquals(listOf<Long?>(LARK_MEETING_TIMEOUT_SECONDS), timeouts)
    }

    @Test fun anOlderHubOrOneThatJoinsNoMeetingsHasNoRules() = withHub { server, api ->
        for (answer in listOf(MockResponse().setResponseCode(404).setBody("404 page not found"), refusal(404, "not_found"),
            refusal(409, "meetings_off"), refusal(403, "forbidden"))) {
            server.enqueue(answer)
            assertNull(api.rules())
        }
    }

    @Test fun anyOtherFailedReadIsAFailureNeverAnEmptyList() = withHub { server, api ->
        for (answer in listOf(refusal(503, "unavailable"), refusal(500, "internal"), refusal(409, "booking_changed"),
            MockResponse().setBody("<html>Sign in</html>"), MockResponse().setBody("[]"))) {
            server.enqueue(answer)
            try { api.rules(); fail("expected a failure") } catch (_: HubFailure) { }
        }
    }

    @Test fun sendsTheWholeSetAndAnswersWhatTheHubKept() = withHub { server, api ->
        server.enqueue(MockResponse().setBody(fixture("rules").jsonObject.getValue("sets").jsonArray.single().toString()))
        val kept = api.setRules(JsonCodec.decodeFromJsonElement(MeetingRuleSet.serializer(), fixture("rules_set")))
        assertEquals(listOf("review", "weekly sync"), kept.rules[1].keywords)
        val request = server.takeRequest()
        assertEquals("PUT /api/v1/meetings/rules", "${request.method} ${request.path}")
        assertEquals(fixture("rules_set"), Json.parseToJsonElement(request.body.readUtf8()))
    }

    @Test fun aRefusedSetCarriesTheHubsWords() = withHub { server, api ->
        server.enqueue(refusal(400, "invalid_request"))
        try { api.setRules(MeetingRuleSet()); fail("expected a refusal") } catch (failure: HubFailure) {
            assertEquals("The hub's words", failure.message)
            assertEquals("invalid_request", failure.code)
        }
        // Joining turned off meanwhile is a refused change, not a hub without rules.
        server.enqueue(refusal(409, "meetings_off"))
        try { api.setRules(MeetingRuleSet()); fail("expected a refusal") } catch (failure: HubFailure) { assertEquals("meetings_off", failure.code) }
    }

    @Test fun listsBookingsSkipsOneAndReadsTheCalendars() = withHub { server, api ->
        server.enqueue(MockResponse().setBody("""{"bookings":[${fixture("booking_by_rule")}]}"""))
        val booking = api.bookings().bookings.single()
        assertEquals(MeetingBookingSource.Rule, booking.source)
        assertEquals(MeetingRuleKind.Organizer, booking.rule)
        assertEquals("/api/v1/meetings/bookings", server.takeRequest().path)

        server.enqueue(MockResponse().setBody(fixture("booking_by_rule").toString()))
        api.skip(MeetingBookingID("b/rule 1"))
        val skip = server.takeRequest()
        // The id is one path segment whatever it holds.
        assertEquals("POST /api/v1/meetings/bookings/b%2Frule%201/skip", "${skip.method} ${skip.path}")
        assertEquals("{}", skip.body.readUtf8())

        server.enqueue(MockResponse().setBody("""{"providers":[{"provider":"feishu","calendar":"needs_grant"}],"events":[],"until":""}"""))
        assertEquals(MeetingCalendarAccess.NeedsGrant, api.calendars().providers.single().calendar)
        assertEquals("/api/v1/meetings/upcoming?days=1", server.takeRequest().path)
        assertTrue(timeouts.all { it == LARK_MEETING_TIMEOUT_SECONDS })
    }

    @Test fun eachCallNamesTheAssistantItIsFor() = withHub { server, api ->
        server.enqueue(MockResponse().setBody("""{"bookings":[]}"""))
        withContext(RequestManager("m-2")) { api.bookings() }
        assertEquals("m-2", server.takeRequest().getHeader("X-Persona-Manager"))
    }
}
