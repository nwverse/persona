package persona.spacepro.remote

import java.io.File
import java.io.IOException
import java.net.InetAddress
import java.net.Proxy
import java.security.MessageDigest
import java.time.Instant
import java.util.Base64
import java.util.concurrent.CountDownLatch
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import okhttp3.Dns
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import okio.Buffer
import okio.ByteString
import okio.ByteString.Companion.toByteString
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assume.assumeNotNull
import org.junit.Test
import persona.spacepro.state.HubWebAccess

class HubWebGatewayTest {
    private val loopback = InetAddress.getByName("127.0.0.1")
    private val browser = OkHttpClient.Builder().proxy(Proxy.NO_PROXY).dns(object : Dns {
        override fun lookup(hostname: String): List<InetAddress> {
            require(hostname == "127.0.0.1" || hostname.endsWith(".persona.localhost"))
            return listOf(loopback)
        }
    }).followRedirects(false).retryOnConnectionFailure(false).callTimeout(8, TimeUnit.SECONDS).build()

    private val assets = HubWebAssets { path ->
        if (path !in setOf("/", "/screen/fixture")) null else {
            val document = "<title>Persona fixture</title>".encodeToByteArray()
            HubWebAsset("text/html", document.size.toLong(), document.inputStream())
        }
    }
    private val testIdentity = "device-" + java.util.UUID.randomUUID()

    @After fun closeBrowser() {
        browser.dispatcher.cancelAll()
        browser.connectionPool.evictAll()
        browser.dispatcher.executorService.shutdown()
    }

    private fun hubUrl(hub: MockWebServer) = hub.url("/").newBuilder().host(loopback.hostAddress!!).build().toString()
    private fun open(hub: MockWebServer) = HubWebGateway.open(HubWebAccess(hubUrl(hub), testIdentity), assets)
    private fun request(gateway: HubWebGateway, path: String) = Request.Builder().url(gateway.origin + path)
        .header("Cookie", gateway.cookie.substringBefore(';'))
    private fun status(request: Request.Builder) = browser.newCall(request.build()).execute().use { it.code }
    private fun denied(status: Int) = assertTrue("Expected a client rejection, received $status", status in 400..499)

    @Test fun onlyTheWindowHoldingItsOwnCookieCanReadOrWrite() {
        MockWebServer().use { hub ->
            hub.start(loopback, 0)
            open(hub).use { first ->
                open(hub).use { second ->
                    assertNotEquals(first.origin, second.origin)
                    assertTrue(Regex("p-[0-9a-f]{32}\\.persona\\.localhost").matches(first.origin.toHttpUrl().host))
                    assertTrue(first.cookie.contains("HttpOnly", ignoreCase = true))
                    assertTrue(first.cookie.contains("SameSite=Strict", ignoreCase = true))
                    assertFalse(first.cookie.contains("domain=", ignoreCase = true))
                    assertFalse(first.cookie.contains("Max-Age", ignoreCase = true) || first.cookie.contains("Expires=", ignoreCase = true))
                    assertFalse(first.cookie.contains(testIdentity) || first.origin.contains(testIdentity))
                    for (route in listOf("/", "/screen/fixture")) {
                        val size = browser.newCall(request(first, route).build()).execute().use { response ->
                            assertEquals(200, response.code)
                            val document = response.body!!.bytes()
                            assertTrue(document.decodeToString().contains("Persona fixture"))
                            document.size
                        }
                        browser.newCall(request(first, route).head().build()).execute().use { response ->
                            assertEquals(200, response.code)
                            assertEquals(size.toString(), response.header("Content-Length"))
                            assertTrue(response.body!!.bytes().isEmpty())
                        }
                    }

                    val path = "/api/v1/sessions"
                    denied(status(Request.Builder().url(first.origin + path)))
                    denied(status(request(first, path).header("Cookie", second.cookie.substringBefore(';'))))
                    denied(status(request(first, path).header("Host", second.origin.toHttpUrl().host)))
                    denied(status(request(first, path).header("Origin", second.origin)))
                    denied(status(request(first, path).header("Origin", "null")))
                    denied(status(request(first, path).post("{}".toRequestBody())))
                    denied(status(request(first, path).post("{}".toRequestBody()).header("Origin", second.origin)))
                    for (operation in listOf("tokens", "browser-login/start", "browser-login/poll", "browser-login/confirm",
                        "password/start", "password/finish", "password/exchange")) {
                        assertEquals(403, status(request(first, "/api/v1/auth/$operation").header("Origin", first.origin)
                            .post("{}".toRequestBody("application/json".toMediaType()))))
                    }
                    assertEquals(0, hub.requestCount)
                }
            }
        }
    }

    @Test fun aPinnedHubReceivesOnlyItsPairedIdentityAndStreamsUnmodifiedBodies() {
        val cert = HeldCertificate.Builder().commonName("fixture hub").build()
        val fingerprint = Base64.getUrlEncoder().withoutPadding().encodeToString(
            MessageDigest.getInstance("SHA-256").digest(cert.certificate.publicKey.encoded),
        )
        MockWebServer().use { hub ->
            hub.useHttps(HandshakeCertificates.Builder().heldCertificate(cert).build().sslSocketFactory(), false)
            hub.start(loopback, 0)
            // Hubs behind a reverse proxy can have a non-root base path.
            val access = HubWebAccess(hubUrl(hub) + "persona/", testIdentity, hubFingerprint = fingerprint)
            HubWebGateway.open(access, assets).use { gateway ->
                val bytes = ByteArray(100_000) { (it % 251).toByte() }
                val excerpt = bytes.sliceArray(4..17)
                hub.enqueue(MockResponse().setResponseCode(206).setHeader("Content-Range", "bytes 4-17/100000")
                    .setHeader("Content-Type", "application/octet-stream").setBody(Buffer().write(excerpt)))
                val get = request(gateway, "/api/v1/files/sample?token=persona-native-session&part=1")
                    .header("Authorization", "Bearer persona-native-session").header("Range", "bytes=4-17")
                    .header("X-Persona-Client", "web/1").header("X-Persona-Client-Instance", "fixture-tab")
                    .header("X-Persona-Op-Id", "fixture-operation").header("X-Persona-Peer-Source", "unused")
                    .header("X-Persona-Owner", "unused")
                browser.newCall(get.build()).execute().use { response ->
                    assertEquals(206, response.code)
                    assertEquals("bytes 4-17/100000", response.header("Content-Range"))
                    assertArrayEquals(excerpt, response.body!!.bytes())
                }
                val read = requireNotNull(hub.takeRequest(5, TimeUnit.SECONDS))
                assertEquals("/persona/api/v1/files/sample?part=1", read.path)
                assertEquals("bytes=4-17", read.getHeader("Range"))
                assertTrue(read.getHeader("Authorization") == "Bearer $testIdentity")
                assertEquals("web/1", read.getHeader("X-Persona-Client"))
                assertEquals("fixture-tab", read.getHeader("X-Persona-Client-Instance"))
                assertEquals("fixture-operation", read.getHeader("X-Persona-Op-Id"))
                assertNull(read.getHeader("X-Persona-Peer-Source"))
                assertNull(read.getHeader("X-Persona-Owner"))
                assertNull(read.getHeader("Cookie"))

                hub.enqueue(MockResponse().setResponseCode(204))
                val post = request(gateway, "/api/v1/files/sample").header("Origin", gateway.origin)
                    .post(bytes.toRequestBody("application/octet-stream".toMediaType()))
                assertEquals(204, status(post))
                val write = requireNotNull(hub.takeRequest(5, TimeUnit.SECONDS))
                assertEquals("POST", write.method)
                assertArrayEquals(bytes, write.body.readByteArray())
            }
            val wrongPin = Base64.getUrlEncoder().withoutPadding().encodeToString(ByteArray(32))
            HubWebGateway.open(access.copy(hubFingerprint = wrongPin), assets).use { gateway ->
                val code = status(request(gateway, "/api/v1/sessions"))
                assertTrue("Pin mismatch must fail before any HTTP request", code in 400..599)
                assertEquals(2, hub.requestCount)
            }
        }
    }

    @Test fun anIpv6TlsEndpointUsesItsPairedCertificate() {
        val cert = HeldCertificate.Builder().commonName("IPv6 fixture").build()
        val fingerprint = Base64.getUrlEncoder().withoutPadding().encodeToString(
            MessageDigest.getInstance("SHA-256").digest(cert.certificate.publicKey.encoded),
        )
        MockWebServer().use { hub ->
            hub.useHttps(HandshakeCertificates.Builder().heldCertificate(cert).build().sslSocketFactory(), false)
            hub.start(InetAddress.getByName("::1"), 0)
            val access = HubWebAccess("https://[::1]:${hub.port}", testIdentity, hubFingerprint = fingerprint)
            hub.enqueue(MockResponse().setBody("ok"))
            HubWebGateway.open(access, assets).use { gateway ->
                assertEquals(200, status(request(gateway, "/api/v1/sessions")))
                val read = requireNotNull(hub.takeRequest(5, TimeUnit.SECONDS))
                assertTrue(read.getHeader("Authorization") == "Bearer $testIdentity")
            }
        }
    }

    @Test fun changingHubsKeepsEachIdentityAndRedirectOnItsOwnHub() {
        MockWebServer().use { firstHub ->
            MockWebServer().use { secondHub ->
                firstHub.start(loopback, 0)
                secondHub.start(loopback, 0)
                val otherIdentity = "device-" + java.util.UUID.randomUUID()
                open(firstHub).use { first ->
                    HubWebGateway.open(HubWebAccess(hubUrl(secondHub), otherIdentity), assets).use { second ->
                        val path = "/api/v1/sessions"
                        firstHub.enqueue(MockResponse().setResponseCode(302).setHeader("Location", hubUrl(secondHub) + "api/v1/sessions"))
                        browser.newCall(request(first, path).build()).execute().use { response ->
                            assertTrue(response.code in 400..599)
                            assertNull(response.header("Location"))
                        }
                        val firstRead = requireNotNull(firstHub.takeRequest(5, TimeUnit.SECONDS))
                        assertTrue(firstRead.getHeader("Authorization") == "Bearer $testIdentity")
                        assertEquals(0, secondHub.requestCount)
                        first.close()

                        secondHub.enqueue(MockResponse().setResponseCode(307).setHeader("Location", "/api/v1/sessions?token=persona-native-session&page=2"))
                        browser.newCall(request(second, path).build()).execute().use { response ->
                            assertEquals(307, response.code)
                            val location = requireNotNull(response.header("Location"))
                            assertEquals(second.origin + "$path?page=2", second.origin.toHttpUrl().resolve(location).toString())
                        }
                        val secondRead = requireNotNull(secondHub.takeRequest(5, TimeUnit.SECONDS))
                        assertTrue(secondRead.getHeader("Authorization") == "Bearer $otherIdentity")
                        denied(status(request(second, path).header("Cookie", first.cookie.substringBefore(';'))))
                        assertEquals(1, secondHub.requestCount)
                    }
                }
            }
        }
    }

    @Test fun websocketStreamsTextAndBinaryAndRejectsAnotherWindowsOrigin() {
        MockWebServer().use { hub ->
            hub.start(loopback, 0)
            hub.enqueue(MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                override fun onMessage(webSocket: WebSocket, text: String) { webSocket.send(text) }
                override fun onMessage(webSocket: WebSocket, bytes: ByteString) { webSocket.send(bytes) }
                override fun onClosing(webSocket: WebSocket, code: Int, reason: String) { webSocket.close(code, null) }
            }))
            open(hub).use { gateway ->
                val path = "/api/v1/ws?features=sessions_delta&token=persona-native-session"
                val foreign = SocketEvents()
                browser.newWebSocket(request(gateway, path).header("Origin", "https://example.org").build(), foreign)
                assertTrue(foreign.ended.await(5, TimeUnit.SECONDS))
                assertEquals(1L, foreign.open.count)
                assertEquals(0, hub.requestCount)

                val events = SocketEvents()
                val socket = browser.newWebSocket(request(gateway, path).header("Origin", gateway.origin).build(), events)
                try {
                    assertTrue(events.open.await(5, TimeUnit.SECONDS))
                    val binary = byteArrayOf(0, 1, 2, -1).toByteString()
                    assertTrue(socket.send("camera ready"))
                    assertTrue(socket.send(binary))
                    assertEquals("camera ready", events.messages.poll(5, TimeUnit.SECONDS))
                    assertEquals(binary, events.messages.poll(5, TimeUnit.SECONDS))
                    val upgrade = requireNotNull(hub.takeRequest(5, TimeUnit.SECONDS))
                    assertEquals("/api/v1/ws?features=sessions_delta", upgrade.path)
                    assertEquals("web/1", upgrade.getHeader("X-Persona-Client"))
                    assertTrue(upgrade.getHeader("Authorization") == "Bearer $testIdentity")
                    assertNull(upgrade.getHeader("Cookie"))
                    gateway.close()
                    assertTrue("Closing the window must stop its socket", events.ended.await(5, TimeUnit.SECONDS))
                    val inaccessible = try { status(request(gateway, "/api/v1/sessions")) in 400..599 } catch (_: IOException) { true }
                    assertTrue(inaccessible)
                } finally { socket.cancel() }
            }
        }
    }

    @Test fun theDisposableGoHubRevokesBothRestAndTheConnectedWebSocket() {
        val path = System.getenv("PERSONA_SPACEPRO_WEB_HUB_FIXTURE")
        assumeNotNull(path)
        val fixture = Json.parseToJsonElement(File(requireNotNull(path)).readText()).jsonObject
        fun field(name: String) = fixture.getValue(name).jsonPrimitive.content
        require(field("confirmed_loopback") == "true")
        val base = field("base_url").toHttpUrl()
        require(base.scheme == "http" && base.host == "127.0.0.1" && base.port != 18660 && base.encodedPath == "/")
        val health = browser.newCall(Request.Builder().url(base.resolve("/api/v1/health")!!).build()).execute().use {
            assertEquals(200, it.code)
            Json.parseToJsonElement(it.body!!.string()).jsonObject
        }
        assertTrue(health["hub_id"]?.jsonPrimitive?.content == field("hub_id"))
        val device = field("device_id")
        val token = field("device_credential")
        require(device.matches(Regex("dev_[a-f0-9]+")) && token.startsWith("jd_"))
        HubWebGateway.open(HubWebAccess(base.toString(), token), assets).use { gateway ->
            val devices = browser.newCall(request(gateway, "/api/v1/auth/tokens").build()).execute().use {
                assertEquals(200, it.code)
                Json.parseToJsonElement(it.body!!.string()).jsonObject
            }
            assertTrue(devices["current"]?.jsonPrimitive?.content == device)
            // Only a paired device may decide this other browser's short-lived request. No second device is issued.
            val start = Request.Builder().url(base.resolve("/api/v1/auth/browser-login/start")!!)
                .post("""{"name":"Disposable unpaired browser"}""".toRequestBody("application/json".toMediaType()))
            val pending = browser.newCall(start.build()).execute().use {
                assertEquals(200, it.code)
                Json.parseToJsonElement(it.body!!.string()).jsonObject
            }
            assertTrue(Instant.parse(pending.getValue("expires_at").jsonPrimitive.content).isAfter(Instant.now()))
            fun decision(allow: Boolean): String {
                val body = buildJsonObject {
                    put("id", pending.getValue("id")); put("hub", field("hub_id")); put("allow", allow); put("show_number", true)
                }
                val approve = request(gateway, "/api/v1/auth/browser-login/approve").header("Origin", gateway.origin)
                    .post(body.toString().toRequestBody("application/json".toMediaType()))
                return browser.newCall(approve.build()).execute().use {
                    assertEquals(200, it.code)
                    Json.parseToJsonElement(it.body!!.string()).jsonObject.getValue("state").jsonPrimitive.content
                }
            }
            assertEquals("confirm", decision(true))
            assertEquals("denied", decision(false))
            fun connect(): Pair<WebSocket, SocketEvents> {
                val events = SocketEvents()
                val socket = browser.newWebSocket(
                    request(gateway, "/api/v1/ws?token=persona-native-session&features=sessions_delta")
                        .header("Origin", gateway.origin).build(), events,
                )
                assertTrue(events.open.await(8, TimeUnit.SECONDS))
                val hello = Json.parseToJsonElement(events.messages.poll(8, TimeUnit.SECONDS) as String).jsonObject
                assertEquals("hello", hello["type"]?.jsonPrimitive?.content)
                return socket to events
            }
            val (first, firstEvents) = connect()
            assertTrue(first.close(1000, "Reconnecting"))
            assertTrue(firstEvents.ended.await(8, TimeUnit.SECONDS))
            val (socket, events) = connect()
            try {
                // The fixture issued this disposable device; it can revoke its own connection from another client.
                val revoke = Request.Builder().url(base.resolve("/api/v1/auth/tokens/$device")!!)
                    .delete().header("Authorization", "Bearer $token")
                assertEquals(200, status(revoke))
                assertTrue("The hub must close the existing window's socket", events.ended.await(8, TimeUnit.SECONDS))
                assertEquals(401, status(request(gateway, "/api/v1/sessions")))
            } finally { socket.cancel() }
        }
    }

    private class SocketEvents : WebSocketListener() {
        val open = CountDownLatch(1)
        val ended = CountDownLatch(1)
        val messages = LinkedBlockingQueue<Any>()
        override fun onOpen(webSocket: WebSocket, response: Response) { open.countDown() }
        override fun onMessage(webSocket: WebSocket, text: String) { messages.offer(text) }
        override fun onMessage(webSocket: WebSocket, bytes: ByteString) { messages.offer(bytes) }
        override fun onClosing(webSocket: WebSocket, code: Int, reason: String) { webSocket.close(code, null); ended.countDown() }
        override fun onClosed(webSocket: WebSocket, code: Int, reason: String) { ended.countDown() }
        override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) { ended.countDown() }
    }
}
