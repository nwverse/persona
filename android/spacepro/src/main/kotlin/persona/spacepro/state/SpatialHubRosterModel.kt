package persona.spacepro.state

import kotlinx.serialization.Serializable
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import persona.core.hub.endpointKey
import persona.spacepro.pairing.PairingInputParser
import persona.spacepro.remote.HubScreenPage
import java.net.URI
import java.nio.charset.StandardCharsets
import java.security.MessageDigest

/** Validation and mutation failure reasons for the multi-hub roster state machine. */
enum class HubRosterError {
    InvalidHubId,
    InvalidUrl,
    EmptyToken,
    HubNotFound,
    InvalidRouteIndex,
    DuplicateRoute,
    TooManyRoutes,
    CannotRemoveLastRoute,
}

/** Result of a pure multi-hub roster mutation. */
sealed interface HubRosterResult {
    data class Ok(val state: SpatialHubRosterState) : HubRosterResult
    data class Err(val error: HubRosterError) : HubRosterResult
}

/**
 * Non-secret UI projection of a saved hub entry.
 * Intentionally carries NO bearer token so UI layers and logs can never accidentally expose credentials.
 */
data class HubRosterItem(
    val hubId: String,
    val label: String,
    val routes: List<String>,
    val activeRouteIndex: Int,
    val fingerprint: String?,
    val deviceId: String?,
    val systemOrigins: Set<String> = emptySet(),
    val lastConnectedMs: Long = 0L,
) {
    val activeRouteUrl: String
        get() = routes.getOrElse(activeRouteIndex) { routes.first() }

    val displayEndpoint: String
        get() = SpatialHubRosterPolicy.displayRouteLabel(activeRouteUrl, routes)

    val effectiveLabel: String
        get() = label.ifBlank { displayEndpoint.ifBlank { hubId } }

    override fun toString(): String =
        "HubRosterItem(hubId=$hubId, label=$label, routes=${routes.size}, activeRouteIndex=$activeRouteIndex, deviceId=$deviceId)"
}

/** Pure immutable state of the multi-hub roster (metadata only; tokens stay encrypted in [SecureHubStore]). */
data class SpatialHubRosterState(
    val items: List<HubRosterItem> = emptyList(),
    val activeHubId: String? = null,
    val switchEpoch: Long = 0L,
) {
    val activeItem: HubRosterItem?
        get() = activeHubId?.let { id -> items.firstOrNull { it.hubId == id } }

    fun normalize(): SpatialHubRosterState {
        val seen = HashSet<String>(items.size)
        val cleaned = ArrayList<HubRosterItem>(items.size)
        for (raw in items) {
            val id = raw.hubId.trim()
            if (id.isEmpty() || !seen.add(id)) continue
            val selectedKey = raw.routes.getOrNull(raw.activeRouteIndex)
                ?.let(SpatialHubRosterPolicy::normalizeAllowedRoute)
                ?.let(SpatialHubRosterPolicy::routeDedupeKey)
            val normalizedRoutes = SpatialHubRosterPolicy.normalizeRoutes(raw.routes)
            if (normalizedRoutes.isEmpty()) continue
            val remappedIdx = if (selectedKey != null) {
                normalizedRoutes.indexOfFirst { SpatialHubRosterPolicy.routeDedupeKey(it) == selectedKey }
            } else {
                -1
            }
            val safeIdx = if (remappedIdx >= 0) remappedIdx else 0
            val safeLabel = SpatialHubRosterPolicy.sanitizeLabel(raw.label)
            val safeOrigins = raw.systemOrigins
                .mapNotNull { it.trim().takeIf(String::isNotEmpty) }
                .toSet()
            val safeFp = raw.fingerprint?.trim()?.takeIf(String::isNotEmpty)
            val safeDevice = raw.deviceId?.trim()?.takeIf(String::isNotEmpty)
            cleaned += raw.copy(
                hubId = id,
                label = safeLabel,
                routes = normalizedRoutes,
                activeRouteIndex = safeIdx,
                fingerprint = safeFp,
                deviceId = safeDevice,
                systemOrigins = safeOrigins,
                lastConnectedMs = raw.lastConnectedMs.coerceAtLeast(0L),
            )
        }
        val sorted = cleaned.sortedWith(
            compareByDescending<HubRosterItem> { it.lastConnectedMs }
                .thenBy { it.hubId },
        )
        val resolvedActive = when {
            sorted.isEmpty() -> null
            activeHubId != null && sorted.any { it.hubId == activeHubId } -> activeHubId
            else -> sorted.first().hubId
        }
        return copy(
            items = sorted,
            activeHubId = resolvedActive,
            switchEpoch = switchEpoch.coerceAtLeast(0L),
        )
    }
}

/**
 * Pure rules for URL validation, label sanitization, display formatting, and metadata JSON
 * serialization (zero bearer tokens ever enter metadata JSON).
 */
object SpatialHubRosterPolicy {
    const val MAX_LABEL_CHARS = 48
    const val MAX_ROUTES_PER_HUB = 8

    private val json = Json {
        ignoreUnknownKeys = true
        encodeDefaults = true
    }

    @Serializable
    internal data class WireRosterItem(
        val hubId: String,
        val label: String = "",
        val routes: List<String> = emptyList(),
        val activeRouteIndex: Int = 0,
        val fingerprint: String? = null,
        val deviceId: String? = null,
        val systemOrigins: List<String> = emptyList(),
        val lastConnectedMs: Long = 0L,
    )

    @Serializable
    internal data class WireRosterMetadata(
        val activeHubId: String? = null,
        val items: List<WireRosterItem> = emptyList(),
    )

    /** Accepts native persisted pairing routes (HTTPS including sub-paths, LAN HTTP, and loopback HTTP); rejects userinfo, query, and fragment. */
    fun normalizeAllowedRoute(rawUrl: String?): String? {
        val trimmed = rawUrl?.trim()?.trimEnd('/')?.takeIf(String::isNotEmpty) ?: return null
        val normalized = PairingInputParser.normalizeConnectionUrl(trimmed) ?: return null
        val uri = runCatching { URI(normalized) }.getOrNull() ?: return null
        if (!uri.rawUserInfo.isNullOrEmpty()) return null
        if (uri.rawQuery != null || uri.rawFragment != null) return null
        return normalized
    }

    /** Strict manual/WebView route validation (HTTPS or explicit loopback HTTP only, no non-loopback LAN HTTP). */
    fun normalizeManualRoute(rawUrl: String?): String? {
        val trimmed = rawUrl?.trim()?.trimEnd('/')?.takeIf(String::isNotEmpty) ?: return null
        if (!HubScreenPage.isAllowedHubUrl(trimmed)) return null
        val uri = runCatching { URI(trimmed) }.getOrNull() ?: return null
        if (!uri.rawUserInfo.isNullOrEmpty()) return null
        if (uri.rawQuery != null || uri.rawFragment != null) return null
        return trimmed
    }

    /** Deduplicates and validates routes WITHOUT truncating so callers can detect capacity overflow explicitly. */
    internal fun deduplicateAllowedRoutes(rawRoutes: List<String>): List<String> {
        val seenKeys = HashSet<String>(rawRoutes.size)
        val out = ArrayList<String>(rawRoutes.size)
        for (raw in rawRoutes) {
            val cleaned = normalizeAllowedRoute(raw) ?: continue
            val key = routeDedupeKey(cleaned)
            if (seenKeys.add(key)) {
                out += cleaned
            }
        }
        return out
    }

    /** Normalizes, validates, deduplicates (using canonical [endpointKey]), and caps a hub's route list. */
    fun normalizeRoutes(rawRoutes: List<String>): List<String> {
        val seenKeys = HashSet<String>(rawRoutes.size)
        val out = ArrayList<String>(rawRoutes.size.coerceAtMost(MAX_ROUTES_PER_HUB))
        for (raw in rawRoutes) {
            val cleaned = normalizeAllowedRoute(raw) ?: continue
            val key = routeDedupeKey(cleaned)
            if (seenKeys.add(key)) {
                out += cleaned
                if (out.size >= MAX_ROUTES_PER_HUB) break
            }
        }
        return out
    }

    fun routeDedupeKey(normalizedUrl: String): String = endpointKey(normalizedUrl)

    /**
     * Strips ISO control characters, Unicode line/paragraph separators, and isolated UTF-16
     * surrogates while keeping valid supplementary code points whole within [MAX_LABEL_CHARS].
     */
    fun sanitizeLabel(raw: String?): String {
        if (raw.isNullOrBlank()) return ""
        val buf = StringBuilder(raw.length.coerceAtMost(MAX_LABEL_CHARS))
        var i = 0
        while (i < raw.length && buf.length < MAX_LABEL_CHARS) {
            val ch = raw[i]
            if (Character.isHighSurrogate(ch)) {
                if (i + 1 < raw.length && Character.isLowSurrogate(raw[i + 1])) {
                    val cp = Character.toCodePoint(ch, raw[i + 1])
                    if (buf.length + 2 > MAX_LABEL_CHARS) break
                    buf.appendCodePoint(cp)
                    i += 2
                } else {
                    i++
                }
                continue
            }
            if (Character.isLowSurrogate(ch)) {
                i++
                continue
            }
            val invalid = Character.isISOControl(ch) || ch == '\u2028' || ch == '\u2029'
            if (!invalid) {
                buf.append(ch)
            }
            i++
        }
        return buf.toString().trim()
    }

    /** Extracts a concise non-secret `host:port` (or full scheme/path when colliding inside [allRoutes]). */
    fun displayHostPort(url: String): String =
        HubScreenPage.originKey(url) ?: url.trim().removePrefix("https://").removePrefix("http://")

    fun displayRouteLabel(url: String, allRoutes: List<String>): String {
        val origin = HubScreenPage.originKey(url)
        if (origin == null) return url.trim().removePrefix("https://").removePrefix("http://")
        val collides = allRoutes.count { HubScreenPage.originKey(it) == origin } > 1
        return if (collides) endpointKey(url) else origin
    }

    fun itemFromStored(entry: SecureHubStore.StoredHubEntry): HubRosterItem? {
        val id = entry.hub.hubId.trim().takeIf(String::isNotEmpty) ?: return null
        val rawRoutes = listOf(entry.hub.address) + entry.hub.candidates
        val selectedKey = rawRoutes.getOrNull(entry.activeRouteIndex)
            ?.let(::normalizeAllowedRoute)
            ?.let(::routeDedupeKey)
        val routes = deduplicateAllowedRoutes(rawRoutes)
        if (routes.isEmpty() || routes.size > MAX_ROUTES_PER_HUB) return null
        val remappedIdx = if (selectedKey != null) {
            routes.indexOfFirst { routeDedupeKey(it) == selectedKey }
        } else {
            -1
        }
        val safeIndex = if (remappedIdx >= 0) remappedIdx else 0
        return HubRosterItem(
            hubId = id,
            label = sanitizeLabel(entry.label),
            routes = routes,
            activeRouteIndex = safeIndex,
            fingerprint = entry.hub.fingerprint?.trim()?.takeIf(String::isNotEmpty),
            deviceId = entry.hub.deviceId?.trim()?.takeIf(String::isNotEmpty),
            systemOrigins = entry.hub.systemOrigins.mapNotNull { it.trim().takeIf(String::isNotEmpty) }.toSet(),
            lastConnectedMs = entry.lastConnectedMs.coerceAtLeast(0L),
        )
    }

    fun encodeMetadata(state: SpatialHubRosterState): String {
        val normalized = state.normalize()
        val wire = WireRosterMetadata(
            activeHubId = normalized.activeHubId,
            items = normalized.items.map { item ->
                WireRosterItem(
                    hubId = item.hubId,
                    label = item.label,
                    routes = item.routes,
                    activeRouteIndex = item.activeRouteIndex,
                    fingerprint = item.fingerprint,
                    deviceId = item.deviceId,
                    systemOrigins = item.systemOrigins.sorted(),
                    lastConnectedMs = item.lastConnectedMs,
                )
            },
        )
        return json.encodeToString(wire)
    }

    internal fun decodeMetadataRaw(raw: String?): WireRosterMetadata? {
        if (raw.isNullOrBlank()) return null
        return runCatching { json.decodeFromString<WireRosterMetadata>(raw) }.getOrNull()
    }

    fun decodeMetadata(raw: String?): SpatialHubRosterState {
        val parsed = decodeMetadataRaw(raw) ?: return SpatialHubRosterState()
        return SpatialHubRosterState(
            activeHubId = parsed.activeHubId,
            items = parsed.items.map { wire ->
                HubRosterItem(
                    hubId = wire.hubId,
                    label = wire.label,
                    routes = wire.routes,
                    activeRouteIndex = wire.activeRouteIndex,
                    fingerprint = wire.fingerprint,
                    deviceId = wire.deviceId,
                    systemOrigins = wire.systemOrigins.toSet(),
                    lastConnectedMs = wire.lastConnectedMs,
                )
            },
        ).normalize()
    }
}

/** Pure reducer guaranteeing every multi-hub roster invariant across CRUD and route mutations. */
object SpatialHubRosterReducer {
    fun upsert(
        state: SpatialHubRosterState,
        hubId: String,
        primaryUrl: String,
        token: String,
        label: String = "",
        candidates: List<String> = emptyList(),
        fingerprint: String? = null,
        deviceId: String? = null,
        systemOrigins: Set<String> = emptySet(),
        lastConnectedMs: Long = 0L,
        activate: Boolean = true,
        preferredActiveRouteUrl: String? = null,
    ): HubRosterResult {
        val cleanId = hubId.trim()
        if (cleanId.isEmpty()) return HubRosterResult.Err(HubRosterError.InvalidHubId)
        if (token.isBlank()) return HubRosterResult.Err(HubRosterError.EmptyToken)
        val incomingRoutes = SpatialHubRosterPolicy.deduplicateAllowedRoutes(listOf(primaryUrl) + candidates)
        if (incomingRoutes.isEmpty()) return HubRosterResult.Err(HubRosterError.InvalidUrl)

        val existing = state.items.firstOrNull { it.hubId == cleanId }
        val priorActiveHubId = state.activeHubId
        val priorActiveRouteKey = state.activeItem?.activeRouteUrl?.let(SpatialHubRosterPolicy::routeDedupeKey)

        // Preserve user-managed routes and selection when re-pairing an existing hub; fail closed on overflow.
        val mergedRoutes = if (existing != null) {
            SpatialHubRosterPolicy.deduplicateAllowedRoutes(existing.routes + incomingRoutes)
        } else {
            incomingRoutes
        }
        if (mergedRoutes.size > SpatialHubRosterPolicy.MAX_ROUTES_PER_HUB) {
            return HubRosterResult.Err(HubRosterError.TooManyRoutes)
        }
        val selectedKey = when {
            existing != null -> existing.activeRouteUrl
            preferredActiveRouteUrl != null -> SpatialHubRosterPolicy.normalizeAllowedRoute(preferredActiveRouteUrl)
            else -> null
        }?.let(SpatialHubRosterPolicy::routeDedupeKey)
        val nextRouteIndex = if (selectedKey != null) {
            mergedRoutes.indexOfFirst { SpatialHubRosterPolicy.routeDedupeKey(it) == selectedKey }.coerceAtLeast(0)
        } else {
            0
        }
        val sanitizedLabel = SpatialHubRosterPolicy.sanitizeLabel(label)
        // Fresh pairing trust/device metadata is authoritative (including explicit null/empty);
        // preserve only user-managed label, routes, selection, and lastConnectedMs.
        val nextItem = HubRosterItem(
            hubId = cleanId,
            label = sanitizedLabel.ifEmpty { existing?.label.orEmpty() },
            routes = mergedRoutes,
            activeRouteIndex = nextRouteIndex,
            fingerprint = fingerprint?.trim()?.takeIf(String::isNotEmpty),
            deviceId = deviceId?.trim()?.takeIf(String::isNotEmpty),
            systemOrigins = systemOrigins.mapNotNull { it.trim().takeIf(String::isNotEmpty) }.toSet(),
            lastConnectedMs = maxOf(lastConnectedMs.coerceAtLeast(0L), existing?.lastConnectedMs ?: 0L),
        )
        val updatedItems = state.items.filterNot { it.hubId == cleanId } + nextItem
        val nextActive = when {
            activate -> cleanId
            state.activeHubId == null -> cleanId
            else -> state.activeHubId
        }
        val normalized = state.copy(items = updatedItems, activeHubId = nextActive).normalize()
        val nextActiveRouteKey = normalized.activeItem?.activeRouteUrl?.let(SpatialHubRosterPolicy::routeDedupeKey)
        val endpointChanged = normalized.activeHubId != priorActiveHubId || nextActiveRouteKey != priorActiveRouteKey
        return HubRosterResult.Ok(
            if (endpointChanged) normalized.copy(switchEpoch = state.switchEpoch + 1L)
            else normalized,
        )
    }

    fun remove(state: SpatialHubRosterState, hubId: String): HubRosterResult {
        val cleanId = hubId.trim()
        if (state.items.none { it.hubId == cleanId }) {
            return HubRosterResult.Err(HubRosterError.HubNotFound)
        }
        val remaining = state.items.filterNot { it.hubId == cleanId }
        val removingActive = state.activeHubId == cleanId
        val next = state.copy(
            items = remaining,
            activeHubId = if (removingActive) remaining.firstOrNull()?.hubId else state.activeHubId,
            switchEpoch = if (removingActive) state.switchEpoch + 1L else state.switchEpoch,
        ).normalize()
        return HubRosterResult.Ok(next)
    }

    fun switchActive(state: SpatialHubRosterState, hubId: String): HubRosterResult {
        val cleanId = hubId.trim()
        if (state.items.none { it.hubId == cleanId }) {
            return HubRosterResult.Err(HubRosterError.HubNotFound)
        }
        if (state.activeHubId == cleanId) return HubRosterResult.Ok(state.normalize())
        return HubRosterResult.Ok(
            state.copy(
                activeHubId = cleanId,
                switchEpoch = state.switchEpoch + 1L,
            ).normalize(),
        )
    }

    fun rename(state: SpatialHubRosterState, hubId: String, rawLabel: String): HubRosterResult {
        val cleanId = hubId.trim()
        if (state.items.none { it.hubId == cleanId }) {
            return HubRosterResult.Err(HubRosterError.HubNotFound)
        }
        val safeLabel = SpatialHubRosterPolicy.sanitizeLabel(rawLabel)
        val updated = state.items.map { item ->
            if (item.hubId == cleanId) item.copy(label = safeLabel) else item
        }
        return HubRosterResult.Ok(state.copy(items = updated).normalize())
    }

    fun addRoute(state: SpatialHubRosterState, hubId: String, rawUrl: String): HubRosterResult {
        val cleanId = hubId.trim()
        val target = state.items.firstOrNull { it.hubId == cleanId }
            ?: return HubRosterResult.Err(HubRosterError.HubNotFound)
        val normalizedUrl = SpatialHubRosterPolicy.normalizeAllowedRoute(rawUrl)
            ?: return HubRosterResult.Err(HubRosterError.InvalidUrl)
        val newKey = SpatialHubRosterPolicy.routeDedupeKey(normalizedUrl)
        if (target.routes.any { SpatialHubRosterPolicy.routeDedupeKey(it) == newKey }) {
            return HubRosterResult.Err(HubRosterError.DuplicateRoute)
        }
        if (target.routes.size >= SpatialHubRosterPolicy.MAX_ROUTES_PER_HUB) {
            return HubRosterResult.Err(HubRosterError.TooManyRoutes)
        }
        val nextRoutes = target.routes + normalizedUrl
        val updated = state.items.map { item ->
            if (item.hubId == cleanId) item.copy(routes = nextRoutes) else item
        }
        return HubRosterResult.Ok(state.copy(items = updated).normalize())
    }

    fun removeRoute(state: SpatialHubRosterState, hubId: String, routeUrl: String): HubRosterResult {
        val cleanId = hubId.trim()
        val target = state.items.firstOrNull { it.hubId == cleanId }
            ?: return HubRosterResult.Err(HubRosterError.HubNotFound)
        if (target.routes.size <= 1) {
            return HubRosterResult.Err(HubRosterError.CannotRemoveLastRoute)
        }
        val normalizedUrl = SpatialHubRosterPolicy.normalizeAllowedRoute(routeUrl)
            ?: return HubRosterResult.Err(HubRosterError.InvalidUrl)
        val dropKey = SpatialHubRosterPolicy.routeDedupeKey(normalizedUrl)
        val dropIdx = target.routes.indexOfFirst { SpatialHubRosterPolicy.routeDedupeKey(it) == dropKey }
        if (dropIdx < 0) {
            return HubRosterResult.Err(HubRosterError.InvalidRouteIndex)
        }
        val nextRoutes = target.routes.filterIndexed { index, _ -> index != dropIdx }
        val nextActiveIdx = when {
            dropIdx < target.activeRouteIndex -> target.activeRouteIndex - 1
            dropIdx == target.activeRouteIndex -> 0
            else -> target.activeRouteIndex
        }.coerceIn(0, nextRoutes.lastIndex)
        val activeRouteChanged = cleanId == state.activeHubId && dropIdx == target.activeRouteIndex
        val updated = state.items.map { item ->
            if (item.hubId == cleanId) item.copy(routes = nextRoutes, activeRouteIndex = nextActiveIdx) else item
        }
        return HubRosterResult.Ok(
            state.copy(
                items = updated,
                switchEpoch = if (activeRouteChanged) state.switchEpoch + 1L else state.switchEpoch,
            ).normalize(),
        )
    }

    fun selectRoute(state: SpatialHubRosterState, hubId: String, routeIndex: Int): HubRosterResult {
        val cleanId = hubId.trim()
        val target = state.items.firstOrNull { it.hubId == cleanId }
            ?: return HubRosterResult.Err(HubRosterError.HubNotFound)
        if (routeIndex !in target.routes.indices) {
            return HubRosterResult.Err(HubRosterError.InvalidRouteIndex)
        }
        if (routeIndex == target.activeRouteIndex) {
            return HubRosterResult.Ok(state.normalize())
        }
        val updated = state.items.map { item ->
            if (item.hubId == cleanId) item.copy(activeRouteIndex = routeIndex) else item
        }
        val activeChanged = cleanId == state.activeHubId
        return HubRosterResult.Ok(
            state.copy(
                items = updated,
                switchEpoch = if (activeChanged) state.switchEpoch + 1L else state.switchEpoch,
            ).normalize(),
        )
    }
}

/**
 * Coalesces rapid repeated disconnects so an in-flight persisted removal target cannot be
 * invalidated by an extra generation bump or Demo transition, while live reconnects invalidate
 * stale queued removals.
 */
internal class DisconnectPersistenceCoalescer {
    data class Ticket(val hubId: String?, val epoch: Long, val probeGeneration: Long)

    private var nextEpoch: Long = 0L
    private val ticketsByHubId = LinkedHashMap<String, Ticket>()
    private var nullTargetTicket: Ticket? = null

    fun beginOrCoalesce(
        activeHubId: String?,
        isUnpaired: Boolean,
        nextGeneration: () -> Long,
    ): Ticket? {
        val targetId = activeHubId?.trim()?.takeIf(String::isNotEmpty)
        if (targetId == null && isUnpaired && ticketsByHubId.isNotEmpty()) {
            return null
        }
        if (targetId != null) {
            val gen = nextGeneration()
            val ticket = Ticket(hubId = targetId, epoch = ++nextEpoch, probeGeneration = gen)
            ticketsByHubId[targetId] = ticket
            return ticket
        }
        if (nullTargetTicket != null) return null
        val gen = nextGeneration()
        val ticket = Ticket(hubId = null, epoch = ++nextEpoch, probeGeneration = gen)
        nullTargetTicket = ticket
        return ticket
    }

    fun shouldExecute(ticket: Ticket): Boolean =
        if (ticket.hubId != null) {
            ticketsByHubId[ticket.hubId] == ticket
        } else {
            nullTargetTicket == ticket
        }

    fun finish(ticket: Ticket) {
        if (ticket.hubId != null) {
            if (ticketsByHubId[ticket.hubId] == ticket) {
                ticketsByHubId.remove(ticket.hubId)
            }
        } else if (nullTargetTicket == ticket) {
            nullTargetTicket = null
        }
    }

    fun invalidateForLiveReconnect(reconnectingHubId: String?) {
        val reconnecting = reconnectingHubId?.trim()?.takeIf(String::isNotEmpty)
        if (reconnecting != null) {
            ticketsByHubId.remove(reconnecting)
        }
        nullTargetTicket = null
    }
}

/**
 * Coordinates pairing request ordering and retained post-handshake credentials across
 * recoverable persistence failures, retries, and explicit dismissals.
 */
internal class PairingRecoveryGate {
    data class PendingCredential(
        val hub: SecureHubStore.StoredHub,
        val url: String,
        val requestKey: String,
        val isAutoPair: Boolean,
        val resetsRoster: Boolean,
    ) {
        override fun toString(): String =
            "PendingCredential(url=$url, requestKey=<redacted>, isAutoPair=$isAutoPair, resetsRoster=$resetsRoster)"
    }

    sealed interface CommitDecision {
        data object Ignored : CommitDecision
        data class RequireResetConfirmation(val credential: PendingCredential) : CommitDecision
        data object TooManyRoutes : CommitDecision
        data class Persisted(val credential: PendingCredential) : CommitDecision
        data class Failed(val credential: PendingCredential) : CommitDecision
    }

    companion object {
        /** Requires a non-null, current prompt epoch AND explicit reset confirmation flag. */
        fun isResetAuthorized(
            expectedPromptEpoch: Long?,
            currentPromptEpoch: Long,
            expectedDestructiveReset: Boolean,
        ): Boolean = expectedPromptEpoch != null && expectedPromptEpoch == currentPromptEpoch && expectedDestructiveReset

        /** Computes a redacted SHA-256 digest binding endpoint, code, hubId, fingerprint, alternates, and systemOrigins. */
        fun computeRequestKey(
            url: String,
            token: String,
            hubId: String?,
            fingerprint: String?,
            alternates: List<String>,
            systemOrigins: Set<String>,
        ): String {
            val md = MessageDigest.getInstance("SHA-256")
            fun feed(value: String) {
                val bytes = value.toByteArray(StandardCharsets.UTF_8)
                md.update(bytes.size.toString().toByteArray(StandardCharsets.UTF_8))
                md.update(':'.code.toByte())
                md.update(bytes)
                md.update('\n'.code.toByte())
            }
            feed(url.trim().trimEnd('/'))
            feed(token)
            feed(hubId?.trim().orEmpty())
            feed(fingerprint?.trim().orEmpty())
            feed(alternates.joinToString("\u0000") { it.trim().trimEnd('/') })
            feed(systemOrigins.map(String::trim).sorted().joinToString("\u0000"))
            return md.digest().joinToString("") { "%02x".format(it) }
        }
    }

    private var requestSeq: Long = 0L
    private var retained: PendingCredential? = null

    fun nextRequestSeq(): Long = ++requestSeq

    fun beginScan(requestKey: String): Pair<Long, PendingCredential?> {
        val seq = ++requestSeq
        return seq to matchingRetained(requestKey)
    }

    fun isCurrentRequest(seq: Long): Boolean = seq == requestSeq

    fun retain(credential: PendingCredential) {
        retained = credential
    }

    fun currentRetained(): PendingCredential? = retained

    fun matchingRetained(requestKey: String): PendingCredential? =
        retained?.takeIf { it.requestKey == requestKey }

    fun canCommit(expected: PendingCredential): Boolean =
        retained === expected

    fun clearRetained() {
        retained = null
    }

    /**
     * Executes a retained persistence retry with strict identity, authorization, and live
     * degradation revalidation. Destructive resets NEVER run without [destructiveResetConfirmed].
     */
    fun commitRetained(
        expected: PendingCredential,
        destructiveResetConfirmed: Boolean,
        isStillCurrent: () -> Boolean,
        checkDegraded: () -> Boolean,
        saveOrdinary: (SecureHubStore.StoredHub) -> SecureHubStore.SaveOutcome,
        replaceDegraded: (SecureHubStore.StoredHub) -> SecureHubStore.SaveOutcome,
    ): CommitDecision {
        if (!canCommit(expected) || !isStillCurrent()) return CommitDecision.Ignored
        val degradedNow = checkDegraded()
        if (degradedNow && !destructiveResetConfirmed) {
            val updated = expected.copy(resetsRoster = true)
            retain(updated)
            return CommitDecision.RequireResetConfirmation(updated)
        }
        val outcome = if (degradedNow) {
            replaceDegraded(expected.hub)
        } else {
            saveOrdinary(expected.hub)
        }
        return when (outcome) {
            SecureHubStore.SaveOutcome.Saved -> {
                clearRetained()
                CommitDecision.Persisted(expected)
            }
            SecureHubStore.SaveOutcome.TooManyRoutes -> {
                clearRetained()
                CommitDecision.TooManyRoutes
            }
            SecureHubStore.SaveOutcome.Failed -> {
                val stillDegraded = checkDegraded()
                val updated = expected.copy(resetsRoster = stillDegraded)
                retain(updated)
                CommitDecision.Failed(updated)
            }
        }
    }
}
