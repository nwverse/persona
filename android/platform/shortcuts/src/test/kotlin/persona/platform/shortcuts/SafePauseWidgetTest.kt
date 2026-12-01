package persona.platform.shortcuts

import android.content.ComponentName
import android.content.Context
import android.content.pm.PackageManager
import androidx.test.core.app.ApplicationProvider
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import persona.core.contracts.api.SafePauseController
import persona.core.contracts.api.SafePauseStatus

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class SafePauseWidgetTest {

    private class FakeSafePauseController(initial: SafePauseStatus) : SafePauseController {
        private val state = MutableStateFlow(initial)
        override val status: StateFlow<SafePauseStatus> = state
        var pauseCalls = 0
        var resumeCalls = 0
        var refreshCalls = 0

        override fun refresh(): SafePauseStatus {
            refreshCalls += 1
            return state.value
        }

        override fun pause(): SafePauseStatus {
            pauseCalls += 1
            val next = state.value.copy(
                paused = true,
                pausedAtMillis = 5000L,
                phoneControlAccessibilityEnabled = false,
                capsuleKeeperAccessibilityEnabled = false,
            )
            state.value = next
            return next
        }

        override fun clearPauseState(): SafePauseStatus {
            val next = state.value.copy(paused = false, pausedAtMillis = 0L)
            state.value = next
            return next
        }

        override fun resumeAndOpenAccessibilitySettings(): SafePauseStatus {
            resumeCalls += 1
            return clearPauseState()
        }
    }

    @Test
    fun receiverIsRegisteredWithAppWidgetProviderMetadata() {
        val receiver = SafePauseWidgetReceiver()
        assertTrue(receiver.glanceAppWidget is SafePauseWidget)

        val context: Context = ApplicationProvider.getApplicationContext()
        val info = context.packageManager.getReceiverInfo(
            ComponentName(context, SafePauseWidgetReceiver::class.java),
            PackageManager.GET_META_DATA,
        )
        assertTrue(info.exported)
        assertNotNull(info.metaData)
        assertEquals(R.xml.safe_pause_widget_info, info.metaData.getInt("android.appwidget.provider"))
    }

    @Test
    fun presentationMapsNormalPausedAndOffStatesConsistently() {
        val normal = resolveSafePauseWidgetPresentation(
            SafePauseStatus(paused = false, phoneControlAccessibilityEnabled = true),
        )
        assertEquals(SafePauseWidgetVisualState.Normal, normal.visualState)
        assertEquals(SafePauseWidgetAction.Pause, normal.action)
        assertEquals(R.string.shortcuts_safe_pause_widget_label, normal.titleRes)
        assertFalse(normal.highlighted)

        val paused = resolveSafePauseWidgetPresentation(
            SafePauseStatus(
                paused = true,
                phoneControlAccessibilityEnabled = false,
                capsuleKeeperAccessibilityEnabled = false,
            ),
        )
        assertEquals(SafePauseWidgetVisualState.Paused, paused.visualState)
        assertEquals(SafePauseWidgetAction.ResumeAndOpenSettings, paused.action)
        assertEquals(R.string.shortcuts_safe_pause_widget_paused_title, paused.titleRes)
        assertEquals(R.string.shortcuts_safe_pause_widget_paused_subtitle, paused.subtitleRes)
        assertTrue(paused.highlighted)

        val off = resolveSafePauseWidgetPresentation(
            SafePauseStatus(
                paused = false,
                phoneControlAccessibilityEnabled = false,
                capsuleKeeperAccessibilityEnabled = false,
            ),
        )
        assertEquals(SafePauseWidgetVisualState.Off, off.visualState)
        assertEquals(SafePauseWidgetAction.ResumeAndOpenSettings, off.action)
        assertFalse(off.highlighted)
    }

    @Test
    fun layoutModeAdaptsBetween1x1And2x1Cells() {
        assertEquals(SafePauseWidgetLayoutMode.Compact1x1, resolveSafePauseWidgetLayoutMode(56f, 56f))
        assertEquals(SafePauseWidgetLayoutMode.Compact1x1, resolveSafePauseWidgetLayoutMode(80f, 80f))
        assertEquals(SafePauseWidgetLayoutMode.Wide2x1, resolveSafePauseWidgetLayoutMode(130f, 56f))
        assertEquals(SafePauseWidgetLayoutMode.Wide2x1, resolveSafePauseWidgetLayoutMode(180f, 64f))
    }

    @Test
    fun tapInNormalStatePausesAndSyncsTileAndWidget() = runTest {
        val fake = FakeSafePauseController(
            SafePauseStatus(paused = false, phoneControlAccessibilityEnabled = true),
        )
        var tileRefreshes = 0
        var widgetRefreshes = 0

        val action = handleSafePauseWidgetTap(
            controller = fake,
            refreshWidget = { widgetRefreshes += 1 },
            refreshTile = { tileRefreshes += 1 },
        )

        assertEquals(SafePauseWidgetAction.Pause, action)
        assertEquals(1, fake.pauseCalls)
        assertEquals(0, fake.resumeCalls)
        assertTrue(fake.status.value.paused)
        assertEquals(1, tileRefreshes)
        assertEquals(1, widgetRefreshes)
    }

    @Test
    fun tapInPausedStateClearsPauseAndOpensAccessibilitySettingsNeverSilentReenable() = runTest {
        val fake = FakeSafePauseController(
            SafePauseStatus(
                paused = true,
                phoneControlAccessibilityEnabled = false,
                capsuleKeeperAccessibilityEnabled = false,
            ),
        )
        var tileRefreshes = 0
        var widgetRefreshes = 0

        val action = handleSafePauseWidgetTap(
            controller = fake,
            refreshWidget = { widgetRefreshes += 1 },
            refreshTile = { tileRefreshes += 1 },
        )

        assertEquals(SafePauseWidgetAction.ResumeAndOpenSettings, action)
        assertEquals(0, fake.pauseCalls)
        assertEquals(1, fake.resumeCalls)
        assertFalse(fake.status.value.paused)
        assertFalse(fake.status.value.anyAccessibilityEnabled)
        assertEquals(1, tileRefreshes)
        assertEquals(1, widgetRefreshes)
    }

    @Test
    fun refreshDataAndAppearanceSkipWhenNoWidgetPlacedAndUpdateWhenPlaced() = runTest {
        val context: Context = ApplicationProvider.getApplicationContext()
        var updates = 0

        SafePauseWidget.refreshDataInternal(
            context = context,
            hasPlaced = { false },
            updateAll = { updates += 1 },
        )
        assertEquals(0, updates)

        SafePauseWidget.refreshDataInternal(
            context = context,
            hasPlaced = { true },
            updateAll = { updates += 1 },
        )
        assertEquals(1, updates)

        SafePauseWidget.refreshAppearanceInternal(
            context = context,
            hasPlaced = { true },
            updateAll = { updates += 1 },
        )
        assertEquals(2, updates)
    }
}
