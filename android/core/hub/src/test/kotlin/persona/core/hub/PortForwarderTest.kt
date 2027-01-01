package persona.core.hub

import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.net.Socket
import java.net.SocketTimeoutException
import java.util.concurrent.CountDownLatch
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.OkHttpClient
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.MockResponse
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer
import okio.ByteString
import okio.ByteString.Companion.encodeUtf8
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/** docs/operations/ports.md "Forwarding": a connection to the phone's port is one WebSocket to the hub, bytes as they are. */
class PortForwarderTest {
    private val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()

    @Test fun aConnectionsBytesGoBothWaysThroughTheHub() = runBlocking {
        MockWebServer().use { hub ->
            val received = LinkedBlockingQueue<String>()
            hub.enqueue(MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                override fun onMessage(webSocket: WebSocket, bytes: ByteString) {
                    received += bytes.utf8()
                    // What the dev server on the machine answers, then it closes the connection.
                    webSocket.send("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok".encodeUtf8())
                    webSocket.close(1000, null)
                }
            }))
            val forwarder = PortForwarder(http) { hub.url("/") to "device-token" }
            val port = forwarder.localPort(PortForwarder.Key("mac", 5173))
            Socket("127.0.0.1", port).use { browser ->
                browser.soTimeout = 5000
                browser.getOutputStream().apply { write("GET / HTTP/1.1\r\nHost: localhost:5173\r\n\r\n".toByteArray()); flush() }
                val answer = browser.getInputStream().readBytes().decodeToString()
                assertEquals("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok", (answer).zhAny())
            }
            assertEquals("GET / HTTP/1.1\r\nHost: localhost:5173\r\n\r\n", (received.poll(5, TimeUnit.SECONDS)).zhAny())
            val upgrade = hub.takeRequest()
            assertEquals("/api/v1/machines/mac/ports/5173/connect", (upgrade.path).zhAny())
            assertEquals("Bearer device-token", (upgrade.getHeader("Authorization")).zhAny())
            assertEquals(PortForwarder.Key("mac", 5173), forwarder.keyOf(port))
            forwarder.close()
        }
    }

    @Test fun aTakenPortGetsAnotherNumberAndTheSameKeyKeepsItsPort() = runBlocking {
        java.net.ServerSocket(0, 1, java.net.InetAddress.getByName("127.0.0.1")).use { taken ->
            val forwarder = PortForwarder(http) { okhttp3.HttpUrl.Builder().scheme("http").host("127.0.0.1").port(1).build() to "t" }
            val port = forwarder.localPort(PortForwarder.Key("mac", taken.localPort))
            assertNotEquals(taken.localPort, port)
            assertTrue(port > 0)
            assertEquals(port, forwarder.localPort(PortForwarder.Key("mac", taken.localPort)))
            forwarder.close()
        }
    }

    // #3483: close returns only once the port is free. Closing a socket a thread is blocked accepting on only wakes that
    // thread, so binding the number right after close used to find it still taken whenever the thread had not run yet.
    @Test fun closeReturnsOnlyOnceItsPortIsFree(): Unit = runBlocking {
        val unreachable = okhttp3.HttpUrl.Builder().scheme("http").host("127.0.0.1").port(1).build()
        repeat(50) { round ->
            val forwarder = PortForwarder(http) { unreachable to "t" }
            val port = forwarder.localPort(PortForwarder.Key("mac", 0))
            forwarder.close()
            val free = runCatching {
                java.net.ServerSocket().use {
                    it.reuseAddress = true
                    it.bind(java.net.InetSocketAddress(java.net.InetAddress.getByName("127.0.0.1"), port), 50)
                }
            }
            assertTrue("round $round: port $port still taken right after close: ${free.exceptionOrNull()}", free.isSuccess)
        }
    }

    // #3483: a group's stack torn down (re-pair, unpair) frees its ports, so the next pairing's forwarder gets them back.
    @Test fun aClosedOpenerFreesItsPortForTheNext(): Unit = runBlocking {
        val port = java.net.ServerSocket(0, 1, java.net.InetAddress.getByName("127.0.0.1")).use { it.localPort }
        fun opener() = HubPortOpener(OkHttpHubConnection(
            HubConnectionConfig("test-hub", null, "t", listOf(persona.core.contracts.Endpoint("http://127.0.0.1:1/", "lan")), "test"),
            HubNetwork("offline", available = false)))
        val first = opener()
        assertEquals("http://localhost:$port/", first.open("mac", port, "/", secure = false, listed = true))
        (first as? AutoCloseable)?.close()
        val second = opener()
        assertEquals("http://localhost:$port/", second.open("mac", port, "/", secure = false, listed = true))
        (second as? AutoCloseable)?.close()
    }

    // #9418: local write-side half-close (SHUT_WR) sends an EOF control frame instead of closing the WebSocket,
    // so an upstream that waits for EOF before replying still delivers its full response.
    @Test fun localWriteHalfCloseDeliversUpstreamResponseAfterEof() = runBlocking {
        MockWebServer().use { hub ->
            val requestBytes = StringBuilder()
            val sawPrematureClose = AtomicBoolean(false)
            val sawFailure = AtomicBoolean(false)
            val sawEof = CountDownLatch(1)
            val closed = CountDownLatch(1)
            hub.enqueue(
                MockResponse()
                    .addHeader("Sec-WebSocket-Protocol", "persona-port-halfclose.1")
                    .withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onMessage(webSocket: WebSocket, bytes: ByteString) {
                            requestBytes.append(bytes.utf8())
                        }

                        override fun onMessage(webSocket: WebSocket, text: String) {
                            if (text == """{"t":"eof"}""") {
                                sawEof.countDown()
                                webSocket.send("response-after-eof".encodeUtf8())
                                webSocket.send("""{"t":"eof"}""")
                            }
                        }

                        override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                            if (sawEof.count > 0) sawPrematureClose.set(true)
                            val _ = webSocket.close(1000, null)
                        }

                        override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                            closed.countDown()
                        }

                        override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                            sawFailure.set(true)
                        }
                    }),
            )
            val forwarder = PortForwarder(http) { hub.url("/") to "device-token" }
            val port = forwarder.localPort(PortForwarder.Key("mac", 5173))
            try {
                Socket("127.0.0.1", port).use { client ->
                    client.soTimeout = 5000
                    client.getOutputStream().apply {
                        write("request-before-eof".toByteArray())
                        flush()
                    }
                    client.shutdownOutput()
                    val answer = client.getInputStream().readBytes().decodeToString()
                    assertEquals("response-after-eof", answer)
                }
                assertTrue("hub should receive EOF control frame", sawEof.await(5, TimeUnit.SECONDS))
                assertTrue("websocket onClosed should fire after both halves end", closed.await(5, TimeUnit.SECONDS))
                assertEquals("normal half-close path must not trigger onFailure", false, sawFailure.get())
                assertEquals("request-before-eof", requestBytes.toString())
                assertEquals(false, sawPrematureClose.get())
                awaitZeroPumps(forwarder)
                val upgrade = hub.takeRequest()
                val offered = upgrade.getHeader("Sec-WebSocket-Protocol").orEmpty()
                    .split(',').map { it.trim() }
                assertTrue("upgrade should offer half-close subprotocol, got $offered", "persona-port-halfclose.1" in offered)
                assertTrue("upgrade should keep binary fallback subprotocol, got $offered", "binary" in offered)
            } finally {
                forwarder.close()
            }
        }
    }

    // #9418: upstream write-side half-close shuts down only the local output stream so the client can read to EOF
    // and still send its remaining bytes before half-closing its side.
    @Test fun remoteWriteHalfCloseAllowsClientToFinishWriting() = runBlocking {
        MockWebServer().use { hub ->
            val received = StringBuilder()
            val sawClientEof = CountDownLatch(1)
            val closed = CountDownLatch(1)
            val sawFailure = AtomicBoolean(false)
            hub.enqueue(
                MockResponse()
                    .addHeader("Sec-WebSocket-Protocol", "persona-port-halfclose.1")
                    .withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onOpen(webSocket: WebSocket, response: Response) {
                            val _ = webSocket.send("hello".encodeUtf8())
                            val _ = webSocket.send("""{"t":"eof"}""")
                        }

                        override fun onMessage(webSocket: WebSocket, bytes: ByteString) {
                            received.append(bytes.utf8())
                        }

                        override fun onMessage(webSocket: WebSocket, text: String) {
                            if (text == """{"t":"eof"}""") {
                                sawClientEof.countDown()
                            }
                        }

                        override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                            val _ = webSocket.close(1000, null)
                        }

                        override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                            closed.countDown()
                        }

                        override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                            sawFailure.set(true)
                        }
                    }),
            )
            val forwarder = PortForwarder(http) { hub.url("/") to "device-token" }
            val port = forwarder.localPort(PortForwarder.Key("mac", 5173))
            try {
                Socket("127.0.0.1", port).use { client ->
                    client.soTimeout = 5000
                    val greeting = client.getInputStream().readBytes().decodeToString()
                    assertEquals("hello", greeting)
                    client.getOutputStream().apply {
                        write("client-after-remote-eof".toByteArray())
                        flush()
                    }
                    client.shutdownOutput()
                }
                assertTrue("hub should receive client EOF control frame", sawClientEof.await(5, TimeUnit.SECONDS))
                assertTrue("websocket onClosed should fire after both halves finish", closed.await(5, TimeUnit.SECONDS))
                assertEquals("normal reverse half-close path must not trigger onFailure", false, sawFailure.get())
                assertEquals("client-after-remote-eof", received.toString())
                awaitZeroPumps(forwarder)
            } finally {
                forwarder.close()
            }
        }
    }

    // #9418: an older hub that selects only binary keeps legacy full-close behavior on local EOF.
    @Test fun legacyHubWithoutHalfCloseSubprotocolFallsBackToFullClose() = runBlocking {
        MockWebServer().use { hub ->
            val received = LinkedBlockingQueue<String>()
            val sawTextFrame = AtomicBoolean(false)
            val closed = CountDownLatch(1)
            val sawFailure = AtomicBoolean(false)
            hub.enqueue(
                MockResponse()
                    .addHeader("Sec-WebSocket-Protocol", "binary")
                    .withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onMessage(webSocket: WebSocket, bytes: ByteString) {
                            received += bytes.utf8()
                        }

                        override fun onMessage(webSocket: WebSocket, text: String) {
                            sawTextFrame.set(true)
                        }

                        override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                            val _ = webSocket.close(1000, null)
                        }

                        override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                            closed.countDown()
                        }

                        override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                            sawFailure.set(true)
                        }
                    }),
            )
            val forwarder = PortForwarder(http) { hub.url("/") to "device-token" }
            val port = forwarder.localPort(PortForwarder.Key("mac", 5173))
            try {
                Socket("127.0.0.1", port).use { client ->
                    client.soTimeout = 5000
                    client.getOutputStream().apply {
                        write("legacy-req".toByteArray())
                        flush()
                    }
                    client.shutdownOutput()
                    assertEquals("", client.getInputStream().readBytes().decodeToString())
                }
                assertTrue("legacy hub websocket onClosed should fire", closed.await(5, TimeUnit.SECONDS))
                assertEquals("legacy graceful close must not trigger onFailure", false, sawFailure.get())
                assertEquals("legacy-req", received.poll(5, TimeUnit.SECONDS))
                assertEquals(false, sawTextFrame.get())
                awaitZeroPumps(forwarder)
            } finally {
                forwarder.close()
            }
        }
    }

    // #9418 P0: when an invalid first frame closes the local socket before the reader thread begins executing,
    // obtaining conn.getInputStream() must stay inside try/catch so no uncaught SocketException escapes.
    @Test fun invalidFirstFrameRaceWithReaderStartDoesNotThrowUncaughtException() = runBlocking {
        MockWebServer().use { hub ->
            val readerTask = AtomicReference<Runnable?>()
            val readerCaptured = CountDownLatch(1)
            val serverEnded = CountDownLatch(1)
            hub.enqueue(
                MockResponse()
                    .addHeader("Sec-WebSocket-Protocol", "persona-port-halfclose.1")
                    .withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onOpen(webSocket: WebSocket, response: Response) {
                            val _ = webSocket.send("""{"t":"bad"}""")
                        }

                        override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                            serverEnded.countDown()
                        }

                        override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                            serverEnded.countDown()
                        }
                    }),
            )
            val forwarder = PortForwarder(
                client = http,
                connect = { hub.url("/") to "device-token" },
                startReader = { task ->
                    readerTask.set(task)
                    readerCaptured.countDown()
                },
            )
            val port = forwarder.localPort(PortForwarder.Key("mac", 5173))
            try {
                Socket("127.0.0.1", port).use { client ->
                    client.soTimeout = 5000
                    assertTrue("reader runnable should be scheduled on open", readerCaptured.await(5, TimeUnit.SECONDS))
                    // Wait until the invalid first frame aborts the pump and closes the local socket.
                    assertEquals(-1, client.getInputStream().read())
                    assertTrue("server websocket should terminate after invalid first frame", serverEnded.await(5, TimeUnit.SECONDS))
                    awaitZeroPumps(forwarder)
                    // Running the deferred reader task after early close must never throw uncaught exceptions.
                    val task = requireNotNull(readerTask.get())
                    val thrown = runCatching { task.run() }.exceptionOrNull()
                    assertEquals("reader task threw after early socket close: $thrown", null, thrown)
                    awaitZeroPumps(forwarder)
                }
            } finally {
                forwarder.close()
            }
        }
    }

    // #9418 P1: shared cross-client control-frame fixture parity with the Go hub.
    @Test fun halfCloseControlFrameFixturesMatchSharedSpec() {
        val root = loadHalfCloseFixture()
        assertEquals(PortForwarder.HALF_CLOSE_SUBPROTOCOL, root["subprotocol"]!!.jsonPrimitive.content)
        assertEquals(PortForwarder.HALF_CLOSE_EOF_MESSAGE, root["eof_message"]!!.jsonPrimitive.content)
        assertEquals(PortForwarder.HALF_CLOSE_CONTROL_MAX_BYTES, root["max_bytes"]!!.jsonPrimitive.int)
        val cases = root["control_cases"]!!.jsonArray
        assertTrue(cases.isNotEmpty())
        for (item in cases) {
            val obj = item.jsonObject
            val name = obj["name"]!!.jsonPrimitive.content
            val input = obj["input"]!!.jsonPrimitive.content
            val wantValid = obj["expected"]!!.jsonObject["valid"]!!.jsonPrimitive.boolean
            val gotValid = PortForwarder.isHalfCloseEof(input)
            assertEquals("fixture case $name (len=${input.toByteArray().size})", wantValid, gotValid)
        }
    }

    // #9418 P1: replay shared sequence cases including duplicate EOF, post-EOF binary data, invalid & oversized frames,
    // asserting expected.eof_delivered, real websocket teardown callback (onClosed vs onFailure), non-timeout local
    // socket closure, and zero active pumps.
    @Test fun halfCloseSequenceViolationsAbortAndReleasePump() = runBlocking {
        val root = loadHalfCloseFixture()
        for (item in root["sequence_cases"]!!.jsonArray) {
            val obj = item.jsonObject
            val name = obj["name"]!!.jsonPrimitive.content
            val frames = obj["frames"]!!.jsonArray
            val expected = obj["expected"]!!.jsonObject
            val wantAbort = expected["abort"]!!.jsonPrimitive.boolean
            val wantEofDelivered = expected["eof_delivered"]!!.jsonPrimitive.boolean
            val wantData = expected["data"]!!.jsonPrimitive.content

            MockWebServer().use { hub ->
                val serverClosed = CountDownLatch(1)
                val serverFailed = CountDownLatch(1)
                val sawClientClose = AtomicBoolean(false)
                val sawFailure = AtomicBoolean(false)
                val releaseViolation = CountDownLatch(1)
                hub.enqueue(
                    MockResponse()
                        .addHeader("Sec-WebSocket-Protocol", "persona-port-halfclose.1")
                        .withWebSocketUpgrade(object : WebSocketListener() {
                            override fun onOpen(webSocket: WebSocket, response: Response) {
                                fun sendFrame(fo: kotlinx.serialization.json.JsonObject) {
                                    val kind = fo["kind"]!!.jsonPrimitive.content
                                    val payload = fo["payload"]!!.jsonPrimitive.content
                                    if (kind == "binary") {
                                        val _ = webSocket.send(payload.encodeUtf8())
                                    } else {
                                        val _ = webSocket.send(payload)
                                    }
                                }
                                if (wantAbort && wantEofDelivered && frames.size >= 2) {
                                    // Send the valid first EOF, wait until the client confirms real TCP FIN delivery,
                                    // then send the violating trailing frame while the local socket remains open.
                                    sendFrame(frames[0].jsonObject)
                                    Thread {
                                        if (releaseViolation.await(5, TimeUnit.SECONDS)) {
                                            for (idx in 1 until frames.size) {
                                                sendFrame(frames[idx].jsonObject)
                                            }
                                        }
                                    }.apply { isDaemon = true }.start()
                                } else {
                                    for (f in frames) {
                                        sendFrame(f.jsonObject)
                                    }
                                }
                            }

                            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                                sawClientClose.set(true)
                                val _ = webSocket.close(1000, null)
                            }

                            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                                serverClosed.countDown()
                            }

                            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                                sawFailure.set(true)
                                serverFailed.countDown()
                            }
                        }),
                )
                val forwarder = PortForwarder(http) { hub.url("/") to "device-token" }
                val port = forwarder.localPort(PortForwarder.Key("mac", 5173))
                try {
                    Socket("127.0.0.1", port).use { client ->
                        client.soTimeout = 3000
                        if (wantAbort) {
                            if (wantEofDelivered) {
                                // Verify the first valid EOF actually delivered TCP FIN (eof_delivered == true)
                                // without closing the WebSocket prematurely.
                                val got = client.getInputStream().readBytes().decodeToString()
                                assertEquals("case $name: data before EOF mismatch", wantData, got)
                                assertEquals("case $name: first valid EOF must not abort before violation", false, sawFailure.get())
                                assertEquals("case $name: pump must stay active after single EOF", 1, forwarder.activePumpCount())
                                releaseViolation.countDown()
                            }
                            // Keep the local socket open while the violating frame arrives so only the
                            // forwarder's own violation abort can cancel the WebSocket and close the local socket.
                            assertTrue(
                                "case $name: violation must abort websocket via onFailure while local socket is open",
                                serverFailed.await(2, TimeUnit.SECONDS),
                            )
                            assertTrue(
                                "case $name: violation must cancel websocket (onFailure), not graceful close",
                                sawFailure.get() && !sawClientClose.get(),
                            )
                            if (!wantEofDelivered) {
                                val trailing = runCatching { client.getInputStream().readBytes() }
                                val ex = trailing.exceptionOrNull()
                                assertEquals(
                                    "case $name: local socket read must not time out (got SocketTimeoutException)",
                                    false,
                                    ex is SocketTimeoutException,
                                )
                                assertTrue(
                                    "case $name: local socket should reach EOF or non-timeout IO error after abort",
                                    ex != null || trailing.getOrThrow().isEmpty(),
                                )
                            }
                        } else {
                            assertTrue("case $name: non-abort sequence must expect eof_delivered", wantEofDelivered)
                            val got = client.getInputStream().readBytes().decodeToString()
                            assertEquals("case $name: data mismatch", wantData, got)
                            client.shutdownOutput()
                            assertTrue(
                                "case $name: websocket did not reach onClosed",
                                serverClosed.await(3, TimeUnit.SECONDS),
                            )
                            assertEquals(
                                "case $name: normal sequence must not trigger onFailure",
                                false,
                                sawFailure.get(),
                            )
                        }
                    }
                    awaitZeroPumps(forwarder)
                } finally {
                    forwarder.close()
                }
            }
        }
    }

    // #9418 P1: when local socket aborts before/during EOF send or shutdownOutput fails, pump aborts and cleans up.
    @Test fun localCloseDuringRemoteEofReleasesPumpWithoutLeaking() = runBlocking {
        MockWebServer().use { hub ->
            val serverEnded = CountDownLatch(1)
            val sendRemoteEof = CountDownLatch(1)
            hub.enqueue(
                MockResponse()
                    .addHeader("Sec-WebSocket-Protocol", "persona-port-halfclose.1")
                    .withWebSocketUpgrade(object : WebSocketListener() {
                        override fun onOpen(webSocket: WebSocket, response: Response) {
                            Thread {
                                if (sendRemoteEof.await(5, TimeUnit.SECONDS)) {
                                    val _ = webSocket.send("""{"t":"eof"}""")
                                }
                            }.apply { isDaemon = true }.start()
                        }

                        override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
                            val _ = webSocket.close(1000, null)
                        }

                        override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                            serverEnded.countDown()
                        }

                        override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                            serverEnded.countDown()
                        }
                    }),
            )
            val forwarder = PortForwarder(http) { hub.url("/") to "device-token" }
            val port = forwarder.localPort(PortForwarder.Key("mac", 5173))
            try {
                val client = Socket("127.0.0.1", port)
                client.setSoLinger(true, 0) // force RST on close so local socket fails mid-flight
                client.close()
                sendRemoteEof.countDown()
                assertTrue("server websocket should terminate after local RST", serverEnded.await(5, TimeUnit.SECONDS))
                awaitZeroPumps(forwarder)
            } finally {
                forwarder.close()
            }
        }
    }

    // #9418 P1: shutdownOutput() failure and send(eof) failure must never advance remoteEof/localEof; both abort
    // the WebSocket, close the local socket, and remove the pump.
    @Test fun shutdownOutputFailureAndSendEofFailureAbortWithoutAdvancingState() {
        val dummyReq = okhttp3.Request.Builder().url("http://127.0.0.1:1/").build()
        val halfCloseResp = Response.Builder()
            .request(dummyReq)
            .protocol(okhttp3.Protocol.HTTP_1_1)
            .code(101)
            .message("Switching Protocols")
            .header("Sec-WebSocket-Protocol", PortForwarder.HALF_CLOSE_SUBPROTOCOL)
            .build()

        // 1. shutdownOutput() throws IOException -> remoteEof stays false, ws.cancel() + conn.close() + pump removed.
        run {
            val socketClosed = AtomicBoolean(false)
            val wsCancelled = AtomicBoolean(false)
            val failingSocket = object : Socket() {
                override fun getInputStream(): InputStream = ByteArrayInputStream(ByteArray(0))
                override fun getOutputStream(): OutputStream = ByteArrayOutputStream()
                override fun shutdownOutput() { throw IOException("simulated shutdownOutput failure") }
                override fun close() { socketClosed.set(true) }
            }
            val fakeWs = object : WebSocket {
                override fun request(): okhttp3.Request = dummyReq
                override fun queueSize(): Long = 0
                override fun send(text: String): Boolean = true
                override fun send(bytes: ByteString): Boolean = true
                override fun close(code: Int, reason: String?): Boolean = true
                override fun cancel() { wsCancelled.set(true) }
            }
            val forwarder = PortForwarder(
                client = http,
                connect = { okhttp3.HttpUrl.Builder().scheme("http").host("127.0.0.1").port(1).build() to "t" },
                startReader = {}, // keep reader idle so we isolate onMessage(text)
            )
            val pump = forwarder.Pump(failingSocket, dummyReq)
            pump.registerForTest()
            assertEquals(1, forwarder.activePumpCount())
            pump.onOpen(fakeWs, halfCloseResp)
            pump.onMessage(fakeWs, PortForwarder.HALF_CLOSE_EOF_MESSAGE)
            assertEquals("remoteEof must not advance on shutdownOutput failure", false, pump.remoteEof.get())
            assertEquals("websocket must be cancelled on shutdownOutput failure", true, wsCancelled.get())
            assertEquals("local socket must be closed on shutdownOutput failure", true, socketClosed.get())
            assertEquals("pump must be removed on shutdownOutput failure", 0, forwarder.activePumpCount())
        }

        // 2. ws.send(eof) returns false -> localEof stays false, ws.cancel() + conn.close() + pump removed.
        run {
            val socketClosed = AtomicBoolean(false)
            val wsCancelled = AtomicBoolean(false)
            val eofSocket = object : Socket() {
                override fun getInputStream(): InputStream = ByteArrayInputStream(ByteArray(0)) // immediate EOF
                override fun getOutputStream(): OutputStream = ByteArrayOutputStream()
                override fun close() { socketClosed.set(true) }
            }
            val rejectingWs = object : WebSocket {
                override fun request(): okhttp3.Request = dummyReq
                override fun queueSize(): Long = 0
                override fun send(text: String): Boolean = false // simulate rejected EOF send
                override fun send(bytes: ByteString): Boolean = true
                override fun close(code: Int, reason: String?): Boolean = true
                override fun cancel() { wsCancelled.set(true) }
            }
            val forwarder = PortForwarder(
                client = http,
                connect = { okhttp3.HttpUrl.Builder().scheme("http").host("127.0.0.1").port(1).build() to "t" },
                startReader = { it.run() }, // run reader inline deterministically
            )
            val pump = forwarder.Pump(eofSocket, dummyReq)
            pump.registerForTest()
            assertEquals(1, forwarder.activePumpCount())
            pump.onOpen(rejectingWs, halfCloseResp)
            assertEquals("localEof must not advance when send(eof) fails", false, pump.localEof.get())
            assertEquals("websocket must be cancelled when send(eof) fails", true, wsCancelled.get())
            assertEquals("local socket must be closed when send(eof) fails", true, socketClosed.get())
            assertEquals("pump must be removed when send(eof) fails", 0, forwarder.activePumpCount())
        }
    }

    private fun awaitZeroPumps(forwarder: PortForwarder) {
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5)
        while (forwarder.activePumpCount() != 0 && System.nanoTime() < deadline) {
            Thread.sleep(10)
        }
        assertEquals("active pumps should drain to zero", 0, forwarder.activePumpCount())
    }

    private fun loadHalfCloseFixture() =
        Json.parseToJsonElement(
            File(System.getProperty("persona.repo.root"), "spec/fixtures/port-halfclose/control_frames.json").readText(),
        ).jsonObject
}
