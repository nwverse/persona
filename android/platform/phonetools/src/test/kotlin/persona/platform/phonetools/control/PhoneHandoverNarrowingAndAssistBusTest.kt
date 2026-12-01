package persona.platform.phonetools.control

import android.app.Application
import android.os.Build
import android.os.Looper
import android.view.View
import android.view.ViewGroup
import android.view.WindowManager
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.TextView
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import kotlinx.serialization.json.putJsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import persona.platform.phonetools.R
import java.lang.reflect.Proxy

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "zh-w400dp-h800dp-xhdpi")
class PhoneHandoverNarrowingAndAssistBusTest {

    @Before
    fun setUp() {
        AssistOverlayHandoverBus.clearAll()
    }

    @After
    fun tearDown() {
        AssistOverlayHandoverBus.clearAll()
    }

    private class FakeScreenPort(
        var snapshot: ScreenSnapshot,
    ) : ScreenPort {
        override suspend fun captureSnapshot(includeScreenshot: Boolean, screenshotMaxEdge: Int, screenshotQuality: Int) = snapshot
        override suspend fun tapRef(ref: String, snapshotId: String) = ActionOutcome.Ok("ok")
        override suspend fun tapXY(x: Int, y: Int) = ActionOutcome.Ok("ok")
        override suspend fun doubleTapRef(ref: String, snapshotId: String) = ActionOutcome.Ok("ok")
        override suspend fun longPressRef(ref: String, snapshotId: String) = ActionOutcome.Ok("ok")
        override suspend fun swipe(x1: Int, y1: Int, x2: Int, y2: Int, durationMs: Long) = ActionOutcome.Ok("ok")
        override suspend fun scroll(ref: String?, snapshotId: String?, down: Boolean) = ActionOutcome.Ok("ok")
        override suspend fun inputText(ref: String?, snapshotId: String?, text: String, clearFirst: Boolean) = ActionOutcome.Ok("ok")
        override suspend fun pressBack() = ActionOutcome.Ok("ok")
        override suspend fun pressHome() = ActionOutcome.Ok("ok")
        override suspend fun pressRecents() = ActionOutcome.Ok("ok")
        override suspend fun launchApp(packageOrName: String, preferVirtualDisplay: Boolean) = ActionOutcome.Ok("ok")
        override suspend fun listLaunchableApps(): List<LaunchableApp> = emptyList()
        override suspend fun findLatestOtp(windowMs: Long, sinceMs: Long, appHint: String?, otpId: String?): ExtractedOtp? = null
        override suspend fun consumeOtp(windowMs: Long, sinceMs: Long, appHint: String?, otpId: String?, consume: Boolean): ExtractedOtp? = null
        override suspend fun fillVerificationCode(ref: String?, snapshotId: String?, otpId: String?, appHint: String?, sinceMs: Long, clearFirst: Boolean) = ActionOutcome.Ok("ok")
        override suspend fun waitMs(ms: Long) = Unit
        override fun isActuallyUsingVirtualDisplay(): Boolean = snapshot.usingVirtualDisplay
    }

    private fun readyProvider() = DeviceControlStateProvider {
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
            permissions = PhoneControlPermissions(
                accessibility = true,
                notificationListener = true,
                overlay = true,
                screenCapture = false,
                batteryOptimizationIgnored = true,
            ),
            safetyPolicy = SafetyGateConfig(blockRealPayment = true),
        )
    }

    private class CapturingWindowManager {
        var addedView: View? = null
        var addedParams: WindowManager.LayoutParams? = null
        var removeCount = 0

        val proxy: WindowManager = Proxy.newProxyInstance(
            WindowManager::class.java.classLoader,
            arrayOf(WindowManager::class.java),
        ) { _, method, args ->
            when (method.name) {
                "addView" -> {
                    addedView = args!![0] as View
                    addedParams = args[1] as WindowManager.LayoutParams
                    Unit
                }
                "updateViewLayout" -> {
                    addedParams = args!![1] as WindowManager.LayoutParams
                    Unit
                }
                "removeView", "removeViewImmediate" -> {
                    removeCount++
                    addedView = null
                    Unit
                }
                else -> null
            }
        } as WindowManager
    }

    @Test
    fun fullscreenMarkersNarrowedAlignedWithV042AndPrioritizeModeA() {
        var virtualDisplayActive = true
        var protectedFrame = false
        val executor = PhoneControlExecutor(
            screenFactory = { error("unused") },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig() },
            deviceStateProvider = readyProvider(),
            virtualDisplayActiveProvider = { virtualDisplayActive },
            protectedFrameProvider = { protectedFrame },
        )

        // Negative cases: normal login, static password, secure keyboard, slider CAPTCHA, word boundary ("interface"/"surface")
        val inlineCases = listOf(
            Triple("hand_to_user", "请在登录页输入账号完成登录", "com.example.shop"), // i18n-ignore: test case
            Triple("hand_to_user", "Please sign in on the login page", "com.example.shop"),
            Triple("hand_to_user", "请输入静态密码完成登录", "com.example.mail"), // i18n-ignore: test case
            Triple("hand_to_user", "Enter account password to continue", "com.example.mail"),
            Triple("hand_to_user", "请使用安全键盘输入密码", "com.example.bank"), // i18n-ignore: test case
            Triple("hand_to_user", "请拖动拼图滑块完成验证", "com.example.travel"), // i18n-ignore: test case
            Triple("hand_to_user", "Complete verification on the user interface", "com.example.surface"),
            Triple("biometric_or_captcha", "Graphic CAPTCHA detected; complete on phone", "com.example.travel"),
        )
        for ((waiting, reason, pkg) in inlineCases) {
            assertFalse(
                "Expected Mode A inline for ($waiting, $reason, $pkg)",
                executor.needsFullscreenForGate(waiting, reason, pkg),
            )
        }

        // Positive cases: screen_locked, biometric / fingerprint / face / FaceID, FLAG_SECURE, protected
        val fullscreenCases = listOf(
            Triple("screen_locked", "请先解锁手机屏幕", ""), // i18n-ignore: test case
            Triple("SCREEN_LOCKED", "Unlock screen", ""),
            Triple("hand_to_user", "检测到 FLAG_SECURE 加密黑屏", "com.example.bank"), // i18n-ignore: test case
            Triple("hand_to_user", "Protected screen cannot be captured", "com.example.bank"),
            Triple("hand_to_user", "System biometric prompt requires confirmation", "com.example.pay"),
            Triple("hand_to_user", "请完成指纹验证", "com.example.pay"), // i18n-ignore: test case
            Triple("hand_to_user", "请进行面容或人脸识别确认", "com.example.pay"), // i18n-ignore: test case
            Triple("hand_to_user", "请刷脸核验身份", "com.example.pay"), // i18n-ignore: test case
            Triple("hand_to_user", "Please complete face unlock", "com.example.pay"),
            Triple("hand_to_user", "Confirm with FaceID", "com.example.pay"),
            Triple("biometric_or_captcha", "Biometric prompt detected; complete on phone", "com.android.systemui.biometric"),
        )
        for ((waiting, reason, pkg) in fullscreenCases) {
            assertTrue(
                "Expected Mode B fullscreen for ($waiting, $reason, $pkg)",
                executor.needsFullscreenForGate(waiting, reason, pkg),
            )
        }

        // Hardware limits override inline even for ordinary reasons
        virtualDisplayActive = false
        assertTrue(executor.needsFullscreenForGate("hand_to_user", "Ordinary login page", "com.example.shop"))

        virtualDisplayActive = true
        protectedFrame = true
        assertTrue(executor.needsFullscreenForGate("hand_to_user", "Ordinary login page", "com.example.shop"))
    }

    @Test
    fun safetyGateSliderCaptchaEntersModeAWhileBiometricEntersModeB() = runTest {
        val captchaSnap = ScreenSnapshot(
            snapshotId = "snap-captcha",
            displayId = 2,
            width = 1080,
            height = 2340,
            topPackage = "com.example.travel",
            elements = emptyList(),
            visibleTexts = listOf("向右滑动完成拼图"), // i18n-ignore: test slider CAPTCHA
            hasPasswordField = false,
            uiHash = 10L,
            usingVirtualDisplay = true,
        )
        val biometricSnap = ScreenSnapshot(
            snapshotId = "snap-bio",
            displayId = 2,
            width = 1080,
            height = 2340,
            topPackage = "com.android.systemui.biometric",
            elements = emptyList(),
            visibleTexts = listOf("Touch the fingerprint sensor"),
            hasPasswordField = false,
            uiHash = 11L,
            usingVirtualDisplay = true,
        )
        val screenPort = FakeScreenPort(captchaSnap)
        var fullscreenEntries = 0
        val executor = PhoneControlExecutor(
            screenFactory = { screenPort },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig() },
            deviceStateProvider = readyProvider(),
            virtualDisplayActiveProvider = { true },
            protectedFrameProvider = { false },
            onEnterFullscreenHandover = { fullscreenEntries++ },
        )

        // 1) Slider CAPTCHA -> PENDING_ATTENTION with requiresForeground=false -> Mode A INLINE (no assist suspension)
        val _ = executor.execute(PhoneControlCall("c-1", "", "observe", 10_000L, buildJsonObject { put("task_id", "t-gate") }))
        val capRes = executor.execute(
            PhoneControlCall(
                "c-2",
                "idem-cap",
                "action",
                10_000L,
                buildJsonObject {
                    put("task_id", "t-gate")
                    put("action", "swipe")
                    putJsonObject("params") { put("x1", 100); put("y1", 1000); put("x2", 700); put("y2", 1000) }
                },
            ),
        )
        assertTrue(capRes.result!!["gated"]!!.jsonPrimitive.boolean)
        assertTrue(executor.openHandoverFromUser())
        assertEquals(HandoverPhase.INLINE, executor.controlState.value.handoverPhase)
        assertEquals(0, fullscreenEntries)
        assertFalse(AssistOverlayHandoverBus.isSuspended)
        assertTrue(executor.resumeFromPhoneOverlay())

        // 2) System biometric prompt -> PENDING_ATTENTION with requiresForeground=true -> Mode B FULLSCREEN (suspends assist)
        screenPort.snapshot = biometricSnap
        val _ = executor.execute(PhoneControlCall("c-3", "", "observe", 10_000L, buildJsonObject { put("task_id", "t-gate-2") }))
        val bioRes = executor.execute(
            PhoneControlCall(
                "c-4",
                "idem-bio",
                "action",
                10_000L,
                buildJsonObject {
                    put("task_id", "t-gate-2")
                    put("action", "tap_xy")
                    putJsonObject("params") { put("x", 540); put("y", 1800) }
                },
            ),
        )
        assertTrue(bioRes.result!!["gated"]!!.jsonPrimitive.boolean)
        assertTrue(executor.openHandoverFromUser())
        assertEquals(HandoverPhase.FULLSCREEN, executor.controlState.value.handoverPhase)
        assertEquals(1, fullscreenEntries)
        assertTrue(AssistOverlayHandoverBus.isSuspended)
        assertTrue(executor.resumeFromPhoneOverlay())
        assertFalse(AssistOverlayHandoverBus.isSuspended)
    }

    @Test
    fun modeAOverlayWindowZOrderFlagsAndManualFullscreenButtonRemainIntact() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        val wm = CapturingWindowManager()
        var switchFullscreenClicks = 0
        val overlay = TaskStatusOverlay(
            context = app,
            onTogglePause = {},
            onTakeoverOrResumePhone = {},
            onEmergencyStop = {},
            onSwitchToFullscreen = { switchFullscreenClicks++ },
            accessibilityHostProvider = { app },
            canDrawOverlaysProvider = { true },
            windowManagerProvider = { wm.proxy },
        )

        val inlineSummary = OverlayTaskSummary(
            taskId = "t-inline-z",
            status = "waiting_on_phone",
            step = 3,
            actionSummary = "Please log in",
            isWaitingOnPhone = true,
            isActive = true,
            usingVirtualDisplay = true,
            handoverPhase = HandoverPhase.INLINE,
            targetAppLabel = "Shop",
            requiresForeground = false,
        )
        overlay.update(inlineSummary)
        Shadows.shadowOf(Looper.getMainLooper()).idle()

        assertEquals(OverlayDisplayMode.INLINE_INTERACTIVE, overlay.displayMode)
        val params = requireNotNull(wm.addedParams)
        assertEquals(WindowManager.LayoutParams.TYPE_ACCESSIBILITY_OVERLAY, params.type)
        assertEquals(WindowManager.LayoutParams.MATCH_PARENT, params.width)
        assertEquals(WindowManager.LayoutParams.MATCH_PARENT, params.height)
        // Must consume all touches across full screen (no FLAG_NOT_TOUCHABLE / no FLAG_NOT_TOUCH_MODAL)
        assertEquals(0, params.flags and WindowManager.LayoutParams.FLAG_NOT_TOUCHABLE)
        assertEquals(0, params.flags and WindowManager.LayoutParams.FLAG_NOT_TOUCH_MODAL)
        // Keep FLAG_NOT_FOCUSABLE so Display 0 IME does not steal focus from virtual display IME_POLICY_LOCAL
        assertTrue((params.flags and WindowManager.LayoutParams.FLAG_NOT_FOCUSABLE) != 0)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            assertEquals(0, params.fitInsetsTypes)
        }

        val scrim = wm.addedView as FrameLayout
        assertTrue(scrim.isClickable)
        val modal = scrim.getChildAt(0) as LinearLayout
        assertTrue(modal.isClickable)

        // Manual "Switch to fullscreen" button inside Mode A modal remains clickable and wired
        val fsLabel = app.getString(R.string.phonetools_overlay_inline_switch_fullscreen)
        val fsBtn = findTextViewByText(scrim, fsLabel)
        assertNotNull("Expected manual fullscreen button in Mode A overlay", fsBtn)
        val _ = fsBtn!!.performClick()
        assertEquals(1, switchFullscreenClicks)
        assertFalse(AssistOverlayHandoverBus.isSuspended)

        overlay.hide()
        Shadows.shadowOf(Looper.getMainLooper()).idle()
    }

    @Test
    fun modeBSuspendsAndRestoresAssistBusAcrossAllExitsReentryAndExceptions() {
        var failEnterFullscreen = false
        var failHandback = false
        var failTerminalCleanup = false
        var deferredHandbackDone: ((Boolean) -> Unit)? = null
        var deferHandback = false

        val executor = PhoneControlExecutor(
            screenFactory = { error("unused") },
            masterEnabledProvider = { true },
            safetyPolicyProvider = { SafetyGateConfig() },
            deviceStateProvider = readyProvider(),
            virtualDisplayActiveProvider = { true },
            protectedFrameProvider = { false },
            onEnterFullscreenHandover = {
                if (failEnterFullscreen) throw IllegalStateException("enter failed")
            },
            onHandbackControl = { _, onComplete ->
                if (failHandback) throw IllegalStateException("handback failed")
                if (deferHandback) {
                    deferredHandbackDone = onComplete
                } else {
                    onComplete(false)
                }
            },
            onTerminalCleanup = { _, _, _ ->
                if (failTerminalCleanup) throw IllegalStateException("cleanup failed")
            },
        )

        fun startWait(taskId: String, summary: String = "请输入静态密码") { // i18n-ignore: test summary
            val _ = executor.syncSession(
                buildJsonObject {
                    put("task_id", taskId)
                    put("status", "waiting_on_phone")
                    put("step", 2)
                    put("summary", summary)
                },
            )
        }

        // 1) Mode A inline does NOT suspend assist bus
        startWait("t-1")
        assertTrue(executor.openHandoverFromUser())
        assertEquals(HandoverPhase.INLINE, executor.controlState.value.handoverPhase)
        assertFalse(AssistOverlayHandoverBus.isSuspended)
        assertEquals(0, AssistOverlayHandoverBus.activeHolderCount())

        // 2) Manual switch to Mode B + repeated re-entry is idempotent -> handback restores
        assertTrue(executor.beginFullscreenInteractionFromUser())
        assertTrue(executor.beginFullscreenInteractionFromUser())
        assertTrue(executor.requestTakeoverFromOverlay(preferFullscreen = true))
        assertTrue(AssistOverlayHandoverBus.isSuspended)
        assertEquals(1, AssistOverlayHandoverBus.activeHolderCount())

        assertTrue(executor.resumeFromPhoneOverlay())
        assertFalse(AssistOverlayHandoverBus.isSuspended)
        assertEquals(0, AssistOverlayHandoverBus.activeHolderCount())

        // 3) Deferred async handback keeps bus suspended during RETURNING and restores on completion
        startWait("t-2", "请完成指纹验证") // i18n-ignore: test summary
        assertTrue(executor.openHandoverFromUser())
        assertEquals(HandoverPhase.FULLSCREEN, executor.controlState.value.handoverPhase)
        assertTrue(AssistOverlayHandoverBus.isSuspended)
        deferHandback = true
        assertTrue(executor.resumeFromPhoneOverlay())
        assertEquals(HandoverPhase.RETURNING, executor.controlState.value.handoverPhase)
        assertTrue(AssistOverlayHandoverBus.isSuspended)
        requireNotNull(deferredHandbackDone).invoke(false)
        assertFalse(AssistOverlayHandoverBus.isSuspended)
        deferHandback = false
        deferredHandbackDone = null

        // 4) Emergency stop restores bus even if terminal cleanup throws
        startWait("t-3", "请完成面容识别") // i18n-ignore: test summary
        assertTrue(executor.openHandoverFromUser())
        assertTrue(AssistOverlayHandoverBus.isSuspended)
        failTerminalCleanup = true
        val stopErr = runCatching { executor.emergencyStopFromOverlay() }.exceptionOrNull()
        assertNotNull(stopErr)
        assertFalse(AssistOverlayHandoverBus.isSuspended)
        failTerminalCleanup = false

        // 5) Terminal syncSession ("done" / "failed" / "cancelled") restores bus
        for (terminalStatus in listOf("done", "failed", "cancelled")) {
            startWait("t-term-$terminalStatus", "FLAG_SECURE screen")
            assertTrue(executor.openHandoverFromUser())
            assertTrue(AssistOverlayHandoverBus.isSuspended)
            val _ = executor.syncSession(
                buildJsonObject {
                    put("task_id", "t-term-$terminalStatus")
                    put("status", terminalStatus)
                    put("summary", terminalStatus)
                },
            )
            assertFalse("Bus must release on terminal status=$terminalStatus", AssistOverlayHandoverBus.isSuspended)
        }

        // 6) Non-waiting status ("running"), clear_flags=true, new task_id, resetSession all release bus
        startWait("t-4", "FLAG_SECURE")
        assertTrue(executor.openHandoverFromUser())
        assertTrue(AssistOverlayHandoverBus.isSuspended)
        val _ = executor.syncSession(buildJsonObject { put("task_id", "t-4"); put("status", "running") })
        assertFalse(AssistOverlayHandoverBus.isSuspended)

        startWait("t-5", "FLAG_SECURE")
        assertTrue(executor.openHandoverFromUser())
        assertTrue(AssistOverlayHandoverBus.isSuspended)
        val _ = executor.syncSession(buildJsonObject { put("task_id", "t-5"); put("clear_flags", true) })
        assertFalse(AssistOverlayHandoverBus.isSuspended)

        startWait("t-6", "FLAG_SECURE")
        assertTrue(executor.openHandoverFromUser())
        assertTrue(AssistOverlayHandoverBus.isSuspended)
        executor.resetSession()
        assertFalse(AssistOverlayHandoverBus.isSuspended)

        // 7) Exception during enterFullscreenHandover or handback never leaks suspension
        startWait("t-7", "FLAG_SECURE")
        failEnterFullscreen = true
        val enterErr = runCatching { executor.beginFullscreenInteractionFromUser() }.exceptionOrNull()
        assertNotNull(enterErr)
        assertFalse(AssistOverlayHandoverBus.isSuspended)
        failEnterFullscreen = false

        assertTrue(executor.beginFullscreenInteractionFromUser())
        assertTrue(AssistOverlayHandoverBus.isSuspended)
        failHandback = true
        val hbErr = runCatching { executor.resumeFromPhoneOverlay() }.exceptionOrNull()
        assertNotNull(hbErr)
        assertFalse(AssistOverlayHandoverBus.isSuspended)
        failHandback = false
    }

    private fun findTextViewByText(root: View, text: String): TextView? {
        if (root is TextView && root.text?.toString() == text) return root
        if (root is ViewGroup) {
            for (i in 0 until root.childCount) {
                val found = findTextViewByText(root.getChildAt(i), text)
                if (found != null) return found
            }
        }
        return null
    }
}
