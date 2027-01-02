package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.JsonCodec
import persona.core.contracts.ServerEvent
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.tasks.AssistantExtra
import persona.core.domain.tasks.TasksStore

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class TodayCardFailedTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
    @After fun close() = scope.cancel()

    private class FakeApi(private val todos: List<Todo> = emptyList()) : TasksApi {
        override suspend fun todos() = todos
        override suspend fun feed(conversation: String, since: String?) = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = "main"
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
    }

    private class FakeConnection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private fun todayItem(bodyJson: String): FeedItem = JsonCodec.decodeFromString(
        """{"id":"today1","conversation":"main","at":"2026-11-10T09:00:00Z","kind":"today","body":$bodyJson}""",
    )

    private fun renderToday(
        bodyJson: String,
        todos: List<Todo> = emptyList(),
        style: AppStyle = AppStyle.Glass,
        dark: Boolean = false,
    ): androidx.compose.runtime.MutableState<TaskSheet?> {
        val store = TasksStore(FakeApi(todos), FakeConnection(), scope)
        store.reloadTodos()
        val sheet = mutableStateOf<TaskSheet?>(null)
        val host = AssistantTaskHost(
            tasks = store,
            conversation = "main",
            sessions = emptyList(),
            machineName = { it },
            onOpen = {},
            onError = {},
            say = {},
            sheet = sheet,
        )
        val item = todayItem(bodyJson)
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                Column(Modifier.width(400.dp).background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                    AssistantExtraLine(AssistantExtra.Feed(item), host)
                }
            }
        }
        rule.waitForIdle()
        return sheet
    }

    @Test fun failedOnlyTodayCardDoesNotFallBackToEmptyState() {
        renderToday(
            """{"date":"2026-11-10","calendar":"ready","failed":[
                {"kind":"task","id":"todo_f1","title":"Align settings buttons","at":"2026-11-10T03:12:00Z","why":"rpc: connection closed"}
            ],"failed_total":1}""",
        )
        rule.onNodeWithText("Align settings buttons").assertIsDisplayed()
        rule.onNodeWithText("Did not start", substring = true).assertIsDisplayed()
        rule.onNodeWithText("rpc: connection closed", substring = true).assertIsDisplayed()
        rule.onNodeWithText("No items or upcoming meetings to show.").assertDoesNotExist()
        rule.onNodeWithText("No items to show.").assertDoesNotExist()
    }

    @Test fun moreThanThreeFailedTasksTruncateToThreeAndShowMoreCount() {
        renderToday(
            """{"date":"2026-11-10","failed":[
                {"kind":"task","id":"f1","title":"Deploy build","at":"2026-11-10T03:12:00Z","why":"agent offline"},
                {"kind":"routine","id":"f2","title":"Weekly digest","at":"2026-11-10T02:00:00Z","why":" "},
                {"kind":"routine","id":"f3","title":"Evening review","at":"2026-11-10T01:00:00Z","skipped":true},
                {"kind":"task","id":"f4","title":"Hidden fourth item","at":"2026-11-10T00:30:00Z"}
            ],"failed_total":5}""",
        )
        rule.onNodeWithText("Deploy build").assertIsDisplayed()
        rule.onNodeWithText("Weekly digest").assertIsDisplayed()
        rule.onNodeWithText("Evening review").assertIsDisplayed()
        rule.onNodeWithText("Hidden fourth item").assertDoesNotExist()
        rule.onNodeWithText("and 2 more").assertIsDisplayed()
    }

    @Test fun missingOrSmallerFailedTotalUsesParsedListCount() {
        renderToday(
            """{"date":"2026-11-10","failed":[
                {"kind":"task","id":"f1","title":"Failure one"},
                {"kind":"routine","id":"f2","title":"Failure two"},
                {"kind":"routine","id":"f3","title":"Failure three","skipped":true},
                {"kind":"task","id":"f4","title":"Failure four"}
            ],"failed_total":2}""",
        )
        rule.onNodeWithText("Failure one").assertIsDisplayed()
        rule.onNodeWithText("Failure two").assertIsDisplayed()
        rule.onNodeWithText("Failure three").assertIsDisplayed()
        rule.onNodeWithText("Failure four").assertDoesNotExist()
        rule.onNodeWithText("and 1 more").assertIsDisplayed()
    }

    @Test fun emptyFailedListWithPositiveFailedTotalIsNotEmptyState() {
        renderToday("""{"date":"2026-11-10","failed":[],"failed_total":3}""")
        rule.onNodeWithText("3 items not through").assertIsDisplayed()
        rule.onNodeWithText("No items to show.").assertDoesNotExist()
    }

    @Test fun mixedStatusRowsReuseBriefCopyAndOpenFailedTasks() {
        val sheet = renderToday(
            """{"date":"2026-11-10",
                "failed":[
                    {"kind":"task","id":"todo_fail","title":"Sync database","why":"connection refused"},
                    {"kind":"routine","id":"rt_fail","title":"Nightly audit"},
                    {"kind":"routine","id":"rt_skip","title":"Morning check","skipped":true}
                ],"failed_total":3,
                "done":[{"id":"todo_done","title":"Ship release notes"}],
                "working":2
            }""",
            todos = listOf(Todo("todo_fail", title = "Sync database"), Todo("todo_done", title = "Ship release notes")),
        )
        rule.onNodeWithText("Sync database").assertIsDisplayed()
        rule.onNodeWithText("Did not start", substring = true).assertIsDisplayed()
        rule.onNodeWithText("Nightly audit").assertIsDisplayed()
        rule.onNodeWithText("Run failed", substring = true).assertIsDisplayed()
        rule.onNodeWithText("Morning check").assertIsDisplayed()
        rule.onNodeWithText("Skipped", substring = true).assertIsDisplayed()
        rule.onNodeWithText("Done: Ship release notes").assertIsDisplayed()
        rule.onNodeWithText("2 tasks in progress").assertIsDisplayed()

        // Only the failed task has an Open button (routines have none); tapping it opens the task sheet.
        rule.onAllNodesWithText("Open").assertCountEquals(1)
        rule.onNodeWithText("Open").performClick()
        rule.waitForIdle()
        assertEquals(TaskSheet.Task("todo_fail"), sheet.value)
    }

    @Test fun legacyPayloadWithoutFailedFieldShowsNormalRowsWithoutFailedEntries() {
        renderToday("""{"date":"2026-11-10","working":1}""")
        rule.onNodeWithText("1 task in progress").assertIsDisplayed()
        rule.onNodeWithText("Did not start", substring = true).assertDoesNotExist()
        rule.onNodeWithText("Run failed", substring = true).assertDoesNotExist()
        rule.onNodeWithText("Skipped", substring = true).assertDoesNotExist()
        rule.onNodeWithTag("today-failed-more").assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "zh-w400dp-h1200dp-xhdpi")
    @Test fun zhHansCopyReusesRoutineBriefStrings() {
        renderToday(
            """{"date":"2026-11-10","failed":[
                {"kind":"task","id":"f1","title":"对齐设置按钮","why":"连接超时"},
                {"kind":"routine","id":"f2","title":"周报汇总"},
                {"kind":"routine","id":"f3","title":"晚间回顾","skipped":true}
            ],"failed_total":5}""",
        )
        rule.onNodeWithText("未能启动", substring = true).assertIsDisplayed()
        rule.onNodeWithText("运行失败", substring = true).assertIsDisplayed()
        rule.onNodeWithText("已跳过", substring = true).assertIsDisplayed()
        rule.onNodeWithText("还有 2 项").assertIsDisplayed()
    }

    @Config(sdk = [35], qualifiers = "ja-w400dp-h1200dp-xhdpi")
    @Test fun japaneseCopyReusesRoutineBriefStrings() {
        renderToday(
            """{"date":"2026-11-10","failed":[
                {"kind":"task","id":"f1","title":"ボタン調整","why":"timeout"},
                {"kind":"routine","id":"f2","title":"週次レポート"},
                {"kind":"routine","id":"f3","title":"夜の振り返り","skipped":true}
            ],"failed_total":5}""",
        )
        rule.onNodeWithText("開始できませんでした", substring = true).assertIsDisplayed()
        rule.onNodeWithText("実行に失敗", substring = true).assertIsDisplayed()
        rule.onNodeWithText("スキップしました", substring = true).assertIsDisplayed()
        rule.onNodeWithText("ほか 2 件").assertIsDisplayed()
    }

    @Test fun parseTodayFailedHandlesMissingSmallerMalformedAndLegacyPayloads() {
        fun parse(json: String) = parseTodayFailed(JsonCodec.parseToJsonElement(json) as JsonObject)

        val legacy = parse("""{"date":"2026-11-10","working":1}""")
        assertEquals(TodayFailedSummary(emptyList(), 0), legacy)
        assertEquals(true, legacy.isEmpty)
        assertEquals(0, legacy.more)

        val emptyExplicit = parse("""{"date":"2026-11-10","failed":[],"failed_total":0}""")
        assertEquals(legacy, emptyExplicit)

        val missingTotal = parse(
            """{"failed":[
                {"kind":"task","id":"a","title":"A"},
                {"kind":"routine","id":"b","title":"B","why":"   "},
                {"kind":"routine","id":"c","title":"C","skipped":true},
                {"kind":"task","id":"d","title":"D"}
            ]}""",
        )
        assertEquals(3, missingTotal.shown.size)
        assertEquals(4, missingTotal.total)
        assertEquals(1, missingTotal.more)
        assertEquals(null, missingTotal.shown[1].why)
        assertEquals(TodayFailureKind.Task, missingTotal.shown[0].failureKind)
        assertEquals(TodayFailureKind.Routine, missingTotal.shown[1].failureKind)
        assertEquals(TodayFailureKind.Skipped, missingTotal.shown[2].failureKind)

        val malformedAndNegative = parse(
            """{"failed":["bad",{}, {"title":"Only title","skipped":"true"}],"failed_total":-5}""",
        )
        assertEquals(1, malformedAndNegative.shown.size)
        assertEquals(1, malformedAndNegative.total)
        assertEquals(0, malformedAndNegative.more)
        assertEquals(false, malformedAndNegative.shown.single().skipped)
        assertEquals(TodayFailureKind.Task, malformedAndNegative.shown.single().failureKind)

        val totalOnly = parse("""{"failed":[],"failed_total":3}""")
        assertEquals(false, totalOnly.isEmpty)
        assertEquals(0, totalOnly.shown.size)
        assertEquals(3, totalOnly.total)
        assertEquals(3, totalOnly.more)
    }
}
