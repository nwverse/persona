package persona.core.contracts

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.MEETINGS_JOIN_FEATURE
import persona.core.contracts.generated.MeetingBooking
import persona.core.contracts.generated.MeetingBookingRequest
import persona.core.contracts.generated.MeetingBookingRepeat
import persona.core.contracts.generated.MeetingBookingSkip
import persona.core.contracts.generated.MeetingBookings
import persona.core.contracts.generated.MeetingCalendarGrant
import persona.core.contracts.generated.MeetingCalendarGrantRequest
import persona.core.contracts.generated.MeetingCalendarAccess
import persona.core.contracts.generated.MeetingJoin
import persona.core.contracts.generated.MeetingJoinRequest
import persona.core.contracts.generated.MeetingJoinState
import persona.core.contracts.generated.MeetingRuleKind
import persona.core.contracts.generated.MeetingRuleSet
import persona.core.contracts.generated.MeetingRuleSets
import persona.core.contracts.generated.MeetingsError
import persona.core.contracts.generated.MeetingsErrorCode
import persona.core.contracts.generated.MeetingsUpcoming
import java.io.File

class MeetingsWireTest {

    @Test fun meetingsFeatureConstantMatchesProtocol() {
        assertEquals("meetings_join", MEETINGS_JOIN_FEATURE)
    }

    @Test fun sharedSpecFixturesDecodeAndRoundTrip() {
        val root = File(System.getProperty("persona.repo.root"))
        val fixture = File(root, "spec/fixtures/meetings/values.json")
        assertTrue("Expected fixture at ${fixture.path}", fixture.exists())
        val cases = Json.parseToJsonElement(fixture.readText()).jsonObject["cases"]!!.jsonArray
        assertTrue(cases.isNotEmpty())

        val seen = mutableSetOf<String>()
        for (element in cases) {
            val obj = element.jsonObject
            val name = obj["name"]!!.jsonPrimitive.content
            val expected = obj["expected"]!!.jsonObject
            val definition = expected["definition"]!!.jsonPrimitive.content
            val valueJson = expected["value"]!!.toString()
            seen += name

            when (definition) {
                "MeetingsUpcoming" -> roundTrip(MeetingsUpcoming.serializer(), valueJson) { decoded ->
                    assertFalse("Fixture $name providers must be known", decoded.providers.all {
                        it.calendar is MeetingCalendarAccess.Unknown
                    })
                    decoded.events.forEach { event ->
                        assertTrue(event.eventId.raw.isNotBlank())
                    }
                }
                "MeetingCalendarGrantRequest" ->
                    roundTrip(MeetingCalendarGrantRequest.serializer(), valueJson)
                "MeetingCalendarGrant" ->
                    roundTrip(MeetingCalendarGrant.serializer(), valueJson)
                "MeetingJoinRequest" ->
                    roundTrip(MeetingJoinRequest.serializer(), valueJson)
                "MeetingJoin" -> roundTrip(MeetingJoin.serializer(), valueJson) { decoded ->
                    assertFalse("Fixture $name join state must be known", decoded.state is MeetingJoinState.Unknown)
                }
                "MeetingBookingRequest" -> roundTrip(MeetingBookingRequest.serializer(), valueJson) { decoded ->
                    decoded.repeat?.let { assertFalse(it is MeetingBookingRepeat.Unknown) }
                }
                "MeetingBooking" -> roundTrip(MeetingBooking.serializer(), valueJson)
                "MeetingBookings" -> roundTrip(MeetingBookings.serializer(), valueJson)
                "MeetingBookingSkip" -> roundTrip(MeetingBookingSkip.serializer(), valueJson)
                "MeetingRuleSets" -> roundTrip(MeetingRuleSets.serializer(), valueJson)
                "MeetingRuleSet" -> roundTrip(MeetingRuleSet.serializer(), valueJson)
                "MeetingsError" -> roundTrip(MeetingsError.serializer(), valueJson) { decoded ->
                    assertFalse("Fixture $name error code must be known", decoded.code is MeetingsErrorCode.Unknown)
                    assertTrue(decoded.error.isNotBlank())
                }
                else -> throw AssertionError("Unexpected definition $definition in fixture $name")
            }
        }

        assertTrue(seen.containsAll(
            listOf(
                "upcoming",
                "upcoming_needs_grant",
                "book_series",
                "book_typed",
                "booking_series",
                "booking_handed_over",
                "bookings",
                "skip_next",
                "booking_by_rule",
                "rules",
                "rules_set",
                "join_pasted",
                "join_waiting",
                "join_joined",
                "join_failed_passcode",
                "grant",
                "grant_with_redirect",
                "grant_link",
                "refused_off",
            ),
        ))
    }

    private fun <T> roundTrip(
        serializer: kotlinx.serialization.KSerializer<T>,
        valueJson: String,
        check: (T) -> Unit = {},
    ) {
        val decoded = JsonCodec.decodeFromString(serializer, valueJson)
        check(decoded)
        val reencoded = JsonCodec.encodeToString(serializer, decoded)
        assertEquals(decoded, JsonCodec.decodeFromString(serializer, reencoded))
    }

    @Test fun aRuleSetKeepsWhatIsTurnedOffAndTheKindsOnlyTheHubKnows() {
        val set = JsonCodec.decodeFromString(
            MeetingRuleSet.serializer(),
            """{"provider":"feishu","rules":[{"kind":"organizer","on":true},{"kind":"room_v2","on":true}],"include_private":true}""",
        )
        assertEquals(MeetingRuleKind.Unknown("room_v2"), set.rules[1].kind)
        // The set is sent whole: an explicit false must reach the hub, and a kind this app cannot name goes back as it came.
        val sent = Json.parseToJsonElement(JsonCodec.encodeToString(MeetingRuleSet.serializer(),
            set.copy(rules = set.rules.map { if (it.kind == MeetingRuleKind.Organizer) it.copy(on = false) else it }, includePrivate = false)))
        assertEquals(Json.parseToJsonElement(
            """{"provider":"feishu","rules":[{"kind":"organizer","on":false},{"kind":"room_v2","on":true}],"include_private":false}"""), sent)
    }

    @Test fun unknownFutureEnumValuesDecodeSafelyAndPreserveRawWireValue() {
        val join = JsonCodec.decodeFromString(
            MeetingJoin.serializer(),
            """{"provider":"feishu","state":"parked_v2","action":"future_action","message":"Custom","retryable":true}""",
        )
        assertEquals(MeetingJoinState.Unknown("parked_v2"), join.state)
        assertEquals(persona.core.contracts.generated.MeetingJoinAction.Unknown("future_action"), join.action)
        assertEquals("Custom", join.message)
        assertTrue(join.retryable == true)

        val error = JsonCodec.decodeFromString(
            MeetingsError.serializer(),
            """{"error":"Wait a moment","code":"future_code"}""",
        )
        assertEquals(MeetingsErrorCode.Unknown("future_code"), error.code)
        assertEquals("Wait a moment", error.error)

        val upcoming = JsonCodec.decodeFromString(
            MeetingsUpcoming.serializer(),
            """{"providers":[{"provider":"feishu","calendar":"future_access"}],"events":[],"until":"2026-12-29T08:00:00Z"}""",
        )
        assertEquals(MeetingCalendarAccess.Unknown("future_access"), upcoming.providers.single().calendar)

        val reencoded = Json.parseToJsonElement(
            JsonCodec.encodeToString(MeetingsError.serializer(), error),
        ) as JsonObject
        assertEquals("future_code", reencoded["code"]!!.jsonPrimitive.content)
    }
}
