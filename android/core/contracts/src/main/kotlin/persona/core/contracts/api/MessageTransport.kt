package persona.core.contracts.api

import persona.core.contracts.ProtocolCompatibility

import persona.core.contracts.HeldAgentMessage
import persona.core.contracts.HubScope
import persona.core.contracts.ImagePayload
import persona.core.contracts.SessionKey
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull

data class MessageRequest(
    val scope: HubScope,
    val session: SessionKey,
    val text: String,
    val clientMessageId: String,
    val clearDraft: String? = null,
    val todoId: String? = null,
    /**
     * The operation id this attempt goes under (X-Persona-Op-Id, and the body's client_msg_id): the message's own id
     * until the hub answered an attempt as not delivered, then a new one (the hub replays the first answer for an id).
     */
    val opId: String = clientMessageId,
    /** Persona conversation overrides carried by this message; absent fields keep the hub's default. */
    val launcher: String? = null,
    val model: String? = null,
    /** The user's message that carries out the session's waiting launcher switch first (`apply_switch`, #5035). */
    val applySwitch: Boolean = false,
    /** External provenance ([MessageVia]); null for the user's typed words. Restored and retried per message. */
    val via: String? = null,
    /** Inline image payloads sent alongside [text] (e.g. recovered compact-and-resend messages). */
    val images: List<ImagePayload> = emptyList(),
    /** Explicit follow-up delivery intent (`true` = steer, `false` = queue, `null` = omit). */
    val steer: Boolean? = null,
    /** Only the hub's own receipt may tell what became of it: its chat is handled in Orca only and is not read. */
    val receiptOnly: Boolean = false,
    /**
     * The sender declares [FrontLaneFeature] (#52083): the owner typed it in the open main conversation's composer, or
     * it is a take-back, and the app draws the feed's receipt. The hub may then take the message without a transcript
     * line ([MessageTransportResult.AnsweredBeside]). Off by default: share, widgets, the capsule, intents, notification
     * replies, cards, app-written messages and every Agent chat never set it.
     */
    val frontLane: Boolean = false,
    /**
     * The message this one was typed right after in the main conversation (`front_lane_follows`). It is part of the
     * body the hub hashes under the operation id, so every try under that id repeats it and a try under a new id has none.
     */
    val frontLaneFollows: String? = null,
    /** The message handed to a lead whose words this one has, for the main conversation instead (`front_lane_back`). */
    val frontLaneBack: String? = null,
    /** Which of two requests in that message (`front_lane_back_part`); null for the whole message. */
    val frontLaneBackPart: Int? = null,
) {
    val headers: Map<String, String> get() = ProtocolCompatibility.operationHeaders(opId) +
        ("X-Persona-Features" to if (frontLane) "$AgentMessageHoldFeature, $FrontLaneFeature" else AgentMessageHoldFeature)

    /** The front lane's own body fields, for every transport that writes this request. */
    val frontLaneFields: Map<String, JsonPrimitive> get() = buildMap {
        frontLaneFollows?.takeIf { it.isNotBlank() }?.let { put("front_lane_follows", JsonPrimitive(it)) }
        frontLaneBack?.takeIf { it.isNotBlank() }?.let { back ->
            put("front_lane_back", JsonPrimitive(back))
            frontLaneBackPart?.let { put("front_lane_back_part", JsonPrimitive(it)) }
        }
    }
}

/**
 * What a message send declares in X-Persona-Features, beside [AgentMessageHoldFeature], when its app shows an answer
 * given beside the busy main conversation (#52083, docs/assistant/assistant.md "Front lane").
 */
const val FrontLaneFeature = "front_lane"

sealed interface MessageTransportResult {
    data object Accepted : MessageTransportResult
    /** The assistant kept the message to send later; its session row, not the local outbox, draws it now. */
    data object Kept : MessageTransportResult
    /** An offline Agent's manager has custody. Only a later transcript echo proves arrival. */
    data object Held : MessageTransportResult
    /**
     * Taken beside the busy main conversation (#52083, a 2xx with `front_lane`): no transcript line comes for it, and the
     * conversation's feed has the message with what became of it. Never a failure and never sent again.
     */
    data object AnsweredBeside : MessageTransportResult
    /** Only use this when no request bytes could have reached the hub. */
    data object NotSent : MessageTransportResult
    data object NoReceipt : MessageTransportResult
    /** Mirrors the unified hub error body; absent fields remain unknown. */
    data class HubError(
        val code: String? = null,
        val delivered: String? = null,
        val error: String? = null,
        val retryable: Boolean = false,
    ) : MessageTransportResult
}

/** Implemented by core:hub and bound to the supplied scope, never to mutable global credentials. */
interface MessageTransport {
    /** True only after the connection's initial catch-up has completed. */
    val readyToSend: StateFlow<Boolean>
    val supportsClientOps: Boolean
    /** Emits false as soon as the connection can no longer hold queued messages in a reconnect or connect send grace. */
    val canHoldInSendGrace: StateFlow<Boolean> get() = AlwaysFalseSendGrace
    /**
     * How long (in milliseconds) a message aged [messageAgeMillis] should stay queued as Sending while waiting for
     * [readyToSend] during a reconnect or foreground catch-up (#1574). Zero when offline or past the grace window.
     */
    fun sendGraceRemainingMillis(messageAgeMillis: Long): Long = 0L
    /** Forward request.headers, including X-Persona-Op-Id, on every attempt. */
    suspend fun send(request: MessageRequest): MessageTransportResult
    /** Shared by transports/decorators after confirmed success, including a first message's returned session. */
    suspend fun onAccepted(session: SessionKey, reply: JsonObject?) = Unit
    /** Shared by transports/decorators when the hub keeps or holds a message (`delivered == "later"`). */
    suspend fun onUndelivered(session: SessionKey, kept: HeldAgentMessage) = Unit
    /** Read authoritative evidence even before readyToSend is released. Null means unresolved. */
    suspend fun reconcile(request: MessageRequest, createdAt: Long, allowTextMatch: Boolean = true): MessageEvidence? = null
}

/**
 * Whether a successful send reply says the front lane took the message (`{"ok":true,"front_lane":"answer"}`, #52083).
 * Only that exact value is it: a bare receipt, an older hub's reply and any other `front_lane` are an ordinary reply.
 */
fun answeredBeside(reply: JsonObject?): Boolean =
    (reply?.get("front_lane") as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull == FrontLaneTaken

/** The one `front_lane` value of a send reply that means the message was taken (server/internal/hub/send.go). */
const val FrontLaneTaken = "answer"

private val AlwaysFalseSendGrace: StateFlow<Boolean> = MutableStateFlow(false)

sealed interface MessageEvidence {
    data object Shown : MessageEvidence
    data class Receipt(val result: MessageTransportResult) : MessageEvidence
}
