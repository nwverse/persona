package persona.core.domain.sort

import java.time.Instant
import persona.core.contracts.AgentState
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus

// The Agents list's Bots section (docs/android/android.md "Bots"): which of the user's bots it lists, and what their rows
// say. A bot's state, words and counts are the hub's (`AgentBot`); nothing here works them out again.

/** What a bot's row says under its name: words of its own, or its state in the list's words. */
sealed interface AgentBotLine {
    data class Words(val text: String) : AgentBotLine
    data class State(val status: AgentBotStatus) : AgentBotLine
}

/** What it asks while it needs you, else what it is doing, else its newest words, else what it is for; null for nothing. */
val AgentBot.line: AgentBotLine?
    get() = when (status) {
        AgentBotStatus.NeedsYou -> ask?.let(AgentBotLine::Words) ?: AgentBotLine.State(status)
        AgentBotStatus.Working, AgentBotStatus.Paused, AgentBotStatus.Unavailable -> AgentBotLine.State(status)
        AgentBotStatus.Idle -> (preview ?: purpose)?.let(AgentBotLine::Words)
    }

/** It waits for you: what the Needs you filter keeps, and what the section's heading counts. */
val AgentBot.waitsForYou: Boolean get() = status == AgentBotStatus.NeedsYou || needsYou > 0

/** Its last activity; null when the hub does not say. */
val AgentBot.activeAt: Instant? get() = activeAtMs.takeIf { it > 0 }?.let(Instant::ofEpochMilli)

/**
 * The bot as a session of its computer, for the rules that read one: a search's conditions ([AgentQuery.admits]) and the
 * agent's mark. Never listed, opened or counted as a session.
 */
val AgentBot.asSession: Session
    get() = Session(machineId = machineId, sessionId = sessionId ?: id, title = name, agent = agent, agentLabelHint = agentLabel,
        state = when (status) {
            AgentBotStatus.NeedsYou -> AgentState.NeedsYou
            AgentBotStatus.Working -> AgentState.Working
            AgentBotStatus.Paused, AgentBotStatus.Idle -> AgentState.Idle
            AgentBotStatus.Unavailable -> AgentState.Offline
        }.wire, updatedAt = activeAt?.toString())

/**
 * The bots the section lists under the list's [settings], in the hub's order: every one, under Needs you the ones that wait
 * for you, under any other quick filter none (it leaves the section out). The computer filter applies. A search looks for
 * its words in a bot's name and reads its conditions as for a session; [machineName] is what the list calls a computer.
 */
fun agentBotRows(bots: List<AgentBot>, settings: AgentListSettings, machineName: (String) -> String? = { null }): List<AgentBot> {
    if (settings.quick != AgentQuickFilter.All && settings.quick != AgentQuickFilter.NeedsYou) return emptyList()
    val query = AgentQuery.parse(settings.query)
    return bots.filter { bot ->
        (settings.quick == AgentQuickFilter.All || bot.waitsForYou) &&
            (settings.machineFilter.isEmpty() || settings.machineFilter == bot.machineId) &&
            query.terms.all { bot.name.contains(it, ignoreCase = true) } &&
            (query.conditions.isEmpty() || query.admits(bot.asSession, pinned = false, machineName(bot.machineId) ?: bot.machineName, settings.now, words = false))
    }
}

/**
 * The Home Chats the Bots section currently covers under [settings]: each bot the section shows that has an open chat.
 * A bot with no open chat, or one hidden by the computer filter or search, is not covered, so its session stays reachable.
 */
fun botHomeChatsCoveredBy(
    bots: List<AgentBot>,
    settings: AgentListSettings,
    machineName: (String) -> String? = { null },
): Set<SessionKey> = agentBotRows(bots, settings, machineName).mapNotNullTo(HashSet(), AgentBot::chat)

/**
 * The Home Chats the Agents list leaves out of its drawn rows while the Bots section is shown (#42034).
 *
 * Under [AgentQuickFilter.All] and [AgentQuickFilter.NeedsYou] the section itself is visible, so every bot row it draws
 * covers its Home Chat. Under the other quick filters (Working, Unread, BackgroundWaiting, Terminal, Feishu) the section
 * is omitted, yet the bots that have a row under All remain covered so tapping a quick filter never brings a bot's Home
 * Chat back. Quick-filter counts always use the unfiltered (`All`) set ([AgentListSettings.allCoveredBotHomes]) so the
 * numbers never change when switching filters.
 */
fun coveredBotHomesForList(
    bots: List<AgentBot>,
    settings: AgentListSettings,
    machineName: (String) -> String? = { null },
): Set<SessionKey> {
    if (bots.isEmpty()) return emptySet()
    val effective = if (settings.quick == AgentQuickFilter.All || settings.quick == AgentQuickFilter.NeedsYou) settings
    else settings.copy(quick = AgentQuickFilter.All)
    return botHomeChatsCoveredBy(bots, effective, machineName)
}

/** Applies both drawn ([AgentListSettings.coveredBotHomes]) and counted ([AgentListSettings.allCoveredBotHomes]) bot coverage sets (#42034). */
fun AgentListSettings.withCoveredBotHomes(
    bots: List<AgentBot>,
    machineName: (String) -> String? = { null },
): AgentListSettings = copy(
    coveredBotHomes = coveredBotHomesForList(bots, this, machineName),
    allCoveredBotHomes = coveredBotHomesForList(bots, copy(quick = AgentQuickFilter.All), machineName),
)

/** True when this session is a bot's Home Chat that the Bots section already covers. */
fun Session.isCoveredBotHome(coveredBotHomes: Set<SessionKey>): Boolean =
    bot?.home == true && key in coveredBotHomes
