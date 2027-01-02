package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onFirst
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.time.Instant
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Delegate
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Question
import persona.core.contracts.Resolution
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.tasks.Asker
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.conversationTaskKeys
import persona.core.domain.tasks.passedUpAskers
import persona.core.domain.tasks.passedUpFrom
import persona.core.domain.tasks.trayRequests

/** What is drawn while nothing says whether a card belongs in the main chat, and of a task whose Agent's row is lost (#51926). */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi", application = QuestionTestApplication::class)
class WithheldCardUiTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
    private var style by mutableStateOf(AppStyle.Glass)
    private var dark by mutableStateOf(false)

    @After fun stop() = scope.cancel()

    private val card = Interaction("up", "box", "helper", sessionTitle = "Quiet garden", kind = "question", foldedUnder = "trip",
        questions = listOf(Question(question = "Which seeds should I order?")), delegate = Delegate(reason = "Only the owner knows."), createdAt = "2026-11-10T08:00:00Z")

    private fun shoot(name: String) {
        val output = File(System.getProperty("persona.shots") ?: "build/withheld-card-shots").also { it.mkdirs() }
        for (choice in AppStyle.entries) for (night in listOf(false, true)) {
            rule.runOnIdle { style = choice; dark = night }
            val bitmap = rule.onRoot().captureToImage().asAndroidBitmap()
            File(output, "$name-${choice.name.lowercase()}-${if (night) "dark" else "light"}.png").outputStream()
                .use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }
        rule.runOnIdle { style = AppStyle.Glass; dark = false }
    }

    @Test fun theStackSaysOnlyThatAnotherConversationAsksUntilItIsOpened() {
        val from = passedUpFrom(setOf("trip"), emptyList(), SessionKey("hub", "main"), AgentPreferences(), asked = setOf(card.sessionKey))
        var opened by mutableStateOf(emptySet<String>())
        val state = ToDecideState().apply { show(listOf("up")) }
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                Column(Modifier.fillMaxWidth().background(PersonaTheme.palette.background)) {
                    val cards = toDecideCards(emptyList(), listOf(card), emptySet(), from.copy(opened = opened)) { it.sessionTitle }
                    val ids = cards.map(ToDecideCard::id)
                    if (state.isCollapsed(ids)) return@Column
                    if (cards[0].withheld) ToDecideWithheld(cards[0], ids, 0, state) { opened = setOf("up") }
                    else ToDecidePanel(cards[0], ids, 0, state, 510.dp, null, busy = false, uncertain = false, linkVisible = false,
                        blocked = null, onViewSource = null, onAnswer = {})
                }
            }
        }
        rule.onNodeWithText("Another conversation", substring = true).assertIsDisplayed()
        for (words in listOf("Which seeds should I order?", "Quiet garden", "Only the owner knows.")) rule.onAllNodesWithText(words, substring = true).assertCountEquals(0)
        shoot("stack")
        rule.onNodeWithContentDescription("Expand").performClick()
        rule.onAllNodesWithText("Which seeds should I order?").onFirst().assertIsDisplayed()
        rule.onNodeWithTag("to-decide-withheld").assertDoesNotExist()
    }

    private fun host(todos: List<Todo> = emptyList()): AssistantTaskHost {
        val api = object : TasksApi {
            override val features = MutableStateFlow(setOf("sessions_lookup"))
            override suspend fun todos() = todos
            override suspend fun feed(conversation: String, since: String?) = FeedResponse()
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("must not start")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("must not start")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String = "main"
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        }
        val connection = object : HubConnection {
            override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
            override val events = MutableSharedFlow<ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val tasks = TasksStore(api, connection, scope).also {
            it.mainConversation.value = "main"
            it.reloadTodos()
        }
        return AssistantTaskHost(tasks, "main", emptyList(), { "Computer" }, {}, {}, {}, sheet = mutableStateOf(null))
    }

    private fun trays(host: AssistantTaskHost, tray: AssistantTray, requests: List<Interaction> = emptyList(), onReview: (Interaction) -> Unit = {}) {
        val sessions = listOf(Session("hub", "trip", assistant = true))
        val from = passedUpFrom(setOf("trip"), sessions, SessionKey("hub", "main"), AgentPreferences(), asked = passedUpAskers(requests, SessionKey("hub", "main"), setOf("trip")))
        val state = AssistantTrayState().apply { expanded = tray }
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                Column(Modifier.fillMaxWidth().background(PersonaTheme.palette.background)) {
                    AssistantTrays(host, state, requests, emptyList(), { 600.dp }, busy = false, enabled = true,
                        onApprove = { error("never by itself") }, onReview = onReview, onSend = {}, passedUpFrom = from)
                }
            }
        }
        rule.waitForIdle()
    }

    @Test fun theTrayListsAndCountsItWithoutItsWords() {
        var reviewed: Interaction? = null
        trays(host(), AssistantTray.NeedsYou, listOf(card)) { reviewed = it }
        rule.onNodeWithText("Another conversation").assertIsDisplayed()
        for (words in listOf("Which seeds should I order?", "Quiet garden")) rule.onAllNodesWithText(words, substring = true).assertCountEquals(0)
        shoot("tray")
        rule.onNodeWithTag("assistant-decision-up").performClick()
        assertEquals("the way to it is its own", SessionKey("box", "helper") to "up", reviewed?.let { it.sessionKey to it.id })
        assertFalse(reviewed.toString().contains("seeds"))
    }

    /** An Agent that asks by itself, with the row an earlier run kept: neither its name nor its request, and nothing to approve unseen. */
    @Test fun aKeptRowOffersNoApproval() {
        val solo = Session("box", "solo", title = "Quiet garden", state = "needs_you", status = "blocked", manager = "assistant")
        val permission = Interaction("own", "box", "solo", sessionTitle = "Quiet garden", kind = "permission", toolName = "Bash", summary = "rm -r seeds", createdAt = "2026-11-10T08:00:00Z")
        val main = SessionKey("hub", "main")
        var heard by mutableStateOf(emptyMap<SessionKey, Asker>())
        val state = AssistantTrayState().apply { expanded = AssistantTray.NeedsYou }
        val host = AssistantTaskHost(host().tasks, "main", listOf(solo), { "Computer" }, {}, {}, {}, sheet = mutableStateOf(null))
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                Column(Modifier.fillMaxWidth().background(PersonaTheme.palette.background)) {
                    val from = passedUpFrom(emptySet(), listOf(solo), main, AgentPreferences(), heard, rowsDecide = false)
                    AssistantTrays(host, state, trayRequests(main, listOf(permission), listOf(solo), emptySet(), "assistant", "assistant", passedUpFrom = from), emptyList(), { 600.dp },
                        busy = false, enabled = true, onApprove = { error("never unseen") }, onReview = {}, onSend = {}, passedUpFrom = from)
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithText("Another conversation").assertIsDisplayed()
        rule.onNodeWithText("Review").assertIsDisplayed()
        for (words in listOf("Approve", "Quiet garden", "seeds")) rule.onAllNodesWithText(words, substring = true).assertCountEquals(0)
        shoot("agent")
        rule.runOnIdle { heard = mapOf(solo.key to Asker.of(solo)) }
        rule.waitForIdle()
        rule.onNodeWithText("Quiet garden").assertIsDisplayed()
        rule.onNodeWithText("Approve").assertIsDisplayed()
        rule.runOnIdle { heard = mapOf(solo.key to Asker(hidden = true, current = false)) }
        rule.waitForIdle()
        rule.onAllNodesWithText("Another conversation").assertCountEquals(0)
    }

    /** Two cards of such an Agent: the one that was opened is there to read, the other is still closed, and neither is approved in one tap. */
    @Test fun openingOneCardOfAnAgentOpensThatOneAlone() {
        val solo = Session("box", "solo", title = "Quiet garden", state = "needs_you", status = "blocked", manager = "assistant")
        val both = listOf("first" to "rm -r seeds", "second" to "rm -r tools").mapIndexed { index, (id, words) ->
            Interaction(id, "box", "solo", sessionTitle = "Quiet garden", kind = "permission", toolName = "Bash", summary = words, createdAt = "2026-11-10T08:0$index:00Z") }
        val main = SessionKey("hub", "main")
        var pending by mutableStateOf(both)
        var opened by mutableStateOf(setOf("first"))
        val state = AssistantTrayState().apply { expanded = AssistantTray.NeedsYou }
        val host = AssistantTaskHost(host().tasks, "main", listOf(solo), { "Computer" }, {}, {}, {}, sheet = mutableStateOf(null))
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                Column(Modifier.fillMaxWidth().background(PersonaTheme.palette.background)) {
                    val from = passedUpFrom(emptySet(), listOf(solo), main, AgentPreferences(), emptyMap(), opened = opened, rowsDecide = false)
                    AssistantTrays(host, state, trayRequests(main, pending, listOf(solo), emptySet(), "assistant", "assistant", passedUpFrom = from), emptyList(), { 600.dp },
                        busy = false, enabled = true, onApprove = { error("never by itself") }, onReview = {}, onSend = {}, passedUpFrom = from)
                }
            }
        }
        fun words(text: String, count: Int) = rule.onAllNodesWithText(text, substring = true).assertCountEquals(count)
        rule.waitForIdle()
        words("rm -r seeds", 1); words("Quiet garden", 1); words("rm -r tools", 0); words("Another conversation", 0); words("Approve", 0)
        shoot("agent-opened")
        rule.runOnIdle { pending = both.drop(1) }
        rule.waitForIdle()
        words("Another conversation", 1); words("rm -r tools", 0); words("Quiet garden", 0); words("Approve", 0)
        rule.runOnIdle { pending = both; opened = setOf("second") }
        rule.waitForIdle()
        words("Another conversation", 1); words("rm -r", 0); words("Quiet garden", 0); words("Approve", 0)
    }

    /** A task's card keeps the task's name and its words. Its row and Approve all offer one tap together: once the hub has given its Agent's row. */
    @Test fun aTasksCardIsApprovedInOneTapOnTheHubsWordAlone() {
        val at = Instant.now().minusSeconds(600)
        val todo = JsonCodec.decodeFromString(Todo.serializer(), """{"id":"t","title":"Plant the beds","origin":"main","created_at":"$at",
            "updated_at":"$at","agents":[{"machine_id":"box","session_id":"w","linked_at":"$at"}]}""")
        val worker = Session("box", "w", title = "Quiet garden", state = "needs_you", status = "blocked", manager = "assistant")
        val cards = listOf("first" to "Dig the beds", "second" to "Order the seeds").mapIndexed { index, (id, words) ->
            Interaction(id, "box", "w", kind = "permission", toolName = "Bash", summary = words, createdAt = at.plusSeconds(index.toLong()).toString()) }
        val main = SessionKey("hub", "main")
        var heard by mutableStateOf(emptyMap<SessionKey, Asker>())
        val approved = mutableListOf<List<Pair<Interaction, Resolution>>>()
        var reviewed: Interaction? = null
        val state = AssistantTrayState().apply { expanded = AssistantTray.NeedsYou }
        val host = AssistantTaskHost(host(listOf(todo)).tasks, "main", listOf(worker), { "Computer" }, {}, {}, {}, sheet = mutableStateOf(null))
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                Column(Modifier.fillMaxWidth().background(PersonaTheme.palette.background)) {
                    val from = passedUpFrom(emptySet(), listOf(worker), main, AgentPreferences(), heard, rowsDecide = false)
                    val requests = trayRequests(main, cards, listOf(worker), conversationTaskKeys(listOf(todo), main), "assistant", "assistant", passedUpFrom = from)
                    AssistantTrays(host, state, requests, emptyList(), { 600.dp }, busy = false, enabled = true,
                        onApprove = { approved += listOf(it) }, onReview = { reviewed = it }, onSend = {}, passedUpFrom = from)
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithText("Plant the beds").assertIsDisplayed()
        rule.onAllNodesWithText("Approve", substring = true).assertCountEquals(0)
        rule.onNodeWithTag("assistant-approve-all").assertDoesNotExist()
        shoot("task-kept")
        rule.onNodeWithText("Review").assertIsDisplayed()
        rule.onNodeWithTag("assistant-decision-first").performClick()
        assertEquals("the whole card is the way to it", cards[0] to emptyList<Any>(), reviewed to approved)
        rule.runOnIdle { heard = mapOf(worker.key to Asker.of(worker)) }
        rule.waitForIdle()
        shoot("task-heard")
        rule.onNodeWithText("Approve").assertIsDisplayed()
        rule.onNodeWithTag("assistant-decision-first").performClick()
        rule.onNodeWithTag("assistant-approve-all").performClick()
        rule.waitForIdle()
        assertEquals("the same one, and not the card behind it", listOf(listOf("first"), listOf("first")), approved.map { batch -> batch.map { it.first.id } })
        assertEquals(approved[0], approved[1])
    }

    @Test fun aTaskWhoseAgentHasNoRowIsNotCalledStopped() {
        val at = Instant.now().minusSeconds(600) // a task idle for long is put away
        val todo = JsonCodec.decodeFromString(Todo.serializer(), """{"id":"t","title":"Plant the beds","origin":"main","created_at":"$at",
            "updated_at":"$at","agents":[{"machine_id":"box","session_id":"w","linked_at":"$at"}]}""")
        val host = host(listOf(todo))
        host.tasks.watchAgents(setOf(SessionKey("box", "w")))
        trays(host, AssistantTray.Running)
        rule.onNodeWithText("Plant the beds").assertIsDisplayed()
        rule.onNodeWithText("Unknown").assertIsDisplayed()
        rule.onAllNodesWithText("Stopped").assertCountEquals(0)
        shoot("task")
    }
}
