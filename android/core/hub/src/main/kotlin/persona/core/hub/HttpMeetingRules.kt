package persona.core.hub

import kotlinx.serialization.KSerializer
import kotlinx.serialization.SerializationException
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.MeetingRulesSettings
import persona.core.contracts.generated.MeetingBookingID
import persona.core.contracts.generated.MeetingBookings
import persona.core.contracts.generated.MeetingRuleSet
import persona.core.contracts.generated.MeetingRuleSets
import persona.core.contracts.generated.MeetingsErrorCode
import persona.core.contracts.generated.MeetingsUpcoming

/**
 * The owner's auto-join rules over the pairing's connection (docs/protocol/protocol.md "Auto-join rules"). The hub may
 * ask the meeting provider before it answers, so these calls wait as long as the other meeting calls do.
 */
class HttpMeetingRules internal constructor(
    private val request: suspend (path: String, method: String, body: RequestBody?, readTimeoutSeconds: Long?) -> Response,
) : MeetingRulesSettings {
    /** [connection] is asked for each call: the hub selected then. */
    constructor(connection: () -> OkHttpHubConnection) : this({ path, method, body, timeout ->
        connection().request(path, method, body, readTimeoutSeconds = timeout)
    })

    override suspend fun rules(): MeetingRuleSets? = try {
        decode(call(path("rules"), "GET"), MeetingRuleSets.serializer())
    } catch (failure: HubFailure) {
        if (failure.status == 404 || failure.code in NothingHere) null else throw failure
    }

    override suspend fun setRules(set: MeetingRuleSet): MeetingRuleSet =
        decode(call(path("rules"), "PUT", JsonCodec.encodeToString(MeetingRuleSet.serializer(), set)), MeetingRuleSet.serializer())

    override suspend fun bookings(): MeetingBookings = decode(call(path("bookings"), "GET"), MeetingBookings.serializer())

    // OkHttp sends no POST without a body: an empty object skips the booking's next meeting.
    override suspend fun skip(id: MeetingBookingID) { call(path("bookings", id.raw, "skip"), "POST", "{}") }

    override suspend fun calendars(): MeetingsUpcoming = decode(call(path("upcoming") + "?days=1", "GET"), MeetingsUpcoming.serializer())

    private fun <T> decode(body: String, serializer: KSerializer<T>): T = try { JsonCodec.decodeFromString(serializer, body) }
    catch (error: SerializationException) { throw HubFailure(HubError.Protocol, cause = error) }
    catch (error: IllegalArgumentException) { throw HubFailure(HubError.Protocol, cause = error) }

    // The pairing's connection throws a HubFailure for a status that is not 2xx; a bare request returns it.
    private suspend fun call(path: String, method: String, body: String? = null): String =
        request(path, method, body?.toRequestBody(json), LARK_MEETING_TIMEOUT_SECONDS).use { response ->
            if (!response.isSuccessful) throw HubFailure.from(response)
            response.body?.string().orEmpty()
        }

    private fun path(vararg segments: String): String =
        HttpUrl.Builder().scheme("https").host("example.com").addPathSegments("api/v1/meetings")
            .apply { segments.forEach(::addPathSegment) }.build().encodedPath

    private companion object {
        val json = "application/json; charset=utf-8".toMediaType()
        val NothingHere = setOf(MeetingsErrorCode.MeetingsOff.raw, MeetingsErrorCode.Forbidden.raw)
    }
}
