package persona.core.contracts

import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import kotlinx.serialization.json.putJsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** The front lane's feed receipt and grouping window (#52083), as the Web reads them (lib/front-lane.ts, message-send.ts). */
class FrontLaneTest {
    private fun notice(id: String = "n1", lane: JsonObject?, kind: String = "notice") = FeedItem(
        id = id, kind = kind,
        body = buildJsonObject {
            put("text", "You asked: when is the dentist? Friday at 10.")
            if (lane != null) put("front_lane", lane)
        },
    )

    private fun lead(state: String?, waits: String? = null, id: String = "lead-1", title: String = "Website") = buildJsonObject {
        put("client_msg_id", "m1")
        put("said", "Move the download button up")
        putJsonObject("lead") {
            put("id", id)
            put("title", title)
            if (state != null) put("state", state)
            if (waits != null) put("waits", waits)
        }
    }

    @Test fun readsAnAnswerGivenBesideTheConversation() {
        val receipt = notice(lane = buildJsonObject {
            put("client_msg_id", "m1")
            put("said", "When is the dentist?")
            put("answer", "Friday at 10.")
        }).frontLane
        assertEquals(FrontLaneReceipt("m1", null, "When is the dentist?", "Friday at 10.", null), receipt)
        assertFalse(receipt!!.canTakeBack)
    }

    @Test fun readsEveryLeadStateAndOffersTakeBackOnlyWhileWaiting() {
        val states = mapOf(
            "waiting" to FrontLaneLeadState.Waiting, "handed" to FrontLaneLeadState.Handed,
            "answered" to FrontLaneLeadState.Answered, "returned" to FrontLaneLeadState.Returned,
            "refused" to FrontLaneLeadState.Refused,
        )
        for ((wire, state) in states) {
            val receipt = notice(lane = lead(wire)).frontLane!!
            assertEquals(wire, FrontLaneLead("lead-1", "Website", state), receipt.lead)
            assertEquals(wire, state == FrontLaneLeadState.Waiting, receipt.canTakeBack)
            assertEquals("", receipt.answer)
        }
    }

    @Test fun whyItWaitsCountsOnlyWhileWaiting() {
        assertEquals(FrontLaneWait.Busy, notice(lane = lead("waiting", "busy")).frontLane!!.lead!!.waits)
        assertEquals(FrontLaneWait.Offline, notice(lane = lead("waiting", "offline")).frontLane!!.lead!!.waits)
        assertNull(notice(lane = lead("waiting", "asleep")).frontLane!!.lead!!.waits)
        assertNull(notice(lane = lead("waiting")).frontLane!!.lead!!.waits)
        assertNull(notice(lane = lead("handed", "busy")).frontLane!!.lead!!.waits)
    }

    @Test fun anUnknownOrForgottenLeadStateStillNamesTheLeadAndOffersNoTakeBack() {
        for (state in listOf("escalated", "", null)) {
            val receipt = notice(lane = lead(state, "busy")).frontLane!!
            assertEquals(FrontLaneLead("lead-1", "Website", null, null), receipt.lead)
            assertFalse(receipt.canTakeBack)
        }
    }

    @Test fun partIsSetOnlyForOneOfTwoRequests() {
        fun part(value: JsonPrimitive?) = notice(lane = buildJsonObject {
            put("client_msg_id", "m1")
            put("said", "book the dentist for Friday")
            put("answer", "Booked.")
            if (value != null) put("part", value)
        }).frontLane!!.part
        assertNull(part(null))
        assertNull(part(JsonPrimitive(0)))
        assertNull(part(JsonNull))
        assertNull(part(JsonPrimitive("1")))
        assertEquals(1, part(JsonPrimitive(1)))
    }

    @Test fun anOlderHubsNoticeAndEveryOtherItemCarryNothing() {
        assertNull(notice(lane = null).frontLane)
        assertNull(FeedItem(id = "n0", kind = "notice", body = null).frontLane)
        assertNull(FeedItem(id = "n0", kind = "notice", body = JsonPrimitive("text")).frontLane)
        assertNull(notice(lane = lead("waiting"), kind = "routed").frontLane)
        // Neither an answer nor a lead, a lead without an id, and a message without its id or words: nothing to draw.
        assertNull(notice(lane = buildJsonObject { put("client_msg_id", "m1"); put("said", "hello") }).frontLane)
        assertNull(notice(lane = buildJsonObject { put("client_msg_id", "m1"); put("said", "hello"); put("answer", "") }).frontLane)
        assertNull(notice(lane = lead("waiting", id = "")).frontLane)
        assertNull(notice(lane = buildJsonObject { put("said", "hello"); put("answer", "Hi.") }).frontLane)
        assertNull(notice(lane = buildJsonObject { put("client_msg_id", "m1"); put("answer", "Hi.") }).frontLane)
        assertNull(notice(lane = buildJsonObject { put("client_msg_id", 7); put("said", "hello"); put("answer", "Hi.") }).frontLane)
    }

    @Test fun theFeedHasAMessageWholeOnlyWithoutAPart() {
        val whole = notice("n1", buildJsonObject { put("client_msg_id", "m1"); put("said", "a"); put("answer", "b") })
        val second = notice("n2", buildJsonObject { put("client_msg_id", "m2"); put("said", "a"); put("answer", "b"); put("part", 1) })
        val handed = notice("n3", lead("handed").let { JsonObject(it + ("client_msg_id" to JsonPrimitive("m3"))) })
        val plain = notice("n4", null)
        assertEquals(setOf("m1", "m3"), frontLaneAnsweredIds(listOf(whole, second, handed, plain)))
        assertTrue(frontLaneAnsweredIds(emptyList()).isEmpty())
    }

    @Test fun aMessageFollowsTheOneSentJustBeforeItInTheSameConversation() {
        val grouping = FrontLaneGrouping()
        assertNull(grouping.sentAfter("mac/main", "m1", 10_000))
        assertEquals("m1", grouping.sentAfter("mac/main", "m2", 11_999))
        // Each message is compared with the one before it, so a third one follows the second.
        assertEquals("m2", grouping.sentAfter("mac/main", "m3", 13_000))
    }

    @Test fun theWindowIsTwoSecondsAndNeverCrossesConversations() {
        val grouping = FrontLaneGrouping()
        assertNull(grouping.sentAfter("mac/main", "m1", 10_000))
        assertNull(grouping.sentAfter("mac/main", "m2", 12_000))
        assertNull(grouping.sentAfter("mac/direction", "m3", 12_001))
        assertNull(grouping.sentAfter("other-mac/main", "m4", 12_002))
        assertEquals("m2", grouping.sentAfter("mac/main", "m5", 12_500))
    }

    @Test fun aMessageNeverFollowsItselfOrAClockThatWentBack() {
        val grouping = FrontLaneGrouping()
        assertNull(grouping.sentAfter("mac/main", "m1", 10_000))
        assertNull(grouping.sentAfter("mac/main", "m1", 10_100))
        assertNull(grouping.sentAfter("mac/main", "m2", 9_000))
        grouping.clear()
        assertNull(grouping.sentAfter("mac/main", "m3", 9_100))
    }

    @Test fun anotherAccountOrHubHasItsOwnWindow() {
        val here = FrontLaneGrouping()
        val there = FrontLaneGrouping()
        assertNull(here.sentAfter("mac/main", "m1", 10_000))
        assertNull(there.sentAfter("mac/main", "m2", 10_500))
    }

    @Test fun aMessageThatWasNeverWrittenIsNotFollowed() {
        val grouping = FrontLaneGrouping()
        assertNull(grouping.sentAfter("mac/main", "m1", 10_000))
        assertEquals("m1", grouping.sentAfter("mac/main", "m2", 10_500))
        grouping.forget("mac/main", "m2")
        // The next one follows the message before the one that failed to be written.
        assertEquals("m1", grouping.sentAfter("mac/main", "m3", 11_000))
        // Forgetting a message that is not the last one changes nothing.
        grouping.forget("mac/main", "m1")
        assertEquals("m3", grouping.sentAfter("mac/main", "m4", 11_500))
        // The only message of a conversation, never written: the next one follows none.
        assertNull(grouping.sentAfter("mac/other", "o1", 11_500))
        grouping.forget("mac/other", "o1")
        assertNull(grouping.sentAfter("mac/other", "o2", 11_600))
    }
}
