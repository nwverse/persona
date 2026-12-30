package persona.core.domain.tasks

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import persona.core.contracts.AssistantTaskCard
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.TaskPlan
import persona.core.contracts.api.FeedTail
import persona.core.contracts.generated.ConversationTray
import java.time.Instant

/** What a card costs the feed's text budget: about its JSON's length, counted without writing that JSON out. */
internal fun feedTextChars(item: FeedItem): Long = 64L + (item.ref?.length ?: 0) + jsonChars(item.body)

private fun jsonChars(element: JsonElement?): Long = when (element) {
    null -> 0L
    is JsonPrimitive -> element.content.length + if (element.isString) 2L else 0L
    is JsonArray -> {
        var chars = 2L
        for (value in element) chars += 1L + jsonChars(value)
        chars
    }
    is JsonObject -> {
        var chars = 2L
        for ((key, value) in element) chars += key.length + 4L + jsonChars(value)
        chars
    }
}

/** Takes the oldest settled plans out until [limit] are left: open ones and those with deferred tasks still wait for the user. */
internal fun boundPlans(plans: LinkedHashMap<String, TaskPlan>, limit: Int) {
    if (plans.size <= limit) return
    val each = plans.values.iterator()
    while (plans.size > limit && each.hasNext()) {
        val plan = each.next()
        if (!plan.isPendingStart && (plan.state == "started" || plan.state == "dismissed")) each.remove()
    }
}

/** Puts [cards] among [held] by id; one older than the copy held changes nothing. */
internal fun mergeTaskCards(held: MutableMap<String, AssistantTaskCard>, cards: List<AssistantTaskCard>) {
    for (card in cards) {
        val old = held[card.id]
        val previousAt = AssistantLines.time(old?.updatedAt)
        val updatedAt = AssistantLines.time(card.updatedAt)
        if (old == null || previousAt == null || (updatedAt != null && !updatedAt.isBefore(previousAt))) held[card.id] = card
    }
}

/**
 * One feed read, added up page by page. The hub pages oldest first, and a busy conversation's whole feed is many times what
 * a small heap can hold, so only the newest cards within [maxChars] stay while the pages go by, besides those that [stays] names:
 * the ones that still wait for something, and those held already.
 */
internal class FeedPages(
    private val maxChars: Long,
    private val maxPlans: Int,
    private val stays: (FeedItem, TaskPlan?) -> Boolean,
) {
    private val older = ArrayList<FeedItem>()
    private val newest = ArrayDeque<FeedItem>()
    private var chars = 0L

    /** The time of the last card let go of: the read holds every card after it. Null: every card of its range. */
    var cut: Instant? = null
        private set
    val plans = LinkedHashMap<String, TaskPlan>()
    var taskCards: LinkedHashMap<String, AssistantTaskCard>? = null
        private set
    val views = LinkedHashMap<String, JsonElement>()
    val viewActions = LinkedHashMap<String, JsonElement>()
    val viewBlocks = LinkedHashSet<String>()
    var tray: ConversationTray? = null
        private set

    /** The cards held, once each; the newest copy of one that came twice. */
    val items: List<FeedItem>
        get() {
            val byId = LinkedHashMap<String, FeedItem>(older.size + newest.size)
            for (item in older) byId[item.id] = item
            for (item in newest) byId[item.id] = item
            return byId.values.toList()
        }

    fun add(page: FeedResponse) {
        addSnapshot(page)
        for (item in page.items) {
            newest.addLast(item)
            chars += feedTextChars(item)
        }
        while (chars > maxChars && newest.size > 1) {
            val oldest = newest.removeFirst()
            chars -= feedTextChars(oldest)
            if (stays(oldest, plans[oldest.ref])) older += oldest
            else AssistantLines.time(oldest.at)?.let { at -> if (cut?.isBefore(at) != false) cut = at }
        }
    }

    /** The latest cards and the open ones, read before the pages of what came after them. */
    fun add(tail: FeedTail) {
        addSnapshot(tail.page)
        older += tail.page.pendingItems
        older += tail.page.items
    }

    private fun addSnapshot(page: FeedResponse) {
        for ((id, plan) in page.plans) {
            plans.remove(id)
            plans[id] = plan
        }
        boundPlans(plans, maxPlans)
        page.taskCards?.let { cards -> mergeTaskCards(taskCards ?: LinkedHashMap<String, AssistantTaskCard>().also { taskCards = it }, cards) }
        views += page.views
        viewActions += page.viewActions
        viewBlocks += page.viewBlocks
        page.tray?.let { if (newerTray(tray, it)) tray = it }
    }
}
