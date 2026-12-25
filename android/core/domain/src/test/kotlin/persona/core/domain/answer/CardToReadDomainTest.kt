package persona.core.domain.answer

import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.DialogOption
import persona.core.contracts.Elicitation
import persona.core.contracts.Interaction
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.contracts.ScreenDialog
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.domain.ChatTaps
import persona.core.domain.sort.canAnswerInteraction
import persona.core.domain.tasks.ownerPendingCards
import java.time.Instant

/**
 * Cards marked `terminal_only` (#41220) are read-only across every entry, never offer Always or quick-allow,
 * stay visible as owner-pending cards (unlike supervisor-held cards), and parse both structured and flattened
 * multi-question payloads cleanly.
 */
class CardToReadDomainTest {
    private val now = Instant.parse("2026-12-25T10:00:00Z")

    private val orcaPermission = Interaction(
        id = "ix-orca-perm",
        machineId = "box",
        sessionId = "s1",
        kind = "permission",
        toolName = "Bash",
        toolInput = buildJsonObject { put("command", "git status") },
        alwaysHonored = true,
        alwaysLabel = "Always allow",
        terminalOnly = true,
        answerIn = "orca",
    )

    private val orcaPlan = Interaction(
        id = "ix-orca-plan",
        machineId = "box",
        sessionId = "s1",
        kind = "plan",
        plan = "1. Read spec\n2. Implement fix",
        terminalOnly = true,
        answerIn = "orca",
    )

    private val orcaQuestion = Interaction(
        id = "ix-orca-q",
        machineId = "box",
        sessionId = "s1",
        kind = "question",
        canCancel = true,
        questions = listOf(
            Question(
                question = "Which branch?",
                options = listOf(QuestionOption("main"), QuestionOption("release")),
            ),
        ),
        terminalOnly = true,
        answerIn = "orca",
    )

    private val terminalScreen = Interaction(
        id = "ix-term-screen",
        machineId = "box",
        sessionId = "s1",
        kind = "screen",
        dialog = ScreenDialog(
            question = "Review hooks?",
            options = listOf(DialogOption("1", "Yes"), DialogOption("2", "No")),
        ),
        terminalOnly = true,
    )

    private val terminalElicitation = Interaction(
        id = "ix-term-form",
        machineId = "box",
        sessionId = "s1",
        kind = "elicitation",
        elicitation = Elicitation(mode = "form", message = "Provide input"),
        terminalOnly = true,
    )

    @Test fun answerBuilderBlocksEveryActionAcrossEveryEntryForTerminalOnlyCards() {
        val cards = listOf(orcaPermission, orcaPlan, orcaQuestion, terminalScreen, terminalElicitation)
        for (card in cards) {
            for (entry in AnswerEntry.entries) {
                val ctx = AnswerContext(entry = entry, fullPlanRead = true)
                for (action in AnswerAction.entries) {
                    val res = AnswerBuilder.build(
                        card,
                        action,
                        AnswerDraft(option = "1", optionIndex = 0, text = "ok", keys = listOf("1")),
                        ctx,
                    )
                    assertFalse("${card.kind}/$entry/$action must be blocked", res.allowed)
                    assertNull("${card.kind}/$entry/$action must produce no resolution", res.resolution)
                }
            }
        }
    }

    @Test fun chatTapsSessionCapabilityAndQuickAllowGatesRefuseTerminalOnlyCards() {
        val taps = ChatTaps()
        val pending = listOf(orcaPermission, orcaQuestion)
        assertFalse(taps.answerable(orcaPermission, now))
        assertFalse(taps.canTap(orcaPermission, pending, now))
        assertFalse(taps.answerable(orcaQuestion, now))
        assertFalse(taps.canInterrupt(orcaQuestion.copy(answerDelivery = "queued", canInterruptAnswer = true), pending, now))

        val approvableSession = Session(
            machineId = "box",
            sessionId = "s1",
            agent = "claude",
            status = "blocked",
            capabilities = SessionCapabilities(read = true, send = true, approve = true, answerQuestions = true),
        )
        assertFalse(approvableSession.canAnswerInteraction(orcaPermission))
        assertFalse(approvableSession.canAnswerInteraction(orcaQuestion))
        assertTrue(approvableSession.canAnswerInteraction(orcaPermission.copy(terminalOnly = null, answerIn = null)))

        assertFalse(orcaPermission.offersAlways)
        assertTrue(orcaPermission.blocksQuickAllow)
    }

    @Test fun ownerPendingCardsRetainsTerminalOnlyCardsForCountsAndNeedsYou() {
        val held = orcaPermission.copy(id = "ix-held", delegating = true, terminalOnly = null, answerIn = null)
        val retained = listOf(orcaPermission, held, orcaQuestion).ownerPendingCards()
        assertEquals(listOf("ix-orca-perm", "ix-orca-q"), retained.map { it.id })
    }

    @Test fun answerInDisplayNameResolvesKnownEngineAndFallsBackForUnknown() {
        assertEquals("Orca", orcaPermission.answerInDisplayName)
        assertEquals("Orca", orcaPermission.copy(answerIn = " ORCA ").answerInDisplayName)
        assertNull(orcaPermission.copy(answerIn = "unknown-app").answerInDisplayName)
        assertNull(orcaPermission.copy(answerIn = null).answerInDisplayName)
        assertNull(orcaPermission.copy(terminalOnly = false, answerIn = "orca").answerInDisplayName)
    }

    @Test fun parsesStructuredAndFlattenedMultiQuestionPayloadsCleanly() {
        val flattened = listOf(
            Question(
                question = listOf(
                    "1. Which target?",
                    "• staging — Preview cluster",
                    "• production",
                    "",
                    "2. Run migrations?",
                    "• Yes (Recommended) — Apply schema changes",
                    "• No",
                    "",
                    "3. Notify team?",
                    "• Slack",
                    "• Email",
                ).joinToString("\n"),
                options = emptyList(),
            ),
        )
        val blocks = parseReadOnlyQuestions(flattened)
        assertEquals(3, blocks.size)
        assertEquals("1. Which target?", blocks[0].question)
        assertEquals(
            listOf(QuestionOption("staging", "Preview cluster"), QuestionOption("production")),
            blocks[0].options,
        )
        assertEquals("2. Run migrations?", blocks[1].question)
        assertEquals(
            listOf(QuestionOption("Yes (Recommended)", "Apply schema changes"), QuestionOption("No")),
            blocks[1].options,
        )
        assertEquals("3. Notify team?", blocks[2].question)
        assertEquals(listOf(QuestionOption("Slack"), QuestionOption("Email")), blocks[2].options)

        assertEquals("1. Which target?", firstQuestionPrompt(flattened))

        val flattenedCard = orcaQuestion.copy(questions = flattened)
        assertEquals("Which target?", flattenedCard.askWords()?.shown)

        // Plain multi-line single question without bullets stays a single block.
        val multilineSingle = listOf(Question(question = "Line one\nLine two", options = emptyList()))
        val singleBlocks = parseReadOnlyQuestions(multilineSingle)
        assertEquals(1, singleBlocks.size)
        assertEquals("Line one\nLine two", singleBlocks[0].question)

        // Multiple structured questions pass through unchanged.
        val structured = listOf(
            Question(question = "Q1", header = "Scope", options = listOf(QuestionOption("A"))),
            Question(question = "Q2", options = listOf(QuestionOption("B"))),
        )
        val structuredBlocks = parseReadOnlyQuestions(structured)
        assertEquals(2, structuredBlocks.size)
        assertEquals("Scope", structuredBlocks[0].header)
        assertEquals("Q1", firstQuestionPrompt(structured))
    }
}
