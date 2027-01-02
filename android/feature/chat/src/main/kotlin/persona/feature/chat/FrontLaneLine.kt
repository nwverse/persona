package persona.feature.chat

import androidx.annotation.StringRes
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextAlign
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.launch
import persona.core.contracts.FeedItem
import persona.core.contracts.FrontLaneLead
import persona.core.contracts.FrontLaneLeadState
import persona.core.contracts.FrontLaneReceipt
import persona.core.contracts.FrontLaneWait
import persona.core.contracts.SessionKey
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.frontLaneAnsweredIds
import persona.core.designsystem.AssistantAnswerFrame
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JIcon
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.UserBubbleFrame
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.tasks.TasksStore
import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.SecondaryPlacementRegion
import persona.core.moduleapi.rememberSecondaryPlacement

// The front lane in the conversation (#52083, docs/assistant/assistant.md "Front lane"; web views/assistant/FrontLaneLine.tsx):
// what the owner wrote while Persona was working, and the answer it got beside that work, or the lead that has it. The
// message is in no transcript, so this feed line is its only copy; its outgoing bubble goes once the feed has it. While
// "Send to Persona instead" is on its way, that message's own outgoing bubble is the copy and this line leaves the words out.

/** What the line says of a lead's state, in the Web's words; null for [FrontLaneLeadState.Returned] and an unknown state. */
@StringRes
internal fun frontLaneLeadStatus(lead: FrontLaneLead): Int? = when (lead.state) {
    FrontLaneLeadState.Waiting -> when (lead.waits) {
        FrontLaneWait.Busy -> R.string.chat_front_lane_busy
        FrontLaneWait.Offline -> R.string.chat_front_lane_offline
        null -> R.string.chat_front_lane_waiting
    }
    FrontLaneLeadState.Handed -> R.string.chat_front_lane_handed
    FrontLaneLeadState.Answered -> R.string.chat_front_lane_lead_answered
    FrontLaneLeadState.Refused -> R.string.chat_front_lane_refused
    FrontLaneLeadState.Returned, null -> null
}

/** The lead's own conversation, when the list has it: its name then opens it. */
internal fun frontLaneLeadKey(lead: FrontLaneLead, host: AssistantTaskHost): SessionKey? =
    host.sessions.firstOrNull { it.sessionId == lead.id }?.key

@Composable
internal fun FrontLaneLine(item: FeedItem, receipt: FrontLaneReceipt, host: AssistantTaskHost) {
    val lead = receipt.lead
    if (lead?.state == FrontLaneLeadState.Returned) {
        // The message itself is further down, as the main chat got it.
        Text(stringResource(R.string.chat_front_lane_returned, lead.title),
            Modifier.fillMaxWidth().padding(horizontal = Tokens.Space.xl).testTag("front-lane-returned"),
            style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2, textAlign = TextAlign.Center)
        return
    }
    // Exactly one copy of the words: a take-back that still shows among the outgoing messages (on its way, in doubt,
    // or failed with Retry) has them. Once it is gone without the lead's state changing (deleted, or the lead kept
    // the message), this line says them again.
    val takingBack = lead != null && FrontLaneBack(receipt.clientMessageId, receipt.part) in host.frontLaneBacks()
    Column(Modifier.fillMaxWidth().testTag(if (lead != null) "front-lane-lead" else "front-lane-answer"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
        if (!takingBack) {
            Column(Modifier.fillMaxWidth().padding(start = Tokens.Space.xxl).testTag("front-lane-said"), horizontalAlignment = Alignment.End) {
                UserBubbleFrame {
                    SelectionContainer {
                        Text(receipt.said, style = PersonaTheme.type.body, color = PersonaTheme.palette.userBubbleText ?: PersonaTheme.palette.ink)
                    }
                }
            }
        }
        if (lead != null) FrontLaneLeadRow(receipt, lead, host, takingBack) else FrontLaneAnswer(item, receipt)
    }
}

/** A message, or one of its two requests, that a take-back names ([OutboxMessage.frontLaneBack]). */
internal data class FrontLaneBack(val clientMessageId: String, val part: Int?)

/** The take-backs of [session] that still show among the outgoing messages: each is the one copy of its words. */
internal fun frontLaneBacksShown(outbox: List<OutboxMessage>, session: SessionKey): Set<FrontLaneBack> =
    outbox.filter { it.session == session }
        .mapNotNullTo(linkedSetOf()) { message -> message.frontLaneBack?.let { FrontLaneBack(it, message.frontLaneBackPart) } }

@Composable
private fun FrontLaneAnswer(item: FeedItem, receipt: FrontLaneReceipt) {
    Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
        AssistantAnswerFrame(boxed = true) { ExchangeText(receipt.answer, "front-lane-${item.id}") }
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
            JIcon(PersonaIcons.time, decorative = true, size = Tokens.Space.m, tint = PersonaTheme.palette.ink3)
            Text(stringResource(R.string.chat_front_lane_answered), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
        }
    }
}

@Composable
private fun FrontLaneLeadRow(receipt: FrontLaneReceipt, lead: FrontLaneLead, host: AssistantTaskHost, takingBack: Boolean) {
    // Both controls are registered entries of core/conversation.front-lane-receipt: the owner's layout can hide either.
    val placement = rememberSecondaryPlacement(SecondaryPlacementRegion.FrontLaneReceipt)
    val scope = rememberCoroutineScope()
    // One tap asks once: the button is off while the ask is being queued, and the outbox refuses a second one.
    var going by remember(receipt.clientMessageId, receipt.part) { mutableStateOf(false) }
    val status = frontLaneLeadStatus(lead)?.let { stringResource(it) }
    val leadKey = frontLaneLeadKey(lead, host).takeIf { placement.shown(SecondaryAction.FrontLaneLeadChat) }
    val handedTo = stringResource(R.string.chat_front_lane_handed_to, lead.title)
    val openLabel = stringResource(R.string.chat_front_lane_open_lead)
    val takeBack = host.onFrontLaneBack
    Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
        Row(
            // The lead's own conversation, when it is in the list: its name opens it.
            (if (leadKey != null) Modifier.heightIn(min = Tokens.MinTouch.android)
                .clickable(onClickLabel = openLabel, role = Role.Button) { openAgent(host, leadKey) } else Modifier)
                .testTag("front-lane-lead-chat"),
            verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            JIcon(PersonaIcons.forwardMessage, decorative = true, size = Tokens.Space.m, tint = PersonaTheme.palette.ink3)
            Text(handedTo, style = PersonaTheme.type.caption,
                color = if (leadKey != null) PersonaTheme.palette.accent else PersonaTheme.palette.ink2)
        }
        // The state changes under the reader (waiting, working, answered): said again, without taking focus.
        if (status != null) {
            Text(status, Modifier.semantics { liveRegion = LiveRegionMode.Polite }.testTag("front-lane-lead-state"),
                style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
        }
        if (receipt.canTakeBack && takeBack != null && !takingBack && placement.shown(SecondaryAction.FrontLaneTakeBack)) {
            // It sends the owner's words to the main conversation, as a message of its own.
            val takeBackFromLead = {
                if (!going) {
                    going = true
                    scope.launch { try { takeBack(receipt) } finally { going = false } }
                }
                Unit
            }
            JButton(
                text = stringResource(R.string.chat_front_lane_take_back),
                onClick = takeBackFromLead,
                modifier = Modifier.testTag("front-lane-take-back"),
                kind = JButtonKind.Secondary,
                size = JButtonSize.Medium,
                enabled = !going,
            )
        }
    }
}

/** The outgoing messages of [session] that [feed] has whole ([frontLaneAnsweredIds]), by their own id. */
internal fun answeredBesideInOutbox(feed: List<FeedItem>, outbox: List<OutboxMessage>, session: SessionKey): List<String> {
    val answered = frontLaneAnsweredIds(feed).map(String::lowercase).toSet()
    if (answered.isEmpty()) return emptyList()
    return outbox.filter { it.session == session }
        // The feed names the id the hub took the message under: its own, or the one its latest try went under.
        .filter { it.clientMessageId.lowercase() in answered || it.opId?.lowercase()?.let(answered::contains) == true }
        .map { it.clientMessageId }
}

/**
 * Keeps one copy of a message the front lane took: its outgoing bubble goes once the conversation's feed has it, also
 * when this phone never heard how its send ended, and the owner is told when a take-back came too late.
 */
@Composable
internal fun FrontLaneOutboxEffects(key: SessionKey, tasks: TasksStore?, sender: MessageSender, onNotice: (String) -> Unit) {
    val kept = stringResource(R.string.chat_front_lane_kept)
    val notice by rememberUpdatedState(onNotice)
    if (tasks != null) LaunchedEffect(key, tasks, sender) {
        combine(tasks.feeds, sender.outbox) { feeds, outbox -> answeredBesideInOutbox(feeds[key.sessionId].orEmpty(), outbox, key) }
            .collect { ids ->
                for (id in ids) {
                    try { sender.settleAnsweredBeside(key, id) }
                    catch (cancelled: CancellationException) { throw cancelled }
                    catch (_: Exception) { /* The next feed or outbox change tries again. */ }
                }
            }
    }
    LaunchedEffect(key, sender) {
        sender.frontLaneKept.collect { session -> if (session == key) notice(kept) }
    }
}
