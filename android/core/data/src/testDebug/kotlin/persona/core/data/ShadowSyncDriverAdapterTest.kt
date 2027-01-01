package persona.core.data

import java.net.InetAddress
import java.util.concurrent.CountDownLatch
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okio.ByteString
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.Endpoint
import persona.core.contracts.api.ConnectionState
import persona.core.data.SyncMismatch.Input
import persona.core.data.SyncMismatch.Rule
import persona.core.hub.ConnectionDecision
import persona.core.hub.ConnectionObserver
import persona.core.hub.HubConnectionConfig
import persona.core.hub.HubNetwork
import persona.core.hub.OkHttpHubConnection
import persona.core.hub.ReconnectPolicy
import persona.core.rustcore.CoreHost
import persona.core.rustcore.RustCore
import persona.core.rustcore.wire.Config
import persona.core.rustcore.wire.Effect

class ShadowSyncDriverAdapterTest {
    private val online = ConnectionState.Online
    private val stream = "sensitive stream"
    private val policy = ReconnectPolicy()
    private val reports = mutableListOf<SyncMismatch>()
    private val progress = mutableListOf<Pair<Int, Int>>()
    private val adapter = ShadowSyncDriverAdapter(reports::add, { compared, mismatches -> progress += compared to mismatches })

    private fun open() {
        adapter.observe(0, online, ConnectionDecision.Dial(1, null))
        adapter.observe(1, online, ConnectionDecision.Hello(1, stream, 2, false, false, stream to 2L, true))
        adapter.observe(2, online, ConnectionDecision.Synced(1, stream to 2L))
    }

    private fun end(expected: Int) {
        adapter.close()
        adapter.awaitClosed()
        assertEquals(listOf(expected to reports.size), progress)
        assertFalse(reports.toString().contains(stream))
    }

    @Test fun realJniRetainsTheReplayedCursorThroughRestartGraceAndAStalledProbe() {
        open()
        adapter.observe(3, online, ConnectionDecision.Frame(1, ConnectionDecision.Kind.Broadcast, 5, stream to 5L))
        adapter.observe(4, online, ConnectionDecision.Frame(1, ConnectionDecision.Kind.Private, 500, stream to 5L))
        adapter.observe(5, online, ConnectionDecision.Frame(1, ConnectionDecision.Kind.Restart, null, stream to 5L))
        adapter.observe(6, online, ConnectionDecision.Closing(1, 1001))
        val jitter = 0.5
        val wait = policy.restartDelay(0) { jitter }
        adapter.observe(7, online, ConnectionDecision.Failure(null, wait, jitter, policy.graceMillis(true, true), false))
        adapter.observe(7 + wait, online, ConnectionDecision.Dial(2, stream to 5L))
        adapter.observe(300, online, ConnectionDecision.Hello(2, stream, 18, true, true, stream to 5L, true))
        adapter.observe(301, online, ConnectionDecision.Frame(2, ConnectionDecision.Kind.Broadcast, 7, stream to 7L))
        adapter.observe(302, online, ConnectionDecision.Synced(2, stream to 7L))
        adapter.observe(303, online, ConnectionDecision.Probe(2, false, true))
        adapter.observe(303 + policy.otherStateDelayMillis, ConnectionState.Connecting, ConnectionDecision.PhaseDeadline)
        adapter.observe(1804, online, ConnectionDecision.Probe(2, true, false))
        adapter.observe(1805, online, ConnectionDecision.Stop(true))
        end(16)
        assertTrue(reports.toString(), reports.isEmpty())
    }

    @Test fun knownDifferencesRemainVisibleInsteadOfChangingTheRustOracle() {
        open()
        // Android uses 0.8..1.0 times its 1 s base, Rust starts an established drop at 300..600 ms.
        adapter.observe(5, online, ConnectionDecision.Failure(null, 900, 0.5, policy.graceMillis(true, false), false))
        // A fresh hello is not resumable on Android until Synced. Rust already has the cursor.
        adapter.observe(905, online, ConnectionDecision.Dial(2, null))
        adapter.observe(906, ConnectionState.Updating, ConnectionDecision.Hello(2, "", 20, true, false, null, false))
        adapter.observe(907, online, ConnectionDecision.Synced(2, null))
        adapter.observe(908, online, ConnectionDecision.Visibility(false, true))
        adapter.observe(909, online, ConnectionDecision.Wake(true))
        end(9)
        assertEquals(listOf(SyncMismatch(Rule.RetryDelay, Input.Failure), SyncMismatch(Rule.Cursor, Input.Dial),
            SyncMismatch(Rule.ClientHello, Input.Hello), SyncMismatch(Rule.Phase, Input.Hello),
            SyncMismatch(Rule.RetainedSocket, Input.Visibility), SyncMismatch(Rule.WakePolicy, Input.Wake)), reports)
    }

    @Test fun boundedRestartTracesCompareTheActualPolicyAndReportEveryPerturbedDelay() {
        val random = kotlin.random.Random(51872)
        val delays = mutableListOf<SyncMismatch>()
        val comparison = ShadowSyncDriverAdapter(delays::add, capacity = 256)
        var now = 0L
        var changes = 0
        repeat(48) { index ->
            val id = index + 1L
            comparison.observe(now, online, ConnectionDecision.Dial(id, if (index == 0) null else stream to id - 1))
            comparison.observe(++now, online, ConnectionDecision.Hello(id, stream, id, false, false, stream to id, true))
            comparison.observe(++now, online, ConnectionDecision.Closing(id, 1001))
            val sample = random.nextDouble()
            val delay = policy.restartDelay(0) { sample }
            val changed = random.nextBoolean()
            if (changed) changes++
            comparison.observe(++now, online, ConnectionDecision.Failure(null, if (changed) delay + 1 else delay,
                sample, policy.restartGraceMillis, false))
            now += delay
        }
        comparison.close(); comparison.awaitClosed()
        assertTrue(changes in 1..47)
        assertEquals(List(changes) { SyncMismatch(Rule.RetryDelay, Input.Failure) }, delays)
    }

    @Test fun mismatchedResultsAndStaleCallbacksAreNotReportedAsParity() {
        open()
        adapter.observe(3, online, ConnectionDecision.Probe(1, false, false))
        adapter.observe(4, online, ConnectionDecision.Frame(1, ConnectionDecision.Kind.Broadcast, 7, stream to 6L))
        adapter.observe(5, online, ConnectionDecision.Closing(99, 1001))
        adapter.observe(6, ConnectionState.Revoked, ConnectionDecision.Failure(401, null, null, null, false))
        end(7)
        assertEquals(listOf(Rule.Stalled, Rule.Cursor, Rule.StaleSocket, Rule.RetryStopped, Rule.Grace, Rule.Phase),
            reports.map { it.rule })
    }

    @Test fun invalidCodesCannotWrapToARestartOrRejection() {
        open()
        adapter.observe(3, online, ConnectionDecision.Closing(1, 65536 + 1001))
        adapter.observe(4, online, ConnectionDecision.Failure(65536 + 401, 450, 0.5, 8000, false))
        end(5)
        assertEquals(List(2) { SyncMismatch(Rule.InvalidCode, Input.Failure) }, reports)
    }

    @Test fun nativeOrSinkFailureStopsOnlyThisObserverAndNeverLogsTheException() {
        val starts = AtomicInteger()
        val broken = ShadowSyncDriverAdapter(sink = { reports += it; error("private failure") },
            progress = { _, _ -> error("private progress") }, create = { starts.incrementAndGet(); error("private reason") })
        broken.observe(1, online, ConnectionDecision.Dial(1, stream to 44L))
        broken.awaitClosed()
        broken.observe(2, online, ConnectionDecision.Dial(2, null))
        broken.close()
        assertEquals(1, starts.get())
        assertEquals(listOf("domain=sync rule=NativeFailure input=Dial"), reports.map { it.toString() })
    }

    @Test fun queueIsBoundedAndShutdownDoesNotWaitForJniOrLeakAnOverflowedRuntime() {
        val entered = CountDownLatch(1)
        val resume = CountDownLatch(1)
        val thread = AtomicReference<Thread>()
        val runtime = AtomicReference<RustCore>()
        val slow = ShadowSyncDriverAdapter(reports::add, { count, errors -> progress += count to errors }, create = {
            thread.set(Thread.currentThread())
            entered.countDown()
            check(resume.await(10, TimeUnit.SECONDS))
            RustCore(Config(), object : CoreHost {
                override fun changed(version: Long) = error("unexpected wake")
                override fun run(effect: Effect) = error("unexpected effect")
            }).also { runtime.set(it) }
        }, capacity = 2)
        try {
            slow.observe(1, online, ConnectionDecision.Dial(1, null))
            assertTrue(entered.await(10, TimeUnit.SECONDS))
            assertNotSame(Thread.currentThread(), thread.get())
            repeat(1000) { slow.observe(2, online, ConnectionDecision.PhaseDeadline) }
            slow.close(); slow.close()
            assertEquals(1L, resume.count)
        } finally { resume.countDown() }
        slow.awaitClosed()
        assertEquals(listOf(3 to 1), progress)
        assertEquals(listOf(SyncMismatch(Rule.Overflow, Input.Worker)), reports)
        assertThrows(IllegalStateException::class.java) { runtime.get().flush(0) }
    }

    @Test fun actualOkHttpConnectionStillChoosesItsOwnResumeUrlAndProcessesASecondHello() = runBlocking {
        MockWebServer().use { server ->
            server.dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest) = MockResponse().setBody("""{"ok":true,"hub_id":"fixture"}""")
            }
            server.start(InetAddress.getLoopbackAddress(), 0)
            val sockets = LinkedBlockingQueue<Socket>()
            val events = LinkedBlockingQueue<ConnectionDecision>()
            val synced = CountDownLatch(2)
            val observer = object : ConnectionObserver {
                override fun observe(now: Long, state: ConnectionState, decision: ConnectionDecision) {
                    adapter.observe(now, state, decision)
                    events.add(decision)
                    if (decision is ConnectionDecision.Synced) synced.countDown()
                }
                override fun close() = adapter.close()
            }
            val config = HubConnectionConfig("fixture", null, "private-credential", listOf(Endpoint(server.url("/").toString(), "lan")), "test")
            OkHttpHubConnection(config, HubNetwork("fixture"), observer = observer, webSocketFactory = object : WebSocket.Factory {
                override fun newWebSocket(request: Request, listener: WebSocketListener): WebSocket {
                    val ws = Socket(request, listener)
                    listener.onOpen(ws, Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(101).message("ok").build())
                    sockets.add(ws)
                    return ws
                }
            }).use { connection ->
                val ws = requireNotNull(sockets.poll(10, TimeUnit.SECONDS))
                ws.hello(false, 2)
                withTimeout(10000) { connection.state.first { it == online } }
                ws.receive("""{"type":"todos","event_seq":6,"body":"private-payload"}""")
                ws.receive("""{"type":"extension_ui_stream","event_seq":80}""")
                ws.receive("""{"type":"hub_restarting"}""")
                ws.listener.onClosing(ws, 1001, "private-reason")
                val next = requireNotNull(sockets.poll(10, TimeUnit.SECONDS))
                assertEquals(stream, next.request().url.queryParameter("event_stream"))
                assertEquals("6", next.request().url.queryParameter("event_seq"))
                next.hello(true, 8)
                withTimeout(10000) { connection.currentHello.first { it?.generation == 2L } }
                assertTrue(next.sent.await(10, TimeUnit.SECONDS))
                assertTrue(synced.await(10, TimeUnit.SECONDS))
                assertTrue(connection.resumed)
            }
            adapter.awaitClosed()
            assertTrue(events.any { it is ConnectionDecision.Failure && (it.delayMillis ?: -1L) in 150L..400L })
            assertEquals(2, events.count { it is ConnectionDecision.Hello })
            assertEquals(events.size, progress.single().first)
            assertFalse(reports.toString(), reports.any { it.rule !in setOf(Rule.Phase, Rule.ClockOrder) })
            assertTrue(reports.any { it.rule == Rule.Phase && it.input == Input.Dial })
            assertFalse(reports.toString().contains("private"))
            assertFalse(reports.toString().contains(stream))
        }
    }

    private inner class Socket(private val request: Request, val listener: WebSocketListener) : WebSocket {
        val sent = CountDownLatch(1)
        fun receive(text: String) = listener.onMessage(this, text)
        fun hello(resumed: Boolean, seq: Long) = receive("""{"type":"hello","hub_id":"fixture","features":["client_hello"],"event_stream":"$stream","event_seq":$seq,"resumed":$resumed}""")
        override fun request() = request
        override fun queueSize() = 0L
        override fun send(text: String): Boolean { sent.countDown(); return true }
        override fun send(bytes: ByteString) = true
        override fun close(code: Int, reason: String?) = true
        override fun cancel() = Unit
    }
}
