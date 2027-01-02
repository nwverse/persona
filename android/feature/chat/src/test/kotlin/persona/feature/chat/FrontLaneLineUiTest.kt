package persona.feature.chat

import androidx.compose.foundation.layout.Column
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertTextEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import kotlinx.serialization.json.putJsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.FrontLaneLead
import persona.core.contracts.FrontLaneLeadState
import persona.core.contracts.FrontLaneReceipt
import persona.core.contracts.FrontLaneWait
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TaskPlan
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.TasksApi
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.AssistantExtra
import persona.core.domain.tasks.TasksStore
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryPlacementRegion

/**
 * The front lane's line in the conversation (#52083): the message a busy main conversation did not get has one copy,
 * with its answer or the lead that has it, in the Web's words, and "Send to Persona instead" asks once.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp")
class FrontLaneLineUiTest {
    @get:Rule val rule = createComposeRule()

    private class Api(private val feed: List<FeedItem> = emptyList()) : TasksApi {
        override suspend fun todos(): List<Todo> = emptyList()
        override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse(feed)
        override suspend fun mainConversation(): String? = "main"
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = error("unused")
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = error("unused")
        override suspend fun acceptTask(todoId: String, askedAt: String) = error("unused")
        override suspend fun patchTodo(id: String, title: String?, notes: String?, done: Boolean?): Todo = error("unused")
        override suspend fun deleteTodo(id: String) = error("unused")
        override suspend fun linkTodoAgent(todoId: String, machineId: String, sessionId: String) = error("unused")
        override suspend fun unlinkTodoAgent(todoId: String, machineId: String, sessionId: String) = error("unused")
    }

    private class Connection : HubConnection {
        override val state = MutableStateFlow(ConnectionState.WaitingForNetwork)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject): Boolean = false
    }

    private fun store(feed: List<FeedItem> = emptyList()) = TasksStore(Api(feed), Connection(), CoroutineScope(Dispatchers.Unconfined))

    private fun host(
        sessions: List<Session> = emptyList(),
        onOpen: (SessionKey) -> Unit = {},
        onBack: (suspend (FrontLaneReceipt) -> Unit)? = {},
        backs: () -> Set<FrontLaneBack> = { emptySet() },
    ) = AssistantTaskHost(store(), "main", sessions, { it }, onOpen, { throw it }, {}, onFrontLaneBack = onBack, frontLaneBacks = backs)

    private fun answer() = FeedItem("n-answer", "main", "2026-12-31T10:00:00Z", "notice", body = buildJsonObject {
        put("text", "You asked: When is the dentist? Friday at 10.")
        putJsonObject("front_lane") {
            put("client_msg_id", "m1")
            put("said", "When is the dentist?")
            put("answer", "Friday at 10.")
        }
    })

    private fun handed(state: String?, waits: String? = null, part: Int? = null) =
        FeedItem("n-lead", "main", "2026-12-31T10:00:00Z", "notice", body = buildJsonObject {
            put("text", "Handed to Website: Move the download button up")
            putJsonObject("front_lane") {
                put("client_msg_id", "m2")
                put("said", "Move the download button up")
                if (part != null) put("part", part)
                putJsonObject("lead") {
                    put("id", "lead-1")
                    put("title", "Website")
                    if (state != null) put("state", state)
                    if (waits != null) put("waits", waits)
                }
            }
        })

    private fun show(item: FeedItem, host: AssistantTaskHost, style: AppStyle = AppStyle.Glass, dark: Boolean = false) {
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                Column { AssistantExtraLine(AssistantExtra.Feed(item), host) }
            }
        }
        rule.waitForIdle()
    }

    @Test fun anAnswerShowsTheMessageOnceWithItsAnswerInEveryStyle() {
        var style by mutableStateOf(AppStyle.Glass)
        var dark by mutableStateOf(false)
        val host = host()
        rule.setContent {
            PersonaTheme(style = style, darkTheme = dark, reduceMotion = true) {
                Column { AssistantExtraLine(AssistantExtra.Feed(answer()), host) }
            }
        }
        for (s in AppStyle.entries) for (d in listOf(false, true)) {
            style = s; dark = d
            rule.waitForIdle()
            rule.onNodeWithTag("front-lane-answer").assertIsDisplayed()
            // The transcript has no line for it, and the hub's plain words for an older client are not drawn beside it.
            rule.onAllNodesWithText("When is the dentist?").assertCountEquals(1)
            rule.onAllNodesWithText("Friday at 10.").assertCountEquals(1)
            rule.onNodeWithText("Answered while Persona was working").assertIsDisplayed()
            rule.onAllNodesWithTag("feed-notice").assertCountEquals(0)
            rule.onAllNodesWithTag("front-lane-take-back").assertCountEquals(0)
        }
    }

    @Test fun aWaitingLeadSaysWhyAndOffersPersonaInstead() {
        show(handed("waiting", "busy"), host())
        rule.onAllNodesWithText("Move the download button up").assertCountEquals(1)
        rule.onNodeWithText("Handed to Website").assertIsDisplayed()
        rule.onNodeWithTag("front-lane-lead-state").assertTextEquals("It is working and takes this next")
        rule.onNodeWithTag("front-lane-take-back").assertIsDisplayed()
        rule.onNodeWithText("Send to Persona instead").assertIsDisplayed()
    }

    @Test fun everyLeadStateHasTheWebsWords() {
        assertEquals(R.string.chat_front_lane_waiting, frontLaneLeadStatus(FrontLaneLead("l", "Website", FrontLaneLeadState.Waiting)))
        assertEquals(R.string.chat_front_lane_busy, frontLaneLeadStatus(FrontLaneLead("l", "Website", FrontLaneLeadState.Waiting, FrontLaneWait.Busy)))
        assertEquals(R.string.chat_front_lane_offline, frontLaneLeadStatus(FrontLaneLead("l", "Website", FrontLaneLeadState.Waiting, FrontLaneWait.Offline)))
        assertEquals(R.string.chat_front_lane_handed, frontLaneLeadStatus(FrontLaneLead("l", "Website", FrontLaneLeadState.Handed)))
        assertEquals(R.string.chat_front_lane_lead_answered, frontLaneLeadStatus(FrontLaneLead("l", "Website", FrontLaneLeadState.Answered)))
        assertEquals(R.string.chat_front_lane_refused, frontLaneLeadStatus(FrontLaneLead("l", "Website", FrontLaneLeadState.Refused)))
        assertEquals(null, frontLaneLeadStatus(FrontLaneLead("l", "Website", FrontLaneLeadState.Returned)))
        assertEquals(null, frontLaneLeadStatus(FrontLaneLead("l", "Website", null)))
    }

    @Test fun onceTheLeadHasItThereIsNothingToTakeBack() {
        show(handed("handed"), host())
        rule.onNodeWithTag("front-lane-lead-state").assertTextEquals("Working on it, the result comes back here")
        rule.onAllNodesWithTag("front-lane-take-back").assertCountEquals(0)
    }

    @Test fun anUnknownLeadStateNamesTheLeadAndOffersNothing() {
        show(handed("escalated", "busy"), host())
        rule.onAllNodesWithText("Move the download button up").assertCountEquals(1)
        rule.onNodeWithText("Handed to Website").assertIsDisplayed()
        rule.onAllNodesWithTag("front-lane-lead-state").assertCountEquals(0)
        rule.onAllNodesWithTag("front-lane-take-back").assertCountEquals(0)
    }

    @Test fun aMessageTakenBackIsOneLineAndTheTranscriptHasItsWords() {
        show(handed("returned"), host())
        rule.onNodeWithTag("front-lane-returned").assertTextEquals("Taken back from Website and sent to Persona")
        // The main conversation got the message itself, further down: its words are not drawn here a second time.
        rule.onAllNodesWithText("Move the download button up").assertCountEquals(0)
        rule.onAllNodesWithTag("front-lane-take-back").assertCountEquals(0)
    }

    @Test fun anOlderHubsNoticeIsDrawnAsBefore() {
        val plain = FeedItem("n-old", "main", "2026-12-31T10:00:00Z", "notice", body = buildJsonObject { put("text", "Persona restarted.") })
        show(plain, host())
        rule.onNodeWithTag("feed-notice").assertTextEquals("Persona restarted.")
        rule.onAllNodesWithTag("front-lane-answer").assertCountEquals(0)
        rule.onAllNodesWithTag("front-lane-lead").assertCountEquals(0)
    }

    @Test fun twoTapsAskOnceAndNameThePart() {
        val asked = mutableListOf<FrontLaneReceipt>()
        val gate = CompletableDeferred<Unit>()
        show(handed("waiting", part = 1), host(onBack = { asked += it; gate.await() }))

        rule.onNodeWithTag("front-lane-take-back").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("front-lane-take-back").performClick()
        rule.waitForIdle()

        assertEquals(1, asked.size)
        assertEquals("m2", asked.single().clientMessageId)
        assertEquals(1, asked.single().part)
        assertEquals("Move the download button up", asked.single().said)
        gate.complete(Unit)
    }

    @Test fun aConversationThatCannotSendOffersNoTakeBack() {
        show(handed("waiting"), host(onBack = null))
        rule.onNodeWithTag("front-lane-lead-state").assertTextEquals("Waiting for it to start")
        rule.onAllNodesWithTag("front-lane-take-back").assertCountEquals(0)
    }

    @Test fun theLeadsNameOpensItsConversationWhenTheListHasIt() {
        val opened = mutableListOf<SessionKey>()
        show(handed("handed"), host(sessions = listOf(Session("mac", "lead-1", title = "Website")), onOpen = opened::add))
        rule.onNodeWithTag("front-lane-lead-chat").performClick()
        assertEquals(listOf(SessionKey("mac", "lead-1")), opened)
    }

    @Test fun aLeadThisPhoneDoesNotListIsNamedWithoutALink() {
        val opened = mutableListOf<SessionKey>()
        val host = host(onOpen = opened::add)
        assertEquals(null, frontLaneLeadKey(FrontLaneLead("lead-1", "Website"), host))
        show(handed("handed"), host)
        rule.onNodeWithText("Handed to Website").assertIsDisplayed()
        assertTrue(opened.isEmpty())
    }

    @Test fun whileATakeBackShowsItsBubbleIsTheOnlyCopyOfTheWords() {
        var backs by mutableStateOf(setOf(FrontLaneBack("m2", null)))
        show(handed("waiting", "busy"), host(backs = { backs }))
        // On its way: the outgoing bubble below has the words, so the receipt leaves them and its button out.
        rule.onAllNodesWithTag("front-lane-said").assertCountEquals(0)
        rule.onAllNodesWithText("Move the download button up").assertCountEquals(0)
        rule.onNodeWithText("Handed to Website").assertIsDisplayed()
        rule.onNodeWithTag("front-lane-lead-state").assertTextEquals("It is working and takes this next")
        rule.onAllNodesWithTag("front-lane-take-back").assertCountEquals(0)

        // The owner deleted a failed one, or the lead kept the message: the bubble is gone and the receipt says the
        // words again, once.
        backs = emptySet()
        rule.waitForIdle()
        rule.onAllNodesWithText("Move the download button up").assertCountEquals(1)
        rule.onNodeWithTag("front-lane-take-back").assertIsDisplayed()
    }

    @Test fun aTakeBackOfAnotherPartOrMessageHidesNothing() {
        show(handed("waiting", part = 1), host(backs = { setOf(FrontLaneBack("m2", null), FrontLaneBack("m9", 1)) }))
        rule.onAllNodesWithText("Move the download button up").assertCountEquals(1)
        rule.onNodeWithTag("front-lane-take-back").assertIsDisplayed()
    }

    @Test fun theTakeBacksThatShowAreThisConversationsOwn() {
        val back = OutboxMessage("b1", main, "words", DeliveryState.Sending, frontLaneBack = "m2", frontLaneBackPart = 1)
        val refused = OutboxMessage("b2", main, "words", DeliveryState.Refused, frontLaneBack = "m4")
        assertEquals(setOf(FrontLaneBack("m2", 1), FrontLaneBack("m4", null)),
            frontLaneBacksShown(listOf(back, waiting("m3"), refused), main))
        assertTrue(frontLaneBacksShown(listOf(back), SessionKey("mac", "direction")).isEmpty())
        assertTrue(frontLaneBacksShown(listOf(waiting("m3")), main).isEmpty())
    }

    private fun layout(visibility: UIPlacementVisibility): UIPlacementEditorState {
        val region = SecondaryPlacementRegion.FrontLaneReceipt
        val bucket = UIPlacementBucket(UIPlacementScope("global"), region.region.id, region.actions.map {
            UIPlacementEntry(it.id, UIPlacementBinding(hosts = listOf("web", "android")), visibility)
        })
        return UIPlacementEditorState(
            UIPlacementSnapshot(UIPlacementLayout(baseline = listOf(bucket)), UIPlacementRecommendation("r", listOf(bucket))),
            UIPlacementAccess.Ready,
        )
    }

    private fun showWithLayout(item: FeedItem, host: AssistantTaskHost, visibility: UIPlacementVisibility) {
        val state = MutableStateFlow(layout(visibility))
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                CompositionLocalProvider(LocalUIPlacementState provides state) {
                    Column { AssistantExtraLine(AssistantExtra.Feed(item), host) }
                }
            }
        }
        rule.waitForIdle()
    }

    @Test fun bothControlsAreRegisteredPlacementsTheOwnerCanHide() {
        assertEquals("core/conversation.front-lane-receipt", SecondaryPlacementRegion.FrontLaneReceipt.region.id.raw)
        assertEquals(listOf("core/conversation.front-lane-lead-chat", "core/conversation.front-lane-take-back"),
            SecondaryPlacementRegion.FrontLaneReceipt.actions.map { it.id.raw })

        val opened = mutableListOf<SessionKey>()
        val host = host(sessions = listOf(Session("mac", "lead-1", title = "Website")), onOpen = opened::add)
        showWithLayout(handed("waiting", "busy"), host, UIPlacementVisibility.Hidden)
        // The receipt itself stays: the words, who has them and how it stands.
        rule.onAllNodesWithText("Move the download button up").assertCountEquals(1)
        rule.onNodeWithText("Handed to Website").assertIsDisplayed()
        rule.onNodeWithTag("front-lane-lead-state").assertTextEquals("It is working and takes this next")
        rule.onAllNodesWithTag("front-lane-take-back").assertCountEquals(0)
        rule.onNodeWithTag("front-lane-lead-chat").performClick()
        assertTrue(opened.isEmpty())
    }

    @Test fun anAcceptedLayoutThatShowsThemDrawsBoth() {
        val opened = mutableListOf<SessionKey>()
        val host = host(sessions = listOf(Session("mac", "lead-1", title = "Website")), onOpen = opened::add)
        showWithLayout(handed("waiting", "busy"), host, UIPlacementVisibility.More)
        rule.onNodeWithTag("front-lane-take-back").assertIsDisplayed()
        rule.onNodeWithTag("front-lane-lead-chat").performClick()
        assertEquals(listOf(SessionKey("mac", "lead-1")), opened)
    }

    private class Sender(messages: List<OutboxMessage>) : MessageSender {
        override val outbox = MutableStateFlow(messages)
        val kept = MutableSharedFlow<SessionKey>(extraBufferCapacity = 4)
        override val frontLaneKept: SharedFlow<SessionKey> = kept
        val settled = mutableListOf<Pair<SessionKey, String>>()
        override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = Unit
        override suspend fun settleAnsweredBeside(session: SessionKey, clientMessageId: String): Boolean {
            settled += session to clientMessageId
            outbox.value = outbox.value.filterNot { it.clientMessageId == clientMessageId }
            return true
        }
    }

    private val main = SessionKey("mac", "main")
    private fun waiting(id: String, session: SessionKey = main, state: DeliveryState = DeliveryState.Unknown, opId: String? = null) =
        OutboxMessage(id, session, "words", state, opId = opId)

    @Test fun theFeedNamesWhichOutgoingMessagesItHasWhole() {
        val feed = listOf(answer(), handed("handed", part = 1))
        // m1 is answered whole. m2's receipt is for one of its two requests: the message itself is still on its way.
        assertEquals(listOf("m1"), answeredBesideInOutbox(feed, listOf(waiting("m1"), waiting("m2"), waiting("m3")), main))
        // By the id its latest try went under, whatever its letters' case; never another conversation's message.
        assertEquals(listOf("retried"), answeredBesideInOutbox(feed, listOf(waiting("retried", opId = "M1")), main))
        assertTrue(answeredBesideInOutbox(feed, listOf(waiting("m1", SessionKey("mac", "direction"))), main).isEmpty())
        assertTrue(answeredBesideInOutbox(emptyList(), listOf(waiting("m1")), main).isEmpty())
        assertTrue(answeredBesideInOutbox(listOf(handed("handed", part = 1)), listOf(waiting("m2")), main).isEmpty())
    }

    @Test fun theOutgoingBubbleGoesOnceTheFeedHasTheMessageAlsoWithoutAReply() {
        val tasks = store(listOf(answer()))
        tasks.load("main")
        val sender = Sender(listOf(waiting("m1", state = DeliveryState.Sending), waiting("m3")))
        rule.setContent { FrontLaneOutboxEffects(main, tasks, sender) {} }
        rule.waitForIdle()

        assertEquals(listOf(main to "m1"), sender.settled)
        assertEquals(listOf("m3"), sender.outbox.value.map { it.clientMessageId })
    }

    @Test fun aTakeBackThatCameTooLateIsSaidInThisConversationOnly() {
        val notices = mutableListOf<String>()
        val sender = Sender(emptyList())
        rule.setContent { FrontLaneOutboxEffects(main, store(), sender) { notices += it } }
        rule.waitForIdle()

        sender.kept.tryEmit(SessionKey("mac", "direction"))
        sender.kept.tryEmit(main)
        rule.waitForIdle()

        assertEquals(listOf("The lead may have it already, so it stays there"), notices)
    }
}
