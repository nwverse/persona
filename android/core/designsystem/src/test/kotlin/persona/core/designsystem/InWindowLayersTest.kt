package persona.core.designsystem

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.click
import androidx.compose.ui.test.isRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config

/**
 * Where a window cannot open platform dialogs (the assistant overlay's voice-interaction window has no activity token),
 * JDialog, JActionSheet and JFullScreen draw as layers of [InWindowLayers] in the same window: no second root, and
 * they act and dismiss as their windowed forms do.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class InWindowLayersTest {
    @get:Rule val rule = createComposeRule()

    private fun roots() = rule.onAllNodes(isRoot()).fetchSemanticsNodes().size

    @Test fun dialogDrawsInTheWindowConfirmsAndDismissesOnTheScrim() {
        var open by mutableStateOf(true)
        var confirmed = 0
        val layers = InWindowLayers()
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalInWindowLayers provides layers) {
                    Box(Modifier.fillMaxSize()) {
                        Text("Page")
                        if (open) JDialog({ open = false }, title = "Send this answer?", text = "It goes to the assistant.",
                            confirm = "Send" to { confirmed++; open = false })
                        InWindowLayerHost(layers)
                    }
                }
            }
        }
        rule.onNodeWithTag("in-window-dialog").assertIsDisplayed()
        rule.onNodeWithText("It goes to the assistant.").assertIsDisplayed()
        assertEquals("no platform dialog window", 1, roots())
        assertTrue(layers.open)

        rule.onNodeWithText("Send").performClick()
        rule.waitForIdle()
        assertEquals(1, confirmed)
        assertEquals(0, rule.onAllNodesWithTag("in-window-dialog").fetchSemanticsNodes().size)
        assertFalse(layers.open)

        // A tap on the scrim, outside the dialog's surface, dismisses it; a tap on the surface does not.
        rule.runOnIdle { open = true }
        rule.onNodeWithText("It goes to the assistant.").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("in-window-dialog").assertIsDisplayed()
        rule.onNodeWithTag("in-window-dialog").performTouchInput { click(topCenter.copy(y = top + 4f)) }
        rule.waitForIdle()
        assertEquals(0, rule.onAllNodesWithTag("in-window-dialog").fetchSemanticsNodes().size)
        assertEquals(1, confirmed)
    }

    @Test fun actionSheetChoosesInTheWindow() {
        var chosen: String? = null
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                val layers = remember { InWindowLayers() }
                var open by remember { mutableStateOf(true) }
                CompositionLocalProvider(LocalInWindowLayers provides layers) {
                    Box(Modifier.fillMaxSize()) {
                        if (open) JActionSheet(listOf(
                            JAction("Morning", onClick = { chosen = "am" }),
                            JAction("Evening", onClick = { chosen = "pm" }),
                        ), { open = false }, title = "When")
                        InWindowLayerHost(layers)
                    }
                }
            }
        }
        rule.onNodeWithTag("in-window-sheet").assertIsDisplayed()
        assertEquals(1, roots())
        rule.onNodeWithText("Evening").performClick()
        rule.waitForIdle()
        assertEquals("pm", chosen)
        assertEquals(0, rule.onAllNodesWithTag("in-window-sheet").fetchSemanticsNodes().size)
    }

    @Test fun fullScreenDrawsInTheWindow() {
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                val layers = remember { InWindowLayers() }
                CompositionLocalProvider(LocalInWindowLayers provides layers) {
                    Box(Modifier.fillMaxSize()) {
                        JFullScreen({}) { Text("Whole card") }
                        InWindowLayerHost(layers)
                    }
                }
            }
        }
        rule.onNodeWithTag("in-window-full-screen").assertIsDisplayed()
        rule.onNodeWithText("Whole card").assertIsDisplayed()
        assertEquals(1, roots())
    }

    @Test fun withoutLayersTheDialogStillOpensItsOwnWindow() {
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                JDialog({}, title = "Windowed", confirm = "OK" to {})
            }
        }
        rule.onNodeWithText("Windowed").assertIsDisplayed()
        assertEquals(0, rule.onAllNodesWithTag("in-window-dialog").fetchSemanticsNodes().size)
        assertEquals(2, roots())
    }
}
