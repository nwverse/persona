package persona.feature.chat

import android.content.Context
import android.content.res.Configuration
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import coil3.ImageLoader
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Fold
import persona.core.contracts.Item
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ComposerDelivery
import persona.core.contracts.api.ComposerRefusal
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.OutboxMessage
import persona.core.designsystem.PersonaTheme
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.Fold as LineFold
import persona.core.domain.lines.LineItem
import persona.core.domain.lines.ToolCall
import persona.core.domain.lines.WorkItem
import java.util.Locale

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class DialogRefusalAndFoldErrorTest {
    @get:Rule val rule = createComposeRule()

    private val session = SessionKey("box", "main")
    private val refused = OutboxMessage("m1", session, "Carry on", DeliveryState.Refused, error = "dialog_open")

    @Test fun dialogOpenSurfacesBlockingTitleAcrossLocalesAndFallsBackWhenAbsent() {
        val base = ApplicationProvider.getApplicationContext<Context>()
        val title = "Choose a workspace"
        val cases = listOf(
            Triple(Locale.ENGLISH, title, "A dialog on the computer is blocking input: “Choose a workspace”. Deal with the panel below or open the terminal first."),
            Triple(Locale.SIMPLIFIED_CHINESE, title, "电脑上的对话框「Choose a workspace」挡住了输入，请先处理下方交互面板或打开终端。"),
            Triple(Locale.JAPANESE, title, "コンピューターのダイアログ「Choose a workspace」が入力をふさいでいます。先に下のパネルで対応するか、ターミナルを開いてください。"),
            Triple(Locale.ENGLISH, null, "A dialog on the computer is blocking input. Deal with the panel below or open the terminal first."),
            Triple(Locale.ENGLISH, "   ", "A dialog on the computer is blocking input. Deal with the panel below or open the terminal first."),
        )
        var currentLocale by mutableStateOf(cases.first().first)
        var currentDialog by mutableStateOf<String?>(cases.first().second)

        rule.setContent {
            val localized = base.createConfigurationContext(Configuration(base.resources.configuration).apply {
                setLocale(currentLocale)
            })
            CompositionLocalProvider(
                LocalContext provides localized,
                LocalResources provides localized.resources,
                LocalConfiguration provides localized.resources.configuration,
            ) {
                PersonaTheme(reduceMotion = true) {
                    ComposerRefusalActions(
                        message = refused,
                        service = null,
                        delivery = ComposerDelivery(
                            DeliveryState.Refused,
                            ComposerRefusal(session, refused.clientMessageId, "dialog_open", dialog = currentDialog),
                        ),
                        terminal = {},
                        canSend = true,
                        edit = {},
                        notice = {},
                    )
                }
            }
        }

        for ((locale, dialog, expected) in cases) {
            rule.runOnIdle {
                currentLocale = locale
                currentDialog = dialog
            }
            rule.onNodeWithText(expected).assertIsDisplayed()
        }
    }

    @Test fun fetchFoldItemsNormalizesEmptyPlaceholderErrorAndChildTimeoutToFailed() = runTest {
        val tool = Item("2#0", 2, role = "assistant", kind = "tool_use", toolUseId = "c1", toolName = "Read")
        val nestedFold = Item("fold:2#0", 2, role = "assistant", kind = "fold")
        assertEquals(FoldExpandOutcome.Loaded(listOf(tool)), fetchFoldItems { listOf(tool) })
        assertEquals(FoldExpandOutcome.Failed, fetchFoldItems { emptyList() })
        assertEquals(FoldExpandOutcome.Failed, fetchFoldItems { listOf(nestedFold) })
        assertEquals(FoldExpandOutcome.Failed, fetchFoldItems { throw IllegalStateException("409 missing_generation") })
        assertEquals(FoldExpandOutcome.Failed, fetchFoldItems {
            withTimeout(1) { CompletableDeferred<List<Item>>().await() }
        })
    }

    @Test fun foldStepStopsSpinningOnFailureAndRecoversOnRetry() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        val loader = ImageLoader(context)
        val loadingDesc = context.getString(persona.core.designsystem.R.string.designsystem_loading)
        val failText = context.getString(R.string.chat_screen_fold_failed)
        val retryLabel = context.getString(R.string.chat_failure_retry)
        val foldItem = Item("fold:2#0", 2, role = "assistant", kind = "fold",
            fold = Fold(items = 2, tools = 1, thoughts = 1, throughSeq = 3, throughId = "3#0"))
        val foldedStep = WorkItem.Folded(LineItem(foldItem, LineFold(items = 2, tools = 1, thoughts = 1, throughSeq = 3, throughId = "3#0")))
        val loadedStep = WorkItem.Tool(ToolCall(
            use = LineItem(Item("2#0", 2, role = "assistant", kind = "tool_use", toolUseId = "t1", toolName = "Bash",
                toolInput = buildJsonObject { put("command", "echo recovered") })),
            result = LineItem(Item("3#0", 3, role = "assistant", kind = "tool_result", toolUseId = "t1", text = "ok")),
            images = emptyList(),
        ))

        var step by mutableStateOf<WorkItem>(foldedStep)
        var folding by mutableStateOf(setOf(foldItem.id))
        var foldErrors by mutableStateOf<Map<String, String>>(emptyMap())
        var retries = 0

        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                ChatLineContent(
                    line = ChatLine.Step("w1", step, first = true),
                    session = session,
                    loader = loader,
                    recordedDuration = null,
                    onToggle = {},
                    onFold = {
                        retries++
                        foldErrors = emptyMap()
                        folding = setOf(it.id)
                    },
                    folding = folding,
                    foldErrors = foldErrors,
                    onFullText = {},
                )
            }
        }

        // Loading state shows spinner and loading caption.
        rule.onAllNodesWithContentDescription(loadingDesc).assertCountEquals(1)
        rule.onNodeWithText("Loading 2 steps…").assertIsDisplayed()

        // Load failure immediately clears spinner and surfaces terminal error + Retry action.
        rule.runOnIdle {
            folding = emptySet()
            foldErrors = mapOf(foldItem.id to failText)
        }
        rule.onAllNodesWithContentDescription(loadingDesc).assertCountEquals(0)
        rule.onNodeWithText(failText).assertIsDisplayed()
        rule.onNodeWithText(retryLabel).assertIsDisplayed()

        // Tapping Retry re-enters loading and then recovers into the unfolded tool step.
        rule.onNodeWithText(retryLabel).performClick()
        assertEquals(1, retries)
        rule.onAllNodesWithContentDescription(loadingDesc).assertCountEquals(1)

        rule.runOnIdle {
            folding = emptySet()
            step = loadedStep
        }
        rule.onAllNodesWithContentDescription(loadingDesc).assertCountEquals(0)
        rule.onNodeWithText("echo recovered", substring = true).assertIsDisplayed()
        assertTrue(foldErrors.isEmpty())
    }
}
