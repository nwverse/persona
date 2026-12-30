package persona.feature.chat

import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.repeatOnLifecycle
import kotlinx.coroutines.flow.flowOf
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBots
import persona.core.contracts.api.BotChats
import persona.core.contracts.api.BotTarget
import persona.core.designsystem.JNotice
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.domain.sort.handsOver
import persona.core.domain.sort.owning
import persona.core.domain.sort.replacedHome

// A bot's chat (docs/android/android.md "A bot's chats"): whose chat the header names, what its picker lists and starts,
// and the main chat that took this one's place.

/** The bots of a chat's own hub, and how another chat of the same bot opens. */
class ChatBotBindings(
    val bots: AgentBots,
    val chats: BotChats?,
    /**
     * Opens that very chat as a page of its own (`ChatRoute.side`), wherever the hub folds it: a new main chat is listed under
     * the one it replaces for a moment, and an ordinary route would open that one and then the chat over it.
     */
    val onOpen: (SessionKey) -> Unit,
)

/**
 * The bot a chat belongs to: its [row] once the hub's list has it, the main chat that [replacedBy] this one, and whether the
 * questions still open here are [handedOver] to that one, which then gets their answers.
 */
internal data class ChatBot(val row: AgentBot?, val replacedBy: SessionKey?, val handedOver: Boolean = false) {
    /** What the picker asks for; null while the hub offers no list of this bot's chats. */
    val target: BotTarget? get() = row?.target
}

/** The name a bot's chat goes by in its header; null for any other chat, and for Persona's own conversations. */
internal val Session.botName: String? get() = bot?.name?.trim()?.takeIf { it.isNotEmpty() && !assistant }

/**
 * Follows the hub's bots while a bot's chat is on screen; null for any other chat, which asks the hub for nothing. A page
 * that showed the main chat remembers it across a rotation and a restart, so it can say that the bot has moved on. [sending]
 * says that a message from here is on its way.
 */
@Composable
internal fun rememberChatBot(session: Session?, bindings: ChatBotBindings?, sessions: List<Session>, sending: Boolean = false): ChatBot? {
    val key = session?.key
    var wasHome by rememberSaveable(key?.path) { mutableStateOf(false) }
    val source = bindings?.bots?.takeIf { session?.botName != null }
    val bots by remember(source) { source?.bots ?: flowOf(emptyList()) }.collectAsStateWithLifecycle(emptyList())
    val owner = LocalLifecycleOwner.current
    LaunchedEffect(source, owner) { if (source != null) owner.lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) { source.follow() } }
    if (session == null || source == null) return null
    val row = bots.owning(session)
    // The kept list says so too: a tap on a row from before the change lands on the chat the bot has already left.
    val home = session.bot?.home == true || row?.chat == session.key
    LaunchedEffect(key, home) { if (home) wasHome = true }
    // A message opens a closed chat again, and its questions are then answered in it: from the tap on Send until the hub has the
    // session live, nothing is said about where an answer goes.
    var reopening by rememberSaveable(key?.path) { mutableStateOf(false) }
    LaunchedEffect(key, sending, session.isLive) { if (sending) reopening = true else if (session.isLive) reopening = false }
    val handedOver = !sending && !reopening && row?.handsOver(session) == true
    val next = if (wasHome || handedOver) replacedHome(session, bots, sessions) else null
    return ChatBot(row, next, handedOver && next != null)
}

/**
 * The bot has another main chat now. The page stays where it is, with its draft; only this button leaves it. A question left
 * open here is answered there, which is said before anyone answers it ([handedOver]).
 */
@Composable
internal fun BotHomeReplacedNotice(name: String, handedOver: Boolean = false, onOpen: () -> Unit) {
    JNotice(stringResource(if (handedOver) R.string.chat_bot_replaced_question else R.string.chat_bot_replaced, name), Modifier.padding(horizontal = Tokens.Space.l, vertical = Tokens.Space.xs), icon = PersonaIcons.personalAgents,
        actionLabel = stringResource(R.string.chat_bot_replaced_open), onAction = onOpen)
}

/**
 * Whether the page of [key] shows that chat itself, whatever it is folded under later: a bot's chat that was open here
 * and is closed or replaced on its computer moves under the bot's main one, and the page must not follow it there.
 */
@Composable
fun rememberStaysOnBotChat(key: SessionKey, sessions: List<Session>): Boolean {
    var stays by rememberSaveable(key.path) { mutableStateOf(false) }
    val row = sessions.firstOrNull { it.key == key }
    // A new main chat is listed under the one it replaces for a moment; it is a page of its own all the same.
    val own = row?.bot?.let { it.home || row.foldedUnderKey == null } == true
    LaunchedEffect(own) { if (own) stays = true }
    return stays || own
}
