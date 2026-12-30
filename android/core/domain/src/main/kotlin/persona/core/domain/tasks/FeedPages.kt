package persona.core.domain.tasks

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import persona.core.contracts.AssistantTaskCard
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.TaskPlan
import persona.core.contracts.generated.ConversationTray
import java.time.Instant
import java.util.TreeMap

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

private val taskCardKinds = setOf("task", "receipt", "report", "review", "start_remedy", "unknown")

/**
 * What still waits for the user or for a running task, by what was known when it was put together. [pending]: the cards
 * the hub named as open. The to-dos may not be read yet ([tasksKnown]), or not since a task was made: a card of a task
 * not known to run may still wait ([mayWait]).
 */
internal class OpenWork(
    private val tasksKnown: Boolean,
    private val open: Set<String>,
    private val closed: Set<String>,
    private val pending: Set<String>,
    private val planOf: (String) -> TaskPlan?,
) {
    fun holds(item: FeedItem, plan: TaskPlan? = null): Boolean {
        val named = item.id in pending
        return when (item.kind) {
            "message" -> item.canSend
            "plan" -> (plan ?: item.ref?.let(planOf))?.isPendingStart ?: named
            in taskCardKinds -> item.ref in open || (named && !(tasksKnown && item.ref in closed))
            else -> named
        }
    }

    /** The task whose card [item] is, when it is not one known to run. */
    fun mayWait(item: FeedItem): String? = item.ref?.takeIf { item.kind in taskCardKinds && it !in open }
}

/** A time ordered log of what changed here, by an event or by the user: a read that began before has an older copy of it. */
internal class ChangeLog(private val limit: Int) {
    private val changed = LinkedHashMap<String, Long>()
    private val reading = ArrayList<Long>()
    private var now = 0L

    fun note(key: String) {
        changed.remove(key)
        changed[key] = ++now
        // What changed during a read stays until that read has ended.
        val before = reading.minOrNull() ?: now
        val each = changed.entries.iterator()
        while (changed.size > limit && each.hasNext() && each.next().value <= before) each.remove()
    }

    fun begin(): Long = now.also { reading += it }

    fun end(read: Long) { reading.remove(read) }

    fun changedSince(read: Long, key: String): Boolean = (changed[key] ?: 0L) > read
}

/**
 * One feed read, added up page by page. The hub pages oldest first, and a busy conversation's whole feed is many times
 * what a small heap can hold, so no more than [maxChars] stay while the pages go by: the oldest cards go first, and those
 * that [work] still holds open only when nothing else is left.
 *
 * Pages are added in the order they were read, the tail's first: of a card, a plan or a view that comes twice the later
 * copy counts. [held]: the ids of the cards the conversation has already. [until]: cards after this time are not wanted.
 * Without it the read reaches the feed's end, whose newest card always stays, however large.
 */
internal class FeedPages(
    private val maxChars: Long,
    private val maxPlans: Int,
    private val work: OpenWork,
    private val held: Set<String> = emptySet(),
    private val until: Instant? = null,
) {
    private class Place(val at: Instant, val id: String) : Comparable<Place> {
        override fun compareTo(other: Place): Int = at.compareTo(other.at).let { if (it != 0) it else id.compareTo(other.id) }
    }
    private class Card(val item: FeedItem, val chars: Long)

    private val ordinary = TreeMap<Place, Card>()
    /** Those that came up to be let go of and still wait for something. */
    private val waiting = TreeMap<Place, Card>()
    private val places = HashMap<String, Place>()

    /** What the cards held here cost. */
    var chars = 0L
        private set

    /** The time of the last card let go of: the read holds every card of its range after it. Null: every card. */
    var cut: Instant? = null
        private set
    /** Cards the conversation has whose newer copy was let go of: the copy it has no longer holds. */
    val outdated = HashSet<String>()
    /** The tasks of cards let go of as none of them was known to run. */
    val doubtfulTasks = HashSet<String>()
    /** The hub's time to read on from once every page is in: its first page's. */
    var watermark: String? = null
        private set
    val plans = LinkedHashMap<String, TaskPlan>()
    var taskCards: LinkedHashMap<String, AssistantTaskCard>? = null
        private set
    val views = LinkedHashMap<String, JsonElement>()
    val viewActions = LinkedHashMap<String, JsonElement>()
    val viewBlocks = LinkedHashSet<String>()
    var tray: ConversationTray? = null
        private set

    /** The cards held, once each, oldest first. */
    val items: List<FeedItem>
        get() = (ordinary.entries + waiting.entries).sortedBy { it.key }.map { it.value.item }

    fun add(page: FeedResponse) {
        page.plans.forEach { (id, plan) ->
            plans.remove(id)
            plans[id] = plan
        }
        boundPlans(plans, maxPlans)
        page.taskCards?.let { cards -> mergeTaskCards(taskCards ?: LinkedHashMap<String, AssistantTaskCard>().also { taskCards = it }, cards) }
        views += page.views
        viewActions += page.viewActions
        viewBlocks += page.viewBlocks
        page.tray?.let { if (newerTray(tray, it)) tray = it }
        page.watermark?.takeIf { it.isNotEmpty() }?.let { watermark = it }
        for (item in page.items) put(item)
        for (item in page.pendingItems) put(item)
        bound()
    }

    private fun put(item: FeedItem) {
        val place = Place(AssistantLines.time(item.at) ?: Instant.EPOCH, item.id)
        if (until != null && place.at > until) return
        places.put(item.id, place)?.let { old -> (ordinary.remove(old) ?: waiting.remove(old))?.let { chars -= it.chars } }
        val card = Card(item, feedTextChars(item))
        ordinary[place] = card
        chars += card.chars
        outdated.remove(item.id)
    }

    private fun bound() {
        while (chars > maxChars) {
            val newest = if (until == null) maxOf(ordinary.lastPlace(), waiting.lastPlace()) else null
            val next = ordinary.firstEntry()?.takeIf { it.key !== newest }
            if (next != null) {
                ordinary.remove(next.key)
                if (work.holds(next.value.item, plans[next.value.item.ref])) waiting[next.key] = next.value else letGo(next.key, next.value)
            } else {
                val oldest = waiting.firstEntry()?.takeIf { it.key !== newest } ?: return
                waiting.remove(oldest.key)
                letGo(oldest.key, oldest.value)
            }
        }
    }

    private fun TreeMap<Place, Card>.lastPlace(): Place = lastEntry()?.key ?: Place(Instant.MIN, "")

    private fun letGo(place: Place, card: Card) {
        places.remove(place.id)
        chars -= card.chars
        if (cut?.isBefore(place.at) != false) cut = place.at
        if (place.id in held) outdated += place.id
        work.mayWait(card.item)?.let(doubtfulTasks::add)
    }
}
