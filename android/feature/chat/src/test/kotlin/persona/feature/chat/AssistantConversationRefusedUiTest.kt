package persona.feature.chat

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import coil3.ImageLoader
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Injected
import persona.core.contracts.Item
import persona.core.contracts.MessageSource
import persona.core.contracts.SessionKey
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.lines.LineItem
import persona.core.domain.lines.chatLines
import persona.core.domain.tasks.AssistantConversation
import persona.core.domain.tasks.BackgroundFolding

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class AssistantConversationRefusedUiTest {
    @get:Rule val rule = createComposeRule()

    @Test fun refusedInjectedSystemNoticeRendersOnceWhileLostTasksStaysHidden() {
        val refusedText = "Persona stopped an action. Nothing ran."
        val items = listOf(
            Item("u1", 1, ts = "2026-11-10T08:50:00Z", role = "user", kind = "text", text = "Run cleanup"),
            Item("r2", 2, ts = "2026-11-10T08:50:05Z", role = "user", kind = "text", text = refusedText, queued = true,
                injected = Injected("system", "refused", line = refusedText)),
            Item("a3", 3, ts = "2026-11-10T08:50:08Z", role = "assistant", kind = "text", text = "Stopped."),
            Item("h4", 4, ts = "2026-11-10T08:50:10Z", role = "user", kind = "text", text = "Lost tasks",
                injected = Injected("system", "lost_tasks", line = "Background tasks stopped")),
            Item("s5", 5, ts = "2026-11-10T08:50:12Z", role = "user", kind = "text", text = "Supervision",
                source = MessageSource("supervision"),
                injected = Injected("system", "supervise", line = "Supervision", level = "triage")),
            Item("a6", 6, ts = "2026-11-10T08:50:13Z", role = "assistant", kind = "text", text = "Checking", narration = true),
        )
        val projected = AssistantConversation.project(
            chatLines(items.map(::LineItem)).lines,
            items,
            folding = BackgroundFolding(rounds = true, unified = true),
            inline = true,
            supervisingConversation = true,
        )

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                val context = LocalContext.current
                val loader = remember { ImageLoader.Builder(context).build() }
                Column(Modifier.width(400.dp)) {
                    projected.foreground.forEach { line ->
                        ChatLineContent(
                            line,
                            SessionKey("mac", "main"),
                            loader,
                            recordedDuration = null,
                            onToggle = {},
                            onFold = {},
                            folding = emptySet(),
                            foldErrors = emptyMap(),
                            onFullText = {},
                        )
                    }
                }
            }
        }
        rule.waitForIdle()
        rule.onAllNodesWithText(refusedText).assertCountEquals(1)
        rule.onNodeWithText(refusedText).assertIsDisplayed()
        rule.onNodeWithText("Background tasks stopped").assertDoesNotExist()
        rule.onNodeWithText("Stopped.").assertIsDisplayed()
    }

    @Test fun refusedMidFoldedSupervisionRoundRendersOnceWhilePostRefusalReplyStaysFolded() {
        val refusedText = "Persona stopped an action. Nothing ran."
        val hiddenReply = "Internal supervision summary after refusal."
        val items = listOf(
            Item("s1", 1, ts = "2026-11-10T08:50:00Z", role = "user", kind = "text", text = "Supervision",
                source = MessageSource("supervision"),
                injected = Injected("system", "supervise", line = "Supervision", level = "triage")),
            Item("r2", 2, ts = "2026-11-10T08:50:05Z", role = "user", kind = "text", text = refusedText, queued = true,
                injected = Injected("system", "refused", line = refusedText)),
            Item("a3", 3, ts = "2026-11-10T08:50:08Z", role = "assistant", kind = "text", text = hiddenReply),
        )
        val projected = AssistantConversation.project(
            chatLines(items.map(::LineItem)).lines,
            items,
            folding = BackgroundFolding(rounds = true, unified = true),
            inline = true,
            supervisingConversation = true,
        )

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                val context = LocalContext.current
                val loader = remember { ImageLoader.Builder(context).build() }
                Column(Modifier.width(400.dp)) {
                    projected.foreground.forEach { line ->
                        ChatLineContent(
                            line,
                            SessionKey("mac", "main"),
                            loader,
                            recordedDuration = null,
                            onToggle = {},
                            onFold = {},
                            folding = emptySet(),
                            foldErrors = emptyMap(),
                            onFullText = {},
                        )
                    }
                }
            }
        }
        rule.waitForIdle()
        rule.onAllNodesWithText(refusedText).assertCountEquals(1)
        rule.onNodeWithText(refusedText).assertIsDisplayed()
        rule.onNodeWithText(hiddenReply).assertDoesNotExist()
    }
}
