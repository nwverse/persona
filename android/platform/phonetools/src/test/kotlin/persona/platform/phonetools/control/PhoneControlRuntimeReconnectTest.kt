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
 * Reconnection registration contract for [PhoneControlRuntime]:
 * - Re-registers the `phone_control` `device.relay` channel on every authenticated [SocketHello]
 *   generation (`1 -> null -> 2` and direct `1 -> 2`), even when [HubConnection.state] stays
 *   [ConnectionState.Online] throughout a grace-period reconnect or blue-green hub cutover.
 * - Does not spam duplicate registrations for an unchanged [SocketHello], and unregisters cleanly
 *   when remote control is disabled.
 */
@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class PhoneControlRuntimeReconnectTest {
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
        initialHello: SocketHello? = SocketHello(1L, Hello()),
    ) : HubConnection {
        override val state = MutableStateFlow(initialState)
        override val currentHello = MutableStateFlow(initialHello)
        override val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 16)
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = true
    }

    private fun readySnapshot(masterEnabled: () -> Boolean) = object : DeviceControlStateProvider {
        override fun snapshot(): DeviceControlSnapshot = DeviceControlSnapshot(
            masterEnabled = masterEnabled(),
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
            safetyPolicy = SafetyGateConfig(),
        )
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
            deviceId = "dev-reconnect",
            settings = settings,
            connection = connection,
            transport = transport,
            parentScope = scope,
            deviceStateProviderOverride = readySnapshot { settings.remoteControlEnabled.value },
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
    fun reregistersOnGracePeriodReconnectNullThenNextGenerationWhileStateStaysOnline() = runTest {
        val connection = FakeConnection(
            initialState = ConnectionState.Online,
            initialHello = SocketHello(1L, Hello()),
        )
        val transport = FakeRelayTransport { connection.currentHello.value?.generation }
        val scope = CoroutineScope(coroutineContext + SupervisorJob())
        val (runtime, settings) = createRuntime(scope, transport, connection, "pc-reconnect-grace")
        settings.setRemoteControlEnabled(true)
        advanceUntilIdle()

        assertEquals(1, transport.attempts.count { it.generation == 1L })
        assertEquals(PhoneControlRuntime.CHANNEL, transport.attempts.single().registration.channel)

        // Simulate grace-period fast reconnect / Hub blue-green cutover:
        // connection.state stays Online the whole time while currentHello cycles 1 -> null -> 2.
        connection.currentHello.value = null
        runCurrent()
        assertEquals(ConnectionState.Online, connection.state.value)
        assertTrue(transport.unregistrations.isEmpty())

        connection.currentHello.value = SocketHello(2L, Hello())
        advanceUntilIdle()
        assertEquals(ConnectionState.Online, connection.state.value)
        assertEquals(1, transport.attempts.count { it.generation == 1L })
        assertEquals(1, transport.attempts.count { it.generation == 2L })
        assertEquals(2, transport.attempts.size)

        runtime.close()
        scope.cancel()
    }

    @Test
    fun reregistersOnDirectGenerationAdvanceWhileStateStaysOnline() = runTest {
        val connection = FakeConnection(
            initialState = ConnectionState.Online,
            initialHello = SocketHello(1L, Hello()),
        )
        val transport = FakeRelayTransport { connection.currentHello.value?.generation }
        val scope = CoroutineScope(coroutineContext + SupervisorJob())
        val (runtime, settings) = createRuntime(scope, transport, connection, "pc-reconnect-direct")
        settings.setRemoteControlEnabled(true)
        advanceUntilIdle()
        assertEquals(1, transport.attempts.count { it.generation == 1L })

        // Direct generation jump 1 -> 2 (e.g. StateFlow conflated intermediate null).
        connection.currentHello.value = SocketHello(2L, Hello())
        advanceUntilIdle()
        assertEquals(ConnectionState.Online, connection.state.value)
        assertEquals(1, transport.attempts.count { it.generation == 2L })
        assertEquals(2, transport.attempts.size)

        // Advancing virtual time with unchanged SocketHello(2) does not spam duplicate registrations.
        advanceTimeBy(10_000L)
        runCurrent()
        assertEquals(2, transport.attempts.size)

        // Disabling remote control sends unregister once.
        settings.setRemoteControlEnabled(false)
        advanceUntilIdle()
        assertEquals(listOf(PhoneControlRuntime.CHANNEL), transport.unregistrations)

        runtime.close()
        scope.cancel()
    }
}
