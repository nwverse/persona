package persona.core.data

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import persona.core.contracts.AgentState
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.generated.AgentReason
import persona.core.contracts.generated.ReasonAsks
import persona.core.contracts.generated.ReasonStartRefused
import persona.core.domain.sort.AgentGrouping
import persona.core.domain.sort.AgentListResult
import persona.core.domain.sort.AgentListSettings
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.sort.AgentSession
import persona.core.domain.sort.AgentSort
import persona.core.domain.sort.StateSeenGroup
import persona.core.domain.sort.StateSeenOpened
import persona.core.domain.sort.isSubtask
import persona.core.rustcore.RustCoreProjections

/** Compare the groups the caller actually built. Never re-sort Repo as Space, or compare a
 * rank-ordered group as a set. The five-phase projection requires the published AgentView. */
internal class ShadowSortOrderAdapter(
    private val worker: ShadowProjectionWorker,
    private val project: (String) -> String = RustCoreProjections::sort,
) {
    fun observe(input: AgentListAdapter.Input, local: AgentListResult) =
        worker.submit(ProjectionKind.Sort, input.sessions.size) {
            if (!supported(input)) return@submit ProjectionRule.Unsupported
            // Reuse the existing path/preference codec without serializing titles, transcripts,
            // working directories or tool payloads. Opt into rank and phase, not legacy sections.
            val minimal = input.copy(sessions = input.sessions.map { row ->
                val s = row.session
                val view = checkNotNull(s.view)
                val reason = when (val reason = view.reason) {
                    is ReasonAsks -> reason.copy(question = null)
                    is ReasonStartRefused -> reason.copy(args = null)
                    else -> reason
                }
                AgentSession(Session(machineId = s.machineId, sessionId = s.sessionId, state = row.state.wire,
                    view = view.copy(reason = reason), updatedAt = s.updatedAt, waiting = s.waiting, assistant = s.assistant), row.stateSince)
            }, machines = input.machines.map { Machine(it.id) })
            val encoded = Json.parseToJsonElement(AgentListCoreCodec.encode(minimal)).jsonObject
            val settings = encoded.getValue("settings").jsonObject + ("agent_view" to JsonPrimitive(true))
            val request = JsonObject(encoded + ("settings" to JsonObject(settings)))
            projectSnapshot(request, project, strict = true) { reply ->
                val groups = reply.jsonObject.getValue("groups").jsonArray.map { it.jsonObject }
                if (groups.map { it.getValue("id").strictText() } != local.groups.map { it.id }) {
                    return@projectSnapshot ProjectionRule.SortGroups
                }
                for ((i, group) in groups.withIndex()) {
                    val expected = local.groups[i]
                    if (group.getValue("rows").jsonArray.map { it.strictText() } != expected.rows.map { it.id }) {
                        return@projectSnapshot ProjectionRule.SortRows
                    }
                    if (group["folded"] != JsonPrimitive(expected.folded) ||
                        group.getValue("visible_rows").jsonArray.map { it.strictText() } != expected.visibleRows.map { it.id }) {
                        return@projectSnapshot ProjectionRule.SortVisible
                    }
                }
                ProjectionRule.Match
            }
        }

    private fun supported(input: AgentListAdapter.Input): Boolean = with(input) {
        val machine = settings.grouping == AgentGrouping.Machine
        if ((!machine && settings.grouping != AgentGrouping.State) || settings.sort == AgentSort.Structural ||
            settings != AgentListSettings(grouping = settings.grouping, sort = settings.sort, folded = settings.folded,
                expandedIdle = if (machine) settings.expandedIdle else emptySet(), now = settings.now, tapEpoch = settings.tapEpoch) ||
            settings.folded.size > MAX_PROJECTION_RECORDS || settings.expandedIdle.size > MAX_PROJECTION_RECORDS ||
            (StateSeenGroup in settings.folded && StateSeenOpened in settings.folded) ||
            held != null || todos.isNotEmpty() || directions != null || mutes != AgentPreferences() ||
            pins.spaces.isNotEmpty() || pins.allowed.isNotEmpty() || pins.sessions.size > MAX_PROJECTION_RECORDS ||
            machines.size > MAX_PROJECTION_RECORDS || sessions.isEmpty()) return false
        // The hub stamps even a single manager. The Android paths at this boundary are already
        // scoped: omit that common prefix only if the entire registry and every row agree.
        val owner = sessions.first().session.manager
        if (owner != null && !id(owner)) return false
        val registry = HashSet<String>()
        if (machines.any { !id(it.id) || it.manager != owner || !registry.add(it.id) }) return false
        val ids = HashSet<String>()
        for (row in sessions) {
            val s = row.session
            val view = s.view ?: return false
            if (!id(s.machineId) || !id(s.sessionId) || !ids.add(row.id) || (machine && s.machineId !in registry) ||
                s.manager != owner || row.heldInList || row.heldFinished || row.seenPlace != null || s.archived || s.deleted ||
                s.hiddenByDirectory || s.hiddenInAgents || s.sessionHidden || s.isSubagent || s.isSubtask || s.children != null ||
                s.foldedUnder != null || s.foldedUnderMachineId != null || s.foldedSide != null || s.foldedAs != null ||
                view.phase is AgentPhase.Unknown || view.reason is AgentReason.Unknown ||
                (row.state == AgentState.Offline && view.counted == true) ||
                s.updatedAt?.let { !sharedInstant(it) } == true || row.stateSince?.let { !sharedInstant(it) } == true) return false
            // Machine visibility uses host activity on Android but phase in Rust. Detailed waits
            // and idle-but-done/error rows need evidence not represented by the flat wire input.
            if (machine && (row.isQuiet != (view.phase == AgentPhase.Idle) || row.isWaiting && s.waiting != true ||
                row.isQuiet && (row.asksYou || row.justFinished))) return false
        }
        if (pins.sessions.any { it !in ids } || pins.sessions.distinct().size != pins.sessions.size) return false
        if (machine) {
            if (settings.folded.any { !it.startsWith("machine/") || it.removePrefix("machine/") !in registry } ||
                settings.expandedIdle.any { !it.startsWith("machine-") || it.removePrefix("machine-") !in registry }) return false
            // Kotlin retains registry order on equal latest dates. Rust next compares machine paths.
            if (settings.sort == AgentSort.Updated && machines.size > 1) {
                val live = sessions.filter { !it.session.assistant && it.isLive && it.id !in pins.sessions }
                val newest = live.groupBy { it.session.machineId }.values.map { rows -> rows.mapNotNull { it.sortDate }.maxOrNull() }
                if (newest.distinct().size != newest.size) return false
            }
        } else if (settings.folded.any { it !in stateFolds }) return false
        true
    }

    // Kotlin's UTF-16 and Rust's byte tie-breakers disagree on supplementary characters.
    private fun id(value: String) = value.length in 1..256 && value.all { it.code in 33..126 && it !in "/|~" }
    private val stateFolds = setOf("state/error", "state/needs", "state/done", "state/working", StateSeenGroup, StateSeenOpened)
}
