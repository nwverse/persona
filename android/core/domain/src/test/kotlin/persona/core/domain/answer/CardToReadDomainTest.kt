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
        val flattenedCard = orcaQuestion.copy(questions = flattened)
        val blocks = parseReadOnlyQuestions(flattenedCard)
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

        assertEquals("1. Which target?", flattenedCard.firstQuestionPrompt())
        assertEquals("Which target?", flattenedCard.askWords()?.shown)

        // Two free-text Orca questions (no options) and multiline prompts before bullets also match orcahost's form.
        val twoFreeText = orcaQuestion.copy(
            questions = listOf(Question(question = "1. Release name?\n\n2. Changelog notes?", options = emptyList())),
        )
        assertEquals(listOf("1. Release name?", "2. Changelog notes?"), parseReadOnlyQuestions(twoFreeText).map { it.question })

        val multilinePrompt = orcaQuestion.copy(
            questions = listOf(
                Question(
                    question = "1. Choose target:\nAffects staging only.\n• staging\n• prod\n\n2. Confirm?\n• Yes",
                    options = emptyList(),
                ),
            ),
        )
        val multiBlocks = parseReadOnlyQuestions(multilinePrompt)
        assertEquals(2, multiBlocks.size)
        assertEquals("1. Choose target:\nAffects staging only.", multiBlocks[0].question)
        assertEquals(listOf(QuestionOption("staging"), QuestionOption("prod")), multiBlocks[0].options)

        // Only a card answered elsewhere (terminal_only with answer_in) is parsed as flattened.
        assertEquals(1, parseReadOnlyQuestions(flattenedCard.copy(terminalOnly = null, answerIn = null)).size)
        assertEquals(1, parseReadOnlyQuestions(flattenedCard.copy(terminalOnly = false, answerIn = "orca")).size)
        assertEquals(1, parseReadOnlyQuestions(flattenedCard.copy(terminalOnly = true, answerIn = null)).size)
        assertEquals(1, parseReadOnlyQuestions(flattenedCard.copy(terminalOnly = true, answerIn = "  ")).size)

        // Malformed or non-orcahost shapes on a card answered elsewhere stay a single intact question.
        val nonFlattenedShapes = listOf(
            "Line one\nLine two",
            "First paragraph.\n\nSecond paragraph.\n\nThird paragraph.",
            "Consider:\n• item A\n• item B",
            "1. Only one question\n• Yes\n• No",
            "1. First step\n\nFollow-up paragraph.",
            "1. First step\n\n3. Skipped second",
            "1. First?\n• Yes\nTrailing prose after bullet\n\n2. Second?\n• No",
            "1. First?\n\n\n2. Second?",
            "1. \n\n2. Second?",
            "1. First?\n• \n\n2. Second?",
            "1. First?\n• Label — \n\n2. Second?",
        )
        for (shape in nonFlattenedShapes) {
            val card = orcaQuestion.copy(questions = listOf(Question(question = shape, options = emptyList())))
            val single = parseReadOnlyQuestions(card)
            assertEquals("must not split: $shape", 1, single.size)
            assertEquals(shape, single.single().question)
            assertTrue("must not extract fake options: $shape", single.single().options.isEmpty())
        }

        // Multiple structured questions pass through unchanged on both ordinary and terminal_only cards.
        val structured = listOf(
            Question(question = "Q1", header = "Scope", options = listOf(QuestionOption("A"))),
            Question(question = "Q2", options = listOf(QuestionOption("B"))),
        )
        val structuredCard = orcaQuestion.copy(terminalOnly = null, answerIn = null, questions = structured)
        val structuredBlocks = parseReadOnlyQuestions(structuredCard)
        assertEquals(2, structuredBlocks.size)
        assertEquals("Scope", structuredBlocks[0].header)
        assertEquals("Q1", structuredCard.firstQuestionPrompt())
    }

    @Test fun ordinaryThreeParagraphQuestionKeepsAllParagraphsInAskLine() {
        val threeParagraphs = "First paragraph sets the context.\n\nSecond paragraph explains the trade-off.\n\nThird paragraph asks what you prefer?"
        val ordinary = Interaction(
            id = "ix-ordinary-3p",
            machineId = "box",
            sessionId = "s1",
            kind = "question",
            questions = listOf(Question(question = threeParagraphs, options = emptyList())),
        )
        assertEquals(
            "First paragraph sets the context. Second paragraph explains the trade-off. Third paragraph asks what you prefer?",
            ordinary.askWords()?.shown,
        )
        assertEquals(
            persona.core.contracts.CoreText.of(
                persona.core.contracts.CoreText.Key.AskLine,
                persona.core.contracts.CoreText.of(persona.core.contracts.CoreText.Key.AskQuestion),
                persona.core.contracts.CoreText.plain(
                    "First paragraph sets the context. Second paragraph explains the trade-off. Third paragraph asks what you prefer?",
                ),
            ),
            ordinary.askLine(),
        )

        // Even numbered paragraphs with bullets on an ordinary card keep every word in askLine.
        val numberedOrdinary = ordinary.copy(
            id = "ix-ordinary-num",
            questions = listOf(Question(question = "1. First point\n• detail\n\n2. Second point\n• more", options = emptyList())),
        )
        assertEquals("First point • detail Second point • more", numberedOrdinary.askWords()?.shown)

        // A single 3-paragraph question on an Orca card (not in server's 1./2. form) keeps all three paragraphs.
        val orcaThreeParagraphs = ordinary.copy(id = "ix-orca-3p", terminalOnly = true, answerIn = "orca")
        assertEquals(
            "First paragraph sets the context. Second paragraph explains the trade-off. Third paragraph asks what you prefer?",
            orcaThreeParagraphs.askWords()?.shown,
        )
    }
}
