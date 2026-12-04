package persona.core.contracts.api

import persona.core.contracts.Hello
import persona.core.contracts.generated.CountsView
import persona.core.contracts.ServerEvent
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.serialization.json.JsonObject

enum class ConnectionState {
    Online, Connecting, Updating, WaitingForNetwork, NeedsLocalNetworkPermission, CertificateMismatch, Revoked,
}

/** Local authenticated socket identity, distinct even when two hellos have equal payloads. */
data class SocketHello(val generation: Long, val hello: Hello)

/**
 * A [SocketHello] generation of one selected connection, tagged with a stable [connectionId] that identifies the
 * selected hub/group in a multi-hub facade. Socket generations restart at 1 for each connection instance, so the
 * connection id is part of the identity for work that must run once per selected connection generation (#13402).
 */
data class ConnectionGeneration(val connectionId: String, val socket: SocketHello)
private val noCurrentHello = MutableStateFlow<SocketHello?>(null).asStateFlow()
private val noHelloGeneration = MutableStateFlow<ConnectionGeneration?>(null).asStateFlow()

interface HubConnection {
    val state: StateFlow<ConnectionState>

    /** Everything the hub pushes over the WebSocket, decoded. Hot: a late collector misses earlier events. */
    val events: SharedFlow<ServerEvent>

    /**
     * Whether the socket now open resumed the hub's broadcast stream (#1574): the hub replayed everything this client
     * missed while it was away, so what reacts to coming back Online need not refetch. False before a hello, and for
     * hubs that do not resume.
     */
    val resumed: Boolean get() = false

    /**
     * The hello the selected hub sent when this connection last opened (its build, protocol, the app build it needs),
     * kept for pages built after it went by on [events]. Null before any, and for connections that do not keep it.
     */
    val lastHello: Hello? get() = null

    /** Current identity-checked socket hello; null immediately on loss/reconnect, even during the UI's Online grace. */
    val currentHello: StateFlow<SocketHello?> get() = noCurrentHello

    /**
     * The selected connection's current identity-checked hello generation together with that connection's stable id.
     * It is null before the first hello and while a replacement socket is opening — including the reconnect grace in
     * which [state] keeps publishing [ConnectionState.Online] — and a multi-hub facade emits a new value when the
     * selected hub/group changes even if both selections are already Online. Callers that must act once per selected
     * connection generation (the per-extension notification-channel sync, #13402) key on this instead of an Online
     * edge on [state]. Connections that only expose [currentHello] keep the null default.
     */
    val helloGeneration: StateFlow<ConnectionGeneration?> get() = noHelloGeneration

    /**
     * Latest canonical counts views relayed before a subscriber attached to [events] (docs/protocol/counts.md),
     * keyed by manager id. Empty for connections that do not retain them or before any arrive.
     */
    val latestCountsViews: Map<String, CountsView> get() = emptyMap()

    fun reconnect()

    /**
     * Each open hub group's own state and recovery actions, for callers that must act per group (#5311): [reconnect]
     * restarts every group while [state] is only the selected one's. A single connection is its own only group.
     */
    val groupLinks: List<GroupLink> get() = listOf(GroupLink(state, ::reconnect))

    /** Sends one client message (subscribe, seen, register_phone…) over the open WebSocket; false when not connected. */
    fun send(message: JsonObject): Boolean
}

/**
 * One hub group as [HubConnection.groupLinks] shows it. [wake] validates an open socket with its bounded ping/pong
 * recovery; the two-argument constructor keeps a basic connection's wake equivalent to reconnecting it.
 */
class GroupLink(val state: StateFlow<ConnectionState>, val reconnect: () -> Unit, val wake: () -> Unit) {
    constructor(state: StateFlow<ConnectionState>, reconnect: () -> Unit) : this(state, reconnect, reconnect)
}
