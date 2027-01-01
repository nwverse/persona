package persona.core.domain.tasks

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.intOrNull
import persona.core.contracts.FeedItem
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.TaskPlan
import persona.core.contracts.generated.TimelineEntryClass
import persona.core.contracts.generated.TimelineEntryMeta
import persona.core.contracts.generated.TimelineSourceKind
import persona.core.contracts.generated.UIPlacementTimelineGrouping
import persona.core.domain.lines.ChatLine

/**
 * Live pending signals for one chat's unified fold classification (#35466). Pending interactions keep their ask /
 * permission cards fail-visible; open plan cards (and plans with deferred confirmation tasks) keep their `task_plan`
 * round from settling into [BackgroundFoldCategories.SETTLED_APPROVAL]. Plans are scoped to [sessionId] like the web
 * (`plan.conversation === sid`); a plan with a blank conversation (older hub) still counts.
 */
fun activePendingSignals(
    sessionId: String,
    interactions: List<Interaction>,
    plans: Map<String, TaskPlan>,
): ActivePendingSignals = ActivePendingSignals(
    activeToolUseIds = interactions.mapNotNull { it.toolUseId?.takeIf(String::isNotBlank) }.toSet(),
    activeInteractionIds = interactions.map { it.id }.toSet(),
    activePlanIds = plans.values
        .filter { it.isPendingStart && (it.conversation.isBlank() || it.conversation == sessionId) }
        .map { it.id }
        .toSet(),
)

/**
 * Category vocabulary for the unified heterogeneous background fold (#35466), mirroring the web
 * `BackgroundFoldCategory` / `BackgroundSummaryCategory` keys. The wire `fold.categories[].kind` uses the same strings;
 * unknown forward-compatible kinds normalize to [NOTICE] for the breakdown while still counting.
 */
object BackgroundFoldCategories {
    const val SUPERVISION = "supervision"
    const val CONVERSATION = "conversation"
    const val PATROL = "patrol"
    const val SCHEDULED_TASK = "scheduled_task"
    const val INTERNAL_REVIEW = "internal_review"
    const val SETTLED_APPROVAL = "settled_approval"
    const val EXTENSION = "extension"
    const val NOTICE = "notice"
    const val AUTO_FORWARD = "auto_forward"
    const val AUTO_ROUTED = "auto_routed"
    const val AUTO_SECTION = "auto_section"

    /** Display/order of the category breakdown (web `CATEGORY_ORDER`). */
    val ORDER: List<String> = listOf(
        SUPERVISION, CONVERSATION, PATROL, SCHEDULED_TASK, INTERNAL_REVIEW, SETTLED_APPROVAL,
        EXTENSION, NOTICE, AUTO_FORWARD, AUTO_ROUTED, AUTO_SECTION,
    )
    val KNOWN: Set<String> = ORDER.toSet()

    /** Normalize a wire/source category to a known key; unknown kinds fall back to [NOTICE] (counts stay intact). */
    fun normalize(kind: String?): String = if (kind != null && kind in KNOWN) kind else NOTICE
}

/**
 * Live pending signals used to keep active approval/decision/plan cards fail-visible while their settled rounds
 * collapse (#35466). Empty sets mean "nothing known active"; the classifier treats a still-resultless ask as active
 * regardless, so a missing signal never buries a waiting card.
 */
data class ActivePendingSignals(
    val activeToolUseIds: Set<String> = emptySet(),
    val activeInteractionIds: Set<String> = emptySet(),
    val activePlanIds: Set<String> = emptySet(),
)

/** One category count in a unified summary, already normalized to a known [BackgroundFoldCategories] key. */
data class BackgroundCategoryCount(val kind: String, val count: Int)

/**
 * One chronological member of a unified background group: a client-classified background round, a server-side
 * `KindFold(scope="background")` placeholder, or an automated background feed receipt.
 */
sealed interface UnifiedFoldMember {
    val id: String
    /** Primary category for the member (server folds may contribute several via [ServerFold.categories]). */
    val category: String
    /** Logical events/rounds this member represents (a server fold may summarize many rounds). */
    val count: Int
    val live: Boolean
    /** Authoritative server timeline class when available, used for `same_class` grouping. */
    val timelineClass: TimelineEntryClass?

    data class Round(
        val round: BackgroundRound,
        override val category: String,
        /** True when the round's owner-facing ask/plan has settled and it is presented as a collapsed approval. */
        val settledApproval: Boolean = false,
        override val timelineClass: TimelineEntryClass? = null,
    ) : UnifiedFoldMember {
        override val id: String get() = round.id
        override val count: Int get() = 1
        override val live: Boolean get() = round.live
    }

    data class ServerFold(
        val foldItem: Item,
        override val category: String,
        val rounds: Int,
        val categories: List<BackgroundCategoryCount>,
        override val timelineClass: TimelineEntryClass? = null,
    ) : UnifiedFoldMember {
        override val id: String get() = foldItem.id
        override val count: Int get() = rounds.coerceAtLeast(1)
        override val live: Boolean get() = false
    }

    /** An automated background feed receipt (such as an assistant `routed` message or confirmed Inbox auto-forward). */
    data class Feed(
        val item: FeedItem,
        override val category: String,
        override val timelineClass: TimelineEntryClass? = null,
    ) : UnifiedFoldMember {
        override val id: String get() = "feed-" + item.id
        override val count: Int get() = 1
        override val live: Boolean get() = false
    }
}

/**
 * One compact summary row standing for a run of consecutive non-user background activity. [count] is the total
 * logical events (server folds contribute their round count), [counts] is the ordered category breakdown.
 */
data class UnifiedBackgroundGroup(
    val id: String,
    val count: Int,
    val counts: List<BackgroundCategoryCount>,
    val live: Boolean,
    val open: Boolean,
    val members: List<UnifiedFoldMember>,
)

/** Stable group id for a run whose first member is [firstId] (the `bg-…` round id or the fold item id). */
fun unifiedGroupId(firstId: String): String = "bg-group-" + firstId.removePrefix("bg-")

/** Number of logical rounds a server background fold summarizes (`fold.rounds`, else the category sum, else 1). */
fun serverFoldRounds(fold: persona.core.contracts.Fold): Int {
    if (fold.rounds > 0) return fold.rounds
    val categorySum = fold.categories.filter { it.count > 0 }.sumOf { it.count }
    return if (categorySum > 0) categorySum else 1
}

/** Normalized category counts carried by a server background fold; empty categories default to one supervision round. */
fun serverFoldCounts(fold: persona.core.contracts.Fold): List<BackgroundCategoryCount> {
    val positive = fold.categories.filter { it.count > 0 }
    if (positive.isEmpty()) {
        return listOf(BackgroundCategoryCount(BackgroundFoldCategories.SUPERVISION, serverFoldRounds(fold)))
    }
    val merged = LinkedHashMap<String, Int>()
    for (c in positive) {
        val key = BackgroundFoldCategories.normalize(c.kind)
        merged[key] = (merged[key] ?: 0) + c.count
    }
    return orderedCounts(merged)
}

/** Order a raw category tally by [BackgroundFoldCategories.ORDER], appending any unknown keys deterministically. */
fun orderedCounts(raw: Map<String, Int>): List<BackgroundCategoryCount> {
    val result = ArrayList<BackgroundCategoryCount>(raw.size)
    for (kind in BackgroundFoldCategories.ORDER) {
        raw[kind]?.takeIf { it > 0 }?.let { result += BackgroundCategoryCount(kind, it) }
    }
    raw.keys.filter { it !in BackgroundFoldCategories.KNOWN }.sorted().forEach { kind ->
        raw[kind]?.takeIf { it > 0 }?.let { result += BackgroundCategoryCount(kind, it) }
    }
    return result
}

/** Tally a sequence of unified members into the ordered category breakdown. */
fun tallyUnifiedMembers(members: List<UnifiedFoldMember>): List<BackgroundCategoryCount> {
    val raw = LinkedHashMap<String, Int>()
    fun bump(kind: String, n: Int) {
        if (n <= 0) return
        val key = BackgroundFoldCategories.normalize(kind)
        raw[key] = (raw[key] ?: 0) + n
    }
    for (member in members) {
        when (member) {
            is UnifiedFoldMember.ServerFold -> member.categories.forEach { bump(it.kind, it.count) }
            is UnifiedFoldMember.Round -> bump(member.category, member.count)
            is UnifiedFoldMember.Feed -> bump(member.category, member.count)
        }
    }
    return orderedCounts(raw)
}

/** Total logical events across members (server folds count their summarized rounds). */
fun unifiedMemberCount(members: List<UnifiedFoldMember>): Int = members.sumOf { it.count }

/**
 * Bounded continuation for a lazy server background-fold page (#35466). The range read walks `from_seq` forward while
 * the hub reports [ItemsResponse.more]; the next cursor is one past the last returned seq. Returns null when the page
 * is complete, the hub already reached [throughSeq], or the cursor would not advance (a guard against a fold-induced
 * infinite paging loop).
 */
fun backgroundFoldNextFromSeq(currentFrom: Int, throughSeq: Int, lastSeq: Int?, more: Boolean): Int? {
    if (!more) return null
    val last = lastSeq ?: return null
    if (last >= throughSeq) return null
    val next = last + 1
    return if (next > currentFrom && next <= throughSeq) next else null
}

/** Hard cap on continuation pages for one background-fold expansion (mirrors the range-read budget). */
const val MAX_BACKGROUND_FOLD_PAGES = 20

/**
 * Coalesce consecutive members into unified groups. The caller passes members already in timeline order and only
 * foldable ones; a group stays one row for the whole run. [openIds] / [revealId] decide expansion, matching the
 * per-round open-set mechanism.
 */
fun coalesceUnifiedGroups(
    members: List<UnifiedFoldMember>,
    openIds: Set<String> = emptySet(),
    revealId: String? = null,
): List<UnifiedBackgroundGroup> {
    if (members.isEmpty()) return emptyList()
    // A run is the whole consecutive list; the projection splits runs on real user boundaries before calling.
    val id = unifiedGroupId(members.first().id)
    // The projection already resolved each member round's own open state from the open set and a search/?at= reveal
    // matched against that round's item ids; propagate it so a hit inside one member opens the whole group (#35946).
    val open = id in openIds || members.any {
        (revealId != null && (it.id == revealId || (it as? UnifiedFoldMember.Feed)?.item?.id == revealId)) ||
            it.id in openIds ||
            (it as? UnifiedFoldMember.Round)?.round?.open == true
    }
    return listOf(
        UnifiedBackgroundGroup(
            id = id,
            count = unifiedMemberCount(members),
            counts = tallyUnifiedMembers(members),
            live = members.any { it.live },
            open = open,
            members = members,
        ),
    )
}

private val inboxAutoForwardPrefixRe = Regex("""^Inbox auto-forward \(([^)]+)\):""", RegexOption.IGNORE_CASE)
private val confirmedInboxForwardStatuses = setOf("forwarded", "queued", "resumed")
private val automatedFeedOwnerBlockFlags = listOf(
    "still_running", "needs_user", "owner_action", "owner_quoted", "owner_subscribed", "owner_referenced",
)
private val allowedRoutedTimelineClasses = setOf(
    TimelineEntryClass.Supervision,
    TimelineEntryClass.SettledDispatch,
    TimelineEntryClass.InboxAutoForward,
)

private fun FeedItem.bodyBoolean(key: String): Boolean =
    ((body as? JsonObject)?.get(key) as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull == true

private fun JsonObject.nonEmptyArray(key: String): Boolean =
    (this[key] as? JsonArray)?.isNotEmpty() == true

private fun JsonObject.positiveInt(key: String): Boolean =
    ((this[key] as? JsonPrimitive)?.takeIf { !it.isString }?.intOrNull ?: 0) > 0

private fun JsonObject.boolTrue(key: String): Boolean =
    (this[key] as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull == true

private fun JsonObject.nonBlankString(key: String): Boolean =
    (this[key] as? JsonPrimitive)?.takeIf { it.isString }?.content?.isNotBlank() == true

private fun JsonObject.nestedBoolTrue(parent: String, key: String): Boolean =
    (this[parent] as? JsonObject)?.boolTrue(key) == true

private fun JsonObject.nestedPositiveInt(parent: String, key: String): Boolean =
    (this[parent] as? JsonObject)?.positiveInt(key) == true

/**
 * Defensive body check matching server `timelineTodayFacts` / `timelineBriefFacts` (#45498): ensures a `today` or
 * `brief` card with failures, pending items, unread counts, or incomplete evidence stays fail-visible.
 */
private fun isSafeTodayBriefingBody(item: FeedItem): Boolean {
    if (hasNestedOwnerProvenance(item.body)) return false
    if (automatedFeedOwnerBlockFlags.any { item.bodyBoolean(it) }) return false
    val obj = item.body as? JsonObject ?: return false
    return when (item.kind) {
        "today" -> {
            val date = (obj["date"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim().orEmpty()
            if (date.isEmpty()) return false
            if (!item.ref.isNullOrBlank() && item.ref != date) return false
            if (obj.nonEmptyArray("failed") || obj.positiveInt("failed_total")) return false
            if (obj.nonEmptyArray("due_today") || obj.nonEmptyArray("pending_review") ||
                obj.nonEmptyArray("waiting") || obj.positiveInt("working") ||
                obj.nonEmptyArray("at_me") || obj.positiveInt("unread")
            ) return false
            true
        }
        "brief" -> {
            if (!obj.nonBlankString("title") && !obj.nonBlankString("at")) return false
            if (obj.nonEmptyArray("failed") || obj.positiveInt("failed_total")) return false
            if (obj.nonEmptyArray("waiting") || obj.nonEmptyArray("progress") || obj.positiveInt("progress_total") ||
                obj.nonEmptyArray("later") || obj.positiveInt("later_total") ||
                obj.nonEmptyArray("deferred_supervision") || obj.nonEmptyArray("pr_followups")
            ) return false
            val hasUnhandledAccept = (obj["accept"] as? JsonArray)?.any { elem ->
                (elem as? JsonObject)?.boolTrue("handled") != true
            } == true
            if (hasUnhandledAccept) return false
            val hasActiveDirections = (obj["directions"] as? JsonArray)?.any { elem ->
                val dir = elem as? JsonObject ?: return@any false
                dir.positiveInt("open") || dir.positiveInt("active") ||
                    dir.positiveInt("undispatched") || dir.nonEmptyArray("waits")
            } == true
            if (hasActiveDirections) return false
            if (obj.boolTrue("waiting_unknown") || obj.nestedBoolTrue("confirmations", "unknown") ||
                obj.nestedBoolTrue("north_star", "partial") || obj.nestedPositiveInt("north_star", "interruptions") ||
                obj.nonBlankString("notice")
            ) return false
            true
        }
        else -> false
    }
}

/**
 * Defensive body check matching server `timelineNoticeFacts` (#45498): only an explicit non-error completion notice
 * (`state == "done"`, `!is_error`) without owner provenance may fold under an adopted policy.
 */
private fun isSafeTaskDoneNoticeBody(item: FeedItem): Boolean {
    if (item.kind != "notice") return false
    if (hasNestedOwnerProvenance(item.body)) return false
    if (automatedFeedOwnerBlockFlags.any { item.bodyBoolean(it) }) return false
    val obj = item.body as? JsonObject ?: return false
    if (obj.boolTrue("is_error")) return false
    val state = (obj["state"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()
    return state == "done"
}

private const val MAX_OWNER_PROVENANCE_SCAN_DEPTH = 16
private const val MAX_OWNER_PROVENANCE_SCAN_NODES = 256

/**
 * Recursively scans [element] (matching server `timelineScanOwnerProvenance`) for owner provenance flags:
 * `owner_quoted`, `owner_subscribed`, `owner_referenced`, or non-null/non-blank `owner_reference`.
 */
private fun hasNestedOwnerProvenance(element: kotlinx.serialization.json.JsonElement?): Boolean {
    if (element == null) return false
    var visited = 0
    fun scan(node: kotlinx.serialization.json.JsonElement, depth: Int): Boolean {
        if (depth > MAX_OWNER_PROVENANCE_SCAN_DEPTH || ++visited > MAX_OWNER_PROVENANCE_SCAN_NODES) return true
        return when (node) {
            is JsonObject -> node.entries.any { (key, value) ->
                when (key) {
                    "owner_quoted", "owner_subscribed", "owner_referenced" ->
                        (value as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull == true
                    "owner_reference" -> when (value) {
                        is kotlinx.serialization.json.JsonNull -> false
                        is JsonPrimitive -> !value.isString || value.content.isNotBlank()
                        else -> true
                    }
                    else -> scan(value, depth + 1)
                }
            }
            is kotlinx.serialization.json.JsonArray -> node.any { scan(it, depth + 1) }
            else -> false
        }
    }
    return scan(element, 0)
}

/** Persisted delivery status of an Inbox auto-forward audit receipt (structured field or legacy prefix). */
fun FeedItem.inboxAutoForwardStatus(): String? {
    field("todo_forward_status")?.trim()?.lowercase()?.takeIf(String::isNotEmpty)?.let { return it }
    val text = field("text") ?: return null
    return inboxAutoForwardPrefixRe.find(text)?.groupValues?.getOrNull(1)?.trim()?.lowercase()?.takeIf(String::isNotEmpty)
}

/** Whether [this] is an Inbox auto-forward audit receipt (`todo_forward_status` or legacy summary prefix). */
fun FeedItem.isInboxAutoForward(): Boolean {
    if (!sentByPersona) return false
    if (!field("todo_forward_status").isNullOrBlank()) return true
    if (!field("inbox_item").isNullOrBlank()) return true
    return field("text").orEmpty().trimStart().startsWith("Inbox auto-forward (", ignoreCase = true)
}

/** Only confirmed Inbox auto-forwards (`forwarded`, `queued`, `resumed`) are safe to fold; failed/fallback stay visible. */
fun FeedItem.isConfirmedInboxAutoForward(): Boolean = inboxAutoForwardStatus() in confirmedInboxForwardStatuses

/**
 * Whether [item] is a safe automated assistant `routed` feed receipt eligible to coalesce into a unified background
 * fold group. Strictly excludes user-authored `routed` messages, relayed owner answers (`relay == "answer"`),
 * interrupted or still-running receipts, `new_agent` successor dispatches, owner-provenance items, and unconfirmed or
 * failed Inbox auto-forwards.
 */
fun isAutomatedBackgroundFeedItem(item: FeedItem, active: ActivePendingSignals? = null): Boolean {
    if (item.kind != "routed" || !item.sentByPersona) return false
    if (item.relayedAnswer || item.field("relay") == "answer") return false
    if (item.interrupting) return false
    if (!item.field("new_agent").isNullOrBlank() || !item.field("new_agent_machine").isNullOrBlank()) return false
    if (hasNestedOwnerProvenance(item.body)) return false
    if (automatedFeedOwnerBlockFlags.any { item.bodyBoolean(it) }) return false
    if (item.field("text").isNullOrBlank()) return false
    if (item.isInboxAutoForward() && !item.isConfirmedInboxAutoForward()) return false
    if (active != null) {
        if (item.field("interaction_id")?.let { it in active.activeInteractionIds } == true) return false
        if (item.field("tool_use_id")?.let { it in active.activeToolUseIds } == true) return false
        if (item.field("plan_id")?.let { it in active.activePlanIds } == true) return false
    }
    return true
}

/** Summary category key for an automated background feed item. */
fun automatedBackgroundFeedCategory(item: FeedItem): String = when {
    item.isInboxAutoForward() -> BackgroundFoldCategories.AUTO_FORWARD
    item.kind == "routed" -> BackgroundFoldCategories.AUTO_ROUTED
    else -> BackgroundFoldCategories.NOTICE
}

/** Maps a client background-fold summary category onto its configurable timeline class. */
internal fun backgroundCategoryTimelineClass(category: String): TimelineEntryClass? = when (category) {
    BackgroundFoldCategories.SUPERVISION -> TimelineEntryClass.Supervision
    BackgroundFoldCategories.CONVERSATION -> TimelineEntryClass.ConversationRelay
    BackgroundFoldCategories.PATROL -> TimelineEntryClass.PatrolFollowup
    BackgroundFoldCategories.SCHEDULED_TASK -> TimelineEntryClass.ScheduledTask
    BackgroundFoldCategories.INTERNAL_REVIEW -> TimelineEntryClass.SettledDispatch
    BackgroundFoldCategories.SETTLED_APPROVAL -> TimelineEntryClass.SettledApproval
    BackgroundFoldCategories.EXTENSION -> TimelineEntryClass.ExtensionInfo
    BackgroundFoldCategories.NOTICE -> TimelineEntryClass.TaskDoneNotice
    BackgroundFoldCategories.AUTO_FORWARD -> TimelineEntryClass.InboxAutoForward
    BackgroundFoldCategories.AUTO_ROUTED -> TimelineEntryClass.Supervision
    BackgroundFoldCategories.AUTO_SECTION -> TimelineEntryClass.AutoRollover
    else -> null
}

/**
 * Resolves the authoritative feed [TimelineEntryMeta] for [item], failing closed on any locked/protected/unknown
 * entry or conflicting duplicate entries for the same feed item id.
 */
private fun resolveFeedTimelineMeta(
    item: FeedItem,
    entries: List<TimelineEntryMeta>,
): Pair<TimelineEntryMeta?, Boolean> {
    if (item.id.isBlank() || entries.isEmpty()) return null to false
    var matched: TimelineEntryMeta? = null
    for (entry in entries) {
        if (entry.anchor.sourceKind != TimelineSourceKind.Feed) continue
        if (entry.anchor.itemId?.raw != item.id) continue
        if (entry.eligibility != persona.core.contracts.generated.TimelineEligibility.Movable ||
            entry.lockReason != null ||
            entry.classId == TimelineEntryClass.Protected ||
            entry.classId == TimelineEntryClass.UnknownValue ||
            entry.classId is TimelineEntryClass.Unknown
        ) {
            return entry to true
        }
        if (matched != null && matched != entry) {
            return null to true
        }
        matched = entry
    }
    return matched to false
}

/**
 * Decides whether an automated `routed` feed item may join a unified background group, returning the resolved
 * [TimelineEntryClass] when eligible or null when it must remain directly visible outside the group.
 *
 * When [timelinePolicy] is non-null:
 * - Authoritative server `TimelineEntryMeta` is required (fail-closed when missing, locked, protected, unknown,
 *   conflicting, mismatched-class, or outside).
 * - Accepted classes for `routed` are `supervision`, `settled_dispatch`, and `inbox_auto_forward`.
 * When [timelinePolicy] is null (legacy unadopted folding):
 * - Any matching server metadata is still honored (locked/conflicting/mismatched entries fail closed); otherwise
 *   body safety guards and fallback class (`inbox_auto_forward` / `supervision`) apply.
 */
private fun eligibleAutomatedFeedClass(
    item: FeedItem,
    timelinePolicy: TimelineReadPolicy?,
    feedTimelineEntries: List<TimelineEntryMeta>,
    active: ActivePendingSignals?,
): TimelineEntryClass? {
    if (!isAutomatedBackgroundFeedItem(item, active)) return null
    val (meta, conflictedOrLocked) = resolveFeedTimelineMeta(item, feedTimelineEntries)
    if (conflictedOrLocked) return null
    val fallbackClass = if (item.isInboxAutoForward()) {
        TimelineEntryClass.InboxAutoForward
    } else {
        TimelineEntryClass.Supervision
    }
    if (timelinePolicy != null) {
        if (!timelinePolicy.valid) return null
        if (meta == null) return null
        val assessment = assessTimelineEntry(meta, timelinePolicy)
        if (assessment.disposition != TimelineDisposition.Inside) return null
        val classId = assessment.classId ?: return null
        if (classId !in allowedRoutedTimelineClasses) return null
        return classId
    }
    if (meta != null) {
        if (meta.classId !in allowedRoutedTimelineClasses) return null
        return meta.classId
    }
    return fallbackClass
}

private data class FeedFoldEligibility(
    val classId: TimelineEntryClass,
    /** True when this card folds into a background group even as a standalone row (policy-inside briefing/notice). */
    val standaloneFoldable: Boolean,
)

/**
 * Decides whether a `today_briefing` (`today` / `brief`) or `task_done_notice` (`notice`) feed card may join a
 * background group under an adopted timeline policy (#45498).
 *
 * Requires:
 * - an adopted, valid [timelinePolicy] (`null` or unadopted accounts always stay in the timeline);
 * - an authoritative, non-conflicting, movable server [TimelineEntryMeta] whose class is placed `inside`;
 * - matching feed kind and clean fail-closed body evidence (failures, pending items, unread/incomplete cards stay out).
 */
private fun eligibleVerdictedFeedClass(
    item: FeedItem,
    timelinePolicy: TimelineReadPolicy?,
    feedTimelineEntries: List<TimelineEntryMeta>,
): TimelineEntryClass? {
    if (timelinePolicy == null || !timelinePolicy.valid) return null
    if (item.kind != "today" && item.kind != "brief" && item.kind != "notice") return null
    val (meta, conflictedOrLocked) = resolveFeedTimelineMeta(item, feedTimelineEntries)
    if (conflictedOrLocked || meta == null) return null
    val assessment = assessTimelineEntry(meta, timelinePolicy)
    if (assessment.disposition != TimelineDisposition.Inside) return null
    val classId = assessment.classId ?: return null
    return when (classId) {
        TimelineEntryClass.TodayBriefing -> classId.takeIf { isSafeTodayBriefingBody(item) }
        TimelineEntryClass.TaskDoneNotice -> classId.takeIf { isSafeTaskDoneNoticeBody(item) }
        else -> null
    }
}

private fun eligibleFeedFold(
    item: FeedItem,
    timelinePolicy: TimelineReadPolicy?,
    feedTimelineEntries: List<TimelineEntryMeta>,
    active: ActivePendingSignals?,
): FeedFoldEligibility? {
    eligibleAutomatedFeedClass(item, timelinePolicy, feedTimelineEntries, active)?.let {
        return FeedFoldEligibility(classId = it, standaloneFoldable = false)
    }
    eligibleVerdictedFeedClass(item, timelinePolicy, feedTimelineEntries)?.let {
        return FeedFoldEligibility(classId = it, standaloneFoldable = true)
    }
    return null
}

/**
 * Post-interleave unified background coalescing pass (#52315, #45498): merges consecutive background fold rows
 * ([UnifiedBackgroundGroup], [BackgroundRound], [UnifiedFoldMember.ServerFold]), eligible automated assistant
 * `routed` feed receipts, and policy-verdicted `today_briefing` / `task_done_notice` feed cards ([AssistantExtra.Feed])
 * into a [UnifiedBackgroundGroup] summary row, bridging day dividers inside a run so interleaved background items
 * never split adjacent background groups.
 *
 * Preserves fail-visible invariants: a lone automated `routed` receipt with no adjacent background member keeps its
 * standalone line; user-authored `routed` bubbles, `relay == "answer"`, interrupted/still-running receipts, `new_agent`
 * dispatches, active `task`/`plan` cards, unadopted accounts' briefings/notices, and locked/failed/pending/unverdicted
 * entries never fold.
 */
fun coalesceBackgroundLines(
    lines: List<ChatLine>,
    folding: BackgroundFolding?,
    feedTimelineEntries: List<TimelineEntryMeta> = emptyList(),
): List<ChatLine> {
    if (folding == null || !folding.unified || lines.isEmpty()) return lines
    val policy = folding.timelinePolicy
    val grouping = policy?.grouping
    val combinedFeedMeta = if (feedTimelineEntries.isNotEmpty()) {
        feedTimelineEntries
    } else {
        folding.timelineEntries.filter { it.anchor.sourceKind == TimelineSourceKind.Feed }
    }

    class Unit(
        val members: List<UnifiedFoldMember>,
        val expandedLines: List<ChatLine>,
        val collapsedKeep: List<ChatLine>,
        val existingGroupId: String?,
        val sharedClass: TimelineEntryClass?,
        val standaloneFoldable: Boolean,
        val rawLines: List<ChatLine>,
    )

    fun memberTimelineClass(member: UnifiedFoldMember): TimelineEntryClass? = when (member) {
        is UnifiedFoldMember.Round -> member.timelineClass
            ?: if (policy != null) null else backgroundCategoryTimelineClass(member.category)
        is UnifiedFoldMember.Feed -> member.timelineClass
            ?: if (policy != null) null else backgroundCategoryTimelineClass(member.category)
        is UnifiedFoldMember.ServerFold -> member.timelineClass
            ?: if (policy != null) null else member.categories.singleOrNull()?.let { backgroundCategoryTimelineClass(it.kind) }
    }

    fun sharedTimelineClass(members: List<UnifiedFoldMember>): TimelineEntryClass? {
        var shared: TimelineEntryClass? = null
        for (member in members) {
            val c = memberTimelineClass(member) ?: return null
            if (shared == null) shared = c else if (shared != c) return null
        }
        return shared
    }

    // Parse lines into top-level units so expanded children belonging to a group or round move atomically with it.
    val units = ArrayList<Pair<Unit?, ChatLine?>>(lines.size)
    var i = 0
    while (i < lines.size) {
        val line = lines[i]
        val extra = line as? ChatLine.Extra
        when (val payload = extra?.payload) {
            is UnifiedBackgroundGroup -> {
                val raw = ArrayList<ChatLine>()
                raw += line
                i++
                val children = ArrayList<ChatLine>()
                val collapsedKeep = ArrayList<ChatLine>()
                if (payload.open) {
                    val memberIds = payload.members.mapTo(HashSet()) { it.id }
                    val roundMemberLineIds = payload.members
                        .filterIsInstance<UnifiedFoldMember.Round>()
                        .flatMapTo(HashSet()) { m -> m.round.lines.map { it.id } }
                    while (i < lines.size) {
                        val next = lines[i]
                        val belongs = next.id in memberIds ||
                            next.id in roundMemberLineIds ||
                            next is ChatLine.Collaboration ||
                            ((next as? ChatLine.Extra)?.payload is BackgroundRound && next.id in memberIds) ||
                            ((next as? ChatLine.Extra)?.payload is UnifiedFoldMember.ServerFold && next.id in memberIds)
                        if (!belongs) break
                        children += next
                        if (next is ChatLine.Collaboration) collapsedKeep += next
                        raw += next
                        i++
                    }
                } else {
                    // Consume any trailing Collaboration lines emitted under the collapsed group.
                    while (i < lines.size && lines[i] is ChatLine.Collaboration) {
                        collapsedKeep += lines[i]
                        raw += lines[i]
                        i++
                    }
                    // Build the expanded children representation in case another unit opens this merged group.
                    for (member in payload.members) {
                        when (member) {
                            is UnifiedFoldMember.Round -> {
                                children += ChatLine.Extra(member.id, member.round)
                                if (member.round.open) children += member.round.lines
                            }
                            is UnifiedFoldMember.ServerFold -> children += ChatLine.Extra(member.id, member)
                            is UnifiedFoldMember.Feed -> children += ChatLine.Extra(member.id, AssistantExtra.Feed(member.item))
                        }
                    }
                    children += collapsedKeep
                }
                units += Unit(
                    members = payload.members,
                    expandedLines = children,
                    collapsedKeep = collapsedKeep,
                    existingGroupId = payload.id,
                    sharedClass = sharedTimelineClass(payload.members),
                    standaloneFoldable = false,
                    rawLines = raw,
                ) to null
            }
            is BackgroundRound -> {
                val raw = ArrayList<ChatLine>()
                raw += line
                i++
                val body = ArrayList<ChatLine>()
                val collapsedKeep = ArrayList<ChatLine>()
                if (payload.open) {
                    val roundLineIds = payload.lines.mapTo(HashSet()) { it.id }
                    while (i < lines.size && (lines[i].id in roundLineIds || lines[i] is ChatLine.Collaboration)) {
                        body += lines[i]
                        raw += lines[i]
                        i++
                    }
                } else {
                    while (i < lines.size && lines[i] is ChatLine.Collaboration) {
                        collapsedKeep += lines[i]
                        raw += lines[i]
                        i++
                    }
                }
                val cat = when {
                    payload.cardReview -> BackgroundFoldCategories.INTERNAL_REVIEW
                    payload.supervision -> BackgroundFoldCategories.SUPERVISION
                    payload.source.kind == "conversation" -> BackgroundFoldCategories.CONVERSATION
                    payload.source.kind == "patrol" || payload.source.kind == "followup" -> BackgroundFoldCategories.PATROL
                    payload.source.kind in setOf("scheduled_task", "routine", "schedule") -> BackgroundFoldCategories.SCHEDULED_TASK
                    payload.source.kind == "extension" -> BackgroundFoldCategories.EXTENSION
                    else -> BackgroundFoldCategories.NOTICE
                }
                val member = UnifiedFoldMember.Round(payload, cat, timelineClass = payload.timelineClass)
                val expanded = buildList {
                    add(line)
                    if (payload.open) addAll(body) else addAll(collapsedKeep)
                }
                units += Unit(
                    members = listOf(member),
                    expandedLines = expanded,
                    collapsedKeep = collapsedKeep,
                    existingGroupId = null,
                    sharedClass = memberTimelineClass(member),
                    standaloneFoldable = false,
                    rawLines = raw,
                ) to null
            }
            is UnifiedFoldMember.ServerFold -> {
                i++
                units += Unit(
                    members = listOf(payload),
                    expandedLines = listOf(line),
                    collapsedKeep = emptyList(),
                    existingGroupId = null,
                    sharedClass = memberTimelineClass(payload),
                    standaloneFoldable = false,
                    rawLines = listOf(line),
                ) to null
            }
            is AssistantExtra.Feed -> {
                i++
                val eligibility = eligibleFeedFold(payload.item, policy, combinedFeedMeta, folding.active)
                if (eligibility != null) {
                    val member = UnifiedFoldMember.Feed(
                        item = payload.item,
                        category = automatedBackgroundFeedCategory(payload.item),
                        timelineClass = eligibility.classId,
                    )
                    units += Unit(
                        members = listOf(member),
                        expandedLines = listOf(line),
                        collapsedKeep = emptyList(),
                        existingGroupId = null,
                        sharedClass = eligibility.classId,
                        standaloneFoldable = eligibility.standaloneFoldable,
                        rawLines = listOf(line),
                    ) to null
                } else {
                    units += null to line
                }
            }
            else -> {
                i++
                units += null to line
            }
        }
    }

    fun isDayLine(entry: Pair<Unit?, ChatLine?>): Boolean =
        entry.first == null && ((entry.second as? ChatLine.Extra)?.payload is AssistantExtra.Day)

    fun canJoin(first: Unit, candidate: Unit): Boolean = when (grouping) {
        null, UIPlacementTimelineGrouping.Adjacent -> true
        UIPlacementTimelineGrouping.SameClass ->
            first.sharedClass != null && candidate.sharedClass != null && first.sharedClass == candidate.sharedClass
        UIPlacementTimelineGrouping.Single, is UIPlacementTimelineGrouping.Unknown -> false
    }

    val out = ArrayList<ChatLine>(lines.size)
    var idx = 0
    while (idx < units.size) {
        val (unit, plain) = units[idx]
        if (unit == null) {
            if (plain != null) out += plain
            idx++
            continue
        }
        val run = ArrayList<Unit>()
        run += unit
        var bridgedDay: ChatLine? = null
        var j = idx + 1
        while (j < units.size) {
            var k = j
            var lastDay: ChatLine? = null
            while (k < units.size && isDayLine(units[k])) {
                lastDay = units[k].second
                k++
            }
            val nextUnit = if (k < units.size) units[k].first else null
            if (nextUnit == null || !canJoin(run.first(), nextUnit)) break
            run += nextUnit
            if (lastDay != null) bridgedDay = lastDay
            j = k + 1
        }
        if (run.size == 1 && !run.single().standaloneFoldable) {
            // Preserve a single unit untouched (including a lone automated routed receipt or lone round/server fold).
            out += run.single().rawLines
            idx = j
            continue
        }
        // Deduplicate members by id across units in the run: when an open UnifiedBackgroundGroup had an automated
        // feed item or day divider interleaved between two of its pre-coalesced member rounds by AssistantLines.lines,
        // the trailing member round appears as a standalone unit right after the feed item and must not be counted or
        // emitted twice (which would also violate LazyColumn unique item keys).
        val entriesById = LinkedHashMap<String, Pair<UnifiedFoldMember, List<ChatLine>>>()
        fun recordMember(member: UnifiedFoldMember, memberLines: List<ChatLine>, preferReplace: Boolean) {
            val existing = entriesById[member.id]
            if (existing == null || (preferReplace && memberLines.size >= existing.second.size)) {
                entriesById[member.id] = member to memberLines
            }
        }
        val extraCollaborations = LinkedHashMap<String, ChatLine>()
        for (u in run) {
            for (c in u.collapsedKeep) extraCollaborations.putIfAbsent(c.id, c)
            if (u.members.size == 1) {
                recordMember(u.members.single(), u.expandedLines, preferReplace = true)
            } else {
                for (member in u.members) {
                    val memberLines: List<ChatLine> = when (member) {
                        is UnifiedFoldMember.Round -> buildList<ChatLine> {
                            add(ChatLine.Extra(member.id, member.round))
                            if (member.round.open) addAll(member.round.lines)
                        }
                        is UnifiedFoldMember.ServerFold -> listOf(ChatLine.Extra(member.id, member))
                        is UnifiedFoldMember.Feed -> listOf(ChatLine.Extra(member.id, AssistantExtra.Feed(member.item)))
                    }
                    recordMember(member, memberLines, preferReplace = false)
                }
            }
        }
        val dedupedEntries = entriesById.values.toList()
        // When transcript rounds were pre-coalesced into a UnifiedBackgroundGroup before feed interleaving,
        // AssistantLines.lines placed feed items after the group; restore chronological order when all members
        // have parseable timestamps so expanded timelines show [round1, routed, round2, …] in true time order.
        val timedEntries = dedupedEntries.mapIndexed { pos, pair ->
            Triple(unifiedMemberTimestamp(pair.first), pos, pair)
        }
        val orderedEntries = if (timedEntries.all { it.first != null }) {
            timedEntries.sortedWith(compareBy<Triple<java.time.Instant?, Int, Pair<UnifiedFoldMember, List<ChatLine>>>> { it.first }.thenBy { it.second })
                .map { it.third }
        } else {
            dedupedEntries
        }
        val orderedMembers = orderedEntries.map { it.first }
        val baseGroup = coalesceUnifiedGroups(orderedMembers, folding.open, folding.reveal).single()
        val stableId = run.firstNotNullOfOrNull { it.existingGroupId } ?: baseGroup.id
        val groupOpen = stableId in folding.open || baseGroup.open
        val group = baseGroup.copy(id = stableId, open = groupOpen)
        val emittedIds = HashSet<String>()
        fun emitUnique(line: ChatLine) {
            if (emittedIds.add(line.id)) out += line
        }
        emitUnique(ChatLine.Extra(group.id, group))
        if (group.open) {
            for ((_, memberLines) in orderedEntries) {
                for (ml in memberLines) emitUnique(ml)
            }
            for (c in extraCollaborations.values) emitUnique(c)
        } else {
            for (c in extraCollaborations.values) emitUnique(c)
        }
        if (bridgedDay != null && j < units.size && !isDayLine(units[j])) {
            out += bridgedDay
        }
        idx = j
    }
    return out
}

private fun unifiedMemberTimestamp(member: UnifiedFoldMember): java.time.Instant? = when (member) {
    is UnifiedFoldMember.Round -> member.round.lines.firstNotNullOfOrNull { line ->
        when (line) {
            is ChatLine.Row -> line.row.start
            is ChatLine.Work -> line.start
            is ChatLine.UserImages -> line.images.firstOrNull()?.time
            is ChatLine.ApiError -> line.item.time
            else -> null
        }
    }
    is UnifiedFoldMember.ServerFold -> AssistantLines.time(member.foldItem.ts)
    is UnifiedFoldMember.Feed -> AssistantLines.time(member.item.at)
}
