package persona.platform.phonetools.control

import android.app.Application
import androidx.activity.ComponentActivity
import androidx.compose.ui.test.assertIsOff
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsOn
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import persona.core.contracts.api.SafePauseController
import persona.core.contracts.api.SafePauseStatus
import persona.core.contracts.api.WirelessAdbPauseOutcome
import androidx.compose.ui.test.performClick
import androidx.navigation3.runtime.NavKey
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.emptyFlow
import org.junit.After
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.HubScope
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.Hello
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.SocketHello
import persona.core.contracts.api.PhoneToolCall
import persona.core.contracts.api.PhoneToolResult
import persona.core.contracts.api.PhoneToolSpec
import persona.core.contracts.api.PhoneToolsTransport
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.navigation.AppTab
import persona.core.navigation.Navigator
import persona.platform.phonetools.PhoneToolsRuntime
import persona.platform.phonetools.BackgroundVirtualDisplayContent
import persona.platform.phonetools.PhoneToolsScreen
import persona.platform.phonetools.control.shell.PrivilegedShellError
import persona.platform.phonetools.control.shell.PrivilegedShellStatus
import persona.platform.phonetools.control.shell.PrivilegedShellUiState
import persona.platform.phonetools.R
import java.lang.reflect.Proxy
import java.util.UUID

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1800dp-xhdpi")
class PhoneControlSettingsUiTest {

    @get:Rule
    val rule = createAndroidComposeRule<ComponentActivity>()

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

    @After
    fun tearDown() {
        PhoneControlGateState.resetForShutdown()
        scope.cancel()
    }

    @Test
    fun masterSwitchDefaultsOffAndRevealsThreePermissionsAndTwoSafetyGatesWhenEnabled() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        val connection = Proxy.newProxyInstance(HubConnection::class.java.classLoader, arrayOf(HubConnection::class.java)) { _, method, _ ->
            when (method.name) {
                "getState" -> MutableStateFlow(ConnectionState.WaitingForNetwork)
                "getCurrentHello" -> MutableStateFlow<SocketHello?>(null)
                "getEvents" -> emptyFlow<Any>()
                else -> error("unexpected: ${method.name}")
            }
        } as HubConnection
        val transport = object : PhoneToolsTransport {
            override val calls = emptyFlow<PhoneToolCall>()
            override fun discardPending() = Unit
            override fun register(deviceId: String, deviceName: String, simulator: Boolean, tools: List<PhoneToolSpec>) = true
            override fun result(callId: String, result: PhoneToolResult) = true
        }
        val runtime = PhoneToolsRuntime(app, HubScope("hub-ui-${UUID.randomUUID()}", "one"), "dev-ui", connection, transport, scope)
        val navigator = object : Navigator {
            override fun navigate(key: NavKey) = Unit
            override fun back() = Unit
            override fun selectTab(tab: AppTab) = Unit
        }

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                PhoneToolsScreen(runtime, navigator)
            }
        }
        rule.waitForIdle()

        val masterTitle = app.getString(R.string.phonetools_control_title)
        val a11yTitle = app.getString(R.string.phonetools_control_perm_a11y_title)
        val notifTitle = app.getString(R.string.phonetools_control_perm_notif_title)
        val overlayTitle = app.getString(R.string.phonetools_control_perm_overlay_title)
        val postNotifTitle = app.getString(R.string.phonetools_control_perm_post_notif_title)
        val otpTitle = app.getString(R.string.phonetools_control_gate_otp_title)
        val payTitle = app.getString(R.string.phonetools_control_gate_payment_title)

        // Default OFF: permission guides and safety gate toggles are hidden.
        rule.onNodeWithText(masterTitle).assertExists().assertIsOff()
        rule.onNodeWithText(a11yTitle).assertDoesNotExist()
        rule.onNodeWithText(postNotifTitle).assertDoesNotExist()
        rule.onNodeWithText(payTitle).assertDoesNotExist()

        // Toggle master switch ON -> shows 4 permission guides + 2 safety gates (both ON by default).
        rule.onNodeWithText(masterTitle).performClick()
        rule.waitForIdle()
        assertTrue(runtime.settings.remoteControlEnabled.value)
        rule.onNodeWithText(masterTitle).assertIsOn()
        rule.onNodeWithText(a11yTitle).assertExists()
        rule.onNodeWithText(notifTitle).assertExists()
        rule.onNodeWithText(overlayTitle).assertExists()
        rule.onNodeWithText(postNotifTitle).assertExists()
        rule.onNodeWithText(otpTitle).assertExists().assertIsOn()
        rule.onNodeWithText(payTitle).assertExists().assertIsOn()

        // Payment block gate is toggleable anytime.
        rule.onNodeWithText(payTitle).performClick()
        rule.waitForIdle()
        assertFalse(runtime.settings.blockRealPayment.value)
        rule.onNodeWithText(payTitle).assertIsOff()

        runtime.close()
    }

    @Test
    fun backgroundVirtualDisplayShowsLoopbackTcpBadgeAwaitingAuthPromptAndReconnectAction() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        val uiState = mutableStateOf(
            PrivilegedShellUiState(
                status = PrivilegedShellStatus.Failed,
                backend = "none",
                wirelessPaired = true,
                error = PrivilegedShellError.NoWifi,
            ),
        )
        var reconnectClicks = 0

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                BackgroundVirtualDisplayContent(
                    ui = uiState.value,
                    onReconnect = { reconnectClicks++ },
                )
            }
        }
        rule.waitForIdle()

        // 1. No Wi-Fi + loopback unavailable shows updated guidance mentioning adb tcpip 5555 and clickable Reconnect.
        rule.onNodeWithText(app.getString(R.string.phonetools_control_vd_err_no_wifi)).assertExists()
        rule.onNodeWithText(app.getString(R.string.phonetools_control_vd_reconnect)).assertExists().assertIsEnabled().performClick()
        rule.waitForIdle()
        assertTrue(reconnectClicks == 1)

        // 2. Waiting for first-time loopback ADB authorization dialog shows clear prompt hint.
        uiState.value = PrivilegedShellUiState(
            status = PrivilegedShellStatus.AwaitingAuthorization,
            backend = "none",
            wirelessPaired = true,
            loopbackTcpPort = 5555,
        )
        rule.waitForIdle()
        rule.onNodeWithText(app.getString(R.string.phonetools_control_vd_status_awaiting_auth)).assertExists()
        rule.onNodeWithText(app.getString(R.string.phonetools_control_vd_awaiting_auth_hint)).assertExists()

        // 3. Connected via loopback TCP ADB displays dedicated Active · Local ADB (127.0.0.1) badge.
        uiState.value = PrivilegedShellUiState(
            status = PrivilegedShellStatus.Running,
            backend = "builtin_loopback_tcp_adb",
            wirelessPaired = true,
            loopbackTcpAuthorized = true,
            loopbackTcpPort = 5555,
        )
        rule.waitForIdle()
        rule.onNodeWithText(app.getString(R.string.phonetools_control_vd_status_loopback_tcp)).assertExists()
    }

    @Test
    fun embeddedPermissionsSummaryCollapsesAndSafePauseActionDrivesController() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        val connection = Proxy.newProxyInstance(HubConnection::class.java.classLoader, arrayOf(HubConnection::class.java)) { _, method, _ ->
            when (method.name) {
                "getState" -> MutableStateFlow(ConnectionState.WaitingForNetwork)
                "getCurrentHello" -> MutableStateFlow<SocketHello?>(null)
                "getEvents" -> emptyFlow<Any>()
                else -> error("unexpected: ${method.name}")
            }
        } as HubConnection
        val transport = object : PhoneToolsTransport {
            override val calls = emptyFlow<PhoneToolCall>()
            override fun discardPending() = Unit
            override fun register(deviceId: String, deviceName: String, simulator: Boolean, tools: List<PhoneToolSpec>) = true
            override fun result(callId: String, result: PhoneToolResult) = true
        }
        val runtime = PhoneToolsRuntime(app, HubScope("hub-ui-sp-${UUID.randomUUID()}", "one"), "dev-ui-sp", connection, transport, scope)
        val navigator = object : Navigator {
            override fun navigate(key: NavKey) = Unit
            override fun back() = Unit
            override fun selectTab(tab: AppTab) = Unit
        }
        val safePauseFlow = MutableStateFlow(
            SafePauseStatus(
                paused = false,
                phoneControlAccessibilityEnabled = true,
                capsuleKeeperAccessibilityEnabled = false,
            ),
        )
        var pauseCalls = 0
        var restoreCalls = 0
        var devOptionsCalls = 0
        val fakeSafePause = object : SafePauseController {
            override val status = safePauseFlow
            override fun refresh() = safePauseFlow.value
            override fun pause(): SafePauseStatus {
                pauseCalls += 1
                val next = safePauseFlow.value.copy(
                    paused = true,
                    pausedAtMillis = 1L,
                    phoneControlAccessibilityEnabled = false,
                    wirelessAdbOutcome = WirelessAdbPauseOutcome.DisabledViaLoopbackAdb,
                )
                safePauseFlow.value = next
                return next
            }
            override fun clearPauseState(): SafePauseStatus {
                val next = safePauseFlow.value.copy(
                    paused = false,
                    pausedAtMillis = 0L,
                    wirelessAdbOutcome = WirelessAdbPauseOutcome.NotAttempted,
                )
                safePauseFlow.value = next
                return next
            }
            override fun resumeAndOpenAccessibilitySettings(): SafePauseStatus {
                restoreCalls += 1
                return clearPauseState()
            }
            override fun setDisableWirelessAdbOnPause(enabled: Boolean): SafePauseStatus {
                val next = safePauseFlow.value.copy(disableWirelessAdbOnPause = enabled)
                safePauseFlow.value = next
                return next
            }
            override fun openDeveloperOptions() {
                devOptionsCalls += 1
            }
        }

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Brief) {
                PhoneToolsScreen(runtime, navigator, fakeSafePause)
            }
        }
        rule.waitForIdle()

        val masterTitle = app.getString(R.string.phonetools_control_title)
        val a11yTitle = app.getString(R.string.phonetools_control_perm_a11y_title)

        // Master OFF: summary row and permissions are hidden.
        rule.onNodeWithTag("phonetools-perms-summary-row").assertDoesNotExist()
        rule.onNodeWithTag("phonetools-safe-pause-row").assertDoesNotExist()

        // Master ON: auto-expands because permissions are missing; embedded Safe Pause is visible.
        rule.onNodeWithText(masterTitle).performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("phonetools-perms-summary-row").assertExists()
        rule.onNodeWithTag("phonetools-safe-pause-action").assertExists().performClick()
        rule.waitForIdle()
        assertTrue(pauseCalls == 1)

        // Wireless ADB sub-toggle is visible inside the Safe Pause section.
        rule.onNodeWithTag("phonetools-safe-pause-adb-toggle").assertExists()

        // After pausing, wireless ADB hint + Developer Options + Restore buttons are shown.
        rule.onNodeWithTag("phonetools-safe-pause-adb-hint").assertExists()
        rule.onNodeWithTag("phonetools-safe-pause-dev-options").assertExists().performClick()
        rule.waitForIdle()
        assertTrue(devOptionsCalls == 1)

        rule.onNodeWithTag("phonetools-safe-pause-restore").assertExists().performClick()
        rule.waitForIdle()
        assertTrue(restoreCalls == 1)

        // Clicking summary row collapses the 4 permissions; clicking again re-expands them.
        rule.onNodeWithTag("phonetools-perms-summary-row").performClick()
        rule.waitForIdle()
        rule.onNodeWithText(a11yTitle).assertDoesNotExist()

        rule.onNodeWithTag("phonetools-perms-summary-row").performClick()
        rule.waitForIdle()
        rule.onNodeWithText(a11yTitle).assertExists()

        runtime.close()
    }
}
