package persona.core.hub

import java.net.InetAddress
import java.security.MessageDigest
import java.util.Base64
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Endpoint
import persona.core.contracts.api.ConnectionState

/**
 * Verifies the live [OkHttpHubConnection] path of [HttpExtensionManagement.revokeImpliedEvents]:
 * uncoded 403 refusals fail closed without revoking the pairing, 200 refreshes `can_revoke_implied_events`,
 * and 401 still revokes the pairing.
 */
class HttpExtensionImpliedEventsConnectionTest {
    @Test fun restricted403OnRevokeDoesNotRevokePairingWhile401StillDoes(): Unit = runBlocking {
        val certificate = HeldCertificate.Builder().commonName("example.com").build()
        val revokeResponse = AtomicReference(MockResponse().setResponseCode(403).setBody("""{"error":"read-only device"}"""))

        mockServer(certificate) { request ->
            when (request.requestUrl?.encodedPath) {
                "/api/v1/extensions/implied-ext/-/" -> MockResponse().setBody(
                    """{"id":"implied-ext","name":"Implied","kind":"events","status":"running","can_revoke_implied_events":true,"permissions":[{"key":"implied_events","title":"Kept from before"}]}""",
                )
                "/api/v1/extensions/implied-ext/-/implied-events" -> revokeResponse.get()
                else -> MockResponse().setResponseCode(404)
            }
        }.use { hub ->
            connect(certificate, hub).use { conn ->
                val api = HttpExtensionManagement(conn, flowOf(true))

                // Detail exposes the authoritative server affordance with no /auth/tokens probe.
                val before = api.extension("implied-ext")
                assertTrue(before.canRevokeImpliedEvents)

                // Uncoded 403 on DELETE …/-/implied-events surfaces HubFailure(403) without revoking pairing.
                val forbidden = runCatching { api.revokeImpliedEvents("implied-ext") }.exceptionOrNull() as HubFailure
                assertEquals(403, forbidden.status)
                assertNotEquals(ConnectionState.Revoked, conn.state.value)

                // Successful revoke refreshes the detail and clears can_revoke_implied_events.
                revokeResponse.set(
                    MockResponse().setBody("""{"id":"implied-ext","name":"Implied","kind":"events","status":"running","permissions":[]}"""),
                )
                val after = api.revokeImpliedEvents("implied-ext")
                assertFalse(after.canRevokeImpliedEvents)

                // 401 must still revoke the pairing so credential expiry is never weakened.
                revokeResponse.set(MockResponse().setResponseCode(401).setBody("""{"error":"revoked","code":"invalid_token"}"""))
                val unauthorized = runCatching { api.revokeImpliedEvents("implied-ext") }.exceptionOrNull() as HubFailure
                assertEquals(401, unauthorized.status)
                assertEquals(ConnectionState.Revoked, withTimeout(5_000) { conn.state.first { it == ConnectionState.Revoked } })
            }
        }
    }

    private suspend fun connect(certificate: HeldCertificate, hub: MockWebServer): OkHttpHubConnection {
        val endpoint = Endpoint(
            hub.url("/").newBuilder().host(InetAddress.getLoopbackAddress().hostAddress!!).build().toString(),
            "lan",
        )
        val fp = Base64.getUrlEncoder().withoutPadding().encodeToString(
            MessageDigest.getInstance("SHA-256").digest(certificate.certificate.publicKey.encoded),
        )
        val conn = OkHttpHubConnection(
            HubConnectionConfig("test-hub", fp, "test-token", listOf(endpoint), "test"),
            HubNetwork("offline", available = false),
        )
        conn.updateNetwork(HubNetwork("lan"))
        withTimeout(5_000) { conn.currentHello.first { it != null } }
        return conn
    }

    private fun mockServer(
        certificate: HeldCertificate,
        handler: (RecordedRequest) -> MockResponse,
    ): MockWebServer = MockWebServer().apply {
        useHttps(HandshakeCertificates.Builder().heldCertificate(certificate).build().sslSocketFactory(), false)
        dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                if (request.path == "/api/v1/health") return MockResponse().setBody("""{"ok":true,"hub_id":"test-hub"}""")
                if (request.requestUrl?.encodedPath == "/api/v1/ws") {
                    return MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onOpen(webSocket: WebSocket, response: Response) {
                            webSocket.send("""{"type":"hello","hub_id":"test-hub","features":["extension_manager"]}""")
                        }
                    })
                }
                return handler(request)
            }
        }
        start(InetAddress.getLoopbackAddress(), 0)
    }
}
