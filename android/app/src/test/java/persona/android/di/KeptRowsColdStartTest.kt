package persona.android.di

import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.net.NetworkInfo
import android.os.Looper
import androidx.arch.core.executor.ArchTaskExecutor
import androidx.arch.core.executor.TaskExecutor
import androidx.test.core.app.ApplicationProvider
import java.security.Security
import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.TimeoutCancellationException
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.collect
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.mockwebserver.SocketPolicy
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowNetworkCapabilities
import org.robolectric.shadows.ShadowNetworkInfo
import persona.android.PersonaApp
import persona.core.contracts.GroupKeys
import persona.core.contracts.SessionKey
import persona.core.data.HubCredentials
import persona.core.data.HubDataStore
import persona.core.data.StoredScope
import persona.core.data.addPairedHub
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.tasks.TrayNeedsYouRow
import persona.core.domain.tasks.assistantEntries
import persona.core.domain.tasks.passedUpAskers
import persona.core.domain.tasks.passedUpFrom
import persona.core.domain.tasks.trayNeedsYou
import persona.core.domain.tasks.trayRequests

/**
 * A cold start with what the last run kept (#52029): a session was visible then, and was hidden or muted on another device since.
 * Through the app's own runtime, storage, HTTP, socket, merged lists and mutes, as the main chat and the widget read them, against
 * two made-up hubs with a computer, sessions and cards of the very same ids. Only one of them hides or mutes.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], application = PersonaApp::class, shadows = [ShadowConnectionRuntimePersonaApp::class])
class KeptRowsColdStartTest {
    private val app: PersonaApp = ApplicationProvider.getApplicationContext()
    private var runtime: ConnectionRuntime? = null

    @Before fun setUpRuntime() {
        Security.addProvider(FakeAndroidKeyStoreProvider())
        ArchTaskExecutor.getInstance().setDelegate(object : TaskExecutor() {
            override fun executeOnDiskIO(runnable: Runnable) = runnable.run()
            override fun executeOnMainThread(runnable: Runnable) = runnable.run()
            override fun postToMainThread(runnable: Runnable) = runnable.run()
            override fun isMainThread() = Thread.currentThread() === Looper.getMainLooper().thread
        })
        val network = app.getSystemService(ConnectivityManager::class.java)
        shadowOf(network).setActiveNetworkInfo(ShadowNetworkInfo.newInstance(
            NetworkInfo.DetailedState.CONNECTED, ConnectivityManager.TYPE_WIFI, 0, true, NetworkInfo.State.CONNECTED))
        val capabilities = ShadowNetworkCapabilities.newInstance()
        shadowOf(capabilities).addTransportType(NetworkCapabilities.TRANSPORT_WIFI)
        shadowOf(network).setNetworkCapabilities(network.activeNetwork, capabilities)
    }
    private fun closeRuntimeOnly() {
        runtime?.groups?.value?.forEach { it.close() }
        runtime?.let { runBlocking { it.dataStore.close() } }
        runtime = null
    }
    @After fun closeRuntime() {
        closeRuntimeOnly()
        ArchTaskExecutor.getInstance().setDelegate(null)
        Security.removeProvider("AndroidKeyStore")
        app.scope.cancel()
    }

    private class Hub(val id: String) : AutoCloseable {
        @Volatile var hidden = false
        @Volatile var mutes = """{"spaces":[],"sessions":[],"allowed":[]}"""
        /** How it answers: "ok", "slow" (not yet), "empty" (exact reads without a row), "502", "away" (no connection at all). */
        @Volatile var mode = "ok"
        private var revision = 0
        val asked = CopyOnWriteArrayList<String>()
        private val sockets = CopyOnWriteArrayList<WebSocket>()
        private fun row(session: String, extra: String) = """{"machine_id":"studio","session_id":"$session","title":"SECRET $session","status":"idle","state":"idle","updated_at":"2030-01-01T00:00:00Z","manager":"assistant"$extra}"""
        private val quiet get() = if (hidden) ""","hidden_by_directory":true""" else ""
        val helper get() = row("helper", ""","space_name":"yard"$quiet""")
        val solo get() = row("solo", ""","state":"needs_you","status":"blocked","pending_interactions":1$quiet""")
        private val rows get() = listOf(row("main", ""","assistant":true"""), row("trip", ""","assistant":true""")) + if (hidden) emptyList() else listOf(helper, solo)
        private fun card(id: String, session: String, extra: String) = """{"id":"$id","machine_id":"studio","session_id":"$session","session_title":"SECRET $session","kind":"question","created_at":"2030-01-01T00:00:00Z",
            "manager":"assistant","summary":"SECRET question of $session","questions":[{"question":"SECRET question of $session"}]$extra}"""
        private val cards get() = listOf(card("up", "helper", ""","folded_under":"trip","delegate":{"reason":"Only the owner knows."}"""), card("own", "solo", ""))
        fun push(frame: String) = sockets.forEach { it.send(frame.replace("\n", "")) }
        fun drop() = sockets.toList().forEach { sockets -= it; it.close(1001, "away") }
        private fun json(body: String) = MockResponse().setHeader("Content-Type", "application/json").setBody(body)
        private fun page(rows: List<String>) = json("""{"sessions":[${rows.joinToString()}],"total":${rows.size},"has_more":false,"revision":"r${++revision}","remove":[],"machine":{},"project":{},"group":{},"state":{}}""")
        val server = MockWebServer().apply {
            dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest): MockResponse {
                    val url = request.requestUrl!!
                    val path = url.encodedPath
                    if (mode == "away") return MockResponse().setSocketPolicy(SocketPolicy.DISCONNECT_AT_START)
                    asked += "${request.method} $path" + (url.queryParameter("session_id")?.let { " $it" } ?: "")
                    val content = path == "/api/v1/sessions" || path == "/api/v1/mutes" || path == "/api/v1/interactions" || path == "/api/v1/machines"
                    while (content && mode == "slow") Thread.sleep(10)
                    if (content && mode == "502") return MockResponse().setResponseCode(502).setBody("{}")
                    return when (path) {
                        "/api/v1/health" -> json("""{"ok":true,"hub_id":"$id"}""")
                        "/api/v1/ws" -> MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
                            override fun onOpen(webSocket: WebSocket, response: Response) {
                                sockets += webSocket
                                webSocket.send("""{"type":"hello","hub_id":"$id","features":["client_ops","sessions_lookup","sessions_list"],"endpoints":[]}""")
                            }
                        })
                        "/api/v1/machines" -> json("""{"machines":[{"id":"studio","name":"Studio","online":true}]}""")
                        "/api/v1/sessions" -> when (url.queryParameter("session_id")) {
                            null -> if (url.queryParameter("since") != null) page(emptyList()) else page(rows)
                            "helper" -> page(if (mode == "empty") emptyList() else listOf(helper))
                            else -> page(emptyList())
                        }
                        "/api/v1/interactions" -> json("""{"interactions":[${cards.joinToString()}]}""")
                        "/api/v1/mutes" -> json(mutes)
                        "/api/v1/pins" -> json("""{"spaces":[],"sessions":[],"allowed":[]}""")
                        else -> MockResponse().setResponseCode(404)
                    }
                }
            }
            start()
        }
        override fun close() { mode = "ok"; server.shutdown() }
    }

    private suspend fun until(what: String, holds: suspend () -> Boolean) = withContext(Dispatchers.IO) {
        try { withTimeout(20_000) { while (!holds()) delay(20) } } catch (_: TimeoutCancellationException) { throw AssertionError("Not reached: $what") }
    }

    /** The app from a start to its end, and everything the main chat of each hub listed meanwhile. */
    private inner class Run(val stacks: GroupStacks) {
        private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        private val sessions = mergedSessions(stacks)
        private val pending = mergedInteractions(stacks)
        private val preferences = mergedPreferences(stacks)
        val seen = CopyOnWriteArrayList<Pair<String?, String>>()
        fun stack(hub: String?) = stacks.stacks.value.firstOrNull { it.namespace == hub }

        /** The count, and each card: passed up ("up") or an Agent's own ("agent"), with a question mark while it has no words. */
        fun tray(hub: String?): String {
            val tasks = stack(hub)?.tasks ?: return "none"
            val main = GroupKeys.key(SessionKey("studio", "main"), hub)
            val mutes = preferences.preferences.value.mutes.run { AgentPreferences(spaces, sessions, allowed) }
            val all = sessions.sessions.value
            val cards = pending.pending.value
            val from = passedUpFrom(setOf("trip"), all, main, mutes, tasks.askers.value, passedUpAskers(cards, main, setOf("trip")), rowsDecide = !tasks.hearsList)
            val rows = all.filter { GroupKeys.namespaceOf(it.machineId) == hub }.map { it.copy(machineId = GroupKeys.raw(it.machineId)) }
            val requests = trayRequests(main, cards, rows, emptySet(), "assistant", "assistant", includeSessionlessOwnerCards = true, passedUpFrom = from)
            val tray = trayNeedsYou("main", assistantEntries("main", "main", emptyList(), rows, requests, emptyList(), emptyList(), 0L), requests, emptyList(), true, true, from)
            return "${tray.count}" + tray.rows.map { row -> (row as TrayNeedsYouRow.Card).let { (if (it.entry == null) " up" else " agent") + if ("SECRET" in it.request.toString()) "" else "?" } }.sorted().joinToString("")
        }

        fun watch(hub: String?) {
            scope.launch(Dispatchers.Unconfined) {
                while (stack(hub) == null) delay(1)
                combine(sessions.sessions, pending.pending, preferences.preferences, stack(hub)!!.tasks!!.askers) { _, _, _, _ -> }.collect {
                    val now = tray(hub)
                    if (seen.lastOrNull { it.first == hub }?.second != now) seen += hub to now
                }
            }
            // as an open main chat, and the widget's source, follow who asked
            scope.launch { while (stack(hub) == null) delay(1); stack(hub)!!.tasks!!.follow(setOf(SessionKey("studio", "helper"))).collect() }
        }

        /** Once what the next start will have is on the disk. */
        suspend fun end() {
            for (hub in listOf(null, WORK)) until("it is kept") {
                val kept = stack(hub)!!.repositories.snapshots
                kept.read("sessions").orEmpty().contains("solo") && kept.read("interactions").orEmpty().contains("SECRET question") && kept.read("preferences") != null
            }
            scope.cancel()
            closeRuntimeOnly()
        }
    }

    private suspend fun start(): Run {
        val again = ConnectionRuntime(app).also { runtime = it }
        val run = Run(GroupStacks(app, again, StoredTranslationSettings(app.getSharedPreferences("kept-rows-test", 0))))
        run.watch(null); run.watch(WORK)
        again.start()
        again.settled()
        return run
    }

    /** What is hidden or muted elsewhere between two runs, how that hub answers the second, and what the main chat ends with once it does. */
    private fun coldStart(change: Hub.() -> Unit, mode: String, ends: String) = runBlocking {
        Hub("home-hub").use { home -> Hub("work-hub").use { work ->
            val parent = CoroutineScope(SupervisorJob() + Dispatchers.IO)
            val store = HubDataStore(app, parent) { _, _ -> error("The fixture only writes pairing data") }
            try {
                for ((at, hub) in listOf(home to "g00000001", work to WORK).withIndex()) {
                    val scope = store.storeHub(HubCredentials(hub.first.server.url("/").toString(), hub.first.id, null, emptyList(), "test-token", deviceId = "device-${hub.first.id}"))
                    store.change { it.addPairedHub(StoredScope.of(scope), null, at + 1L) { hub.second } }
                }
            } finally { store.close(); parent.cancel() }
            start().apply { until("the first run") { tray(null) == ORDINARY && tray(WORK) == ORDINARY }; end() }

            work.asked.clear()
            work.change()
            work.mode = mode
            if (mode == "away") work.drop()
            val run = start()
            until("both hubs' cards") { run.tray(null) == ORDINARY && run.tray(WORK) in listOf("2 agent? up?", "1 up?") }
            if (mode == "502") until("the mutes are asked for again") { work.asked.count { it == "GET /api/v1/mutes" } > 1 }
            withContext(Dispatchers.IO) { delay(500) }
            val before = run.seen.filter { it.first == WORK }.map { it.second }
            assertEquals("counted, without a word", if (mode == "empty") "1 up?" else "2 agent? up?", before.last())
            assertTrue("not for a moment: $before", before.all { it == "0" || "agent " !in "$it " && "up " !in "$it " })

            work.mode = "ok"
            if (mode == "502" || mode == "away") { work.drop(); run.stack(WORK)!!.connection.reconnect() }
            var hints = 0
            until("$ends, not ${run.tray(WORK)}") {
                // one without a row is read again after 1, 2, 4, ... changes of the list, however many there were before
                if (mode == "empty" && hints < 40) work.push("""{"type":"sessions_list","revision":"next-${hints++}"}""")
                run.tray(WORK) == ends
            }
            val all = run.seen.filter { it.first == WORK }.map { it.second }
            if ("up" !in ends) assertTrue("what is silenced never says a word: $all", all.none { "up " in "$it " })
            if ("agent" !in ends) assertTrue("$all", all.none { "agent " in "$it " })
            assertEquals("the other hub's of the same ids", ORDINARY, run.tray(null))
            assertTrue("nothing is sent: ${work.asked}", work.asked.all { it.startsWith("GET ") })
        } }
    }

    private val hides: Hub.() -> Unit = { hidden = true }
    private val mutesIt: Hub.() -> Unit = { mutes = """{"spaces":["studio/yard"],"sessions":[],"allowed":[]}""" }

    @Test fun hiddenWhileTheHubIsSlow() = coldStart(hides, "slow", "0")
    @Test fun hiddenWhileTheHubFails() = coldStart(hides, "502", "0")
    @Test fun hiddenWhileThePhoneIsOffline() = coldStart(hides, "away", "0")
    @Test fun hiddenAndTheExactReadHasNoRow() = coldStart(hides, "empty", "0")
    // Muting a space keeps what was passed up to its own chat. An Agent's own card is listed all the same, as before.
    @Test fun mutedWhileTheHubIsSlow() = coldStart(mutesIt, "slow", "1 agent")
    @Test fun mutedWhileTheHubFails() = coldStart(mutesIt, "502", "1 agent")
    @Test fun mutedWhileThePhoneIsOffline() = coldStart(mutesIt, "away", "1 agent")
    @Test fun anOrdinaryOneIsBackWithTheHubsAnswer() = coldStart({}, "slow", ORDINARY)
    @Test fun anOrdinaryOneIsBackAfterAStartOffline() = coldStart({}, "away", ORDINARY)

    private companion object {
        const val WORK = "g0000000b"
        const val ORDINARY = "2 agent up"
    }
}
