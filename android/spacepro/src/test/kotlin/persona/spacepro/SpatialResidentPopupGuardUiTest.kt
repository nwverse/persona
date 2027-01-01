package persona.spacepro

import android.content.ComponentName
import android.content.Context
import android.graphics.Bitmap
import android.graphics.Canvas
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.ProvidableCompositionLocal
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithText
import com.pico.spatial.ui.design.ColorScheme
import com.pico.spatial.ui.design.LocalContentColor
import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionField
import persona.core.contracts.MessagePreview
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerEntry
import persona.core.domain.answer.OutboundChannels
import persona.spacepro.headset.HeadsetAppTarget
import persona.spacepro.headset.HeadsetLocalActionBackend
import persona.spacepro.headset.HeadsetLocalActionRegistry
import persona.spacepro.headset.HeadsetMediaAction
import persona.spacepro.headset.HeadsetScreenshot
import persona.spacepro.headset.HeadsetSettingsSection
import persona.spacepro.headset.HeadsetStatusSnapshot
import persona.spacepro.headset.HeadsetToolSwitches
import persona.spacepro.state.SpatialResidentAssistantCoordinator
import persona.spacepro.state.SpatialResidentDevice
import persona.spacepro.state.SpatialResidentHost
import persona.spacepro.state.SpatialResidentPrefs
import persona.spacepro.state.SpatialResidentWindows
import persona.spacepro.state.SpatialTypographyScale
import persona.spacepro.state.SpatialUiState
import persona.spacepro.ui.LocalSpatialPalette
import persona.spacepro.ui.LocalSpatialReduceMotion
import persona.spacepro.ui.LocalSpatialTypographyScale
import persona.spacepro.ui.PopupCardWindow
import persona.spacepro.ui.PopupDecision
import persona.spacepro.ui.PopupItem
import persona.spacepro.ui.SpatialPalettes

/**
 * Resident popup window UI guard (An1): the headset card never draws an Approve/Deny button for outward, truncated,
 * review-required, blank-editable or bodyless cards, while ordinary permission cards keep pinch approval.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w420dp-h700dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpatialResidentPopupGuardUiTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    @Suppress("UNCHECKED_CAST")
    private val picoColorSchemeLocal: ProvidableCompositionLocal<ColorScheme> by lazy {
        Class.forName("com.pico.spatial.ui.design.ColorSchemeKt")
            .getMethod("getLocalColorScheme")
            .invoke(null) as ProvidableCompositionLocal<ColorScheme>
    }

    private class Backend : HeadsetLocalActionBackend {
        override suspend fun readStatus() = HeadsetStatusSnapshot(batteryPercent = 80)
        override suspend fun setMediaVolume(percent: Int) = Unit
        override suspend fun readMediaVolume(): Int? = 20
        override suspend fun setBrightness(percent: Int) = Unit
        override suspend fun readBrightness(): Int? = null
        override suspend fun launchApp(target: HeadsetAppTarget) = Unit
        override suspend fun readForegroundApp(): HeadsetAppTarget? = null
        override suspend fun launchStreaming() = Unit
        override suspend fun readStreamingActive(): Boolean? = null
        override suspend fun mediaControl(action: HeadsetMediaAction) = Unit
        override suspend fun readPlaybackState(): String? = null
        override suspend fun startTimer(durationSeconds: Long, label: String?): String? = null
        override suspend fun readActiveTimerEndsAtMs(): Long? = null
        override suspend fun readLatestScreenshot(): HeadsetScreenshot? = null
        override suspend fun openSettings(section: HeadsetSettingsSection) = Unit
        override suspend fun readOpenSettingsSection(): HeadsetSettingsSection? = null
    }

    private class Prefs : SpatialResidentPrefs {
        private var anchor = true
        private var bootStart = false
        private var tools = HeadsetToolSwitches()
        override fun anchorEnabled() = anchor
        override fun setAnchorEnabled(enabled: Boolean) { anchor = enabled }
        override fun bootStartEnabled() = bootStart
        override fun setBootStartEnabled(enabled: Boolean) { bootStart = enabled }
        override fun toolSwitches() = tools
        override fun setToolSwitches(switches: HeadsetToolSwitches) { tools = switches }
    }

    private class Host : SpatialResidentHost {
        override fun hubGen() = 7L
        override fun startVoice(context: Context, handsFreeAutoStop: Boolean) = false
        override fun stopVoiceAndSend() = Unit
        override fun cancelVoice() = Unit
        override fun dispatchPrompt(text: String, hubGen: Long?): Boolean = false
        override fun resolve(interaction: Interaction, action: AnswerAction, hubGen: Long, spoken: Boolean, entry: AnswerEntry) = Unit
        override suspend fun fetchPending(hubGen: Long): List<Interaction>? = null
        override fun reconnectHub() = Unit
        override fun openOverview(context: Context) = Unit
        override fun openPendingWork(context: Context, item: PopupItem?) = Unit
    }

    private class Windows : SpatialResidentWindows {
        override fun openAnchor(context: Context) = true
        override fun closeAnchor(context: Context) = Unit
        override fun openCard(context: Context, item: PopupItem) = true
        override fun closeCard(context: Context) = Unit
        override fun openCommandBar(context: Context) = true
        override fun closeCommandBar(context: Context) = Unit
    }

    private val scopes = CopyOnWriteArrayList<CoroutineScope>()

    private fun residentShowing(card: Interaction): SpatialResidentAssistantCoordinator {
        val app = RuntimeEnvironment.getApplication()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        scopes += scope
        val resident = SpatialResidentAssistantCoordinator(
            scope = scope,
            uiState = MutableStateFlow(SpatialUiState(pendingInteractions = listOf(card))),
            host = Host(),
            windows = Windows(),
            clock = { 1_000L },
        )
        resident.attachDevice(
            SpatialResidentDevice(
                context = app,
                registry = HeadsetLocalActionRegistry(Backend()),
                supportedTools = emptySet(),
                prefs = Prefs(),
                text = { id, args -> app.getString(id, *args) },
            ),
        )
        resident.router.setAnchorVisible(true, 1_000L)
        resident.router.onInteractionEvent(card, 1_000L)
        assertTrue(card.id, resident.router.state.activeCard?.item?.id == card.id)
        return resident
    }

    private fun permission(id: String, toolName: String = "Bash") = Interaction(
        id = id,
        machineId = "m1",
        sessionId = "s1",
        kind = "permission",
        toolName = toolName,
        summary = "Proceed?",
        createdAt = "2026-12-31T00:00:00Z",
    )

    private fun guardedCards(): List<Interaction> = buildList {
        for (channel in OutboundChannels) add(permission("channel-$channel", toolName = channel))
        add(permission("outward-missing-body").copy(outwardWrite = true))
        add(permission("outward-blank-editable").copy(outwardWrite = true, editableText = "  "))
        add(
            permission("truncated").copy(
                outwardWrite = true,
                messagePreview = MessagePreview(body = "Cut prefix", truncated = true, truncationReason = "preview_cap", originalRunes = 900),
            ),
        )
        add(permission("truncated-blank-editable").copy(
            outwardWrite = true,
            editableText = "   ",
            messagePreview = MessagePreview(body = "Cut prefix", truncated = true, truncationReason = "card_cap"),
        ))
        add(permission("optional-field").copy(fields = listOf(InteractionField(key = "note", label = "Note", optional = true))))
        add(permission("secret").copy(secret = true))
        add(permission("requires-review").copy(requiresReview = true))
        add(permission("outward-full-preview").copy(messagePreview = MessagePreview(body = "Full body")))
        add(permission("outward-editable").copy(editableText = "Complete editable body"))
    }

    @Test
    fun popupCardWindowHidesApproveAndDenyForGuardedCards() {
        val app = RuntimeEnvironment.getApplication()
        val approve = app.getString(R.string.spacepro_resident_approve)
        val deny = app.getString(R.string.spacepro_resident_deny)
        val view = app.getString(R.string.spacepro_resident_open)
        val cards = guardedCards()
        var resident by mutableStateOf(residentShowing(cards.first()))
        rule.setContent {
            val palette = SpatialPalettes.Light
            CompositionLocalProvider(
                LocalSpatialPalette provides palette,
                LocalSpatialReduceMotion provides true,
                LocalSpatialTypographyScale provides SpatialTypographyScale.Standard,
                picoColorSchemeLocal provides palette.picoColorScheme,
                LocalContentColor provides palette.primaryInk,
            ) {
                key(resident) {
                    Box(Modifier.fillMaxSize()) {
                        PopupCardWindow(resident)
                    }
                }
            }
        }
        try {
            rule.waitForIdle()
            rule.onNodeWithText(approve).assertDoesNotExist()
            rule.onNodeWithText(deny).assertDoesNotExist()
            rule.onNodeWithText(view).assertExists()
            for (next in 1 until cards.size) {
                rule.runOnIdle {
                    resident = residentShowing(cards[next])
                }
                rule.waitForIdle()
                assertFalse("${cards[next].id} must not show Approve", runCatching { rule.onNodeWithText(approve).assertExists() }.isSuccess)
                assertFalse("${cards[next].id} must not show Deny", runCatching { rule.onNodeWithText(deny).assertExists() }.isSuccess)
                rule.onNodeWithText(view).assertExists()
            }
            // Ordinary permission cards keep pinch Approve and Deny buttons.
            rule.runOnIdle { resident = residentShowing(permission("ordinary")) }
            rule.waitForIdle()
            rule.onNodeWithText(approve).assertExists()
            rule.onNodeWithText(deny).assertExists()
        } finally {
            scopes.forEach { it.cancel() }
        }
    }

    @Test
    fun sameIdUpdateRemovesApproveButtonAndFilteredUpdateClosesCard() {
        val app = RuntimeEnvironment.getApplication()
        val approve = app.getString(R.string.spacepro_resident_approve)
        val deny = app.getString(R.string.spacepro_resident_deny)
        val view = app.getString(R.string.spacepro_resident_open)
        val updates = listOf(
            permission("same-id").copy(secret = true),
            permission("same-id").copy(fields = listOf(InteractionField(key = "note", label = "Note", optional = true))),
            permission("same-id").copy(outwardWrite = true, messagePreview = MessagePreview(body = "Full body")),
            permission("same-id").copy(
                messagePreview = MessagePreview(body = "Cut prefix", truncated = true, truncationReason = "preview_cap"),
            ),
            permission("same-id").copy(requiresReview = true),
        )
        var resident by mutableStateOf(residentShowing(permission("same-id")))
        rule.setContent {
            val palette = SpatialPalettes.Light
            CompositionLocalProvider(
                LocalSpatialPalette provides palette,
                LocalSpatialReduceMotion provides true,
                LocalSpatialTypographyScale provides SpatialTypographyScale.Standard,
                picoColorSchemeLocal provides palette.picoColorScheme,
                LocalContentColor provides palette.primaryInk,
            ) {
                key(resident) {
                    Box(Modifier.fillMaxSize()) {
                        PopupCardWindow(resident)
                    }
                }
            }
        }
        try {
            rule.waitForIdle()
            rule.onNodeWithText(approve).assertExists()
            for (updated in updates) {
                // Start each case from a clean ordinary permission card whose Approve button is visible.
                rule.runOnIdle { resident = residentShowing(permission("same-id")) }
                rule.waitForIdle()
                rule.onNodeWithText(approve).assertExists()
                var decision: PopupDecision? = null
                rule.runOnIdle {
                    decision = resident.router.onInteractionEvent(updated, 1_500L)
                }
                rule.waitForIdle()
                assertTrue("${updated.id} must re-project as Replaced: $decision", decision is PopupDecision.Replaced)
                assertFalse(updated.toString(), resident.router.state.activeCard?.item?.approvable ?: true)
                rule.onNodeWithText(approve).assertDoesNotExist()
                rule.onNodeWithText(deny).assertDoesNotExist()
                rule.onNodeWithText(view).assertExists()
            }

            // Identical same-ID event keeps Duplicate semantics.
            rule.runOnIdle { resident = residentShowing(permission("duplicate-id")) }
            rule.waitForIdle()
            var duplicate: PopupDecision? = null
            rule.runOnIdle {
                duplicate = resident.router.onInteractionEvent(permission("duplicate-id"), 1_500L)
            }
            assertEquals(PopupDecision.Duplicate("duplicate-id"), duplicate)
            rule.onNodeWithText(approve).assertExists()

            // A filtered same-ID update (display mirror / supervisor-held) closes the pending resident card.
            for (filtered in listOf(
                permission("filtered-id").copy(delegating = true),
                permission("filtered-id").copy(mirrorOf = "authoritative"),
            )) {
                rule.runOnIdle { resident = residentShowing(permission("filtered-id")) }
                rule.waitForIdle()
                rule.onNodeWithText(approve).assertExists()
                var ignored: PopupDecision? = null
                rule.runOnIdle { ignored = resident.router.onInteractionEvent(filtered, 1_500L) }
                rule.waitForIdle()
                assertEquals(PopupDecision.Ignored("filtered_interaction"), ignored)
                assertNull(resident.router.state.activeCard)
                assertEquals(0, resident.router.state.pendingCount)
                rule.onNodeWithText(approve).assertDoesNotExist()
                rule.onNodeWithText(view).assertDoesNotExist()
            }
        } finally {
            scopes.forEach { it.cancel() }
        }
    }

    @Test
    fun popupCardWindowCapturesInMemoryInLightAndDark() {
        val app = RuntimeEnvironment.getApplication()
        val approve = app.getString(R.string.spacepro_resident_approve)
        val resident = residentShowing(permission("shot"))
        var dark by mutableStateOf(false)
        rule.setContent {
            val palette = if (dark) SpatialPalettes.Dark else SpatialPalettes.Light
            CompositionLocalProvider(
                LocalSpatialPalette provides palette,
                LocalSpatialReduceMotion provides true,
                LocalSpatialTypographyScale provides SpatialTypographyScale.Standard,
                picoColorSchemeLocal provides palette.picoColorScheme,
                LocalContentColor provides palette.primaryInk,
            ) {
                key(dark) {
                    Box(Modifier.fillMaxSize().background(palette.canvasSurface)) {
                        PopupCardWindow(resident)
                    }
                }
            }
        }
        try {
            rule.waitForIdle()
            // captureToImage waits for a hardware redraw the PICO spatial Compose host never delivers under
            // Robolectric; draw the activity view hierarchy into a software bitmap in memory instead.
            fun capture(): IntArray {
                rule.waitForIdle()
                lateinit var pixels: IntArray
                rule.runOnUiThread {
                    val view = rule.activity.window.decorView
                    assertTrue("view has size", view.width > 0 && view.height > 0)
                    val bitmap = Bitmap.createBitmap(view.width, view.height, Bitmap.Config.ARGB_8888)
                    view.draw(Canvas(bitmap))
                    pixels = IntArray(bitmap.width * bitmap.height).also {
                        bitmap.getPixels(it, 0, bitmap.width, 0, 0, bitmap.width, bitmap.height)
                    }
                }
                assertTrue("capture has pixels", pixels.isNotEmpty())
                return pixels
            }
            rule.onNodeWithText(approve).assertExists()
            val light = capture()
            rule.runOnIdle { dark = true }
            rule.waitForIdle()
            rule.onNodeWithText(approve).assertExists()
            val darkPixels = capture()
            assertFalse("light and dark popup captures must differ", light.contentEquals(darkPixels))
        } finally {
            scopes.forEach { it.cancel() }
        }
    }
}
