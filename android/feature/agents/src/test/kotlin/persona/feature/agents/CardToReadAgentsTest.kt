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
}
