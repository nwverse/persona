package persona.feature.agents

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.width
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Interaction
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.answer.rowLine
import java.time.Instant

/**
 * Agent list cards (`GlassNeedsYouCardRow` and Brief/Board `RequestCard`) offer no answer buttons
 * for `terminal_only` / `answer_in` requests (#41220) and display the localized where-to-answer note.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1000dp")
class CardToReadAgentsTest {
    @get:Rule val rule = createComposeRule()

    private val now = Instant.parse("2026-12-25T10:00:00Z")

    private val orcaPermission = Interaction(
        id = "ix_agents_perm",
        machineId = "box",
        sessionId = "s1",
        sessionTitle = "Orca chat",
        kind = "permission",
        toolName = "Bash",
        toolInput = buildJsonObject { put("command", "git status") },
        terminalOnly = true,
        answerIn = "orca",
    )

    private val orcaQuestion = Interaction(
        id = "ix_agents_q",
        machineId = "box",
        sessionId = "s1",
        sessionTitle = "Orca chat",
        kind = "question",
        questions = listOf(
            Question(
                question = "Which branch?",
                options = listOf(QuestionOption("main"), QuestionOption("release")),
            ),
        ),
        terminalOnly = true,
        answerIn = "orca",
    )

    @Test fun glassNeedsYouRowShowsWhereToAnswerAndNoAnswerPills() {
        val answered = mutableListOf<String>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Column(Modifier.width(400.dp)) {
                    GlassNeedsYouCardRow(
                        request = orcaPermission,
                        machine = "Studio",
                        now = now,
                        online = true,
                        delivery = null,
                        showsPlace = true,
                        onOpen = {},
                        onAnswer = { req, _, _, _ -> answered += req.id },
                        approvable = false,
                    )
                    GlassNeedsYouCardRow(
                        request = orcaQuestion,
                        machine = "Studio",
                        now = now,
                        online = true,
                        delivery = null,
                        showsPlace = true,
                        onOpen = {},
                        onAnswer = { req, _, _, _ -> answered += req.id },
                        approvable = true,
                    )
                }
            }
        }
        rule.waitForIdle()
        rule.onAllNodesWithText("Allow").assertCountEquals(0)
        rule.onAllNodesWithText("Deny").assertCountEquals(0)
        rule.onAllNodesWithText("main").assertCountEquals(0)
        rule.onAllNodesWithText("release").assertCountEquals(0)
        rule.onAllNodesWithText(
            "This version of Orca takes the answer only in Orca itself, on the computer or in its phone app.",
            useUnmergedTree = true,
        ).assertCountEquals(2)
        assertTrue(answered.isEmpty())
    }

    @Test fun briefRequestCardShowsWhereToAnswerAndNoQuickOrBodyAnswerButtons() {
        val answered = mutableListOf<String>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Brief) {
                Column(Modifier.width(400.dp)) {
                    RequestCard(
                        request = orcaPermission,
                        machine = "Studio",
                        metadata = AgentsMetadata(),
                        now = now,
                        online = true,
                        delivery = null,
                        onOpen = {},
                        onAnswer = { req, _, _, _ -> answered += req.id },
                        approvable = false,
                    )
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("interaction-card-to-read").assertExists()
        rule.onAllNodesWithText("Allow").assertCountEquals(0)
        rule.onAllNodesWithText("Deny").assertCountEquals(0)
        assertTrue(answered.isEmpty())
    }

    @Test fun ordinaryThreeParagraphQuestionStaysIntactInAgentsListSummaries() {
        val res = androidx.test.core.app.ApplicationProvider.getApplicationContext<android.content.Context>().resources
        val threeParagraphs = "First paragraph sets the context.\n\nSecond paragraph explains the trade-off.\n\nThird paragraph asks what you prefer?"
        val withChoices = Interaction(
            id = "ix-ordinary-choices",
            machineId = "box",
            sessionId = "s1",
            kind = "question",
            questions = listOf(
                Question(
                    question = threeParagraphs,
                    options = listOf(QuestionOption("Keep current"), QuestionOption("Switch")),
                ),
            ),
        )
        org.junit.Assert.assertEquals(threeParagraphs, glassRequestAskLine(withChoices, res))
        org.junit.Assert.assertEquals(threeParagraphs, withChoices.cardSummary(res))

        val withBullets = Interaction(
            id = "ix-ordinary-bullets",
            machineId = "box",
            sessionId = "s1",
            kind = "question",
            questions = listOf(
                Question(
                    question = "First paragraph sets the context.\n\n• Note one — keep both\n\nThird paragraph asks what you prefer?",
                    options = emptyList(),
                ),
            ),
        )
        org.junit.Assert.assertEquals(
            "First paragraph sets the context.\n\n• Note one — keep both\n\nThird paragraph asks what you prefer?",
            withBullets.cardSummary(res),
        )

        val owner = persona.core.contracts.Session(
            machineId = "box",
            sessionId = "s1",
            state = "needs_you",
            status = "blocked",
        )
        val noChoices = withChoices.copy(
            id = "ix-ordinary-free",
            questions = listOf(Question(question = threeParagraphs, options = emptyList())),
        )
        org.junit.Assert.assertEquals(
            persona.core.contracts.CoreText.of(
                persona.core.contracts.CoreText.Key.AskLine,
                persona.core.contracts.CoreText.of(persona.core.contracts.CoreText.Key.AskQuestion),
                persona.core.contracts.CoreText.plain(
                    "First paragraph sets the context. Second paragraph explains the trade-off. Third paragraph asks what you prefer?",
                ),
            ),
            owner.rowLine(noChoices, now),
        )

        val flattenedOrca = Interaction(
            id = "ix-orca-flat-agents",
            machineId = "box",
            sessionId = "s1",
            kind = "question",
            terminalOnly = true,
            answerIn = "orca",
            questions = listOf(
                Question(
                    question = "1. Which branch?\n• main — production\n• dev\n\n2. Run tests?\n• Yes\n• No\n\n3. Tag release?\n• Yes\n• No",
                    options = emptyList(),
                ),
            ),
        )
        org.junit.Assert.assertEquals("1. Which branch?", glassRequestAskLine(flattenedOrca, res))
        org.junit.Assert.assertEquals("1. Which branch?\n\n2. Run tests?\n\n3. Tag release?", flattenedOrca.cardSummary(res))
    }
}
