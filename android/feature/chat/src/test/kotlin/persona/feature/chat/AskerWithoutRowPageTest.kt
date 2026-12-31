package persona.feature.chat

import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Delegate
import persona.core.contracts.Interaction
import persona.core.contracts.Question
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionsListEvent
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.HubPreferenceSet
import persona.core.contracts.api.TasksApi
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.tasks.TasksStore
import persona.core.hub.HttpTasksApi

/**
 * The main chat's answer stack over the real exact reads, against a hub on loopback (#51926): what it holds and whether it
 * opens by itself while the row of the session that asked is not there, is lost, fails or comes back.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class AskerWithoutRowPageTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
    private val asked = CopyOnWriteArrayList<String>()
    private val hidden = """{"machine_id":"box","session_id":"h","hidden_by_directory":true}"""
    private val plain = """{"machine_id":"box","session_id":"h"}"""
    /** What an exact read answers: a row, "" for an empty 200, or a [status]. */
    @Volatile private var row = hidden
    @Volatile private var status = 200
    @Volatile private var named = ""
    @Volatile private var waits = false
    private var revision = 0
    private val features = MutableStateFlow(setOf("sessions_lookup", "sessions_list"))
    private val server = MockWebServer().apply {
        dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val url = request.requestUrl!!
                asked += "${request.method} ${url.encodedPath}" + if (url.queryParameter("session_id") != null) " exact" else ""
                if (url.encodedPath != "/api/v1/sessions") return MockResponse().setResponseCode(404)
                if (url.queryParameter("session_id") == null) return MockResponse().setBody(
                    """{"sessions":[],"remove":[$named],"has_more":false,"revision":"e.${++revision}","total":0}""")
                while (waits) Thread.sleep(5)
                if (status != 200) return MockResponse().setResponseCode(status).setBody("{}")
                return MockResponse().setBody("""{"sessions":[$row],"remove":[],"has_more":false,"revision":"same","total":${if (row.isEmpty()) 0 else 1}}""")
            }
        }
        start()
    }
    private val state = MutableStateFlow(ConnectionState.Online)
    private val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 16)
    private val card = Interaction("c1", "box", "h", kind = "question", sessionTitle = "SECRET", foldedUnder = "trip",
        questions = listOf(Question(question = "SECRET?")), delegate = Delegate(reason = "Only the owner knows."), createdAt = "2026-11-10T08:00:00Z")
    private val sessions = listOf("main", "trip").map { Session("hub", it, title = it, status = "idle", state = "idle", assistant = true) }

    private lateinit var page: ChatPageRequests
    private lateinit var stack: ChatPageDecisionBundle
    private var dock = "closed"
    private val docks = CopyOnWriteArrayList<String>()
    private var there by mutableStateOf(true)
    private var allRequests by mutableStateOf(listOf(card))
    /** What the page has from the phone's own memory; the hub's list and mutes of this run are [listed] and [mutes]. */
    private var sessionList by mutableStateOf(sessions)
    private var listed: MutableSharedFlow<List<Session>>? = null
    private val mutes = MutableStateFlow<HubPreferenceSet?>(null)

    @After fun stop() { waits = false; scope.cancel(); server.shutdown() }

    private fun open() {
        val request: suspend (String, String, JsonElement?) -> Response = { path, method, body ->
            val sent = body?.toString()?.toRequestBody("application/json".toMediaType())
            withContext(Dispatchers.IO) { http.newCall(Request.Builder().url(server.url(path)).method(method, sent).build()).execute() }
        }
        // the module's own constructor over any transport, as its tests use it
        val api = HttpTasksApi::class.java.declaredConstructors.single {
            it.parameterTypes.map(Class<*>::getSimpleName) == listOf("Function4", "StateFlow", "Function4")
        }.newInstance(request, features, null) as TasksApi
        val store = TasksStore(api, object : HubConnection {
            override val state = this@AskerWithoutRowPageTest.state
            override val events = this@AskerWithoutRowPageTest.events
            override fun reconnect() = Unit
            override fun send(message: JsonObject): Boolean = error("must not send")
        }, scope, listed = listed, mutes = mutes.takeIf { listed != null })
        val main = SessionKey("hub", "main")
        rule.setContent {
            if (there) {
                page = rememberChatPageRequests(key = main, chrome = ChatChromeBindings(mainConversation = "main", tasks = store),
                    renderStyle = ChatRenderStyle.Assistant, composerService = null, snapshot = ChatSnapshot(items = emptyList(), loading = false),
                    sessionList = sessionList, machines = emptyList(), allRequests = allRequests, allMessages = emptyList(), session = sessions.first())
                // as ChatScreen reads and drives it
                stack = rememberChatPageDecisionBundle(main, page.decisions, LocalContext.current.applicationContext)
                val index = stack.state.selected(stack.ids)
                LaunchedEffect(stack.ids, stack.withheld, stack.autoShow) { stack.autoShow.onCards(stack.ids, stack.withheld) }
                LaunchedEffect(stack.ids, index) { stack.state.reconcile(stack.ids, index) }
                val now = if (index != null && stack.state.isOpen(stack.ids, stack.withheld)) "open ${stack.ids[index]}" else "closed"
                if (now != dock) { dock = now; docks += now }
            }
        }
        rule.waitForIdle()
    }

    private val cards get() = page.decisions.map { if (it.withheld) "(${it.id})" else it.id }.also {
        assertEquals(page.decisions.map { card -> !card.withheld }, page.decisions.map { card -> card.toString().contains("SECRET") })
    }
    private fun reads() = asked.count { it.endsWith("exact") }
    private fun until(what: () -> Boolean) = rule.waitUntil(10_000) { rule.mainClock.advanceTimeByFrame(); what() }
    /** A change of the hub's list, which [names] the session or not. */
    private fun hint(names: Boolean = false) {
        named = if (names) "\"[\\\"box\\\",\\\"h\\\"]\"" else ""
        val before = asked.size
        events.tryEmit(SessionsListEvent("r"))
        until { asked.size > before }
        Thread.sleep(200); rule.waitForIdle()
    }

    @Test fun aHiddenAskersCardIsNeverOpenedNorItsQuestionShown() {
        waits = true
        open()
        assertEquals(listOf("(c1)"), cards)
        waits = false
        until { cards.isEmpty() }
        row = ""; hint(names = true)
        assertEquals("the row is lost", emptyList<String>(), cards)
        val before = reads()
        repeat(7) { hint() }
        assertEquals("read again after 1, 3 and 7 hints", 3, reads() - before)
        status = 502; hint(names = true)
        assertEquals("a failure", emptyList<String>(), cards)
        assertEquals(emptyList<String>(), docks)
        assertTrue("only reads: $asked", asked.all { it.startsWith("GET ") })
    }

    @Test fun onceItIsShownForRealItOpensLikeAnyOther() {
        open()
        until { cards.isEmpty() }
        row = ""; hint(names = true)
        row = plain; hint(names = true)
        until { dock == "open c1" }
        assertEquals("once", listOf("open c1"), docks)
        assertEquals(listOf("c1"), cards)
    }

    @Test fun anOrdinaryCardOpensWithItsRowAndStaysAsItIsThroughALoss() {
        row = plain
        waits = true
        open()
        assertEquals("closed" to listOf("(c1)"), dock to cards)
        waits = false
        until { dock == "open c1" }
        row = ""; hint(names = true); hint()
        state.value = ConnectionState.Connecting; rule.waitForIdle(); state.value = ConnectionState.Online
        Thread.sleep(200); rule.waitForIdle()
        assertEquals("never closed nor opened anew", listOf("open c1"), docks)
        assertEquals(listOf("c1"), cards)
    }

    @Test fun oneThatIsNeverFoundOpensByTheUsersHandAlone() {
        row = ""
        open()
        until { reads() == 1 }
        repeat(3) { hint() }
        assertEquals("closed" to listOf("(c1)"), dock to cards)
        rule.runOnIdle { page.open("c1") }; rule.waitForIdle()
        until { dock == "open c1" }
        assertEquals(listOf("c1"), cards)
        // the page is left and entered again: still nobody knows
        rule.runOnIdle { there = false }; rule.waitForIdle(); rule.runOnIdle { there = true }; rule.waitForIdle()
        assertEquals("closed" to listOf("(c1)"), dock to cards)
    }

    /** No hello yet: nothing can be asked, so nothing is taken for an answer. */
    @Test fun offlineNothingIsShownUntilTheHubSaysMore() {
        features.value = emptySet()
        open()
        assertEquals("closed" to listOf("(c1)"), dock to cards)
        assertEquals(0, reads())
        features.value = setOf("sessions_lookup", "sessions_list")
        state.value = ConnectionState.Connecting; rule.waitForIdle(); state.value = ConnectionState.Online
        until { cards.isEmpty() }
        assertEquals(emptyList<String>(), docks)
    }

    /** A cold start with the rows of the last run, in which the session was still visible. The hub's answer takes its time. */
    @Test fun aKeptVisibleRowNeitherShowsTheQuestionNorOpensTheStackNorCountsAsShown() {
        waits = true
        listed = MutableSharedFlow(replay = 1)
        sessionList = sessions + Session("box", "h", title = "SECRET", status = "idle", state = "idle")
        open()
        assertEquals("closed" to listOf("(c1)"), dock to cards)
        waits = false; row = ""
        hint()
        assertEquals("an empty answer settles nothing", "closed" to listOf("(c1)"), dock to cards)
        // hidden elsewhere: the hub's list is without it, and its own row says so
        rule.runOnIdle { sessionList = sessions; listed!!.tryEmit(sessions); mutes.value = HubPreferenceSet() }
        row = hidden; hint(names = true)
        until { cards.isEmpty() }
        assertEquals("it never opened", emptyList<String>(), docks)
        // and once it is shown again it still has its one opening
        row = plain; hint(names = true)
        until { dock == "open c1" }
        assertEquals(listOf("open c1"), docks)
    }

    @Test fun anOrdinaryKeptRowOpensTheStackOnceTheHubHasGivenItsList() {
        waits = true
        listed = MutableSharedFlow(replay = 1)
        sessionList = sessions + Session("box", "h", status = "idle", state = "idle")
        open()
        assertEquals("closed" to listOf("(c1)"), dock to cards)
        rule.runOnIdle { listed!!.tryEmit(sessionList) }; Thread.sleep(200); rule.waitForIdle()
        assertEquals("it can still be muted", "closed" to listOf("(c1)"), dock to cards)
        rule.runOnIdle { mutes.value = HubPreferenceSet() }
        until { dock == "open c1" }
        assertEquals(listOf("open c1") to listOf("c1"), docks to cards)
    }

    @Test fun whatWasWrittenOutlastsTheCard() {
        val kept = HashMap<String, String?>()
        val journal = RequestDraftJournal(kept::get) { key, text -> if (text == null) kept.remove(key) else kept[key] = text }
        journal.save("pairing-a", card, AnswerDraft(text = "half an answer"))
        assertEquals("half an answer", journal.load("pairing-a", card).text)
        assertEquals("another account", "", journal.load("pairing-b", card).text)
        assertEquals("the same ids on another computer", "", journal.load("pairing-a", card.copy(machineId = "laptop")).text)
    }
}
