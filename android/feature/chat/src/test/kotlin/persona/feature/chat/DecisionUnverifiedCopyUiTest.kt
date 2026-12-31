package persona.feature.chat

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.api.AskAnswer
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.OfferUnverifiedCause
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoExecutionPermission
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.TasksStore

/**
 * B4c follow-up (#40625) Android decision-card unverified copy coverage:
 *
 * The chat decision card passes [persona.core.designsystem.ExecutionPermissionSurface.Decision] so every unverified
 * cause shows decision-specific reason and recovery copy, never the plan preview's "Use Edit" instructions, and an
 * unknown or absent cause omits the recovery line.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h2600dp-xhdpi")
class DecisionUnverifiedCopyUiTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

    @After fun close() {
        scope.cancel()
    }

    private val connection = object : HubConnection {
        override val state = MutableStateFlow<ConnectionState>(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class FakeTasksApi(private val todo: Todo) : TasksApi {
        override suspend fun todos(): List<Todo> = listOf(todo)
        override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        override suspend fun answerTask(todoId: String, askedAt: String, answer: AskAnswer) = Unit
    }

    private fun permission(
        cause: OfferUnverifiedCause?,
        launcher: String? = "cc-wrap",
        machine: String? = "mac-studio",
    ): TodoExecutionPermission = TodoExecutionPermission(
        revision = "rev-1",
        machine = machine,
        agent = "Claude Code",
        launcher = launcher,
        host = "herdr",
        mode = "auto",
        source = "launcher",
        allowedModes = listOf("default", "auto"),
        reason = "unverified",
        unverifiedCause = cause,
        workspace = "/Users/me/app-fix",
    )

    private fun mount(options: List<TodoDecisionOption>) {
        val askedAt = "2026-12-20T09:00:00Z"
        val ask = TodoAsk(
            outcome = "decide",
            askedAt = askedAt,
            question = "Switch to a writable workspace to fix?",
            options = options,
        )
        val todo = Todo(id = "todo-unverified-copy", title = "Fix auth token refresh", ask = ask)
        val store = TasksStore(FakeTasksApi(todo), connection, scope).also { it.reloadTodos() }
        val host = AssistantTaskHost(
            tasks = store,
            conversation = "conv-1",
            sessions = emptyList(),
            machineName = { if (it == "mac-studio") "Mac Studio" else it },
            onOpen = {},
            onError = { throw it },
            say = {},
        )
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Column(Modifier.verticalScroll(rememberScrollState())) {
                    TaskDecisionAnswers(todo, ask, host, onOpen = {})
                }
            }
        }
        rule.waitForIdle()
    }

    private fun editTextsWithin(tag: String): List<String> =
        rule.onAllNodes(hasText("Edit", substring = true) and hasAnyAncestor(hasTestTag(tag)), useUnmergedTree = true)
            .fetchSemanticsNodes()
            .map { node -> node.config.getOrNull(SemanticsProperties.Text)?.joinToString("|") { it.text }.orEmpty() }

    @Test fun decisionCardUsesDecisionCopyForEveryUnverifiedCauseWithoutPlanEditHints() {
        mount(
            listOf(
                TodoDecisionOption(label = "Start", executionPermission = permission(OfferUnverifiedCause.AgentUnknown)),
                TodoDecisionOption(label = "Continue", executionPermission = permission(OfferUnverifiedCause.AgentSettings)),
                TodoDecisionOption(label = "Retry", executionPermission = permission(OfferUnverifiedCause.ComputerOffline)),
                TodoDecisionOption(label = "Fix", executionPermission = permission(OfferUnverifiedCause.TargetUnresolved)),
                TodoDecisionOption(label = "Refresh", executionPermission = permission(OfferUnverifiedCause.CardOutdated)),
            ),
        )
        val expected = listOf(
            "Persona can’t tell which Agent the launcher “cc-wrap” runs, so it can’t check this permission for you." to
                "To go on: have Persona close this read-only task and start a new one, and confirm the permission yourself on its Start card. Or switch to a launcher it recognizes, such as Claude Code.",
            "This Agent’s own settings decide its permission, so Persona can’t allow it here." to
                "To go on: have Persona close this read-only task and start a new one.",
            "Mac Studio isn’t connected right now." to
                "Choose this once the computer is back. To use another one, have Persona start a new task.",
            "Persona couldn’t settle ahead of time the computer, folder or launcher this task needs." to
                "To go on: have Persona close this read-only task and start a new one that names the computer and folder.",
            "This card no longer matches the task’s current conversation or folder." to
                "If it still says this after a refresh, ask Persona for a new card.",
        )
        expected.forEachIndexed { index, (why, next) ->
            val prefix = "decision-exec-perm-$index"
            rule.onNodeWithTag("$prefix-blocked", useUnmergedTree = true).assertTextEquals(why)
            rule.onNodeWithTag("$prefix-next", useUnmergedTree = true).assertTextEquals(next)
            assertTrue("decision cause $index never falls back to Edit", editTextsWithin(prefix).isEmpty())
        }
        assertTrue(
            "the decision card renders no Edit instruction at all",
            rule.onAllNodesWithText("Edit", substring = true, useUnmergedTree = true)
                .fetchSemanticsNodes().isEmpty(),
        )
    }

    @Test fun decisionCardUnknownOrAbsentCauseUsesRefreshCopyAndOmitsNext() {
        mount(
            listOf(
                TodoDecisionOption(
                    label = "Start",
                    executionPermission = permission(OfferUnverifiedCause.Unknown("future_unknown")),
                ),
                TodoDecisionOption(label = "Continue", executionPermission = permission(null)),
            ),
        )
        for (index in 0..1) {
            val prefix = "decision-exec-perm-$index"
            rule.onNodeWithTag("$prefix-blocked", useUnmergedTree = true)
                .assertTextEquals("Couldn’t verify permissions. Refresh and try again.")
            rule.onNodeWithTag("$prefix-next", useUnmergedTree = true).assertDoesNotExist()
            assertTrue("unknown decision cause $index never falls back to Edit", editTextsWithin(prefix).isEmpty())
        }
    }
}
