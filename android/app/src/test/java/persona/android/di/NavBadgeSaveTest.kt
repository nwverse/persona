package persona.android.di

import androidx.test.core.app.ApplicationProvider
import androidx.work.testing.WorkManagerTestInitHelper
import java.net.InetAddress
import java.security.Security
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.mockwebserver.SocketPolicy
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import persona.android.PersonaApp
import persona.core.contracts.Endpoint
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.ExtensionManagement
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.data.HubCredentials
import persona.core.data.HubDataStore
import persona.core.data.ScopedHubData
import persona.core.data.StoredScope
import persona.core.data.addPairedHub
import persona.core.hub.HeartbeatPolicy
import persona.core.hub.HubConnectionConfig
import persona.core.hub.HubFailure
import persona.core.hub.HubNetwork
import persona.core.hub.OkHttpHubConnection

/** "Show badge in navigation" (#53043) through the app's own extension service, when its hub is left during the save. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], application = PersonaApp::class, shadows = [ShadowConnectionRuntimePersonaApp::class])
class NavBadgeSaveTest {
    private val app: PersonaApp = ApplicationProvider.getApplicationContext()

    /** A paired hub, selected, with [answer] to the save; [block] gets the save's outcome once the hub has the request. */
    private fun withSave(answer: MockResponse, block: suspend (ConnectionRuntime, suspend () -> Result<Any>) -> Unit) = runBlocking<Unit> {
        WorkManagerTestInitHelper.initializeTestWorkManager(app)
        Security.removeProvider("AndroidKeyStore")
        Security.addProvider(FakeAndroidKeyStoreProvider())
        val asked = CountDownLatch(1)
        val server = MockWebServer().apply {
            dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest): MockResponse = when (request.path.orEmpty().substringBefore('?')) {
                    "/api/v1/health" -> MockResponse().setBody("""{"ok":true,"hub_id":"home-hub"}""")
                    "/api/v1/ws" -> MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onOpen(webSocket: WebSocket, response: Response) {
                            webSocket.send("""{"type":"hello","hub_id":"home-hub","features":[],"endpoints":[]}""")
                        }
                    })
                    "/api/v1/extensions/calendar/-/nav-badge" -> answer.also { asked.countDown() }
                    else -> MockResponse().setResponseCode(404)
                }
            }
            start(InetAddress.getLoopbackAddress(), 0)
        }
        val runtime = ConnectionRuntime(app)
        val parent = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        val store = HubDataStore(app, parent) { _, _ -> NoMessages }
        val connection = OkHttpHubConnection(
            HubConnectionConfig("home-hub", null, "synthetic-device", listOf(Endpoint(server.url("/").toString(), "lan")), "test"),
            HubNetwork("synthetic-network"))
        try {
            runtime.field("dataStore").set(runtime, store) // its own opens a group only while pairing
            val scope = store.storeHub(HubCredentials("https://home-hub.invalid", "home-hub", null, emptyList(), "synthetic-token"))
            store.change { it.addPairedHub(StoredScope.of(scope), null, 1) { "g00000001" } }
            val data = store.openGroup(scope, scope)
            val group = GroupRuntime(checkNotNull(store.registry().group("g00000001")), null, app,
                GroupConnectionSettings("test", JsonPrimitive(1), buildJsonObject { }, HeartbeatPolicy(), 1_000), runtime)
            group.field("data").set(group, data)
            group.field("live").set(group, connection)
            runtime.state<List<GroupRuntime>>("mutableGroups").value = listOf(group)
            runtime.state<ScopedHubData?>("current").value = data
            withTimeout(8_000) { connection.state.first { it == ConnectionState.Online } }

            val extensions: ExtensionManagement = MachineManagementModule.extensions(runtime, app)
            val save = parent.async { runCatching<Any> { extensions.setNavBadge("calendar", false) } }
            assertTrue("The save did not reach the hub", asked.await(8, TimeUnit.SECONDS))
            block(runtime) { withTimeout(8_000) { save.await() } }
        } finally {
            connection.close()
            val _ = runCatching { store.close() }
            parent.cancel()
            server.close()
            Security.removeProvider("AndroidKeyStore")
            app.scope.cancel()
        }
    }

    private fun Any.field(name: String) = javaClass.getDeclaredField(name).apply { isAccessible = true }

    @Suppress("UNCHECKED_CAST")
    private fun <T> ConnectionRuntime.state(name: String) = field(name).get(this) as MutableStateFlow<T>

    @Test fun refusedByTheSelectedHubItIsAFailure() = withSave(MockResponse().setResponseCode(503)) { _, outcome ->
        assertEquals(503, (outcome().exceptionOrNull() as? HubFailure)?.status)
    }

    // Signing out ends the call itself while the shell may still be on screen: a failure would be told on the pairing page.
    @Test fun endedBySigningOutItIsNotAFailure() = withSave(MockResponse().setSocketPolicy(SocketPolicy.NO_RESPONSE)) { runtime, outcome ->
        runtime.unpair()
        val error = outcome().exceptionOrNull()
        assertTrue("$error", error is CancellationException)
    }

    @Test fun refusedAfterAnotherHubWasSelectedItIsNotAFailure() =
        withSave(MockResponse().setResponseCode(503).setHeadersDelay(1, TimeUnit.SECONDS)) { runtime, outcome ->
            runtime.state<ScopedHubData?>("current").value = null
            val error = outcome().exceptionOrNull()
            assertTrue("$error", error is CancellationException)
        }
}

private object NoMessages : MessageTransport {
    override val readyToSend = MutableStateFlow(false)
    override val supportsClientOps = false
    override suspend fun send(request: MessageRequest): MessageTransportResult = error("No message is sent here")
}
