package persona.core.hub

import persona.core.contracts.api.ConnectionState

/**
 * Optional, per-connection diagnostics. No request, URL, credentials, payload or exception crosses this boundary.
 * Stream names are opaque equality keys for the cursor, not log fields. Callbacks may only enqueue observations.
 */
interface ConnectionObserver : AutoCloseable {
    fun observe(now: Long, state: ConnectionState, decision: ConnectionDecision)
}

sealed interface ConnectionDecision {
    data class Dial(val socket: Long, val resume: Pair<String, Long>?) : ConnectionDecision
    data class Hello(
        val socket: Long, val stream: String?, val sequence: Long?, val requestedResume: Boolean,
        val resumed: Boolean, val cursor: Pair<String, Long>?, val sendsHello: Boolean,
    ) : ConnectionDecision
    enum class Kind { Broadcast, Private, Restart }
    data class Frame(val socket: Long, val kind: Kind, val sequence: Long?, val cursor: Pair<String, Long>?) : ConnectionDecision
    data class Synced(val socket: Long, val resume: Pair<String, Long>?) : ConnectionDecision
    data class Probe(val socket: Long, val timely: Boolean, val weak: Boolean) : ConnectionDecision
    data class Closing(val socket: Long, val code: Int) : ConnectionDecision
    /** A null delay is a terminal decision; zero means try the next route immediately. */
    data class Failure(
        val status: Int?, val delayMillis: Long?, val sample: Double?, val graceMillis: Long?, val retryAfter: Boolean,
    ) : ConnectionDecision
    data class Path(val available: Boolean) : ConnectionDecision
    data class Visibility(val foreground: Boolean, val hasSocket: Boolean) : ConnectionDecision
    data class Wake(val hasSocket: Boolean) : ConnectionDecision
    data object PhaseDeadline : ConnectionDecision
    data class Stop(val hasSocket: Boolean) : ConnectionDecision
}
