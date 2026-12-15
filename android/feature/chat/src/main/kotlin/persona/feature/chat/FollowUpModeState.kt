package persona.feature.chat

import android.content.res.Resources
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalResources
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.ConnectionState
import persona.core.designsystem.operationFeedback
import persona.core.designsystem.resolve

/** UI model for the quiet busy-turn Queue / Steer toggle in [ChatComposer]. */
@Stable
data class ComposerFollowUpMode(
    val steer: Boolean,
    val busy: Boolean = false,
    val onToggle: () -> Unit,
)

/**
 * Process-local last-known `interject_background` preference scoped per [AssistantManagement] instance
 * and manager so opening a busy chat avoids flashing an outdated state before `GET /api/v1/assistant`
 * completes, while never leaking across pairings or test fixtures.
 * `null` means the hub omitted `interject_background` (older hub).
 */
internal object FollowUpPreferenceCache {
    private val byApi = java.util.WeakHashMap<AssistantManagement, HashMap<String, Boolean?>>()

    @Synchronized fun get(api: AssistantManagement, managerKey: String): Pair<Boolean, Boolean?> {
        val map = byApi[api] ?: return false to null
        return (managerKey in map) to map[managerKey]
    }

    @Synchronized fun put(api: AssistantManagement, managerKey: String, value: Boolean?) {
        byApi.getOrPut(api) { HashMap() }[managerKey] = value
    }

    @Synchronized fun clear() {
        byApi.clear()
    }
}

/**
 * Owns reading and optimistically toggling the unified `interject_background` preference on
 * `GET/PUT /api/v1/assistant` for both Assistant and coding Agent chats (#32511).
 */
@Stable
internal class FollowUpModeState(
    private val managerKey: String,
    private val api: AssistantManagement?,
    private val scope: CoroutineScope,
    private val resources: Resources,
    private val onNotice: () -> ((String) -> Unit),
    initialAvailable: Boolean,
    initialSteer: Boolean,
) {
    var available by mutableStateOf(initialAvailable)
        private set
    var steer by mutableStateOf(initialSteer)
        private set
    var saving by mutableStateOf(false)
        private set
    private var expectedManager: String? = managerKey.takeIf(String::isNotBlank)

    fun applyConfig(manager: String?, interjectBackground: Boolean?) {
        if (saving) return
        if (manager != null && expectedManager != null && manager != expectedManager) return
        if (manager != null && expectedManager == null) expectedManager = manager
        if (interjectBackground == null) {
            available = false
            steer = false
            api?.let { FollowUpPreferenceCache.put(it, managerKey, null) }
        } else {
            available = true
            steer = interjectBackground
            api?.let { FollowUpPreferenceCache.put(it, managerKey, interjectBackground) }
        }
    }

    fun toggle() {
        val service = api ?: return
        if (!available || saving) return
        val previous = steer
        val next = !previous
        saving = true
        steer = next
        scope.launch {
            try {
                val updated = service.updateConfig(AssistantConfigUpdate(interjectBackground = next))
                val managerMatches = expectedManager == null || updated.manager == null || updated.manager == expectedManager
                if (!managerMatches || updated.interjectBackground != next) {
                    steer = previous
                    onNotice().invoke(resources.getString(R.string.chat_composer_follow_up_toggle_unconfirmed))
                } else {
                    if (updated.manager != null && expectedManager == null) expectedManager = updated.manager
                    steer = next
                    FollowUpPreferenceCache.put(service, managerKey, next)
                }
            } catch (cancelled: CancellationException) {
                steer = previous
                throw cancelled
            } catch (error: Exception) {
                steer = previous
                val detail = operationFeedback(error).text.resolve(resources)
                onNotice().invoke(resources.getString(R.string.chat_composer_follow_up_toggle_failed, detail))
            } finally {
                saving = false
            }
        }
    }

    fun toComposerMode(): ComposerFollowUpMode = ComposerFollowUpMode(
        steer = steer,
        busy = saving,
        onToggle = ::toggle,
    )
}

@Composable
internal fun rememberFollowUpModeState(
    assistantManagement: AssistantManagement?,
    connection: ConnectionState?,
    managerId: String?,
    onNotice: (String) -> Unit,
): FollowUpModeState {
    val scope = rememberCoroutineScope()
    val resources = LocalResources.current
    val currentNotice = rememberUpdatedState(onNotice)
    val managerKey = managerId.orEmpty()
    val state = remember(assistantManagement, managerKey) {
        val (known, cached) = if (assistantManagement != null) {
            FollowUpPreferenceCache.get(assistantManagement, managerKey)
        } else false to null
        FollowUpModeState(
            managerKey = managerKey,
            api = assistantManagement,
            scope = scope,
            resources = resources,
            onNotice = { currentNotice.value },
            initialAvailable = known && cached != null,
            initialSteer = cached == true,
        )
    }
    LaunchedEffect(assistantManagement, connection, managerKey) {
        if (assistantManagement == null) return@LaunchedEffect
        if (connection != null && connection != ConnectionState.Online) return@LaunchedEffect
        try {
            val config = assistantManagement.config()
            state.applyConfig(config.manager, config.interjectBackground)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            // Unread: keep last known preference, or stay hidden until confirmed by the hub.
        }
    }
    return state
}
