package persona.feature.chat

import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.test.assertHasClickAction
import androidx.compose.ui.test.assertHeightIsAtLeast
import androidx.compose.ui.test.assertWidthIsAtLeast
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.click
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.text.TextLayoutResult
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Item
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.WorkGroup
import persona.core.designsystem.R as DesignR
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.ToolCall
import persona.core.domain.lines.WorkItem
import java.io.File

/** A narrow phone can inspect a running turn without opening its terminal, and vice versa. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w320dp-h760dp-xhdpi", fontScale = 2f)
class WorkGroupPhoneTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    @Test fun english() = verify("en")

    @Test @Config(qualifiers = "zh-w320dp-h760dp-xhdpi", fontScale = 2f)
    fun chinese() = verify("zh")

    @Test @Config(qualifiers = "ja-w320dp-h760dp-xhdpi", fontScale = 2f)
    fun japanese() = verify("ja")

    private fun verify(language: String) {
        val step = WorkItem.Tool(ToolCall(
            Item("invoke", kind = "tool_use", role = "assistant", toolName = "Bash", toolUseId = "run",
                toolInput = buildJsonObject { put("command", "echo ' · 9 hr' && ./gradlew :feature:chat:testDebugUnitTest") }).asLineItem(),
            null, emptyList()))
        val failure = WorkItem.Tool(ToolCall(step.call.use,
            Item("output", kind = "tool_result", role = "user", toolUseId = "run", isError = true).asLineItem(),
            emptyList()))
        val pending = ChatLine.Work("pending", listOf(step), live = false, start = null, end = null, open = false)
        val rejected = pending.copy(steps = listOf(failure))
        val res = rule.activity.resources
        val parallel = res.getQuantityString(R.plurals.chat_work_subagents_working, 4, 4)
        val running = runningWorkLabel(res, listOf(step), ToolNames()).at(res, 221L)
        val failed = workLineLabel(res, rejected, 155)
        val waiting = workLineLabel(res, pending, 221L, awaitingSteps = setOf(step.call.id))
        val unresolved = workLineLabel(res, pending, 221L)
        assertTrue(running.words.contains(" · 9 hr"))
        fun spoken(label: WorkLineLabel, open: Boolean = false) = res.getString(DesignR.string.designsystem_with_state,
            label.text, res.getString(if (open) DesignR.string.designsystem_expanded else DesignR.string.designsystem_collapsed))
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        var workingOpen by mutableStateOf(false)
        var finishedOpen by mutableStateOf(false)
        var openedTerminal = 0
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                Column(Modifier.testTag("work").background(PersonaTheme.palette.background).padding(Tokens.Space.page)) {
                    WorkGroup(running.words, workingOpen, { workingOpen = !workingOpen }, running = true, summaryEnd = running.end,
                        onTerminal = { openedTerminal++ }, terminalLabel = "Open terminal") {
                        Text("Running step")
                    }
                    WorkGroup(failed.words, finishedOpen, { finishedOpen = !finishedOpen }, summaryEnd = failed.end) {
                        Text("Failed step")
                    }
                    WorkGroup(waiting.words, false, {}, summaryEnd = waiting.end) {}
                    WorkGroup(unresolved.words, false, {}, summaryEnd = unresolved.end) {}
                    WorkGroup(running.words, false, {}, running = true, summaryEnd = running.end, spokenTrailing = parallel,
                        trailing = { WorkingCount(parallel, 4) }) {}
                }
            }
        }
        val out = File(System.getProperty("persona.shots") ?: "build/phone-work-shots").also { it.mkdirs() }
        for (look in AppStyle.entries) {
            for (night in listOf(false, true)) {
                rule.runOnIdle { style = look; dark = night }
                rule.waitForIdle()
                val frame = rule.onNodeWithTag("work").captureToImage().asAndroidBitmap()
                out.resolve("work-$language-${look.name.lowercase()}-${if (night) "dark" else "light"}.png").outputStream().use {
                    check(frame.compress(Bitmap.CompressFormat.PNG, 100, it))
                }
            }
            val terminal = rule.onNodeWithContentDescription("Open terminal")
            val summary = rule.onNodeWithContentDescription(spoken(running))
            val done = rule.onNodeWithContentDescription(spoken(failed))
            for (node in listOf(terminal, summary, done)) {
                node.assertHasClickAction().assertHeightIsAtLeast(Tokens.MinTouch.android).assertWidthIsAtLeast(Tokens.MinTouch.android)
            }
            assertTrue(summary.fetchSemanticsNode().boundsInRoot.right <= terminal.fetchSemanticsNode().boundsInRoot.left)
            rule.onNodeWithText("Running step").assertDoesNotExist()
            rule.onNodeWithText("Failed step").assertDoesNotExist()
            // The elapsed time is a single, uncut unit on both the terminal and the parallel-work line.
            for ((label, expected) in listOf(running.end to 2, failed.end to 1)) {
                val nodes = rule.onAllNodesWithText(label, useUnmergedTree = true).fetchSemanticsNodes()
                assertEquals(expected, nodes.size)
                for (node in nodes) {
                    val layouts = mutableListOf<TextLayoutResult>()
                    assertTrue(node.config[SemanticsActions.GetTextLayoutResult].action!!.invoke(layouts))
                    assertEquals(1, layouts.single().lineCount)
                    assertFalse(layouts.single().isLineEllipsized(0))
                }
            }
            val initial = openedTerminal
            terminal.performTouchInput { click() }
            rule.waitForIdle()
            assertEquals(initial + 1, openedTerminal)
            summary.performTouchInput { click() }
            rule.onNodeWithText("Running step").assertExists()
            rule.onNodeWithContentDescription(spoken(running, true)).performClick()
            rule.onNodeWithText("Running step").assertDoesNotExist()
            done.performClick()
            rule.onNodeWithText("Failed step").assertExists()
            rule.onNodeWithContentDescription(spoken(failed, true)).performClick()
            rule.onNodeWithText("Failed step").assertDoesNotExist()
            assertEquals(initial + 1, openedTerminal)
        }
    }
}
