package persona.spacepro.state

import android.content.Context
import androidx.core.content.edit
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonArray
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.longOrNull
import kotlinx.serialization.json.put
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey
import java.util.UUID

/**
 * Persisted spatial desk layout for a PICO Space Pro hub: remembers companion windows (detached Agents,
 * Remote Screen computer, Overview glance) and per-hub cockpit desk preferences (sidebar collapsed,
 * active assistant chat, machine/agent filter) for 1-pinch restore.
 */
data class SpatialWorkspaceSnapshot(
    val detachedAgentKey: SessionKey? = null,
    val remoteScreenMachineId: String? = null,
    val overviewOpen: Boolean = false,
    val detachedAgentKeys: List<SessionKey> = detachedAgentKey?.let(::listOf).orEmpty(),
    val sidebarCollapsed: Boolean? = null,
    val activeAssistantSessionKey: SessionKey? = null,
    val selectedMachineId: String? = null,
    val agentFilter: AgentQuickFilter? = null,
    val activePreset: SpatialDeskPresetKind? = null,
    val primaryDestination: PrimaryDestination? = null,
) {
    /** Normalized distinct detached agent list bounded to [MAX_DETACHED_AGENTS]. */
    val normalizedDetachedKeys: List<SessionKey>
        get() = buildList {
            detachedAgentKey?.let { if (it.machineId.isNotBlank() && it.sessionId.isNotBlank()) add(it) }
            detachedAgentKeys.forEach { k ->
                if (k.machineId.isNotBlank() && k.sessionId.isNotBlank() && k !in this) add(k)
            }
        }.take(MAX_DETACHED_AGENTS)

    val hasCompanionTarget: Boolean
        get() = normalizedDetachedKeys.isNotEmpty() || !remoteScreenMachineId.isNullOrBlank() || overviewOpen

    val hasAnyPreference: Boolean
        get() = hasCompanionTarget ||
            sidebarCollapsed != null ||
            activeAssistantSessionKey != null ||
            !selectedMachineId.isNullOrBlank() ||
            agentFilter != null ||
            activePreset != null ||
            primaryDestination != null

    companion object {
        const val MAX_DETACHED_AGENTS = 4
    }
}

/** User-named per-server spatial desk layout saved for instant multi-window recall. */
data class SpatialCustomDeskPreset(
    val id: String,
    val name: String,
    val snapshot: SpatialWorkspaceSnapshot,
    val updatedAtMs: Long = 0L,
) {
    companion object {
        const val MAX_NAME_LENGTH: Int = 36
    }
}

/** Pure Kotlin per-hub JSON codec + SharedPreferences wrapper resilient to corrupted/partial stored data. */
object SpatialWorkspacePrefs {
    private const val PREFS_NAME = "persona_spacepro_workspace"
    private const val KEY_SNAPSHOT_LEGACY = "spatial_workspace_snapshot_v1"
    private const val KEY_SNAPSHOT_HUB_PREFIX = "spatial_workspace_snapshot_v2_"
    private const val KEY_CUSTOM_PRESETS_LEGACY = "spatial_custom_desk_presets_v1_legacy"
    private const val KEY_CUSTOM_PRESETS_HUB_PREFIX = "spatial_custom_desk_presets_v1_"
    const val MAX_CUSTOM_PRESETS: Int = 6
    private val whitespaceRuns = Regex("\\s+")

    /** Derives a safe per-hub SharedPreferences key; null/blank hubId uses the legacy key. */
    fun storageKeyForHub(hubId: String?): String =
        scopedKey(hubId, KEY_SNAPSHOT_LEGACY, KEY_SNAPSHOT_HUB_PREFIX)

    /** Derives a safe per-hub SharedPreferences key for user-named custom desk presets. */
    fun customPresetsStorageKeyForHub(hubId: String?): String =
        scopedKey(hubId, KEY_CUSTOM_PRESETS_LEGACY, KEY_CUSTOM_PRESETS_HUB_PREFIX)

    private fun scopedKey(hubId: String?, legacyKey: String, prefix: String): String {
        val clean = hubId?.trim()?.takeIf(String::isNotEmpty) ?: return legacyKey
        val safe = clean.replace(Regex("[^A-Za-z0-9._-]"), "_").take(96)
        return if (safe.isEmpty()) legacyKey else "$prefix$safe"
    }

    /** Trims, collapses whitespace runs/newlines, and bounds a custom preset name to [SpatialCustomDeskPreset.MAX_NAME_LENGTH]. */
    fun normalizePresetName(raw: String): String =
        raw.trim().replace(whitespaceRuns, " ").take(SpatialCustomDeskPreset.MAX_NAME_LENGTH).trim()

    fun encode(snapshot: SpatialWorkspaceSnapshot): String = encodeSnapshotObject(snapshot).toString()

    fun decode(raw: String?): SpatialWorkspaceSnapshot? {
        val text = raw?.trim()?.takeIf(String::isNotEmpty) ?: return null
        val obj = runCatching { JsonCodec.parseToJsonElement(text).jsonObject }.getOrNull() ?: return null
        return decodeSnapshotObject(obj)
    }

    fun encodeCustomPresets(presets: List<SpatialCustomDeskPreset>): String = buildJsonArray {
        val seenIds = HashSet<String>(presets.size)
        for (preset in presets) {
            if (seenIds.size >= MAX_CUSTOM_PRESETS) break
            val cleanId = preset.id.trim().take(64)
            val cleanName = normalizePresetName(preset.name)
            if (cleanId.isEmpty() || cleanName.isEmpty() || !preset.snapshot.hasAnyPreference) continue
            if (!seenIds.add(cleanId)) continue
            add(
                buildJsonObject {
                    put("id", cleanId)
                    put("name", cleanName)
                    put("updated_at_ms", preset.updatedAtMs.coerceAtLeast(0L))
                    put("snapshot", encodeSnapshotObject(preset.snapshot))
                },
            )
        }
    }.toString()

    fun decodeCustomPresets(raw: String?): List<SpatialCustomDeskPreset> {
        val text = raw?.trim()?.takeIf(String::isNotEmpty) ?: return emptyList()
        val arr = runCatching { JsonCodec.parseToJsonElement(text).jsonArray }.getOrNull() ?: return emptyList()
        val seenIds = HashSet<String>()
        val result = ArrayList<SpatialCustomDeskPreset>(minOf(arr.size, MAX_CUSTOM_PRESETS))
        for (elem in arr) {
            if (result.size >= MAX_CUSTOM_PRESETS) break
            val obj = elem as? JsonObject ?: continue
            val id = obj.stringField("id")?.take(64) ?: continue
            val name = obj.stringField("name")?.let(::normalizePresetName)?.takeIf(String::isNotEmpty) ?: continue
            val snapObj = obj["snapshot"] as? JsonObject ?: continue
            val snapshot = decodeSnapshotObject(snapObj) ?: continue
            if (!seenIds.add(id)) continue
            val updatedAtMs = (obj["updated_at_ms"] as? JsonPrimitive)?.longOrNull?.coerceAtLeast(0L) ?: 0L
            result += SpatialCustomDeskPreset(
                id = id,
                name = name,
                snapshot = snapshot,
                updatedAtMs = updatedAtMs,
            )
        }
        return result
    }

    /**
     * Inserts or updates (by case-insensitive name match) a user-named custom desk preset, moving the saved
     * preset to the front and enforcing [MAX_CUSTOM_PRESETS]. Returns `null` if name is blank or snapshot empty.
     */
    fun upsertCustomPreset(
        existing: List<SpatialCustomDeskPreset>,
        rawName: String,
        snapshot: SpatialWorkspaceSnapshot,
        nowMs: Long = System.currentTimeMillis(),
        newId: () -> String = { UUID.randomUUID().toString() },
    ): Pair<SpatialCustomDeskPreset, List<SpatialCustomDeskPreset>>? {
        val cleanName = normalizePresetName(rawName)
        if (cleanName.isEmpty() || !snapshot.hasAnyPreference) return null
        val normalizedDetached = snapshot.normalizedDetachedKeys
        val canonicalSnapshot = snapshot.copy(
            detachedAgentKey = normalizedDetached.firstOrNull(),
            detachedAgentKeys = normalizedDetached,
        )
        val match = existing.firstOrNull { it.name.equals(cleanName, ignoreCase = true) }
        val saved = SpatialCustomDeskPreset(
            id = match?.id ?: newId().trim().ifEmpty { UUID.randomUUID().toString() },
            name = cleanName,
            snapshot = canonicalSnapshot,
            updatedAtMs = nowMs.coerceAtLeast(0L),
        )
        val remainder = existing.filterNot { it.id == saved.id }
        val updated = (listOf(saved) + remainder).take(MAX_CUSTOM_PRESETS)
        return saved to updated
    }

    fun removeCustomPreset(
        existing: List<SpatialCustomDeskPreset>,
        presetId: String,
    ): List<SpatialCustomDeskPreset> = existing.filterNot { it.id == presetId }

    private fun encodeSnapshotObject(snapshot: SpatialWorkspaceSnapshot): JsonObject = buildJsonObject {
        val detached = snapshot.normalizedDetachedKeys
        detached.firstOrNull()?.let { key ->
            put("agent_machine_id", key.machineId)
            put("agent_session_id", key.sessionId)
        }
        if (detached.isNotEmpty()) {
            put(
                "detached_agents",
                buildJsonArray {
                    detached.forEach { key ->
                        add(
                            buildJsonObject {
                                put("machine_id", key.machineId)
                                put("session_id", key.sessionId)
                            },
                        )
                    }
                },
            )
        }
        snapshot.remoteScreenMachineId?.trim()?.takeIf(String::isNotEmpty)?.let { machineId ->
            put("screen_machine_id", machineId)
        }
        put("overview_open", snapshot.overviewOpen)
        snapshot.sidebarCollapsed?.let { put("sidebar_collapsed", it) }
        snapshot.activeAssistantSessionKey?.let { key ->
            if (key.machineId.isNotBlank() && key.sessionId.isNotBlank()) {
                put("assistant_machine_id", key.machineId)
                put("assistant_session_id", key.sessionId)
            }
        }
        snapshot.selectedMachineId?.trim()?.takeIf(String::isNotEmpty)?.let { put("selected_machine_id", it) }
        snapshot.agentFilter?.let { put("agent_filter", it.name) }
        snapshot.activePreset?.let { put("active_preset", it.name) }
        snapshot.primaryDestination?.let { put("primary_destination", it.name) }
    }

    private fun decodeSnapshotObject(obj: JsonObject): SpatialWorkspaceSnapshot? {
        val primaryMachine = obj.stringField("agent_machine_id")
        val primarySession = obj.stringField("agent_session_id")
        val primaryKey = if (primaryMachine != null && primarySession != null) {
            SessionKey(primaryMachine, primarySession)
        } else {
            null
        }
        val listKeys = buildList {
            primaryKey?.let(::add)
            (obj["detached_agents"] as? JsonArray)?.forEach { elem ->
                val item = elem as? JsonObject ?: return@forEach
                val m = item.stringField("machine_id")
                val s = item.stringField("session_id")
                if (m != null && s != null) {
                    val key = SessionKey(m, s)
                    if (key !in this) add(key)
                }
            }
        }.take(SpatialWorkspaceSnapshot.MAX_DETACHED_AGENTS)

        val screenMachineId = obj.stringField("screen_machine_id")
        val overview = (obj["overview_open"] as? JsonPrimitive)?.booleanOrNull ?: false
        val sidebarCollapsed = (obj["sidebar_collapsed"] as? JsonPrimitive)?.booleanOrNull
        val asstMachine = obj.stringField("assistant_machine_id")
        val asstSession = obj.stringField("assistant_session_id")
        val activeAssistant = if (asstMachine != null && asstSession != null) {
            SessionKey(asstMachine, asstSession)
        } else {
            null
        }
        val selectedMachineId = obj.stringField("selected_machine_id")
        val agentFilter = obj.stringField("agent_filter")?.let { name ->
            AgentQuickFilter.entries.firstOrNull { it.name.equals(name, ignoreCase = true) }
        }
        val activePreset = obj.stringField("active_preset")?.let { name ->
            SpatialDeskPresetKind.entries.firstOrNull { it.name.equals(name, ignoreCase = true) }
        }
        val primaryDestination = obj.stringField("primary_destination")?.let { name ->
            PrimaryDestination.entries.firstOrNull { it.name.equals(name, ignoreCase = true) }
        }
        val snapshot = SpatialWorkspaceSnapshot(
            detachedAgentKey = listKeys.firstOrNull(),
            remoteScreenMachineId = screenMachineId,
            overviewOpen = overview,
            detachedAgentKeys = listKeys,
            sidebarCollapsed = sidebarCollapsed,
            activeAssistantSessionKey = activeAssistant,
            selectedMachineId = selectedMachineId,
            agentFilter = agentFilter,
            activePreset = activePreset,
            primaryDestination = primaryDestination,
        )
        return snapshot.takeIf { it.hasAnyPreference }
    }

    /** Filters [snapshot] strictly against live [state] so stale, offline, archived, pending-removal, or foreign-hub targets are never reopened. */
    fun resolveAvailable(
        snapshot: SpatialWorkspaceSnapshot?,
        state: SpatialUiState,
        requireCompanionTarget: Boolean = true,
    ): SpatialWorkspaceSnapshot? {
        if (snapshot == null || state.workspaceMode == WorkspaceMode.Unpaired) return null
        val pendingRemovals = state.agentLifecycle.pendingRemovals
        val onlineMachineIds = state.onlineMachineIds
        val validDetached = snapshot.normalizedDetachedKeys.filter { key ->
            key !in pendingRemovals &&
                key.machineId in onlineMachineIds &&
                state.sessions.any {
                    !it.assistant &&
                        !it.archived &&
                        !SpatialSwarmBoardModel.isReadOnlySwarmStub(it) &&
                        it.sourceKind != SpatialSessionStreamCoordinator.READ_ONLY_ARCHIVED_STUB_SOURCE_KIND &&
                        it.key == key &&
                        !it.status.equals("offline", ignoreCase = true)
                }
        }
        val validScreen = snapshot.remoteScreenMachineId?.takeIf { id ->
            id in onlineMachineIds
        }
        val validOverview = snapshot.overviewOpen
        val validAssistant = snapshot.activeAssistantSessionKey?.takeIf { key ->
            state.sessions.any { it.assistant && !it.archived && it.key == key }
        }
        val validMachine = snapshot.selectedMachineId?.takeIf { id ->
            id in state.machineById
        }
        val resolved = SpatialWorkspaceSnapshot(
            detachedAgentKey = validDetached.firstOrNull(),
            remoteScreenMachineId = validScreen,
            overviewOpen = validOverview,
            detachedAgentKeys = validDetached,
            sidebarCollapsed = snapshot.sidebarCollapsed,
            activeAssistantSessionKey = validAssistant,
            selectedMachineId = validMachine,
            agentFilter = snapshot.agentFilter,
            activePreset = snapshot.activePreset,
            primaryDestination = snapshot.primaryDestination,
        )
        return resolved.takeIf { if (requireCompanionTarget) it.hasCompanionTarget else it.hasAnyPreference }
    }

    fun load(context: Context, hubId: String? = null): SpatialWorkspaceSnapshot? = runCatching {
        val prefs = context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val key = storageKeyForHub(hubId)
        val raw = prefs.getString(key, null)
        decode(raw)
    }.getOrNull()

    fun save(context: Context, snapshot: SpatialWorkspaceSnapshot, hubId: String? = null) {
        val _ = runCatching {
            val key = storageKeyForHub(hubId)
            context.applicationContext
                .getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .edit {
                    if (snapshot.hasAnyPreference) {
                        putString(key, encode(snapshot))
                    } else {
                        remove(key)
                    }
                }
        }
    }

    fun loadCustomPresets(context: Context, hubId: String? = null): List<SpatialCustomDeskPreset> = runCatching {
        val prefs = context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val key = customPresetsStorageKeyForHub(hubId)
        decodeCustomPresets(prefs.getString(key, null))
    }.getOrDefault(emptyList())

    fun saveCustomPresets(context: Context, presets: List<SpatialCustomDeskPreset>, hubId: String? = null) {
        val _ = runCatching {
            val key = customPresetsStorageKeyForHub(hubId)
            context.applicationContext
                .getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .edit {
                    if (presets.isEmpty()) {
                        remove(key)
                    } else {
                        putString(key, encodeCustomPresets(presets))
                    }
                }
        }
    }

    private fun JsonObject.stringField(key: String): String? =
        (this[key] as? JsonPrimitive)?.takeIf(JsonPrimitive::isString)?.contentOrNull?.trim()?.takeIf(String::isNotEmpty)
}
