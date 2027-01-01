package persona.module.taskworkspace

import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assert
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.generated.ConversationID
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.TaskID
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.generated.TaskSummary
import persona.core.contracts.generated.TaskTitle
import persona.core.contracts.generated.TodoBoardCounts
import persona.core.contracts.generated.TodoBoardDirectionCounts
import persona.core.contracts.generated.TodoBoardDirectionGroup
import persona.core.contracts.generated.TodoBoardEntry
import persona.core.contracts.generated.TodoBoardProjectCounts
import persona.core.contracts.generated.TodoBoardProjectGroup
import persona.core.contracts.generated.TodoBoardProjection
import persona.core.contracts.generated.TodoBoardRepository
import persona.core.contracts.generated.TodoBoardSectionKey
import persona.core.contracts.generated.TodoBoardStatusGroup
import persona.core.contracts.generated.TodoChildSummary
import persona.core.contracts.generated.TodoDecisionAsk
import persona.core.contracts.generated.TodoDecisionCauseKind
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoID
import persona.core.contracts.generated.TodoRepositoryID
import persona.core.designsystem.AppStyle
import persona.core.designsystem.InWindowLayerHost
import persona.core.designsystem.InWindowLayers
import persona.core.designsystem.LocalInWindowLayers
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import java.io.File

/**
 * Robolectric + Compose 360dp UI tests and visual screenshot captures for `:module:task-workspace`
 * across light/dark, Glass/Brief/Board styles, and en/zh/ja locales.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class TaskWorkspaceUiAndShotsTest {
    @get:Rule
    val rule = createAndroidComposeRule<ComponentActivity>()

    private fun outDir(): File =
        File(System.getProperty("persona.shots") ?: "build/task-workspace-shots").also { it.mkdirs() }

    private fun sampleState(
        tab: WorkspaceTab = WorkspaceTab.Board,
        grouping: WorkspaceGrouping = WorkspaceGrouping.Direction,
        selectedDecisionIds: Set<String> = emptySet(),
        conflict: String? = null,
        emptyGovernance: Boolean = false,
        historyExpanded: Boolean = false,
    ): TaskWorkspaceUiState {
        val board = TodoBoardProjection(
            statusGroups = listOf(
                TodoBoardStatusGroup(
                    key = TodoBoardSectionKey.NeedsYou,
                    totalCount = 1,
                    visibleCount = 1,
                    entries = listOf(
                        TodoBoardEntry(
                            todoId = TodoID("t_decision"),
                            partOf = TodoID("t_epic"),
                            parentTitle = "Android Task Workspace module",
                        ),
                    ),
                ),
                TodoBoardStatusGroup(
                    key = TodoBoardSectionKey.InProgress,
                    totalCount = 2,
                    visibleCount = 2,
                    entries = listOf(
                        TodoBoardEntry(
                            todoId = TodoID("t_epic"),
                            childSummary = TodoChildSummary(total = 4, open = 1, needsYou = 1, working = 1, done = 2),
                        ),
                        TodoBoardEntry(todoId = TodoID("t_triage")),
                    ),
                ),
            ),
            directionGroups = listOf(
                TodoBoardDirectionGroup(
                    directionId = ConversationID("dir_mobile"),
                    label = "Mobile Clients",
                    counts = TodoBoardDirectionCounts(needsYou = 1, inProgress = 1, done = 2, total = 4),
                    todoIds = listOf(TodoID("t_epic"), TodoID("t_decision")),
                ),
                TodoBoardDirectionGroup(
                    directionId = ConversationID(""),
                    label = "",
                    counts = TodoBoardDirectionCounts(inProgress = 1, total = 1),
                    todoIds = listOf(TodoID("t_triage")),
                ),
            ),
            projectGroups = listOf(
                TodoBoardProjectGroup(
                    key = "proj_android",
                    directionId = ConversationID("dir_mobile"),
                    project = "persona",
                    label = "Persona Android",
                    repositories = listOf(TodoBoardRepository(TodoRepositoryID("repo_persona"), "nwverse/persona")),
                    todoIds = listOf(TodoID("t_epic"), TodoID("t_decision")),
                    counts = TodoBoardProjectCounts(total = 2, open = 2, needsYou = 1),
                ),
            ),
            counts = TodoBoardCounts(needsYou = 1, inProgress = 2, done = 2, cancelled = 1, openTotal = 3),
        )
        val summaries = mapOf(
            "t_epic" to TaskSummary(
                TaskID("t_epic"), TaskManagerID("assistant"), TaskTitle("Android Task Workspace module"),
                CoreTaskPhase.Working, "2026-12-15T08:00:00Z",
            ),
            "t_decision" to TaskSummary(
                TaskID("t_decision"), TaskManagerID("assistant"), TaskTitle("Approve merge strategy for PR #412"),
                CoreTaskPhase.NeedsYou, "2026-12-15T08:05:00Z",
            ),
            "t_triage" to TaskSummary(
                TaskID("t_triage"), TaskManagerID("assistant"), TaskTitle("Audit stale background tasks"),
                CoreTaskPhase.Working, "2026-12-15T07:50:00Z",
            ),
        )
        val decisions = WorkspaceDecisionGroups(
            groups = listOf(
                WorkspaceDecisionGroup(
                    key = "pr_412",
                    causeKind = TodoDecisionCauseKind.SharedPr,
                    label = "Pull Request #412",
                    count = 2,
                    items = listOf(
                        WorkspacePendingDecision(
                            taskId = "t_decision",
                            askId = "ask_1",
                            askedAt = "2026-12-15T08:05:00Z",
                            ask = TodoDecisionAsk(
                                verdict = "approve",
                                headline = "Ready to squash-merge after CI passes?",
                                options = listOf(
                                    TodoDecisionOption(label = "Approve"),
                                    TodoDecisionOption(label = "Hold"),
                                ),
                            ),
                        ),
                        WorkspacePendingDecision(
                            taskId = "t_epic",
                            askId = "ask_2",
                            askedAt = "2026-12-15T08:06:00Z",
                            ask = TodoDecisionAsk(
                                verdict = "approve",
                                headline = "Enable optional module flag on staging?",
                                options = listOf(
                                    TodoDecisionOption(label = "Approve"),
                                    TodoDecisionOption(label = "Defer"),
                                ),
                            ),
                        ),
                    ),
                ),
            ),
            totalPending = 2,
        )
        val conflicts = if (emptyGovernance) {
            WorkspaceWriteConflicts()
        } else {
            WorkspaceWriteConflicts(
                conflicts = listOf(
                    WorkspaceWriteConflict(
                        taskA = "t_epic",
                        taskB = "t_triage",
                        repoKey = "nwverse/persona",
                        rawLayer = "both",
                        rawAction = "serialize",
                        staticOverlaps = listOf("android/settings.gradle.kts"),
                        runtimeFiles = listOf("android/app/src/main/java/persona/android/Modules.kt"),
                    ),
                ),
            )
        }
        val train = if (emptyGovernance) {
            WorkspaceMergeTrainSnapshot()
        } else {
            WorkspaceMergeTrainSnapshot(
                repos = listOf(
                    WorkspaceMergeTrainRepoQueue(
                        repoKey = "nwverse/persona",
                        head = WorkspaceMergeTrainItem(
                            todoId = "t_epic",
                            prNumber = 412,
                            rawState = "active",
                            rawPolicy = "human_review_required",
                            approved = true,
                            position = 1,
                            conflicts = false,
                        ),
                        queue = listOf(
                            WorkspaceMergeTrainItem(
                                todoId = "t_decision",
                                prNumber = 415,
                                rawState = "awaiting_approval",
                                rawPolicy = "human_review_required",
                                approved = false,
                                position = 2,
                                conflicts = true,
                            ),
                        ),
                    ),
                ),
            )
        }
        return TaskWorkspaceUiState(
            tab = tab,
            grouping = grouping,
            boardLoading = false,
            boardOutcome = TaskWorkspaceOutcome.Loaded(board),
            lastBoard = board,
            directions = listOf(
                WorkspaceDirectionItem(id = "dir_mobile", name = "Mobile Clients"),
                WorkspaceDirectionItem(id = "dir_server", name = "Hub Core"),
            ),
            repositories = listOf(
                WorkspaceRepositoryItem(id = "repo_persona", name = "nwverse/persona"),
            ),
            taskSummaries = summaries,
            activeTaskSummaries = summaries,
            historyExpanded = historyExpanded,
            historyItems = if (historyExpanded) {
                listOf(
                    WorkspaceHistoryItem(
                        id = "t_old",
                        title = "Ship weekly review module",
                        rawPhase = "done",
                        directionId = "dir_mobile",
                        directionLabel = "Mobile Clients",
                    ),
                )
            } else {
                emptyList()
            },
            historyTotalCount = 3,
            historyNextCursor = "next_page_token",
            decisionsOutcome = TaskWorkspaceOutcome.Loaded(decisions),
            selectedDecisionTaskIds = selectedDecisionIds,
            conflictsOutcome = TaskWorkspaceOutcome.Loaded(conflicts),
            mergeTrainOutcome = TaskWorkspaceOutcome.Loaded(train),
            mutationConflict = conflict,
        )
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    @Test
    fun interactiveBoardDecisionsGovernanceAndUnavailableFlows() {
        var state by mutableStateOf(sampleState())
        var active by mutableStateOf(true)
        val openedTasks = mutableListOf<String>()
        var submittedBatch: Pair<String?, String?>? = null
        var movedTo: Pair<String, String>? = null

        rule.setContent {
            val layers = remember { InWindowLayers() }
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalInWindowLayers provides layers) {
                Box(Modifier.width(360.dp).height(780.dp).background(PersonaTheme.palette.background)) {
                    TaskWorkspaceContent(
                        state = state,
                        active = active,
                        onBack = {},
                        onRefresh = {},
                        onSelectTab = { state = state.copy(tab = it) },
                        onSelectGrouping = { state = state.copy(grouping = it) },
                        onUpdateSearch = { state = state.copy(searchQuery = it) },
                        onSelectDirection = { state = state.copy(selectedDirectionId = it) },
                        onToggleRepository = {},
                        onSetStaleOnly = { state = state.copy(staleOnly = it) },
                        onClearFilters = { state = state.copy(searchQuery = "", selectedDirectionId = null, staleOnly = false) },
                        onToggleHistory = { state = state.copy(historyExpanded = !state.historyExpanded) },
                        onSelectHistoryStatus = {},
                        onLoadMoreHistory = {},
                        onRetryHistory = {},
                        onOpenTask = { openedTasks += it },
                        onLoadHierarchy = {},
                        onReorganizeTask = { taskId, dirId, _, done ->
                            movedTo = taskId to dirId
                            done()
                        },
                        onSetParent = { _, _, done -> done() },
                        onDetachParent = { _, done -> done() },
                        onSplitTask = { _, _, done -> done() },
                        onMergeTask = { _, _, done -> done() },
                        onDismissMutationFeedback = { state = state.copy(mutationConflict = null, mutationError = null) },
                        onToggleDecisionItem = { id ->
                            val next = if (id in state.selectedDecisionTaskIds) {
                                state.selectedDecisionTaskIds - id
                            } else {
                                state.selectedDecisionTaskIds + id
                            }
                            state = state.copy(selectedDecisionTaskIds = next)
                        },
                        onToggleDecisionGroup = { ids ->
                            val all = ids.all { it in state.selectedDecisionTaskIds }
                            val next = if (all) state.selectedDecisionTaskIds - ids.toSet() else state.selectedDecisionTaskIds + ids
                            state = state.copy(selectedDecisionTaskIds = next)
                        },
                        onSubmitDecisionBatch = { opt, reply -> submittedBatch = opt to reply },
                        onQuickDecisionOption = { _, _ -> },
                        onDismissDecisionReceipt = {},
                    )
                    InWindowLayerHost(layers)
                }
                }
            }
        }

        // Board renders tasks and opens detail on tap.
        rule.onNodeWithTag("task-workspace-task-t_epic").assertIsDisplayed().performClick()
        assertEquals(listOf("t_epic"), openedTasks)

        // Organize button opens sheet and submits direction move.
        rule.onNodeWithTag("task-workspace-organize-t_triage").performClick()
        rule.onNodeWithTag("task-workspace-organize-sheet").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-move-dir-dir_mobile").performClick()
        rule.onNodeWithTag("task-workspace-move-submit").performClick()
        assertEquals("t_triage" to "dir_mobile", movedTo)

        // Switch to Decisions tab, select group, enter reply, and submit batch.
        state = state.copy(tab = WorkspaceTab.Decisions)
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-decision-group-toggle-pr_412").performClick()
        rule.onNodeWithTag("task-workspace-batch-composer").assertIsDisplayed()
        rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag("task-workspace-batch-reply")))
            .performTextInput("Proceed with release")
        rule.onNodeWithTag("task-workspace-batch-submit").performClick()
        assertEquals(null to "Proceed with release", submittedBatch)

        // Switch to Governance tab: conflicts and merge train render.
        state = state.copy(tab = WorkspaceTab.Governance)
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-conflict-row-t_epic-t_triage").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-mergetrain-row-t_epic").assertIsDisplayed()

        // Empty governance renders clean empty states.
        state = sampleState(tab = WorkspaceTab.Governance, emptyGovernance = true)
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-conflicts-empty").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-mergetrain-empty").assertIsDisplayed()

        // Inactive module renders unavailable empty state.
        active = false
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-unavailable").assertIsDisplayed()
        assertTrue(openedTasks.isNotEmpty())
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    @Test
    fun captureEnglishAllStylesLightAndDark() {
        captureLocaleSuite(localeTag = "en")
    }

    @Config(sdk = [35], qualifiers = "zh-rCN-w360dp-h780dp-xhdpi")
    @Test
    fun captureChineseSamples() {
        captureSingleLocaleSamples(localeTag = "zh")
    }

    @Config(sdk = [35], qualifiers = "ja-w360dp-h780dp-xhdpi")
    @Test
    fun captureJapaneseSamples() {
        captureSingleLocaleSamples(localeTag = "ja")
    }

    private fun captureLocaleSuite(localeTag: String) {
        var dark by mutableStateOf(false)
        var style by mutableStateOf(AppStyle.Glass)
        var screen by mutableStateOf("board")

        val baseState = sampleState()
        val sampleTask = WorkspaceTaskCard(
            id = "t_epic",
            title = "Android Task Workspace module",
            hasResolvedTitle = true,
            bucket = TodoBoardSectionKey.InProgress,
            directionId = "dir_mobile",
            directionLabel = "Mobile Clients",
            hasChildren = true,
            childDone = 2,
            childTotal = 4,
        )

        rule.setContent {
            val layers = remember { InWindowLayers() }
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                CompositionLocalProvider(LocalInWindowLayers provides layers) {
                Box(
                    Modifier
                        .testTag("shot")
                        .width(360.dp)
                        .height(780.dp)
                        .background(PersonaTheme.palette.background),
                ) {
                    val active = screen != "unavailable"
                    val uiState = when (screen) {
                        "decisions" -> sampleState(
                            tab = WorkspaceTab.Decisions,
                            selectedDecisionIds = setOf("t_decision", "t_epic"),
                        )
                        "governance" -> sampleState(tab = WorkspaceTab.Governance)
                        "organize-split" -> baseState.copy(mutationConflict = "Task updated on another device")
                        "unavailable" -> sampleState()
                        else -> sampleState(tab = WorkspaceTab.Board, historyExpanded = true)
                    }
                    TaskWorkspaceContent(
                        state = uiState,
                        active = active,
                        onBack = {},
                        onRefresh = {},
                        onSelectTab = {},
                        onSelectGrouping = {},
                        onUpdateSearch = {},
                        onSelectDirection = {},
                        onToggleRepository = {},
                        onSetStaleOnly = {},
                        onClearFilters = {},
                        onToggleHistory = {},
                        onSelectHistoryStatus = {},
                        onLoadMoreHistory = {},
                        onRetryHistory = {},
                        onOpenTask = {},
                        onLoadHierarchy = {},
                        onReorganizeTask = { _, _, _, _ -> },
                        onSetParent = { _, _, _ -> },
                        onDetachParent = { _, _ -> },
                        onSplitTask = { _, _, _ -> },
                        onMergeTask = { _, _, _ -> },
                        onDismissMutationFeedback = {},
                        onToggleDecisionItem = {},
                        onToggleDecisionGroup = {},
                        onSubmitDecisionBatch = { _, _ -> },
                        onQuickDecisionOption = { _, _ -> },
                        onDismissDecisionReceipt = {},
                        initialOrganizingTask = if (screen == "organize-split") sampleTask else null,
                        initialOrganizeTool = OrganizeTool.Split,
                    )
                    InWindowLayerHost(layers)
                }
                }
            }
        }

        // Capture Glass/Brief/Board x Light/Dark for Board, plus Glass Light/Dark for Decisions, Governance, Organize/Split, Unavailable.
        for (appStyle in listOf(AppStyle.Glass, AppStyle.Brief, AppStyle.Board)) {
            style = appStyle
            screen = "board"
            for (isDark in listOf(false, true)) {
                dark = isDark
                saveShot("tw-$localeTag-board-${appStyle.name.lowercase()}-${if (isDark) "dark" else "light"}.png")
            }
        }
        style = AppStyle.Glass
        for (target in listOf("decisions", "governance", "organize-split", "unavailable")) {
            screen = target
            for (isDark in listOf(false, true)) {
                dark = isDark
                saveShot("tw-$localeTag-$target-glass-${if (isDark) "dark" else "light"}.png")
            }
        }
    }

    private fun captureSingleLocaleSamples(localeTag: String) {
        var dark by mutableStateOf(false)
        var style by mutableStateOf(AppStyle.Glass)
        var screen by mutableStateOf("board")

        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                Box(
                    Modifier
                        .testTag("shot")
                        .width(360.dp)
                        .height(780.dp)
                        .background(PersonaTheme.palette.background),
                ) {
                    val uiState = when (screen) {
                        "decisions" -> sampleState(
                            tab = WorkspaceTab.Decisions,
                            selectedDecisionIds = setOf("t_decision", "t_epic"),
                        )
                        "governance" -> sampleState(tab = WorkspaceTab.Governance)
                        else -> sampleState(tab = WorkspaceTab.Board)
                    }
                    TaskWorkspaceContent(
                        state = uiState,
                        active = true,
                        onBack = {},
                        onRefresh = {},
                        onSelectTab = {},
                        onSelectGrouping = {},
                        onUpdateSearch = {},
                        onSelectDirection = {},
                        onToggleRepository = {},
                        onSetStaleOnly = {},
                        onClearFilters = {},
                        onToggleHistory = {},
                        onSelectHistoryStatus = {},
                        onLoadMoreHistory = {},
                        onRetryHistory = {},
                        onOpenTask = {},
                        onLoadHierarchy = {},
                        onReorganizeTask = { _, _, _, _ -> },
                        onSetParent = { _, _, _ -> },
                        onDetachParent = { _, _ -> },
                        onSplitTask = { _, _, _ -> },
                        onMergeTask = { _, _, _ -> },
                        onDismissMutationFeedback = {},
                        onToggleDecisionItem = {},
                        onToggleDecisionGroup = {},
                        onSubmitDecisionBatch = { _, _ -> },
                        onQuickDecisionOption = { _, _ -> },
                        onDismissDecisionReceipt = {},
                    )
                }
            }
        }

        style = AppStyle.Brief
        screen = "board"
        dark = false
        saveShot("tw-$localeTag-board-brief-light.png")

        style = AppStyle.Board
        screen = "decisions"
        dark = true
        saveShot("tw-$localeTag-decisions-board-dark.png")

        style = AppStyle.Glass
        screen = "governance"
        dark = false
        saveShot("tw-$localeTag-governance-glass-light.png")
    }

    private fun saveShot(name: String) {
        rule.waitForIdle()
        File(outDir(), name).outputStream().use { stream ->
            rule.onNodeWithTag("shot")
                .captureToImage()
                .asAndroidBitmap()
                .compress(Bitmap.CompressFormat.PNG, 100, stream)
        }
    }

    private fun sampleOkrSnapshot(directionId: String = "dir_mobile"): DirectionOkrSnapshot {
        val wire = DirectionOkrSnapshotWire(
            directionId = directionId,
            legacyChanged = true,
            okr = DirectionOkrWire(
                directionId = directionId,
                revision = 4L,
                enabled = true,
                objective = "Make the mobile app feel instant and trustworthy.",
                guardrails = listOf("No blocking work on the main thread"),
                outOfScope = listOf("Tablet-only layouts in this quarter"),
                keyResults = listOf(
                    OkrKeyResultWire(
                        id = "kr_startup",
                        title = "Cold start under 400 ms on high-end phones",
                        scale = "0-100%",
                        status = "met",
                        criteria = listOf(
                            "P95 cold start measured on CI devices",
                            "No regression on mid-range devices",
                        ),
                        linkedTaskIds = listOf("t_epic", "task_missing_12345678"),
                    ),
                    OkrKeyResultWire(
                        id = "kr_scroll",
                        title = "Feed scroll stays at 60 fps",
                        scale = "frame drops",
                        status = "partial",
                        criteria = listOf("Frame timeline review passes"),
                        linkedTaskIds = listOf("t_decision"),
                    ),
                    OkrKeyResultWire(
                        id = "kr_crash",
                        title = "Crash-free sessions above 99.9%",
                        status = "not_met",
                        criteria = listOf("Crash rate below 0.1%"),
                    ),
                ),
            ),
            notes = mapOf(
                "kr_startup" to OkrNotePageWire(
                    items = listOf(
                        OkrProgressNoteWire(
                            id = "n_3", krId = "kr_startup", text = "Startup trace cut by 180 ms after lazy module load.",
                            at = "2026-12-28T10:15:00Z",
                        ),
                        OkrProgressNoteWire(
                            id = "n_2", krId = "kr_startup", text = "Moved JSON parsing off the main thread.",
                            at = "2026-12-20T09:00:00Z",
                        ),
                        OkrProgressNoteWire(
                            id = "n_1", krId = "kr_startup", text = "Baseline recorded at 640 ms P95.",
                            at = "2026-12-02T08:30:00Z",
                        ),
                    ),
                    nextCursor = "cursor_notes_startup",
                ),
                "kr_scroll" to OkrNotePageWire(
                    items = listOf(
                        OkrProgressNoteWire(id = "n_4", krId = "kr_scroll", text = "Recycler prefetch enabled.", at = "2026-12-22T11:00:00Z"),
                    ),
                ),
            ),
            metrics = DirectionMetricsWire(
                directionId = directionId,
                enabled = true,
                metrics = listOf(
                    OkrMetricWire(id = "m_p95", title = "Cold start P95", unit = "ms", baseline = 640.0, target = 400.0),
                    OkrMetricWire(id = "m_crash", title = "Crash-free sessions", unit = "%", baseline = 99.2, target = 99.9),
                ),
                table = OkrMetricTableWire(
                    title = "Daily cold start (ms)",
                    columns = listOf("Day", "P95"),
                    rows = listOf(listOf("Mon", "520"), listOf("Tue", "498"), listOf("Wed", "471")),
                ),
            ),
            points = mapOf(
                "m_p95" to OkrPointPageWire(
                    items = listOf(
                        520.0, 540.0, 560.0, 590.0, 612.0, 640.0, 655.0, 680.0,
                    ).mapIndexed { index, value ->
                        OkrMetricPointWire(
                            id = "p_${index + 1}",
                            metricId = "m_p95",
                            value = value,
                            // Server pages are newest-first: index 0 is the newest reading.
                            at = "2026-12-${(27 - index).toString().padStart(2, '0')}T09:00:00Z",
                        )
                    },
                ),
                "m_crash" to OkrPointPageWire(
                    items = listOf(99.7, 99.6, 99.5, 99.4).mapIndexed { index, value ->
                        OkrMetricPointWire(
                            id = "c_${index + 1}",
                            metricId = "m_crash",
                            value = value,
                            at = "2026-12-${(28 - index).toString().padStart(2, '0')}T09:00:00Z",
                        )
                    },
                ),
            ),
        )
        return OkrMapper.snapshot(wire, fallbackDirectionId = directionId)
    }

    private fun sampleOkrUiState(
        directionId: String = "dir_mobile",
        expanded: Set<String> = setOf("kr_startup"),
        unavailable: Boolean = false,
    ): DirectionOkrUiState {
        val snapshot = sampleOkrSnapshot(directionId)
        return DirectionOkrUiState(
            directionId = directionId,
            unavailable = unavailable,
            snapshot = snapshot,
            expandedKrIds = expanded,
            notesByKr = snapshot.notes.mapValues { it.value.items },
            noteCursorsByKr = snapshot.notes.mapNotNull { (kr, page) ->
                page.nextCursor?.let { kr to it }
            }.toMap(),
            pointsByMetric = snapshot.points.mapValues { it.value.items },
            pointCursorsByMetric = snapshot.points.mapNotNull { (metric, page) ->
                page.nextCursor?.let { metric to it }
            }.toMap(),
        )
    }

    private fun sampleOverviewState(): OkrOverviewState = OkrOverviewState(
        items = listOf(
            OkrOverviewItem(
                directionId = "dir_mobile",
                directionName = "Mobile Clients",
                objective = "Make the mobile app feel instant and trustworthy.",
                keyResults = listOf(
                    OkrOverviewKeyResult("kr_startup", "Cold start under 400 ms", "0-100%", OkrKrStatus.Met),
                    OkrOverviewKeyResult("kr_scroll", "Feed scroll stays at 60 fps", "frame drops", OkrKrStatus.Partial),
                    OkrOverviewKeyResult("kr_crash", "Crash-free sessions above 99.9%", null, OkrKrStatus.NotMet),
                ),
                legacyChanged = true,
            ),
            OkrOverviewItem(
                directionId = "dir_web",
                directionName = "Web Console",
                objective = "Ship the new task board without layout regressions.",
                keyResults = listOf(
                    OkrOverviewKeyResult("w1", "Board loads under 1 s", "seconds", OkrKrStatus.Partial),
                    OkrOverviewKeyResult("w2", "Keyboard flow covers 100% of actions", null, OkrKrStatus.Unknown),
                ),
            ),
            OkrOverviewItem(
                directionId = "dir_hub",
                directionName = "Hub Reliability",
                objective = "Keep the hub reachable through rolling upgrades.",
                keyResults = listOf(
                    OkrOverviewKeyResult("h1", "Zero dropped messages during upgrades", null, OkrKrStatus.Paused),
                ),
                legacyChanged = true,
            ),
        ),
    )

    @Composable
    private fun OkrShotHost(
        dark: Boolean,
        content: @Composable () -> Unit,
    ) {
        val layers = remember { InWindowLayers() }
        PersonaTheme(darkTheme = dark, reduceMotion = true) {
            CompositionLocalProvider(LocalInWindowLayers provides layers) {
                Box(
                    Modifier
                        .testTag("shot")
                        .width(360.dp)
                        .background(PersonaTheme.palette.background),
                ) {
                    content()
                }
                InWindowLayerHost(layers)
            }
        }
    }

    private val okrTaskResolver: (String) -> OkrLinkedTask? = { id ->
        when (id) {
            "t_epic" -> OkrLinkedTask(id, "Android Task Workspace module", Status.Working)
            "t_decision" -> OkrLinkedTask(id, "Approve merge strategy for PR #412", Status.NeedsYou)
            else -> null
        }
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h2400dp-xhdpi")
    @Test
    fun directionOkrCardExpandsThreeZonesAndResolvesLiveTasks() {
        var okrState by mutableStateOf(sampleOkrUiState(expanded = emptySet()))
        val openedTasks = mutableListOf<String>()
        val loadedNotes = mutableListOf<String>()
        val loadedPoints = mutableListOf<String>()

        rule.setContent {
            OkrShotHost(dark = false) {
                DirectionOkrBoardCard(
                    okr = okrState,
                    resolveTask = okrTaskResolver,
                    onOpenTask = { openedTasks += it },
                    onRefresh = {},
                    onToggleKr = { id ->
                        okrState = okrState.copy(
                            expandedKrIds = if (id in okrState.expandedKrIds) {
                                okrState.expandedKrIds - id
                            } else {
                                okrState.expandedKrIds + id
                            },
                        )
                    },
                    onLoadMoreNotes = { loadedNotes += it },
                    onLoadMorePoints = { loadedPoints += it },
                )
            }
        }

        // Collapsed: objective, context and KR titles are visible, detail zones are not.
        rule.onNodeWithText("Make the mobile app feel instant and trustworthy.").assertIsDisplayed()
        rule.onNodeWithText("No blocking work on the main thread").assertIsDisplayed()
        rule.onNodeWithText("Tablet-only layouts in this quarter").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-kr-kr_startup").assertIsDisplayed()
        rule.onNodeWithText("Acceptance criteria").assertDoesNotExist()

        rule.onNodeWithTag("task-workspace-okr-kr-kr_startup").performClick()
        rule.waitForIdle()

        // Zone 1: criteria.
        rule.onNodeWithText("Acceptance criteria").assertIsDisplayed()
        rule.onNodeWithText("P95 cold start measured on CI devices").assertIsDisplayed()
        // Zone 2: newest-first notes with pagination.
        rule.onNodeWithText("Startup trace cut by 180 ms after lazy module load.").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-notes-load-more-kr_startup").assertIsDisplayed().performClick()
        assertEquals(listOf("kr_startup"), loadedNotes)
        // Zone 3: live known task + non-interactive short-ID placeholder.
        rule.onNodeWithText("Android Task Workspace module").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-task-t_epic").performClick()
        assertEquals(listOf("t_epic"), openedTasks)
        rule.onNodeWithText("Task 12345678").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-task-placeholder-task_missing_12345678").assertIsDisplayed()

        // Independent observations are rendered without any OKR coupling.
        rule.onNodeWithText("Independent observations").assertIsDisplayed()
        rule.onNodeWithText("Cold start P95").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-metric-latest-m_p95").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-spark-m_p95").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-table").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-points-load-more-m_p95").assertDoesNotExist()

        // Expand the metrics-only path state via a second state swap is covered by model tests.
        // The second KR can also expand and load its notes.
        rule.onNodeWithTag("task-workspace-okr-kr-kr_scroll").performClick()
        rule.onNodeWithText("Recycler prefetch enabled.").assertIsDisplayed()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1000dp-xhdpi")
    @Test
    fun linkedTasksRequestLazyDetailsAndRenderWhenHydrated() {
        val ensureCalls = mutableListOf<List<String>>()
        val missingId = "task_missing_12345678"
        val hydrated = sampleOkrUiState().copy(
            linkedTaskDetails = mapOf(
                missingId to OkrLinkedTask(missingId, "Closed task title", Status.Muted),
            ),
        )
        rule.setContent {
            OkrShotHost(dark = false) {
                DirectionOkrBoardCard(
                    okr = hydrated,
                    resolveTask = { id -> hydrated.linkedTaskDetails[id] },
                    onOpenTask = {},
                    onRefresh = {},
                    onToggleKr = {},
                    onLoadMoreNotes = {},
                    onLoadMorePoints = {},
                    onEnsureLinkedTasks = { ids -> ensureCalls += ids },
                )
            }
        }

        rule.onNodeWithTag("task-workspace-okr-kr-kr_startup").performClick()
        rule.waitForIdle()
        assertTrue(ensureCalls.any { missingId in it })

        // The detail-backed row becomes a real clickable link; the placeholder disappears.
        rule.onNodeWithText("Closed task title").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-task-$missingId").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-task-placeholder-$missingId").assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h2400dp-xhdpi")
    @Test
    fun interactiveOkrRowsMeetMinimumTouchTarget() {
        val state = sampleOkrUiState()
        rule.setContent {
            OkrShotHost(dark = false) {
                DirectionOkrBoardCard(
                    okr = state,
                    resolveTask = { id ->
                        if (id == "t_epic") OkrLinkedTask(id, "Android Task Workspace module", Status.Working) else null
                    },
                    onOpenTask = {},
                    onRefresh = {},
                    onToggleKr = {},
                    onLoadMoreNotes = {},
                    onLoadMorePoints = {},
                )
            }
        }
        val minPx = with(rule.density) { persona.core.designsystem.Tokens.MinTouch.android.toPx() }
        val krHeight = rule.onNodeWithTag("task-workspace-okr-kr-kr_startup")
            .fetchSemanticsNode().boundsInRoot.height
        assertTrue("KR row height $krHeight < $minPx", krHeight >= minPx - 1f)

        rule.onNodeWithTag("task-workspace-okr-kr-kr_startup").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("task-workspace-okr-kr-kr_startup")
            .assert(
                androidx.compose.ui.test.SemanticsMatcher.expectValue(
                    androidx.compose.ui.semantics.SemanticsProperties.StateDescription,
                    "Expanded",
                ),
            )
        val taskHeight = rule.onNodeWithTag("task-workspace-okr-task-t_epic")
            .fetchSemanticsNode().boundsInRoot.height
        assertTrue("Task row height $taskHeight < $minPx", taskHeight >= minPx - 1f)
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1000dp-xhdpi")
    @Test
    fun overviewRowsMeetMinimumTouchTarget() {
        rule.setContent {
            OkrShotHost(dark = false) {
                DirectionOkrOverviewCard(state = sampleOverviewState(), onSelectDirection = {})
            }
        }
        val minPx = with(rule.density) { persona.core.designsystem.Tokens.MinTouch.android.toPx() }
        val height = rule.onNodeWithTag("task-workspace-okr-overview-dir-dir_mobile")
            .fetchSemanticsNode().boundsInRoot.height
        assertTrue("Overview row height $height < $minPx", height >= minPx - 1f)
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h2400dp-xhdpi")
    @Test
    fun captureDirectionOkrLightDarkFullBoardShots() {
        var dark by mutableStateOf(false)
        val state = sampleOkrUiState()
        rule.setContent {
            OkrShotHost(dark = dark) {
                DirectionOkrBoardCard(
                    okr = state,
                    resolveTask = okrTaskResolver,
                    onOpenTask = {},
                    onRefresh = {},
                    onToggleKr = {},
                    onLoadMoreNotes = {},
                    onLoadMorePoints = {},
                )
            }
        }
        dark = false
        rule.waitForIdle()
        saveShot("okr-en-direction-light.png")
        dark = true
        rule.waitForIdle()
        saveShot("okr-en-direction-dark.png")
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1000dp-xhdpi")
    @Test
    fun overviewRowsSelectDirection() {
        var selected by mutableStateOf<String?>(null)
        rule.setContent {
            OkrShotHost(dark = false) {
                DirectionOkrOverviewCard(
                    state = sampleOverviewState(),
                    onSelectDirection = { selected = it },
                )
            }
        }
        rule.onNodeWithTag("task-workspace-okr-overview").assertIsDisplayed()
        rule.onNodeWithText("Objectives across directions").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-overview-dir-dir_web").assertIsDisplayed().performClick()
        assertEquals("dir_web", selected)
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    @Test
    fun emptyOverviewRendersNoCard() {
        rule.setContent {
            OkrShotHost(dark = false) {
                DirectionOkrOverviewCard(state = OkrOverviewState(items = emptyList()), onSelectDirection = {})
            }
        }
        rule.onNodeWithTag("task-workspace-okr-overview").assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    @Test
    fun unavailableDirectionRendersNoCard() {
        rule.setContent {
            OkrShotHost(dark = false) {
                DirectionOkrBoardCard(
                    okr = DirectionOkrUiState(directionId = "dir_mobile", unavailable = true),
                    resolveTask = { null },
                    onOpenTask = {},
                    onRefresh = {},
                    onToggleKr = {},
                    onLoadMoreNotes = {},
                    onLoadMorePoints = {},
                )
            }
        }
        rule.onNodeWithTag("task-workspace-okr-panel").assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h780dp-xhdpi")
    @Test
    fun disabledDirectionRendersNoCard() {
        rule.setContent {
            OkrShotHost(dark = false) {
                DirectionOkrBoardCard(
                    okr = DirectionOkrUiState(
                        directionId = "dir_mobile",
                        snapshot = DirectionOkrSnapshot(directionId = "dir_mobile"),
                    ),
                    resolveTask = { null },
                    onOpenTask = {},
                    onRefresh = {},
                    onToggleKr = {},
                    onLoadMoreNotes = {},
                    onLoadMorePoints = {},
                )
            }
        }
        rule.onNodeWithTag("task-workspace-okr-panel").assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1000dp-xhdpi")
    @Test
    fun captureOverviewThreeDirectionsLightDarkShots() {
        var dark by mutableStateOf(false)
        val overview = sampleOverviewState()
        rule.setContent {
            OkrShotHost(dark = dark) {
                DirectionOkrOverviewCard(state = overview, onSelectDirection = {})
            }
        }
        dark = false
        rule.waitForIdle()
        saveShot("okr-en-overview-light.png")
        dark = true
        rule.waitForIdle()
        saveShot("okr-en-overview-dark.png")
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h2400dp-xhdpi")
    @Test
    fun workspaceContentWiresOverviewSelectionAndLiveTaskTitle() {
        val opened = mutableListOf<String>()
        var selectedDirection by mutableStateOf<String?>(null)
        var uiState by mutableStateOf(
            sampleState().copy(
                selectedDirectionId = "dir_mobile",
                okr = sampleOkrUiState(expanded = emptySet()),
            ),
        )
        rule.setContent {
            val layers = remember { InWindowLayers() }
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalInWindowLayers provides layers) {
                    Box(
                        Modifier
                            .testTag("shot")
                            .width(360.dp)
                            .height(2400.dp)
                            .background(PersonaTheme.palette.background),
                    ) {
                        TaskWorkspaceContent(
                            state = uiState,
                            active = true,
                            onBack = {},
                            onRefresh = {},
                            onSelectTab = {},
                            onSelectGrouping = {},
                            onUpdateSearch = {},
                            onSelectDirection = { selectedDirection = it },
                            onToggleRepository = {},
                            onSetStaleOnly = {},
                            onClearFilters = {},
                            onToggleHistory = {},
                            onSelectHistoryStatus = {},
                            onLoadMoreHistory = {},
                            onRetryHistory = {},
                            onOpenTask = { opened += it },
                            onLoadHierarchy = {},
                            onReorganizeTask = { _, _, _, done -> done() },
                            onSetParent = { _, _, done -> done() },
                            onDetachParent = { _, done -> done() },
                            onSplitTask = { _, _, done -> done() },
                            onMergeTask = { _, _, done -> done() },
                            onDismissMutationFeedback = {},
                            onToggleDecisionItem = {},
                            onToggleDecisionGroup = {},
                            onSubmitDecisionBatch = { _, _ -> },
                            onQuickDecisionOption = { _, _ -> },
                            onDismissDecisionReceipt = {},
                            onToggleKr = { id ->
                                uiState = uiState.copy(
                                    okr = uiState.okr.copy(
                                        expandedKrIds = uiState.okr.expandedKrIds + id,
                                    ),
                                )
                            },
                            onLoadMoreNotes = {},
                            onLoadMorePoints = {},
                        )
                        InWindowLayerHost(layers)
                    }
                }
            }
        }

        // The board resolves t_epic from its live projection rather than OKR-cached titles.
        rule.onNodeWithTag("task-workspace-okr-kr-kr_startup").performClick()
        rule.waitForIdle()
        rule.onNode(
            hasText("Android Task Workspace module") and
                hasAnyAncestor(hasTestTag("task-workspace-okr-panel")),
        ).assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-task-t_epic").performClick()
        assertEquals(listOf("t_epic"), opened)
        // The all-directions overview is absent while a direction is selected.
        rule.onNodeWithTag("task-workspace-okr-overview").assertDoesNotExist()

        selectedDirection = null
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h2400dp-xhdpi")
    @Test
    fun okrLinkedTaskIgnoresAccumulatedSummaryWithoutActiveSnapshot() {
        val ensureCalls = mutableListOf<List<String>>()
        var uiState by mutableStateOf(
            sampleState().copy(
                selectedDirectionId = "dir_mobile",
                // The accumulated board cache still carries the title, but this round's active
                // task page no longer includes the linked task.
                activeTaskSummaries = emptyMap(),
                okr = sampleOkrUiState(expanded = setOf("kr_startup")),
            ),
        )
        rule.setContent {
            val layers = remember { InWindowLayers() }
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalInWindowLayers provides layers) {
                    Box(
                        Modifier
                            .testTag("shot")
                            .width(360.dp)
                            .height(2400.dp)
                            .background(PersonaTheme.palette.background),
                    ) {
                        TaskWorkspaceContent(
                            state = uiState,
                            active = true,
                            onBack = {},
                            onRefresh = {},
                            onSelectTab = {},
                            onSelectGrouping = {},
                            onUpdateSearch = {},
                            onSelectDirection = {},
                            onToggleRepository = {},
                            onSetStaleOnly = {},
                            onClearFilters = {},
                            onToggleHistory = {},
                            onSelectHistoryStatus = {},
                            onLoadMoreHistory = {},
                            onRetryHistory = {},
                            onOpenTask = {},
                            onLoadHierarchy = {},
                            onReorganizeTask = { _, _, _, done -> done() },
                            onSetParent = { _, _, done -> done() },
                            onDetachParent = { _, done -> done() },
                            onSplitTask = { _, _, done -> done() },
                            onMergeTask = { _, _, done -> done() },
                            onDismissMutationFeedback = {},
                            onToggleDecisionItem = {},
                            onToggleDecisionGroup = {},
                            onSubmitDecisionBatch = { _, _ -> },
                            onQuickDecisionOption = { _, _ -> },
                            onDismissDecisionReceipt = {},
                            onToggleKr = { id ->
                                uiState = uiState.copy(
                                    okr = uiState.okr.copy(
                                        expandedKrIds = uiState.okr.expandedKrIds + id,
                                    ),
                                )
                            },
                            onLoadMoreNotes = {},
                            onLoadMorePoints = {},
                            onEnsureLinkedTasks = { ids -> ensureCalls += ids },
                        )
                        InWindowLayerHost(layers)
                    }
                }
            }
        }

        rule.waitForIdle()
        assertTrue(ensureCalls.flatten().contains("t_epic"))
        // The stale accumulated title must not leak into the OKR zone; it renders the
        // non-interactive short-ID placeholder until a live detail arrives.
        rule.onNode(
            hasText("Android Task Workspace module") and
                hasAnyAncestor(hasTestTag("task-workspace-okr-panel")),
        ).assertDoesNotExist()
        rule.onNodeWithTag("task-workspace-okr-task-placeholder-t_epic").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-task-t_epic").assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1000dp-xhdpi")
    @Test
    fun okrInitialLoadErrorRendersCompactRetry() {
        var retries = 0
        rule.setContent {
            OkrShotHost(dark = false) {
                DirectionOkrBoardCard(
                    okr = DirectionOkrUiState(directionId = "dir_mobile", loadError = true),
                    resolveTask = { null },
                    onOpenTask = {},
                    onRefresh = { retries += 1 },
                    onToggleKr = {},
                    onLoadMoreNotes = {},
                    onLoadMorePoints = {},
                )
            }
        }

        rule.onNodeWithTag("task-workspace-okr-panel").assertIsDisplayed()
        rule.onNodeWithTag("task-workspace-okr-load-error").assertIsDisplayed()
        rule.onNodeWithText("Could not load OKR right now. Check your connection and try again.").assertIsDisplayed()
        rule.onNodeWithText("Retry").performClick()
        rule.waitForIdle()
        assertEquals(1, retries)
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1000dp-xhdpi")
    @Test
    fun notesLoadMoreDisabledWhileSnapshotRefreshing() {
        val state = sampleOkrUiState(expanded = setOf("kr_startup")).copy(refreshing = true)
        rule.setContent {
            OkrShotHost(dark = false) {
                DirectionOkrBoardCard(
                    okr = state,
                    resolveTask = { null },
                    onOpenTask = {},
                    onRefresh = {},
                    onToggleKr = {},
                    onLoadMoreNotes = {},
                    onLoadMorePoints = {},
                )
            }
        }

        rule.onNodeWithTag("task-workspace-okr-notes-load-more-kr_startup").assertIsNotEnabled()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h2400dp-xhdpi")
    @Test
    fun workspaceContentShowsOkrRetryCardForInitialLoadError() {
        var refreshCalls = 0
        val uiState = sampleState().copy(
            selectedDirectionId = "dir_mobile",
            okr = DirectionOkrUiState(directionId = "dir_mobile", loadError = true),
        )
        rule.setContent {
            val layers = remember { InWindowLayers() }
            PersonaTheme(darkTheme = false, reduceMotion = true) {
                CompositionLocalProvider(LocalInWindowLayers provides layers) {
                    Box(
                        Modifier
                            .testTag("shot")
                            .width(360.dp)
                            .height(2400.dp)
                            .background(PersonaTheme.palette.background),
                    ) {
                        TaskWorkspaceContent(
                            state = uiState,
                            active = true,
                            onBack = {},
                            onRefresh = {},
                            onSelectTab = {},
                            onSelectGrouping = {},
                            onUpdateSearch = {},
                            onSelectDirection = {},
                            onToggleRepository = {},
                            onSetStaleOnly = {},
                            onClearFilters = {},
                            onToggleHistory = {},
                            onSelectHistoryStatus = {},
                            onLoadMoreHistory = {},
                            onRetryHistory = {},
                            onOpenTask = {},
                            onLoadHierarchy = {},
                            onReorganizeTask = { _, _, _, done -> done() },
                            onSetParent = { _, _, done -> done() },
                            onDetachParent = { _, done -> done() },
                            onSplitTask = { _, _, done -> done() },
                            onMergeTask = { _, _, done -> done() },
                            onDismissMutationFeedback = {},
                            onToggleDecisionItem = {},
                            onToggleDecisionGroup = {},
                            onSubmitDecisionBatch = { _, _ -> },
                            onQuickDecisionOption = { _, _ -> },
                            onDismissDecisionReceipt = {},
                            onToggleKr = {},
                            onLoadMoreNotes = {},
                            onLoadMorePoints = {},
                            onRefreshOkr = { refreshCalls += 1 },
                            onEnsureLinkedTasks = {},
                        )
                        InWindowLayerHost(layers)
                    }
                }
            }
        }

        rule.onNodeWithTag("task-workspace-okr-panel").assertIsDisplayed()
        rule.onNode(
            hasText("Retry") and hasAnyAncestor(hasTestTag("task-workspace-okr-panel")),
        ).performClick()
        rule.waitForIdle()
        assertEquals(1, refreshCalls)
    }

    @Config(sdk = [35], qualifiers = "zh-rCN-w360dp-h2200dp-xhdpi")
    @Test
    fun captureChineseOkrBoardShot() {
        rule.setContent {
            OkrShotHost(dark = false) {
                DirectionOkrBoardCard(
                    okr = sampleOkrUiState(),
                    resolveTask = okrTaskResolver,
                    onOpenTask = {},
                    onRefresh = {},
                    onToggleKr = {},
                    onLoadMoreNotes = {},
                    onLoadMorePoints = {},
                )
            }
        }
        rule.waitForIdle()
        saveShot("okr-zh-direction-light.png")
    }

    @Config(sdk = [35], qualifiers = "ja-w360dp-h2200dp-xhdpi")
    @Test
    fun captureJapaneseOkrBoardShot() {
        rule.setContent {
            OkrShotHost(dark = false) {
                DirectionOkrBoardCard(
                    okr = sampleOkrUiState(),
                    resolveTask = okrTaskResolver,
                    onOpenTask = {},
                    onRefresh = {},
                    onToggleKr = {},
                    onLoadMoreNotes = {},
                    onLoadMorePoints = {},
                )
            }
        }
        rule.waitForIdle()
        saveShot("okr-ja-direction-light.png")
    }
}
