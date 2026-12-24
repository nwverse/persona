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
 * - [Intent.DisabledByUser]: the component disappeared from the system list while the app process was alive and
 *   Banking Safe Pause was not running. Recovery never overrides this.
 * - [Intent.Unknown]: no record (fresh install, or an older version that never stored one).
 *
 * An unbind alone is deliberately not treated as "user switched it off": updates and OEM force-stops unbind the
 * service too, and on some builds the component is already gone from the list at that moment. The list observer only
 * fires while the process is alive, so a loss observed after an update/restart (process dead) stays [Intent.Wanted] and
 * is recovered. Banking Safe Pause owns its own snapshot/restore flow; while it is paused this object never writes
 * settings or changes the intent, so the two recovery paths cannot fight over the same list.
 */
object PhoneControlAccessibilityRecovery {
    private const val PREFS_NAME = "phone-control-accessibility"
    private const val KEY_INTENT = "intent"
    private const val KEY_LEGACY_MIGRATED = "legacy_migrated"

    enum class Intent { Unknown, Wanted, DisabledByUser }

    enum class Outcome {
        /** No record of the person wanting the service; nothing to do. */
        NotWanted,
        /** The person explicitly switched the service off in system settings. */
        DisabledByUser,
        /** Banking Safe Pause is active; its own restore flow owns the list. */
        Paused,
        /** The service is already in the system list. */
        AlreadyEnabled,
        /** Re-enabled by writing the secure setting. */
        Restored,
        /** Wanted but off and could not be restored (no WRITE_SECURE_SETTINGS or write failed); show a reminder. */
        RestoreFailed,
    }

    private val mainHandler = Handler(Looper.getMainLooper())
    private var observer: ContentObserver? = null

    /**
     * App-layer hooks for the shared recovery notification. The platform module cannot depend on the app's resources,
     * so the app installs these once at startup; they are process-wide like the service instance state.
     */
    @Volatile
    var onServiceConnected: (() -> Unit)? = null

    @Volatile
    var onUserDisabled: (() -> Unit)? = null

    /** Called after a legacy migration/startup recovery could not re-enable the service; the app posts one reminder. */
    @Volatile
    var onRecoveryNeeded: (() -> Unit)? = null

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

    /** Called from [PhoneControlAccessibilityService.onServiceConnected]: the system bound the service, so the person wants it. */
    fun onServiceConnected(context: Context) {
        if (PrivacySafePauseStore.isPaused(context)) return
        setIntent(context, Intent.Wanted)
        onServiceConnected?.invoke()
    }

    /**
     * Called from [PhoneControlAccessibilityService.onUnbind]. When the component is already gone from the system list
     * the unbind is the person switching it off in Settings (an update/OEM force-stop kills the process without this
     * callback, so it leaves [Intent.Wanted] intact). A transient unbind while the entry stays listed keeps Wanted.
     * Safe Pause removals are excluded because that flow records and restores the list itself.
     */
    fun onServiceUnbound(context: Context) {
        if (PrivacySafePauseStore.isPaused(context)) return
        if (intent(context) != Intent.Wanted) return
        val component = component(context).flattenToString()
        if (component !in readEnabledComponents(context).map { it.flattenToString() }) {
            setIntent(context, Intent.DisabledByUser)
            onUserDisabled?.invoke()
        }
    }

    /**
     * Watches the system accessibility list while the process is alive. A removal that is not our own Safe Pause write
     * is the person switching the service off (the Settings app is the only other writer without our permission).
     * [onUserDisabled] lets the host dismiss a recovery notification immediately.
     */
    fun startWatching(context: Context, onUserDisabled: () -> Unit = {}) {
        if (observer != null) return
        val appContext = context.applicationContext
        val contentObserver = object : ContentObserver(mainHandler) {
            override fun onChange(selfChange: Boolean) = onSystemListChanged(appContext, onUserDisabled)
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
    fun onSystemListChanged(context: Context, onUserDisabled: () -> Unit = {}) {
        if (PrivacySafePauseStore.isPaused(context)) return
        if (intent(context) != Intent.Wanted) return
        val component = component(context).flattenToString()
        val enabled = readEnabledComponents(context).map { it.flattenToString() }.toSet()
        if (component !in enabled) {
            setIntent(context, Intent.DisabledByUser)
            onUserDisabled()
        }
    }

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
     * Brings the service back when the person wanted it and it is currently off. Writes the whole enabled-services
     * list back with only this component added, preserving every other app's services.
     */
    fun restore(context: Context): Boolean {
        if (PrivacySafePauseStore.isPaused(context)) return false
        if (isEnabled(context)) return true
        if (intent(context) != Intent.Wanted) return false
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

    /**
     * Recovery decision used after an update, restart or app start. [legacyMasterEnabled] is only consulted when no
     * record exists yet (the caller reads the pairing-scoped master switch); the one-time migration persists its result.
     */
    fun recover(context: Context, legacyMasterEnabled: Boolean? = null): Outcome {
        if (PrivacySafePauseStore.isPaused(context)) return Outcome.Paused
        if (isEnabled(context)) return Outcome.AlreadyEnabled
        if (intent(context) == Intent.DisabledByUser) return Outcome.DisabledByUser
        if (intent(context) == Intent.Unknown) {
            if (legacyMasterEnabled == null) return Outcome.NotWanted
            if (!migrateFromLegacy(context, legacyMasterEnabled)) return Outcome.NotWanted
        }
        return if (restore(context)) Outcome.Restored else Outcome.RestoreFailed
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
    }
}
