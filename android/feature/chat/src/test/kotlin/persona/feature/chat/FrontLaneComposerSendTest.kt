package persona.feature.chat

import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.performClick
import androidx.compose.ui.text.input.TextFieldValue
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.ImagePayload
import persona.core.contracts.Interaction
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.ComposerDelivery
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.SessionsRepository
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import java.io.File

/**
 * Which of the composer's sends declare the front lane (#52083): only a message the owner types in the composer of the
 * open main assistant conversation. Another assistant conversation and every Agent chat send the ordinary way.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class FrontLaneComposerSendTest {
    @get:Rule val rule = createComposeRule()

    @Before fun clearCache() {
        FollowUpPreferenceCache.clear()
    }

    private class RecordingSender : MessageSender {
        override val outbox = MutableStateFlow<List<OutboxMessage>>(emptyList())
        /** Each message's words and whether it went as one typed in the main conversation's composer. */
        val sends = mutableListOf<Pair<String, Boolean>>()

        override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) {
            sends += text to false
        }

        override suspend fun send(
            session: SessionKey, text: String, clientMessageId: String, clearDraft: String?,
            launcher: String?, model: String?, via: String?, images: List<ImagePayload>, steer: Boolean?,
        ) {
            sends += text to false
        }

        override suspend fun sendTypedInMain(
            session: SessionKey, text: String, clientMessageId: String, launcher: String?, model: String?, steer: Boolean?,
        ) {
            sends += text to true
        }
    }

    private class ComposerService : ChatComposerService {
        override val deliveries = MutableStateFlow<Map<String, ComposerDelivery>>(emptyMap())
        override suspend fun upload(session: SessionKey, name: String, file: File) = name
        override suspend fun interrupt(session: SessionKey) = Unit
        override suspend fun retryRefused(clientMessageId: String, clearDraft: Boolean): ComposerDelivery = error("unused")
    }

    private fun repo() = object : ChatRepository {
        private val flow = MutableStateFlow(ChatSnapshot(loading = false, verified = true))
        override fun observe(session: SessionKey) = flow
        override suspend fun loadOlder(session: SessionKey) = Unit
        override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int): List<persona.core.contracts.Item> = emptyList()
    }

    private fun sessions(session: Session) = object : SessionsRepository {
        override val sessions = MutableStateFlow(listOf(session))
        override val machines = MutableStateFlow(emptyList<persona.core.contracts.Machine>())
        override suspend fun refresh() = Unit
    }

    private fun interactions() = object : InteractionCenter {
        override val pending = MutableStateFlow(emptyList<Interaction>())
        override suspend fun resolve(id: String, resolution: Resolution) = Unit
        override suspend fun refresh() = Unit
    }

    private fun typeAndSend(session: Session, style: ChatRenderStyle, main: String?, text: String): List<Pair<String, Boolean>> {
        val sender = RecordingSender()
        val composer = ChatComposerState()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                ChatScreen(
                    sessionKey = session.key,
                    repository = repo(),
                    sessions = sessions(session),
                    sender = sender,
                    interactions = interactions(),
                    onBack = {},
                    composerService = ComposerService(),
                    composerState = composer,
                    renderStyle = style,
                    chrome = ChatChromeBindings(mainConversation = main),
                )
            }
        }
        rule.waitForIdle()
        rule.runOnIdle { composer.value = TextFieldValue(text) }
        rule.onNodeWithContentDescription("Send").performClick()
        rule.waitForIdle()
        return sender.sends
    }

    @Test fun theOpenMainConversationsComposerDeclaresTheLane() {
        val main = Session(machineId = "box", sessionId = "main", title = "Persona", status = "idle", state = "idle", assistant = true)
        assertEquals(listOf("When is the dentist?" to true),
            typeAndSend(main, ChatRenderStyle.Assistant, main = "main", text = "When is the dentist?"))
    }

    @Test fun anotherAssistantConversationSendsTheOrdinaryWay() {
        val direction = Session(machineId = "box", sessionId = "direction", title = "Website", status = "idle", state = "idle", assistant = true)
        assertEquals(listOf("Move the button up" to false),
            typeAndSend(direction, ChatRenderStyle.Assistant, main = "main", text = "Move the button up"))
    }

    @Test fun aConversationWhoseMainIsNotKnownSendsTheOrdinaryWay() {
        val main = Session(machineId = "box", sessionId = "main", title = "Persona", status = "idle", state = "idle", assistant = true)
        assertEquals(listOf("hello" to false), typeAndSend(main, ChatRenderStyle.Assistant, main = null, text = "hello"))
    }

    @Test fun anAgentChatNeverDeclaresTheLaneEvenUnderTheMainConversationsId() {
        val agent = Session(machineId = "box", sessionId = "main", title = "Claude work", status = "idle", state = "idle", agent = "claude", paneId = "herdr:1")
        assertEquals(listOf("fix the build" to false),
            typeAndSend(agent, ChatRenderStyle.Agent, main = "main", text = "fix the build"))
    }
}
