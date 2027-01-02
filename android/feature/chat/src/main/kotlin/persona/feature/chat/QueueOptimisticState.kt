package persona.feature.chat

import persona.core.contracts.SessionKey

/**
 * Snapshot key for an optimistic queue hold (aligned with Web QueuePanel #17643 / #17656).
 *
 * Keying by [sessionKey], [own] count, and [queued] contents ensures switching sessions, receiving
 * a hub update, or having [own] shrink (for example via `queuedRelayed` increasing or agent
 * consumption) immediately releases any stale hold without flicker or out-of-bounds indexing. [revision] is the
 * node's name for the queue: another message can read the same as the one just sent.
 */
internal data class QueueSnapshotKey(
    val sessionKey: SessionKey,
    val own: Int,
    val queued: List<String>,
    val revision: String = "",
)

/** One optimistic projection of the user's own queued indices while a mutation settles. */
internal data class QueueOptimisticHold(
    val id: Long,
    val key: QueueSnapshotKey,
    val order: List<Int>,
)

/** How long an accepted queue mutation holds its optimistic view while waiting for the hub push. */
internal const val QUEUE_HOLD_MS = 4_000L

/**
 * Pure state helper for 0ms optimistic queue row hiding/reordering, failure rollback, and
 * `session.key` + `own`-count-keyed safe release.
 */
internal data class QueueOptimisticState(
    val hold: QueueOptimisticHold? = null,
    private val nextId: Long = 1L,
) {
    /** Begins an optimistic hold for [key] showing [order], filtering any out-of-bounds indices. */
    fun begin(key: QueueSnapshotKey, order: List<Int>): Pair<QueueOptimisticState, Long> {
        val safeOrder = order.filter { it in 0 until key.own }
        val id = nextId
        return copy(hold = QueueOptimisticHold(id = id, key = key, order = safeOrder), nextId = id + 1L) to id
    }

    /** Releases the active hold only when its id matches [id] (rollback or settle timeout). */
    fun release(id: Long): QueueOptimisticState =
        if (hold?.id == id) copy(hold = null) else this

    /** Drops any hold that no longer matches [current]. */
    fun reconcile(current: QueueSnapshotKey): QueueOptimisticState =
        if (hold != null && !isActiveFor(current)) copy(hold = null) else this

    /** True when the active hold matches [current] and every held index is valid for `current.own`. */
    fun isActiveFor(current: QueueSnapshotKey): Boolean {
        val h = hold ?: return false
        return h.key == current && h.order.all { it in 0 until current.own }
    }

    /** Returns the own-row indices to render for [current], guaranteed within `0 until current.own`. */
    fun visibleOwnIndices(current: QueueSnapshotKey): List<Int> {
        val h = hold
        return if (h != null && h.key == current && h.order.all { it in 0 until current.own }) {
            h.order
        } else {
            (0 until current.own).toList()
        }
    }
}

/**
 * Own-row indices that remain visible optimistically when pressing Send Now: runtime sessions
 * send only the head item (`1 until own`), while terminal/assistant sessions send all own rows.
 */
internal fun sendNowOptimisticOrder(own: Int, isRuntime: Boolean): List<Int> =
    if (isRuntime && own > 1) (1 until own).toList() else emptyList()
