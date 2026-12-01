package persona.platform.phonetools.control

import android.accessibilityservice.AccessibilityServiceInfo
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.provider.Settings
import android.view.accessibility.AccessibilityManager
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import persona.core.contracts.api.WirelessAdbPauseOutcome
import java.util.concurrent.CopyOnWriteArrayList

/**
 * Process-wide persistent store for Banking Safe Pause.
 *
 * Persists `paused`, `paused_at_ms`, the user preference `disable_wireless_adb`, and the last
 * `wireless_adb_outcome` in SharedPreferences so cold starts, package-update broadcasts, widgets,
 * Quick Settings tiles, and background services stay consistent while strictly suppressing
 * accessibility auto-recovery and overlays during banking safe pause.
 */
object PrivacySafePauseStore {
    private const val PREFS_NAME = "privacy-safe-pause"
    private const val KEY_PAUSED = "paused"
    private const val KEY_PAUSED_AT_MS = "paused_at_ms"
    private const val KEY_DISABLE_WIRELESS_ADB = "disable_wireless_adb"
    private const val KEY_WIRELESS_ADB_OUTCOME = "wireless_adb_outcome"

    private val _paused = MutableStateFlow(false)
    val paused: StateFlow<Boolean> = _paused.asStateFlow()

    private val _pausedAtMillis = MutableStateFlow(0L)
    val pausedAtMillis: StateFlow<Long> = _pausedAtMillis.asStateFlow()

    private val _disableWirelessAdb = MutableStateFlow(true)
    val disableWirelessAdb: StateFlow<Boolean> = _disableWirelessAdb.asStateFlow()

    private val _wirelessAdbOutcome = MutableStateFlow(WirelessAdbPauseOutcome.NotAttempted)
    val wirelessAdbOutcome: StateFlow<WirelessAdbPauseOutcome> = _wirelessAdbOutcome.asStateFlow()

    private val listeners = CopyOnWriteArrayList<() -> Unit>()

    private fun prefs(context: Context) =
        context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    fun initialize(context: Context) {
        val p = prefs(context)
        _paused.value = p.getBoolean(KEY_PAUSED, false)
        _pausedAtMillis.value = p.getLong(KEY_PAUSED_AT_MS, 0L)
        _disableWirelessAdb.value = p.getBoolean(KEY_DISABLE_WIRELESS_ADB, true)
        _wirelessAdbOutcome.value = parseOutcome(p.getString(KEY_WIRELESS_ADB_OUTCOME, null))
    }

    fun isPaused(context: Context): Boolean {
        val value = prefs(context).getBoolean(KEY_PAUSED, false)
        if (_paused.value != value) {
            _paused.value = value
        }
        return value
    }

    fun pausedAtMillis(context: Context): Long {
        val value = prefs(context).getLong(KEY_PAUSED_AT_MS, 0L)
        if (_pausedAtMillis.value != value) {
            _pausedAtMillis.value = value
        }
        return value
    }

    fun isDisableWirelessAdbEnabled(context: Context): Boolean {
        val value = prefs(context).getBoolean(KEY_DISABLE_WIRELESS_ADB, true)
        if (_disableWirelessAdb.value != value) {
            _disableWirelessAdb.value = value
        }
        return value
    }

    fun setDisableWirelessAdbEnabled(context: Context, enabled: Boolean) {
        prefs(context).edit()
            .putBoolean(KEY_DISABLE_WIRELESS_ADB, enabled)
            .apply()
        _disableWirelessAdb.value = enabled
        notifyListeners()
    }

    fun wirelessAdbOutcome(context: Context): WirelessAdbPauseOutcome {
        val value = parseOutcome(prefs(context).getString(KEY_WIRELESS_ADB_OUTCOME, null))
        if (_wirelessAdbOutcome.value != value) {
            _wirelessAdbOutcome.value = value
        }
        return value
    }

    fun setWirelessAdbOutcome(context: Context, outcome: WirelessAdbPauseOutcome) {
        prefs(context).edit()
            .putString(KEY_WIRELESS_ADB_OUTCOME, outcome.name)
            .apply()
        _wirelessAdbOutcome.value = outcome
        notifyListeners()
    }

    fun setPaused(
        context: Context,
        paused: Boolean,
        nowMillis: Long = System.currentTimeMillis(),
    ) {
        val timestamp = if (paused) nowMillis else 0L
        val editor = prefs(context).edit()
            .putBoolean(KEY_PAUSED, paused)
            .putLong(KEY_PAUSED_AT_MS, timestamp)
        if (!paused) {
            editor.putString(KEY_WIRELESS_ADB_OUTCOME, WirelessAdbPauseOutcome.NotAttempted.name)
        }
        editor.apply()
        _paused.value = paused
        _pausedAtMillis.value = timestamp
        if (!paused) {
            _wirelessAdbOutcome.value = WirelessAdbPauseOutcome.NotAttempted
        }
        notifyListeners()
    }

    /**
     * Called from AccessibilityService.onServiceConnected() when the user manually re-enables any
     * Persona accessibility service in system settings, preventing paused-state drift.
     */
    fun onAccessibilityServiceConnected(context: Context) {
        if (isPaused(context)) {
            setPaused(context, paused = false, nowMillis = 0L)
        } else {
            notifyListeners()
        }
    }

    /**
     * Called from AccessibilityService.onUnbind()/onDestroy() so Quick Settings tiles and home
     * screen widgets immediately reflect manual accessibility toggles in system settings.
     */
    fun onAccessibilityServiceDisconnected() {
        notifyListeners()
    }

    fun registerListener(listener: () -> Unit) {
        if (!listeners.contains(listener)) {
            listeners.add(listener)
        }
    }

    fun unregisterListener(listener: () -> Unit) {
        listeners.remove(listener)
    }

    fun accessibilitySettingsIntent(): Intent =
        Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)

    fun developerOptionsIntent(): Intent =
        Intent(Settings.ACTION_APPLICATION_DEVELOPMENT_SETTINGS).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)

    /**
     * Checks live AccessibilityManager enabled services and Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES
     * (plus an optional live-bound flag) to determine whether [component] is currently enabled.
     */
    fun isAccessibilityServiceEnabled(
        context: Context,
        component: ComponentName,
        liveBound: Boolean = false,
    ): Boolean {
        if (liveBound) return true
        val am = runCatching {
            context.getSystemService(Context.ACCESSIBILITY_SERVICE) as? AccessibilityManager
        }.getOrNull()
        val enabledByManager = runCatching {
            am?.getEnabledAccessibilityServiceList(AccessibilityServiceInfo.FEEDBACK_ALL_MASK)
                ?.any { info ->
                    val byId = info.id?.let { ComponentName.unflattenFromString(it) } == component
                    val si = info.resolveInfo?.serviceInfo
                    val byResolve = si != null &&
                        si.packageName == component.packageName &&
                        si.name == component.className
                    byId || byResolve
                } == true
        }.getOrDefault(false)
        if (enabledByManager) return true

        val enabledSetting = runCatching {
            Settings.Secure.getString(
                context.contentResolver,
                Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            ).orEmpty()
        }.getOrDefault("")
        return enabledSetting.split(':').any { entry ->
            entry.isNotBlank() && ComponentName.unflattenFromString(entry) == component
        }
    }

    private fun parseOutcome(raw: String?): WirelessAdbPauseOutcome =
        raw?.let { name -> WirelessAdbPauseOutcome.entries.firstOrNull { it.name == name } }
            ?: WirelessAdbPauseOutcome.NotAttempted

    private fun notifyListeners() {
        for (listener in listeners) {
            val _ = runCatching { listener() }
        }
    }

    fun resetForTest(context: Context? = null) {
        context?.let {
            prefs(it).edit().clear().apply()
        }
        _paused.value = false
        _pausedAtMillis.value = 0L
        _disableWirelessAdb.value = true
        _wirelessAdbOutcome.value = WirelessAdbPauseOutcome.NotAttempted
        listeners.clear()
    }
}
