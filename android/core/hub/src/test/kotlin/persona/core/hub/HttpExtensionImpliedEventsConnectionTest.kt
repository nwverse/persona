package persona.core.hub

import java.net.InetAddress
import java.security.MessageDigest
import java.util.Base64
import java.util.concurrent.atomic.AtomicInteger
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
 * Verifies the live [OkHttpHubConnection] path of [HttpExtensionManagement.hasFullDeviceRights] and
 * [HttpExtensionManagement.revokeImpliedEvents]: restricted 403 refusals fail closed without revoking the pairing,
 * read-only socket hellos short-circuit before calling `/api/v1/auth/tokens`, and 401 still revokes the pairing.
 */
class HttpExtensionImpliedEventsConnectionTest {
    @Test fun restricted403OnTokensOrRevokeDoesNotRevokePairingWhile401StillDoes(): Unit = runBlocking {
        val certificate = HeldCertificate.Builder().commonName("example.com").build()
        val tokensResponse = AtomicReference(MockResponse().setResponseCode(403).setBody("""{"error":"full device access required"}"""))
        val revokeResponse = AtomicReference(MockResponse().setResponseCode(403).setBody("""{"error":"read-only device"}"""))

        mockServer(certificate, readOnlyHello = false) { request ->
            when (request.requestUrl?.encodedPath) {
                "/api/v1/auth/tokens" -> tokensResponse.get()
                "/api/v1/extensions/implied-ext/-/implied-events" -> revokeResponse.get()
                else -> MockResponse().setResponseCode(404)
            }
        }.use { hub ->
            connect(certificate, hub).use { conn ->
                val api = HttpExtensionManagement(conn, flowOf(true))

                // Answer-only / uncoded 403 on GET /api/v1/auth/tokens fails closed without revoking pairing.
                assertFalse(api.hasFullDeviceRights())
                assertNotEquals(ConnectionState.Revoked, conn.state.value)

                // Uncoded 403 on DELETE …/-/implied-events surfaces HubFailure(403) without revoking pairing.
                val forbidden = runCatching { api.revokeImpliedEvents("implied-ext") }.exceptionOrNull() as HubFailure
                assertEquals(403, forbidden.status)
                assertNotEquals(ConnectionState.Revoked, conn.state.value)

                // Full-rights response succeeds on the same live connection.
                tokensResponse.set(MockResponse().setBody("""{"tokens":[{"id":"d1","role":"full"}],"current":"d1"}"""))
                assertTrue(api.hasFullDeviceRights())

                // 401 must still revoke the pairing so credential expiry is never weakened.
                revokeResponse.set(MockResponse().setResponseCode(401).setBody("""{"error":"revoked","code":"invalid_token"}"""))
                val unauthorized = runCatching { api.revokeImpliedEvents("implied-ext") }.exceptionOrNull() as HubFailure
                assertEquals(401, unauthorized.status)
                assertEquals(ConnectionState.Revoked, withTimeout(5_000) { conn.state.first { it == ConnectionState.Revoked } })
            }
        }
    }

    @Test fun readOnlySocketHelloShortCircuitsFullDeviceRightsProbe(): Unit = runBlocking {
        val certificate = HeldCertificate.Builder().commonName("example.com").build()
        val tokenProbeCalls = AtomicInteger(0)

        mockServer(certificate, readOnlyHello = true) { request ->
            if (request.requestUrl?.encodedPath == "/api/v1/auth/tokens") {
                tokenProbeCalls.incrementAndGet()
                MockResponse().setBody("""{"tokens":[],"current":""}""")
            } else {
                MockResponse().setResponseCode(404)
            }
        }.use { hub ->
            connect(certificate, hub).use { conn ->
                val api = HttpExtensionManagement(conn, flowOf(true))
                assertFalse(api.hasFullDeviceRights())
                assertEquals(0, tokenProbeCalls.get())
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
        readOnlyHello: Boolean,
        handler: (RecordedRequest) -> MockResponse,
    ): MockWebServer = MockWebServer().apply {
        useHttps(HandshakeCertificates.Builder().heldCertificate(certificate).build().sslSocketFactory(), false)
        dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                if (request.path == "/api/v1/health") return MockResponse().setBody("""{"ok":true,"hub_id":"test-hub"}""")
                if (request.requestUrl?.encodedPath == "/api/v1/ws") {
                    return MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onOpen(webSocket: WebSocket, response: Response) {
                            val ro = if (readOnlyHello) ""","read_only":true""" else ""
                            webSocket.send("""{"type":"hello","hub_id":"test-hub","features":["extension_manager"]$ro}""")
                        }
                    })
                }
                return handler(request)
            }
        }
        start(InetAddress.getLoopbackAddress(), 0)
    }
}
