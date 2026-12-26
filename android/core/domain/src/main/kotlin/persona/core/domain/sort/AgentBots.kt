package persona.core.domain.sort

import java.time.Instant
import persona.core.contracts.AgentState
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.SessionListCounts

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

/**
 * Computers whose bots with an open Home Chat all have a row in the unfiltered (`All`) Bots section under [settings]
 * (#42034). Used on paged hubs to decide where the hub's `bot_homes` counts may be subtracted without inspecting the
 * loaded page: a computer whose bots are left out by a computer filter, another assistant/group, or a search that
 * hides any of its bots is excluded so bots without a row in the section remain counted.
 */
fun coveredBotMachinesForCounts(
    bots: List<AgentBot>,
    settings: AgentListSettings,
    machineName: (String) -> String? = { null },
): Set<String> {
    val withChat = bots.filter { it.chat != null }
    if (withChat.isEmpty()) return emptySet()
    val shown = agentBotRows(withChat, settings.copy(quick = AgentQuickFilter.All), machineName)
        .groupingBy(AgentBot::machineId).eachCount()
    if (shown.isEmpty()) return emptySet()
    val totalByMachine = withChat.groupingBy(AgentBot::machineId).eachCount()
    return buildSet {
        for ((machineId, total) in totalByMachine) {
            if (shown[machineId] == total) add(machineId)
        }
    }
}

/**
 * Subtracts [SessionListCounts.botHomes] from every dimension of this counts snapshot when [coveredMachines] covers
 * every computer with bot Home Chats in [SessionListCounts.botHomes] (#42034).
 *
 * Returns this snapshot unchanged when [SessionListCounts.botHomes] is null (a hub without `bot_homes`, or zero bot
 * Home Chats), empty, or includes a computer outside [coveredMachines].
 */
fun SessionListCounts.withoutCoveredBotHomes(coveredMachines: Set<String>): SessionListCounts {
    val bh = botHomes ?: return this
    if (bh.total <= 0 || coveredMachines.isEmpty()) return this
    val machines = bh.machine.keys
    if (machines.isEmpty() || !coveredMachines.containsAll(machines)) return this
    fun minusMap(base: Map<String, Int>, sub: Map<String, Int>): Map<String, Int> =
        if (sub.isEmpty()) base
        else buildMap(base.size) {
            for ((k, v) in base) {
                val kept = (v - (sub[k] ?: 0)).coerceAtLeast(0)
                if (kept > 0) put(k, kept)
            }
        }
    val nextState = minusMap(state, bh.state)
    val nextBg = (backgroundWaiting - bh.backgroundWaiting).coerceAtLeast(0)
        .coerceAtMost(nextState[AgentState.Working.wire] ?: 0)
    val nextAgentUnread = (agentIntroducedUnread - bh.agentIntroducedUnread).coerceAtLeast(0)
        .coerceAtMost(nextState[AgentState.Unread.wire] ?: 0)
    return copy(
        total = (total - bh.total).coerceAtLeast(0),
        machine = minusMap(machine, bh.machine),
        project = minusMap(project, bh.project),
        group = minusMap(group, bh.group),
        state = nextState,
        backgroundWaiting = nextBg,
        paneSource = minusMap(paneSource, bh.paneSource),
        agentIntroducedUnread = nextAgentUnread,
        botHomes = null,
    )
}

/** How many bot Home Chats on [machineId] to subtract from a per-machine count when covered by the Bots section (#42034). */
fun SessionListCounts.coveredMachineBotHomes(machineId: String, coveredMachines: Set<String>): Int =
    if (machineId in coveredMachines) (botHomes?.machine?.get(machineId) ?: 0).coerceAtLeast(0) else 0
