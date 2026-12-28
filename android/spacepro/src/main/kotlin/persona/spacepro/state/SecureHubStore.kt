package persona.spacepro.state

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import java.nio.charset.StandardCharsets
import java.security.KeyStore
import java.util.Base64
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/**
 * Hardware-backed AndroidKeyStore AES-256-GCM storage for the paired hub bearer token and
 * multi-hub roster.
 *
 * Security invariants:
 * - Every roster token is encrypted individually with AES-256-GCM using canonical `hubId` as
 *   Associated Authenticated Data (`v2:` prefix), preventing ciphertext swapping across hubs.
 * - Non-secret metadata lives separately from encrypted token blobs; zero plaintext tokens ever
 *   enter roster metadata JSON.
 * - All read-modify-write transactions (including legacy single-hub APIs and clear) serialize
 *   under [storageLock].
 * - Degraded rosters (where roster keys exist but at least one entry fails decryption) refuse
 *   destructive mutations until explicit [clearRoster] recovery so unreadable ciphertext is never
 *   silently overwritten.
 */
object SecureHubStore {
    private const val PREFS_NAME = "persona_spacepro_hub"
    private const val KEYSTORE_PROVIDER = "AndroidKeyStore"
    private const val KEY_ALIAS = "persona_spacepro_hub_token_v1"
    private const val TRANSFORMATION = "AES/GCM/NoPadding"
    private const val GCM_TAG_BITS = 128
    private const val IV_BYTES = 12
    private const val V2_AAD_PREFIX = "v2:"

    private const val KEY_HUB_ID = "hub_id"
    private const val KEY_ADDRESS = "address"
    private const val KEY_CANDIDATES = "candidates"
    private const val KEY_TOKEN_ENC = "token_enc"
    private const val KEY_TOKEN_LEGACY = "token"
    private const val KEY_FINGERPRINT = "fingerprint"
    private const val KEY_SYSTEM_ORIGINS = "system_origins"
    private const val KEY_DEVICE_ID = "device_id"
    private const val KEY_ROSTER_META_JSON = "roster_meta_json"
    private const val KEY_ROSTER_TOKENS_ENC_JSON = "roster_tokens_enc_json"

    private val storageLock = Any()
    private val rosterJson = Json { ignoreUnknownKeys = true }

    data class StoredHub(
        val hubId: String,
        val address: String,
        val token: String,
        val fingerprint: String?,
        val deviceId: String?,
        val candidates: List<String> = emptyList(),
        val systemOrigins: Set<String> = emptySet(),
    ) {
        override fun toString(): String =
            "StoredHub(hubId=$hubId, address=$address, deviceId=$deviceId, candidates=${candidates.size}, token=<redacted>)"
    }

    /** Multi-hub roster entry pairing [StoredHub] credentials with non-secret label and active route state. */
    data class StoredHubEntry(
        val hub: StoredHub,
        val label: String = "",
        val activeRouteIndex: Int = 0,
        val lastConnectedMs: Long = 0L,
    ) {
        override fun toString(): String =
            "StoredHubEntry(hubId=${hub.hubId}, label=$label, activeRouteIndex=$activeRouteIndex, lastConnectedMs=$lastConnectedMs, token=<redacted>)"

        /** Projects the selected route into [StoredHub.address] for legacy single-hub callers. */
        internal fun toActiveStoredHub(): StoredHub {
            val ordered = listOf(hub.address) + hub.candidates
            val safeIdx = activeRouteIndex.takeIf { it in ordered.indices } ?: 0
            val selected = ordered[safeIdx]
            val others = ordered.filterIndexed { index, _ -> index != safeIdx }
            return hub.copy(address = selected, candidates = others)
        }
    }

    /** Encrypted multi-hub roster snapshot with active selection (never auto-falls back when [activeHubId] is unreadable). */
    data class StoredHubRoster(
        val entries: List<StoredHubEntry> = emptyList(),
        val activeHubId: String? = null,
    ) {
        val activeEntry: StoredHubEntry?
            get() = activeHubId?.let { id -> entries.firstOrNull { it.hub.hubId == id } }

        override fun toString(): String =
            "StoredHubRoster(entries=${entries.size}, activeHubId=$activeHubId)"
    }

    /** Distinguishes absent, complete, and partially readable (degraded) roster storage. */
    sealed interface RosterLoadResult {
        data object Absent : RosterLoadResult
        data class Complete(val roster: StoredHubRoster) : RosterLoadResult
        data class Degraded(
            val roster: StoredHubRoster,
            val unreadableHubIds: Set<String>,
            val intendedActiveHubId: String? = null,
        ) : RosterLoadResult
    }

    /** Injectable JVM storage seam for deterministic unit verification without Robolectric. */
    internal interface KeyValueStorage {
        fun getString(key: String): String?
        fun getStringSet(key: String): Set<String>?
        fun applyBatch(puts: Map<String, Any?>, removes: Set<String>, clearAll: Boolean = false): Boolean
    }

    /** Injectable encryption seam for deterministic AAD and failure unit verification. */
    internal interface TokenCipher {
        fun encrypt(plaintext: String, hubId: String): String?
        fun decrypt(encoded: String, hubId: String): String?

        /** Roster entries MUST carry the v2 hub-bound AAD prefix; unversioned blobs are rejected. */
        fun decryptRoster(encoded: String, hubId: String): String? {
            if (!encoded.startsWith(V2_AAD_PREFIX)) return null
            return decrypt(encoded, hubId)
        }
    }

    internal fun applyCommitWithRollback(
        readAll: () -> Map<String, Any?>,
        applyChanges: () -> Boolean,
        restoreSnapshot: (Map<String, Any?>) -> Boolean,
    ): Boolean {
        val snapshot = LinkedHashMap<String, Any?>()
        for ((k, v) in readAll()) {
            snapshot[k] = if (v is Set<*>) HashSet(v) else v
        }
        if (applyChanges()) return true
        // Android SharedPreferences.Editor.commit() updates the in-memory map before disk write completes;
        // restore the previous snapshot so subsequent reads cannot observe an uncommitted replacement.
        val _ = runCatching { restoreSnapshot(snapshot) }
        return false
    }

    private fun androidStorage(context: Context): KeyValueStorage {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        return object : KeyValueStorage {
            override fun getString(key: String): String? = prefs.getString(key, null)
            override fun getStringSet(key: String): Set<String>? = prefs.getStringSet(key, null)
            override fun applyBatch(puts: Map<String, Any?>, removes: Set<String>, clearAll: Boolean): Boolean =
                applyCommitWithRollback(
                    readAll = { prefs.all },
                    applyChanges = {
                        val editor = prefs.edit()
                        if (clearAll) editor.clear()
                        removes.forEach { editor.remove(it) }
                        for ((k, v) in puts) {
                            when (v) {
                                null -> editor.remove(k)
                                is String -> editor.putString(k, v)
                                is Set<*> -> editor.putStringSet(k, v.filterIsInstance<String>().toSet())
                            }
                        }
                        editor.commit()
                    },
                    restoreSnapshot = { previous ->
                        val rollback = prefs.edit().clear()
                        for ((k, v) in previous) {
                            when (v) {
                                is String -> rollback.putString(k, v)
                                is Set<*> -> rollback.putStringSet(k, v.filterIsInstance<String>().toSet())
                                is Boolean -> rollback.putBoolean(k, v)
                                is Int -> rollback.putInt(k, v)
                                is Long -> rollback.putLong(k, v)
                                is Float -> rollback.putFloat(k, v)
                            }
                        }
                        rollback.commit()
                    },
                )
        }
    }

    private val defaultCipher = object : TokenCipher {
        override fun encrypt(plaintext: String, hubId: String): String? = encryptToken(plaintext, hubId)
        override fun decrypt(encoded: String, hubId: String): String? = decryptToken(encoded, hubId)
        override fun decryptRoster(encoded: String, hubId: String): String? = decryptV2Token(encoded, hubId)
    }

    private fun hubAad(hubId: String): ByteArray =
        "persona-hub-v2:${hubId.trim()}".toByteArray(StandardCharsets.UTF_8)

    fun hasStoredHub(context: Context): Boolean = synchronized(storageLock) {
        hasStoredHub(androidStorage(context))
    }

    internal fun hasStoredHub(storage: KeyValueStorage): Boolean = synchronized(storageLock) {
        val hasRosterMeta = !storage.getString(KEY_ROSTER_META_JSON).isNullOrBlank()
        val hasRosterTokens = !storage.getString(KEY_ROSTER_TOKENS_ENC_JSON).isNullOrBlank()
        if (hasRosterMeta || hasRosterTokens) return@synchronized true
        val hasId = !storage.getString(KEY_HUB_ID).isNullOrBlank()
        val hasAddr = !storage.getString(KEY_ADDRESS).isNullOrBlank()
        val hasToken = !storage.getString(KEY_TOKEN_ENC).isNullOrBlank() ||
            !storage.getString(KEY_TOKEN_LEGACY).isNullOrBlank()
        hasId && hasAddr && hasToken
    }

    /** Distinguishes successful persistence, route-capacity overflow, and generic storage failure. */
    sealed interface SaveOutcome {
        data object Saved : SaveOutcome
        data object TooManyRoutes : SaveOutcome
        data object Failed : SaveOutcome
    }

    fun save(context: Context, hub: StoredHub): Boolean =
        saveWithOutcome(context, hub) is SaveOutcome.Saved

    internal fun save(storage: KeyValueStorage, cipher: TokenCipher, hub: StoredHub): Boolean =
        saveWithOutcome(storage, cipher, hub) is SaveOutcome.Saved

    internal fun saveWithOutcome(context: Context, hub: StoredHub): SaveOutcome = synchronized(storageLock) {
        saveWithOutcome(androidStorage(context), defaultCipher, hub)
    }

    internal fun saveWithOutcome(
        storage: KeyValueStorage,
        cipher: TokenCipher,
        hub: StoredHub,
    ): SaveOutcome = synchronized(storageLock) {
        val cleanId = hub.hubId.trim()
        if (cleanId.isEmpty() || hub.token.isBlank()) return@synchronized SaveOutcome.Failed
        val rawDistinct = SpatialHubRosterPolicy.deduplicateAllowedRoutes(listOf(hub.address) + hub.candidates)
        if (rawDistinct.size > SpatialHubRosterPolicy.MAX_ROUTES_PER_HUB) {
            return@synchronized SaveOutcome.TooManyRoutes
        }
        val loaded = loadRosterResult(storage, cipher, migrateLegacyPlaintext = false)
        if (loaded is RosterLoadResult.Degraded) return@synchronized SaveOutcome.Failed
        if (loaded is RosterLoadResult.Complete) {
            return@synchronized upsertHubWithOutcome(
                storage = storage,
                cipher = cipher,
                entry = StoredHubEntry(hub = hub.copy(hubId = cleanId)),
                activate = true,
            )
        }
        val saved = saveRoster(
            storage = storage,
            cipher = cipher,
            roster = StoredHubRoster(
                entries = listOf(StoredHubEntry(hub = hub.copy(hubId = cleanId))),
                activeHubId = cleanId,
            ),
        )
        if (saved) SaveOutcome.Saved else SaveOutcome.Failed
    }

    internal fun loadNonMigrating(context: Context): StoredHub? = synchronized(storageLock) {
        loadNonMigrating(androidStorage(context), defaultCipher)
    }

    internal fun loadNonMigrating(storage: KeyValueStorage, cipher: TokenCipher): StoredHub? = synchronized(storageLock) {
        when (val result = loadRosterResult(storage, cipher, migrateLegacyPlaintext = false)) {
            is RosterLoadResult.Complete -> result.roster.activeEntry?.toActiveStoredHub()
            is RosterLoadResult.Degraded -> result.roster.activeEntry?.toActiveStoredHub()
            RosterLoadResult.Absent -> null
        }
    }

    fun load(context: Context): StoredHub? = synchronized(storageLock) {
        load(androidStorage(context), defaultCipher)
    }

    internal fun load(storage: KeyValueStorage, cipher: TokenCipher): StoredHub? = synchronized(storageLock) {
        when (val result = loadRosterResult(storage, cipher)) {
            is RosterLoadResult.Complete -> result.roster.activeEntry?.toActiveStoredHub()
            is RosterLoadResult.Degraded -> result.roster.activeEntry?.toActiveStoredHub()
            RosterLoadResult.Absent -> null
        }
    }

    private fun hasRosterKeys(storage: KeyValueStorage): Boolean =
        storage.getString(KEY_ROSTER_META_JSON) != null ||
            storage.getString(KEY_ROSTER_TOKENS_ENC_JSON) != null

    /**
     * Disconnects only the active hub (preserving unrelated saved hubs).
     * Returns `true` if disconnected (or already absent/empty), `false` if a multi-hub roster is
     * degraded/unresolved or persistence fails. Legacy single-hub buckets with no roster keys can
     * still be explicitly cleared on disconnect (preserving the Wave 28 contract).
     */
    fun clear(context: Context): Boolean = synchronized(storageLock) {
        clear(androidStorage(context), defaultCipher)
    }

    internal fun clear(storage: KeyValueStorage, cipher: TokenCipher = defaultCipher): Boolean = synchronized(storageLock) {
        when (val loaded = loadRosterResult(storage, cipher)) {
            RosterLoadResult.Absent ->
                storage.applyBatch(puts = emptyMap(), removes = emptySet(), clearAll = true)
            is RosterLoadResult.Degraded -> {
                if (!hasRosterKeys(storage)) {
                    storage.applyBatch(puts = emptyMap(), removes = emptySet(), clearAll = true)
                } else {
                    false
                }
            }
            is RosterLoadResult.Complete -> {
                if (loaded.roster.entries.isEmpty()) {
                    storage.applyBatch(puts = emptyMap(), removes = emptySet(), clearAll = true)
                } else {
                    val activeId = loaded.roster.activeHubId
                    if (activeId == null || loaded.roster.entries.none { it.hub.hubId == activeId }) {
                        false
                    } else if (loaded.roster.entries.size == 1) {
                        storage.applyBatch(puts = emptyMap(), removes = emptySet(), clearAll = true)
                    } else {
                        val remaining = loaded.roster.entries.filterNot { it.hub.hubId == activeId }
                        writeRosterUnchecked(storage, cipher, StoredHubRoster(remaining, remaining.first().hub.hubId))
                    }
                }
            }
        }
    }

    /**
     * Disconnects only the specified [hubId] (preserving unrelated saved hubs).
     * When [hubId] is null/blank or already absent, returns `true` without deleting another hub.
     */
    fun clearHub(context: Context, hubId: String?): Boolean = synchronized(storageLock) {
        clearHub(androidStorage(context), defaultCipher, hubId)
    }

    internal fun clearHub(
        storage: KeyValueStorage,
        cipher: TokenCipher = defaultCipher,
        hubId: String?,
    ): Boolean = synchronized(storageLock) {
        val targetId = hubId?.trim()?.takeIf(String::isNotEmpty) ?: return@synchronized true
        when (val loaded = loadRosterResult(storage, cipher, migrateLegacyPlaintext = false)) {
            RosterLoadResult.Absent -> true
            is RosterLoadResult.Degraded -> {
                if (!hasRosterKeys(storage)) {
                    // Only erase a degraded legacy single-hub bucket when the targeted hubId matches.
                    val intended = loaded.intendedActiveHubId
                    if (intended != null && intended == targetId) {
                        storage.applyBatch(puts = emptyMap(), removes = emptySet(), clearAll = true)
                    } else {
                        true
                    }
                } else {
                    false
                }
            }
            is RosterLoadResult.Complete -> {
                if (loaded.roster.entries.none { it.hub.hubId == targetId }) {
                    true
                } else if (loaded.roster.entries.size == 1) {
                    storage.applyBatch(puts = emptyMap(), removes = emptySet(), clearAll = true)
                } else {
                    val remaining = loaded.roster.entries.filterNot { it.hub.hubId == targetId }
                    val nextActive = if (loaded.roster.activeHubId == targetId) {
                        remaining.first().hub.hubId
                    } else {
                        loaded.roster.activeHubId
                    }
                    writeRosterUnchecked(storage, cipher, StoredHubRoster(remaining, nextActive))
                }
            }
        }
    }

    fun loadRosterResult(context: Context): RosterLoadResult = synchronized(storageLock) {
        loadRosterResult(androidStorage(context), defaultCipher, migrateLegacyPlaintext = true)
    }

    internal fun loadRosterResult(context: Context, migrateLegacyPlaintext: Boolean): RosterLoadResult = synchronized(storageLock) {
        loadRosterResult(androidStorage(context), defaultCipher, migrateLegacyPlaintext = migrateLegacyPlaintext)
    }

    internal fun loadRosterResult(
        storage: KeyValueStorage,
        cipher: TokenCipher,
        migrateLegacyPlaintext: Boolean = true,
    ): RosterLoadResult = synchronized(storageLock) {
        val rawMeta = storage.getString(KEY_ROSTER_META_JSON)
        val rawTokensEnc = storage.getString(KEY_ROSTER_TOKENS_ENC_JSON)
        val rosterPresent = hasRosterKeys(storage)
        if (rosterPresent) {
            val rawWire = SpatialHubRosterPolicy.decodeMetadataRaw(rawMeta)
                ?: return@synchronized RosterLoadResult.Degraded(StoredHubRoster(), setOf("*"))
            val intendedActive = rawWire.activeHubId?.trim()?.takeIf(String::isNotEmpty)
            if (rawTokensEnc.isNullOrBlank()) {
                val affectedIds = rawWire.items.mapNotNull { it.hubId.trim().takeIf(String::isNotEmpty) }.toSet().ifEmpty { setOf("*") }
                return@synchronized RosterLoadResult.Degraded(StoredHubRoster(), affectedIds, intendedActiveHubId = intendedActive)
            }
            val tokenMap = runCatching {
                rosterJson.decodeFromString<Map<String, String>>(rawTokensEnc)
            }.getOrNull() ?: return@synchronized RosterLoadResult.Degraded(
                StoredHubRoster(),
                rawWire.items.mapNotNull { it.hubId.trim().takeIf(String::isNotEmpty) }.toSet().ifEmpty { setOf("*") },
                intendedActiveHubId = intendedActive,
            )
            val entries = ArrayList<StoredHubEntry>(rawWire.items.size)
            val unreadable = LinkedHashSet<String>()
            val seenWireIds = LinkedHashSet<String>()
            var metadataCorrupt = false
            for (wire in rawWire.items) {
                val rawId = wire.hubId
                val cleanId = rawId.trim()
                if (cleanId.isEmpty() || rawId != cleanId || !seenWireIds.add(cleanId)) {
                    metadataCorrupt = true
                    unreadable += cleanId.ifEmpty { rawId.ifBlank { "*" } }
                    continue
                }
                val validRoutes = wire.routes.mapNotNull(SpatialHubRosterPolicy::normalizeAllowedRoute)
                val dedupedRoutes = SpatialHubRosterPolicy.deduplicateAllowedRoutes(wire.routes)
                val routesCorrupt = wire.routes.isEmpty() ||
                    wire.routes.size > SpatialHubRosterPolicy.MAX_ROUTES_PER_HUB ||
                    validRoutes.size != wire.routes.size ||
                    dedupedRoutes.size != wire.routes.size ||
                    wire.activeRouteIndex !in wire.routes.indices
                if (routesCorrupt) {
                    metadataCorrupt = true
                    unreadable += cleanId
                    continue
                }
                val enc = tokenMap[rawId]?.takeIf(String::isNotBlank)
                val token = enc?.let { cipher.decryptRoster(it, cleanId) }
                if (token.isNullOrBlank()) {
                    unreadable += cleanId
                    continue
                }
                entries += StoredHubEntry(
                    hub = StoredHub(
                        hubId = cleanId,
                        address = dedupedRoutes.first(),
                        token = token,
                        fingerprint = wire.fingerprint?.trim()?.takeIf(String::isNotEmpty),
                        deviceId = wire.deviceId?.trim()?.takeIf(String::isNotEmpty),
                        candidates = dedupedRoutes.drop(1),
                        systemOrigins = wire.systemOrigins.mapNotNull { it.trim().takeIf(String::isNotEmpty) }.toSet(),
                    ),
                    label = SpatialHubRosterPolicy.sanitizeLabel(wire.label),
                    activeRouteIndex = wire.activeRouteIndex,
                    lastConnectedMs = wire.lastConnectedMs.coerceAtLeast(0L),
                )
            }
            if (tokenMap.keys != seenWireIds) {
                metadataCorrupt = true
                unreadable += (tokenMap.keys - seenWireIds)
                unreadable += (seenWireIds - tokenMap.keys)
            }
            val activeMatches = if (intendedActive != null) {
                entries.count { it.hub.hubId == intendedActive }
            } else {
                0
            }
            val rawActiveValid = (rawWire.items.isEmpty() && rawWire.activeHubId == null) ||
                (
                    intendedActive != null &&
                        rawWire.activeHubId == intendedActive &&
                        activeMatches == 1 &&
                        intendedActive !in unreadable
                    )
            if (!rawActiveValid) {
                metadataCorrupt = true
            }
            val validatedActiveHubId = if (rawActiveValid) rawWire.activeHubId else null
            val roster = StoredHubRoster(entries = entries, activeHubId = validatedActiveHubId)
            return@synchronized if (metadataCorrupt || unreadable.isNotEmpty()) {
                RosterLoadResult.Degraded(roster, unreadable, intendedActiveHubId = intendedActive)
            } else {
                RosterLoadResult.Complete(roster)
            }
        }
        loadLegacyResult(storage, cipher, migrateLegacyPlaintext)
    }

    /** Non-destructive read of currently readable roster entries. */
    fun loadRoster(context: Context): StoredHubRoster = synchronized(storageLock) {
        loadRoster(androidStorage(context), defaultCipher)
    }

    internal fun loadRoster(storage: KeyValueStorage, cipher: TokenCipher): StoredHubRoster = synchronized(storageLock) {
        when (val result = loadRosterResult(storage, cipher)) {
            is RosterLoadResult.Complete -> result.roster
            is RosterLoadResult.Degraded -> result.roster
            RosterLoadResult.Absent -> StoredHubRoster()
        }
    }

    /**
     * Atomically validates and encrypts every entry token (with canonical `hubId` AAD) before
     * writing roster metadata and keeping legacy single-hub keys synchronized with the active hub.
     * Refuses blank tokens, duplicate normalized IDs, invalid routes, encryption failures, or
     * overwriting a degraded roster without explicit [clearRoster] recovery.
     */
    fun saveRoster(context: Context, roster: StoredHubRoster): Boolean = synchronized(storageLock) {
        saveRoster(androidStorage(context), defaultCipher, roster)
    }

    internal fun saveRoster(
        storage: KeyValueStorage,
        cipher: TokenCipher,
        roster: StoredHubRoster,
    ): Boolean = synchronized(storageLock) {
        if (loadRosterResult(storage, cipher, migrateLegacyPlaintext = false) is RosterLoadResult.Degraded) {
            return@synchronized false
        }
        writeRosterUnchecked(storage, cipher, roster)
    }

    private fun writeRosterUnchecked(
        storage: KeyValueStorage,
        cipher: TokenCipher,
        roster: StoredHubRoster,
    ): Boolean {
        if (roster.entries.isEmpty()) {
            return storage.applyBatch(puts = emptyMap(), removes = emptySet(), clearAll = true)
        }
        val items = ArrayList<HubRosterItem>(roster.entries.size)
        val encryptedTokens = LinkedHashMap<String, String>(roster.entries.size)
        val seen = HashSet<String>(roster.entries.size)
        for (entry in roster.entries) {
            val cleanId = entry.hub.hubId.trim()
            if (cleanId.isEmpty() || !seen.add(cleanId)) return false
            if (entry.hub.token.isBlank()) return false
            val item = SpatialHubRosterPolicy.itemFromStored(entry.copy(hub = entry.hub.copy(hubId = cleanId)))
                ?: return false
            val enc = cipher.encrypt(entry.hub.token, cleanId) ?: return false
            items += item
            encryptedTokens[cleanId] = enc
        }
        val rawActiveId = roster.activeHubId ?: return false
        val cleanActiveId = rawActiveId.trim()
        if (cleanActiveId.isEmpty() || rawActiveId != cleanActiveId || !seen.contains(cleanActiveId)) {
            return false
        }
        val state = SpatialHubRosterState(items = items, activeHubId = cleanActiveId).normalize()
        val activeItem = state.activeItem ?: return false
        val activeEnc = encryptedTokens[activeItem.hubId] ?: return false
        val activeCandidates = activeItem.routes.filterIndexed { index, _ -> index != activeItem.activeRouteIndex }
        val metaJson = SpatialHubRosterPolicy.encodeMetadata(state)
        val tokensJson = rosterJson.encodeToString(encryptedTokens)
        return storage.applyBatch(
            puts = mapOf(
                KEY_ROSTER_META_JSON to metaJson,
                KEY_ROSTER_TOKENS_ENC_JSON to tokensJson,
                KEY_HUB_ID to activeItem.hubId,
                KEY_ADDRESS to activeItem.activeRouteUrl,
                KEY_CANDIDATES to activeCandidates.joinToString("\n"),
                KEY_TOKEN_ENC to activeEnc,
                KEY_FINGERPRINT to activeItem.fingerprint,
                KEY_SYSTEM_ORIGINS to activeItem.systemOrigins.toSet(),
                KEY_DEVICE_ID to activeItem.deviceId,
            ),
            removes = setOf(KEY_TOKEN_LEGACY),
        )
    }

    fun upsertHub(context: Context, entry: StoredHubEntry, activate: Boolean = true): Boolean =
        upsertHubWithOutcome(androidStorage(context), defaultCipher, entry, activate) is SaveOutcome.Saved

    internal fun upsertHub(
        storage: KeyValueStorage,
        cipher: TokenCipher,
        entry: StoredHubEntry,
        activate: Boolean = true,
    ): Boolean = upsertHubWithOutcome(storage, cipher, entry, activate) is SaveOutcome.Saved

    private fun upsertHubWithOutcome(
        storage: KeyValueStorage,
        cipher: TokenCipher,
        entry: StoredHubEntry,
        activate: Boolean = true,
    ): SaveOutcome = synchronized(storageLock) {
        val cleanId = entry.hub.hubId.trim()
        if (cleanId.isEmpty() || entry.hub.token.isBlank()) return@synchronized SaveOutcome.Failed
        val loaded = loadRosterResult(storage, cipher, migrateLegacyPlaintext = false)
        if (loaded is RosterLoadResult.Degraded) return@synchronized SaveOutcome.Failed
        val currentRoster = when (loaded) {
            is RosterLoadResult.Complete -> loaded.roster
            RosterLoadResult.Absent -> StoredHubRoster()
            is RosterLoadResult.Degraded -> return@synchronized SaveOutcome.Failed
        }
        val currentItems = ArrayList<HubRosterItem>(currentRoster.entries.size)
        for (existing in currentRoster.entries) {
            val item = SpatialHubRosterPolicy.itemFromStored(existing) ?: return@synchronized SaveOutcome.TooManyRoutes
            currentItems += item
        }
        val currentState = SpatialHubRosterState(
            items = currentItems,
            activeHubId = currentRoster.activeHubId,
        ).normalize()
        val preferredActiveUrl = SpatialHubRosterPolicy.itemFromStored(entry)?.activeRouteUrl
        val mergedResult = SpatialHubRosterReducer.upsert(
            state = currentState,
            hubId = cleanId,
            primaryUrl = entry.hub.address,
            token = entry.hub.token,
            label = entry.label,
            candidates = entry.hub.candidates,
            fingerprint = entry.hub.fingerprint,
            deviceId = entry.hub.deviceId,
            systemOrigins = entry.hub.systemOrigins,
            lastConnectedMs = entry.lastConnectedMs,
            activate = activate,
            preferredActiveRouteUrl = preferredActiveUrl,
        )
        if (mergedResult is HubRosterResult.Err) {
            return@synchronized if (mergedResult.error == HubRosterError.TooManyRoutes) {
                SaveOutcome.TooManyRoutes
            } else {
                SaveOutcome.Failed
            }
        }
        val ok = mergedResult as HubRosterResult.Ok
        val existingById = currentRoster.entries.associateBy { it.hub.hubId.trim() }
        val mergedEntries = ok.state.items.map { item ->
            val token = if (item.hubId == cleanId) entry.hub.token else existingById[item.hubId]?.hub?.token.orEmpty()
            StoredHubEntry(
                hub = StoredHub(
                    hubId = item.hubId,
                    address = item.routes.first(),
                    token = token,
                    fingerprint = item.fingerprint,
                    deviceId = item.deviceId,
                    candidates = item.routes.drop(1),
                    systemOrigins = item.systemOrigins,
                ),
                label = item.label,
                activeRouteIndex = item.activeRouteIndex,
                lastConnectedMs = item.lastConnectedMs,
            )
        }
        if (writeRosterUnchecked(storage, cipher, StoredHubRoster(mergedEntries, ok.state.activeHubId))) {
            SaveOutcome.Saved
        } else {
            SaveOutcome.Failed
        }
    }

    fun removeHub(context: Context, hubId: String): Boolean = synchronized(storageLock) {
        removeHub(androidStorage(context), defaultCipher, hubId)
    }

    internal fun removeHub(
        storage: KeyValueStorage,
        cipher: TokenCipher,
        hubId: String,
    ): Boolean = synchronized(storageLock) {
        val cleanId = hubId.trim()
        val loaded = loadRosterResult(storage, cipher, migrateLegacyPlaintext = false)
        if (loaded !is RosterLoadResult.Complete) return@synchronized false
        if (loaded.roster.entries.none { it.hub.hubId.trim() == cleanId }) return@synchronized false
        val remaining = loaded.roster.entries.filterNot { it.hub.hubId.trim() == cleanId }
        val nextActive = if (loaded.roster.activeHubId?.trim() == cleanId) {
            remaining.firstOrNull()?.hub?.hubId
        } else {
            loaded.roster.activeHubId
        }
        writeRosterUnchecked(storage, cipher, StoredHubRoster(remaining, nextActive))
    }

    fun setActiveHub(context: Context, hubId: String): Boolean = synchronized(storageLock) {
        setActiveHub(androidStorage(context), defaultCipher, hubId)
    }

    internal fun setActiveHub(
        storage: KeyValueStorage,
        cipher: TokenCipher,
        hubId: String,
    ): Boolean = synchronized(storageLock) {
        val cleanId = hubId.trim()
        val loaded = loadRosterResult(storage, cipher, migrateLegacyPlaintext = false)
        if (loaded !is RosterLoadResult.Complete) return@synchronized false
        if (loaded.roster.entries.none { it.hub.hubId.trim() == cleanId }) return@synchronized false
        writeRosterUnchecked(storage, cipher, loaded.roster.copy(activeHubId = cleanId))
    }

    /**
     * Atomically replaces a degraded roster with a single validated & encrypted [hub].
     * Validation and encryption complete strictly BEFORE clearing existing storage in a single
     * durable batch, so oversized routes, invalid URLs, or encryption failures leave storage intact.
     */
    fun replaceDegradedRosterWithSingleHub(context: Context, hub: StoredHub): Boolean =
        replaceDegradedRosterWithSingleHubWithOutcome(androidStorage(context), defaultCipher, hub) is SaveOutcome.Saved

    internal fun replaceDegradedRosterWithSingleHub(
        storage: KeyValueStorage,
        cipher: TokenCipher,
        hub: StoredHub,
    ): Boolean = replaceDegradedRosterWithSingleHubWithOutcome(storage, cipher, hub) is SaveOutcome.Saved

    internal fun replaceDegradedRosterWithSingleHubWithOutcome(context: Context, hub: StoredHub): SaveOutcome =
        synchronized(storageLock) {
            replaceDegradedRosterWithSingleHubWithOutcome(androidStorage(context), defaultCipher, hub)
        }

    internal fun replaceDegradedRosterWithSingleHubWithOutcome(
        storage: KeyValueStorage,
        cipher: TokenCipher,
        hub: StoredHub,
    ): SaveOutcome = synchronized(storageLock) {
        val cleanId = hub.hubId.trim()
        if (cleanId.isEmpty() || hub.token.isBlank()) return@synchronized SaveOutcome.Failed
        val rawRoutes = listOf(hub.address) + hub.candidates
        if (rawRoutes.any { SpatialHubRosterPolicy.normalizeAllowedRoute(it) == null }) {
            return@synchronized SaveOutcome.Failed
        }
        val deduped = SpatialHubRosterPolicy.deduplicateAllowedRoutes(rawRoutes)
        if (deduped.size > SpatialHubRosterPolicy.MAX_ROUTES_PER_HUB) {
            return@synchronized SaveOutcome.TooManyRoutes
        }
        val item = SpatialHubRosterPolicy.itemFromStored(StoredHubEntry(hub = hub.copy(hubId = cleanId)))
            ?: return@synchronized SaveOutcome.Failed
        val enc = cipher.encrypt(hub.token, cleanId) ?: return@synchronized SaveOutcome.Failed
        val state = SpatialHubRosterState(items = listOf(item), activeHubId = cleanId).normalize()
        val activeItem = state.activeItem ?: return@synchronized SaveOutcome.Failed
        val activeCandidates = activeItem.routes.filterIndexed { index, _ -> index != activeItem.activeRouteIndex }
        val metaJson = SpatialHubRosterPolicy.encodeMetadata(state)
        val tokensJson = rosterJson.encodeToString(mapOf(cleanId to enc))
        val ok = storage.applyBatch(
            puts = mapOf(
                KEY_ROSTER_META_JSON to metaJson,
                KEY_ROSTER_TOKENS_ENC_JSON to tokensJson,
                KEY_HUB_ID to activeItem.hubId,
                KEY_ADDRESS to activeItem.activeRouteUrl,
                KEY_CANDIDATES to activeCandidates.joinToString("\n"),
                KEY_TOKEN_ENC to enc,
                KEY_FINGERPRINT to activeItem.fingerprint,
                KEY_SYSTEM_ORIGINS to activeItem.systemOrigins.toSet(),
                KEY_DEVICE_ID to activeItem.deviceId,
            ),
            removes = setOf(KEY_TOKEN_LEGACY),
            clearAll = true,
        )
        if (ok) SaveOutcome.Saved else SaveOutcome.Failed
    }

    /** Explicit full-roster wipe used for recovery from degraded storage. */
    fun clearRoster(context: Context): Boolean = synchronized(storageLock) {
        clearRoster(androidStorage(context))
    }

    internal fun clearRoster(storage: KeyValueStorage): Boolean = synchronized(storageLock) {
        storage.applyBatch(puts = emptyMap(), removes = emptySet(), clearAll = true)
    }

    private fun loadLegacyResult(
        storage: KeyValueStorage,
        cipher: TokenCipher,
        migrateLegacyPlaintext: Boolean,
    ): RosterLoadResult {
        val rawHubId = storage.getString(KEY_HUB_ID)?.trim()?.takeIf(String::isNotEmpty)
        val address = storage.getString(KEY_ADDRESS)
        val encrypted = storage.getString(KEY_TOKEN_ENC)
        if (rawHubId == null || address == null) {
            return if (!encrypted.isNullOrBlank()) {
                RosterLoadResult.Degraded(StoredHubRoster(), setOf(rawHubId ?: "*"), intendedActiveHubId = rawHubId)
            } else {
                RosterLoadResult.Absent
            }
        }
        val fingerprint = storage.getString(KEY_FINGERPRINT)
        val deviceId = storage.getString(KEY_DEVICE_ID)
        val candidates = storage.getString(KEY_CANDIDATES)
            ?.lineSequence()
            ?.map(String::trim)
            ?.filter(String::isNotEmpty)
            ?.toList()
            .orEmpty()
        val systemOrigins = storage.getStringSet(KEY_SYSTEM_ORIGINS)
            ?.filter(String::isNotBlank)
            ?.toSet()
            .orEmpty()

        if (!encrypted.isNullOrBlank()) {
            val token = cipher.decrypt(encrypted, rawHubId)
            if (token.isNullOrBlank()) {
                return RosterLoadResult.Degraded(StoredHubRoster(), setOf(rawHubId), intendedActiveHubId = rawHubId)
            }
            val legacy = StoredHub(rawHubId, address, token, fingerprint, deviceId, candidates, systemOrigins)
            return RosterLoadResult.Complete(
                StoredHubRoster(entries = listOf(StoredHubEntry(hub = legacy)), activeHubId = rawHubId),
            )
        }

        // One-time migration from any legacy plaintext token saved before KeyStore encryption.
        val legacy = storage.getString(KEY_TOKEN_LEGACY) ?: return RosterLoadResult.Absent
        val migrated = StoredHub(rawHubId, address, legacy, fingerprint, deviceId, candidates, systemOrigins)
        if (!migrateLegacyPlaintext) {
            // Defer mutation until the enclosing roster operation validates capacity and commits atomically.
            return RosterLoadResult.Complete(
                StoredHubRoster(entries = listOf(StoredHubEntry(hub = migrated)), activeHubId = rawHubId),
            )
        }
        val enc = cipher.encrypt(legacy, rawHubId)
        if (enc == null) {
            val scrubbed = storage.applyBatch(puts = emptyMap(), removes = setOf(KEY_TOKEN_LEGACY))
            return if (scrubbed) {
                RosterLoadResult.Absent
            } else {
                RosterLoadResult.Degraded(StoredHubRoster(), setOf(rawHubId), intendedActiveHubId = rawHubId)
            }
        }
        val persisted = storage.applyBatch(
            puts = mapOf(KEY_TOKEN_ENC to enc),
            removes = setOf(KEY_TOKEN_LEGACY),
        )
        if (!persisted) {
            return RosterLoadResult.Degraded(StoredHubRoster(), setOf(rawHubId), intendedActiveHubId = rawHubId)
        }
        return RosterLoadResult.Complete(
            StoredHubRoster(entries = listOf(StoredHubEntry(hub = migrated)), activeHubId = rawHubId),
        )
    }

    /** Backward-compatible 1-arg encryption used by `SpaceProTunnelStore` (without hub-roster AAD). */
    internal fun encryptToken(plaintext: String): String? = runCatching {
        val key = getOrCreateSecretKey() ?: return null
        encryptWithKey(plaintext, key, aad = null)
    }.getOrNull()

    /** Backward-compatible 1-arg decryption used by `SpaceProTunnelStore` (without hub-roster AAD). */
    internal fun decryptToken(encoded: String): String? = runCatching {
        val key = getExistingSecretKey() ?: return null
        decryptWithKey(encoded, key, aad = null)
    }.getOrNull()

    internal fun encryptToken(plaintext: String, hubId: String): String? = runCatching {
        val key = getOrCreateSecretKey() ?: return null
        val blob = encryptWithKey(plaintext, key, aad = hubAad(hubId)) ?: return null
        "$V2_AAD_PREFIX$blob"
    }.getOrNull()

    internal fun decryptV2Token(encoded: String, hubId: String): String? = runCatching {
        if (!encoded.startsWith(V2_AAD_PREFIX)) return null
        val key = getExistingSecretKey() ?: return null
        decryptWithKey(encoded.removePrefix(V2_AAD_PREFIX), key, aad = hubAad(hubId))
    }.getOrNull()

    internal fun decryptToken(encoded: String, hubId: String): String? = runCatching {
        val key = getExistingSecretKey() ?: return null
        if (encoded.startsWith(V2_AAD_PREFIX)) {
            decryptWithKey(encoded.removePrefix(V2_AAD_PREFIX), key, aad = hubAad(hubId))
        } else {
            // Backward-compatible read for pre-v2 legacy single-hub ciphertexts without AAD; next save upgrades to v2.
            decryptWithKey(encoded, key, aad = null)
        }
    }.getOrNull()

    internal fun encryptWithKey(plaintext: String, key: SecretKey, aad: ByteArray? = null): String? = runCatching {
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, key)
        if (aad != null) cipher.updateAAD(aad)
        val iv = cipher.iv
        val ciphertext = cipher.doFinal(plaintext.toByteArray(StandardCharsets.UTF_8))
        val combined = ByteArray(iv.size + ciphertext.size)
        System.arraycopy(iv, 0, combined, 0, iv.size)
        System.arraycopy(ciphertext, 0, combined, iv.size, ciphertext.size)
        Base64.getEncoder().encodeToString(combined)
    }.getOrNull()

    internal fun decryptWithKey(encoded: String, key: SecretKey, aad: ByteArray? = null): String? = runCatching {
        val combined = Base64.getDecoder().decode(encoded)
        if (combined.size <= IV_BYTES) return null
        val iv = combined.copyOfRange(0, IV_BYTES)
        val ciphertext = combined.copyOfRange(IV_BYTES, combined.size)
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.DECRYPT_MODE, key, GCMParameterSpec(GCM_TAG_BITS, iv))
        if (aad != null) cipher.updateAAD(aad)
        String(cipher.doFinal(ciphertext), StandardCharsets.UTF_8)
    }.getOrNull()

    private fun getExistingSecretKey(): SecretKey? {
        val ks = KeyStore.getInstance(KEYSTORE_PROVIDER).apply { load(null) }
        return ks.getKey(KEY_ALIAS, null) as? SecretKey
    }

    private fun getOrCreateSecretKey(): SecretKey? {
        getExistingSecretKey()?.let { return it }
        val generator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE_PROVIDER)
        val spec = KeyGenParameterSpec.Builder(
            KEY_ALIAS,
            KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT,
        )
            .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
            .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
            .setKeySize(256)
            .build()
        generator.init(spec)
        return generator.generateKey()
    }
}
