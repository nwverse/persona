package persona.core.contracts.api

import kotlinx.coroutines.flow.StateFlow

/** Result of attempting to turn off system wireless debugging (`adb_wifi_enabled = 0`) during safe pause. */
enum class WirelessAdbPauseOutcome {
    /** Not attempted (not paused, or wireless debugging shutdown toggle is off). */
    NotAttempted,
    /** Wireless debugging was already off (`adb_wifi_enabled == 0`). */
    AlreadyOff,
    /** Turned off directly via Settings.Global with WRITE_SECURE_SETTINGS. */
    DisabledViaSecureSettings,
    /** Turned off via paired local loopback ADB (`settings put global adb_wifi_enabled 0`). */
    DisabledViaLoopbackAdb,
    /** Could not turn off automatically; user should disable manually in Developer Options. */
    ManualRequired,
}

/** Snapshot of Persona's banking/privacy safe-pause state and its two accessibility services. */
data class SafePauseStatus(
    val paused: Boolean = false,
    val pausedAtMillis: Long = 0L,
    val phoneControlAccessibilityEnabled: Boolean = false,
    val capsuleKeeperAccessibilityEnabled: Boolean = false,
    val disableWirelessAdbOnPause: Boolean = true,
    val wirelessAdbOutcome: WirelessAdbPauseOutcome = WirelessAdbPauseOutcome.NotAttempted,
) {
    val anyAccessibilityEnabled: Boolean
        get() = phoneControlAccessibilityEnabled || capsuleKeeperAccessibilityEnabled

    val wirelessAdbDisabledByPause: Boolean
        get() = wirelessAdbOutcome == WirelessAdbPauseOutcome.DisabledViaSecureSettings ||
            wirelessAdbOutcome == WirelessAdbPauseOutcome.DisabledViaLoopbackAdb
}

/**
 * Compliant one-tap banking/privacy safe pause: disables Persona's own accessibility services via
 * official AccessibilityService.disableSelf(), hides active overlays, optionally turns off system
 * wireless debugging (never re-enabling it automatically), and suppresses auto-recovery until the
 * user manually restores accessibility in system settings.
 */
interface SafePauseController {
    val status: StateFlow<SafePauseStatus>
    fun refresh(): SafePauseStatus
    fun pause(): SafePauseStatus
    fun clearPauseState(): SafePauseStatus
    fun resumeAndOpenAccessibilitySettings(): SafePauseStatus
    fun setDisableWirelessAdbOnPause(enabled: Boolean): SafePauseStatus = status.value
    fun openDeveloperOptions() {}
}
