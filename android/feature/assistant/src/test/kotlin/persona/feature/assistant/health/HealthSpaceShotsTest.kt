package persona.feature.assistant.health

import android.content.res.Configuration
import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performScrollToIndex
import androidx.compose.ui.test.performScrollToNode
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.HealthTrendMetricKind
import persona.core.contracts.api.HealthTrendsAccessState
import persona.core.contracts.api.HealthTrendsSnapshot
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import java.io.File

/**
 * 360dp visual verification renders for Health space (`#4052`):
 * Glass / Brief / Board x Light / Dark, en / zh / ja, large fontScale, and offline/permission-required states.
 * Writes only to `-Dpersona.shots` (or build dir), never into git.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w360dp-h840dp-xhdpi")
class HealthSpaceShotsTest {

    @get:Rule
    val rule = createAndroidComposeRule<ComponentActivity>()

    private val out: File
        get() = File(System.getProperty("persona.shots") ?: "build/health-space-shots").also { it.mkdirs() }

    @Test
    fun render360dpStylesDarkLightLargeFontAndStates() {
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        var fontScale by mutableStateOf(1f)
        var state by mutableStateOf(syntheticPopulatedHealthState())
        var chats by mutableStateOf(syntheticHealthChats())
        var listState by mutableStateOf(LazyListState())

        rule.setContent {
            val base = LocalConfiguration.current
            val configuration = Configuration(base).apply {
                this.fontScale = fontScale
                uiMode = (uiMode and Configuration.UI_MODE_NIGHT_MASK.inv()) or
                    if (dark) Configuration.UI_MODE_NIGHT_YES else Configuration.UI_MODE_NIGHT_NO
            }
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
                CompositionLocalProvider(
                    LocalConfiguration provides configuration,
                    LocalDensity provides Density(LocalDensity.current.density, fontScale),
                ) {
                    Box(
                        Modifier
                            .testTag("shot")
                            .width(360.dp)
                            .height(840.dp)
                            .background(PersonaTheme.palette.background),
                    ) {
                        HealthSpaceContent(
                            state = state,
                            history = chats,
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
                            listState = listState,
                        )
                    }
                }
            }
        }

        // All 3 styles x Light / Dark at 360dp (top + scrolled reports/trends/memory).
        for (s in AppStyle.entries) {
            for (d in listOf(false, true)) {
                style = s
                dark = d
                fontScale = 1f
                state = syntheticPopulatedHealthState()
                chats = syntheticHealthChats()
                listState = LazyListState()
                rule.waitForIdle()
                val themeTag = if (d) "dark" else "light"
                capture("360dp-${s.name.lowercase()}-$themeTag-top")
                if (s == AppStyle.Glass) {
                    rule.onNodeWithTag("health-space-list").performScrollToNode(hasTestTag("health-trends-section"))
                    capture("360dp-glass-$themeTag-trends")
                    rule.onNodeWithTag("health-space-list").performScrollToNode(hasTestTag("health-reports-section"))
                    capture("360dp-glass-$themeTag-reports")
                    rule.onNodeWithTag("health-space-list").performScrollToNode(hasTestTag("health-memory-section"))
                    capture("360dp-glass-$themeTag-memory")
                }
            }
        }

        // Large fontScale (1.6x) at 360dp checking Today cards + Upload button readability.
        style = AppStyle.Glass
        dark = false
        fontScale = 1.6f
        state = syntheticPopulatedHealthState()
        chats = syntheticHealthChats()
        listState = LazyListState()
        rule.waitForIdle()
        capture("360dp-large-font-top")
        rule.onNodeWithTag("health-space-list").performScrollToNode(hasTestTag("health-reports-section"))
        capture("360dp-large-font-reports")

        // Offline + Permission Required + Empty states at 360dp.
        fontScale = 1f
        dark = true
        style = AppStyle.Brief
        chats = emptyList()
        state = HealthSpaceState(
            offline = true,
            itemsFeatureEnabled = true,
            intakeFeatureEnabled = true,
            reports = emptyList(),
            memory = emptyList(),
            trends = HealthTrendsSnapshot(
                access = HealthTrendsAccessState.PERMISSION_REQUIRED,
                days = 7,
                missingMetrics = listOf(HealthTrendMetricKind.STEPS, HealthTrendMetricKind.HEART_RATE),
            ),
        )
        listState = LazyListState()
        rule.waitForIdle()
        capture("360dp-offline-permission-top")
        rule.onNodeWithTag("health-space-list").performScrollToNode(hasTestTag("health-trends-section"))
        capture("360dp-offline-permission-trends")
    }

    @Test
    @Config(sdk = [35], qualifiers = "zh-w360dp-h840dp-xhdpi")
    fun render360dpChinese() = renderLocaleShot("zh")

    @Test
    @Config(sdk = [35], qualifiers = "ja-w360dp-h840dp-xhdpi")
    fun render360dpJapanese() = renderLocaleShot("ja")

    private fun renderLocaleShot(localeTag: String) {
        val listState = LazyListState()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(
                    Modifier
                        .testTag("shot")
                        .width(360.dp)
                        .height(840.dp)
                        .background(PersonaTheme.palette.background),
                ) {
                    HealthSpaceContent(
                        state = syntheticPopulatedHealthState(),
                        history = syntheticHealthChats(),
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
                        listState = listState,
                    )
                }
            }
        }
        rule.waitForIdle()
        capture("360dp-$localeTag-top")
        rule.onNodeWithTag("health-space-list").performScrollToNode(hasTestTag("health-reports-section"))
        capture("360dp-$localeTag-reports")
    }

    /** The delete-failure dialogs (report confirmation, memory detail) at 360dp, light and dark. */
    @Test
    fun render360dpDeleteFailureDialogs() = renderDeleteFailureDialogs("en")

    @Test
    @Config(sdk = [35], qualifiers = "ja-w360dp-h840dp-xhdpi")
    fun render360dpDeleteFailureDialogsJapanese() = renderDeleteFailureDialogs("ja")

    @Test
    @Config(sdk = [35], qualifiers = "zh-w360dp-h840dp-xhdpi")
    fun render360dpDeleteFailureDialogsChinese() = renderDeleteFailureDialogs("zh")

    private fun renderDeleteFailureDialogs(localeTag: String) {
        var dark by mutableStateOf(false)
        var state by mutableStateOf(syntheticReportDeleteFailedState())
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.testTag("delete-failure-page").width(360.dp).height(840.dp).background(PersonaTheme.palette.background)) {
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
        }
        for (isDark in listOf(false, true)) {
            dark = isDark
            val mode = if (isDark) "dark" else "light"
            state = syntheticReportDeleteFailedState()
            captureDialog("360dp-$localeTag-report-delete-failed-$mode")
            state = syntheticMemoryDeleteFailedState()
            captureDialog("360dp-$localeTag-memory-delete-failed-$mode")
            // The notice when the Health list moved to another computer while a picked report was being read.
            state = syntheticPopulatedHealthState().copy(
                feedback = HealthFeedback(tone = HealthFeedbackTone.Info, kind = HealthFeedbackKind.REPORT_TARGET_MOVED),
            )
            rule.waitForIdle()
            val page = rule.onNodeWithTag("delete-failure-page").captureToImage().asAndroidBitmap()
            File(out, "360dp-$localeTag-report-target-moved-$mode.png").outputStream().use {
                page.compress(Bitmap.CompressFormat.PNG, 100, it)
            }
            // First reads of reports and memory still on their way: loading, not an empty list.
            state = syntheticPopulatedHealthState().copy(reports = null, reportsLoading = true, memory = null, memoryLoading = true)
            for (section in listOf("reports", "memory")) {
                rule.waitForIdle()
                rule.onNodeWithTag("health-space-list").performScrollToNode(hasTestTag("health-$section-loading"))
                rule.waitForIdle()
                val loading = rule.onNodeWithTag("delete-failure-page").captureToImage().asAndroidBitmap()
                File(out, "360dp-$localeTag-$section-first-load-$mode.png").outputStream().use {
                    loading.compress(Bitmap.CompressFormat.PNG, 100, it)
                }
            }
            rule.onNodeWithTag("health-space-list").performScrollToIndex(0)
        }
    }

    private fun captureDialog(name: String) {
        rule.waitForIdle()
        val bitmap = rule.onNode(isDialog()).captureToImage().asAndroidBitmap()
        File(out, "$name.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }

    private fun capture(name: String) {
        rule.waitForIdle()
        val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
        File(out, "$name.png").outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }
}
