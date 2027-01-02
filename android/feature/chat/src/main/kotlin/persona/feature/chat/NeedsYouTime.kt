package persona.feature.chat

import android.content.res.Resources
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.text.withStyle
import kotlinx.coroutines.delay
import persona.core.contracts.FeedItem
import persona.core.contracts.Interaction
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.parseTime
import persona.core.designsystem.LocalizedFormats
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.currentLocale
import persona.core.domain.tasks.NeedsYouEntry
import persona.core.domain.tasks.activeDecisionLater
import persona.core.domain.tasks.decisionDismissed
import persona.core.domain.tasks.isBlockedDecision
import persona.core.domain.tasks.openAsk
import persona.core.domain.tasks.ownerDeliveryApproval
import persona.core.domain.tasks.ownerRequestElsewhere
import persona.core.domain.tasks.reviewState
import java.time.Instant
import java.time.ZoneId
import java.util.Locale

private const val MINUTE_MILLIS = 60_000L
private const val HOUR_MILLIS = 3_600_000L
private const val DAY_MILLIS = 24L * HOUR_MILLIS
private const val TURN_BUFFER_MILLIS = 50L
private const val MONTH_DAY_NUMERIC_TIME_24 = "MdHHmm"
private const val TIME_PART_SEPARATOR = " \u00B7 "

/** Clock source for [NeedsYouTimeLine]; overridden in tests for deterministic rendering. */
internal val LocalNeedsYouClock = staticCompositionLocalOf<() -> Instant> { { Instant.now() } }

/**
 * When a Needs you row started waiting ([since]), whether that was a question being asked ([asked]), and its
 * [deadline] with whether it keeps waiting past it ([holds]: a decision whose recommendation is never taken by
 * default). Mirrors `web/src/lib/needs-you-time.ts` (#18758).
 */
internal data class NeedsYouTime(
    val since: Instant? = null,
    val asked: Boolean = false,
    val deadline: Instant? = null,
    val holds: Boolean = false,
)

/** Emphasis tone of one part of the time line: [Soon] under an hour before the deadline, [Overdue] past it. */
internal enum class NeedsYouTimeTone { Default, Soon, Overdue }

/** One formatted segment of the Needs you time line plus its exact full timestamp when applicable. */
internal data class NeedsYouTimePart(
    val text: String,
    val tone: NeedsYouTimeTone = NeedsYouTimeTone.Default,
    val exactTime: String? = null,
)

/**
 * The times a Needs you row shows, or null when it has no trustworthy timestamp. A task's live card leads (the row
 * shows that card), with its own deadline when present; then its open ask (for an expired `ask_user` to-do, the
 * question's own `asked_at`, never the to-do's creation time); then a review-raised decision's round. A personal
 * verification (`user_check`) goes by its latest review, else its Pass ask round.
 */
internal fun needsYouTime(entry: NeedsYouEntry): NeedsYouTime? = when (entry) {
    is NeedsYouEntry.Plan -> planTime(entry.plan)
    is NeedsYouEntry.Message -> messageTime(entry.item)
    is NeedsYouEntry.Agent -> entry.asks.firstOrNull()?.let(::interactionTime)
    is NeedsYouEntry.Task -> if (entry.asks.isNotEmpty()) interactionTime(entry.asks.first()) else todoNeedsYouTime(entry.todo)
}

/**
 * The times a Needs you or To verify tray task row shows, mirroring Web `AssistantTrayContents.tsx:225-227`:
 * a delivery-approval row (`ownerDeliveryApproval`) omits the waiting time unless it also carries a live card
 * (`entry.asks`) or an open, non-deferred `decide` ask in this conversation, so an earlier review or acceptance
 * timestamp is never misattributed to the delivery hold.
 */
internal fun needsYouTaskRowTime(
    entry: NeedsYouEntry.Task,
    conversation: String? = null,
    isMain: Boolean = false,
): NeedsYouTime? {
    val todo = entry.todo
    if (todo.ownerDeliveryApproval() && entry.asks.isEmpty()) {
        val approvalElsewhere = conversation != null && todo.ownerRequestElsewhere(conversation, isMain)
        val openDecision = !approvalElsewhere &&
            !todo.isDone &&
            !todo.isCancelled &&
            !todo.decisionDismissed() &&
            todo.activeDecisionLater() == null &&
            (todo.openAsk?.outcome == "decide" || todo.isBlockedDecision)
        if (!openDecision) return null
    }
    return needsYouTime(entry)
}

/**
 * A card's times: when it was raised and its hub-provided deadline (an `ask_user` card's own deadline holding past
 * it when irreversible, a terminal dialog's `deadline_at`, or a delegated question's `delegate.deadline`). Never
 * treats a card's `expires_at` expiry as a deadline.
 */
internal fun interactionTime(ix: Interaction): NeedsYouTime? {
    val rawDirectDeadline = ix.deadline?.takeIf(String::isNotBlank)
    val directDeadline = parseTime(rawDirectDeadline)
    val deadline = if (rawDirectDeadline != null) {
        directDeadline
    } else {
        parseTime(ix.dialog?.deadlineAt) ?: parseTime(ix.delegate?.deadline)
    }
    return trustedTime(
        since = parseTime(ix.createdAt),
        asked = ix.kind == "question",
        deadline = deadline,
        holds = directDeadline != null && ix.reversible == false,
    )
}

internal fun planTime(plan: TaskPlan): NeedsYouTime? =
    trustedTime(since = parseTime(plan.createdAt), asked = false, deadline = null, holds = false)

internal fun messageTime(item: FeedItem): NeedsYouTime? =
    trustedTime(since = parseTime(item.at), asked = false, deadline = null, holds = false)

internal fun todoNeedsYouTime(todo: Todo): NeedsYouTime? {
    val ask = todo.openAsk
    val review = todo.supervision?.reviews?.lastOrNull()?.at
    return when {
        todo.reviewState == "user_check" -> trustedTime(
            since = parseTime(review?.takeIf(String::isNotBlank) ?: ask?.askedAt),
            asked = false,
            deadline = parseTime(ask?.deadline),
            holds = ask?.default == "never",
        )
        ask != null -> trustedTime(
            since = parseTime(ask.askedAt),
            asked = ask.outcome == "decide",
            deadline = parseTime(ask.deadline),
            holds = ask.default == "never",
        )
        todo.supervision?.state == "needs_user" -> {
            val round = listOf(review, todo.decisionReview?.reviewAt, todo.ask?.askedAt)
                .firstOrNull { !it.isNullOrBlank() }
            trustedTime(
                since = parseTime(round),
                asked = true,
                deadline = null,
                holds = false,
            )
        }
        else -> null
    }
}

private fun trustedTime(
    since: Instant?,
    asked: Boolean,
    deadline: Instant?,
    holds: Boolean,
): NeedsYouTime? {
    if (since == null && deadline == null) return null
    return NeedsYouTime(
        since = since,
        asked = asked,
        deadline = deadline,
        holds = deadline != null && holds,
    )
}

/** Next deadline turn after [nowMillis] (1 hour before, 1 minute before, and the deadline itself), or null. */
internal fun nextNeedsYouTimeTurnMillis(deadline: Instant?, nowMillis: Long): Long? {
    val at = deadline?.toEpochMilli() ?: return null
    val turns = longArrayOf(at - HOUR_MILLIS, at - MINUTE_MILLIS, at)
    return turns.firstOrNull { it > nowMillis }
}

/** Milliseconds until the next clock refresh: once a minute, or sooner for an upcoming deadline turn. */
internal fun nextNeedsYouTimeDelayMillis(deadline: Instant?, nowMillis: Long): Long {
    val turn = nextNeedsYouTimeTurnMillis(deadline, nowMillis)
    val untilTurn = if (turn != null) (turn - nowMillis).coerceAtLeast(0L) else Long.MAX_VALUE
    return minOf(MINUTE_MILLIS, untilTurn) + TURN_BUFFER_MILLIS
}

/** The formatted parts of a row's time line, in order: when it started waiting, then its deadline. */
internal fun needsYouTimeParts(
    time: NeedsYouTime,
    resources: Resources,
    locale: Locale,
    now: Instant,
    zone: ZoneId = ZoneId.systemDefault(),
): List<NeedsYouTimePart> {
    val parts = mutableListOf<NeedsYouTimePart>()
    val nowMs = now.toEpochMilli()
    time.since?.let { since ->
        val at = formatWaitingSince(since, nowMs, resources, locale, zone)
        val text = if (time.asked) resources.getString(R.string.chat_tray_needs_time_asked, at) else at
        parts += NeedsYouTimePart(
            text = text,
            tone = NeedsYouTimeTone.Default,
            exactTime = LocalizedFormats.format(since, LocalizedFormats.DATE_TIME, locale, zone),
        )
    }
    time.deadline?.let { deadline ->
        val leftMs = deadline.toEpochMilli() - nowMs
        val exact = LocalizedFormats.format(deadline, LocalizedFormats.DATE_TIME, locale, zone)
        when {
            leftMs <= 0L -> {
                val overdueMs = -leftMs
                val text = if (overdueMs < MINUTE_MILLIS) {
                    resources.getString(R.string.chat_tray_needs_time_just_overdue)
                } else {
                    resources.getString(R.string.chat_tray_needs_time_overdue, formatSpan(overdueMs, resources))
                }
                parts += NeedsYouTimePart(text = text, tone = NeedsYouTimeTone.Overdue, exactTime = exact)
                if (time.holds) {
                    parts += NeedsYouTimePart(
                        text = resources.getString(R.string.chat_tray_needs_time_still_waiting),
                        tone = NeedsYouTimeTone.Overdue,
                    )
                }
            }
            leftMs < HOUR_MILLIS -> {
                val text = if (leftMs < MINUTE_MILLIS) {
                    resources.getString(R.string.chat_tray_needs_time_left_under_minute)
                } else {
                    resources.getString(R.string.chat_tray_needs_time_left, formatSpan(leftMs, resources))
                }
                parts += NeedsYouTimePart(text = text, tone = NeedsYouTimeTone.Soon, exactTime = exact)
            }
            else -> {
                val dueClock = formatDueClock(deadline, now, resources, locale, zone)
                parts += NeedsYouTimePart(
                    text = resources.getString(R.string.chat_tray_needs_time_due, dueClock),
                    tone = NeedsYouTimeTone.Default,
                    exactTime = exact,
                )
            }
        }
    }
    return parts
}

/** Exact full timestamp summary for long-press feedback and accessibility state description. */
internal fun needsYouExactTimeSummary(parts: List<NeedsYouTimePart>): String? =
    parts.mapNotNull { it.exactTime?.takeIf(String::isNotBlank) }
        .distinct()
        .joinToString(TIME_PART_SEPARATOR)
        .ifEmpty { null }

private fun formatWaitingSince(
    since: Instant,
    nowMs: Long,
    resources: Resources,
    locale: Locale,
    zone: ZoneId,
): String {
    val elapsedMs = nowMs - since.toEpochMilli()
    if (elapsedMs < DAY_MILLIS) {
        val seconds = if (elapsedMs <= 0L) 0L else (elapsedMs + 500L) / 1_000L
        if (seconds < 45L) return resources.getString(R.string.chat_tray_needs_time_just_now)
        val minutes = ((seconds + 30L) / 60L).toInt()
        if (minutes < 60) {
            return resources.getQuantityString(R.plurals.chat_tray_needs_time_minutes_ago, minutes, minutes)
        }
        val hours = ((seconds + 1_800L) / 3_600L).toInt()
        if (hours < 24) {
            return resources.getQuantityString(R.plurals.chat_tray_needs_time_hours_ago, hours, hours)
        }
    }
    return LocalizedFormats.format24(since, MONTH_DAY_NUMERIC_TIME_24, locale, zone)
}

private fun formatSpan(ms: Long, resources: Resources): String {
    val minutes = maxOf(1, ((ms + 30_000L) / MINUTE_MILLIS).toInt())
    if (minutes < 60) {
        return resources.getQuantityString(R.plurals.chat_tray_needs_time_span_minutes, minutes, minutes)
    }
    val hours = ((ms + HOUR_MILLIS / 2) / HOUR_MILLIS).toInt()
    if (hours < 24) {
        return resources.getQuantityString(R.plurals.chat_tray_needs_time_span_hours, hours, hours)
    }
    val days = ((ms + DAY_MILLIS / 2) / DAY_MILLIS).toInt()
    return resources.getQuantityString(R.plurals.chat_tray_needs_time_span_days, days, days)
}

private fun formatDueClock(
    deadline: Instant,
    now: Instant,
    resources: Resources,
    locale: Locale,
    zone: ZoneId,
): String {
    val hm = LocalizedFormats.format24(deadline, LocalizedFormats.TIME_24, locale, zone)
    val sameDay = deadline.atZone(zone).toLocalDate() == now.atZone(zone).toLocalDate()
    if (sameDay) return hm
    val date = LocalizedFormats.format(deadline, LocalizedFormats.MONTH_DAY, locale, zone)
    return resources.getString(R.string.chat_tray_needs_time_date_time, date, hm)
}

/**
 * Secondary time line on a Needs you row (#18758): when it started waiting, then its deadline (amber within the
 * last hour, red past it, plus "still waiting for you" when never taken by default). Wraps cleanly onto a second
 * line on narrow phones so overdue warnings are never silently truncated.
 */
@Composable
internal fun NeedsYouTimeLine(
    time: NeedsYouTime,
    modifier: Modifier = Modifier,
    testTag: String? = null,
) {
    val clock = LocalNeedsYouClock.current
    val now by produceState(initialValue = clock(), time.since, time.deadline, clock) {
        value = clock()
        while (true) {
            delay(nextNeedsYouTimeDelayMillis(time.deadline, value.toEpochMilli()))
            value = clock()
        }
    }
    val resources = LocalResources.current
    val locale = currentLocale
    val zone = ZoneId.systemDefault()
    val parts = remember(time, now, resources, locale, zone) {
        needsYouTimeParts(time, resources, locale, now, zone)
    }
    if (parts.isEmpty()) return
    val palette = PersonaTheme.palette
    val exactSummary = remember(parts) { needsYouExactTimeSummary(parts) }
    val annotated = remember(parts, palette.ink3, palette.cautionText, palette.danger.text) {
        buildAnnotatedString {
            parts.forEachIndexed { index, part ->
                if (index > 0) append(TIME_PART_SEPARATOR)
                val color = when (part.tone) {
                    NeedsYouTimeTone.Default -> palette.ink3
                    NeedsYouTimeTone.Soon -> palette.cautionText
                    NeedsYouTimeTone.Overdue -> palette.danger.text
                }
                withStyle(SpanStyle(color = color)) {
                    append(part.text)
                }
            }
        }
    }
    Text(
        text = annotated,
        style = PersonaTheme.type.micro,
        color = palette.ink3,
        maxLines = 2,
        overflow = TextOverflow.Ellipsis,
        modifier = modifier
            .then(if (testTag != null) Modifier.testTag(testTag) else Modifier)
            .semantics {
                if (exactSummary != null) stateDescription = exactSummary
            },
    )
}
