package persona.feature.assistant.health

import android.content.res.Configuration
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToNode
import androidx.compose.ui.test.performTextReplacement
import androidx.compose.ui.unit.Density
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Session
import persona.core.contracts.api.AssistantSpace
import persona.core.contracts.api.HealthCatalogItem
import persona.core.contracts.api.HealthDeviceWorkout
import persona.core.contracts.api.HealthIntakeKind
import persona.core.contracts.api.HealthIntakeKindSummary
import persona.core.contracts.api.HealthIntakeSnapshot
import persona.core.contracts.api.HealthItemId
import persona.core.contracts.api.HealthItemSource
import persona.core.contracts.api.HealthItemsState
import persona.core.contracts.api.HealthMemoryEntry
import persona.core.contracts.api.HealthReport
import persona.core.contracts.api.HealthReportStatus
import persona.core.contracts.api.HealthTrendMetricKind
import persona.core.contracts.api.HealthTrendPoint
import persona.core.contracts.api.HealthTrendSeries
import persona.core.contracts.api.HealthTrendsAccessState
import persona.core.contracts.api.HealthTrendsSnapshot
import persona.core.contracts.api.HealthWorkoutActivity
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
class HealthSpaceUiTest {

    @get:Rule
    val rule = createAndroidComposeRule<ComponentActivity>()

    @Test
    fun populatedSpaceRendersAllSectionsAndUploadButtonAtLargeFontScale() {
        var uploadClicked = false
        var waterClicked = false
        val state = syntheticPopulatedHealthState()

        rule.setContent {
            val base = LocalConfiguration.current
            val largeConfig = Configuration(base).apply { fontScale = 1.6f }
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                CompositionLocalProvider(
                    LocalConfiguration provides largeConfig,
                    LocalDensity provides Density(LocalDensity.current.density, 1.6f),
                ) {
                    HealthSpaceContent(
                        state = state,
                        history = syntheticHealthChats(),
                        showFullSpace = true,
                        contentPadding = PaddingValues(),
                        onOpenChat = {},
                        onCopyChat = {},
                        onQuickPrompt = {},
                        onRefresh = {},
                        onDrankWater = { waterClicked = true },
                        onOpenCustomIntake = {},
                        onDismissCustomIntake = {},
                        onSubmitCustomIntake = { _, _, _ -> },
                        onUndoIntake = {},
                        onRetryIntake = {},
                        onDismissFeedback = {},
                        onOpenItemsEditor = {},
                        onToggleItemRow = { _, _ -> },
                        onMoveItemRow = { _, _ -> },
                        onSaveItems = {},
                        onDismissItemsEditor = {},
                        onUploadReport = { uploadClicked = true },
                        onOpenReport = {},
                        onDeleteOpenReport = {},
                        onDismissReport = {},
                        onSubmitWorkout = {},
                        onSelectTrendDays = {},
                        onRequestPermissions = {},
                        onOpenHealthConnectInstall = {},
                        onOpenMemory = {},
                        onDeleteOpenMemory = {},
                        onDismissMemory = {},
                    )
                }
            }
        }

        rule.onNodeWithTag("health-today-water").assertIsDisplayed()
        rule.onNodeWithTag("health-water-drank").performClick()
        assertTrue(waterClicked)

        rule.onNodeWithTag("health-space-list").performScrollToNode(hasTestTag("health-reports-section"))
        rule.onNodeWithTag("health-upload-report-button").assertIsDisplayed().performClick()
        assertTrue(uploadClicked)

        rule.onNodeWithTag("health-space-list").performScrollToNode(hasTestTag("health-memory-section"))
        rule.onNodeWithTag("health-memory-section").assertIsDisplayed()
    }

    @Test
    fun offlineAndPermissionRequiredStatesRenderClearNoticesAndGrantAction() {
        var grantClicked = false
        val state = HealthSpaceState(
            offline = true,
            itemsFeatureEnabled = true,
            intakeFeatureEnabled = true,
            reports = emptyList(),
            memory = emptyList(),
            trends = HealthTrendsSnapshot(
                access = HealthTrendsAccessState.PERMISSION_REQUIRED,
                days = 7,
                missingMetrics = listOf(HealthTrendMetricKind.STEPS, HealthTrendMetricKind.SLEEP),
            ),
        )

        rule.setContent {
            PersonaTheme(darkTheme = true, reduceMotion = true, style = AppStyle.Brief) {
                HealthSpaceContent(
                    state = state,
                    history = emptyList(),
                    showFullSpace = true,
                    contentPadding = PaddingValues(),
                    onOpenChat = {},
                    onCopyChat = {},
                    onQuickPrompt = {},
                    onRefresh = {},
                    onDrankWater = {},
                    onOpenCustomIntake = {},
                    onDismissCustomIntake = {},
                    onSubmitCustomIntake = { _, _, _ -> },
                    onUndoIntake = {},
                    onRetryIntake = {},
                    onDismissFeedback = {},
                    onOpenItemsEditor = {},
                    onToggleItemRow = { _, _ -> },
                    onMoveItemRow = { _, _ -> },
                    onSaveItems = {},
                    onDismissItemsEditor = {},
                    onUploadReport = {},
                    onOpenReport = {},
                    onDeleteOpenReport = {},
                    onDismissReport = {},
                    onSubmitWorkout = {},
                    onSelectTrendDays = {},
                    onRequestPermissions = { grantClicked = true },
                    onOpenHealthConnectInstall = {},
                    onOpenMemory = {},
                    onDeleteOpenMemory = {},
                    onDismissMemory = {},
                )
            }
        }

        rule.onNodeWithTag("health-offline-notice").assertIsDisplayed()
        rule.onNodeWithTag("health-space-list").performScrollToNode(hasTestTag("health-trends-section"))
        rule.onNodeWithTag("health-trends-allow-button").assertIsDisplayed().performClick()
        assertTrue(grantClicked)
    }

    @Test
    fun itemsEditorConflictBannerRendersInSheet() {
        val state = syntheticPopulatedHealthState().copy(
            editingItems = true,
            editorConflict = true,
            editorRows = listOf(
                HealthItemsEditorRow(HealthItemId.parse("water"), enabled = true),
                HealthItemsEditorRow(HealthItemId.parse("protein"), enabled = true),
            ),
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Board) {
                HealthSpaceContent(
                    state = state,
                    history = emptyList(),
                    showFullSpace = true,
                    contentPadding = PaddingValues(),
                    onOpenChat = {},
                    onCopyChat = {},
                    onQuickPrompt = {},
                    onRefresh = {},
                    onDrankWater = {},
                    onOpenCustomIntake = {},
                    onDismissCustomIntake = {},
                    onSubmitCustomIntake = { _, _, _ -> },
                    onUndoIntake = {},
                    onRetryIntake = {},
                    onDismissFeedback = {},
                    onOpenItemsEditor = {},
                    onToggleItemRow = { _, _ -> },
                    onMoveItemRow = { _, _ -> },
                    onSaveItems = {},
                    onDismissItemsEditor = {},
                    onUploadReport = {},
                    onOpenReport = {},
                    onDeleteOpenReport = {},
                    onDismissReport = {},
                    onSubmitWorkout = {},
                    onSelectTrendDays = {},
                    onRequestPermissions = {},
                    onOpenHealthConnectInstall = {},
                    onOpenMemory = {},
                    onDeleteOpenMemory = {},
                    onDismissMemory = {},
                )
            }
        }
        rule.onNodeWithTag("health-items-conflict").assertIsDisplayed()
        rule.onNodeWithText("Save").assertIsDisplayed()
    }

    @Test
    fun reportLoadingUsesDedicatedLoadingCopyAndTrendsFollowsItemsToggleAndReadFailureShowsNotice() {
        val hiddenTrendsState = syntheticPopulatedHealthState().copy(
            itemsState = HealthItemsState(
                catalog = listOf(
                    HealthCatalogItem(HealthItemId.parse("water"), HealthItemSource.PERSONA),
                    HealthCatalogItem(HealthItemId.parse("protein"), HealthItemSource.PERSONA),
                    HealthCatalogItem(HealthItemId.parse("trends"), HealthItemSource.APPLE_HEALTH),
                ),
                items = listOf(HealthItemId.parse("water"), HealthItemId.parse("protein")),
                revision = 4L,
                saved = true,
            ),
            openReport = HealthReport(
                name = "2026-annual-checkup.pdf",
                title = "2026 Annual Physical",
                path = "reports/2026-annual-checkup.pdf",
                recordPath = "records/2026-annual-checkup.md",
                status = HealthReportStatus.RECORDED,
            ),
            openReportLoading = true,
            feedback = HealthFeedback(
                tone = HealthFeedbackTone.Error,
                kind = HealthFeedbackKind.REPORT_READ_FAILED,
            ),
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                HealthSpaceContent(
                    state = hiddenTrendsState,
                    history = emptyList(),
                    showFullSpace = true,
                    contentPadding = PaddingValues(),
                    onOpenChat = {},
                    onCopyChat = {},
                    onQuickPrompt = {},
                    onRefresh = {},
                    onDrankWater = {},
                    onOpenCustomIntake = {},
                    onDismissCustomIntake = {},
                    onSubmitCustomIntake = { _, _, _ -> },
                    onUndoIntake = {},
                    onRetryIntake = {},
                    onDismissFeedback = {},
                    onOpenItemsEditor = {},
                    onToggleItemRow = { _, _ -> },
                    onMoveItemRow = { _, _ -> },
                    onSaveItems = {},
                    onDismissItemsEditor = {},
                    onUploadReport = {},
                    onOpenReport = {},
                    onDeleteOpenReport = {},
                    onDismissReport = {},
                    onSubmitWorkout = {},
                    onSelectTrendDays = {},
                    onRequestPermissions = {},
                    onOpenHealthConnectInstall = {},
                    onOpenMemory = {},
                    onDeleteOpenMemory = {},
                    onDismissMemory = {},
                )
            }
        }
        // Dedicated report-loading copy (never "Uploading…"), Trends hidden when toggled off, read failure banner visible.
        rule.onNodeWithText("Loading report…").assertIsDisplayed()
        rule.onNodeWithTag("health-trends-section").assertDoesNotExist()
        rule.onNodeWithText("Couldn't read the selected file.").assertExists()
    }

    @Test
    fun customProteinDialogBlocksOver4096ByteMultibyteNoteAndStripsNul() {
        var submittedNote: String? = null
        val dialogState = syntheticPopulatedHealthState().copy(customIntakeKind = HealthIntakeKind.PROTEIN)
        rule.setContent {
            val layers = androidx.compose.runtime.remember { persona.core.designsystem.InWindowLayers() }
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                CompositionLocalProvider(persona.core.designsystem.LocalInWindowLayers provides layers) {
                    androidx.compose.foundation.layout.Box {
                        HealthSpaceContent(
                            state = dialogState,
                            history = emptyList(),
                            showFullSpace = true,
                            contentPadding = PaddingValues(),
                            onOpenChat = {},
                            onCopyChat = {},
                            onQuickPrompt = {},
                            onRefresh = {},
                            onDrankWater = {},
                            onOpenCustomIntake = {},
                            onDismissCustomIntake = {},
                            onSubmitCustomIntake = { _, _, note -> submittedNote = note },
                            onUndoIntake = {},
                            onRetryIntake = {},
                            onDismissFeedback = {},
                            onOpenItemsEditor = {},
                            onToggleItemRow = { _, _ -> },
                            onMoveItemRow = { _, _ -> },
                            onSaveItems = {},
                            onDismissItemsEditor = {},
                            onUploadReport = {},
                            onOpenReport = {},
                            onDeleteOpenReport = {},
                            onDismissReport = {},
                            onSubmitWorkout = {},
                            onSelectTrendDays = {},
                            onRequestPermissions = {},
                            onOpenHealthConnectInstall = {},
                            onOpenMemory = {},
                            onDeleteOpenMemory = {},
                            onDismissMemory = {},
                        )
                        persona.core.designsystem.InWindowLayerHost(layers)
                    }
                }
            }
        }
        fun field(tag: String) =
            rule.onNode(hasSetTextAction() and hasAnyAncestor(hasTestTag(tag)), useUnmergedTree = true)

        field("health-intake-amount-input").performTextReplacement("30")
        // 1366 Chinese characters = 4098 UTF-8 bytes -> shows error and disables Confirm.
        field("health-intake-note-input").performTextReplacement("蛋".repeat(1366))
        rule.onNodeWithText("Note is too long (maximum 4,096 bytes).").assertIsDisplayed()
        rule.onNodeWithText("Log").assertIsNotEnabled()

        // Valid note containing a NUL character has NUL stripped and submits cleanly.
        field("health-intake-note-input").performTextReplacement("chicken\u0000salad")
        rule.onNodeWithText("Log").performClick()
        org.junit.Assert.assertEquals("chickensalad", submittedNote)
    }

    @Test
    fun aFailedReportDeleteShowsItsReasonInTheConfirmationWithRetryAndCancel() {
        var deletes = 0
        setDialogContent(
            syntheticReportDeleteFailedState(),
            onDeleteReport = { deletes += 1 },
        )
        rule.onNode(hasText("Couldn't delete this report: The computer is offline.") and hasAnyAncestor(isDialog()))
            .assertIsDisplayed()
        rule.onNodeWithTag("health-report-delete-error", useUnmergedTree = true).assertIsDisplayed()
        // Not loading any more: retry and cancel are both offered.
        rule.onNode(hasText("Cancel") and hasAnyAncestor(isDialog())).assertIsDisplayed()
        rule.onNode(hasText("Delete permanently") and hasAnyAncestor(isDialog())).performClick()
        org.junit.Assert.assertEquals(1, deletes)
    }

    @Test
    fun aFailedMemoryDeleteShowsItsReasonInsideTheMemoryDialogWithRetry() {
        var deletes = 0
        setDialogContent(
            syntheticMemoryDeleteFailedState(),
            onDeleteMemory = { deletes += 1 },
        )
        rule.onNode(hasText("Couldn't delete memory: The request timed out.") and hasAnyAncestor(isDialog()))
            .assertIsDisplayed()
        rule.onNodeWithTag("health-memory-delete-error", useUnmergedTree = true).assertIsDisplayed()
        // Not loading any more: retry and cancel are both offered.
        rule.onNode(hasText("Cancel") and hasAnyAncestor(isDialog())).assertIsDisplayed()
        rule.onNode(hasText("Delete permanently") and hasAnyAncestor(isDialog())).performClick()
        org.junit.Assert.assertEquals(1, deletes)
    }

    @Test
    fun deletingAMemoryAsksFirstWithADestructiveConfirmAndCancel() {
        var deletes = 0
        setDialogContent(
            syntheticMemoryDeleteFailedState().copy(memoryDeleteError = null),
            onDeleteMemory = { deletes += 1 },
        )
        // The note itself: Delete memory only asks.
        rule.onNode(hasText("Delete memory") and hasAnyAncestor(isDialog())).performClick()
        org.junit.Assert.assertEquals(0, deletes)
        rule.onNode(
            hasText("This permanently removes the note from your health memory. Your assistant won't use it in future health chats.") and
                hasAnyAncestor(isDialog()),
        ).assertIsDisplayed()
        // Cancel goes back to the note without deleting.
        rule.onNode(hasText("Cancel") and hasAnyAncestor(isDialog())).performClick()
        org.junit.Assert.assertEquals(0, deletes)
        rule.onNode(hasText("Drink steadily through the morning and add a glass after training.") and hasAnyAncestor(isDialog()))
            .assertIsDisplayed()
        // Confirmed, it deletes once.
        rule.onNode(hasText("Delete memory") and hasAnyAncestor(isDialog())).performClick()
        rule.onNode(hasText("Delete permanently") and hasAnyAncestor(isDialog())).performClick()
        org.junit.Assert.assertEquals(1, deletes)
    }

    @Test
    fun firstReportAndMemoryReadsShowLoadingNotAnEmptyList() {
        setDialogContent(
            syntheticPopulatedHealthState().copy(reports = null, reportsLoading = true, memory = null, memoryLoading = true),
        )
        rule.onNodeWithTag("health-space-list").performScrollToNode(hasTestTag("health-reports-loading"))
        rule.onNodeWithTag("health-reports-loading").assertIsDisplayed()
        rule.onAllNodesWithText("No checkup reports yet", substring = true).assertCountEquals(0)
        rule.onNodeWithTag("health-space-list").performScrollToNode(hasTestTag("health-memory-loading"))
        rule.onNodeWithTag("health-memory-loading").assertIsDisplayed()
        rule.onAllNodes(hasText(EMPTY_MEMORY)).assertCountEquals(0)
    }

    @Test
    fun aSettledEmptyReadStillSaysThereIsNothingYet() {
        setDialogContent(
            syntheticPopulatedHealthState().copy(reports = emptyList(), reportsLoading = false, memory = emptyList(), memoryLoading = false),
        )
        rule.onNodeWithTag("health-space-list").performScrollToNode(hasText(EMPTY_MEMORY))
        rule.onAllNodes(hasTestTag("health-memory-loading")).assertCountEquals(0)
        rule.onAllNodes(hasTestTag("health-reports-loading")).assertCountEquals(0)
    }

    private fun setDialogContent(
        state: HealthSpaceState,
        onDeleteReport: () -> Unit = {},
        onDeleteMemory: () -> Unit = {},
    ) {
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                HealthSpaceContent(
                    state = state,
                    history = emptyList(),
                    showFullSpace = true,
                    contentPadding = PaddingValues(),
                    onOpenChat = {},
                    onCopyChat = {},
                    onQuickPrompt = {},
                    onRefresh = {},
                    onDrankWater = {},
                    onOpenCustomIntake = {},
                    onDismissCustomIntake = {},
                    onSubmitCustomIntake = { _, _, _ -> },
                    onUndoIntake = {},
                    onRetryIntake = {},
                    onDismissFeedback = {},
                    onOpenItemsEditor = {},
                    onToggleItemRow = { _, _ -> },
                    onMoveItemRow = { _, _ -> },
                    onSaveItems = {},
                    onDismissItemsEditor = {},
                    onUploadReport = {},
                    onOpenReport = {},
                    onDeleteOpenReport = onDeleteReport,
                    onDismissReport = {},
                    onSubmitWorkout = {},
                    onSelectTrendDays = {},
                    onRequestPermissions = {},
                    onOpenHealthConnectInstall = {},
                    onOpenMemory = {},
                    onDeleteOpenMemory = onDeleteMemory,
                    onDismissMemory = {},
                )
            }
        }
    }
}

private const val EMPTY_MEMORY =
    "No saved health memory yet. Allergies, medications and long-term goals remembered in Health chats appear here."

/** An open report whose permanent delete just failed (the node was offline). */
internal fun syntheticReportDeleteFailedState(): HealthSpaceState = syntheticPopulatedHealthState().copy(
    openReport = HealthReport(
        name = "2026-annual-checkup.pdf",
        title = "2026 Annual Physical",
        path = "reports/2026-annual-checkup.pdf",
        recordPath = "records/2026-annual-checkup.md",
        status = HealthReportStatus.RECORDED,
    ),
    openReportRecord = "# 2026 Annual Physical\nAll markers normal.",
    reportDeleteError = "The computer is offline.",
)

/** An open memory whose delete just failed. */
internal fun syntheticMemoryDeleteFailedState(): HealthSpaceState = syntheticPopulatedHealthState().copy(
    openMemory = HealthMemoryEntry(
        name = "hydration.md",
        title = "Hydration target",
        detail = "Aim for 2.2 L daily",
        body = "Drink steadily through the morning and add a glass after training.",
    ),
    memoryDeleteError = "The request timed out.",
)

internal fun syntheticHealthChats(): List<Session> = listOf(
    Session(
        machineId = "mac-demo",
        sessionId = "health-1",
        title = "Annual checkup lipid panel review",
        updatedAt = "2026-12-15T08:30:00Z",
        assistant = true,
        space = AssistantSpace.HEALTH,
    ),
    Session(
        machineId = "mac-demo",
        sessionId = "health-2",
        title = "Half-marathon pacing and recovery",
        updatedAt = "2026-12-12T18:10:00Z",
        assistant = true,
        space = AssistantSpace.HEALTH,
    ),
)

internal fun syntheticPopulatedHealthState(): HealthSpaceState = HealthSpaceState(
    scope = HealthSpaceScope(hubId = "hub-demo", defaultManagerId = "assistant"),
    machineId = "mac-demo",
    itemsFeatureEnabled = true,
    intakeFeatureEnabled = true,
    itemsState = HealthItemsState(
        catalog = listOf(
            HealthCatalogItem(HealthItemId.parse("water"), HealthItemSource.PERSONA),
            HealthCatalogItem(HealthItemId.parse("protein"), HealthItemSource.PERSONA),
            HealthCatalogItem(HealthItemId.parse("trends"), HealthItemSource.APPLE_HEALTH),
        ),
        items = listOf(
            HealthItemId.parse("water"),
            HealthItemId.parse("protein"),
            HealthItemId.parse("trends"),
        ),
        revision = 3L,
        saved = true,
    ),
    intake = HealthIntakeSnapshot(
        items = listOf(HealthItemId.parse("water"), HealthItemId.parse("protein")),
        water = HealthIntakeKindSummary(today = 1250.0, goal = 2000),
        protein = HealthIntakeKindSummary(today = 62.0, goal = 90),
    ),
    trends = HealthTrendsSnapshot(
        access = HealthTrendsAccessState.AVAILABLE,
        days = 7,
        series = listOf(
            HealthTrendSeries(
                kind = HealthTrendMetricKind.STEPS,
                points = listOf(
                    HealthTrendPoint("2026-12-10", 7200.0),
                    HealthTrendPoint("2026-12-11", 8900.0),
                    HealthTrendPoint("2026-12-12", 10400.0),
                    HealthTrendPoint("2026-12-13", 6800.0),
                    HealthTrendPoint("2026-12-14", 9450.0),
                    HealthTrendPoint("2026-12-15", 8320.0),
                ),
                latestValue = 8320.0,
                averageValue = 8512.0,
            ),
            HealthTrendSeries(
                kind = HealthTrendMetricKind.SLEEP,
                points = listOf(
                    HealthTrendPoint("2026-12-10", 7.1),
                    HealthTrendPoint("2026-12-11", 7.6),
                    HealthTrendPoint("2026-12-12", 6.8),
                    HealthTrendPoint("2026-12-13", 8.2),
                    HealthTrendPoint("2026-12-14", 7.5),
                    HealthTrendPoint("2026-12-15", 7.8),
                ),
                latestValue = 7.8,
                averageValue = 7.5,
            ),
        ),
        workouts = listOf(
            HealthDeviceWorkout(
                id = "w-demo-1",
                title = "Morning tempo run",
                activity = HealthWorkoutActivity.RUNNING,
                source = "health_connect",
                start = "2026-12-15T06:30:00Z",
                end = "2026-12-15T07:06:00Z",
                durationSeconds = 2160.0,
                distanceMeters = 5400.0,
                energyKcal = 342.0,
            ),
        ),
    ),
    reports = listOf(
        HealthReport(
            name = "2026-annual-checkup.pdf",
            title = "2026 Annual Physical",
            path = "reports/2026-annual-checkup.pdf",
            recordPath = "records/2026-annual-checkup.md",
            size = 420_000L,
            modifiedAt = "2026-12-02T09:00:00Z",
            status = HealthReportStatus.RECORDED,
        ),
        HealthReport(
            name = "2026-11-lab-panel.png",
            title = "November Blood Panel",
            path = "reports/2026-11-lab-panel.png",
            recordPath = null,
            size = 215_000L,
            modifiedAt = "2026-11-18T11:30:00Z",
            status = HealthReportStatus.UNRECORDED,
        ),
    ),
    memory = listOf(
        HealthMemoryEntry(
            name = "hydration-target.md",
            title = "Daily hydration & protein targets",
            detail = "2000 ml water and 90 g protein on training days",
            body = "Target 2000 ml water and 90 g protein on running days.",
            updatedAt = "2026-12-14T10:00:00Z",
        ),
        HealthMemoryEntry(
            name = "knee-note.md",
            title = "Training load recovery note",
            detail = "Keep easy runs below 150 bpm after long intervals",
            body = "Keep easy runs below 150 bpm after interval sessions.",
            updatedAt = "2026-12-10T08:00:00Z",
        ),
    ),
)
