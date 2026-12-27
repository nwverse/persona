package persona.feature.chat

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FeedResponse
import persona.core.contracts.FoldedAs
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionInfo
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.SessionsRepository
import persona.core.contracts.api.TasksApi
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalHubFeatures
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.SideFold
import persona.core.domain.tasks.TasksStore

/**
 * Stop on a read-only request card (#41762) acts on the exact requesting session ([Interaction.sessionKey])
 * and is shown if and only if that session can be interrupted — for the chat's own card, a child task's card,
 * and a folded side chat's card, in both Agent chats (`InteractionPanel`) and Assistant chats (`ToDecidePanel`).
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1400dp", application = QuestionTestApplication::class)
class CardStopRoutingTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    @After fun close() { scope.cancel() }

    private fun orcaSession(
        sessionId: String,
        canInterrupt: Boolean,
        machineId: String = "box",
        assistant: Boolean = false,
        foldedUnder: String? = null,
        foldedAs: String? = null,
    ) = Session(
        machineId = machineId,
        sessionId = sessionId,
        title = "Session $sessionId",
        agent = "claude",
        status = "blocked",
        state = "needs_you",
        assistant = assistant,
        sourceKind = "runtime",
        sourceInstanceId = "orca",
        foldedUnder = foldedUnder,
        foldedAs = foldedAs,
        capabilities = SessionCapabilities(
            read = true,
            send = true,
            approve = false,
            interrupt = canInterrupt,
        ),
    )

    private fun orcaCard(
        id: String,
        sessionId: String,
        machineId: String = "box",
        foldedUnder: String? = null,
        foldedAs: String? = null,
    ) = Interaction(
        id = id,
        machineId = machineId,
        sessionId = sessionId,
        sessionTitle = "Session $sessionId",
        kind = "permission",
        toolName = "Bash",
        toolInput = buildJsonObject { put("command", "git status") },
        foldedUnder = foldedUnder,
        foldedAs = foldedAs,
        terminalOnly = true,
        answerIn = "orca",
    )

    private fun mountChat(
        parent: Session,
        listed: List<Session>,
        pending: List<Interaction>,
        todos: List<Todo> = emptyList(),
        renderStyle: ChatRenderStyle = ChatRenderStyle.Agent,
        features: Set<String> = emptySet(),
    ): MutableList<Pair<SessionKey, ChatAction>> {
        val executed = mutableListOf<Pair<SessionKey, ChatAction>>()
        val actions = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction): ChatActionResult {
                executed += session.key to action
                return ChatActionResult.Done
            }
            override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Unknown
            override suspend fun info(session: Session) = SessionInfo(session.sessionId)
        }
        val chats = object : ChatRepository {
            override fun observe(session: SessionKey) = MutableStateFlow(ChatSnapshot(loading = false))
            override suspend fun loadOlder(session: SessionKey) = Unit
            override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int): List<Item> = emptyList()
        }
        val sender = object : MessageSender {
            override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
            override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = Unit
        }
        val interactions = object : InteractionCenter {
            override val pending = MutableStateFlow(pending)
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
        }
        val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow(
                listed.map { it.machineId }.distinct().map { Machine(it, "Computer $it", online = true) },
            )
            override val sessions = MutableStateFlow(listed)
            override suspend fun refresh() = Unit
        }
        val tasks = if (todos.isEmpty()) null else {
            val api = object : TasksApi {
                override suspend fun todos() = todos
                override suspend fun feed(conversation: String, since: String?) = FeedResponse(emptyList())
                override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
                override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
                override suspend fun retryTask(todoId: String): Todo = error("unused")
                override suspend fun removeTask(todoId: String) = Unit
                override suspend fun route(conversation: String, todoId: String, text: String) = error("unused")
                override suspend fun today(conversation: String) = error("unused")
                override suspend fun mainConversation() = parent.sessionId
                override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
            }
            val connection = object : HubConnection {
                override val state = MutableStateFlow(ConnectionState.Online)
                override val events = MutableSharedFlow<ServerEvent>()
                override fun reconnect() = Unit
                override fun send(message: JsonObject) = true
            }
            TasksStore(api, connection, scope).also { it.reloadTodos() }
        }
        val chrome = ChatChromeBindings(
            actions = actions,
            tasks = tasks,
            requestId = pending.firstOrNull()?.id,
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                CompositionLocalProvider(LocalHubFeatures provides features) {
                    ChatScreen(
                        sessionKey = parent.key,
                        repository = chats,
                        sender = sender,
                        interactions = interactions,
                        sessions = sessions,
                        onBack = {},
                        chrome = chrome,
                        renderStyle = renderStyle,
                        showTopBar = false,
                    )
                }
            }
        }
        Snapshot.sendApplyNotifications()
        repeat(4) { rule.mainClock.advanceTimeByFrame() }
        rule.waitForIdle()
        return executed
    }

    @Test fun ownCardStopInterruptsOwnSessionWhenInterruptible() {
        val own = orcaSession("own", canInterrupt = true)
        val card = orcaCard("ix-own", "own")
        val executed = mountChat(own, listOf(own), listOf(card))

        rule.onNodeWithTag("interaction-card-stop").performClick()
        rule.waitForIdle()

        assertEquals(listOf(own.key to ChatAction.Interrupt), executed)
    }

    @Test fun ownCardHidesStopWhenOwnSessionCannotInterrupt() {
        val own = orcaSession("own", canInterrupt = false)
        val card = orcaCard("ix-own-no", "own")
        mountChat(own, listOf(own), listOf(card))

        rule.onNodeWithTag("interaction-card-to-read").assertExists()
        rule.onAllNodesWithTag("interaction-card-stop").assertCountEquals(0)
    }

    @Test fun childTaskCardStopInterruptsChildNotParent() {
        val parent = orcaSession("parent", canInterrupt = true)
        val child = orcaSession("task-child", canInterrupt = true)
        val todo = Todo("todo-1", "Child task", origin = parent.sessionId, agents = listOf(TodoAgent(child.machineId, child.sessionId)))
        val card = orcaCard("ix-task-child", child.sessionId)
        val executed = mountChat(parent, listOf(parent, child), listOf(card), todos = listOf(todo))

        rule.onNodeWithTag("interaction-card-stop").performClick()
        rule.waitForIdle()

        assertEquals(listOf(child.key to ChatAction.Interrupt), executed)
    }

    @Test fun childTaskCardShowsStopWhenOnlyChildCanInterrupt() {
        val parent = orcaSession("parent", canInterrupt = false)
        val child = orcaSession("task-child", canInterrupt = true)
        val todo = Todo("todo-1", "Child task", origin = parent.sessionId, agents = listOf(TodoAgent(child.machineId, child.sessionId)))
        val card = orcaCard("ix-task-child-only", child.sessionId)
        val executed = mountChat(parent, listOf(parent, child), listOf(card), todos = listOf(todo))

        rule.onNodeWithTag("interaction-card-stop").performClick()
        rule.waitForIdle()

        assertEquals(listOf(child.key to ChatAction.Interrupt), executed)
    }

    @Test fun childTaskCardHidesStopWhenOnlyParentCanInterrupt() {
        val parent = orcaSession("parent", canInterrupt = true)
        val child = orcaSession("task-child", canInterrupt = false)
        val todo = Todo("todo-1", "Child task", origin = parent.sessionId, agents = listOf(TodoAgent(child.machineId, child.sessionId)))
        val card = orcaCard("ix-task-child-no", child.sessionId)
        mountChat(parent, listOf(parent, child), listOf(card), todos = listOf(todo))

        rule.onNodeWithTag("interaction-card-to-read").assertExists()
        rule.onAllNodesWithTag("interaction-card-stop").assertCountEquals(0)
    }

    @Test fun childTaskCardInAssistantToDecidePanelStopsChildWhenInterruptible() {
        val assistant = orcaSession("main", canInterrupt = false, assistant = true)
        val child = orcaSession("task-child", canInterrupt = true)
        val todo = Todo("todo-1", "Orca task", origin = assistant.sessionId, agents = listOf(TodoAgent(child.machineId, child.sessionId)))
        val card = orcaCard("ix-assistant-child", child.sessionId)
        val executed = mountChat(
            assistant,
            listOf(assistant, child),
            listOf(card),
            todos = listOf(todo),
            renderStyle = ChatRenderStyle.Assistant,
        )

        rule.onNodeWithTag("interaction-card-stop").performClick()
        rule.waitForIdle()

        assertEquals(listOf(child.key to ChatAction.Interrupt), executed)
    }

    @Test fun childTaskCardInAssistantToDecidePanelHidesStopWhenChildCannotInterrupt() {
        val assistant = orcaSession("main", canInterrupt = true, assistant = true)
        val child = orcaSession("task-child", canInterrupt = false)
        val todo = Todo("todo-1", "Orca task", origin = assistant.sessionId, agents = listOf(TodoAgent(child.machineId, child.sessionId)))
        val card = orcaCard("ix-assistant-child-no", child.sessionId)
        mountChat(
            assistant,
            listOf(assistant, child),
            listOf(card),
            todos = listOf(todo),
            renderStyle = ChatRenderStyle.Assistant,
        )

        rule.onNodeWithTag("interaction-card-to-read").assertExists()
        rule.onAllNodesWithTag("interaction-card-stop").assertCountEquals(0)
    }

    @Test fun foldedSideCardStopInterruptsSideNotParent() {
        val parent = orcaSession("parent", canInterrupt = true)
        val side = orcaSession("side-1", canInterrupt = true, foldedUnder = parent.sessionId, foldedAs = FoldedAs.SIDE)
        val card = orcaCard("ix-side", side.sessionId, foldedUnder = parent.sessionId, foldedAs = FoldedAs.SIDE)
        val executed = mountChat(parent, listOf(parent, side), listOf(card), features = setOf(SideFold.FEATURE))

        rule.onNodeWithTag("interaction-card-stop").performClick()
        rule.waitForIdle()

        assertEquals(listOf(side.key to ChatAction.Interrupt), executed)
    }

    @Test fun foldedSideCardShowsStopWhenOnlySideCanInterrupt() {
        val parent = orcaSession("parent", canInterrupt = false)
        val side = orcaSession("side-1", canInterrupt = true, foldedUnder = parent.sessionId, foldedAs = FoldedAs.SIDE)
        val card = orcaCard("ix-side-only", side.sessionId, foldedUnder = parent.sessionId, foldedAs = FoldedAs.SIDE)
        val executed = mountChat(parent, listOf(parent, side), listOf(card), features = setOf(SideFold.FEATURE))

        rule.onNodeWithTag("interaction-card-stop").performClick()
        rule.waitForIdle()

        assertEquals(listOf(side.key to ChatAction.Interrupt), executed)
    }

    @Test fun foldedSideCardHidesStopWhenOnlyParentCanInterrupt() {
        val parent = orcaSession("parent", canInterrupt = true)
        val side = orcaSession("side-1", canInterrupt = false, foldedUnder = parent.sessionId, foldedAs = FoldedAs.SIDE)
        val card = orcaCard("ix-side-no", side.sessionId, foldedUnder = parent.sessionId, foldedAs = FoldedAs.SIDE)
        mountChat(parent, listOf(parent, side), listOf(card), features = setOf(SideFold.FEATURE))

        rule.onNodeWithTag("interaction-card-to-read").assertExists()
        rule.onAllNodesWithTag("interaction-card-stop").assertCountEquals(0)
    }

    @Test fun mixedStackGatesStopPerCard() {
        val parent = orcaSession("parent", canInterrupt = true)
        val sideBlocked = orcaSession("side-no", canInterrupt = false, foldedUnder = parent.sessionId, foldedAs = FoldedAs.SIDE)
        val ownCard = orcaCard("ix-own", parent.sessionId)
        val sideCard = orcaCard("ix-side-blocked", sideBlocked.sessionId, foldedUnder = parent.sessionId, foldedAs = FoldedAs.SIDE)
        val executed = mountChat(
            parent,
            listOf(parent, sideBlocked),
            listOf(ownCard, sideCard),
            features = setOf(SideFold.FEATURE),
        )

        rule.onAllNodes(hasTestTag("interaction-card-stop") and hasAnyAncestor(hasTestTag("pending-card-ix-own"))).assertCountEquals(1)
        rule.onAllNodes(hasTestTag("interaction-card-stop") and hasAnyAncestor(hasTestTag("pending-card-ix-side-blocked"))).assertCountEquals(0)
        rule.onNode(hasTestTag("interaction-card-stop") and hasAnyAncestor(hasTestTag("pending-card-ix-own"))).performClick()
        rule.waitForIdle()

        assertEquals(listOf(parent.key to ChatAction.Interrupt), executed)
    }

    @Test fun cardStopSessionResolvesExactSessionAcrossAllSourcesAndNeverFallsBackToParent() {
        val parent = orcaSession("parent", canInterrupt = true)
        val childOutOfWindow = orcaSession("child-bounded", canInterrupt = true, foldedUnder = parent.sessionId)
        val sideOutOfWindow = orcaSession("side-bounded", canInterrupt = true, foldedUnder = parent.sessionId, foldedAs = FoldedAs.SIDE)
        val lookupOnly = orcaSession("lookup-only", canInterrupt = true)
        val taskRaw = orcaSession("task-agent", canInterrupt = true, machineId = "box")
        val namespacedParent = parent.copy(machineId = "box~g0123abcd")
        val namespacedTaskCard = orcaCard("ix-ns-task", taskRaw.sessionId, machineId = "box~g0123abcd")

        // Bounded-hub child (in childSessions, absent from sessionList) resolves to exact child.
        assertEquals(
            childOutOfWindow,
            cardStopSession(
                request = orcaCard("ix-cb", childOutOfWindow.sessionId, foldedUnder = parent.sessionId),
                chatSession = parent,
                sessionList = listOf(parent),
                childSessions = mapOf(childOutOfWindow.key to childOutOfWindow),
            ),
        )
        // Bounded-hub folded side (in sideSessions, absent from sessionList) resolves to exact side.
        assertEquals(
            sideOutOfWindow,
            cardStopSession(
                request = orcaCard("ix-sb", sideOutOfWindow.sessionId, foldedUnder = parent.sessionId, foldedAs = FoldedAs.SIDE),
                chatSession = parent,
                sessionList = listOf(parent),
                sideSessions = listOf(sideOutOfWindow),
            ),
        )
        // Lookup row resolves by exact SessionKey.
        assertEquals(
            lookupOnly,
            cardStopSession(
                request = orcaCard("ix-lk", lookupOnly.sessionId),
                chatSession = parent,
                sessionList = listOf(parent),
                lookupSessions = listOf(lookupOnly),
            ),
        )
        // Task agent session only in taskAgentSessions preserves the request's multi-hub machine namespace.
        val resolvedTask = cardStopSession(
            request = namespacedTaskCard,
            chatSession = namespacedParent,
            sessionList = listOf(namespacedParent),
            taskAgentSessions = mapOf(taskRaw.key to taskRaw),
            chatKey = namespacedParent.key,
        )
        assertEquals(namespacedTaskCard.sessionKey, resolvedTask?.key)
        // Mismatched group namespace never matches taskAgentSessions.
        org.junit.Assert.assertNull(
            cardStopSession(
                request = namespacedTaskCard.copy(machineId = "box~g9999ffff"),
                chatSession = namespacedParent,
                sessionList = listOf(namespacedParent),
                taskAgentSessions = mapOf(taskRaw.key to taskRaw),
                chatKey = namespacedParent.key,
            ),
        )
        // Unknown session never falls back to parent.
        org.junit.Assert.assertNull(
            cardStopSession(
                request = orcaCard("ix-missing", "unknown-child", foldedUnder = parent.sessionId),
                chatSession = parent,
                sessionList = listOf(parent),
            ),
        )
        // Non-terminal_only, readOnly, offline, and managerOffline always hide Stop.
        org.junit.Assert.assertNull(
            cardStopSession(orcaCard("ix-ord", parent.sessionId).copy(terminalOnly = false), parent, listOf(parent)),
        )
        org.junit.Assert.assertNull(
            cardStopSession(orcaCard("ix-ro", parent.sessionId), parent, listOf(parent), readOnly = true),
        )
        org.junit.Assert.assertNull(
            cardStopSession(orcaCard("ix-off", parent.sessionId), parent, listOf(parent), online = false),
        )
        org.junit.Assert.assertNull(
            cardStopSession(
                orcaCard("ix-mgr-off", parent.sessionId),
                parent,
                listOf(parent),
                managerOffline = { it.key == parent.key },
            ),
        )
    }

    @Test fun unconfirmedChildStopVerifiesAgainstChildNotParent() {
        val parent = orcaSession("parent", canInterrupt = true)
        val child = orcaSession("child", canInterrupt = true)
        val verified = mutableListOf<SessionKey>()
        val actions = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Unknown
            override suspend fun verify(session: Session, action: ChatAction): ChatActionResult {
                verified += session.key
                return ChatActionResult.Done
            }
            override suspend fun info(session: Session) = SessionInfo(session.sessionId)
        }
        val res = androidx.test.core.app.ApplicationProvider.getApplicationContext<android.content.Context>().resources
        val state = ChatChromeState(res, actions, scope, refresh = {}, onClosed = {})

        state.run(child, ChatAction.Interrupt)
        assertEquals(ChatAction.Interrupt, state.pending)
        assertEquals(child, state.pendingSession)

        // Even if a caller passes the parent session when verifying, ChatChromeState verifies pendingSession (child).
        state.run(parent, ChatAction.Interrupt, verify = true)
        assertEquals(listOf(child.key), verified)
        org.junit.Assert.assertNull(state.pending)
        org.junit.Assert.assertNull(state.pendingSession)
    }
}
