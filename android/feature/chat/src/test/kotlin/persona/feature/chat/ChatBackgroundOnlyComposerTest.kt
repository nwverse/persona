package persona.feature.chat

import android.content.Context
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithContentDescription
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.text.input.TextFieldValue
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.BackgroundTask
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ComposerDelivery
import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.generated.AgentView
import persona.core.contracts.generated.ReasonBackground
import persona.core.contracts.generated.ReasonTurn
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.canInterrupt
import persona.core.domain.sort.isForegroundWorking
import java.io.File

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class ChatBackgroundOnlyComposerTest {
    @get:Rule val rule = createComposeRule()

    private val key = SessionKey("box", "s1")
    private val state = ChatComposerState()
    private val service = object : ChatComposerService {
        override val deliveries = MutableStateFlow(emptyMap<String, ComposerDelivery>())
        override suspend fun upload(session: SessionKey, name: String, file: File) = name
        override suspend fun interrupt(session: SessionKey) = Unit
        override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean): ComposerDelivery = error("unused")
    }

    @Test fun backgroundOnlyHidesStopAndQueueHintWhileMixedForegroundKeepsThem() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val stopDesc = "Stop"
        val queueHint = ctx.getString(R.string.chat_composer_will_queue)
        val workingPlaceholder = ctx.getString(R.string.chat_composer_placeholder_working)

        val base = Session(
            machineId = "box",
            sessionId = "s1",
            status = "working",
            state = "working",
            sourceKind = "runtime",
            capabilities = SessionCapabilities(read = true, send = true, interrupt = true),
            background = listOf(BackgroundTask(id = "bg1", description = "build")),
            view = AgentView(AgentPhase.Working, ReasonTurn(), rank = 10),
        )
        var session by mutableStateOf(base)

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                ChatComposer(
                    session = key,
                    state = state,
                    working = session.isForegroundWorking,
                    sending = false,
                    canClear = false,
                    service = service,
                    onSend = {},
                    onCommand = {},
                    onNotice = {},
                    canInterrupt = session.canInterrupt,
                )
            }
        }

        // Foreground + background concurrent run keeps Stop and working placeholder.
        rule.onAllNodesWithContentDescription(stopDesc).assertCountEquals(1)
        rule.onAllNodesWithText(workingPlaceholder).assertCountEquals(1)

        // Typing during foreground turn shows queue hint.
        rule.runOnIdle { state.value = TextFieldValue("hello") }
        rule.onAllNodesWithText(queueHint).assertCountEquals(1)

        // Transition to backgroundWorking: hides queue hint and Stop button.
        rule.runOnIdle { session = base.copy(backgroundWorking = true) }
        rule.onAllNodesWithText(queueHint).assertCountEquals(0)
        rule.runOnIdle { state.value = TextFieldValue("") }
        rule.onAllNodesWithContentDescription(stopDesc).assertCountEquals(0)
        rule.onAllNodesWithText(workingPlaceholder).assertCountEquals(0)

        // backgroundWaiting also hides Stop and queue hint.
        rule.runOnIdle {
            session = base.copy(backgroundWaiting = true)
            state.value = TextFieldValue("next")
        }
        rule.onAllNodesWithText(queueHint).assertCountEquals(0)
        rule.runOnIdle { state.value = TextFieldValue("") }
        rule.onAllNodesWithContentDescription(stopDesc).assertCountEquals(0)

        // view.reason.kind == "background" also hides Stop and queue hint.
        rule.runOnIdle {
            session = base.copy(view = AgentView(AgentPhase.Working, ReasonBackground(), rank = 20))
            state.value = TextFieldValue("follow-up")
        }
        rule.onAllNodesWithText(queueHint).assertCountEquals(0)
        rule.runOnIdle { state.value = TextFieldValue("") }
        rule.onAllNodesWithContentDescription(stopDesc).assertCountEquals(0)

        // After background ends and a new foreground turn starts, Stop and queue hint return.
        rule.runOnIdle { session = base }
        rule.onAllNodesWithContentDescription(stopDesc).assertCountEquals(1)
        rule.onAllNodesWithText(workingPlaceholder).assertCountEquals(1)
    }
}
