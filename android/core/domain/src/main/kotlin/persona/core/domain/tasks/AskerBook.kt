package persona.core.domain.tasks

import java.security.MessageDigest
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.serialization.Serializable
import persona.core.contracts.GroupKeys
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.domain.sort.AgentPreferences

/**
 * What the last row of a session says of whether a card it asked belongs in the main chat ([passedUpFrom]): whether it is
 * [hidden], and its [space] for a mute of that, as a digest: this is kept on the phone, and says nothing in words.
 * Not [current] is what an earlier run of the app knew: it still keeps a card out, but no longer lets one in.
 */
data class Asker(val hidden: Boolean, val space: String? = null, val current: Boolean = true) {
    /** Whether the owner keeps [key]'s cards to its own chat, by [mutes] as they are now. */
    fun silencedBy(key: SessionKey, mutes: AgentPreferences): Boolean {
        val prefix = "${key.machineId}/"
        val muted = space?.let { mine -> mutes.spaces.firstOrNull { it.startsWith(prefix) && digest(it.removePrefix(prefix)) == mine } }
        return hidden || mutes.mutes(key.path, muted)
    }

    companion object {
        fun of(row: Session) = Asker(row.hiddenByDirectory || row.sessionHidden, row.spaceName?.takeIf(String::isNotEmpty)?.let(::digest))

        private fun digest(space: String): String = MessageDigest.getInstance("SHA-256").digest(space.toByteArray())
            .joinToString("") { "%02x".format(it) }
    }
}

/** What outlives the app of an [Asker] that can keep a card out. */
@Serializable
data class KeptAsker(val machineId: String, val sessionId: String, val hidden: Boolean = false, val space: String? = null)

/** Where one pairing keeps them; erased with it. */
interface AskerCache {
    suspend fun read(): List<KeptAsker>?
    suspend fun write(askers: List<KeptAsker>)
}

/**
 * The [Asker]s of one hub, by its own ids. Only a row changes one: an answer without a row, a failed read and a hub that is
 * away do not say that a session may be shown now, so what is known of it stays. Rows are taken in the order they were asked
 * for ([ask]): one that was asked for before the last one taken is an older word, whenever it arrives.
 */
internal class AskerBook(private val cache: AskerCache?, scope: CoroutineScope) {
    private val lock = Any()
    private val askers = LinkedHashMap<SessionKey, Asker>()
    private val taken = HashMap<SessionKey, Long>()
    private var clock = 0L
    private var restored = cache == null
    private var kept: List<KeptAsker> = emptyList()
    private val saves = Channel<Unit>(Channel.CONFLATED)
    private val state = MutableStateFlow<Map<SessionKey, Asker>?>(emptyMap<SessionKey, Asker>().takeIf { restored })

    /** Null until what an earlier run kept has been read. */
    val known: StateFlow<Map<SessionKey, Asker>?> = state.asStateFlow()

    init {
        if (cache != null) scope.launch(start = CoroutineStart.UNDISPATCHED) {
            val before = try { cache.read() } catch (cancelled: CancellationException) { throw cancelled } catch (_: Exception) { null }
            synchronized(lock) {
                kept = before.orEmpty()
                val now = LinkedHashMap(askers)
                askers.clear()
                kept.associateTo(askers) { SessionKey(it.machineId, it.sessionId) to Asker(it.hidden, it.space, current = false) }
                for ((key, asker) in now) { askers.remove(key); askers[key] = asker }
                restored = true
                publish()
            }
            for (ignored in saves) {
                val next = synchronized(lock) { keep().takeIf { it.toSet() != kept.toSet() }?.also { kept = it } } ?: continue
                try { cache.write(next) } catch (cancelled: CancellationException) { throw cancelled } catch (_: Exception) { }
            }
        }
    }

    /** Taken before a row is asked for, and handed in with it. */
    fun ask(): Long = synchronized(lock) { ++clock }

    fun read(row: Session, asked: Long) = synchronized(lock) {
        val key = GroupKeys.rawKey(row.key)
        if ((taken[key] ?: 0) > asked) return
        taken[key] = asked
        askers.remove(key) // the one read last goes last: the oldest are the first to be forgotten
        askers[key] = Asker.of(row)
        while (askers.size > MAX) askers.keys.first().let { oldest -> askers -= oldest; taken -= oldest }
        publish()
    }

    /** The session was deleted for good; a row that is still on its way is of no use either. */
    fun forget(key: SessionKey): Unit = synchronized(lock) {
        if (askers.remove(key) == null) return
        taken[key] = ++clock
        publish()
    }

    private fun keep() = askers.filterValues { it.hidden || it.space != null }
        .map { (key, asker) -> KeptAsker(key.machineId, key.sessionId, asker.hidden, asker.space) }

    private fun publish() {
        if (!restored) return
        state.value = LinkedHashMap(askers)
        saves.trySend(Unit)
    }

    private companion object {
        const val MAX = 200
    }
}
