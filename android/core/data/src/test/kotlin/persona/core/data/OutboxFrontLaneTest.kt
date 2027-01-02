package persona.core.data

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ComposerDelivery
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult

/**
 * The outbox and the front lane (#52083): a message the hub took beside the busy main conversation has exactly one
 * visible copy, the feed's, and "Send to Persona instead" asks once and the same on every try.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class OutboxFrontLaneTest {
    private val scope = HubScope("hub", "front-lane")
    private val main = SessionKey("mac", "main")
    private val direction = SessionKey("mac", "direction")
    private val agent = SessionKey("mac", "agent")

    /** Answers each send with the next scripted result, then with [otherwise]. */
    private class Transport(
        private val otherwise: MessageTransportResult = MessageTransportResult.Accepted,
        vararg script: MessageTransportResult,
    ) : MessageTransport {
        override val readyToSend = MutableStateFlow(true)
        override var supportsClientOps = false
        val requests = mutableListOf<MessageRequest>()
        private val next = ArrayDeque(script.toList())
        /** When set, a send waits for it: the hub has the message and the phone has no answer yet. */
        var gate: CompletableDeferred<MessageTransportResult>? = null
        override suspend fun send(request: MessageRequest): MessageTransportResult {
            requests += request
            gate?.let { return it.await() }
            return next.removeFirstOrNull() ?: otherwise
        }
    }

    private fun OutboxMessageSender.shown() = outbox.value.map { it.clientMessageId }

    @Test fun aMessageAnsweredBesideTheConversationLeavesNoBubbleNoErrorAndNoRetry() = runTest {
        val store = MemoryOutboxStore()
        val transport = Transport(MessageTransportResult.AnsweredBeside)
        val sender = OutboxMessageSender(scope, store, transport, backgroundScope)

        sender.send(main, "When is the dentist?", "m1")
        runCurrent()

        assertEquals(OutboxState.Kept, store.state("m1"))
        assertNull(store.entries.value.single().error)
        assertTrue("the feed's line is the only copy", sender.shown().isEmpty())
        // Nothing asks again: not the review deadline, not the sent grace, not a later wake or a manual retry.
        advanceTimeBy(120_000)
        runCurrent()
        assertFalse(sender.retry("m1"))
        sender.nudge()
        runCurrent()
        assertEquals(1, transport.requests.size)
        assertEquals(OutboxState.Kept, store.state("m1"))
        assertTrue(sender.awaitingNothing())
        sender.close()
    }

    /** No chat is kept syncing for a transcript line that will never come. */
    private fun OutboxMessageSender.awaitingNothing(): Boolean = outbox.value.none { it.state == DeliveryState.Sent }

    @Test fun anOrdinaryBareReceiptIsStillAMessageWaitingForItsLine() = runTest {
        val store = MemoryOutboxStore()
        val transport = Transport(MessageTransportResult.Accepted)
        val sender = OutboxMessageSender(scope, store, transport, backgroundScope)

        sender.send(main, "hello", "m1")
        runCurrent()

        // An older hub, or a hub with the switch off: delivered, and its bubble stays until the transcript shows it.
        assertEquals(OutboxState.Sent, store.state("m1"))
        assertEquals(listOf("m1"), sender.shown())
        assertEquals(DeliveryState.Sent, sender.outbox.value.single().state)
        sender.close()
    }

    @Test fun onlyAMessageTypedInTheMainComposerAndATakeBackDeclareTheLane() = runTest {
        val transport = Transport()
        val sender = OutboxMessageSender(scope, MemoryOutboxStore(), transport, backgroundScope)

        sender.sendTypedInMain(main, "typed in the main chat", "typed", null, null, null)
        assertTrue(sender.takeBackFromLead(main, "taken back", "back", "m0", null))
        // Share, a widget, the capsule, an intent, a notification reply, a card, an app-written message, a switch
        // and every Agent chat go the ordinary way.
        sender.send(main, "plain", "plain")
        sender.send(main, "shared", "shared", null, null, null, "share")
        sender.send(main, "from a card", "card", null, null, null, "card", emptyList(), null)
        sender.send(agent, "to an agent", "agent", null, null, null, null, emptyList(), true)
        sender.sendApplyingSwitch(main, "with a switch", "switch")
        runCurrent()

        assertEquals(7, transport.requests.size)
        for (request in transport.requests) {
            val declares = request.clientMessageId in setOf("typed", "back")
            assertEquals(request.clientMessageId, declares, request.frontLane)
            assertEquals(request.clientMessageId, if (declares) "agent_message_hold, front_lane" else "agent_message_hold",
                request.headers["X-Persona-Features"])
            if (request.clientMessageId != "back") assertTrue(request.clientMessageId, request.frontLaneFields.isEmpty())
        }
        // What another surface builds for the same transport (the headset's own send) says nothing of the lane.
        assertEquals("agent_message_hold", MessageRequest(scope, main, "from elsewhere", "m3").headers["X-Persona-Features"])
        sender.close()
    }

    @Test fun takeBackAsksTheSameOnEveryTry() = runTest {
        val store = MemoryOutboxStore()
        // Nothing reached the hub the first time, and the second answer is lost: three tries of one message.
        val transport = Transport(MessageTransportResult.Accepted, MessageTransportResult.NotSent, MessageTransportResult.NoReceipt)
        val sender = OutboxMessageSender(scope, store, transport, backgroundScope)
        runCurrent() // what the outbox does as it starts, so that one wake is one try

        assertTrue(sender.takeBackFromLead(main, "book the dentist for Friday", "back-1", "m1", 1))
        runCurrent()
        assertEquals(OutboxState.WaitingForNetwork, store.state("back-1"))
        assertTrue(sender.retry("back-1"))
        runCurrent()
        assertEquals(OutboxState.Unknown, store.state("back-1"))
        assertTrue(sender.confirm("back-1", delivered = false))
        assertTrue(sender.retry("back-1"))
        runCurrent()

        assertEquals(3, transport.requests.size)
        for (request in transport.requests) {
            assertEquals("book the dentist for Friday", request.text)
            assertEquals("back-1", request.clientMessageId)
            assertEquals("m1", request.frontLaneBack)
            assertEquals(1, request.frontLaneBackPart)
            assertNull("a take-back follows no message", request.frontLaneFollows)
            assertTrue("every try of a take-back declares the lane", request.frontLane)
        }
        assertEquals(OutboxState.Sent, store.state("back-1"))
        sender.close()
    }

    @Test fun takeBackSurvivesTheAppBeingKilledBeforeItWentOut() = runTest {
        val store = MemoryOutboxStore()
        val offline = Transport().apply { readyToSend.value = false }
        val first = OutboxMessageSender(scope, store, offline, backgroundScope)
        assertTrue(first.takeBackFromLead(main, "Move the download button up", "back-1", "m1", null))
        runCurrent()
        assertTrue(offline.requests.isEmpty())
        first.close()

        val online = Transport()
        val restarted = OutboxMessageSender(scope, store, online, backgroundScope)
        runCurrent()

        val request = online.requests.single()
        assertEquals("Move the download button up", request.text)
        assertEquals("m1", request.frontLaneBack)
        assertNull(request.frontLaneBackPart)
        assertEquals(mapOf("front_lane_back" to kotlinx.serialization.json.JsonPrimitive("m1")), request.frontLaneFields)
        // The button was tapped again after the restart, while the first ask still stands: nothing more goes out.
        assertFalse(restarted.takeBackFromLead(main, "Move the download button up", "back-2", "m1", null))
        runCurrent()
        assertEquals(1, online.requests.size)
        assertEquals(1, store.entries.value.size)
        restarted.close()
    }

    @Test fun takeBackAfterAnInterruptedSendAsksTheSameAgain() = runTest {
        val store = MemoryOutboxStore()
        val transport = Transport()
        transport.gate = CompletableDeferred()
        val first = OutboxMessageSender(scope, store, transport, backgroundScope)
        assertTrue(first.takeBackFromLead(main, "book the dentist", "back-1", "m1", 1))
        runCurrent()
        assertEquals(OutboxState.Sending, store.state("back-1"))
        // The process dies with the request under way: the row is restored as unknown, and the hub knows the op id.
        first.close()
        store.recoverInterrupted()

        val again = Transport().apply { supportsClientOps = true }
        val restarted = OutboxMessageSender(scope, store, again, backgroundScope)
        runCurrent()

        val request = again.requests.first()
        assertEquals("back-1", request.opId)
        assertEquals("m1", request.frontLaneBack)
        assertEquals(1, request.frontLaneBackPart)
        restarted.close()
    }

    @Test fun twoTapsSendOnce() = runTest {
        val store = MemoryOutboxStore()
        val transport = Transport()
        transport.gate = CompletableDeferred()
        val sender = OutboxMessageSender(scope, store, transport, backgroundScope)

        assertTrue(sender.takeBackFromLead(main, "book the dentist", "back-1", "m1", 1))
        assertFalse(sender.takeBackFromLead(main, "book the dentist", "back-2", "m1", 1))
        runCurrent()
        assertFalse("also while the first is under way", sender.takeBackFromLead(main, "book the dentist", "back-3", "m1", 1))
        transport.gate!!.complete(MessageTransportResult.Accepted)
        runCurrent()
        assertFalse("and once it went in", sender.takeBackFromLead(main, "book the dentist", "back-4", "m1", 1))
        runCurrent()

        assertEquals(listOf("back-1"), transport.requests.map { it.clientMessageId })
        assertEquals(listOf("back-1"), store.entries.value.map { it.clientMessageId })
        // The other request of the same message, and the same message in another conversation, are asks of their own.
        transport.gate = null
        assertTrue(sender.takeBackFromLead(main, "move the button", "back-5", "m1", null))
        assertTrue(sender.takeBackFromLead(direction, "book the dentist", "back-6", "m1", 1))
        runCurrent()
        assertEquals(listOf("back-1", "back-5", "back-6"), transport.requests.map { it.clientMessageId })
        sender.close()
    }

    @Test fun undoDoesNotBringBackATakeBackThatWasAskedForAgain() = runTest {
        val store = MemoryOutboxStore()
        val offline = Transport().apply { readyToSend.value = false }
        val sender = OutboxMessageSender(scope, store, offline, backgroundScope)
        assertTrue(sender.takeBackFromLead(main, "book the dentist", "back-1", "m1", null))
        runCurrent()
        val deleted = sender.outbox.value.single()
        assertTrue(sender.cancel("back-1"))
        // Nothing else asks for it: Undo brings it back.
        sender.restore(deleted)
        runCurrent()
        assertEquals(listOf("back-1"), sender.shown())

        assertTrue(sender.cancel("back-1"))
        assertTrue(sender.takeBackFromLead(main, "book the dentist", "back-2", "m1", null))
        sender.restore(deleted)
        runCurrent()
        assertEquals("one copy of the words", listOf("back-2"), sender.shown())
        assertEquals(OutboxState.Cancelled, store.state("back-1"))
        sender.close()
    }

    @Test fun aTakeBackTheLeadHasByTheComposersRetryIsSaidToo() = runTest {
        val store = MemoryOutboxStore()
        val sender = OutboxMessageSender(scope, store, Transport(MessageTransportResult.HubError("input_draft", "none")), backgroundScope)
        val kept = mutableListOf<SessionKey>()
        backgroundScope.launch { sender.frontLaneKept.collect { kept += it } }
        assertTrue(sender.takeBackFromLead(main, "book the dentist", "back-1", "m1", null))
        runCurrent()
        assertEquals(OutboxState.Refused, store.state("back-1"))

        sender.beginComposerRetry("back-1", "again")
        sender.recordComposerDelivery("back-1", ComposerDelivery(DeliveryState.Sent), "again", MessageTransportResult.AnsweredBeside)
        runCurrent()
        assertEquals(OutboxState.Kept, store.state("back-1"))
        assertEquals(listOf(main), kept)
        sender.close()
    }

    @Test fun aTakeBackTheLeadAlreadyHasIsPutAwayAndSaidOnce() = runTest {
        val store = MemoryOutboxStore()
        val transport = Transport(MessageTransportResult.AnsweredBeside)
        val sender = OutboxMessageSender(scope, store, transport, backgroundScope)
        val kept = mutableListOf<SessionKey>()
        backgroundScope.launch { sender.frontLaneKept.collect { kept += it } }
        runCurrent()

        assertTrue(sender.takeBackFromLead(main, "book the dentist", "back-1", "m1", null))
        runCurrent()

        assertEquals(listOf(main), kept)
        assertEquals(OutboxState.Kept, store.state("back-1"))
        assertTrue("its words stay with the receipt alone", sender.shown().isEmpty())
        assertEquals(1, transport.requests.size)
        // An ordinary message answered beside the conversation says nothing of a lead.
        sender.send(main, "When is the dentist?", "m2")
        runCurrent()
        assertEquals(listOf(main), kept)
        // The receipt may still offer the button (another device asked first and did not get in): a new tap asks again.
        assertTrue(sender.takeBackFromLead(main, "book the dentist", "back-2", "m1", null))
        sender.close()
    }

    @Test fun theFeedArrivingBeforeTheReplyDropsTheBubbleAndTheLateReplyChangesNothing() = runTest {
        val store = MemoryOutboxStore()
        val transport = Transport()
        transport.gate = CompletableDeferred()
        val sender = OutboxMessageSender(scope, store, transport, backgroundScope)

        sender.send(main, "When is the dentist?", "m1")
        runCurrent()
        assertEquals(listOf("m1"), sender.shown())

        assertTrue(sender.settleAnsweredBeside(main, "m1"))
        runCurrent()
        assertTrue(sender.shown().isEmpty())
        assertEquals(OutboxState.Kept, store.state("m1"))

        transport.gate!!.complete(MessageTransportResult.AnsweredBeside)
        runCurrent()
        advanceTimeBy(120_000)
        runCurrent()
        assertEquals(OutboxState.Kept, store.state("m1"))
        assertTrue(sender.shown().isEmpty())
        assertEquals(1, transport.requests.size)
        assertFalse("nothing waits under it any more", sender.settleAnsweredBeside(main, "m1"))
        sender.close()
    }

    @Test fun theFeedAloneSettlesAMessageWhoseSendNeverAnswered() = runTest {
        val store = MemoryOutboxStore()
        // The answer is lost, and the hub has no operation receipts to ask: the phone cannot tell what became of it.
        val transport = Transport(MessageTransportResult.NoReceipt)
        val sender = OutboxMessageSender(scope, store, transport, backgroundScope)

        sender.send(main, "When is the dentist?", "m1")
        runCurrent()
        assertEquals(OutboxState.Unknown, store.state("m1"))
        assertEquals(listOf("m1"), sender.shown())

        // Another conversation's feed says nothing of this one's message.
        assertFalse(sender.settleAnsweredBeside(direction, "m1"))
        assertFalse(sender.settleAnsweredBeside(main, "another-message"))
        assertEquals(listOf("m1"), sender.shown())

        assertTrue(sender.settleAnsweredBeside(main, "M1"))
        runCurrent()
        assertTrue(sender.shown().isEmpty())
        assertEquals(OutboxState.Kept, store.state("m1"))
        // The review deadline finds nothing to escalate, and nothing is sent a second time.
        advanceTimeBy(120_000)
        runCurrent()
        assertEquals(OutboxState.Kept, store.state("m1"))
        assertEquals(1, transport.requests.size)
        sender.close()
    }

    @Test fun theFeedNamesARetriedMessageByTheIdItsLatestTryWentUnder() = runTest {
        val store = MemoryOutboxStore()
        val refusal = MessageTransportResult.HubError("node_unreachable", "none", "asleep", false)
        val transport = Transport(MessageTransportResult.NoReceipt, refusal)
        val sender = OutboxMessageSender(scope, store, transport, backgroundScope)

        sender.send(main, "When is the dentist?", "m1")
        runCurrent()
        // Refused as not delivered: the next try goes under a new operation id, which is what the hub will name.
        assertEquals(OutboxState.Refused, store.state("m1"))
        val op = store.entries.value.single().operationId
        assertFalse(op == "m1")
        assertTrue(sender.retry("m1"))
        runCurrent()
        assertEquals(op, transport.requests.last().opId)
        assertEquals(OutboxState.Unknown, store.state("m1"))

        assertTrue(sender.settleAnsweredBeside(main, op))
        runCurrent()
        assertTrue(sender.shown().isEmpty())
        sender.close()
    }

    @Test fun aMessageTypedRightAfterAnotherNamesItOnEveryTryUnderItsIdAndOnNoneUnderANewOne() = runTest {
        var clock = 1_000_000L
        val store = MemoryOutboxStore()
        // m1 goes in. m2: nothing reaches the hub, then its answer is lost, then it is sent again under a new id.
        val transport = Transport(MessageTransportResult.Accepted, MessageTransportResult.Accepted,
            MessageTransportResult.NotSent, MessageTransportResult.NoReceipt)
        val sender = OutboxMessageSender(scope, store, transport, backgroundScope) { clock }

        sender.sendTypedInMain(main, "Move the download button up", "m1", null, null, null)
        runCurrent()
        clock += 1_500
        sender.sendTypedInMain(main, "and make it blue", "m2", null, null, null)
        runCurrent()

        assertNull(transport.requests[0].frontLaneFollows)
        assertEquals("m1", transport.requests[1].frontLaneFollows)
        assertEquals(mapOf("front_lane_follows" to kotlinx.serialization.json.JsonPrimitive("m1")), transport.requests[1].frontLaneFields)
        assertEquals("m1", store.entries.value.single { it.clientMessageId == "m2" }.frontLaneFollows)

        // The same operation id, long after the two seconds: the hub hashes the whole body under that id, so the
        // retry says the same.
        clock += 60_000
        assertEquals(OutboxState.WaitingForNetwork, store.state("m2"))
        assertTrue(sender.retry("m2"))
        runCurrent()
        assertEquals("m2", transport.requests[2].opId)
        assertEquals("m1", transport.requests[2].frontLaneFollows)
        assertTrue(transport.requests[2].frontLane)

        // Its answer was lost and the owner says it did not arrive: it is sent again under a new id, and a message
        // sent again is not one typed right after another. It still declares the lane.
        assertEquals(OutboxState.Unknown, store.state("m2"))
        assertTrue(sender.confirm("m2", delivered = false))
        assertTrue(sender.retry("m2"))
        runCurrent()
        assertEquals("m2", transport.requests[3].clientMessageId)
        assertFalse(transport.requests[3].opId == "m2")
        assertNull(transport.requests[3].frontLaneFollows)
        assertTrue(transport.requests[3].frontLaneFields.isEmpty())
        assertTrue(transport.requests[3].frontLane)
        sender.close()
    }

    @Test fun whatAMessageFollowsIsKeptWithItAcrossARestart() = runTest {
        var clock = 1_000_000L
        val store = MemoryOutboxStore()
        val offline = Transport().apply { readyToSend.value = false }
        val first = OutboxMessageSender(scope, store, offline, backgroundScope) { clock }
        first.sendTypedInMain(main, "one", "m1", null, null, null)
        clock += 500
        first.sendTypedInMain(main, "two", "m2", null, null, null)
        runCurrent()
        assertTrue(offline.requests.isEmpty())
        first.close()

        // A new process has no memory of when anything was typed: the stored rows say it.
        clock += 5_000
        val transport = Transport()
        val second = OutboxMessageSender(scope, store, transport, backgroundScope) { clock }
        runCurrent()

        assertEquals(listOf("m1", "m2"), transport.requests.map { it.clientMessageId })
        assertNull(transport.requests[0].frontLaneFollows)
        assertEquals("m1", transport.requests[1].frontLaneFollows)
        assertTrue(transport.requests.all { it.frontLane })
        second.close()
    }

    @Test fun theGroupingWindowIsTwoSecondsAndOnlyCountsWhatWasTypedInThatMainComposer() = runTest {
        var clock = 1_000_000L
        val transport = Transport()
        val sender = OutboxMessageSender(scope, MemoryOutboxStore(), transport, backgroundScope) { clock }
        fun follows(id: String) = transport.requests.single { it.clientMessageId == id }.frontLaneFollows

        sender.sendTypedInMain(main, "one", "m1", null, null, null)
        clock += 2_000
        sender.sendTypedInMain(main, "two, too late", "m2", null, null, null)
        clock += 500
        // Another conversation's composer keeps its own count.
        sender.sendTypedInMain(direction, "three, elsewhere", "m3", null, null, null)
        clock += 500
        sender.sendTypedInMain(main, "four, right after two", "m4", null, null, null)
        // An ordinary send, an Agent's chat and a card neither follow nor are followed.
        clock += 100
        sender.send(main, "five, not typed there", "m5", null, null, null, null, emptyList(), null)
        sender.send(agent, "six", "m6", null, null, null, null, emptyList(), null)
        sender.send(main, "seven, from a card", "m7", null, null, null, "card", emptyList(), null)
        clock += 100
        sender.sendTypedInMain(main, "eight, right after four", "m8", null, null, null)
        runCurrent()

        assertNull(follows("m1"))
        assertNull(follows("m2"))
        assertNull(follows("m3"))
        assertEquals("m2", follows("m4"))
        assertNull(follows("m5"))
        assertNull(follows("m6"))
        assertNull(follows("m7"))
        assertEquals("m4", follows("m8"))
        sender.close()
    }

    @Test fun anotherHubOrAccountNeverFollowsThisOnesMessage() = runTest {
        var clock = 1_000_000L
        val here = Transport()
        val there = Transport()
        val first = OutboxMessageSender(scope, MemoryOutboxStore(), here, backgroundScope) { clock }
        val second = OutboxMessageSender(HubScope("other-hub", "front-lane"), MemoryOutboxStore(), there, backgroundScope) { clock }

        first.sendTypedInMain(main, "one", "m1", null, null, null)
        clock += 300
        second.sendTypedInMain(main, "two", "m2", null, null, null)
        runCurrent()

        assertNull(here.requests.single().frontLaneFollows)
        assertNull(there.requests.single().frontLaneFollows)
        first.close()
        second.close()
    }

    @Test fun anOrdinarySendSaysNothingOfTheLaneAndAnOlderHubsReplyChangesNothing() = runTest {
        val store = MemoryOutboxStore()
        val transport = Transport()
        val sender = OutboxMessageSender(scope, store, transport, backgroundScope)
        val kept = mutableListOf<SessionKey>()
        backgroundScope.launch { sender.frontLaneKept.collect { kept += it } }

        sender.send(main, "one", "m1", null, null, null, null, emptyList(), null)
        sender.send(main, "two", "m2", null, null, null, null, emptyList(), null)
        // Typed in the main composer while the switch is off, or on an older hub: a bare receipt, a bubble as always.
        sender.sendTypedInMain(main, "three", "m3", null, null, null)
        runCurrent()

        assertTrue(transport.requests.filter { it.clientMessageId != "m3" }.all { !it.frontLane && it.frontLaneFields.isEmpty() })
        assertEquals(listOf(OutboxState.Sent, OutboxState.Sent, OutboxState.Sent), store.entries.value.map { it.state })
        assertEquals(listOf("m1", "m2", "m3"), sender.shown())
        assertTrue(kept.isEmpty())
        sender.close()
    }

    @Test fun aTakeBackShowsWhatItTakesBackWhileItsBubbleShows() = runTest {
        val store = MemoryOutboxStore()
        val transport = Transport(MessageTransportResult.AnsweredBeside, MessageTransportResult.NotSent)
        val sender = OutboxMessageSender(scope, store, transport, backgroundScope)
        runCurrent() // what the outbox does as it starts, so that one wake is one try

        assertTrue(sender.takeBackFromLead(main, "book the dentist", "back-1", "m1", 1))
        runCurrent()
        // On its way: the outgoing bubble is the one copy of the words, and says which message it takes back.
        val shown = sender.outbox.value.single()
        assertEquals("m1", shown.frontLaneBack)
        assertEquals(1, shown.frontLaneBackPart)

        // The lead kept it: the bubble goes, and the receipt says the words again.
        assertTrue(sender.retry("back-1"))
        runCurrent()
        assertEquals(OutboxState.Kept, store.state("back-1"))
        assertTrue(sender.outbox.value.isEmpty())
        sender.close()
    }
}
