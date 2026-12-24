package persona.platform.phonetools.control

import android.Manifest
import android.content.ComponentName
import android.content.Context
import android.content.pm.PackageManager
import android.database.ContentObserver
import android.os.Handler
import android.os.Looper
import android.provider.Settings

/**
 * Remembers whether the person wanted the remote screen control accessibility service on, and brings it back after an
 * update or restart when the system switched it off.
 *
 * The system list is the source of truth for "enabled right now". The persisted [Intent] distinguishes the person's
 * choice from an OEM/update reset:
 *
 * - [Intent.Wanted]: the service was connected (the person enabled it), or a pre-existing remote-control master
 *   switch migrated once.
 * - [Intent.DisabledByUser]: the component disappeared from the system list outside the startup/update window while
 *   the app process was alive and Banking Safe Pause was not running. Recovery never overrides this.
 * - [Intent.Unknown]: no record (fresh install, or an older version that never stored one).
 *
 * Two safeguards keep an update/OEM reset from being recorded as the person's choice:
 *
 * 1. A removal (system-list observer or unbind with the entry already gone) inside [RECENT_CHANGE_WINDOW_MS] after
 *    process start or the last package update keeps [Intent.Wanted], because that is exactly when the system is known
 *    to strip accessibility services. Only a removal later in the session is treated as the person switching it off.
 * 2. Recovery and reminders additionally require the Remote screen control master switch to be on. The switch is
 *    mirrored here from the pairing-scoped DataStore (the update receiver and app start can run before that store is
 *    read); when its value is unknown the service is neither restored nor reminded until the runtime reads it.
 *
 * Banking Safe Pause owns its own snapshot/restore flow; while it is paused this object never writes settings or
 * changes the intent, so the two recovery paths cannot fight over the same list.
 */
object PhoneControlAccessibilityRecovery {
    private const val PREFS_NAME = "phone-control-accessibility"
    private const val KEY_INTENT = "intent"
    private const val KEY_LEGACY_MIGRATED = "legacy_migrated"
    private const val KEY_MASTER_KNOWN = "master_known"
    private const val KEY_MASTER_ENABLED = "master_enabled"

    /** How long after process start or the last package update a list removal is treated as a system reset. */
    const val RECENT_CHANGE_WINDOW_MS = 60_000L

    enum class Intent { Unknown, Wanted, DisabledByUser }

    enum class Outcome {
        /** No record of the person wanting the service; nothing to do. */
        NotWanted,
        /** The person explicitly switched the service off in system settings. */
        DisabledByUser,
        /** The Remote screen control master switch is off; never restore or remind. */
        MasterDisabled,
        /** The master switch value has not been read yet; wait for the pairing-scoped runtime. */
        MasterUnknown,
        /** Banking Safe Pause is active; its own restore flow owns the list. */
        Paused,
        /** The service is already in the system list. */
        AlreadyEnabled,
        /** Re-enabled by writing the secure setting. */
        Restored,
        /** Wanted and master on but off and could not be restored (no WRITE_SECURE_SETTINGS or write failed); remind. */
        RestoreFailed,
    }

    private val mainHandler = Handler(Looper.getMainLooper())
    private var observer: ContentObserver? = null

    /** Test seams for the time window; production uses wall clock and the process start time. Public so app-module tests can drive the window. */
    @Volatile
    var nowSource: () -> Long = { System.currentTimeMillis() }

    @Volatile
    var processStartSource: () -> Long = { processStartWallMillis }

    @Volatile
    var lastUpdateSource: (Context) -> Long = { context -> readLastUpdateTime(context) }

    /**
     * App-layer hook invoked whenever the service/list state changes (connect, removal, unbind). The app recomputes the
     * shared notification from both services instead of cancelling it blindly.
     */
    @Volatile
    var onStateChanged: (() -> Unit)? = null

    /** Called after a recovery attempt could not re-enable the service; the app posts the shared reminder. */
    @Volatile
    var onRecoveryNeeded: (() -> Unit)? = null

    private var processStartWallMillis: Long = System.currentTimeMillis()

    private fun prefs(context: Context) =
        context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    fun intent(context: Context): Intent = runCatching {
        Intent.entries.firstOrNull { it.name == prefs(context).getString(KEY_INTENT, null) }
    }.getOrNull() ?: Intent.Unknown

    /** True when the person enabled the service or a legacy master switch migrated to wanted. */
    fun isWanted(context: Context): Boolean = intent(context) == Intent.Wanted

    private fun setIntent(context: Context, value: Intent) {
        prefs(context).edit().putString(KEY_INTENT, value.name).apply()
    }

    /**
     * Mirrors the pairing-scoped Remote screen control master switch so the update receiver and early app start can
     * gate recovery before the DataStore flow emits. Called by [PhoneToolSettings] on every change and after load.
     */
    fun setMasterSwitch(context: Context, enabled: Boolean) {
        prefs(context).edit()
            .putBoolean(KEY_MASTER_KNOWN, true)
            .putBoolean(KEY_MASTER_ENABLED, enabled)
            .apply()
    }

    /** The last known master-switch value, or null before the pairing-scoped store has been read. */
    fun masterSwitch(context: Context): Boolean? {
        val p = prefs(context)
        return if (p.getBoolean(KEY_MASTER_KNOWN, false)) p.getBoolean(KEY_MASTER_ENABLED, false) else null
    }

    /** Called from [PhoneControlAccessibilityService.onServiceConnected]: the system bound the service, so the person wants it. */
    fun onServiceConnected(context: Context) {
        if (PrivacySafePauseStore.isPaused(context)) return
        setIntent(context, Intent.Wanted)
        onStateChanged?.invoke()
    }

    /**
     * Called from [PhoneControlAccessibilityService.onUnbind]. When the component is already gone from the system list
     * outside the startup/update window, the unbind is the person switching it off in Settings. Inside the window (or
     * while the entry stays listed) the intent stays Wanted so the system reset is recovered. Safe Pause removals are
     * excluded because that flow records and restores the list itself.
     */
    fun onServiceUnbound(context: Context) {
        if (PrivacySafePauseStore.isPaused(context)) return
        if (intent(context) != Intent.Wanted) return
        val component = component(context).flattenToString()
        if (component !in readEnabledComponents(context).map { it.flattenToString() }) {
            onComponentRemoved(context)
        }
    }

    /**
     * Watches the system accessibility list while the process is alive. A removal outside the startup/update window
     * that is not our own Safe Pause write is the person switching the service off. Inside the window it is treated as
     * a system reset and stays Wanted.
     */
    fun startWatching(context: Context) {
        if (observer != null) return
        val appContext = context.applicationContext
        val contentObserver = object : ContentObserver(mainHandler) {
            override fun onChange(selfChange: Boolean) = onSystemListChanged(appContext)
        }
        val _ = runCatching {
            appContext.contentResolver.registerContentObserver(
                Settings.Secure.getUriFor(Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES),
                /* notifyForDescendants = */ false,
                contentObserver,
            )
        }
        observer = contentObserver
    }

    /** Pure decision for a list change; the observer and tests call this. */
    fun onSystemListChanged(context: Context) {
        if (PrivacySafePauseStore.isPaused(context)) return
        if (intent(context) != Intent.Wanted) return
        val component = component(context).flattenToString()
        val enabled = readEnabledComponents(context).map { it.flattenToString() }.toSet()
        if (component !in enabled) {
            onComponentRemoved(context)
        }
    }

    private fun onComponentRemoved(context: Context) {
        if (withinRecentChangeWindow(context)) {
            // System reset around update/startup: keep Wanted so recovery can put it back.
            onStateChanged?.invoke()
            return
        }
        setIntent(context, Intent.DisabledByUser)
        onStateChanged?.invoke()
    }

    /**
     * True while the removal can still be explained by an update or a freshly started process. The window starts at
     * the later of process start and the package's last update time, so a reboot long after the update is covered by
     * process start, and an update followed by a delayed broadcast is covered by lastUpdateTime.
     */
    fun withinRecentChangeWindow(context: Context): Boolean {
        val now = nowSource()
        val since = maxOf(processStartSource(), lastUpdateSource(context))
        return now - since <= RECENT_CHANGE_WINDOW_MS
    }

    private fun readLastUpdateTime(context: Context): Long = runCatching {
        context.packageManager.getPackageInfo(context.packageName, 0).lastUpdateTime
    }.getOrDefault(0L)

    fun stopWatching(context: Context) {
        val current = observer ?: return
        val _ = runCatching { context.applicationContext.contentResolver.unregisterContentObserver(current) }
        observer = null
    }

    /**
     * One-time migration for installs from before this record existed. The remote-control master switch is stored per
     * pairing scope and is the only available evidence that the person used remote screen control. It is deliberately
     * conservative: only a switch that was explicitly on migrates to [Intent.Wanted]; a person who never turned the
     * feature on stays [Intent.Unknown].
     *
     * Returns true when the legacy switch was on and the migration ran.
     */
    fun migrateFromLegacy(context: Context, legacyMasterEnabled: Boolean): Boolean {
        val p = prefs(context)
        if (p.getBoolean(KEY_LEGACY_MIGRATED, false)) return false
        p.edit().putBoolean(KEY_LEGACY_MIGRATED, true).apply()
        if (legacyMasterEnabled && intent(context) == Intent.Unknown) {
            setIntent(context, Intent.Wanted)
            return true
        }
        return false
    }

    fun isEnabled(context: Context): Boolean =
        PrivacySafePauseStore.isAccessibilityServiceEnabled(
            context = context,
            component = component(context),
            liveBound = PhoneControlAccessibilityService.instance.value != null,
        )

    /**
     * Brings the service back when the person wanted it, the master switch is on and it is currently off. Writes the
     * whole enabled-services list back with only this component added, preserving every other app's services.
     */
    fun restore(context: Context, masterEnabled: Boolean? = null): Boolean {
        if (PrivacySafePauseStore.isPaused(context)) return false
        if (isEnabled(context)) return true
        if (intent(context) != Intent.Wanted) return false
        if (!masterIsOn(context, masterEnabled)) return false
        if (!canWriteSecureSettings(context)) return false
        return runCatching {
            val current = Settings.Secure.getString(
                context.contentResolver,
                Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            ).orEmpty()
            val merged = mergeComponent(current, component(context).flattenToString())
            Settings.Secure.putString(
                context.contentResolver,
                Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
                merged,
            )
            Settings.Secure.putInt(context.contentResolver, Settings.Secure.ACCESSIBILITY_ENABLED, 1)
            true
        }.getOrDefault(false)
    }

    private fun masterIsOn(context: Context, explicit: Boolean?): Boolean {
        val value = explicit ?: masterSwitch(context)
        return value == true
    }

    /**
     * Recovery decision used after an update, restart or app start. [masterEnabled] is the pairing-scoped master switch
     * read by the runtime; null uses the last mirrored value. When neither is known the outcome is [Outcome.MasterUnknown]
     * and the caller waits for the runtime rather than assuming the switch is on.
     */
    fun recover(context: Context, masterEnabled: Boolean? = null, legacyMasterEnabled: Boolean? = null): Outcome {
        if (PrivacySafePauseStore.isPaused(context)) return Outcome.Paused
        if (isEnabled(context)) return Outcome.AlreadyEnabled
        if (intent(context) == Intent.DisabledByUser) return Outcome.DisabledByUser

        val master = masterEnabled ?: masterSwitch(context)
        if (master == null) return Outcome.MasterUnknown
        if (!master) {
            // The person turned the feature off in Persona: never restore or remind, even if the intent was Wanted.
            return Outcome.MasterDisabled
        }

        if (intent(context) == Intent.Unknown) {
            // Migration needs the explicit legacy evidence from the pairing-scoped store. The current gate alone
            // (for example a mirrored value read on a later start) must not turn "switch on but never enabled the
            // accessibility service" into Wanted. A null value (update receiver before the store loads) returns
            // MasterUnknown above and never assumes the switch is on.
            if (legacyMasterEnabled == null) return Outcome.NotWanted
            if (!migrateFromLegacy(context, legacyMasterEnabled)) return Outcome.NotWanted
        }
        return if (restore(context, master)) Outcome.Restored else Outcome.RestoreFailed
    }

    /** True when the shared reminder should currently mention remote control. */
    fun reminderNeeded(context: Context, masterEnabled: Boolean? = null): Boolean {
        if (PrivacySafePauseStore.isPaused(context)) return false
        if (isEnabled(context)) return false
        if (intent(context) != Intent.Wanted) return false
        val master = masterEnabled ?: masterSwitch(context) ?: return false
        return master
    }

    private fun canWriteSecureSettings(context: Context): Boolean =
        context.checkSelfPermission(Manifest.permission.WRITE_SECURE_SETTINGS) ==
            PackageManager.PERMISSION_GRANTED

    private fun component(context: Context): ComponentName =
        ComponentName(context, PhoneControlAccessibilityService::class.java)

    private fun readEnabledComponents(context: Context): List<ComponentName> =
        runCatching {
            Settings.Secure.getString(
                context.contentResolver,
                Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            ).orEmpty()
        }.getOrDefault("")
            .split(':')
            .mapNotNull { entry -> entry.trim().takeIf { it.isNotEmpty() }?.let(ComponentName::unflattenFromString) }

    /** Pure merge: keeps every existing entry (including other apps) and appends [component] once. */
    internal fun mergeComponent(current: String, component: String): String {
        val entries = current.split(':').map { it.trim() }.filter { it.isNotEmpty() }
        return (entries + component).distinct().joinToString(":")
    }

    fun resetForTest(context: Context) {
        prefs(context).edit().clear().apply()
        observer?.let { runCatching { context.applicationContext.contentResolver.unregisterContentObserver(it) } }
        observer = null
        processStartWallMillis = System.currentTimeMillis()
    }
}
