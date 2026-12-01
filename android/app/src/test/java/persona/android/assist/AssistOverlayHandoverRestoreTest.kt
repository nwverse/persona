package persona.android.assist

import android.app.Activity
import android.app.Application
import android.content.Intent
import android.os.Looper
import android.service.voice.VoiceInteractionSession
import android.view.View
import android.view.WindowManager
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import persona.feature.chat.AssistDraftBus
import persona.platform.phonetools.control.AssistOverlayHandoverBus
import persona.platform.phonetools.control.DeviceControlSnapshot
import persona.platform.phonetools.control.DeviceControlStateProvider
import persona.platform.phonetools.control.HandoverPhase
import persona.platform.phonetools.control.PhoneControlExecutor
import persona.platform.phonetools.control.PhoneControlPermissions
import persona.platform.phonetools.control.SafetyGateConfig

@RunWith(AndroidJUnit4::class)
@Config(application = Application::class, sdk = [35])
class AssistOverlayHandoverRestoreTest {

    @Before
    fun setUp() {
        AssistOverlayHandoverBus.clearAll()
        AssistActivityHandoverRestoreRegistry.clear()
        AssistDraftBus.clear()
    }

    @After
    fun tearDown() {
        AssistOverlayHandoverBus.clearAll()
        AssistActivityHandoverRestoreRegistry.clear()
        AssistDraftBus.clear()
    }

    private fun testExecutor(): PhoneControlExecutor = PhoneControlExecutor(
        screenFactory = { error("unused") },
        masterEnabledProvider = { true },
        safetyPolicyProvider = { SafetyGateConfig() },
        deviceStateProvider = DeviceControlStateProvider {
            DeviceControlSnapshot(
                masterEnabled = true,
                interactive = true,
                keyguardShowing = false,
                deviceLocked = false,
                secure = false,
                helperAvailable = true,
                userUnlocked = true,
                virtualDisplayActive = true,
                overlayActive = true,
                residentConnection = true,
                permissions = PhoneControlPermissions(accessibility = true, overlay = true),
            )
        },
        virtualDisplayActiveProvider = { true },
        protectedFrameProvider = { false },
    )

    @Test
    fun voiceInteractionSessionKeepsVisibleOnModeAAndSuspendsRestoresZeroLossOnModeB() {
        val hostActivityController = Robolectric.buildActivity(Activity::class.java).create()
        val hostWindow = hostActivityController.get().window
        val app = ApplicationProvider.getApplicationContext<Application>()

        val session = PersonaVoiceInteractionSession(app)
        session.windowOverrideForTest = hostWindow
        session.onCreate()
        val rootView = session.onCreateContentView()
        session.onShow(null, 0)
        Shadows.shadowOf(Looper.getMainLooper()).idle()

        val controller = requireNotNull(session.overlayControllerOrNull())
        val savedDraft = "帮我查一下明天的行程草稿" // i18n-ignore: test draft text
        controller.updateDraftText(savedDraft)

        assertEquals(View.VISIBLE, rootView.visibility)
        assertFalse(session.isSuspendedForFullscreenHandover)
        val initialInsets = VoiceInteractionSession.Insets()
        session.onComputeInsets(initialInsets)
        assertEquals(VoiceInteractionSession.Insets.TOUCHABLE_INSETS_FRAME, initialInsets.touchableInsets)

        val executor = testExecutor()
        val _ = executor.syncSession(
            buildJsonObject {
                put("task_id", "t-vis-1")
                put("status", "waiting_on_phone")
                put("summary", "请在登录页输入静态密码") // i18n-ignore: test summary
            },
        )

        // Mode A (INLINE): assistant overlay is NOT suspended, remains visible with draft intact
        assertTrue(executor.openHandoverFromUser())
        assertEquals(HandoverPhase.INLINE, executor.controlState.value.handoverPhase)
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertFalse(AssistOverlayHandoverBus.isSuspended)
        assertFalse(session.isSuspendedForFullscreenHandover)
        assertEquals(View.VISIBLE, rootView.visibility)
        assertEquals(savedDraft, controller.state.value.draftText)

        // Switch to Mode B (FULLSCREEN): suspends window/insets without destroying controller or draft
        assertTrue(executor.beginFullscreenInteractionFromUser())
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertTrue(AssistOverlayHandoverBus.isSuspended)
        assertTrue(session.isSuspendedForFullscreenHandover)
        assertEquals(View.GONE, rootView.visibility)
        val suspendedFlags = hostWindow.attributes.flags
        assertTrue((suspendedFlags and WindowManager.LayoutParams.FLAG_NOT_TOUCHABLE) != 0)
        assertTrue((suspendedFlags and WindowManager.LayoutParams.FLAG_NOT_FOCUSABLE) != 0)

        val suspendedInsets = VoiceInteractionSession.Insets()
        session.onComputeInsets(suspendedInsets)
        assertEquals(VoiceInteractionSession.Insets.TOUCHABLE_INSETS_REGION, suspendedInsets.touchableInsets)
        assertTrue(suspendedInsets.touchableRegion.isEmpty)
        assertEquals(savedDraft, controller.state.value.draftText)

        // Re-entrant Mode B entry + system dialog / back callbacks while suspended keep session alive
        assertTrue(executor.beginFullscreenInteractionFromUser())
        session.onCloseSystemDialogs()
        session.onBackPressed()
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertTrue(session.isSuspendedForFullscreenHandover)
        assertEquals(savedDraft, controller.state.value.draftText)

        // Exit Mode B via "Done, return control" -> restores visibility, flags, TOUCHABLE_INSETS_FRAME, and draft
        assertTrue(executor.resumeFromPhoneOverlay())
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertFalse(AssistOverlayHandoverBus.isSuspended)
        assertFalse(session.isSuspendedForFullscreenHandover)
        assertEquals(View.VISIBLE, rootView.visibility)
        val restoredFlags = hostWindow.attributes.flags
        assertEquals(0, restoredFlags and WindowManager.LayoutParams.FLAG_NOT_TOUCHABLE)
        assertEquals(0, restoredFlags and WindowManager.LayoutParams.FLAG_NOT_FOCUSABLE)
        val restoredInsets = VoiceInteractionSession.Insets()
        session.onComputeInsets(restoredInsets)
        assertEquals(VoiceInteractionSession.Insets.TOUCHABLE_INSETS_FRAME, restoredInsets.touchableInsets)
        assertEquals(savedDraft, controller.state.value.draftText)

        // Exit Mode B via emergency stop -> also restores cleanly
        val _ = executor.syncSession(
            buildJsonObject {
                put("task_id", "t-vis-2")
                put("status", "waiting_on_phone")
                put("summary", "请完成指纹验证") // i18n-ignore: test summary
            },
        )
        assertTrue(executor.openHandoverFromUser())
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertTrue(session.isSuspendedForFullscreenHandover)
        assertEquals(View.GONE, rootView.visibility)

        assertTrue(executor.emergencyStopFromOverlay())
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertFalse(session.isSuspendedForFullscreenHandover)
        assertEquals(View.VISIBLE, rootView.visibility)
        assertEquals(savedDraft, controller.state.value.draftText)

        // Exit Mode B via terminal task completion -> also restores cleanly
        val _ = executor.syncSession(
            buildJsonObject {
                put("task_id", "t-vis-3")
                put("status", "waiting_on_phone")
                put("summary", "FLAG_SECURE protected screen")
            },
        )
        assertTrue(executor.openHandoverFromUser())
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertTrue(session.isSuspendedForFullscreenHandover)

        val _ = executor.syncSession(
            buildJsonObject {
                put("task_id", "t-vis-3")
                put("status", "done")
                put("summary", "done")
            },
        )
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertFalse(session.isSuspendedForFullscreenHandover)
        assertEquals(View.VISIBLE, rootView.visibility)
        assertEquals(savedDraft, controller.state.value.draftText)

        session.onDestroy()
        hostActivityController.destroy()
    }

    @Test
    fun voiceInteractionSessionOnHideClearsSuspensionFlagsCleanly() {
        val hostActivityController = Robolectric.buildActivity(Activity::class.java).create()
        val hostWindow = hostActivityController.get().window
        val app = ApplicationProvider.getApplicationContext<Application>()

        val session = PersonaVoiceInteractionSession(app)
        session.windowOverrideForTest = hostWindow
        session.onCreate()
        val rootView = session.onCreateContentView()
        session.onShow(null, 0)
        Shadows.shadowOf(Looper.getMainLooper()).idle()

        AssistOverlayHandoverBus.suspendForFullscreen("test-owner")
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertTrue(session.isSuspendedForFullscreenHandover)
        assertEquals(View.GONE, rootView.visibility)

        session.onHide()
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertFalse(session.isSuspendedForFullscreenHandover)
        assertEquals(View.VISIBLE, rootView.visibility)
        assertEquals(0, hostWindow.attributes.flags and WindowManager.LayoutParams.FLAG_NOT_TOUCHABLE)

        session.onDestroy()
        hostActivityController.destroy()
    }

    @Test
    fun assistActivityMovesToBackgroundOnModeBAndBringsLiveInstanceBackWithDraftIntact() {
        val activityController = Robolectric.buildActivity(AssistActivity::class.java, Intent(Intent.ACTION_ASSIST))
            .create()
            .start()
            .resume()
        val activity = activityController.get()
        var moveToBackCalls = 0
        val broughtFrontIntents = mutableListOf<Intent>()
        activity.moveToBackgroundAction = {
            moveToBackCalls++
            true
        }
        activity.bringToForegroundAction = { intent ->
            val _ = broughtFrontIntents.add(intent)
        }

        val savedDraft = "AssistActivity 待发送草稿" // i18n-ignore: test draft text
        requireNotNull(activity.overlayControllerOrNull()).updateDraftText(savedDraft)

        // Enter Mode B -> moves to background, hides content, does NOT finish on onStop
        AssistOverlayHandoverBus.suspendForFullscreen("exec-1")
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertTrue(activity.isSuspendedForFullscreenHandover)
        assertEquals(1, moveToBackCalls)
        val contentRoot = activity.findViewById<View>(android.R.id.content)
        assertEquals(View.GONE, contentRoot.visibility)
        assertTrue((activity.window.attributes.flags and WindowManager.LayoutParams.FLAG_NOT_TOUCHABLE) != 0)
        assertTrue((activity.window.attributes.flags and WindowManager.LayoutParams.FLAG_NOT_FOCUSABLE) != 0)

        // Repeated suspension is idempotent
        AssistOverlayHandoverBus.suspendForFullscreen("exec-1")
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertEquals(1, moveToBackCalls)

        // Moving to background invokes pause/stop; Activity MUST stay alive while suspended for Mode B
        activityController.pause().stop()
        assertFalse(activity.isFinishing)
        assertEquals(savedDraft, requireNotNull(activity.overlayControllerOrNull()).state.value.draftText)

        // Exit Mode B while stopped in background -> restores window/content and brings live Activity back to front
        AssistOverlayHandoverBus.releaseFullscreen("exec-1")
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertFalse(activity.isSuspendedForFullscreenHandover)
        assertEquals(View.VISIBLE, contentRoot.visibility)
        assertEquals(0, activity.window.attributes.flags and WindowManager.LayoutParams.FLAG_NOT_TOUCHABLE)
        assertEquals(0, activity.window.attributes.flags and WindowManager.LayoutParams.FLAG_NOT_FOCUSABLE)
        assertEquals(1, broughtFrontIntents.size)
        val relaunch = broughtFrontIntents.single()
        assertEquals(AssistActivity::class.java.name, relaunch.component?.className)
        assertTrue((relaunch.flags and Intent.FLAG_ACTIVITY_REORDER_TO_FRONT) != 0)
        assertTrue((relaunch.flags and Intent.FLAG_ACTIVITY_SINGLE_TOP) != 0)
        assertEquals(savedDraft, requireNotNull(activity.overlayControllerOrNull()).state.value.draftText)

        activityController.destroy()
    }

    @Test
    fun assistActivityReclaimedWhileSuspendedRelaunchesAndRestoresDraftOnModeBExit() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        val relaunchedIntents = mutableListOf<Intent>()

        AssistOverlayHandoverBus.suspendForFullscreen("exec-reclaim")
        val savedDraft = "回收后恢复的草稿内容" // i18n-ignore: test draft text
        AssistActivityHandoverRestoreRegistry.armRelaunchOnResume(
            appContext = app,
            draftText = savedDraft,
            launch = { _, intent -> val _ = relaunchedIntents.add(intent) },
        )
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertTrue(AssistActivityHandoverRestoreRegistry.hasPendingRestore())
        assertTrue(relaunchedIntents.isEmpty())

        // Mode B ends -> registry relaunches AssistActivity
        AssistOverlayHandoverBus.releaseFullscreen("exec-reclaim")
        Shadows.shadowOf(Looper.getMainLooper()).idle()
        assertEquals(1, relaunchedIntents.size)

        // Relaunched AssistActivity consumes pending draft in onCreate
        val recreated = Robolectric.buildActivity(AssistActivity::class.java, relaunchedIntents.single())
            .create()
        val activity = recreated.get()
        assertNotNull(activity.overlayControllerOrNull())
        assertEquals(savedDraft, activity.overlayControllerOrNull()!!.state.value.draftText)
        assertFalse(AssistActivityHandoverRestoreRegistry.hasPendingRestore())

        recreated.destroy()
    }

    @Test
    fun assistActivityNormalStopWithoutModeBStillFinishesCleanly() {
        val controller = Robolectric.buildActivity(AssistActivity::class.java, Intent(Intent.ACTION_ASSIST))
            .create()
            .start()
            .resume()
        val activity = controller.get()
        assertFalse(activity.isFinishing)

        controller.pause().stop()
        assertTrue(activity.isFinishing)

        controller.destroy()
    }
}
