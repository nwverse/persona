package persona.core.domain.tasks

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.SessionListExpired
import persona.core.contracts.api.TasksApi
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong

/**
 * Metadata for the visible conversation's bound agents, outside the filtered Agents window.
 *
 * A watch reads each agent exactly once. Each later `sessions_list` hint then makes one changes-only read since the
 * last revision ([TasksApi.sessionChanges]) and re-reads only the bound agents it names, plus any whose last read
 * failed. Before, every hint re-read every bound agent's complete row one at a time: with a few agents bound and agents
 * running elsewhere that was most of the app's requests, in the foreground and the background alike, and enough
 * allocation to exhaust the heap.
 *
 * An answer without a row settles nothing: the hub gives it for a session that is gone, and for one whose manager is away
 * or slow (docs/protocol/protocol.md, `session_id=`). Its revision vouches for the list, not for that answer, so no later
 * change need name the session. It is read again on a reconnect and on later hints, after 1, 2, 4, ... of them: a session
 * that is gone for good costs a handful of reads however long the app runs. [book] keeps what a row said of being hidden.
 */
internal class TaskAgentLookup(private val api: TasksApi, scope: CoroutineScope, private val book: AskerBook? = null) {
    private val rows = MutableStateFlow<Map<SessionKey, Session>>(emptyMap())
    val sessions = rows.asStateFlow()
    private val failed = MutableStateFlow<Map<SessionKey, Exception>>(emptyMap())
    val failures = failed.asStateFlow()
    /** The agents that were put away for good, as their archived rows say. They are over, and no row of [sessions]. */
    private val ended = MutableStateFlow<Set<SessionKey>>(emptySet())
    private val unread = MutableStateFlow<Set<SessionKey>>(emptySet())
    /**
     * The agents nothing says a word of: followed, and without a row, not even an archived one. A state of its own, as a first
     * answer without a row changes neither [sessions] nor [failures] and still says that the agent is not known to have stopped.
     */
    val unconfirmed = unread.asStateFlow()
    private val wanted = MutableStateFlow(emptySet<SessionKey>())
    private val invalidations = Channel<Unit>(Channel.CONFLATED)
    private val generation = AtomicLong()
    /** Those the hub gave no row of, and when each is read again. */
    private var missing = emptyMap<SessionKey, Missing>()
    private val reconnected = AtomicBoolean()
    /** The revision the rows are known to hold, for the watch it was read for; null: read every agent again. */
    private var checkpoint: Pair<Long, String>? = null

    /** Read again after [left] more hints, and then after twice as many. */
    private data class Missing(val after: Int = 1, val left: Int = after)

    init {
        scope.launch {
            for (ignored in invalidations) {
                val epoch = generation.get()
                val keys = wanted.value
                if (keys.isEmpty()) {
                    checkpoint = null
                    continue
                }
                var since = checkpoint?.takeIf { it.first == epoch }?.second
                val again = reconnected.getAndSet(false)
                val changes = try { api.sessionChanges(since) }
                catch (cancelled: CancellationException) { throw cancelled }
                catch (_: SessionListExpired) {
                    // The hub no longer keeps that revision (it restarted): read every agent from a new one.
                    since = null
                    baseline()
                }
                catch (_: Exception) {
                    // A changes read that failed is retried from the same revision on the next hint.
                    if (since != null) { if (again) reconnected.set(true); continue }
                    null
                }
                // Only bound agents the changes name, and those whose last read failed, until one succeeds (#6524:
                // watched metadata recovers on invalidations), or gave no row; an unchanged agent read before is not read again.
                val retry = failed.value.keys
                val touched = changes?.touched?.takeIf { since != null }
                val reread = if (touched != null) {
                    keys.filterTo(mutableSetOf()) { it in touched || it in retry || missing[it]?.let { gone -> again || gone.left <= 1 } == true }
                } else keys
                val next = if (reread == keys) mutableMapOf() else rows.value.filterKeysTo(mutableMapOf()) { it in keys }
                val errors = if (reread == keys) mutableMapOf() else failed.value.filterKeysTo(mutableMapOf()) { it in keys && it !in reread }
                val over = ended.value.filterTo(mutableSetOf()) { it in keys && it !in reread }
                val without = missing.filterKeys { it in keys && it !in reread }.mapValuesTo(mutableMapOf()) { (_, gone) -> gone.copy(left = gone.left - 1) }
                for (key in reread) {
                    next.remove(key)
                    val asked = book?.ask() ?: 0
                    try {
                        val row = api.knownAgent(key)?.takeIf { it.key == key }
                        if (row?.deleted == true) book?.forget(key) else if (row != null) book?.read(row, asked)
                        when {
                            // Named by the list or on a new connection it starts over, else it waits twice as long as before.
                            row == null -> without[key] = missing[key]?.takeIf { touched != null && !again && key !in touched }?.let { Missing(it.after * 2) } ?: Missing()
                            row.isArchivedAgent || row.deleted -> over += key
                            else -> next[key] = row
                        }
                    } catch (cancelled: CancellationException) {
                        throw cancelled
                    } catch (error: Exception) {
                        errors[key] = error
                        // A failed metadata read falls back to the durable binding, never to another launch.
                        // Do not retain an old working state when its live lookup failed.
                    }
                }
                if (generation.get() == epoch && wanted.value == keys) {
                    missing = without
                    ended.value = over
                    failed.value = errors
                    rows.value = next
                    unread.value = keys - next.keys - over
                    checkpoint = changes?.let { epoch to it.revision }
                }
            }
        }
    }

    fun watch(keys: Set<SessionKey>) {
        if (keys == wanted.value) return
        generation.incrementAndGet()
        wanted.value = keys.toSet()
        rows.value = rows.value.filterKeys { it in keys }
        failed.value = failed.value.filterKeys { it in keys }
        ended.value = ended.value.filterTo(mutableSetOf()) { it in keys }
        unread.value = keys - rows.value.keys - ended.value
        refresh()
    }

    /** The hub's list changed, or [connected] says that the connection is back: what gave no row before may have one now. */
    fun refresh(connected: Boolean = false) {
        if (connected) reconnected.set(true)
        invalidations.trySend(Unit)
    }

    private suspend fun baseline() = try { api.sessionChanges(null) }
    catch (cancelled: CancellationException) { throw cancelled }
    catch (_: Exception) { null }

    private inline fun <V> Map<SessionKey, V>.filterKeysTo(
        destination: MutableMap<SessionKey, V>,
        predicate: (SessionKey) -> Boolean,
    ): MutableMap<SessionKey, V> = filterTo(destination) { predicate(it.key) }
}
