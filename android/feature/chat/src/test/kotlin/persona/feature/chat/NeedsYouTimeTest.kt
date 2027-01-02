package persona.feature.chat

import android.content.Context
import android.content.res.Configuration
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.DecisionReview
import persona.core.contracts.Delegate
import persona.core.contracts.FeedItem
import persona.core.contracts.Interaction
import persona.core.contracts.ScreenDialog
import persona.core.contracts.Session
import persona.core.contracts.Supervision
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskReview
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDecisionLater
import persona.core.contracts.TodoDelivery
import persona.core.domain.tasks.NeedsYouEntry
import persona.core.domain.tasks.TriageStatus
import persona.core.domain.tasks.assistantEntries
import java.time.Instant
import java.time.ZoneOffset
import java.util.Locale

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], application = QuestionTestApplication::class)
class NeedsYouTimeTest {
    private val now = Instant.parse("2026-11-10T09:00:00Z")
    private val utc = ZoneOffset.UTC

    private fun todo(
        id: String = "t1",
        createdAt: String? = "2026-11-10T08:59:00Z",
        updatedAt: String? = "2026-11-10T08:59:00Z",
        ask: TodoAsk? = null,
        supervision: Supervision? = null,
        decisionReview: DecisionReview? = null,
        delivery: TodoDelivery? = null,
    ) = Todo(
        id = id,
        title = "Release",
        origin = "main",
        createdAt = createdAt,
        updatedAt = updatedAt,
        ask = ask,
        supervision = supervision,
        decisionReview = decisionReview,
        delivery = delivery,
    )

    private fun taskEntry(
        todo: Todo = todo(),
        asks: List<Interaction> = emptyList(),
    ) = NeedsYouEntry.Task(todo = todo, status = TriageStatus.NeedsYou, asks = asks)

    private fun resourcesFor(locale: Locale) =
        ApplicationProvider.getApplicationContext<Context>().let { base ->
            val config = Configuration(base.resources.configuration).apply { setLocale(locale) }
            base.createConfigurationContext(config).resources
        }

    @Test fun cardLeadsOverTaskAndQuestionMarksAsked() {
        val question = Interaction(
            id = "i1",
            machineId = "mac",
            sessionId = "s1",
            kind = "question",
            createdAt = "2026-11-10T08:30:00Z",
        )
        assertEquals(
            NeedsYouTime(since = Instant.parse("2026-11-10T08:30:00Z"), asked = true, deadline = null, holds = false),
            needsYouTime(taskEntry(asks = listOf(question))),
        )
        val agent = NeedsYouEntry.Agent(
            session = Session("mac", "s1", title = "Agent", status = "blocked"),
            asks = listOf(question.copy(kind = "permission")),
        )
        assertEquals(
            NeedsYouTime(since = Instant.parse("2026-11-10T08:30:00Z"), asked = false, deadline = null, holds = false),
            needsYouTime(agent),
        )
    }

    @Test fun liveCardDeadlinesCoverAskUserDialogAndDelegateNeverExpiry() {
        val irreversibleAsk = Interaction(
            id = "i1",
            machineId = "mac",
            sessionId = "s1",
            kind = "question",
            createdAt = "2026-11-10T08:30:00Z",
            deadline = "2026-11-10T09:20:00Z",
            reversible = false,
            expiresAt = "2026-11-10T09:05:00Z",
        )
        assertEquals(
            NeedsYouTime(
                since = Instant.parse("2026-11-10T08:30:00Z"),
                asked = true,
                deadline = Instant.parse("2026-11-10T09:20:00Z"),
                holds = true,
            ),
            interactionTime(irreversibleAsk),
        )
        assertFalse(interactionTime(irreversibleAsk.copy(reversible = true))!!.holds)

        val screen = Interaction(
            id = "i2",
            machineId = "mac",
            sessionId = "s1",
            kind = "screen",
            createdAt = "2026-11-10T08:59:00Z",
            dialog = ScreenDialog(question = "Proceed?", deadlineAt = "2026-11-10T09:01:30Z"),
            expiresAt = "2026-11-10T09:30:00Z",
        )
        assertEquals(
            NeedsYouTime(
                since = Instant.parse("2026-11-10T08:59:00Z"),
                asked = false,
                deadline = Instant.parse("2026-11-10T09:01:30Z"),
                holds = false,
            ),
            interactionTime(screen),
        )

        val delegated = Interaction(
            id = "i3",
            machineId = "mac",
            sessionId = "s1",
            kind = "question",
            createdAt = "2026-11-10T08:00:00Z",
            reversible = false,
            delegate = Delegate(what = "Ship?", deadline = "2026-11-11T08:00:00Z"),
            expiresAt = "2026-11-10T09:30:00Z",
        )
        assertEquals(
            NeedsYouTime(
                since = Instant.parse("2026-11-10T08:00:00Z"),
                asked = true,
                deadline = Instant.parse("2026-11-11T08:00:00Z"),
                holds = false,
            ),
            interactionTime(delegated),
        )

        // Card expiry is never treated as a deadline.
        val expiringPermission = Interaction(
            id = "i4",
            machineId = "mac",
            sessionId = "s1",
            kind = "permission",
            createdAt = "2026-11-10T08:48:00Z",
            expiresAt = "2026-11-10T09:05:00Z",
        )
        val expiringResult = interactionTime(expiringPermission)
        assertEquals(Instant.parse("2026-11-10T08:48:00Z"), expiringResult?.since)
        assertNull(expiringResult?.deadline)
        assertFalse(expiringResult?.holds ?: true)

        // A card with only expires_at and no created_at has no trustworthy time.
        assertNull(interactionTime(expiringPermission.copy(createdAt = null)))
    }

    @Test fun expiredAskTodoUsesAskedAtAndDeadlineNotTodoCreatedAt() {
        val ask = TodoAsk(
            outcome = "decide",
            verdict = "Merge?",
            askedAt = "2026-11-08T14:05:00Z",
            deadline = "2026-11-10T08:00:00Z",
            default = "never",
        )
        assertEquals(
            NeedsYouTime(
                since = Instant.parse("2026-11-08T14:05:00Z"),
                asked = true,
                deadline = Instant.parse("2026-11-10T08:00:00Z"),
                holds = true,
            ),
            needsYouTime(taskEntry(todo(createdAt = "2026-11-10T08:59:00Z", ask = ask))),
        )
        // Non-decide ask still uses askedAt without "asked" phrasing.
        assertEquals(
            NeedsYouTime(
                since = Instant.parse("2026-11-08T14:05:00Z"),
                asked = false,
                deadline = Instant.parse("2026-11-10T08:00:00Z"),
                holds = false,
            ),
            needsYouTime(taskEntry(todo(ask = ask.copy(outcome = "done", default = "taken")))),
        )
    }

    @Test fun planMessageVerificationAndReviewRaisedDecisionUseOwnTimes() {
        val plan = TaskPlan(id = "p1", conversation = "main", state = "open", createdAt = "2026-11-10T08:00:00Z")
        assertEquals(Instant.parse("2026-11-10T08:00:00Z"), needsYouTime(NeedsYouEntry.Plan(plan))?.since)

        val msg = FeedItem(id = "m1", conversation = "main", kind = "message", at = "2026-11-10T07:00:00Z")
        assertEquals(Instant.parse("2026-11-10T07:00:00Z"), needsYouTime(NeedsYouEntry.Message(msg))?.since)

        // Personal verification: latest review wins over an older kept Pass ask.
        val verifyWithReview = todo(
            ask = TodoAsk(verdict = "Please verify", askedAt = "2026-11-08T06:00:00Z"),
            supervision = Supervision(
                supervisor = "main",
                state = "user_check",
                reviews = listOf(TaskReview(at = "2026-11-10T06:00:00Z", verdict = "accepted")),
            ),
        )
        assertEquals(
            NeedsYouTime(since = Instant.parse("2026-11-10T06:00:00Z"), asked = false, deadline = null, holds = false),
            needsYouTime(taskEntry(verifyWithReview)),
        )
        // Personal verification without reviews falls back to Pass ask round.
        val verifyAskOnly = verifyWithReview.copy(supervision = Supervision(supervisor = "main", state = "user_check"))
        assertEquals(Instant.parse("2026-11-08T06:00:00Z"), needsYouTime(taskEntry(verifyAskOnly))?.since)

        // Review-raised decision without structured ask.
        val reviewDecision = todo(
            supervision = Supervision(
                supervisor = "main",
                state = "needs_user",
                reviews = listOf(TaskReview(at = "2026-11-10T07:30:00Z", verdict = "needs_user")),
            ),
        )
        assertEquals(
            NeedsYouTime(since = Instant.parse("2026-11-10T07:30:00Z"), asked = true, deadline = null, holds = false),
            needsYouTime(taskEntry(reviewDecision)),
        )
        val decisionReviewOnly = todo(
            supervision = Supervision(supervisor = "main", state = "needs_user"),
            decisionReview = DecisionReview(reviewAt = "2026-11-10T07:40:00Z"),
        )
        assertEquals(Instant.parse("2026-11-10T07:40:00Z"), needsYouTime(taskEntry(decisionReviewOnly))?.since)
    }

    @Test fun rowsWithoutTrustworthyTimeReturnNull() {
        assertNull(needsYouTime(taskEntry(todo())))
        assertNull(
            needsYouTime(
                NeedsYouEntry.Agent(
                    session = Session("mac", "s1", title = "Agent", status = "blocked"),
                    asks = listOf(Interaction("i1", "mac", "s1", kind = "plan", createdAt = "not a time")),
                ),
            ),
        )
        assertNull(
            interactionTime(
                Interaction("i2", "mac", "s1", kind = "permission", createdAt = "0001-01-01T00:00:00Z"),
            ),
        )
        assertNull(needsYouTime(NeedsYouEntry.Plan(TaskPlan(id = "p1", conversation = "main", state = "open"))))
        assertNull(needsYouTime(NeedsYouEntry.Message(FeedItem(id = "m1", conversation = "main", kind = "message"))))
    }

    @Test fun formatsWaitingAndDeadlinesAcrossEnglishChineseAndJapanese() {
        val en = resourcesFor(Locale.ENGLISH)
        val zh = resourcesFor(Locale.SIMPLIFIED_CHINESE)
        val ja = resourcesFor(Locale.JAPANESE)

        // Waiting since within a day: just now, minutes, hours.
        val justNow = NeedsYouTime(since = Instant.parse("2026-11-10T08:59:30Z"), asked = false)
        assertEquals("Just now", needsYouTimeParts(justNow, en, Locale.ENGLISH, now, utc).single().text)
        assertEquals("刚刚", needsYouTimeParts(justNow, zh, Locale.SIMPLIFIED_CHINESE, now, utc).single().text)
        assertEquals("たった今", needsYouTimeParts(justNow, ja, Locale.JAPANESE, now, utc).single().text)

        val asked12m = NeedsYouTime(since = Instant.parse("2026-11-10T08:48:00Z"), asked = true)
        assertEquals("asked 12 minutes ago", needsYouTimeParts(asked12m, en, Locale.ENGLISH, now, utc).single().text)
        assertEquals("12 分钟前问的", needsYouTimeParts(asked12m, zh, Locale.SIMPLIFIED_CHINESE, now, utc).single().text)
        assertEquals("12 分前に質問", needsYouTimeParts(asked12m, ja, Locale.JAPANESE, now, utc).single().text)

        val card3h = NeedsYouTime(since = Instant.parse("2026-11-10T06:00:00Z"), asked = false)
        assertEquals("3 hours ago", needsYouTimeParts(card3h, en, Locale.ENGLISH, now, utc).single().text)
        assertEquals("3 小时前", needsYouTimeParts(card3h, zh, Locale.SIMPLIFIED_CHINESE, now, utc).single().text)
        assertEquals("3 時間前", needsYouTimeParts(card3h, ja, Locale.JAPANESE, now, utc).single().text)

        // Past 1 day switches to month/day + 24h time (and never says "24 hours ago" at 23h40m).
        val pastDay = NeedsYouTime(since = Instant.parse("2026-11-08T14:05:00Z"), asked = true)
        val enPast = needsYouTimeParts(pastDay, en, Locale.ENGLISH, now, utc).single()
        assertTrue("Expected month/day and 14:05 in '${enPast.text}'", enPast.text.startsWith("asked ") && enPast.text.contains("14:05"))
        assertNotNull(enPast.exactTime)
        val zhPast = needsYouTimeParts(pastDay, zh, Locale.SIMPLIFIED_CHINESE, now, utc).single()
        assertTrue("Expected zh asked format in '${zhPast.text}'", zhPast.text.endsWith("问的") && zhPast.text.contains("14:05"))
        val jaPast = needsYouTimeParts(pastDay, ja, Locale.JAPANESE, now, utc).single()
        assertTrue("Expected ja asked format in '${jaPast.text}'", jaPast.text.endsWith("に質問") && jaPast.text.contains("14:05"))
        val nearDay = NeedsYouTime(since = Instant.parse("2026-11-09T09:20:00Z"), asked = false)
        assertFalse(needsYouTimeParts(nearDay, en, Locale.ENGLISH, now, utc).single().text.contains("24"))

        // Deadline >= 1h ahead (same day vs another day): plain default tone.
        val due1h = NeedsYouTime(deadline = Instant.parse("2026-11-10T10:00:00Z"))
        assertEquals(listOf("due 10:00" to NeedsYouTimeTone.Default), needsYouTimeParts(due1h, en, Locale.ENGLISH, now, utc).map { it.text to it.tone })
        assertEquals(listOf("截止 10:00" to NeedsYouTimeTone.Default), needsYouTimeParts(due1h, zh, Locale.SIMPLIFIED_CHINESE, now, utc).map { it.text to it.tone })
        assertEquals(listOf("期限 10:00" to NeedsYouTimeTone.Default), needsYouTimeParts(due1h, ja, Locale.JAPANESE, now, utc).map { it.text to it.tone })

        val dueTomorrow = NeedsYouTime(deadline = Instant.parse("2026-11-11T08:00:00Z"))
        val dueTomorrowEn = needsYouTimeParts(dueTomorrow, en, Locale.ENGLISH, now, utc).single()
        assertTrue("Expected date and 08:00 in '${dueTomorrowEn.text}'", dueTomorrowEn.text.startsWith("due ") && dueTomorrowEn.text.contains("08:00"))
        assertEquals(NeedsYouTimeTone.Default, dueTomorrowEn.tone)

        // Deadline < 1h ahead: amber Soon tone.
        val left40m = NeedsYouTime(deadline = Instant.parse("2026-11-10T09:40:00Z"))
        assertEquals(listOf("40 min left" to NeedsYouTimeTone.Soon), needsYouTimeParts(left40m, en, Locale.ENGLISH, now, utc).map { it.text to it.tone })
        assertEquals(listOf("还剩 40 分钟" to NeedsYouTimeTone.Soon), needsYouTimeParts(left40m, zh, Locale.SIMPLIFIED_CHINESE, now, utc).map { it.text to it.tone })
        assertEquals(listOf("残り 40 分" to NeedsYouTimeTone.Soon), needsYouTimeParts(left40m, ja, Locale.JAPANESE, now, utc).map { it.text to it.tone })

        // Under a minute before deadline: never rounded up to 1 min.
        val left3s = NeedsYouTime(deadline = Instant.parse("2026-11-10T09:00:03Z"))
        assertEquals(listOf("under a minute left" to NeedsYouTimeTone.Soon), needsYouTimeParts(left3s, en, Locale.ENGLISH, now, utc).map { it.text to it.tone })
        assertEquals(listOf("不到 1 分钟" to NeedsYouTimeTone.Soon), needsYouTimeParts(left3s, zh, Locale.SIMPLIFIED_CHINESE, now, utc).map { it.text to it.tone })
        assertEquals(listOf("残り 1 分未満" to NeedsYouTimeTone.Soon), needsYouTimeParts(left3s, ja, Locale.JAPANESE, now, utc).map { it.text to it.tone })

        // At or under a minute past deadline: "just past due".
        val justOverdue = NeedsYouTime(deadline = Instant.parse("2026-11-10T08:59:57Z"))
        assertEquals(listOf("just past due" to NeedsYouTimeTone.Overdue), needsYouTimeParts(justOverdue, en, Locale.ENGLISH, now, utc).map { it.text to it.tone })
        assertEquals(listOf("刚过截止" to NeedsYouTimeTone.Overdue), needsYouTimeParts(justOverdue, zh, Locale.SIMPLIFIED_CHINESE, now, utc).map { it.text to it.tone })
        assertEquals(listOf("期限を過ぎたところです" to NeedsYouTimeTone.Overdue), needsYouTimeParts(justOverdue, ja, Locale.JAPANESE, now, utc).map { it.text to it.tone })

        // Overdue with holds=false vs holds=true across all 3 locales.
        val overdue2d = NeedsYouTime(deadline = Instant.parse("2026-11-08T09:00:00Z"), holds = false)
        assertEquals(listOf("2 days past due" to NeedsYouTimeTone.Overdue), needsYouTimeParts(overdue2d, en, Locale.ENGLISH, now, utc).map { it.text to it.tone })
        assertEquals(listOf("已过截止 2 天" to NeedsYouTimeTone.Overdue), needsYouTimeParts(overdue2d, zh, Locale.SIMPLIFIED_CHINESE, now, utc).map { it.text to it.tone })
        assertEquals(listOf("期限を2 日過ぎています" to NeedsYouTimeTone.Overdue), needsYouTimeParts(overdue2d, ja, Locale.JAPANESE, now, utc).map { it.text to it.tone })

        val overdue1hHolds = NeedsYouTime(deadline = Instant.parse("2026-11-10T08:00:00Z"), holds = true)
        assertEquals(
            listOf("1 hr past due" to NeedsYouTimeTone.Overdue, "still waiting for you" to NeedsYouTimeTone.Overdue),
            needsYouTimeParts(overdue1hHolds, en, Locale.ENGLISH, now, utc).map { it.text to it.tone },
        )
        assertEquals(
            listOf("已过截止 1 小时" to NeedsYouTimeTone.Overdue, "仍在等你" to NeedsYouTimeTone.Overdue),
            needsYouTimeParts(overdue1hHolds, zh, Locale.SIMPLIFIED_CHINESE, now, utc).map { it.text to it.tone },
        )
        assertEquals(
            listOf("期限を1 時間過ぎています" to NeedsYouTimeTone.Overdue, "まだあなたを待っています" to NeedsYouTimeTone.Overdue),
            needsYouTimeParts(overdue1hHolds, ja, Locale.JAPANESE, now, utc).map { it.text to it.tone },
        )

        // Exact time summary joins distinct timestamps for since and deadline.
        val fullParts = needsYouTimeParts(
            NeedsYouTime(since = Instant.parse("2026-11-10T08:00:00Z"), asked = true, deadline = Instant.parse("2026-11-10T08:30:00Z"), holds = true),
            en,
            Locale.ENGLISH,
            now,
            utc,
        )
        val exactSummary = needsYouExactTimeSummary(fullParts)
        assertNotNull(exactSummary)
        assertTrue(exactSummary!!.contains(" \u00B7 "))
    }

    @Test fun nextTurnHitsHourMinuteAndDeadlineBoundaries() {
        val deadline = Instant.parse("2026-11-10T10:00:00Z")
        val deadlineMs = deadline.toEpochMilli()

        // 60m30s before deadline -> next turn is 1 hour before deadline (30s away).
        val beforeHour = deadlineMs - 3_630_000L
        assertEquals(deadlineMs - 3_600_000L, nextNeedsYouTimeTurnMillis(deadline, beforeHour))
        assertEquals(30_050L, nextNeedsYouTimeDelayMillis(deadline, beforeHour))

        // 90s before deadline -> next turn is 1 minute before deadline (30s away).
        val beforeMinute = deadlineMs - 90_000L
        assertEquals(deadlineMs - 60_000L, nextNeedsYouTimeTurnMillis(deadline, beforeMinute))
        assertEquals(30_050L, nextNeedsYouTimeDelayMillis(deadline, beforeMinute))

        // 20s before deadline -> next turn is the deadline itself (20s away).
        val beforeDeadline = deadlineMs - 20_000L
        assertEquals(deadlineMs, nextNeedsYouTimeTurnMillis(deadline, beforeDeadline))
        assertEquals(20_050L, nextNeedsYouTimeDelayMillis(deadline, beforeDeadline))

        // Past deadline -> no upcoming turn; falls back to 1 minute tick.
        assertNull(nextNeedsYouTimeTurnMillis(deadline, deadlineMs + 1_000L))
        assertEquals(60_050L, nextNeedsYouTimeDelayMillis(deadline, deadlineMs + 1_000L))
    }

    @Test fun needsYouOrderingStaysUnchangedWhenDeadlinesAndTimesArePresent() {
        val earlier = todo(
            id = "t-earlier",
            ask = TodoAsk(outcome = "decide", verdict = "First", askedAt = "2026-11-10T07:00:00Z"),
        )
        val later = todo(
            id = "t-later",
            ask = TodoAsk(outcome = "decide", verdict = "Second", askedAt = "2026-11-10T08:00:00Z"),
        )
        val withoutDeadlines = assistantEntries(
            conversation = "main",
            main = "main",
            todos = listOf(earlier, later),
            sessions = emptyList(),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now.toEpochMilli(),
        ).needsYou.map { it.key }
        val withDeadlines = assistantEntries(
            conversation = "main",
            main = "main",
            todos = listOf(
                earlier.copy(ask = earlier.ask?.copy(deadline = "2026-11-10T12:00:00Z", default = "taken")),
                later.copy(ask = later.ask?.copy(deadline = "2026-11-10T08:30:00Z", default = "never")),
            ),
            sessions = emptyList(),
            interactions = emptyList(),
            plans = emptyList(),
            feed = emptyList(),
            now = now.toEpochMilli(),
        ).needsYou.map { it.key }
        assertEquals(withoutDeadlines, withDeadlines)
    }

    @Test fun deliveryApprovalOmitsTimeUnlessOpenDecisionOrLiveCard() {
        val reviewAt = "2026-11-10T06:00:00Z"
        val askedAt = "2026-11-10T07:00:00Z"
        val deadlineAt = "2026-11-10T09:40:00Z"
        val delivery = TodoDelivery(state = "pr", gate = "Approve PR merge", unblock = "user")

        // 1. Delivery approval with historical review only -> null.
        val withHistory = todo(
            id = "d-history",
            delivery = delivery,
            supervision = Supervision(
                supervisor = "main",
                state = "needs_user",
                reviews = listOf(TaskReview(at = reviewAt, verdict = "needs_user")),
            ),
        )
        assertNull(needsYouTaskRowTime(taskEntry(withHistory), conversation = "main", isMain = true))

        // 2. Delivery approval with pending personal verification (`user_check` + non-decide `done` ask) -> null.
        val withVerify = todo(
            id = "d-verify",
            delivery = delivery,
            supervision = Supervision(
                supervisor = "main",
                state = "user_check",
                reviews = listOf(TaskReview(at = reviewAt, verdict = "accepted")),
            ),
            ask = TodoAsk(outcome = "done", verdict = "Ready to verify", askedAt = askedAt),
        )
        assertNull(needsYouTaskRowTime(taskEntry(withVerify), conversation = "main", isMain = true))

        // 3. Delivery approval WITH an open decide ask -> keeps decision time & deadline.
        val withDecision = todo(
            id = "d-decide",
            delivery = delivery,
            ask = TodoAsk(outcome = "decide", verdict = "Merge now?", askedAt = askedAt, deadline = deadlineAt, default = "taken"),
        )
        assertEquals(
            NeedsYouTime(since = Instant.parse(askedAt), asked = true, deadline = Instant.parse(deadlineAt), holds = false),
            needsYouTaskRowTime(taskEntry(withDecision), conversation = "main", isMain = true),
        )

        // 4. Delivery approval with dismissed or deferred decide ask -> null.
        val dismissed = withDecision.copy(
            decisionReview = DecisionReview(reviewAt = askedAt, dismissalId = "dismiss-1"),
        )
        assertNull(needsYouTaskRowTime(taskEntry(dismissed), conversation = "main", isMain = true))
        val deferred = withDecision.copy(
            decisionLater = TodoDecisionLater(roundAt = askedAt),
        )
        assertNull(needsYouTaskRowTime(taskEntry(deferred), conversation = "main", isMain = true))

        // 5. Delivery approval WITH a live card -> keeps the live card's time.
        val liveCard = Interaction(id = "ix-live", kind = "permission", createdAt = "2026-11-10T08:48:00Z")
        assertEquals(
            NeedsYouTime(since = Instant.parse("2026-11-10T08:48:00Z"), asked = false),
            needsYouTaskRowTime(taskEntry(withHistory, asks = listOf(liveCard)), conversation = "main", isMain = true),
        )

        // 6. Regular (non-delivery-approval) user_check task keeps its review/ask time.
        val plainVerify = withVerify.copy(id = "plain-verify", delivery = null)
        assertEquals(
            NeedsYouTime(since = Instant.parse(reviewAt), asked = false),
            needsYouTaskRowTime(taskEntry(plainVerify), conversation = "main", isMain = true),
        )
    }
}
