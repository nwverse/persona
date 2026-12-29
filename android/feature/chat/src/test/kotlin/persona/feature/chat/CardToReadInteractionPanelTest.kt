package persona.feature.chat

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.width
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.DialogOption
import persona.core.contracts.Interaction
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.contracts.Resolution
import persona.core.contracts.ScreenDialog
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme

/**
 * Cards answered elsewhere (`terminal_only` / `answer_in`, #41220) render for reading only:
 * no answer buttons, text inputs, Always allow, Hand back, Skip or Cancel; full plan, expanded command,
 * all questions and choices remain readable; one localized line says where to answer; Stop stays available
 * where the chat offers it.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1400dp", application = QuestionTestApplication::class)
class CardToReadInteractionPanelTest {
    @get:Rule val rule = createComposeRule()

    private val longCommand = listOf(
        "git fetch origin main --prune &&",
        "git diff --stat origin/main..HEAD &&",
        "./gradlew :feature:chat:testDebugUnitTest --tests '*CardToRead*' &&",
        "python3 scripts/app/android_i18n_check.py &&",
        "python3 scripts/privacy_check.py --range origin/main..HEAD &&",
        "echo 'Verification complete for all changed modules'",
    ).joinToString("\n")

    private val orcaPermission = Interaction(
        id = "ix_orca_perm",
        machineId = "box",
        sessionId = "s1",
        kind = "permission",
        toolName = "Bash",
        toolInput = buildJsonObject {
            put("command", longCommand)
            put("description", "Verify branch diff and run Android checks")
        },
        alwaysHonored = true,
        alwaysLabel = "Always allow",
        terminalOnly = true,
        answerIn = "orca",
    )

    private val longPlan = Interaction(
        id = "ix_orca_plan",
        machineId = "box",
        sessionId = "s1",
        kind = "plan",
        plan = listOf(
            "## Rollout plan",
            "1. Decode `terminal_only` and `answer_in` in `core:contracts`.",
            "2. Guard `AnswerBuilder`, `ChatTaps`, and `Session.canAnswerInteraction`.",
            "3. Render read-only cards with full command expansion and multi-question blocks.",
            "4. Remove notification answer buttons and append localized push guidance.",
            "5. Verify light and dark screenshots at phone width and 2.0x font scale.",
            "6. Final tail line that appears only in the full plan view.",
        ).joinToString("\n\n"),
        terminalOnly = true,
        answerIn = "orca",
    )

    private val structuredThreeQuestions = Interaction(
        id = "ix_orca_q3_struct",
        machineId = "box",
        sessionId = "s1",
        kind = "question",
        canCancel = true,
        questions = listOf(
            Question(
                header = "Deploy",
                question = "Which environment?",
                options = listOf(
                    QuestionOption("Staging (Recommended)", "Safe preview cluster"),
                    QuestionOption("Production", "Live traffic"),
                ),
            ),
            Question(
                question = "Run database migrations?",
                options = listOf(QuestionOption("Yes"), QuestionOption("No")),
            ),
            Question(
                question = "Notify channel?",
                options = listOf(QuestionOption("Releases"), QuestionOption("Silent")),
            ),
        ),
        terminalOnly = true,
        answerIn = "orca",
    )

    private val flattenedThreeQuestions = Interaction(
        id = "ix_orca_q3_flat",
        machineId = "box",
        sessionId = "s1",
        kind = "question",
        canCancel = true,
        questions = listOf(
            Question(
                question = listOf(
                    "1. Which environment?",
                    "• Staging (Recommended) — Safe preview cluster",
                    "• Production — Live traffic",
                    "",
                    "2. Run database migrations?",
                    "• Yes",
                    "• No",
                    "",
                    "3. Notify channel?",
                    "• Releases",
                    "• Silent",
                ).joinToString("\n"),
                options = emptyList(),
            ),
        ),
        terminalOnly = true,
        answerIn = "orca",
    )

    private val computerPermission = orcaPermission.copy(id = "ix_comp_perm", answerIn = null)

    private val hooksScreen = Interaction(
        id = "ix_hooks",
        machineId = "box",
        sessionId = "s1",
        kind = "screen",
        dialog = ScreenDialog(
            question = "Review hooks before running",
            detail = ".git/hooks/pre-commit",
            options = listOf(DialogOption("1", "Approve"), DialogOption("2", "Reject")),
        ),
        terminalOnly = true,
    )

    private fun show(
        interaction: Interaction,
        style: AppStyle = AppStyle.Glass,
        blockedReason: String? = null,
        onStop: ((Interaction) -> Unit)? = null,
    ): MutableList<Resolution> {
        val sent = mutableListOf<Resolution>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = style) {
                Column(Modifier.width(400.dp)) {
                    InteractionPanel(
                        requests = listOf(interaction),
                        machine = null,
                        maxHeight = 1200.dp,
                        busyId = null,
                        uncertainIds = emptySet(),
                        onResolve = { _, answer -> sent += answer },
                        onTerminal = {},
                        onOverlay = {},
                        blockedReason = blockedReason,
                        onDiscardLocal = {},
                        stopFor = onStop?.let { stop -> { req -> { stop(req) } } },
                    )
                }
            }
        }
        rule.waitForIdle()
        return sent
    }

    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    @Test fun commandPreviewUsesItsActualWrappingOnANarrowPhone() {
        // The narrow card needs more than four lines for this command even though it has fewer than 144 characters.
        val command = "git diff --stat -- " + "project/src/".repeat(7) + "index.kt"
        val request = orcaPermission.copy(toolInput = buildJsonObject { put("command", command) })
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                Column(Modifier.width(208.dp)) { CardToReadPermissionBody(request, full = false) }
            }
        }
        val code = rule.onNodeWithTag("card-to-read-command")
        val toggle = rule.onNodeWithTag("card-to-read-command-toggle")
        rule.waitForIdle()
        val collapsed = code.fetchSemanticsNode().size.height
        toggle.performClick()
        rule.waitForIdle()
        assertTrue(code.fetchSemanticsNode().size.height > collapsed)
        toggle.performClick()
        rule.waitForIdle()
        assertEquals(collapsed, code.fetchSemanticsNode().size.height)
    }

    @Test fun orcaPermissionCardIsReadOnlyWithExpandableCommandInputAndStop() {
        var stopped = 0
        val sent = show(
            orcaPermission,
            blockedReason = "This session can't be approved on the phone.",
            onStop = { stopped++ },
        )

        // Single clean where-to-answer line; no duplicate blockedReason; no answer controls or close button.
        rule.onNodeWithTag("interaction-card-to-read").assertExists()
        rule.onNodeWithText(
            "Only Orca can accept this answer. Open Orca on your computer or phone.",
            useUnmergedTree = true,
        ).assertExists()
        rule.onAllNodesWithText("This session can't be approved on the phone.").assertCountEquals(0)
        rule.onAllNodesWithTag("interaction-card-actions").assertCountEquals(0)
        rule.onAllNodesWithText("Allow").assertCountEquals(0)
        rule.onAllNodesWithText("Deny").assertCountEquals(0)
        rule.onAllNodesWithText("Always allow").assertCountEquals(0)
        rule.onAllNodesWithText("Hand back").assertCountEquals(0)
        rule.onAllNodesWithText("Deny reason (optional)").assertCountEquals(0)
        rule.onAllNodesWithContentDescription("Close question").assertCountEquals(0)
        rule.onAllNodesWithContentDescription("Dismiss card").assertCountEquals(0)

        // Long command expands and collapses; raw input still toggles; Stop works.
        rule.onNodeWithTag("card-to-read-command").assertExists()
        rule.onNodeWithTag("card-to-read-command-toggle").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Collapse").assertExists()
        rule.onNodeWithText("Show full input").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Hide full input").assertExists()

        rule.onNodeWithTag("interaction-card-stop").performClick()
        assertEquals(1, stopped)

        // Full-page sheet opens cleanly and remains read-only.
        rule.onNodeWithContentDescription("Open full page").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("interaction-card-to-read").assertExists()
        rule.onAllNodesWithTag("interaction-card-actions").assertCountEquals(0)
        rule.onAllNodesWithText("Allow").assertCountEquals(0)
        assertTrue(sent.isEmpty())
    }

    @Test fun stopButtonHiddenWhenChatDoesNotOfferInterrupt() {
        show(orcaPermission, onStop = null)
        rule.onNodeWithTag("interaction-card-to-read").assertExists()
        rule.onAllNodesWithTag("interaction-card-stop").assertCountEquals(0)
    }

    @Test fun orcaPlanCardOpensFullPlanSheetWithoutApproveOrFeedbackControls() {
        val sent = show(longPlan)
        rule.onNodeWithTag("interaction-card-to-read").assertExists()
        rule.onAllNodesWithTag("interaction-card-actions").assertCountEquals(0)
        rule.onAllNodesWithText("Approve edits").assertCountEquals(0)
        rule.onAllNodesWithText("Send back").assertCountEquals(0)
        rule.onAllNodesWithText("Feedback for changes").assertCountEquals(0)

        rule.onNodeWithText("View full plan").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Final tail line that appears only in the full plan view.", substring = true).assertExists()
        rule.onAllNodesWithTag("interaction-card-actions").assertCountEquals(0)
        assertTrue(sent.isEmpty())
    }

    @Test fun threeStructuredQuestionsRenderAllQuestionsAndChoicesWithoutPagingOrCancel() {
        val sent = show(structuredThreeQuestions)
        rule.onNodeWithText("The agent has several questions").assertExists()
        rule.onNodeWithText("Which environment?", substring = true).assertExists()
        rule.onNodeWithText("Safe preview cluster", substring = true).assertExists()
        rule.onNodeWithText("Run database migrations?", substring = true).assertExists()
        rule.onNodeWithText("Notify channel?", substring = true).assertExists()
        rule.onNodeWithText("Silent", substring = true).assertExists()

        rule.onAllNodesWithTag("interaction-card-actions").assertCountEquals(0)
        rule.onAllNodesWithText("Next").assertCountEquals(0)
        rule.onAllNodesWithText("Submit").assertCountEquals(0)
        rule.onAllNodesWithText("Other answer").assertCountEquals(0)
        rule.onAllNodesWithContentDescription("Close question").assertCountEquals(0)
        assertTrue(sent.isEmpty())
    }

    @Test fun threeFlattenedOrcaQuestionsParseIntoReadableBlocks() {
        val sent = show(flattenedThreeQuestions)
        rule.onNodeWithText("The agent has several questions").assertExists()
        rule.onNodeWithText("1. Which environment?", substring = true).assertExists()
        rule.onNodeWithText("Safe preview cluster", substring = true).assertExists()
        rule.onNodeWithText("2. Run database migrations?", substring = true).assertExists()
        rule.onNodeWithText("3. Notify channel?", substring = true).assertExists()
        rule.onNodeWithText("Silent", substring = true).assertExists()
        rule.onAllNodesWithTag("interaction-card-actions").assertCountEquals(0)
        assertTrue(sent.isEmpty())
    }

    @Test fun terminalOnlyWithoutAnswerInAndUnknownAnswerInUseComputerAndHooksCopy() {
        show(computerPermission)
        rule.onNodeWithText("This session can't be answered from here. Answer it on the computer.", useUnmergedTree = true).assertExists()
        rule.onAllNodesWithTag("interaction-card-actions").assertCountEquals(0)
    }

    @Test fun terminalOnlyScreenCardUsesCodexHooksCopy() {
        show(hooksScreen)
        rule.onNodeWithText("Review the hooks in the original Codex terminal.", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Approve", substring = true).assertExists()
        rule.onAllNodesWithTag("interaction-card-actions").assertCountEquals(0)
    }

    @Config(qualifiers = "zh-w400dp-h1400dp")
    @Test fun chineseLocalizedCopyForOrcaAndMultiQuestions() {
        show(flattenedThreeQuestions, onStop = {})
        rule.onNodeWithText("Agent 有几个问题").assertExists()
        rule.onNodeWithText(
            "这条请求只能在 Orca 里回答。请打开电脑版或手机版 Orca。",
            useUnmergedTree = true,
        ).assertExists()
        rule.onNodeWithText("停止").assertExists()
    }

    @Config(qualifiers = "ja-w400dp-h1400dp")
    @Test fun japaneseLocalizedCopyForOrcaAndMultiQuestions() {
        show(flattenedThreeQuestions, onStop = {})
        rule.onNodeWithText("エージェントからいくつか質問があります").assertExists()
        rule.onNodeWithText(
            "このリクエストには Orca でのみ回答できます。パソコンかスマートフォンで Orca を開いてください。",
            useUnmergedTree = true,
        ).assertExists()
        rule.onNodeWithText("停止").assertExists()
    }

    @Test fun toDecidePanelHidesSkipDiscardAndAnswerButtonsForTerminalOnlyCard() {
        val sent = mutableListOf<Resolution>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Column(Modifier.width(400.dp)) {
                    ToDecidePanel(
                        card = ToDecideCard(orcaQuestion, task = true, title = "Orca task"),
                        ids = listOf(orcaQuestion.id),
                        index = 0,
                        state = ToDecideState(),
                        height = 900.dp,
                        machine = null,
                        busy = false,
                        uncertain = false,
                        linkVisible = false,
                        blocked = "Should not duplicate",
                        onViewSource = {},
                        onAnswer = { sent += it },
                        onDiscardLocal = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("interaction-card-to-read").assertExists()
        rule.onAllNodesWithTag("interaction-card-actions").assertCountEquals(0)
        rule.onAllNodesWithText("Skip").assertCountEquals(0)
        rule.onAllNodesWithText("Dismiss card").assertCountEquals(0)
        rule.onAllNodesWithText("Should not duplicate").assertCountEquals(0)
        assertTrue(sent.isEmpty())
    }

    @Test fun trayApprovalRefusesTerminalOnlyCards() {
        val session = Session(
            machineId = "box",
            sessionId = "s1",
            status = "blocked",
            capabilities = SessionCapabilities(read = true, send = true, approve = true),
        )
        assertNull(trayApproval(orcaPermission, session))
        assertNull(trayApproval(longPlan, session))
    }

    @Test fun ordinaryCardWithoutTerminalOnlyStillOffersAllowAndSubmits() {
        val ordinary = Interaction(
            id = "ix_ordinary",
            machineId = "box",
            sessionId = "s1",
            kind = "permission",
            toolName = "Bash",
            toolInput = buildJsonObject { put("command", "git status") },
            readOnlyCommand = true,
        )
        val sent = show(ordinary)
        rule.onAllNodesWithTag("interaction-card-to-read").assertCountEquals(0)
        rule.onNodeWithText("Allow").performClick()
        assertEquals(listOf(Resolution(allow = true)), sent)
    }

    @Test fun singleThreeParagraphQuestionOnOrcaCardKeepsAllParagraphsWithoutMultiQuestionTitle() {
        val threeParagraphs = "First paragraph sets the context.\n\nSecond paragraph explains the trade-off.\n\nThird paragraph asks what you prefer?"
        val card = orcaQuestion.copy(
            id = "ix_orca_3p",
            questions = listOf(Question(question = threeParagraphs, options = emptyList())),
        )
        show(card)
        rule.onAllNodesWithText("The agent has several questions").assertCountEquals(0)
        rule.onAllNodesWithText(threeParagraphs).assertCountEquals(2)
    }

    @Test fun terminalOnlySessionReviewCardShowsReadOnlyGuidanceAndStop() {
        val reviewCard = Interaction(
            id = "ix_orca_review",
            machineId = "box",
            sessionId = "s1",
            kind = "question",
            toolName = persona.core.contracts.SESSION_REVIEW_TOOL,
            reviewReport = "Found one blocking issue.",
            reviewCount = 1,
            blockingCount = 1,
            questions = listOf(
                Question(
                    question = "Send findings?",
                    options = listOf(QuestionOption("Send"), QuestionOption("Dismiss")),
                ),
            ),
            terminalOnly = true,
            answerIn = "orca",
        )
        var stopped = 0
        val sent = show(reviewCard, onStop = { stopped++ })
        rule.onNodeWithTag("interaction-card-to-read").assertExists()
        rule.onAllNodesWithTag("session-review-actions").assertCountEquals(0)
        rule.onNodeWithTag("interaction-card-stop").performClick()
        assertEquals(1, stopped)
        assertTrue(sent.isEmpty())
    }

    private val orcaQuestion = Interaction(
        id = "ix_orca_single_q",
        machineId = "box",
        sessionId = "s1",
        kind = "question",
        canCancel = true,
        questions = listOf(Question(question = "Proceed with release?", options = listOf(QuestionOption("Yes"), QuestionOption("No")))),
        terminalOnly = true,
        answerIn = "orca",
    )
}
