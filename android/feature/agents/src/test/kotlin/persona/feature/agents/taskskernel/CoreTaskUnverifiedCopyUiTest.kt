package persona.feature.agents.taskskernel

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Machine
import persona.core.contracts.TodoAsk
import persona.core.contracts.generated.OfferUnverifiedCause
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoExecutionPermission
import persona.core.designsystem.PersonaTheme

/**
 * B4c follow-up (#40625) Android task-detail decision card unverified copy coverage:
 *
 * The Tasks kernel ask card passes [persona.core.designsystem.ExecutionPermissionSurface.Decision] so every
 * unverified cause shows decision-specific reason and recovery copy, never the plan preview's "Use Edit"
 * instructions, and an unknown or absent cause omits the recovery line.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1400dp-xhdpi")
class CoreTaskUnverifiedCopyUiTest {
    @get:Rule val rule = createComposeRule()

    private val machines = listOf(Machine(id = "mac-studio", name = "Mac Studio"))

    private fun permission(
        cause: OfferUnverifiedCause?,
        launcher: String? = "cc-wrap",
    ): TodoExecutionPermission = TodoExecutionPermission(
        revision = "rev-1",
        machine = "mac-studio",
        agent = "Claude Code",
        launcher = launcher,
        host = "herdr",
        mode = "auto",
        source = "launcher",
        allowedModes = listOf("default", "auto"),
        reason = "unverified",
        unverifiedCause = cause,
        workspace = "/Users/me/app-fix",
    )

    private fun askFor(permission: TodoExecutionPermission): TodoAsk = TodoAsk(
        outcome = "decide",
        askedAt = "2026-12-20T09:00:00Z",
        headline = "Run the fix",
        options = listOf(TodoDecisionOption(label = "Start", executionPermission = permission)),
    )

    private fun mount(permission: () -> TodoExecutionPermission) {
        rule.setContent {
            val current = permission()
            PersonaTheme(reduceMotion = true) {
                Column(Modifier.verticalScroll(rememberScrollState())) {
                    CoreTaskAskCard(
                        ask = askFor(current),
                        canWrite = true,
                        canDismiss = false,
                        busy = false,
                        onAccept = {},
                        onAnswerAsk = { _, _ -> },
                        onAnswerAskText = { _, _ -> false },
                        onDismissDecision = {},
                        machines = machines,
                    )
                }
            }
        }
        rule.waitForIdle()
    }

    private fun editTextsWithin(tag: String): List<String> =
        rule.onAllNodes(hasText("Edit", substring = true) and hasAnyAncestor(hasTestTag(tag)), useUnmergedTree = true)
            .fetchSemanticsNodes()
            .map { node -> node.config.getOrNull(SemanticsProperties.Text)?.joinToString("|") { it.text }.orEmpty() }

    @Test fun taskDetailAskCardUsesDecisionCopyForEveryUnverifiedCauseWithoutPlanEditHints() {
        var current by mutableStateOf(permission(OfferUnverifiedCause.AgentUnknown))
        mount { current }
        val expected = listOf(
            OfferUnverifiedCause.of("agent_unknown") to (
                "Persona can’t tell which Agent the launcher “cc-wrap” runs, so it can’t check this permission for you." to
                    "To go on: have Persona close this read-only task and start a new one, and confirm the permission yourself on its Start card. Or switch to a launcher it recognizes, such as Claude Code."
                ),
            OfferUnverifiedCause.of("agent_settings") to (
                "This Agent’s own settings decide its permission, so Persona can’t allow it here." to
                    "To go on: have Persona close this read-only task and start a new one."
                ),
            OfferUnverifiedCause.of("computer_offline") to (
                "Mac Studio isn’t connected right now." to
                    "Choose this once the computer is back. To use another one, have Persona start a new task."
                ),
            OfferUnverifiedCause.of("target_unresolved") to (
                "Persona couldn’t settle ahead of time the computer, folder or launcher this task needs." to
                    "To go on: have Persona close this read-only task and start a new one that names the computer and folder."
                ),
            OfferUnverifiedCause.of("card_outdated") to (
                "This card no longer matches the task’s current conversation or folder." to
                    "If it still says this after a refresh, ask Persona for a new card."
                ),
        )
        for ((cause, copy) in expected) {
            val (why, next) = copy
            rule.runOnIdle { current = permission(cause) }
            rule.waitForIdle()
            rule.onNodeWithTag("core-detail-exec-perm-0-blocked", useUnmergedTree = true).assertTextEquals(why)
            rule.onNodeWithTag("core-detail-exec-perm-0-next", useUnmergedTree = true).assertTextEquals(next)
            assertTrue("$cause never falls back to Edit", editTextsWithin("core-detail-exec-perm-0").isEmpty())
        }
        assertTrue(
            "the task-detail card renders no Edit instruction at all",
            rule.onAllNodesWithText("Edit", substring = true, useUnmergedTree = true)
                .fetchSemanticsNodes().isEmpty(),
        )
    }

    @Test fun taskDetailAskCardUnknownOrAbsentCauseUsesRefreshCopyAndOmitsNext() {
        var current by mutableStateOf(permission(OfferUnverifiedCause.Unknown("future_unknown")))
        mount { current }
        for (cause in listOf(OfferUnverifiedCause.Unknown("future_unknown"), null)) {
            rule.runOnIdle { current = permission(cause) }
            rule.waitForIdle()
            rule.onNodeWithTag("core-detail-exec-perm-0-blocked", useUnmergedTree = true)
                .assertTextEquals("Couldn’t verify permissions. Refresh and try again.")
            rule.onNodeWithTag("core-detail-exec-perm-0-next", useUnmergedTree = true).assertDoesNotExist()
            assertTrue("$cause never falls back to Edit", editTextsWithin("core-detail-exec-perm-0").isEmpty())
        }
    }
}
