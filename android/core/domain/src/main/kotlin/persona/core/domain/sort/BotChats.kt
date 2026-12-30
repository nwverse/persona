package persona.core.domain.sort

import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.BotChat

// One bot's chats (docs/android/android.md "A bot's chats"): how the picker groups them, and what became of an open
// main chat its bot has left.

/** [open] stands first, its main chat on top; what the bot ran by itself and what was closed are folded below. */
data class BotChatGroups(val open: List<BotChat>, val automatic: List<BotChat>, val closed: List<BotChat>)

/** A closed run is a closed chat. The hub's order, the main chat and then the newest activity, holds in each group. */
fun groupBotChats(chats: List<BotChat>): BotChatGroups {
    val (closed, live) = chats.partition(BotChat::closed)
    val (automatic, open) = live.partition { it.automatic && !it.home }
    return BotChatGroups(open, automatic, closed)
}

/**
 * The main chat that took the place of [shown], which this phone showed as its bot's main one. Null while the hub still
 * marks it so, while its row is not known (a kept list may be older than the page), and while no other is listed. The
 * bot's own row says it first, else a session the hub marks as that bot's main chat.
 */
fun replacedHome(shown: Session, bots: List<AgentBot>, sessions: List<Session>): SessionKey? {
    val owner = shown.bot?.takeIf { !it.home && it.id.isNotEmpty() } ?: return null
    val listed = sessions.asSequence().filter { it.machineId == shown.machineId && it.bot?.id == owner.id && it.bot?.home == true }.map(Session::key)
    return (sequenceOf(bots.owning(shown)?.chat) + listed).filterNotNull().firstOrNull { it != shown.key }
}
