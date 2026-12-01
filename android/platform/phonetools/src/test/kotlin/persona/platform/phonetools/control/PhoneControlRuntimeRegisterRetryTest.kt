package persona.platform.phonetools.control

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.emptyFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestDispatcher
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Hello
import persona.core.contracts.HubScope
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DeviceRelayCall
import persona.core.contracts.api.DeviceRelayCancel
import persona.core.contracts.api.DeviceRelayChannelRegistration
import persona.core.contracts.api.DeviceRelayResult
import persona.core.contracts.api.DeviceRelayTransport
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.SocketHello
import persona.platform.phonetools.PhoneToolSettings
import kotlin.coroutines.ContinuationInterceptor

/**
 * Bounded retry contract for [PhoneControlRuntime] `device_relay_register` sends:
 * - Retries on `false` return with bounded virtual-clock backoff (`250ms -> 500ms -> 1000ms`, max 3 retries)
 *   and converges immediately once `transport.register` returns `true`.
 * - Never marks registration as active (`lastRegisteredEnabled`) when `transport.register` only returned `false`.
 * - Cancels pending retries immediately when config changes, `currentHello` drops to `null`, a new
 *   generation arrives, or `runtime.close()` is called.
 */
@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class PhoneControlRuntimeRegisterRetryTest {
    private data class RegisterAttempt(
        val generation: Long?,
        val registration: DeviceRelayChannelRegistration,
        val accepted: Boolean,
    )

    private class FakeRelayTransport(
        private val currentGeneration: () -> Long?,
    ) : DeviceRelayTransport {
        val attempts = mutableListOf<RegisterAttempt>()
        val unregistrations = mutableListOf<String>()
        var registerHandler: (DeviceRelayChannelRegistration) -> Boolean = { true }

        override fun callsFor(channel: String): Flow<DeviceRelayCall> = emptyFlow()
        override fun cancelsFor(channel: String): Flow<DeviceRelayCancel> = emptyFlow()
        override fun discardPending(channel: String) = Unit

        override fun register(registration: DeviceRelayChannelRegistration): Boolean {
            val accepted = registerHandler(registration)
            val _ = attempts.add(RegisterAttempt(currentGeneration(), registration, accepted))
            return accepted
        }

        override fun unregister(channel: String): Boolean {
            val _ = unregistrations.add(channel)
            return true
        }

        override fun result(channel: String, callId: String, result: DeviceRelayResult): Boolean = true
    }

    private class FakeConnection(
        initialState: ConnectionState = ConnectionState.Online,
        initialHello: SocketHello? = null,
    ) : HubConnection {
        override val state = MutableStateFlow(initialState)
        override val currentHello = MutableStateFlow(initialHello)
        override val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 16)
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = true
    }

    private fun createRuntime(
        scope: CoroutineScope,
        transport: FakeRelayTransport,
        connection: FakeConnection,
        hubId: String,
    ): Pair<PhoneControlRuntime, PhoneToolSettings> {
        val scheduler = (scope.coroutineContext[ContinuationInterceptor] as TestDispatcher).scheduler
        Dispatchers.setMain(StandardTestDispatcher(scheduler))
        val context = ApplicationProvider.getApplicationContext<Context>()
        val settings = PhoneToolSettings(context, HubScope(hubId, "gen-1"), scope)
        val runtime = PhoneControlRuntime(
            context = context,
            deviceId = "dev-retry",
            settings = settings,
            connection = connection,
            transport = transport,
            parentScope = scope,
            deviceStateProviderOverride = object : DeviceControlStateProvider {
                override fun snapshot(): DeviceControlSnapshot = DeviceControlSnapshot(
                    masterEnabled = settings.remoteControlEnabled.value,
                    interactive = true,
                    keyguardShowing = false,
                    deviceLocked = false,
                    secure = false,
                    helperAvailable = true,
                    userUnlocked = true,
                    virtualDisplayActive = false,
                    overlayActive = false,
                    residentConnection = true,
                    permissions = PhoneControlPermissions(
                        accessibility = true,
                        notificationListener = true,
                        overlay = true,
                        batteryOptimizationIgnored = true,
                        postNotifications = true,
                    ),
                    safetyPolicy = SafetyGateConfig(
                        allowNotificationOtpAutoLogin = settings.allowNotificationOtpAutoLogin.value,
                        blockRealPayment = settings.blockRealPayment.value,
                    ),
                )
            },
            permissionsProvider = {
                PhoneControlPermissions(
                    accessibility = true,
                    notificationListener = true,
                    overlay = true,
                    postNotifications = true,
                    batteryOptimizationIgnored = true,
                )
            },
        )
        return runtime to settings
    }

    @After
    fun tearDown() {
        PhoneControlGateState.resetForShutdown()
        Dispatchers.resetMain()
    }

    @Test
    fun retriesWithBoundedBackoffAndConvergesWhenRegisterReturnsTrue() = runTest {
        val connection = FakeConnection(initialState = ConnectionState.Online, initialHello = null)
        val transport = FakeRelayTransport { connection.currentHello.value?.generation }
        var remainingFailures = 2
        transport.registerHandler = {
            if (remainingFailures > 0) {
                remainingFailures -= 1
                false
            } else {
                true
            }
        }
        val scope = CoroutineScope(coroutineContext + SupervisorJob())
        val (runtime, settings) = createRuntime(scope, transport, connection, "pc-retry-converge")
        settings.setRemoteControlEnabled(true)
        advanceUntilIdle()
        assertTrue(transport.attempts.isEmpty())

        // Initial attempt at t=0 fails.
        connection.currentHello.value = SocketHello(1L, Hello())
        runCurrent()
        assertEquals(1, transport.attempts.size)
        assertEquals(false, transport.attempts[0].accepted)

        // First retry at +250ms also fails.
        advanceTimeBy(249L)
        runCurrent()
        assertEquals(1, transport.attempts.size)
        advanceTimeBy(1L)
        runCurrent()
        assertEquals(2, transport.attempts.size)
        assertEquals(false, transport.attempts[1].accepted)

        // Second retry at +500ms succeeds; no further retries afterwards.
        advanceTimeBy(500L)
        runCurrent()
        assertEquals(3, transport.attempts.size)
        assertEquals(true, transport.attempts[2].accepted)

        advanceTimeBy(5_000L)
        runCurrent()
        assertEquals(3, transport.attempts.size)

        // Closing after successful registration sends unregister once.
        runtime.close()
        assertEquals(listOf(PhoneControlRuntime.CHANNEL), transport.unregistrations)
        scope.cancel()
    }

    @Test
    fun persistentFailureIsBoundedAndCancelsOnHelloDropAdvanceConfigChangeOrClose() = runTest {
        val connection = FakeConnection(initialState = ConnectionState.Online, initialHello = null)
        val transport = FakeRelayTransport { connection.currentHello.value?.generation }
        transport.registerHandler = { false }
        val scope = CoroutineScope(coroutineContext + SupervisorJob())
        val (runtime, settings) = createRuntime(scope, transport, connection, "pc-retry-bounded")
        settings.setRemoteControlEnabled(true)
        advanceUntilIdle()

        // Part 1: persistent failure is bounded to 1 initial + 3 retries = 4 attempts total.
        connection.currentHello.value = SocketHello(1L, Hello())
        advanceTimeBy(10_000L)
        runCurrent()
        assertEquals(4, transport.attempts.count { it.generation == 1L })

        // Because every attempt returned false, lastRegisteredEnabled must remain false:
        // disabling master switch must NOT emit a spurious unregister.
        settings.setRemoteControlEnabled(false)
        advanceUntilIdle()
        assertTrue(transport.unregistrations.isEmpty())

        // Re-enable for cancellation checks.
        settings.setRemoteControlEnabled(true)
        advanceUntilIdle()
        transport.attempts.clear()

        // Part 2: drop to null mid-backoff cancels pending retry for generation 2.
        connection.currentHello.value = SocketHello(2L, Hello())
        runCurrent()
        assertEquals(1, transport.attempts.count { it.generation == 2L })
        advanceTimeBy(100L)
        connection.currentHello.value = null
        advanceTimeBy(5_000L)
        runCurrent()
        assertEquals(1, transport.attempts.count { it.generation == 2L })

        // Part 3: generation advance 3 -> 4 mid-backoff cancels gen 3 and starts fresh on gen 4.
        transport.attempts.clear()
        connection.currentHello.value = SocketHello(3L, Hello())
        runCurrent()
        assertEquals(1, transport.attempts.count { it.generation == 3L })
        advanceTimeBy(100L)
        transport.registerHandler = { true }
        connection.currentHello.value = SocketHello(4L, Hello())
        advanceUntilIdle()
        assertEquals(1, transport.attempts.count { it.generation == 3L })
        assertEquals(1, transport.attempts.count { it.generation == 4L })

        // Part 4: config change mid-backoff cancels old retry and sends updated registration;
        // runtime.close() mid-backoff cancels remaining retries without spurious unregister.
        transport.attempts.clear()
        transport.registerHandler = { false }
        connection.currentHello.value = SocketHello(5L, Hello())
        runCurrent()
        assertEquals(1, transport.attempts.count { it.generation == 5L })
        advanceTimeBy(100L)
        settings.setAllowNotificationOtpAutoLogin(false)
        runCurrent()
        assertEquals(2, transport.attempts.count { it.generation == 5L })
        // At +150ms (would have been +250ms for attempt 1), attempt 1's cancelled retry must NOT fire.
        advanceTimeBy(150L)
        runCurrent()
        assertEquals(2, transport.attempts.count { it.generation == 5L })
        // At +100ms more (+250ms since config change), attempt 2's first retry fires.
        advanceTimeBy(100L)
        runCurrent()
        assertEquals(3, transport.attempts.count { it.generation == 5L })
        runtime.close()
        advanceTimeBy(5_000L)
        runCurrent()
        assertEquals(3, transport.attempts.count { it.generation == 5L })
        assertTrue(transport.unregistrations.isEmpty())

        scope.cancel()
    }
}
