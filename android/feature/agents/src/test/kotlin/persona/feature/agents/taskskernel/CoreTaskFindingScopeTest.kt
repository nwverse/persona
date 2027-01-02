package persona.feature.agents.taskskernel

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Machine
import persona.core.contracts.TodoAsk
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoExecutionPermission
import persona.core.designsystem.PersonaTheme

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w320dp-h640dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class CoreTaskFindingScopeTest {
    @get:Rule val rule = createComposeRule()

    @Test fun executionPermissionMachineUsesDisplayNameAndFallsBackToRawId() {
        val machines = listOf(Machine(id = "m-1", name = "Mac Studio"), Machine(id = "m-2", name = "Build Mini"))
        assertEquals("Mac Studio", coreTaskMachineDisplayName(machines, "m-1"))
        assertEquals("Mac Studio", coreTaskMachineDisplayName(machines, "m-1~g12345678"))
        assertEquals("Build Mini", coreTaskMachineDisplayName(machines, "m-2"))
        assertEquals("unknown", coreTaskMachineDisplayName(machines, "unknown"))
        assertNull(coreTaskMachineDisplayName(machines, "  "))
        val blankGrouped = listOf(Machine(id = "m-1~g12345678", name = "   "))
        assertEquals("m-1", coreTaskMachineDisplayName(blankGrouped, "m-1"))
        assertEquals("m-1", coreTaskMachineDisplayName(listOf(Machine(id = "m-1", name = " ")), "m-1"))

        val permissionAsk = TodoAsk(
            outcome = "decide", askedAt = "2026-12-20T09:00:00Z", headline = "Run the task",
            options = listOf(
                TodoDecisionOption(
                    label = "Start",
                    executionPermission = TodoExecutionPermission(
                        mode = "auto", source = "agent", revision = "r2", machine = "m-1",
                        host = "herdr", agent = "Claude Code", workspace = "/project",
                    ),
                ),
            ),
        )
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                Column(Modifier.verticalScroll(rememberScrollState())) {
                    CoreTaskAskCard(
                        ask = permissionAsk, canWrite = true, canDismiss = false, busy = false,
                        onAccept = {}, onAnswerAsk = { _, _ -> }, onAnswerAskText = { _, _ -> false },
                        onDismissDecision = {}, machines = machines,
                    )
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithText("Mac Studio", substring = true, useUnmergedTree = true).assertExists()
        assertTrue(
            "raw machine id is hidden when a display name exists",
            rule.onAllNodesWithText("m-1", substring = true, useUnmergedTree = true).fetchSemanticsNodes().isEmpty(),
        )
    }
}
