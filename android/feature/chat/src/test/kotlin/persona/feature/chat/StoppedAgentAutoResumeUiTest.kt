package persona.feature.chat

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.CodexTakeoverCapability
import persona.core.contracts.CoreText
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentCreationService
import persona.core.contracts.api.AgentDirectories
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.SessionsRepository
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.StoppedAgentResumeCoordinator
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicInteger

/**
 * End-to-end chat UI and send-to-resume flows for stopped Agents (#40706):
 * standard composer presentation, background resume then send, failure draft retention & one-tap retry,
 * concurrent resume deduplication, refused outbox retry, and strict degraded boundaries.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class StoppedAgentAutoResumeUiTest {
    @get:Rule val rule = createComposeRule()

    private val key = SessionKey("desk", "stopped-auto-1")

    private fun stoppedClaude(
        permissionMode: String = "plan",
        requestedModel: String = "sonnet",
        effort: String = "high",
    ) = Session(
        machineId = key.machineId,
        sessionId = key.sessionId,
        title = "Refactor parser",
        status = "offline",
        state = "offline",
        agent = "claude",
        launcher = "claude",
        model = "claude-sonnet-4-6",
        requestedModel = requestedModel,
        effort = effort,
        permissionMode = permissionMode,
        paneId = "w1:p1",
        cwd = "/home/user/project",
        capabilities = SessionCapabilities(read = true, terminal = true),
    )

    private fun fakeChats() = object : ChatRepository {
        override fun observe(session: SessionKey) = MutableStateFlow(
            ChatSnapshot(
                loading = false,
                items = listOf(
                    Item("u1", 1, role = "user", kind = "text", text = "Run the test suite.", ts = "2026-12-24T10:00:00Z"),
                    Item("a1", 2, role = "assistant", kind = "text", text = "Stopped cleanly after passing.", ts = "2026-12-24T10:01:00Z"),
                ),
            ),
        )
        override suspend fun loadOlder(session: SessionKey) = Unit
        override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int): List<Item> = emptyList()
    }

    private class RecordingSessions(
        initialSession: Session,
        initialMachine: Machine = Machine("desk", "Workstation", online = true, engineHosts = listOf("herdr")),
    ) : SessionsRepository {
        override val machines = MutableStateFlow(listOf(initialMachine))
        override val sessions = MutableStateFlow(listOf(initialSession))
        val adopted = CopyOnWriteArrayList<Session>()
        val refreshes = AtomicInteger(0)
        override suspend fun refresh() { refreshes.incrementAndGet() }
        override suspend fun adopt(session: Session) { adopted += session }
    }

    private class RecordingSender : MessageSender {
        override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
        val sent = CopyOnWriteArrayList<Pair<SessionKey, String>>()
        val retried = CopyOnWriteArrayList<String>()

        override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) {
            sent += session to text
            outbox.value = outbox.value + OutboxMessage(clientMessageId, session, text, DeliveryState.Sending)
        }

        override suspend fun retry(clientMessageId: String): Boolean {
            retried += clientMessageId
            outbox.value = outbox.value.map {
                if (it.clientMessageId == clientMessageId) it.copy(state = DeliveryState.Sending, error = null) else it
            }
            return true
        }
    }

    private val fakeInteractions = object : InteractionCenter {
        override val pending = MutableStateFlow(emptyList<Interaction>())
        override suspend fun refresh() = Unit
        override suspend fun resolve(id: String, resolution: Resolution) = error("unused")
    }

    @Test fun stoppedResumableAgentShowsStandardComposerResumesInBackgroundThenDeliversMessage() {
        val initial = stoppedClaude()
        val live = initial.copy(
            status = "idle",
            state = "idle",
            capabilities = SessionCapabilities(read = true, send = true, terminal = true),
        )
        val sessions = RecordingSessions(initial)
        val sender = RecordingSender()
        val startGate = CompletableDeferred<AgentStartResult>()
        val requests = CopyOnWriteArrayList<AgentStartRequest>()
        val creation = object : AgentCreationService {
            override val scope = "test"
            override suspend fun launchers(machineId: String) = emptyList<AgentLauncher>()
            override suspend fun directories(machineId: String, path: String) = AgentDirectories(path = path)
            override suspend fun start(request: AgentStartRequest, operationId: String): AgentStartResult {
                requests += request
                return startGate.await()
            }
            override suspend fun operation(operationId: String) = AgentStartResult.Unknown
        }
        val composer = ChatComposerState()

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                ChatScreen(
                    key,
                    fakeChats(),
                    sender,
                    fakeInteractions,
                    sessions,
                    onBack = {},
                    onTerminal = {},
                    onResumeInTerminal = {},
                    chrome = ChatChromeBindings(worktrees = { creation }),
                    composerState = composer,
                )
            }
        }
        rule.waitForIdle()

        // Standard composer is shown directly alongside stoppedClaudeModes controls and quiet hint.
        rule.onAllNodesWithTag("chat-stopped").assertCountEquals(0)
        rule.onNodeWithTag("chat-stopped-auto-resume-hint").assertIsDisplayed()
        rule.onNodeWithTag("chat-mode").assertIsDisplayed()
        rule.onNodeWithTag("model-pill").assertIsDisplayed()
        rule.onNode(hasSetTextAction()).assertIsEnabled()

        // Sending kicks off background resume without dropping the draft or sending early.
        rule.onNode(hasSetTextAction()).performTextInput("Continue with step two")
        rule.onNodeWithContentDescription("Send").performClick()
        rule.waitUntil(5_000) { requests.size == 1 }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-stopped-resuming").assertIsDisplayed()
        assertTrue("Message must wait until resume completes", sender.sent.isEmpty())
        assertEquals("Continue with step two", composer.value.text)

        // Rapid duplicate click while resuming must not trigger a second resume.
        val sendNode = rule.onAllNodes(SemanticsMatcher.expectValue(SemanticsProperties.ContentDescription, listOf("Send")))
        if (sendNode.fetchSemanticsNodes().isNotEmpty()) {
            val config = sendNode.fetchSemanticsNodes().first().config
            if (SemanticsProperties.Disabled !in config) sendNode[0].performClick()
        }
        rule.waitForIdle()
        assertEquals(1, requests.size)

        // Completing resume adopts the live session, delivers the message, and clears the draft.
        startGate.complete(AgentStartResult.Created(live))
        rule.waitUntil(5_000) { sender.sent.size == 1 }
        rule.waitForIdle()

        assertEquals(1, requests.size)
        val req = requests.single()
        assertEquals(key.machineId, req.machineId)
        assertEquals(key.sessionId, req.resumeSessionId)
        assertEquals("plan", req.permissionMode)
        assertEquals("sonnet", req.model)
        assertEquals("high", req.effort)
        assertEquals(listOf(key to "Continue with step two"), sender.sent.toList())
        assertEquals("", composer.value.text)
        assertEquals(1, sessions.adopted.size)
        assertTrue(sessions.refreshes.get() >= 1)
        rule.onAllNodesWithTag("chat-stopped-auto-resume-hint").assertCountEquals(0)
        rule.onAllNodesWithTag("chat-stopped-resuming").assertCountEquals(0)
    }

    @Test fun resumeFailureSurfacesReasonPreservesDraftAndSupportsOneTapRetry() {
        val initial = stoppedClaude()
        val live = initial.copy(
            status = "idle",
            state = "idle",
            capabilities = SessionCapabilities(read = true, send = true, terminal = true),
        )
        val sessions = RecordingSessions(initial)
        val sender = RecordingSender()
        val attempts = AtomicInteger(0)
        val creation = object : AgentCreationService {
            override val scope = "test"
            override suspend fun launchers(machineId: String) = emptyList<AgentLauncher>()
            override suspend fun directories(machineId: String, path: String) = AgentDirectories(path = path)
            override suspend fun start(request: AgentStartRequest, operationId: String): AgentStartResult {
                return if (attempts.incrementAndGet() == 1) {
                    AgentStartResult.Rejected(CoreText.plain("Working directory no longer exists"))
                } else {
                    AgentStartResult.Created(live)
                }
            }
            override suspend fun operation(operationId: String) = AgentStartResult.Unknown
        }
        val composer = ChatComposerState()

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                ChatScreen(
                    key,
                    fakeChats(),
                    sender,
                    fakeInteractions,
                    sessions,
                    onBack = {},
                    onTerminal = {},
                    onResumeInTerminal = {},
                    chrome = ChatChromeBindings(worktrees = { creation }),
                    composerState = composer,
                )
            }
        }
        rule.waitForIdle()

        rule.onNode(hasSetTextAction()).performTextInput("Keep this draft intact")
        rule.onNodeWithContentDescription("Send").performClick()
        rule.waitUntil(5_000) { attempts.get() == 1 }
        rule.waitForIdle()

        // Rejection surfaces clear failure text, never delivers prematurely, and preserves the draft.
        rule.onNodeWithTag("chat-stopped-resume-error").assertIsDisplayed()
        rule.onNodeWithText("Working directory no longer exists").assertIsDisplayed()
        assertTrue(sender.sent.isEmpty())
        assertEquals("Keep this draft intact", composer.value.text)

        // One-tap retry sends again cleanly once resume succeeds.
        rule.onNodeWithContentDescription("Send").assertIsEnabled().performClick()
        rule.waitUntil(5_000) { sender.sent.size == 1 }
        rule.waitForIdle()

        assertEquals(2, attempts.get())
        assertEquals(listOf(key to "Keep this draft intact"), sender.sent.toList())
        assertEquals("", composer.value.text)
        rule.onAllNodesWithTag("chat-stopped-resume-error").assertCountEquals(0)
    }

    @Test fun refusedOutboxRetryResumesStoppedAgentBeforeRetryingDelivery() {
        val initial = stoppedClaude()
        val live = initial.copy(
            status = "idle",
            state = "idle",
            capabilities = SessionCapabilities(read = true, send = true, terminal = true),
        )
        val sessions = RecordingSessions(initial)
        val sender = RecordingSender().apply {
            outbox.value = listOf(OutboxMessage("refused-1", key, "Try again after stop", DeliveryState.Refused, error = "agent_stopped"))
        }
        val starts = AtomicInteger(0)
        val creation = object : AgentCreationService {
            override val scope = "test"
            override suspend fun launchers(machineId: String) = emptyList<AgentLauncher>()
            override suspend fun directories(machineId: String, path: String) = AgentDirectories(path = path)
            override suspend fun start(request: AgentStartRequest, operationId: String): AgentStartResult {
                starts.incrementAndGet()
                return AgentStartResult.Created(live)
            }
            override suspend fun operation(operationId: String) = AgentStartResult.Unknown
        }
        val coordinator = StoppedAgentResumeCoordinator({ creation })

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Brief) {
                ChatScreen(
                    key,
                    fakeChats(),
                    sender,
                    fakeInteractions,
                    sessions,
                    onBack = {},
                    onTerminal = {},
                    onResumeInTerminal = {},
                    chrome = ChatChromeBindings(worktrees = { creation }, stoppedResume = coordinator),
                )
            }
        }
        rule.waitForIdle()

        rule.onNodeWithText("Retry").assertIsEnabled().performClick()
        rule.waitUntil(5_000) { sender.retried.size == 1 }
        rule.waitForIdle()

        assertEquals(1, starts.get())
        assertEquals(listOf("refused-1"), sender.retried.toList())
    }

    @Test fun degradedBoundariesKeepClearFallbacksAndNeverExposeAutoResumeComposer() {
        val stopped = stoppedClaude()
        val sessions = RecordingSessions(stopped)
        val sender = RecordingSender()
        val actions = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
        }
        var historyReadOnly by mutableStateOf(false)

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                ChatScreen(
                    key,
                    fakeChats(),
                    sender,
                    fakeInteractions,
                    sessions,
                    onBack = {},
                    onTerminal = {},
                    onResumeInTerminal = {},
                    chrome = ChatChromeBindings(actions = actions),
                    historyReadOnly = historyReadOnly,
                )
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-stopped-auto-resume-hint").assertIsDisplayed()

        // 1. NoEngine degrades to ChatStoppedNote without an editable composer.
        rule.runOnIdle {
            sessions.machines.value = listOf(Machine("desk", "Workstation", online = true, engineHosts = emptyList()))
        }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-stopped").assertIsDisplayed()
        rule.onAllNodes(hasSetTextAction()).assertCountEquals(0)
        rule.onAllNodesWithTag("chat-stopped-auto-resume-hint").assertCountEquals(0)

        // 2. Offline machine keeps disabled composer and no auto-resume hint.
        rule.runOnIdle {
            sessions.machines.value = listOf(Machine("desk", "Workstation", online = false, engineHosts = listOf("herdr")))
        }
        rule.waitForIdle()
        rule.onAllNodesWithTag("chat-stopped").assertCountEquals(0)
        rule.onAllNodesWithTag("chat-stopped-auto-resume-hint").assertCountEquals(0)
        rule.onNode(SemanticsMatcher.keyIsDefined(SemanticsProperties.EditableText), useUnmergedTree = true).assertIsNotEnabled()

        // 3. Codex special read-only takeover stays on explicit takeover chrome, not auto-resume composer.
        rule.runOnIdle {
            sessions.machines.value = listOf(Machine("desk", "Workstation", online = true, engineHosts = listOf("herdr")))
            sessions.sessions.value = listOf(
                stopped.copy(
                    agent = "codex",
                    sourceKind = "codex_history",
                    capabilities = SessionCapabilities(
                        read = true,
                        terminal = true,
                        takeover = CodexTakeoverCapability(running = false, canResume = true),
                    ),
                ),
            )
        }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-source-takeover").assertIsDisplayed()
        rule.onNodeWithTag("chat-stopped").assertIsDisplayed()
        rule.onAllNodes(hasSetTextAction()).assertCountEquals(0)

        // 4. Archived agent shows archived notice without editable composer.
        rule.runOnIdle {
            sessions.sessions.value = listOf(stopped.copy(archived = true))
        }
        rule.waitForIdle()
        rule.onNodeWithTag("archived-agent-notice").assertIsDisplayed()
        rule.onAllNodes(hasSetTextAction()).assertCountEquals(0)

        // 5. Read-only history preview never exposes editable composer.
        rule.runOnIdle {
            sessions.sessions.value = listOf(stopped)
            historyReadOnly = true
        }
        rule.waitForIdle()
        rule.onAllNodes(hasSetTextAction()).assertCountEquals(0)
        rule.onAllNodesWithTag("chat-stopped-auto-resume-hint").assertCountEquals(0)
    }
}
