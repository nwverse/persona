package persona.core.contracts.api

import persona.core.contracts.ImagePayload
import persona.core.contracts.SessionKey
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow

enum class DeliveryState {
    Sending, WaitingForNetwork, Sent, Rejected, NeedsConfirmation,
    Queued, Unknown, Refused, Verifying, Held,
}

data class OutboxMessage(
    val clientMessageId: String,
    val session: SessionKey,
    val text: String,
    val state: DeliveryState,
    val error: String? = null,
    val mainTarget: Boolean = false,
    /** When this phone wrote it, epoch millis. Absent on an outbox restored from before that was stored. */
    val createdAt: Long? = null,
    /** The active attempt's wire id after the manager explicitly refused an earlier attempt. */
    val opId: String? = null,
    /**
     * The hub's own sentence for the refusal [error] codes, in the app's language (the `error` of its refusal); null when
     * it gave none, for every other state, and for an outbox restored from before it was stored.
     */
    val reason: String? = null,
    /**
     * The message whose words this one takes back from a direction's lead (#52083, [MessageSender.takeBackFromLead]);
     * null for every other message. While this one shows, it is the only copy of those words on the page.
     */
    val frontLaneBack: String? = null,
    /** Which of two requests in that message; null for the whole one. */
    val frontLaneBackPart: Int? = null,
)

private val NoWrittenAt = MutableStateFlow(emptyMap<String, Long>())
private val NoFrontLaneKept: SharedFlow<SessionKey> = MutableSharedFlow()

interface MessageSender : MessageSendReceiptSource {
    val outbox: StateFlow<List<OutboxMessage>>
    /** When this phone wrote each send, including ones already in the transcript. Epoch millis, by client message id. */
    val writtenAt: StateFlow<Map<String, Long>> get() = NoWrittenAt
    suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String? = null)
    /** [launcher] and [model] apply to this message; null keeps the hub's configured default. */
    suspend fun send(
        session: SessionKey, text: String, clientMessageId: String, clearDraft: String?,
        launcher: String?, model: String?,
    ) {
        require(launcher == null && model == null) { "Launcher/model overrides are not supported" }
        send(session, text, clientMessageId, clearDraft)
    }

    /** A marked send must be implemented explicitly; an old sender must never silently drop its provenance. */
    suspend fun send(
        session: SessionKey, text: String, clientMessageId: String, clearDraft: String?,
        launcher: String?, model: String?, via: String?,
    ) {
        require(via == null) { "Message provenance is not supported" }
        send(session, text, clientMessageId, clearDraft, launcher, model)
    }

    /** Sends with inline [images] (e.g. recovered compact-and-resend payloads); default rejects non-empty images. */
    suspend fun send(
        session: SessionKey, text: String, clientMessageId: String, clearDraft: String?,
        launcher: String?, model: String?, via: String?, images: List<ImagePayload>,
    ) {
        require(images.isEmpty()) { "Inline image attachments are not supported" }
        send(session, text, clientMessageId, clearDraft, launcher, model, via)
    }

    /** Sends with optional explicit [steer] intent (`true` = steer, `false` = queue, `null` = omit). */
    suspend fun send(
        session: SessionKey, text: String, clientMessageId: String, clearDraft: String?,
        launcher: String?, model: String?, via: String?, images: List<ImagePayload>,
        steer: Boolean?,
    ) {
        send(session, text, clientMessageId, clearDraft, launcher, model, via, images)
    }
    /**
     * [send] for a message the owner typed in the composer of the open main assistant conversation (#52083,
     * docs/assistant/assistant.md "Front lane"). Only such a message declares `front_lane`, so the hub may answer it
     * beside the busy conversation or hand it to a lead, and names the one typed right before it. Share, widgets, the
     * capsule, intents, notification replies, cards, app-written messages and every Agent chat use [send]. A sender
     * that does not know the lane sends it as an ordinary message.
     */
    suspend fun sendTypedInMain(
        session: SessionKey, text: String, clientMessageId: String, launcher: String?, model: String?, steer: Boolean?,
    ) = send(session, text, clientMessageId, null, launcher, model, null, emptyList(), steer)

    /**
     * [send] for the user's own message from a chat whose session shows a launcher switch waiting
     * (`pending_switch`, docs/protocol/protocol.md "Switching a running Agent to another provider"): it goes with
     * `apply_switch`, so the hub carries the switch out first. Every other message leaves the switch waiting.
     */
    suspend fun sendApplyingSwitch(session: SessionKey, text: String, clientMessageId: String) = send(session, text, clientMessageId)
    suspend fun cancel(clientMessageId: String): Boolean = false
    /**
     * Undo of a [cancel] (#4645): [message], as the outbox listed it before, back in its state with its refusal, so it
     * shows (and a queued or waiting one goes out) again. Nothing once it is no longer cancelled.
     */
    fun restore(message: OutboxMessage) = Unit
    /**
     * Sends a refused message, or one whose delivery is to be confirmed, again; one still on its way (queued, waiting for
     * the network) is tried at once.
     */
    suspend fun retry(clientMessageId: String): Boolean = false
    /**
     * After a confirmed start answer, requeue only this session's known-undelivered refusals with exactly [code].
     * Uncertain deliveries are never included. Returns how many durable entries changed, in their existing queue order.
     */
    suspend fun retryRefused(session: SessionKey, code: String): Int = 0
    /** Drops a message whose delivery is unknown: off the list and the queue, never retried or reconciled. */
    suspend fun discard(clientMessageId: String): Boolean = false
    suspend fun confirm(clientMessageId: String, delivered: Boolean): Boolean = false

    /**
     * Sends [text], the words of message [back] that went to a direction's lead, to the conversation [session] instead
     * (#52083, "Send to Persona instead"), naming [part] when the receipt did. It is an ordinary message of its own
     * from here: a failure keeps its words with Retry, and every try asks the same, also after the app was restarted.
     * False when one for the same message and part is already on its way or went in, so two taps send once; nothing is
     * resumed or started for it.
     */
    suspend fun takeBackFromLead(session: SessionKey, text: String, clientMessageId: String, back: String, part: Int?): Boolean = false

    /** The conversations whose [takeBackFromLead] the hub answered as taken by now: the lead has it, and it stays there. */
    val frontLaneKept: SharedFlow<SessionKey> get() = NoFrontLaneKept

    /**
     * The conversation's feed has this message whole, answered beside it or handed on (#52083): its outgoing copy goes,
     * with no error and no retry, also when the app never heard how its send ended. [clientMessageId] is the id the
     * feed names: the message's own, or the one its current attempt went under. False when nothing waited under it.
     */
    suspend fun settleAnsweredBeside(session: SessionKey, clientMessageId: String): Boolean = false
}
