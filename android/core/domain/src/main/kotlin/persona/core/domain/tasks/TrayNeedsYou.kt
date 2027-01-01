package persona.core.domain.tasks

import persona.core.contracts.FeedItem
import persona.core.contracts.GroupKeys
import persona.core.contracts.Interaction
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.core.contracts.api.AssistantInboxDraft
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.sort.AgentSession

/** A message waiting for Send in a conversation's Needs you: an Inbox reply draft, or a message card of its feed. */
sealed interface TrayDraft {
    val id: String
    val title: String
    val text: String
    /** Every tray Send is outward; the full body is confirmed in a dialog or shown on the card before sending. */
    val requiresFullBodyConfirmation: Boolean get() = true
    data class Inbox(val draft: AssistantInboxDraft) : TrayDraft {
        override val id get() = draft.itemId
        override val title get() = draft.title
        override val text get() = draft.suggestion.text
    }
    data class Feed(val item: FeedItem) : TrayDraft {
        override val id get() = item.field("item_id") ?: item.ref ?: item.id
        override val title get() = item.field("chat") ?: item.field("title").orEmpty()
        override val text get() = item.field("draft").orEmpty()
    }
}

/** The drafts waiting for Send: the Inbox's, then the feed's message cards that carry one, each item once. */
fun trayDrafts(inbox: List<AssistantInboxDraft>, feed: List<FeedItem>): List<TrayDraft> =
    (inbox.map { TrayDraft.Inbox(it) } + feed.filter { it.kind == "message" && it.canSend && it.field("draft")?.isNotBlank() == true }
        .map { TrayDraft.Feed(it) }).distinctBy { it.id }

/** The sessions of [conversation]'s open tasks' Agents, in [conversation]'s group: their cards are its tray's too. */
fun conversationTaskKeys(todos: List<Todo>, conversation: SessionKey): Set<SessionKey> =
    todos.filter { it.belongsToConversation(conversation.sessionId, everyTodo = false) && it.doneAt == null }
        .flatMap { t -> t.activeAgents.map { GroupKeys.key(SessionKey(it.machineId, it.sessionId), GroupKeys.namespaceOf(conversation.machineId)) } }
        .toSet()

/**
 * The cards [conversation]'s Needs you tray may show, out of [pending] (the hub's cards, the ones answered here left
 * out): in its group, its own, its tasks' Agents' ([taskKeys]) and the Agents of the manager it belongs to ([owner];
 * an Agent with no manager is [defaultManager]'s).
 *
 * [includeSessionlessOwnerCards] homes cards with no asking session (an unattributed connector/MCP call or a
 * `personad ask` outside a terminal) to the main Persona conversation, matching the server `persona_cards` tally
 * (D18): only owner-held, non-mirror cards count. The Agents tab keeps its own `card:<id>` row independently, so the
 * card appears on both surfaces with one count per surface. Only the main conversation passes true.
 *
 * [passedUpFrom]: whose cards, once passed up to the owner, [conversation] shows too ([isPassedUpFrom]). Only the main
 * conversation has any.
 */
fun trayRequests(
    conversation: SessionKey,
    pending: List<Interaction>,
    sessions: List<Session>,
    taskKeys: Set<SessionKey>,
    owner: String,
    defaultManager: String,
    includeSessionlessOwnerCards: Boolean = false,
    passedUpFrom: PassedUpFrom = PassedUpFrom(),
): List<Interaction> {
    val namespace = GroupKeys.namespaceOf(conversation.machineId)
    val ownedAgents = sessions.asSequence()
        .filter { !it.assistant && (it.manager ?: defaultManager) == owner }
        .map { it.key }
        .toHashSet()
    return pending.filter { request ->
        val inGroup = GroupKeys.namespaceOf(request.machineId) == namespace
        val ownsCard = (request.manager ?: defaultManager) == owner
        inGroup && (
            request.sessionKey == conversation ||
                request.sessionKey in taskKeys ||
                (GroupKeys.rawKey(request.sessionKey) in ownedAgents && request.sessionKey.path !in passedUpFrom.hidden) ||
                (includeSessionlessOwnerCards && ownsCard && request.isSessionlessOwnerDecision) ||
                (ownsCard && request.isPassedUpFrom(passedUpFrom))
        )
    }
}

/**
 * [owner]'s Persona conversations other than [main]: those among [sessions] (one with no manager is [defaultManager]'s),
 * and the [leaders], which may be known before their rows are read.
 */
fun otherConversations(
    sessions: List<Session>, main: String, owner: String?, defaultManager: String?, leaders: Set<String> = emptySet(),
): Set<String> =
    sessions.asSequence().filter { it.assistant && (it.manager ?: defaultManager) == (owner ?: defaultManager) }
        .mapTo(leaders.toHashSet()) { it.sessionId } - main

/**
 * Whose passed-up cards the main conversation shows ([isPassedUpFrom]): the other Persona [conversations]' and their
 * folded Agents', but not one asked by a [silenced] session (`machine/session`). A card of an [unsettled] one, of which
 * nothing says yet whether it is silenced, is listed and counted without its words ([withholds]) until the user opens it:
 * [opened] are the ids of those cards. An Agent that asks by itself is [hidden] or [unsettled] too while the list still has the
 * row an earlier run kept of it. [kept] are all Agents with such a row, those of a task as well.
 */
data class PassedUpFrom(
    val conversations: Set<String> = emptySet(), val silenced: Set<String> = emptySet(),
    val unsettled: Set<String> = emptySet(), val opened: Set<String> = emptySet(), val hidden: Set<String> = emptySet(),
    val kept: Set<String> = emptySet(),
) {
    fun withholds(card: Interaction): Boolean = card.sessionKey.path in unsettled && card.id !in opened

    /**
     * Whether one tap in a list may approve [card]. A [kept] row does not say that its session may still be approved for: a task's
     * card ([task]) has its words all the same, and any other one once the user has opened it, but both go through the whole card
     * until the hub has given the row in this run.
     */
    fun vouchesFor(card: Interaction, task: Boolean): Boolean =
        card.sessionKey.path.let { it !in kept && (task || it !in unsettled) }
}

/**
 * [PassedUpFrom] for [main] and its [otherConversations] ([conversations]). A session is silenced when it or its space is
 * muted ([mutes]), or when it is hidden, by an Agent-folder rule or by hand. The hub's `persona_cards` leaves the same
 * cards out (docs/protocol/counts.md), and like it this goes by the session that asked, never the one it folds under.
 *
 * [askers] is what is known of the sessions that were read one by one ([TasksStore.askers]): a paged [sessions] window may
 * leave an asking session out, and never holds a hidden one. They keep the ids of [main]'s own hub. What an earlier run knew
 * can only silence one. Of [asked] ([passedUpAskers]), those neither has are unsettled: having no row proves nothing. While
 * [askers] is null, for the moment it takes to read what was kept, they stay out: one of them may be known to be hidden.
 *
 * [rowsDecide]: [sessions] are the hub's word. A page has them from the list the phone kept, until the hub has given its own, and
 * a session can have been hidden since: there [askers] has what the hub gave in this run, and a row can only silence.
 */
fun passedUpFrom(
    conversations: Set<String>, sessions: List<Session>, main: SessionKey, mutes: AgentPreferences,
    askers: Map<SessionKey, Asker>? = emptyMap(), asked: Set<SessionKey> = emptySet(), opened: Set<String> = emptySet(),
    rowsDecide: Boolean = true,
): PassedUpFrom {
    if (conversations.isEmpty() && rowsDecide) return PassedUpFrom()
    val namespace = GroupKeys.namespaceOf(main.machineId)
    val silent = HashMap<String, Boolean>()
    if (rowsDecide) sessions.associateTo(silent) { it.key.path to false }
    sessions.filter { it.hiddenByDirectory || it.sessionHidden || mutes.mutes(AgentSession(it)) }.associateTo(silent) { it.key.path to true }
    for ((raw, asker) in askers.orEmpty()) {
        val key = GroupKeys.key(raw, namespace)
        if (asker.silencedBy(key, mutes)) silent[key.path] = true
        else if (asker.current) { if (asker.muted == null) silent -= key.path else silent[key.path] = false }
    }
    val asking = asked.mapTo(HashSet()) { GroupKeys.key(it, namespace).path }
    val silenced = silent.filterValues { it }.keys + mutes.sessions
    val agents = if (rowsDecide) emptyList() else sessions.filter { !it.assistant && GroupKeys.namespaceOf(it.machineId) == namespace }
        .map { it to askers?.get(GroupKeys.rawKey(it.key)) }
    // An Agent's own card goes by its being hidden alone, as the hub's list does: a muted one is still listed.
    val (hidden, unheard) = agents.filter { (row, known) -> !row.hiddenByDirectory && !row.sessionHidden && !(known?.current == true && !known.hidden) }
        .map { (row, known) -> row.key.path to known }
        .partition { (_, known) -> askers == null || known?.hidden == true }
    return PassedUpFrom(conversations, if (askers == null) silenced + asking else silenced,
        unsettled = if (askers == null) emptySet() else asking - silent.keys + unheard.map { it.first }, opened = opened, hidden = hidden.mapTo(HashSet()) { it.first },
        kept = agents.filter { (_, known) -> known?.current != true }.mapTo(HashSet()) { (row, _) -> row.key.path })
}

/**
 * The card as it is listed while its asker is [PassedUpFrom.unsettled]: that a request of its kind waits, and which. Made from
 * nothing but that, so that a field added later stays out by itself.
 */
fun Interaction.withoutWords(): Interaction = Interaction(
    id = id, machineId = machineId, sessionId = sessionId, kind = kind, createdAt = createdAt, expiresAt = expiresAt,
    foldedUnder = foldedUnder, foldedUnderMachineId = foldedUnderMachineId, foldedAs = foldedAs, foldedSide = foldedSide,
    agent = agent, agentLabelHint = agentLabelHint, manager = manager,
)

/**
 * The sessions whose cards were passed up to the owner from [conversations] in [main]'s hub group, by the ids that hub
 * uses. An Agent under none of them can have such a card too, which the main conversation never lists.
 */
fun passedUpAskers(pending: List<Interaction>, main: SessionKey, conversations: Set<String>): Set<SessionKey> {
    val namespace = GroupKeys.namespaceOf(main.machineId)
    return pending.asSequence()
        .filter { it.homeKey.sessionId in conversations && it.isPassedUp && GroupKeys.namespaceOf(it.machineId) == namespace }
        .mapTo(HashSet()) { GroupKeys.rawKey(it.sessionKey) }
}

/** Whether a reviewer handed this card to the owner (`ask_escalate`): not [Interaction.delegating], with words on it. */
private val Interaction.isPassedUp: Boolean
    get() {
        val words = delegate ?: return false
        if (delegating || isDisplayMirror) return false
        return listOf(words.what, words.whyNow, words.recommend, words.cost, words.reason, words.deadline).any { !it.isNullOrBlank() }
    }

/**
 * Whether this card was explicitly passed up to the owner ([isPassedUp]) from a conversation of [from], or from an Agent
 * folded under one. It keeps the session that asked it, so the main conversation, which was told the owner is asked now,
 * must look for it here. A question asked of the owner in that conversation has no such words and stays there, and so
 * does a card of a session the owner silenced. Pinned with the web by `spec/fixtures/passed-up-cards`.
 */
fun Interaction.isPassedUpFrom(from: PassedUpFrom): Boolean =
    homeKey.sessionId in from.conversations && isPassedUp && sessionKey.path !in from.silenced

/**
 * Whether a sessionless card is still the owner's to answer rather than held by the assistant or a supervisor or a
 * display copy. Mirrors the server fleetcount `PersonaCards` filter (`HoldingForTheOwner` and a standing card): a
 * delegating question is held by Persona and a delegating non-question by its supervisor, both excluded; a mirror is
 * a display copy. The pending list already excludes answered cards.
 */
val Interaction.isSessionlessOwnerDecision: Boolean
    get() = sessionId.isEmpty() && !delegating && !isDisplayMirror


/** One row of a conversation's Needs you tray. */
sealed interface TrayNeedsYouRow {
    val key: String

    /** A card to answer: an asking task's or Agent's oldest ([entry]), or one of the conversation's own (no entry). */
    data class Card(val request: Interaction, val entry: NeedsYouEntry? = null) : TrayNeedsYouRow {
        override val key get() = entry?.key ?: "request:${request.id}"
    }

    /** A task waiting for the owner's decision, review or approval. */
    data class Task(val entry: NeedsYouEntry.Task) : TrayNeedsYouRow {
        override val key get() = entry.key
    }

    /** A plan waiting for Start. */
    data class Plan(val entry: NeedsYouEntry.Plan) : TrayNeedsYouRow {
        override val key get() = entry.key
    }

    /** A message waiting for Send. */
    data class Draft(val draft: TrayDraft) : TrayNeedsYouRow {
        override val key get() = "draft:${if (draft is TrayDraft.Feed) draft.item.id else draft.id}"
    }
}

/**
 * A conversation's Needs you (the tray above its composer), as the app draws it: the tasks and Agents that ask, one row
 * each with their oldest card; the conversation's own cards; plans waiting for Start; tasks waiting for the owner's
 * decision (a supervisor's needs_user, a review to accept, a hold only the owner lifts); then the drafts waiting for Send.
 * [count] is its rows and [rows] are in the tray's order, grouped by supervising conversation as [groups] says. The tray
 * and the home-screen widget both read it, so the widget's number and banner are the tray's (#23995).
 */
data class TrayNeedsYou(
    val conversation: String,
    val asking: List<NeedsYouEntry>,
    val own: List<Interaction>,
    val plans: List<NeedsYouEntry.Plan>,
    val deciding: List<NeedsYouEntry.Task>,
    val drafts: List<TrayDraft>,
    val groups: List<NeedsYouGroup>,
) {
    /** Listed rows left out of the count (a quiet task, a Can wait or briefing-held decision, a muted row or a
     *  dock-owned pipeline); they stay in [rows] so the tray still shows them. */
    val count: Int
        get() = asking.count { (it as? NeedsYouEntry.Task)?.listedNotCounted != true } +
            own.size + plans.size + deciding.count { !it.listedNotCounted } + drafts.size

    /** Every row, in the order the tray lists them: group by group, the asking ones, the own cards, plans, decisions, drafts. */
    val rows: List<TrayNeedsYouRow> by lazy {
        groups.flatMap { group ->
            val keys = group.entries.mapTo(HashSet()) { it.key }
            val home = group.conversation == conversation
            asking.filter { it.key in keys }.mapNotNull { entry -> entry.firstAsk()?.let { TrayNeedsYouRow.Card(it, entry) } } +
                own.takeIf { home }.orEmpty().map { TrayNeedsYouRow.Card(it) } +
                plans.filter { it.key in keys }.map { TrayNeedsYouRow.Plan(it) } +
                deciding.filter { it.key in keys }.map { TrayNeedsYouRow.Task(it) } +
                drafts.takeIf { home }.orEmpty().map { TrayNeedsYouRow.Draft(it) }
        }
    }

    /** The row the tray lists first; null when nothing waits. */
    val first: TrayNeedsYouRow? get() = rows.firstOrNull()

    private fun NeedsYouEntry.firstAsk(): Interaction? = when (this) {
        is NeedsYouEntry.Task -> asks.firstOrNull()
        is NeedsYouEntry.Agent -> asks.firstOrNull()
        else -> null
    }
}

/**
 * [conversation]'s Needs you out of its [entries] ([assistantEntries]), the cards it may show ([requests], see
 * [trayRequests]) and the Inbox's drafts for its manager ([inbox]). [groupByOrigin]: the main conversation's "Fold
 * background rounds" (#4314), which groups the rows by supervising conversation. [passedUpFrom] is as [trayRequests]
 * takes it: those cards are listed with the conversation's own.
 */
fun trayNeedsYou(
    conversation: String,
    entries: AssistantEntries,
    requests: List<Interaction>,
    inbox: List<AssistantInboxDraft>,
    groupByOrigin: Boolean,
    includeSessionlessOwnerCards: Boolean = false,
    passedUpFrom: PassedUpFrom = PassedUpFrom(),
): TrayNeedsYou {
    val needs = entries.needsYou
    val asking = needs.filter { (it as? NeedsYouEntry.Task)?.asks?.isNotEmpty() == true || (it as? NeedsYouEntry.Agent)?.asks?.isNotEmpty() == true }
        // each card by itself: one the user has opened keeps its words next to one that is still closed
        .map { if (it is NeedsYouEntry.Agent) it.copy(asks = it.asks.map { ask -> if (passedUpFrom.withholds(ask)) ask.withoutWords() else ask }) else it }
    val askingKeys = asking.mapTo(HashSet()) { it.key }
    // a passed-up card a task's or an Agent's row already asks is not listed again
    val inRows = asking.flatMap { (it as? NeedsYouEntry.Task)?.asks ?: (it as? NeedsYouEntry.Agent)?.asks.orEmpty() }.mapTo(HashSet()) { it.id }
    return TrayNeedsYou(
        conversation = conversation,
        asking = asking,
        // the conversation's own cards (Persona asking) are always the user's; the main conversation also homes
        // sessionless owner decisions (D20), already restricted by trayRequests.
        own = requests.filter {
            (!it.isDisplayMirror && !it.isSupervisorHeld) &&
                (it.sessionId == conversation || (includeSessionlessOwnerCards && it.isSessionlessOwnerDecision) ||
                    (it.isPassedUpFrom(passedUpFrom) && it.id !in inRows))
        }.map { if (it.isPassedUpFrom(passedUpFrom) && passedUpFrom.withholds(it)) it.withoutWords() else it },
        plans = needs.filterIsInstance<NeedsYouEntry.Plan>(),
        deciding = needs.filterIsInstance<NeedsYouEntry.Task>().filter { it.key !in askingKeys },
        drafts = trayDrafts(inbox, needs.filterIsInstance<NeedsYouEntry.Message>().map { it.item }),
        groups = needsYouGroups(needs, conversation, groupByOrigin),
    )
}
