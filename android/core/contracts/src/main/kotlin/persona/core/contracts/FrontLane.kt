package persona.core.contracts

import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull

// The front lane (#52083, docs/assistant/assistant.md "Front lane"; web lib/front-lane.ts): a message to a busy main
// conversation that Persona answered beside it, or handed to a direction's lead. The message is not in the transcript.
// The conversation's feed has it, with what became of it, in one `notice` whose body carries `front_lane`.

/** How a message handed to a lead stands, as the feed item is read. */
enum class FrontLaneLeadState(val wire: String) {
    /** The lead did not take it yet: it can still go to the main conversation instead. */
    Waiting("waiting"),
    Handed("handed"),
    Answered("answered"),
    /** The owner gave it to the main conversation instead: the message itself is further down. */
    Returned("returned"),
    /** The lead cannot take it, and the main conversation has the words. */
    Refused("refused"),
}

/** Why a [FrontLaneLeadState.Waiting] message waits. */
enum class FrontLaneWait(val wire: String) { Busy("busy"), Offline("offline") }

data class FrontLaneLead(
    val id: String,
    val title: String,
    /** Null when the hub no longer knows, or names a state this app does not: the line then only says who has it. */
    val state: FrontLaneLeadState? = null,
    /** Only while [state] is [FrontLaneLeadState.Waiting]. */
    val waits: FrontLaneWait? = null,
)

data class FrontLaneReceipt(
    val clientMessageId: String,
    /**
     * Set when the message held two requests and something else has the first: [said] is then one of them, and the
     * message itself goes on with the rest.
     */
    val part: Int? = null,
    val said: String,
    val answer: String = "",
    val lead: FrontLaneLead? = null,
) {
    /** The owner can still send it to the main conversation instead. */
    val canTakeBack: Boolean get() = lead?.state == FrontLaneLeadState.Waiting
}

private fun JsonObject.text(name: String): String? = (this[name] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull

private fun frontLaneLead(value: JsonElement?): FrontLaneLead? {
    val lead = value as? JsonObject ?: return null
    val id = lead.text("id")?.takeIf(String::isNotEmpty) ?: return null
    val title = lead.text("title") ?: return null
    val state = lead.text("state")?.let { wire -> FrontLaneLeadState.entries.firstOrNull { it.wire == wire } }
    val waits = if (state == FrontLaneLeadState.Waiting) {
        lead.text("waits")?.let { wire -> FrontLaneWait.entries.firstOrNull { it.wire == wire } }
    } else null
    return FrontLaneLead(id, title, state, waits)
}

/**
 * The message a feed item of [kind] carries in [body], and its answer or the lead it went to; null for any other item,
 * for an older hub's notice, and for one with neither an answer nor a lead.
 */
fun frontLaneReceipt(kind: String, body: JsonElement?): FrontLaneReceipt? {
    if (kind != "notice") return null
    val lane = (body as? JsonObject)?.get("front_lane") as? JsonObject ?: return null
    val id = lane.text("client_msg_id") ?: return null
    val said = lane.text("said") ?: return null
    val lead = frontLaneLead(lane["lead"])
    val answer = lane.text("answer").orEmpty()
    if (answer.isEmpty() && lead == null) return null
    val part = (lane["part"] as? JsonPrimitive)?.takeUnless { it.isString }?.intOrNull?.takeIf { it > 0 }
    return FrontLaneReceipt(id, part, said, answer, lead)
}

/** [frontLaneReceipt] of this feed item. */
val FeedItem.frontLane: FrontLaneReceipt? get() = frontLaneReceipt(kind, body)

/**
 * The ids of sent messages the feed has whole, answered beside the conversation or handed on: their outgoing copies go,
 * also when the app never heard how their send ended. A receipt for one part leaves the message itself on its way.
 */
fun frontLaneAnsweredIds(feed: List<FeedItem>): Set<String> =
    feed.mapNotNullTo(linkedSetOf()) { item -> item.frontLane?.takeIf { it.part == null }?.clientMessageId }

/**
 * Messages typed this close together are one thought (#52083): the manager gives them to one taker, and since it only
 * sees when a message arrives, the app names the message each one was typed right after. Only messages typed in the
 * open main conversation's composer are noted. One instance belongs to one account on one hub; a conversation never
 * follows another's message.
 */
class FrontLaneGrouping(private val windowMillis: Long = WindowMillis) {
    private class Last(val id: String, val at: Long, val before: Last?)
    private val latest = LinkedHashMap<String, Last>()

    /**
     * Notes that message [id] was written in [conversation] at [at] (epoch millis) and returns the id of the message it
     * was typed right after, if any. The caller stores the answer with the message: a new try is not noted again.
     */
    @Synchronized fun sentAfter(conversation: String, id: String, at: Long): String? {
        val last = latest[conversation]
        if (last == null && latest.size >= Limit) latest.remove(latest.keys.first())
        // One step back is kept, for a message that is never written ([forget]).
        latest[conversation] = Last(id, at, last?.let { Last(it.id, it.at, null) })
        return last?.takeIf { it.id != id && at >= it.at && at - it.at < windowMillis }?.id
    }

    /** Message [id] was not written after all: the conversation's next message follows the one before it. */
    @Synchronized fun forget(conversation: String, id: String) {
        val last = latest[conversation]?.takeIf { it.id == id } ?: return
        val before = last.before
        if (before == null) latest.remove(conversation) else latest[conversation] = before
    }

    @Synchronized fun clear() = latest.clear()

    companion object {
        const val WindowMillis = 2_000L
        private const val Limit = 50
    }
}
