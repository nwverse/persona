package persona.platform.phonetools.control

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/**
 * Process-wide state bus linking remote phone control Mode B (main-display fullscreen handover)
 * with the Digital Assistant floating overlay (`PersonaVoiceInteractionSession` and `AssistActivity`).
 *
 * Guarantees:
 * - Mode A (`HandoverPhase.INLINE`) NEVER acquires a hold, keeping the assistant overlay intact
 *   underneath [TaskStatusOverlay].
 * - Mode B (`HandoverPhase.FULLSCREEN`) acquires an idempotent keyed hold so the assistant overlay
 *   temporarily hides without destroying its session, conversation context, or draft text.
 * - Releasing all holds (on handback, cancel, emergency stop, terminal task status, reset, or
 *   error cleanup) immediately restores the assistant overlay in place.
 */
object AssistOverlayHandoverBus {
    private val lock = Any()
    private val activeHolders = LinkedHashSet<String>()
    private val _suspendedForFullscreen = MutableStateFlow(false)

    /** Emits `true` while at least one Mode B fullscreen handover requires the assistant overlay to yield. */
    val suspendedForFullscreen: StateFlow<Boolean> = _suspendedForFullscreen.asStateFlow()

    val isSuspended: Boolean
        get() = _suspendedForFullscreen.value

    fun suspendForFullscreen(ownerKey: String) {
        val key = ownerKey.ifBlank { DEFAULT_OWNER_KEY }
        synchronized(lock) {
            val _ = activeHolders.add(key)
            _suspendedForFullscreen.value = true
        }
    }

    fun releaseFullscreen(ownerKey: String) {
        val key = ownerKey.ifBlank { DEFAULT_OWNER_KEY }
        synchronized(lock) {
            val _ = activeHolders.remove(key)
            _suspendedForFullscreen.value = activeHolders.isNotEmpty()
        }
    }

    fun clearAll() {
        synchronized(lock) {
            activeHolders.clear()
            _suspendedForFullscreen.value = false
        }
    }

    internal fun activeHolderCount(): Int = synchronized(lock) { activeHolders.size }

    private const val DEFAULT_OWNER_KEY = "default"
}
