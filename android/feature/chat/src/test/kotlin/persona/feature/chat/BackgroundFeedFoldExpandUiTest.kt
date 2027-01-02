package persona.feature.chat

import androidx.compose.foundation.layout.Column
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.addJsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import kotlinx.serialization.json.putJsonArray
import org.junit.Assert.assertEquals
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
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.TimelineAnchor
import persona.core.contracts.generated.TimelineEligibility
import persona.core.contracts.generated.TimelineEntryClass
import persona.core.contracts.generated.TimelineEntryID
import persona.core.contracts.generated.TimelineEntryMeta
import persona.core.contracts.generated.TimelineItemID
import persona.core.contracts.generated.TimelineSourceKind
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementTimelineGrouping
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.lines.ChatLine
import persona.core.domain.tasks.AssistantExtra
import persona.core.domain.tasks.BackgroundFolding
import persona.core.domain.tasks.TasksStore
import persona.core.domain.tasks.TimelineReadPolicy
import persona.core.domain.tasks.UnifiedBackgroundGroup
import persona.core.domain.tasks.coalesceBackgroundLines

/**
 * Verifies #45498 Part 3 acceptance in Compose: folded `today_briefing` and `task_done_notice` feed cards collapse into
 * [UnifiedBackgroundGroupLine] and, once expanded, render the original `TodayCard` and `NoticeLine` with card actions
 * intact.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h960dp-xhdpi")
class BackgroundFeedFoldExpandUiTest {
    @get:Rule val rule = createComposeRule()

    private class FakeApi(private val todoList: List<Todo>) : TasksApi {
        override suspend fun todos() = todoList
        override suspend fun feed(conversation: String, since: String?) = FeedResponse(emptyList())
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

    @Test fun expandingBackgroundGroupShowsOriginalTodayCardAndNoticeWithActionsIntact() {
        val doneTodo = Todo(
            id = "todo-weekly",
            title = "Weekly backup",
            origin = "main",
            createdAt = "2026-12-20T08:00:00Z",
            doneAt = "2026-12-20T08:30:00Z",
        )
        val tasks = TasksStore(FakeApi(listOf(doneTodo)), FakeConnection(), CoroutineScope(Dispatchers.Unconfined)).also {
            it.reloadTodos()
        }
        val sheet = mutableStateOf<TaskSheet?>(null)
        val host = AssistantTaskHost(
            tasks = tasks,
            conversation = "main",
            sessions = emptyList(),
            machineName = { "Box" },
            onOpen = {},
            say = {},
            onError = {},
            sheet = sheet,
        )
        val noticeCard = FeedItem(
            id = "done-1",
            conversation = "main",
            at = "2026-12-20T09:00:00Z",
            kind = "notice",
            body = buildJsonObject {
                put("text", "Build artifacts verified.")
                put("state", "done")
            },
        )
        val todayCard = FeedItem(
            id = "today-ok",
            conversation = "main",
            at = "2026-12-20T09:01:00Z",
            kind = "today",
            ref = "2026-12-20",
            body = buildJsonObject {
                put("date", "2026-12-20")
                putJsonArray("done") {
                    addJsonObject {
                        put("id", doneTodo.id)
                        put("title", doneTodo.title)
                    }
                }
            },
        )
        val policy = TimelineReadPolicy(
            scope = UIPlacementScope("android:compact"),
            insideClasses = setOf(TimelineEntryClass.TaskDoneNotice, TimelineEntryClass.TodayBriefing),
            valid = true,
            grouping = UIPlacementTimelineGrouping.Adjacent,
        )
        val verdicts = listOf(
            TimelineEntryMeta(
                id = TimelineEntryID("feed:done-1"),
                classId = TimelineEntryClass.TaskDoneNotice,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Feed, itemId = TimelineItemID("done-1")),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("feed:today-ok"),
                classId = TimelineEntryClass.TodayBriefing,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Feed, itemId = TimelineItemID("today-ok")),
            ),
        )
        val inputLines = listOf<ChatLine>(
            ChatLine.Extra("feed-${noticeCard.id}", AssistantExtra.Feed(noticeCard)),
            ChatLine.Extra("feed-${todayCard.id}", AssistantExtra.Feed(todayCard)),
        )

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                var openIds by remember { mutableStateOf(emptySet<String>()) }
                val lines = remember(openIds) {
                    coalesceBackgroundLines(
                        inputLines,
                        BackgroundFolding(open = openIds, unified = true, timelinePolicy = policy),
                        feedTimelineEntries = verdicts,
                    )
                }
                Column {
                    lines.forEach { line ->
                        val extra = line as? ChatLine.Extra ?: return@forEach
                        when (val payload = extra.payload) {
                            is UnifiedBackgroundGroup -> UnifiedBackgroundGroupLine(payload) { id ->
                                openIds = if (id in openIds) openIds - id else openIds + id
                            }
                            else -> AssistantExtraLine(payload, host)
                        }
                    }
                }
            }
        }

        // Initially collapsed into one background group: neither card's body nor action is visible.
        rule.onNodeWithTag("unified-background-bg-group-feed-done-1").assertIsDisplayed()
        rule.onNodeWithText("Build artifacts verified.").assertDoesNotExist()
        rule.onNodeWithText("View").assertDoesNotExist()

        // Expand the group: both original cards appear and TodayCard's View action opens the task sheet.
        rule.onNodeWithTag("unified-background-bg-group-feed-done-1").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Build artifacts verified.").assertIsDisplayed()
        rule.onNodeWithText("Weekly backup", substring = true).assertIsDisplayed()
        rule.onNodeWithText("View").assertIsDisplayed().performClick()
        rule.waitForIdle()

        assertEquals(TaskSheet.Task(doneTodo.id), sheet.value)
    }
}
