package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.UriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.PlanOverlapSelection
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.JsonCodec
import persona.core.contracts.PlanTask
import persona.core.contracts.ServerEvent
import persona.core.contracts.TASK_PLAN_PERMISSION_PREVIEW_FEATURE
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.PlanOverlapCertainty
import persona.core.contracts.generated.PlanPermissionReview
import persona.core.contracts.generated.PlanStartView
import persona.core.contracts.generated.PlanTaskOverlap
import persona.core.contracts.generated.PlanUnverifiedCause
import persona.core.contracts.generated.TaskPermissionPreview
import persona.core.contracts.generated.TodoID
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.tasks.CODE_PERMISSION_PREVIEW_CHANGED
import persona.core.domain.tasks.TasksStore

/**
 * Wave 1 B4c (#40625) Android U1 Robolectric Compose coverage, strictly in memory (no screenshots or files):
 *
 * 1. A server-side preview refresh between display and Start produces 409 permission_preview_changed, shows the
 *    changed notice, reloads the fresh preview exactly once and never auto-retries Start.
 * 2. An owner-confirmable unverified row (`owner_confirmable: true`, non-blank revision, agent-unknown cause) shows
 *    plain owner copy, offers an explicit confirmation/undo control, and starts with `confirm_unverified` naming that
 *    row; confirming is only allowed on the displayed revision.
 * 3. Non-confirmable, missing-revision, whitespace-revision and stale confirmations stay strictly fail-closed with
 *    plain owner copy and zero raw internal reason codes.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class UxInvariantsU1UiTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

    @After fun close() {
        scope.cancel()
    }

    private class CodedError(override val message: String, override val status: Int?, override val code: String?) :
        Exception(message), HubCodedFailure

    private val connection = object : HubConnection {
        override val state = MutableStateFlow<ConnectionState>(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class UiPlanApi(initial: PlanPermissionReview) : TasksApi {
        var fresh: PlanPermissionReview = initial
        val submitted = mutableListOf<List<TaskPermissionPreview>>()
        val submittedConfirm = mutableListOf<List<Int>>()
        var previewCalls = 0
        var startCalls = 0
        var legacyStartCalls = 0

        override val features = MutableStateFlow(setOf(TASK_PLAN_PERMISSION_PREVIEW_FEATURE))

        override suspend fun todos(): List<Todo> = emptyList()
        override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan {
            legacyStartCalls++
            error("Legacy start must not be used")
        }
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit

        override suspend fun previewPlanPermissions(id: String, tasks: List<PlanTask>?, selection: PlanOverlapSelection): PlanPermissionReview {
            previewCalls++
            return fresh
        }

        override suspend fun startPlanWithPermissions(
            id: String,
            remember: Boolean,
            tasks: List<PlanTask>?,
            permissions: List<TaskPermissionPreview>,
            startReadyOnly: Boolean,
            confirmUnverified: List<Int>,
            selection: PlanOverlapSelection,
        ): TaskPlan {
            startCalls++
            submitted += permissions
            submittedConfirm += confirmUnverified
            val current = fresh.permissions
            val same = permissions.size == current.size && permissions.zip(current).all { (sent, server) ->
                sent == server && sent.revision.isNotBlank() && sent.ownerConfirmable != false
            }
            if (!same) throw CodedError("Permissions changed", 409, CODE_PERMISSION_PREVIEW_CHANGED)
            for (index in permissions.indices) {
                val server = current[index]
                if (server.reason?.trim() == "unverified") {
                    val confirmable = server.ownerConfirmable == true &&
                        (server.unverifiedCause == null || server.unverifiedCause == PlanUnverifiedCause.AgentUnknown) &&
                        server.revision.isNotBlank() &&
                        server.requested.isNotBlank() && server.requested.trim() != "plan"
                    if (!confirmable || index !in confirmUnverified) {
                        throw CodedError("Permissions changed", 409, CODE_PERMISSION_PREVIEW_CHANGED)
                    }
                } else if (index in confirmUnverified) {
                    throw CodedError("Permissions changed", 409, CODE_PERMISSION_PREVIEW_CHANGED)
                }
            }
            return TaskPlan(id = id, conversation = "conv-1", state = "started", tasks = current.map { PlanTask(title = "Task", todoId = "t-1") })
        }
    }

    private fun readyReview(revision: String): PlanPermissionReview = PlanPermissionReview(
        permissions = listOf(
            TaskPermissionPreview(
                requested = "auto",
                effective = "auto",
                source = "agent",
                revision = revision,
                allowedModes = listOf("default", "auto"),
                machine = "mac-studio",
                workspace = "/Users/me/server",
                host = "herdr",
                agent = "Claude Code",
            ),
        ),
        readyCount = 1,
        blockedCount = 0,
    )

    private fun unverifiedRow(
        requested: String = "acceptEdits",
        cause: PlanUnverifiedCause? = PlanUnverifiedCause.AgentUnknown,
        ownerConfirmable: Boolean? = true,
        revision: String = "rev-1",
        machine: String = "mac-studio",
    ): TaskPermissionPreview = TaskPermissionPreview(
        requested = requested,
        effective = "",
        source = "launcher",
        reason = "unverified",
        unverifiedCause = cause,
        ownerConfirmable = ownerConfirmable,
        revision = revision,
        allowedModes = listOf("default", "acceptEdits"),
        machine = machine,
        workspace = "/Users/me/server",
        launcher = "cc-wrap",
        host = "herdr",
        agent = "Claude Code",
    )

    @Test fun overlapRefreshRetainsDraftAndOnlyCompatibleDecisions() {
        val row = TaskPermissionPreview(requested = "auto", effective = "auto", revision = "ready")
        val unverified = row.copy(reason = "unverified", ownerConfirmable = true, revision = "review")
        val api = UiPlanApi(PlanPermissionReview(permissions = listOf(unverified, row, row)))
        val host = AssistantTaskHost(TasksStore(api, connection, scope), "main", emptyList(), { it }, {}, { throw it }, {})
        val original = PlanTaskOverlap(1, PlanOverlapCertainty.Suspected, TodoID("research"))
        val findings = mutableStateOf(listOf(original))
        val plan = TaskPlan(id = "plan", state = "open", tasks = List(3) { PlanTask("Task $it") })
        lateinit var controller: PlanPermissionController
        rule.setContent {
            controller = rememberPlanPermissionController(plan.copy(start = PlanStartView(overlaps = findings.value)), host)
        }
        rule.runOnIdle {
            controller.applyEdits(plan.tasks.mapIndexed { i, task -> if (i == 0) task.copy(prompt = "Revised") else task })
            controller.selectMode(0, "default")
            controller.setOverlapAllowed(1, true)
        }
        rule.runOnIdle {
            controller.confirmOwner(0)
            assertTrue(controller.isOwnerConfirmed(0))
            findings.value = listOf(original.copy(todoTitle = "Updated"), original.copy(taskIndex = 2))
        }
        rule.runOnIdle {
            assertEquals("Revised", controller.edits?.first()?.prompt)
            assertEquals("default", controller.overrideFor(0))
            assertTrue(controller.isOwnerConfirmed(0))
            assertEquals(PlanOverlapSelection(listOf(2), listOf(1)), controller.overlaps.selection)
            api.fresh = api.fresh.copy(permissions = listOf(unverified.copy(revision = "changed"), row, row))
            findings.value = listOf(original.copy(todoId = TodoID("other")))
        }
        rule.runOnIdle {
            assertEquals(PlanOverlapSelection(skipIndices = listOf(1)), controller.overlaps.selection)
            assertTrue(!controller.isOwnerConfirmed(0))
            assertEquals(0, api.startCalls)
        }
    }

    @Test fun urlOnlyOverlapOpensLocalTaskOrValidatedWebLink() {
        val api = UiPlanApi(readyReview("ready"))
        val host = AssistantTaskHost(TasksStore(api, connection, scope), "main", emptyList(), { it }, {}, { throw it }, {})
        val plan = TaskPlan(id = "plan", state = "open", tasks = listOf(PlanTask("Follow up")))
        val link = mutableStateOf("/todos/research")
        val opened = mutableListOf<String>()
        val handler = object : UriHandler {
            override fun openUri(uri: String) { opened += uri }
        }
        rule.setContent {
            val finding = PlanTaskOverlap(0, PlanOverlapCertainty.Suspected, todoUrl = link.value)
            val controller = rememberPlanPermissionController(plan.copy(start = PlanStartView(overlaps = listOf(finding))), host)
            CompositionLocalProvider(LocalUriHandler provides handler) {
                PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                    PlanOverlapRow(controller, 0, enabled = true)
                }
            }
        }
        rule.onNodeWithText("Open task").performClick()
        rule.runOnIdle {
            assertEquals(TaskSheet.Task("research"), host.sheet.value)
            link.value = "persona://task/review"
        }
        rule.onNodeWithText("Open task").performClick()
        rule.runOnIdle {
            assertEquals(TaskSheet.Task("review"), host.sheet.value)
            link.value = "https://example.org/todos/other"
        }
        rule.onNodeWithText("Open task").performClick()
        rule.runOnIdle {
            assertEquals(listOf(link.value), opened)
            link.value = "data:text/plain,invalid"
        }
        rule.onNodeWithText("Open task").assertDoesNotExist()
    }

    private fun mount(api: UiPlanApi, plan: TaskPlan) {
        val store = TasksStore(api, connection, scope)
        val host = AssistantTaskHost(
            tasks = store,
            conversation = "conv-1",
            sessions = emptyList(),
            machineName = { if (it == "mac-studio" || it == "mac") "Mac Studio" else it },
            onOpen = {},
            onError = { throw it },
            say = {},
        )
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxWidth().background(PersonaTheme.palette.background).padding(Tokens.Space.l).testTag("u1-stage")) {
                    PlanCard(plan, host)
                }
            }
        }
        rule.waitForIdle()
    }

    private fun assertNoRawInternalCodes() {
        for (code in listOf(
            "unverified",
            "agent_unknown",
            "computer_offline",
            "target_unresolved",
            "confirm_unverified",
            "owner_confirmed",
            "Blocked by permission check",
        )) {
            val leaked = rule.onAllNodesWithText(code, substring = true, ignoreCase = false, useUnmergedTree = true)
                .fetchSemanticsNodes()
            val leakedTexts = leaked.map { node ->
                node.config.getOrNull(SemanticsProperties.Text)?.joinToString("|") { it.text }.orEmpty()
            }
            assertTrue("raw internal code or fallback leaked: $code in $leakedTexts", leaked.isEmpty())
        }
    }

    @Test fun staleStartShowsChangedNoticeReloadsFreshPreviewOnceAndNeverAutoRetries() {
        val initial = readyReview("rev-1")
        val refreshed = readyReview("rev-2")
        val api = UiPlanApi(initial)
        val plan = TaskPlan(
            id = "plan-u1-ui",
            conversation = "conv-1",
            state = "open",
            tasks = listOf(PlanTask(title = "Update config", machine = "mac-studio", cwd = "/Users/me/server", permission = "auto")),
        )
        mount(api, plan)
        assertEquals("initial preview loaded", 1, api.previewCalls)
        rule.onNodeWithTag("plan-start-plan-u1-ui").assertIsDisplayed()

        // The server's fresh preview moves before the owner presses Start while the card still shows rev-1.
        api.fresh = refreshed
        rule.onNodeWithTag("plan-start-plan-u1-ui").performClick()
        rule.waitUntil(5_000) { api.previewCalls >= 2 && api.startCalls == 1 }
        rule.waitForIdle()

        assertEquals("the displayed rev-1 snapshot was submitted once", listOf("rev-1"), api.submitted.single().map { it.revision })
        assertEquals("no automatic retry after the 409", 1, api.startCalls)
        assertEquals("legacy /start is never called", 0, api.legacyStartCalls)
        rule.onNodeWithTag("plan-perm-changed").assertExists()
        rule.onNodeWithText("Permissions changed since the last check. Review the updated settings and confirm again.").assertIsDisplayed()
        rule.onNodeWithTag("plan-start-plan-u1-ui").assertIsNotEnabled()

        // "Check again" clears the notice, reloads the fresh preview, and only a new owner press starts rev-2.
        rule.onNodeWithText("Check again").performClick()
        rule.waitUntil(5_000) { api.previewCalls >= 3 }
        rule.waitForIdle()
        rule.onNodeWithTag("plan-perm-changed").assertDoesNotExist()
        rule.onNodeWithTag("plan-start-plan-u1-ui").assertIsDisplayed()
        rule.onNodeWithTag("plan-start-plan-u1-ui").performClick()
        rule.waitUntil(5_000) { api.startCalls == 2 }
        rule.waitForIdle()
        assertEquals(listOf("rev-1", "rev-2"), api.submitted.map { it.single().revision })
    }

    @Test fun ownerConfirmableUnverifiedRowShowsPlainCopyConfirmsAndStartsWithConfirmUnverified() {
        val root = System.getProperty("persona.repo.root")?.let(::File)
            ?: generateSequence(File("").absoluteFile) { it.parentFile }.first { File(it, ".git").exists() }
        val fixture = File(root, "spec/fixtures/counterexamples/u1-plan-permission-stale-revision-confirm.json")
        val obj = JsonCodec.parseToJsonElement(fixture.readText()).jsonObject
        val step = (obj.getValue("minimized_steps") as kotlinx.serialization.json.JsonArray)
            .first { it.jsonObject.getValue("kind").jsonPrimitive.content == "preview" }.jsonObject
        val rowJson = (step.getValue("rows") as kotlinx.serialization.json.JsonArray).single().jsonObject
        val row = JsonCodec.decodeFromJsonElement(TaskPermissionPreview.serializer(), rowJson)
        assertEquals(true, row.ownerConfirmable)
        assertEquals("rev-1", row.revision)
        val review = PlanPermissionReview(permissions = listOf(row), readyCount = 0, blockedCount = 1)
        val api = UiPlanApi(review)
        val plan = TaskPlan(
            id = "plan-u1-confirm",
            conversation = "conv-1",
            state = "open",
            tasks = listOf(PlanTask(title = "Run wrapped task", machine = row.machine, cwd = row.workspace, permission = row.requested)),
        )
        mount(api, plan)
        rule.waitUntil(5_000) { api.previewCalls >= 1 }
        rule.waitForIdle()

        rule.onNodeWithText("verify the requested permissions on Mac Studio.", substring = true, useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("plan-task-perm-0-mode", useUnmergedTree = true).assertTextEquals("Ask per request")
        assertNoRawInternalCodes()
        rule.onNodeWithTag("plan-task-perm-0-confirm", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("plan-start-plan-u1-confirm").assertIsNotEnabled()

        rule.onNodeWithTag("plan-task-perm-0-confirm", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("plan-task-perm-0-confirmed", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("plan-task-perm-0-mode", useUnmergedTree = true).assertTextEquals("Accept edits")
        rule.onNodeWithText(
            "Follows the Agent's built-in mode and accepts file edits automatically.",
            useUnmergedTree = true,
        ).assertExists()
        rule.onNodeWithTag("plan-task-perm-0-confirmed", useUnmergedTree = true)
            .assertTextEquals("Confirmed: starts with Accept edits")
        assertTrue(
            "the confirmed row header and description never fall back to Ask per request",
            rule.onAllNodesWithText("Ask per request", substring = true, useUnmergedTree = true)
                .fetchSemanticsNodes().isEmpty(),
        )
        rule.onNodeWithTag("plan-task-perm-0-confirm", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("plan-start-plan-u1-confirm").assertIsEnabled()

        // Undo takes the confirmation back and Start is disabled again.
        rule.onNodeWithTag("plan-task-perm-0-confirm-undo", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("plan-task-perm-0-confirm", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("plan-task-perm-0-confirmed", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("plan-task-perm-0-mode", useUnmergedTree = true).assertTextEquals("Ask per request")
        rule.onNodeWithTag("plan-start-plan-u1-confirm").assertIsNotEnabled()

        // Confirm again and start; confirm_unverified names the displayed row and revision.
        rule.onNodeWithTag("plan-task-perm-0-confirm", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("plan-start-plan-u1-confirm").assertIsEnabled().performClick()
        rule.waitUntil(5_000) { api.startCalls == 1 }
        rule.waitForIdle()
        assertEquals(listOf(row), api.submitted.single())
        assertEquals(listOf(listOf(0)), api.submittedConfirm)
        assertEquals(0, api.legacyStartCalls)
        assertNoRawInternalCodes()
    }

    @Test fun planCardUsesNonEditCopyForAgentSettingsAndCardOutdatedWhileKeepingEditHintsOtherwise() {
        val rows = listOf(
            TaskPermissionPreview(
                requested = "auto",
                effective = "",
                source = "launcher",
                reason = "unverified",
                unverifiedCause = PlanUnverifiedCause.AgentUnknown,
                ownerConfirmable = false,
                revision = "rev-1",
                allowedModes = listOf("default", "auto"),
                machine = "mac-studio",
                workspace = "/Users/me/server",
                launcher = "cc-wrap",
                host = "herdr",
                agent = "Claude Code",
            ),
            TaskPermissionPreview(
                requested = "auto",
                effective = "",
                source = "launcher",
                reason = "unverified",
                unverifiedCause = PlanUnverifiedCause.Unknown("agent_settings"),
                ownerConfirmable = false,
                revision = "rev-1",
                allowedModes = listOf("default", "auto"),
                machine = "mac-studio",
                workspace = "/Users/me/server",
                launcher = "cc-wrap",
                host = "herdr",
                agent = "Claude Code",
            ),
            TaskPermissionPreview(
                requested = "auto",
                effective = "",
                source = "launcher",
                reason = "unverified",
                unverifiedCause = PlanUnverifiedCause.Unknown("card_outdated"),
                ownerConfirmable = false,
                revision = "rev-1",
                allowedModes = listOf("default", "auto"),
                machine = "mac-studio",
                workspace = "/Users/me/server",
                launcher = "cc-wrap",
                host = "herdr",
                agent = "Claude Code",
            ),
        )
        val api = UiPlanApi(PlanPermissionReview(permissions = rows, readyCount = 0, blockedCount = rows.size))
        val plan = TaskPlan(
            id = "plan-u1-plan-causes",
            conversation = "conv-1",
            state = "open",
            tasks = rows.mapIndexed { index, row ->
                PlanTask(title = "Task ${index + 1}", machine = row.machine, cwd = row.workspace, permission = row.requested)
            },
        )
        mount(api, plan)
        rule.waitUntil(5_000) { api.previewCalls >= 1 }
        rule.waitForIdle()

        rule.onNodeWithTag("plan-task-perm-0-blocked", useUnmergedTree = true).assertTextEquals(
            "Persona can’t tell which Agent the launcher “cc-wrap” runs, so it can’t check this permission for you.",
        )
        rule.onNodeWithTag("plan-task-perm-0-next", useUnmergedTree = true).assertTextEquals(
            "Ask Persona to switch to a launcher it recognizes, such as Claude Code or Codex, or use Edit to pick another computer.",
        )
        rule.onNodeWithTag("plan-task-perm-1-blocked", useUnmergedTree = true).assertTextEquals(
            "This Agent’s own settings decide its permission, so Persona can’t allow it here.",
        )
        rule.onNodeWithTag("plan-task-perm-1-next", useUnmergedTree = true).assertTextEquals(
            "To go on: have Persona close this read-only task and start a new one.",
        )
        rule.onNodeWithTag("plan-task-perm-2-blocked", useUnmergedTree = true).assertTextEquals(
            "This card no longer matches the task’s current conversation or folder.",
        )
        rule.onNodeWithTag("plan-task-perm-2-next", useUnmergedTree = true).assertTextEquals(
            "If it still says this after a refresh, ask Persona for a new card.",
        )
        assertEquals(1, editTextsWithin("plan-task-perm-0").size)
        assertTrue("agent_settings never falls back to Edit", editTextsWithin("plan-task-perm-1").isEmpty())
        assertTrue("card_outdated never falls back to Edit", editTextsWithin("plan-task-perm-2").isEmpty())
    }

    private fun editTextsWithin(tag: String): List<String> =
        rule.onAllNodes(hasText("Edit", substring = true) and hasAnyAncestor(hasTestTag(tag)), useUnmergedTree = true)
            .fetchSemanticsNodes()
            .map { node -> node.config.getOrNull(SemanticsProperties.Text)?.joinToString("|") { it.text }.orEmpty() }

    @Test fun unconfirmableAndMissingRevisionRowsStayFailClosedWithPlainCopyAndNoRawCodes() {
        val rows = listOf(
            unverifiedRow(cause = PlanUnverifiedCause.ComputerOffline, ownerConfirmable = false, revision = "rev-1", requested = "auto"),
            unverifiedRow(cause = PlanUnverifiedCause.AgentUnknown, ownerConfirmable = true, revision = "", requested = "acceptEdits"),
            unverifiedRow(cause = PlanUnverifiedCause.AgentUnknown, ownerConfirmable = true, revision = "   ", requested = "default"),
        )
        val review = PlanPermissionReview(permissions = rows, readyCount = 0, blockedCount = rows.size)
        val api = UiPlanApi(review)
        val plan = TaskPlan(
            id = "plan-u1-closed",
            conversation = "conv-1",
            state = "open",
            tasks = review.permissions.mapIndexed { index, row ->
                PlanTask(title = "Task ${index + 1}", machine = row.machine, cwd = row.workspace, permission = row.requested)
            },
        )
        mount(api, plan)
        rule.waitUntil(5_000) { api.previewCalls >= 1 }
        rule.waitForIdle()

        rule.onAllNodesWithText("connected right now.", substring = true, useUnmergedTree = true).fetchSemanticsNodes()
            .let { assertTrue("the offline cause has plain owner copy", it.isNotEmpty()) }
        assertTrue(
            "missing and whitespace revisions show plain owner copy",
            rule.onAllNodesWithText("which Agent the launcher", substring = true, useUnmergedTree = true)
                .fetchSemanticsNodes().size >= 2,
        )
        assertTrue(
            "no confirmation control exists for any fail-closed row",
            rule.onAllNodesWithText("I confirm", substring = true, useUnmergedTree = true).fetchSemanticsNodes().isEmpty(),
        )
        for (index in rows.indices) {
            rule.onNodeWithTag("plan-task-perm-$index-confirm", useUnmergedTree = true).assertDoesNotExist()
            rule.onNodeWithTag("plan-task-perm-$index-confirmed", useUnmergedTree = true).assertDoesNotExist()
            rule.onNodeWithTag("plan-task-perm-$index-blocked", useUnmergedTree = true).assertExists()
        }
        rule.onNodeWithTag("plan-start-plan-u1-closed").assertIsNotEnabled()
        rule.onNodeWithTag("plan-perm-all-blocked").assertExists()
        assertNoRawInternalCodes()
        assertEquals(0, api.startCalls)
    }

    @Test fun staleOwnerConfirmationFailsClosedOn409AndFreshRevisionNeedsExplicitReconfirm() {
        val first = unverifiedRow(revision = "rev-1")
        val fresh = unverifiedRow(revision = "rev-2")
        val api = UiPlanApi(PlanPermissionReview(permissions = listOf(first), readyCount = 0, blockedCount = 1))
        val plan = TaskPlan(
            id = "plan-u1-stale-ui",
            conversation = "conv-1",
            state = "open",
            tasks = listOf(PlanTask(title = "Run wrapped task", machine = first.machine, cwd = first.workspace, permission = first.requested)),
        )
        mount(api, plan)
        rule.waitUntil(5_000) { api.previewCalls >= 1 }
        rule.waitForIdle()

        rule.onNodeWithTag("plan-task-perm-0-confirm", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("plan-start-plan-u1-stale-ui").assertIsEnabled()
        api.fresh = PlanPermissionReview(permissions = listOf(fresh), readyCount = 0, blockedCount = 1)
        rule.onNodeWithTag("plan-start-plan-u1-stale-ui").performClick()
        rule.waitUntil(5_000) { api.startCalls == 1 && api.previewCalls >= 2 }
        rule.waitForIdle()

        assertEquals(listOf(listOf(0)), api.submittedConfirm)
        assertEquals(listOf("rev-1"), api.submitted.map { it.single().revision })
        rule.onNodeWithTag("plan-perm-changed").assertExists()
        rule.onNodeWithTag("plan-task-perm-0-confirmed", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("plan-task-perm-0-confirm", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("plan-start-plan-u1-stale-ui").assertIsNotEnabled()
        assertNoRawInternalCodes()

        // "Check again" loads the fresh rev-2 preview and clears the old confirmation; Start stays disabled until
        // the owner explicitly confirms rev-2.
        rule.onNodeWithText("Check again").performClick()
        rule.waitUntil(5_000) { api.previewCalls >= 3 }
        rule.waitForIdle()
        rule.onNodeWithTag("plan-perm-changed").assertDoesNotExist()
        rule.onNodeWithTag("plan-task-perm-0-confirmed", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("plan-start-plan-u1-stale-ui").assertIsNotEnabled()
        rule.onNodeWithTag("plan-task-perm-0-confirm", useUnmergedTree = true).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("plan-start-plan-u1-stale-ui").assertIsEnabled().performClick()
        rule.waitUntil(5_000) { api.startCalls == 2 }
        rule.waitForIdle()
        assertEquals(listOf("rev-1", "rev-2"), api.submitted.map { it.single().revision })
        assertEquals(listOf(listOf(0), listOf(0)), api.submittedConfirm)
        assertNoRawInternalCodes()
    }
}
