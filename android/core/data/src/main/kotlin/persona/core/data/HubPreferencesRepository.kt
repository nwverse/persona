package persona.core.data

import java.util.concurrent.atomic.AtomicInteger
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionsListEvent
import persona.core.contracts.api.*
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.conflate
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.emitAll
import kotlinx.coroutines.flow.filter
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.merge
import kotlinx.coroutines.flow.takeWhile
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock

/** Hub is authoritative. Serialize whole-document writes; persist only acknowledged state. */
class HubPreferencesRepository(
    private val transport: HubPreferencesTransport,
    scope: CoroutineScope,
    private val snapshots: ListSnapshotStore? = null,
    private val sessionSpace: (String) -> String? = { null },
) : HubPreferences {
    private val current = MutableStateFlow(HubPreferencesSnapshot())
    override val preferences = current.asStateFlow()
    private val lock = Mutex()
    private var verified = false
    private val answered = MutableStateFlow(false)
    /** The mutes from the hub's first answer of this run on; null before, while [preferences] has those of an earlier run. */
    val mutesGiven: Flow<HubPreferenceSet?> = flow { emit(null); answered.first { it }; emitAll(current.map { it.mutes }) }
    private val restored = scope.async {
        snapshots.restore<HubPreferencesSnapshot>("preferences")?.let { current.value = it }
    }
    init { scope.launch { quietly { refresh() } } }

    override suspend fun refresh() = lock.withLock {
        restored.await()
        reconcile()
    }
    /**
     * Asks for the first answer of this run until there is one: on each connection, and after 1, 2, 4, ... hints of the hub's list,
     * so that one failed read does not leave this phone with an earlier run's mutes. A connection that is back at once stays online
     * all the while, and only its new hello says so.
     */
    internal suspend fun askUntilAnswered(connection: HubConnection) {
        val hints = AtomicInteger()
        val connected = combine(connection.state, connection.currentHello) { state, hello -> (state == ConnectionState.Online) to hello?.generation }.distinctUntilChanged()
        merge(connected.filter { (online, _) -> online }.map { hints.set(0); 0 },
            connection.events.filter { it is SessionsListEvent }.map { hints.incrementAndGet() })
            .filter { it and (it - 1) == 0 }.conflate().takeWhile { !answered.value }
            .collect { quietly { lock.withLock { restored.await(); if (!answered.value) reconcile() } } }
    }
    /** Publish an acknowledged external write without another network round trip. */
    suspend fun acceptAgentPreferences(pins: HubPreferenceSet? = null, mutes: HubPreferenceSet? = null) = lock.withLock {
        restored.await()
        current.value = current.value.copy(pins = pins ?: current.value.pins, mutes = mutes ?: current.value.mutes)
        snapshots.save("preferences", current.value)
        if (mutes != null) answered.value = true
    }
    private suspend fun reconcile() {
        val pins = transport.pins()
        val mutes = transport.mutes()
        val read = readSwitch()
        current.value = current.value.copy(pins = pins, mutes = mutes, read = read)
        verified = true
        answered.value = true
        snapshots.save("preferences", current.value)
    }
    override suspend fun togglePin(path: String, space: Boolean) = change(
        { it.copy(pins = it.pins.toggle(path, space)) }, { transport.putPins(it.pins) })
    override suspend fun toggleMute(path: String, space: Boolean) = change(
        { state ->
            val old = state.mutes
            val inherited = sessionSpace(path) in old.spaces
            val muted = path in old.sessions || path !in old.allowed && inherited
            val next = when {
                space -> old.toggle(path, true)
                muted -> old.copy(sessions = old.sessions - path,
                    allowed = if (inherited) old.allowed + path else old.allowed - path)
                else -> old.copy(sessions = (old.sessions + path).distinct(), allowed = old.allowed - path)
            }
            state.copy(mutes = next)
        }, { transport.putMutes(it.mutes) })
    /** Manual mark as read (#7356) as the hub says; what this phone knew when the hub cannot be read now. */
    private suspend fun readSwitch(): ReadSettingsState = try {
        transport.readSettings()?.let { ReadSettingsState(it.manual, it.canWrite, supported = true, known = true) }
            ?: ReadSettingsState(supported = false, known = true)
    } catch (cancelled: CancellationException) { throw cancelled }
    catch (_: Exception) { current.value.read }

    // the Agents list's Mark as read and Mark all as read, the capsule's buttons: the user's own, so it counts in manual mode
    override suspend fun markSeen(session: SessionKey, version: String) = change(
        { it.copy(seen = it.seen + (session.path to version)) }, { transport.markRead(session) })

    override suspend fun markLooked(session: SessionKey, version: String): Boolean {
        restored.await()
        // The switch as the hub says now (another device may have flipped it; this phone takes no read_settings push).
        // A look is rare (the capsule's shown reply), so the read is cheap; when it fails, the last answer decides.
        val read = readSwitch()
        lock.withLock { current.value = current.value.copy(read = read) }
        // Manual mark as read: a look is neither sent nor shown as read (the hub would ignore it anyway)
        if (read.manual) return false
        var recorded = true
        change({ it.copy(seen = it.seen + (session.path to version)) }, { recorded = transport.look(session) })
        if (recorded) return true
        // The switch was turned on elsewhere between the read above and this seen: the hub did not record it, so it is
        // not shown read here either, and the switch is on as far as this phone knows.
        lock.withLock {
            val now = current.value
            val seen = if (now.seen[session.path] == version) now.seen - session.path else now.seen
            current.value = now.copy(seen = seen, read = now.read.copy(manual = true))
            snapshots.save("preferences", current.value)
        }
        return false
    }

    override suspend fun setManualRead(on: Boolean) = lock.withLock {
        restored.await()
        val old = current.value
        current.value = old.copy(read = old.read.copy(manual = on))
        val answer = try { transport.putReadSettings(on) }
        catch (failure: Exception) {
            current.value = old
            throw failure
        }
        current.value = current.value.copy(read = ReadSettingsState(answer.manual, answer.canWrite, supported = true, known = true))
        snapshots.save("preferences", current.value)
    }

    private suspend fun change(update: (HubPreferencesSnapshot) -> HubPreferencesSnapshot,
        send: suspend (HubPreferencesSnapshot) -> Unit) = lock.withLock {
        restored.await()
        // Never overwrite remote preferences with an empty or stale cold-start document.
        if (!verified) reconcile()
        val old = current.value
        val optimistic = update(old)
        current.value = optimistic
        try { send(optimistic) }
        catch (failure: Exception) {
            current.value = old
            verified = false
            throw failure
        }
        snapshots.save("preferences", optimistic)
    }
    private fun HubPreferenceSet.toggle(path: String, space: Boolean): HubPreferenceSet {
        require(path.isNotBlank())
        fun List<String>.toggle() = if (path in this) filterNot { it == path } else this + path
        return if (space) copy(spaces = spaces.toggle()) else copy(sessions = sessions.toggle())
    }
}
