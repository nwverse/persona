package persona.feature.chat

import android.content.Context
import android.content.res.Configuration
import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertTextContains
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performSemanticsAction
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.flowOf
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.CoreText
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.PlanTask
import persona.core.contracts.Resolution
import persona.core.contracts.ScreenDialog
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Supervision
import persona.core.contracts.TaskPlan
import persona.core.contracts.TaskReview
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDelivery
import persona.core.contracts.api.AssistantInboxTrays
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.SessionsRepository
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalAppFeedback
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.resolve
import persona.core.domain.tasks.TasksStore
import java.io.File
import java.time.Instant
import java.util.Locale
import java.util.TimeZone

/** Native Robolectric screenshots and UI verification for the Needs you time line (#18758). */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1300dp-xhdpi", application = QuestionTestApplication::class)
class NeedsYouTimeShotsTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private lateinit var previousTimeZone: TimeZone
    private lateinit var previousLocale: Locale
    private lateinit var previousWords: (CoreText) -> String

    @Before fun setUp() {
        previousTimeZone = TimeZone.getDefault()
        previousLocale = Locale.getDefault()
        previousWords = CoreText.words
        TimeZone.setDefault(TimeZone.getTimeZone("UTC"))
        installWordsFor(Locale.ENGLISH)
    }

    @After fun tearDown() {
        scope.cancel()
        CoreText.words = previousWords
        TimeZone.setDefault(previousTimeZone)
        Locale.setDefault(previousLocale)
    }

    private fun installWordsFor(locale: Locale) {
        val base = ApplicationProvider.getApplicationContext<Context>()
        val cfg = Configuration(base.resources.configuration).apply { setLocale(locale) }
        val localizedResources = base.createConfigurationContext(cfg).resources
        CoreText.words = { it.resolve(localizedResources) }
    }

    private val main = SessionKey("computer-a", "main")
    private val workerA = Session(
        "computer-a",
        "worker-a",
        title = "Run test suite",
        state = "needs_you",
        status = "blocked",
    )
    private val workerB = Session(
        "computer-b",
        "worker-b",
        title = "Verify build artifacts",
        state = "needs_you",
        status = "blocked",
    )

    private inner class Fixture(now: Instant, private val decisionsOnly: Boolean = false) {
        var returnedTodos: List<Todo>? = null
        var returnedFeedItems: List<FeedItem> = emptyList()
        private val created12m = now.minusSeconds(12 * 60).toString()
        private val created3m = now.minusSeconds(3 * 60).toString()
        private val created2h = now.minusSeconds(2 * 3600).toString()
        private val asked3h = now.minusSeconds(3 * 3600).toString()
        private val asked2d = now.minusSeconds(48 * 3600 + 55 * 60).toString()
        private val todoCreated5m = now.minusSeconds(5 * 60).toString()
        private val expires2h = now.plusSeconds(2 * 3600).toString()
        private val due40m = now.plusSeconds(40 * 60).toString()
        private val due45s = now.plusSeconds(45).toString()
        private val overdue1d = now.minusSeconds(24 * 3600).toString()

        val permissionCard = Interaction(
            id = "perm-1",
            machineId = workerA.machineId,
            sessionId = workerA.sessionId,
            kind = "permission",
            toolName = "Bash",
            summary = "Run the integration suite",
            createdAt = created12m,
            expiresAt = expires2h,
        )
        val noTimeCard = Interaction(
            id = "no-time-1",
            machineId = workerB.machineId,
            sessionId = workerB.sessionId,
            kind = "permission",
            toolName = "Bash",
            summary = "Check workspace disk usage",
            createdAt = null,
            expiresAt = expires2h,
        )
        val terminalOwnCard = Interaction(
            id = "screen-1",
            machineId = main.machineId,
            sessionId = main.sessionId,
            kind = "screen",
            summary = "Confirm staging target",
            createdAt = created3m,
            dialog = ScreenDialog(question = "Proceed with staging?", deadlineAt = due45s),
        )
        val waitingPlan = TaskPlan(
            id = "plan-1",
            conversation = "main",
            state = "open",
            createdAt = created2h,
            tasks = listOf(PlanTask(title = "Prepare release notes")),
        )
        val taskWithPermission = Todo(
            id = "task-perm",
            title = "Integration test check",
            origin = "main",
            createdAt = created2h,
            updatedAt = created12m,
            agents = listOf(TodoAgent(workerA.machineId, workerA.sessionId)),
        )
        val taskWithNoTime = Todo(
            id = "task-no-time",
            title = "Disk usage check",
            origin = "main",
            createdAt = created2h,
            updatedAt = created12m,
            agents = listOf(TodoAgent(workerB.machineId, workerB.sessionId)),
        )
        val taskReviewDecision = Todo(
            id = "task-review",
            title = "Confirm rollout checklist",
            origin = "main",
            createdAt = created2h,
            updatedAt = asked3h,
            supervision = Supervision(
                supervisor = "main",
                state = "needs_user",
                reviews = listOf(TaskReview(at = asked3h, verdict = "needs_user", note = "Confirm staging checklist")),
            ),
        )
        val taskSoonDecision = Todo(
            id = "task-soon",
            title = "Staging rollout window",
            origin = "main",
            createdAt = created2h,
            updatedAt = asked3h,
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Start staging rollout now?",
                question = "Start staging rollout now?",
                askedAt = asked3h,
                deadline = due40m,
                default = "taken",
                options = listOf(
                    TodoDecisionOption(label = "Start now"),
                    TodoDecisionOption(label = "Wait"),
                ),
            ),
        )
        val taskOverdueExpiredAsk = Todo(
            id = "task-overdue",
            title = "Release phase warmup",
            origin = "main",
            createdAt = todoCreated5m,
            updatedAt = todoCreated5m,
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Submit streaming build or switch channel?",
                question = "Submit streaming build or switch channel?",
                askedAt = asked2d,
                deadline = overdue1d,
                default = "never",
                options = listOf(
                    TodoDecisionOption(label = "Submit build"),
                    TodoDecisionOption(label = "Switch channel"),
                ),
            ),
        )

        val requests = MutableStateFlow(
            if (decisionsOnly) emptyList() else listOf(permissionCard, noTimeCard, terminalOwnCard),
        )
        val sessionRows = MutableStateFlow(
            listOf(
                Session(main.machineId, main.sessionId, title = "Persona", assistant = true, status = "done", state = "idle"),
                workerA,
                workerB,
            ),
        )
        val sessions = object : SessionsRepository {
            override val sessions = sessionRows
            override val machines = MutableStateFlow(
                listOf(
                    Machine("computer-a", "Computer A", online = true),
                    Machine("computer-b", "Computer B", online = true),
                ),
            )
            override suspend fun refresh() = Unit
        }
        val interactions = object : InteractionCenter {
            override val pending = requests
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
        }
        val inbox = object : AssistantInboxTrays {
            override fun drafts(scope: String) = MutableStateFlow(emptyList<persona.core.contracts.api.AssistantInboxDraft>())
            override suspend fun refresh(scope: String) = Unit
            override suspend fun send(scope: String, draft: persona.core.contracts.api.AssistantInboxDraft, clientId: String) = false
        }
        val connection = object : HubConnection {
            override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
            override val events = MutableSharedFlow<ServerEvent>()
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val api = object : TasksApi {
            override suspend fun todos() = returnedTodos ?: if (decisionsOnly) {
                listOf(taskOverdueExpiredAsk, taskSoonDecision, taskReviewDecision)
            } else {
                listOf(
                    taskWithPermission,
                    taskWithNoTime,
                    taskReviewDecision,
                    taskSoonDecision,
                    taskOverdueExpiredAsk,
                )
            }
            override suspend fun patchTodo(id: String, title: String?, notes: String?, done: Boolean?): Todo = error("unused")
            override suspend fun acceptTask(todoId: String, askedAt: String) = Unit
            override suspend fun feed(conversation: String, since: String?) = FeedResponse(
                items = returnedFeedItems,
                plans = if (decisionsOnly) emptyMap() else mapOf(waitingPlan.id to waitingPlan),
            )
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation() = "main"
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = error("unused")
        }
        val tasks = TasksStore(api, connection, scope).also {
            it.reloadTodos()
            it.load("main")
        }
        val chats = object : ChatRepository {
            override fun observe(session: SessionKey) = flowOf(
                ChatSnapshot(
                    loading = false,
                    items = listOf(
                        Item("u1", 1, role = "user", kind = "text", text = "Show what is waiting on me.", ts = created2h),
                        Item("a1", 2, role = "assistant", kind = "text", text = "Open Needs you below to review pending items.", ts = created2h),
                    ),
                ),
            )
            override suspend fun loadOlder(session: SessionKey) = Unit
            override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int) = emptyList<Item>()
        }
        val sender = object : MessageSender {
            override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
            override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = Unit
        }
    }

    private fun settle() {
        Snapshot.sendApplyNotifications()
        repeat(5) { rule.mainClock.advanceTimeByFrame() }
        rule.mainClock.advanceTimeBy(300)
        rule.waitForIdle()
    }

    private fun shot(name: String): Int {
        val dir = System.getenv("NEEDS_YOU_TIME_SHOTS_DIR")?.takeIf(String::isNotBlank)
            ?.let(::File) ?: File("build/needs-you-time-shots")
        dir.mkdirs()
        val image = rule.onNodeWithTag("needs-you-time-shot").captureToImage().asAndroidBitmap()
        File(dir, "$name.png").outputStream().use { image.compress(Bitmap.CompressFormat.PNG, 100, it) }
        return image.getPixel(2, 2)
    }

    private fun renderAndCapture(
        prefix: String,
        locale: Locale,
        styles: List<AppStyle>,
        decisionsOnly: Boolean = false,
        assertTimeLines: Boolean = System.getenv("NEEDS_YOU_TIME_CAPTURE_BEFORE") != "true",
    ) {
        Locale.setDefault(locale)
        installWordsFor(locale)
        val fixedNow = Instant.parse("2026-11-10T09:00:00Z")
        val fixture = Fixture(fixedNow, decisionsOnly = decisionsOnly)
        var style by mutableStateOf(styles.first())
        var dark by mutableStateOf(false)
        rule.mainClock.autoAdvance = false
        rule.setContent {
            val configuration = Configuration(LocalConfiguration.current).apply {
                setLocale(locale)
                uiMode = (uiMode and Configuration.UI_MODE_NIGHT_MASK.inv()) or
                    if (dark) Configuration.UI_MODE_NIGHT_YES else Configuration.UI_MODE_NIGHT_NO
            }
            CompositionLocalProvider(
                LocalConfiguration provides configuration,
                LocalNeedsYouClock provides { fixedNow },
            ) {
                PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                    Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background).testTag("needs-you-time-shot")) {
                        Column(Modifier.fillMaxSize()) {
                            Box(Modifier.weight(1f)) {
                                ChatScreen(
                                    main,
                                    fixture.chats,
                                    fixture.sender,
                                    fixture.interactions,
                                    fixture.sessions,
                                    {},
                                    chrome = ChatChromeBindings(
                                        tasks = fixture.tasks,
                                        inboxTrays = fixture.inbox,
                                        inboxScope = "fixture",
                                    ),
                                    renderStyle = ChatRenderStyle.Assistant,
                                    embedded = true,
                                    showTopBar = false,
                                )
                            }
                        }
                    }
                }
            }
        }
        settle()
        rule.waitUntil(10_000) { rule.onAllNodesWithTag("assistant-entry-needs").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithTag("assistant-entry-needs").performClick()
        settle()
        for (s in styles) {
            val corners = mutableListOf<Int>()
            for (d in listOf(false, true)) {
                style = s
                dark = d
                settle()
                corners += shot("$prefix-${s.name.lowercase()}-${if (d) "dark" else "light"}")
                if (assertTimeLines) {
                    val isZh = locale.language == "zh"
                    if (decisionsOnly) {
                        rule.onNodeWithTag("needs-you-time-todo-task-overdue", useUnmergedTree = true)
                            .assertIsDisplayed()
                            .assertTextContains(
                                if (isZh) "仍在等你" else "still waiting for you", // i18n-ignore: localized test assertion
                                substring = true,
                            )
                    } else {
                        rule.onNodeWithTag("needs-you-time-perm-1", useUnmergedTree = true)
                            .assertIsDisplayed()
                            .assertTextContains(
                                if (isZh) "12 分钟前" else "12 minutes ago", // i18n-ignore: localized test assertion
                                substring = true,
                            )
                        rule.onNodeWithTag("needs-you-time-screen-1", useUnmergedTree = true)
                            .assertIsDisplayed()
                            .assertTextContains(
                                if (isZh) "不到 1 分钟" else "under a minute left", // i18n-ignore: localized test assertion
                                substring = true,
                            )
                        rule.onNodeWithTag("needs-you-time-plan-plan-1", useUnmergedTree = true)
                            .assertIsDisplayed()
                            .assertTextContains(
                                if (isZh) "2 小时前" else "2 hours ago", // i18n-ignore: localized test assertion
                                substring = true,
                            )
                        rule.onAllNodesWithTag("needs-you-time-no-time-1", useUnmergedTree = true)
                            .fetchSemanticsNodes()
                            .also { org.junit.Assert.assertTrue("Row without trusted time must omit time line", it.isEmpty()) }
                    }
                }
            }
            assertNotEquals("Light and dark captures must differ", corners[0], corners[1])
        }
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w400dp-h1300dp-xhdpi")
    fun captureEnWideAllStyles() {
        renderAndCapture("en-wide", Locale.ENGLISH, AppStyle.entries)
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w320dp-h1300dp-xhdpi")
    fun captureEnNarrowGlass() {
        renderAndCapture("en-narrow", Locale.ENGLISH, listOf(AppStyle.Glass))
    }

    @Test
    @Config(sdk = [35], qualifiers = "zh-w400dp-h1300dp-xhdpi")
    fun captureZhWideGlass() {
        renderAndCapture("zh-wide", Locale.SIMPLIFIED_CHINESE, listOf(AppStyle.Glass))
    }

    @Test
    @Config(sdk = [35], qualifiers = "zh-w320dp-h1300dp-xhdpi")
    fun captureZhNarrowGlass() {
        renderAndCapture("zh-narrow", Locale.SIMPLIFIED_CHINESE, listOf(AppStyle.Glass))
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w400dp-h1300dp-xhdpi")
    fun captureEnWideDecisionsGlass() {
        renderAndCapture("en-wide-decisions", Locale.ENGLISH, listOf(AppStyle.Glass), decisionsOnly = true)
    }

    @Test
    @Config(sdk = [35], qualifiers = "zh-w320dp-h1300dp-xhdpi")
    fun captureZhNarrowDecisionsGlass() {
        renderAndCapture("zh-narrow-decisions", Locale.SIMPLIFIED_CHINESE, listOf(AppStyle.Glass), decisionsOnly = true)
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w400dp-h1300dp-xhdpi")
    fun soonDecisionAndReviewDecisionRenderExpectedTimeLines() {
        Locale.setDefault(Locale.ENGLISH)
        val fixedNow = Instant.parse("2026-11-10T09:00:00Z")
        val fixture = Fixture(fixedNow, decisionsOnly = true).apply {
            returnedTodos = listOf(taskSoonDecision)
            tasks.reloadTodos()
        }
        var dark by mutableStateOf(false)
        rule.mainClock.autoAdvance = false
        rule.setContent {
            val configuration = Configuration(LocalConfiguration.current).apply {
                setLocale(Locale.ENGLISH)
                uiMode = (uiMode and Configuration.UI_MODE_NIGHT_MASK.inv()) or
                    if (dark) Configuration.UI_MODE_NIGHT_YES else Configuration.UI_MODE_NIGHT_NO
            }
            CompositionLocalProvider(
                LocalConfiguration provides configuration,
                LocalNeedsYouClock provides { fixedNow },
            ) {
                PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                    Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background).testTag("needs-you-time-shot")) {
                        ChatScreen(
                            main,
                            fixture.chats,
                            fixture.sender,
                            fixture.interactions,
                            fixture.sessions,
                            {},
                            chrome = ChatChromeBindings(tasks = fixture.tasks, inboxTrays = fixture.inbox, inboxScope = "fixture"),
                            renderStyle = ChatRenderStyle.Assistant,
                            embedded = true,
                            showTopBar = false,
                        )
                    }
                }
            }
        }
        settle()
        rule.waitUntil(10_000) { rule.onAllNodesWithTag("assistant-entry-needs").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithTag("assistant-entry-needs").performClick()
        settle()
        for (d in listOf(false, true)) {
            dark = d
            settle()
            shot("en-wide-soon-decision-glass-${if (d) "dark" else "light"}")
            rule.onNodeWithTag("needs-you-time-todo-task-soon", useUnmergedTree = true)
                .assertIsDisplayed()
                .assertTextContains("asked 3 hours ago", substring = true)
                .assertTextContains("40 min left", substring = true)
        }
        fixture.returnedTodos = listOf(fixture.taskReviewDecision)
        fixture.tasks.reloadTodos()
        settle()
        rule.onNodeWithTag("needs-you-time-todo-task-review", useUnmergedTree = true)
            .assertIsDisplayed()
            .assertTextContains("asked 3 hours ago", substring = true)
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w400dp-h1300dp-xhdpi")
    fun deliveryApprovalOmitsTimeWithoutOpenDecisionOrLiveCard() {
        Locale.setDefault(Locale.ENGLISH)
        val fixedNow = Instant.parse("2026-11-10T09:00:00Z")
        val asked3h = fixedNow.minusSeconds(3 * 3600).toString()
        val due40m = fixedNow.plusSeconds(40 * 60).toString()
        val deliveryWithHistoricalReview = Todo(
            id = "task-delivery-history",
            title = "Merge release branch",
            origin = "main",
            createdAt = asked3h,
            updatedAt = asked3h,
            delivery = TodoDelivery(state = "pr", gate = "Approve PR #42 merge", unblock = "user"),
            supervision = Supervision(
                supervisor = "main",
                state = "needs_user",
                reviews = listOf(TaskReview(at = asked3h, verdict = "needs_user", note = "Earlier review")),
            ),
        )
        val deliveryWithPendingVerification = Todo(
            id = "task-delivery-verify",
            title = "Deploy staging release",
            origin = "main",
            createdAt = asked3h,
            updatedAt = asked3h,
            delivery = TodoDelivery(state = "merged", gate = "Approve deploy to prod", unblock = "user"),
            supervision = Supervision(
                supervisor = "main",
                state = "user_check",
                reviews = listOf(TaskReview(at = asked3h, verdict = "accepted", note = "Ready to verify")),
            ),
            ask = TodoAsk(
                outcome = "done",
                verdict = "Ready for your check",
                askedAt = asked3h,
            ),
        )
        val deliveryWithOpenDecision = Todo(
            id = "task-delivery-decide",
            title = "Ship feature flag",
            origin = "main",
            createdAt = asked3h,
            updatedAt = asked3h,
            delivery = TodoDelivery(state = "off", gate = "Turn on feature flag", unblock = "user"),
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Enable for all users?",
                question = "Enable for all users?",
                askedAt = asked3h,
                deadline = due40m,
                default = "taken",
                options = listOf(
                    TodoDecisionOption(label = "Enable now"),
                    TodoDecisionOption(label = "Keep off"),
                ),
            ),
        )
        val fixture = Fixture(fixedNow, decisionsOnly = true).apply {
            returnedTodos = listOf(deliveryWithHistoricalReview, deliveryWithPendingVerification, deliveryWithOpenDecision)
            tasks.reloadTodos()
        }
        rule.mainClock.autoAdvance = false
        rule.setContent {
            CompositionLocalProvider(LocalNeedsYouClock provides { fixedNow }) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                        ChatScreen(
                            main,
                            fixture.chats,
                            fixture.sender,
                            fixture.interactions,
                            fixture.sessions,
                            {},
                            chrome = ChatChromeBindings(tasks = fixture.tasks, inboxTrays = fixture.inbox, inboxScope = "fixture"),
                            renderStyle = ChatRenderStyle.Assistant,
                            embedded = true,
                            showTopBar = false,
                        )
                    }
                }
            }
        }
        settle()
        rule.waitUntil(10_000) { rule.onAllNodesWithTag("assistant-entry-needs").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithTag("assistant-entry-needs").performClick()
        settle()
        // Delivery approval rows are rendered without waiting time when they have no open decide ask or live card.
        rule.onNodeWithText("Merge release branch", useUnmergedTree = true).assertIsDisplayed()
        assertTrue(
            "Delivery approval row with historical review must omit time line",
            rule.onAllNodesWithTag("needs-you-time-todo-task-delivery-history", useUnmergedTree = true)
                .fetchSemanticsNodes()
                .isEmpty(),
        )
        rule.onNodeWithText("Deploy staging release", useUnmergedTree = true).assertIsDisplayed()
        assertTrue(
            "Delivery approval row with pending user_check must omit time line",
            rule.onAllNodesWithTag("needs-you-time-todo-task-delivery-verify", useUnmergedTree = true)
                .fetchSemanticsNodes()
                .isEmpty(),
        )
        // Delivery approval WITH an open decide ask still shows the decision's time line.
        fixture.returnedTodos = listOf(deliveryWithOpenDecision)
        fixture.tasks.reloadTodos()
        settle()
        rule.onNodeWithTag("needs-you-time-todo-task-delivery-decide", useUnmergedTree = true)
            .assertIsDisplayed()
            .assertTextContains("asked 3 hours ago", substring = true)
            .assertTextContains("40 min left", substring = true)

        // Delivery approval WITH a live interaction card still shows the live card's time line.
        val deliveryLiveCard = fixture.permissionCard.copy(id = "perm-delivery")
        fixture.requests.value = listOf(deliveryLiveCard)
        fixture.returnedTodos = listOf(
            deliveryWithHistoricalReview.copy(
                id = "task-delivery-live",
                agents = listOf(TodoAgent(workerA.machineId, workerA.sessionId)),
            ),
        )
        fixture.tasks.reloadTodos()
        settle()
        rule.onNodeWithTag("needs-you-time-perm-delivery", useUnmergedTree = true)
            .assertIsDisplayed()
            .assertTextContains("12 minutes ago", substring = true)
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w400dp-h1300dp-xhdpi")
    fun trayDecisionRowLongPressAnnouncesLabelAndShowsExactTimeFeedback() {
        Locale.setDefault(Locale.ENGLISH)
        installWordsFor(Locale.ENGLISH)
        val fixedNow = Instant.parse("2026-11-10T09:00:00Z")
        val fixture = Fixture(fixedNow)
        val notices = mutableListOf<String>()
        val feedback = object : AppFeedback {
            override fun failure(error: Throwable, operation: Boolean) = false
            override fun notice(message: String): Boolean {
                notices += message
                return true
            }
        }
        rule.mainClock.autoAdvance = false
        rule.setContent {
            CompositionLocalProvider(
                LocalNeedsYouClock provides { fixedNow },
                LocalAppFeedback provides feedback,
            ) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                        ChatScreen(
                            main,
                            fixture.chats,
                            fixture.sender,
                            fixture.interactions,
                            fixture.sessions,
                            {},
                            chrome = ChatChromeBindings(tasks = fixture.tasks, inboxTrays = fixture.inbox, inboxScope = "fixture"),
                            renderStyle = ChatRenderStyle.Assistant,
                            embedded = true,
                            showTopBar = false,
                        )
                    }
                }
            }
        }
        settle()
        rule.waitUntil(10_000) { rule.onAllNodesWithTag("assistant-entry-needs").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithTag("assistant-entry-needs").performClick()
        settle()
        // Verify English permission headline resolved cleanly (no Chinese fallback).
        rule.onNodeWithText("Wants to use Bash: Run the integration suite", useUnmergedTree = true).assertIsDisplayed()
        // Locate the TrayDecisionRow clickable node for perm-1 and verify its accessibility long-click label & notice.
        val rowNode = rule.onNodeWithText("Integration test check")
        val longClickAction = rowNode.fetchSemanticsNode().config.getOrNull(SemanticsActions.OnLongClick)
        assertEquals("Show exact time", longClickAction?.label)
        rowNode.performSemanticsAction(SemanticsActions.OnLongClick)
        settle()
        assertEquals(1, notices.size)
        assertTrue("Expected exact date/time notice, got: ${notices.first()}", notices.first().contains("2026"))
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w400dp-h1300dp-xhdpi")
    fun verifyTrayAndMessageCardRenderTimeLines() {
        Locale.setDefault(Locale.ENGLISH)
        installWordsFor(Locale.ENGLISH)
        val fixedNow = Instant.parse("2026-11-10T09:00:00Z")
        val asked3h = fixedNow.minusSeconds(3 * 3600).toString()
        val created12m = fixedNow.minusSeconds(12 * 60).toString()
        val verifyWithAsk = Todo(
            id = "task-verify-ask",
            title = "Verify API migration",
            origin = "main",
            createdAt = asked3h,
            updatedAt = asked3h,
            supervision = Supervision(
                supervisor = "main",
                state = "user_check",
                reviews = listOf(TaskReview(at = asked3h, verdict = "accepted", note = "All tests green")),
            ),
            ask = TodoAsk(outcome = "done", verdict = "Ready for your check", askedAt = asked3h),
        )
        val verifyRowOnly = Todo(
            id = "task-verify-row",
            title = "Verify docs update",
            origin = "main",
            createdAt = asked3h,
            updatedAt = asked3h,
            supervision = Supervision(
                supervisor = "main",
                state = "user_check",
                reviews = listOf(TaskReview(at = created12m, verdict = "accepted", note = "Docs updated")),
            ),
        )
        val messageDraft = FeedItem(
            id = "msg-1",
            conversation = "main",
            at = created12m,
            kind = "message",
            ref = "draft-ref-1",
            body = buildJsonObject {
                put("sender", "Alex")
                put("chat", "Release channel")
                put("text", "Is the build ready to share?")
                put("draft", "Yes, sharing the release notes now.")
                put("can_send", true)
            },
        )
        val fixture = Fixture(fixedNow, decisionsOnly = true).apply {
            returnedTodos = listOf(verifyWithAsk, verifyRowOnly)
            returnedFeedItems = listOf(messageDraft)
            tasks.reloadTodos()
            tasks.load("main")
        }
        rule.mainClock.autoAdvance = false
        rule.setContent {
            CompositionLocalProvider(LocalNeedsYouClock provides { fixedNow }) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                        ChatScreen(
                            main,
                            fixture.chats,
                            fixture.sender,
                            fixture.interactions,
                            fixture.sessions,
                            {},
                            chrome = ChatChromeBindings(tasks = fixture.tasks, inboxTrays = fixture.inbox, inboxScope = "fixture"),
                            renderStyle = ChatRenderStyle.Assistant,
                            embedded = true,
                            showTopBar = false,
                        )
                    }
                }
            }
        }
        settle()
        // 1. Check MessageCard time line inside Needs you tray.
        rule.waitUntil(10_000) { rule.onAllNodesWithTag("assistant-entry-needs").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithTag("assistant-entry-needs").performClick()
        settle()
        rule.onNodeWithTag("needs-you-time-message-msg-1", useUnmergedTree = true)
            .assertIsDisplayed()
            .assertTextContains("12 minutes ago", substring = true)

        // 2. Check To verify tray renders time lines for both TaskOwnerDecision and TrayDecisionRow.
        rule.waitUntil(10_000) { rule.onAllNodesWithTag("assistant-entry-verify").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithTag("assistant-entry-verify").performClick()
        settle()
        rule.onNodeWithTag("needs-you-time-todo-task-verify-ask", useUnmergedTree = true)
            .assertIsDisplayed()
            .assertTextContains("3 hours ago", substring = true)
        rule.onNodeWithTag("needs-you-time-todo-task-verify-row", useUnmergedTree = true)
            .assertIsDisplayed()
            .assertTextContains("12 minutes ago", substring = true)
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w400dp-h1300dp-xhdpi")
    fun needsYouTimeLineUsesDesignSystemColorTokensByTone() {
        Locale.setDefault(Locale.ENGLISH)
        val fixedNow = Instant.parse("2026-11-10T09:00:00Z")
        var ink3 = Color.Unspecified
        var cautionText = Color.Unspecified
        var dangerText = Color.Unspecified
        rule.mainClock.autoAdvance = false
        rule.setContent {
            CompositionLocalProvider(LocalNeedsYouClock provides { fixedNow }) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    val palette = PersonaTheme.palette
                    ink3 = palette.ink3
                    cautionText = palette.cautionText
                    dangerText = palette.danger.text
                    Column {
                        NeedsYouTimeLine(
                            time = NeedsYouTime(
                                since = fixedNow.minusSeconds(12 * 60),
                                deadline = fixedNow.plusSeconds(3 * 3600),
                            ),
                            testTag = "tone-default",
                        )
                        NeedsYouTimeLine(
                            time = NeedsYouTime(
                                since = fixedNow.minusSeconds(3 * 3600),
                                asked = true,
                                deadline = fixedNow.plusSeconds(40 * 60),
                            ),
                            testTag = "tone-soon",
                        )
                        NeedsYouTimeLine(
                            time = NeedsYouTime(
                                since = fixedNow.minusSeconds(48 * 3600),
                                asked = true,
                                deadline = fixedNow.minusSeconds(24 * 3600),
                                holds = true,
                            ),
                            testTag = "tone-overdue",
                        )
                    }
                }
            }
        }
        settle()

        fun colorsOf(tag: String): List<Color> =
            rule.onNodeWithTag(tag, useUnmergedTree = true)
                .fetchSemanticsNode()
                .config
                .getOrNull(SemanticsProperties.Text)
                .orEmpty()
                .flatMap { it.spanStyles }
                .map { it.item.color }

        assertEquals(listOf(ink3, ink3), colorsOf("tone-default"))
        assertEquals(listOf(ink3, cautionText), colorsOf("tone-soon"))
        assertEquals(listOf(ink3, dangerText, dangerText), colorsOf("tone-overdue"))
    }

    @Test
    @Config(sdk = [35], qualifiers = "en-w400dp-h1300dp-xhdpi")
    fun needsYouTimeLineRefreshesAcrossDeadlineTurns() {
        Locale.setDefault(Locale.ENGLISH)
        val deadline = Instant.parse("2026-11-10T10:00:00Z")
        var currentNow = deadline.minusSeconds(3_605) // 1h 0m 5s left -> Default ("due 10:00")
        rule.mainClock.autoAdvance = false
        rule.setContent {
            CompositionLocalProvider(LocalNeedsYouClock provides { currentNow }) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    NeedsYouTimeLine(
                        time = NeedsYouTime(
                            since = deadline.minusSeconds(7_200),
                            asked = true,
                            deadline = deadline,
                            holds = true,
                        ),
                        testTag = "turn-refresh",
                    )
                }
            }
        }
        settle()
        rule.onNodeWithTag("turn-refresh", useUnmergedTree = true)
            .assertTextContains("due 10:00", substring = true)

        // Cross the 1-hour deadline turn (5_050ms delay scheduled by produceState).
        currentNow = deadline.minusSeconds(3_540) // 59m left -> Soon ("59 min left")
        rule.mainClock.advanceTimeBy(5_100)
        settle()
        rule.onNodeWithTag("turn-refresh", useUnmergedTree = true)
            .assertTextContains("59 min left", substring = true)

        // Advance one minute tick into the final minute (< 1 min left -> "under a minute left").
        currentNow = deadline.minusSeconds(5)
        rule.mainClock.advanceTimeBy(60_100)
        settle()
        rule.onNodeWithTag("turn-refresh", useUnmergedTree = true)
            .assertTextContains("under a minute left", substring = true)

        // Cross the deadline turn itself (5_050ms delay -> Overdue + holds).
        currentNow = deadline.plusSeconds(1)
        rule.mainClock.advanceTimeBy(5_100)
        settle()
        rule.onNodeWithTag("turn-refresh", useUnmergedTree = true)
            .assertTextContains("just past due", substring = true)
            .assertTextContains("still waiting for you", substring = true)
    }
}
