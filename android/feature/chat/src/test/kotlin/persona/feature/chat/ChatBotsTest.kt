package persona.feature.chat

import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.junit4.StateRestorationTester
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.SessionKey
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.BotQuestion
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.SessionsRepository
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.SideFold
import persona.core.moduleapi.LocalUIPlacementState

/** A bot's chat on screen: whose it is, where its picker is, and what happens when the bot leaves it for a new main chat. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1000dp")
class ChatBotsTest {
    @get:Rule val rule = createComposeRule()

    private val machine = Machine("box", "MacBook", online = true)
    private fun chat(id: String, title: String, home: Boolean = false) =
        Session("box", id, title = title, agent = "claude", status = "idle", state = "idle", bot = SessionBot("b-1", "Helper", home))
    private val service = FakeAgentBots(helper)
    private val opened = mutableListOf<SessionKey>()
    private val bindings = ChatBotBindings(service, FakeBotChats(helperChats(java.time.Instant.now()))) { chat -> opened += chat }

    private var session by mutableStateOf(chat("side1", "Paint"))
    private var placed by mutableStateOf<MutableStateFlow<UIPlacementEditorState>?>(null)
    private fun header() {
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalUIPlacementState provides placed) {
                    val scope = rememberCoroutineScope()
                    val resources = LocalResources.current
                    val chrome = remember { ChatChromeState(resources, null, scope, {}, {}) }
                    ChatHeader(session, machine, listOf(session), chrome, null, false, onBack = {}, onOpenSession = {}, onConnectionDetails = {}, onOverlay = {},
                        bot = rememberChatBot(session, bindings, listOf(session)), bots = bindings)
                }
            }
        }
        rule.waitForIdle()
    }

    @Test fun theHeaderNamesTheBotAndTheChat() {
        header()
        rule.onNodeWithText("Helper", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithText("Paint · MacBook", useUnmergedTree = true).assertIsDisplayed()
        rule.runOnIdle { session = chat("home1", "Helper", home = true) }
        rule.onNodeWithText("Main chat · MacBook", useUnmergedTree = true).assertIsDisplayed()
        rule.runOnIdle { session = chat("side1", "Fix the login form").copy(bot = null) }
        rule.onNodeWithText("Fix the login form", useUnmergedTree = true).assertIsDisplayed()
        rule.onNodeWithText("Helper", useUnmergedTree = true).assertDoesNotExist()
    }

    private fun menuHas(entry: Boolean) {
        rule.onNodeWithContentDescription("More actions").performClick(); rule.waitForIdle()
        if (entry) rule.onNodeWithText("Bot chats").assertIsDisplayed() else rule.onNodeWithText("Bot chats").assertDoesNotExist()
    }

    @Test fun thePickerIsOffUntilItIsChosen() { header(); menuHas(false) }

    @Test fun chosenForMoreItOpensThePicker() {
        placed = botChatsLayout(UIPlacementVisibility.More)
        header(); menuHas(true)
        rule.onNodeWithText("Bot chats").performClick(); rule.waitForIdle()
        rule.onNodeWithText("Helper's chats").assertIsDisplayed()
    }

    @Test fun pinnedItIsInTheHeaderOfABotsChatAlone() {
        placed = botChatsLayout(UIPlacementVisibility.Pinned)
        header()
        rule.onNodeWithContentDescription("Bot chats").assertIsDisplayed()
        for (without in listOf(chat("login", "Fix the login form").copy(bot = null), chat("side1", "Paint").copy(machineId = "laptop"),
            chat("side1", "Paint").copy(bot = SessionBot("b-2", "Helper")))) {
            rule.runOnIdle { session = without }; rule.waitForIdle()
            rule.onNodeWithContentDescription("Bot chats").assertDoesNotExist()
        }
        // An older hub offers no list of a bot's chats.
        rule.runOnIdle { session = chat("side1", "Paint"); service.bots.value = listOf(helper.copy(chatsAvailable = false)) }; rule.waitForIdle()
        rule.onNodeWithContentDescription("Bot chats").assertDoesNotExist()
    }

    @Test fun onlyABotsChatFollowsTheBots() {
        header()
        assertEquals(1, service.following)
        rule.runOnIdle { session = chat("login", "Fix the login form").copy(bot = null) }; rule.waitForIdle()
        assertEquals(0, service.following)
    }

    private val sessions = object : SessionsRepository {
        override val machines = MutableStateFlow(listOf(machine))
        override val sessions = MutableStateFlow(listOf(chat("home1", "Helper", home = true)))
        override suspend fun refresh() = Unit
    }
    private val sent = mutableListOf<SessionKey>()
    private val outbox = MutableStateFlow(emptyList<OutboxMessage>())
    private fun page(): StateRestorationTester {
        val chats = object : ChatRepository {
            override fun observe(session: SessionKey) = MutableStateFlow(ChatSnapshot(items = listOf(Item("u1", 1, role = "user", kind = "text", text = "Hello")), loading = false))
            override suspend fun loadOlder(session: SessionKey) = Unit
            override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int): List<Item> = emptyList()
        }
        val sender = object : MessageSender {
            override val outbox = this@ChatBotsTest.outbox
            override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) { sent += session }
        }
        val interactions = object : InteractionCenter {
            override val pending = MutableStateFlow(emptyList<Interaction>())
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
        }
        val composer = ChatComposerState(ChatComposerDraft(text = "Half a thought"))
        return StateRestorationTester(rule).apply {
            setContent { PersonaTheme(reduceMotion = true) {
                ChatScreen(SessionKey("box", "home1"), chats, sender, interactions, sessions, onBack = {}, chrome = ChatChromeBindings(bots = bindings), composerState = composer)
            } }
            rule.waitForIdle()
        }
    }

    private val notice = "Helper has started a new main chat. Your draft and the messages you send here stay in this one."
    private val handedOver = "Helper has started a new main chat and took the open question with it: your answer goes there. " +
        "Your draft and the messages you send here stay in this one."

    @Test fun aReplacedMainChatSaysSoKeepsTheDraftAndLeavesOnlyWhenAsked() {
        val tester = page()
        rule.onNodeWithText(notice).assertDoesNotExist()
        rule.runOnIdle {
            sessions.sessions.value = listOf(chat("home1", "Home"), chat("home2", "Helper", home = true))
            service.bots.value = listOf(helper.copy(sessionId = "home2"))
        }
        rule.waitForIdle()
        rule.onNodeWithText(notice).assertIsDisplayed()
        rule.onNode(hasSetTextAction()).assertExists()
        rule.onNodeWithText("Half a thought", useUnmergedTree = true).assertExists()
        assertEquals("the page goes nowhere by itself", emptyList<Any>(), opened)
        tester.emulateSavedInstanceStateRestore()
        rule.waitForIdle()
        rule.onNodeWithText(notice).assertIsDisplayed()
        rule.onNodeWithText("Open new main chat").performClick()
        assertEquals(listOf(SessionKey("box", "home2")), opened)
        assertEquals(emptyList<SessionKey>(), sent)
    }

    @Test fun aQuestionTheNewMainChatTookOverSaysWhereItsAnswerGoes() {
        val _ = page()
        fun bot(vararg waiting: BotQuestion) = helper.copy(sessionId = "home2", needsYou = waiting.size, waiting = waiting.toList())
        fun moves(bot: AgentBot) { rule.runOnIdle { service.bots.value = listOf(bot) }; rule.waitForIdle() }
        fun lists(old: String) { rule.runOnIdle { sessions.sessions.value = listOf(chat("home1", "Home").copy(status = old), chat("home2", "Helper", home = true)) }; rule.waitForIdle() }
        lists("offline")
        val asked = BotQuestion("q1", "home1", ask = "Choose a color?")
        // Not known to be closed yet, another chat's question, a card that is no question, one only its own app answers.
        for (unsaid in listOf(asked, asked.copy(sessionId = "side1", closed = true), asked.copy(closed = true, ask = null), asked.copy(closed = true, terminalOnly = true))) {
            moves(bot(unsaid))
            rule.onNodeWithText(notice).assertIsDisplayed()
            rule.onNodeWithText(handedOver).assertDoesNotExist()
        }
        moves(bot(asked.copy(closed = true)))
        rule.onNodeWithText(handedOver).assertIsDisplayed()
        rule.onNodeWithText(notice).assertDoesNotExist()
        // A message from here opens the chat again. The question is still called closed long after, and the session lags a little.
        fun sending(on: Boolean) { rule.runOnIdle { outbox.value = if (on) listOf(OutboxMessage("m1", SessionKey("box", "home1"), "One more thing", DeliveryState.Sending)) else emptyList() }; rule.waitForIdle() }
        for (step in listOf({ sending(true) }, { sending(false) }, { lists("working") }, { lists("idle") })) {
            step()
            rule.onNodeWithText(handedOver).assertDoesNotExist()
            rule.onNodeWithText(notice).assertIsDisplayed()
        }
        // Closed once more, without a word from here.
        lists("offline")
        rule.onNodeWithText(handedOver).assertIsDisplayed()
        rule.onNodeWithText("Half a thought", useUnmergedTree = true).assertExists()
        assertEquals("nobody is moved, and nothing is sent", emptyList<Any>(), opened + sent)
        rule.onNodeWithText("Open new main chat").performClick()
        assertEquals(listOf(SessionKey("box", "home2")), opened)
        // Answered: the page is an old main chat again.
        moves(bot())
        rule.onNodeWithText(notice).assertIsDisplayed()
    }

    @Test fun aClosedChatOpenedFromItsQuestionSaysSoTooAndAnOpenOneDoesNot() {
        sessions.sessions.value = listOf(chat("home1", "Home").copy(status = "offline"), chat("home2", "Helper", home = true))
        service.bots.value = listOf(helper.copy(sessionId = "home2", waiting = listOf(BotQuestion("q1", "home1", ask = "Choose a color?"))))
        val _ = page()
        rule.onNodeWithText("Open new main chat").assertDoesNotExist()
        rule.runOnIdle { service.bots.value = listOf(helper.copy(sessionId = "home2", waiting = listOf(BotQuestion("q1", "home1", ask = "Choose a color?", closed = true)))) }
        rule.waitForIdle()
        rule.onNodeWithText(handedOver).assertIsDisplayed()
    }

    @Test fun anotherChatOfTheBotsIsNoReplacedMainChat() {
        sessions.sessions.value = listOf(chat("home1", "Paint"), chat("home2", "Helper", home = true))
        service.bots.value = listOf(helper.copy(sessionId = "home2"))
        page()
        rule.onNodeWithText(notice).assertDoesNotExist()
    }

    @Test fun aRowFromBeforeTheChangeLandsOnTheOldChatWhichSaysSo() {
        sessions.sessions.value = listOf(chat("home1", "Home"))
        service.bots.value = listOf(helper)
        page()
        rule.runOnIdle { service.bots.value = listOf(helper.copy(sessionId = "home2")) }
        rule.waitForIdle()
        rule.onNodeWithText(notice).assertIsDisplayed()
    }

    @Test fun anOpenBotChatIsNotMovedToTheMainOneItIsFoldedUnder() {
        val key = SessionKey("box", "home1")
        var rows by mutableStateOf(listOf(chat("home1", "Helper", home = true)))
        var stays = false
        val tester = StateRestorationTester(rule)
        tester.setContent { stays = rememberStaysOnBotChat(key, rows) }
        rule.waitForIdle()
        assertTrue(stays)
        rule.runOnIdle { rows = listOf(chat("home1", "Home").copy(foldedUnder = "home2"), chat("home2", "Helper", home = true)) }
        rule.waitForIdle()
        assertTrue(stays)
        tester.emulateSavedInstanceStateRestore()
        assertTrue(stays)
    }

    /** For about 1.6 s after the change the hub lists the new main chat, already marked as such, under the old one, then the other way round. */
    @Test fun neitherPageMovesWhileTheHubTurnsTheTwoAround() {
        val old = SessionKey("box", "home1"); val new = SessionKey("box", "home2")
        var rows by mutableStateOf(listOf(chat("home1", "Helper", home = true)))
        val shown = mutableListOf<Pair<SessionKey, SessionKey>>()
        rule.setContent {
            val pages = listOf(old, new).map { rememberChildSessionHome(it, rows, null, setOf(SideFold.FEATURE), connected = true, side = rememberStaysOnBotChat(it, rows)) }
            shown += pages[0].key to pages[1].key
            assertEquals("no page of its own is put over either", listOf(null, null), pages.map { it.shownSide(rows, setOf(SideFold.FEATURE)) })
        }
        rule.waitForIdle()
        fun folded(id: String, under: String, home: Boolean) = chat(id, id, home).copy(foldedUnder = under, foldedAs = "side")
        for (next in listOf(
            listOf(chat("home1", "Home"), folded("home2", "home1", home = true)),
            listOf(folded("home1", "home2", home = false), chat("home2", "Helper", home = true)),
            listOf(chat("home1", "Home"), folded("home2", "home1", home = true)), // the two answers out of order
            listOf(folded("home1", "home2", home = false), chat("home2", "Helper", home = true)),
        )) { rule.runOnIdle { rows = next }; rule.waitForIdle() }
        assertEquals(setOf(old to new), shown.toSet())
    }

    @Test fun aFoldedRunStillOpensUnderItsMainChat() {
        var stays = true
        rule.setContent { stays = rememberStaysOnBotChat(SessionKey("box", "run1"), listOf(chat("run1", "Look around").copy(foldedUnder = "home1"))) }
        rule.waitForIdle()
        assertFalse(stays)
    }
}
