package persona.android.privacy

import android.app.Application
import android.content.Context
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import persona.android.capsule.CapsuleKeeper
import persona.android.capsule.CapsuleKeeperReminder
import persona.android.capsule.CapsuleRuntime
import persona.core.contracts.api.SafePauseController
import persona.core.contracts.api.SafePauseStatus
import persona.core.contracts.api.WirelessAdbPauseOutcome
import persona.platform.phonetools.control.PhoneControlAccessibilityService
import persona.platform.phonetools.control.PhoneControlGateState
import persona.platform.phonetools.control.PrivacySafePauseStore
import persona.platform.phonetools.control.WirelessAdbDisabler
import persona.platform.shortcuts.SafePauseTileService
import persona.platform.shortcuts.SafePauseWidget
import javax.inject.Inject
import javax.inject.Singleton

/**
 * Unified Banking Safe Pause controller:
 * 1. Persists `paused` in [PrivacySafePauseStore] so CapsuleKeeper auto-recovery and overlays
 *    are strictly suppressed across cold starts and updates.
 * 2. Calls official `AccessibilityService.disableSelf()` on both Persona accessibility services
 *    ([PhoneControlAccessibilityService] and [CapsuleKeeperService]).
 * 3. Immediately hides active floating capsule and remote-control task overlays.
 * 4. If enabled (`disableWirelessAdbOnPause`), asynchronously turns off system wireless debugging
 *    via [WirelessAdbDisabler] (never blocking the main thread and never re-enabling it on resume).
 * 5. Synchronizes Quick Settings tile ([SafePauseTileService]) and home-screen widget ([SafePauseWidget]).
 * 6. Resumes by clearing the pause flag and opening Android's standard
 *    `Settings.ACTION_ACCESSIBILITY_SETTINGS` for manual user re-enablement.
 */
@Singleton
class SafePauseControllerImpl internal constructor(
    private val context: Context,
    private val disablePhoneControl: () -> Boolean,
    private val disableCapsuleKeeper: () -> Boolean,
    private val hideCapsule: () -> Unit,
    private val hideTaskOverlay: () -> Unit,
    private val clearKeeperReminder: (Context) -> Unit,
    private val refreshTile: (Context) -> Unit,
    private val refreshWidget: (Context) -> Unit = { SafePauseWidget.refreshAsync(it) },
    private val openAccessibilitySettings: (Context) -> Unit,
    private val openDeveloperOptionsSettings: (Context) -> Unit = { ctx ->
        val _ = runCatching { ctx.startActivity(PrivacySafePauseStore.developerOptionsIntent()) }
    },
    private val checkPhoneControlEnabled: (Context) -> Boolean,
    private val checkCapsuleKeeperEnabled: (Context) -> Boolean,
    private val disableWirelessAdb: suspend () -> WirelessAdbPauseOutcome = {
        WirelessAdbDisabler.create(context).disableIfEnabled()
    },
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
    private val clock: () -> Long,
) : SafePauseController {

    @Inject
    constructor(
        application: Application,
        capsuleRuntime: CapsuleRuntime,
    ) : this(
        context = application,
        disablePhoneControl = { PhoneControlAccessibilityService.requestDisableSelf() },
        disableCapsuleKeeper = { CapsuleKeeper.requestDisableSelf() },
        hideCapsule = { capsuleRuntime.hideForSafePause() },
        hideTaskOverlay = { PhoneControlGateState.hideActiveOverlay() },
        clearKeeperReminder = { CapsuleKeeperReminder.clear(it) },
        refreshTile = { SafePauseTileService.refresh(it) },
        refreshWidget = { SafePauseWidget.refreshAsync(it) },
        openAccessibilitySettings = { ctx ->
            val _ = runCatching { ctx.startActivity(PrivacySafePauseStore.accessibilitySettingsIntent()) }
        },
        openDeveloperOptionsSettings = { ctx ->
            val _ = runCatching { ctx.startActivity(PrivacySafePauseStore.developerOptionsIntent()) }
        },
        checkPhoneControlEnabled = { PhoneControlAccessibilityService.isEnabled(it) },
        checkCapsuleKeeperEnabled = { CapsuleKeeper.enabled(it) },
        disableWirelessAdb = { WirelessAdbDisabler.create(application).disableIfEnabled() },
        ioDispatcher = Dispatchers.IO,
        clock = { System.currentTimeMillis() },
    )

    private val backgroundScope = CoroutineScope(SupervisorJob() + ioDispatcher)
    @Volatile
    private var wirelessAdbJob: Job? = null

    private val _status = MutableStateFlow(readStatus())
    override val status: StateFlow<SafePauseStatus> = _status.asStateFlow()

    private val storeListener: () -> Unit = {
        _status.value = readStatus()
        refreshSurfaces()
    }

    init {
        PrivacySafePauseStore.initialize(context)
        _status.value = readStatus()
        PrivacySafePauseStore.registerListener(storeListener)
    }

    override fun refresh(): SafePauseStatus {
        val previous = _status.value
        val current = readStatus()
        _status.value = current
        if (current != previous) {
            refreshSurfaces()
        }
        return current
    }

    override fun pause(): SafePauseStatus {
        val now = clock()
        val disableAdbEnabled = PrivacySafePauseStore.isDisableWirelessAdbEnabled(context)
        wirelessAdbJob?.cancel()
        PrivacySafePauseStore.setWirelessAdbOutcome(context, WirelessAdbPauseOutcome.NotAttempted)
        PrivacySafePauseStore.setPaused(context, paused = true, nowMillis = now)
        val _ = runCatching { disablePhoneControl() }
        val _ = runCatching { disableCapsuleKeeper() }
        val _ = runCatching { hideCapsule() }
        val _ = runCatching { hideTaskOverlay() }
        val _ = runCatching { clearKeeperReminder(context) }
        val pausedSnapshot = SafePauseStatus(
            paused = true,
            pausedAtMillis = now,
            phoneControlAccessibilityEnabled = false,
            capsuleKeeperAccessibilityEnabled = false,
            disableWirelessAdbOnPause = disableAdbEnabled,
            wirelessAdbOutcome = WirelessAdbPauseOutcome.NotAttempted,
        )
        _status.value = pausedSnapshot
        refreshSurfaces()

        if (disableAdbEnabled) {
            wirelessAdbJob = backgroundScope.launch {
                val outcome = runCatching { disableWirelessAdb() }
                    .getOrDefault(WirelessAdbPauseOutcome.ManualRequired)
                // Only persist if still paused (avoid stale overwrite if user resumed during the 3s window).
                if (PrivacySafePauseStore.isPaused(context)) {
                    PrivacySafePauseStore.setWirelessAdbOutcome(context, outcome)
                }
            }
        }
        return pausedSnapshot
    }

    override fun clearPauseState(): SafePauseStatus {
        wirelessAdbJob?.cancel()
        wirelessAdbJob = null
        PrivacySafePauseStore.setPaused(context, paused = false, nowMillis = 0L)
        val current = readStatus()
        _status.value = current
        refreshSurfaces()
        return current
    }

    override fun resumeAndOpenAccessibilitySettings(): SafePauseStatus {
        val current = clearPauseState()
        openAccessibilitySettings(context)
        return current
    }

    override fun setDisableWirelessAdbOnPause(enabled: Boolean): SafePauseStatus {
        PrivacySafePauseStore.setDisableWirelessAdbEnabled(context, enabled)
        val current = readStatus()
        _status.value = current
        return current
    }

    override fun openDeveloperOptions() {
        openDeveloperOptionsSettings(context)
    }

    internal fun disposeForTest() {
        wirelessAdbJob?.cancel()
        PrivacySafePauseStore.unregisterListener(storeListener)
    }

    private fun refreshSurfaces() {
        refreshTile(context)
        refreshWidget(context)
    }

    private fun readStatus(): SafePauseStatus {
        val paused = PrivacySafePauseStore.isPaused(context)
        val pausedAt = PrivacySafePauseStore.pausedAtMillis(context)
        val disableWirelessAdbOnPause = PrivacySafePauseStore.isDisableWirelessAdbEnabled(context)
        val wirelessAdbOutcome = PrivacySafePauseStore.wirelessAdbOutcome(context)
        return SafePauseStatus(
            paused = paused,
            pausedAtMillis = pausedAt,
            phoneControlAccessibilityEnabled = runCatching { checkPhoneControlEnabled(context) }.getOrDefault(false),
            capsuleKeeperAccessibilityEnabled = runCatching { checkCapsuleKeeperEnabled(context) }.getOrDefault(false),
            disableWirelessAdbOnPause = disableWirelessAdbOnPause,
            wirelessAdbOutcome = wirelessAdbOutcome,
        )
    }
}
