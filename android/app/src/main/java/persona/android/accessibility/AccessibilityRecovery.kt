package persona.android.accessibility

import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.provider.Settings
import androidx.core.app.NotificationCompat
import persona.android.R
import persona.android.capsule.CapsuleKeeper
import persona.platform.phonetools.control.PhoneControlAccessibilityRecovery
import persona.platform.phonetools.control.PrivacySafePauseStore

/**
 * Coordinates recovery of Persona's two accessibility services after an update or restart: the floating-capsule
 * keeper and remote screen control.
 *
 * Both services share one notification id and one channel, so when both need the person there is exactly one reminder
 * that opens Android's accessibility settings. Banking Safe Pause owns its own restore flow and suppresses every
 * reminder here.
 */
object AccessibilityRecovery {
    private const val CHANNEL = "accessibility-recovery"
    const val NOTIFICATION_ID = 7301

    /** Installs the process-wide hooks from the platform module and watches the system list from app start. */
    fun install(context: Context) {
        val appContext = context.applicationContext
        PhoneControlAccessibilityRecovery.onServiceConnected = { clear(appContext) }
        PhoneControlAccessibilityRecovery.onUserDisabled = { clear(appContext) }
        PhoneControlAccessibilityRecovery.startWatching(appContext)
    }

    /**
     * Runs both recoveries. [legacyRemoteControlEnabled] is the pairing-scoped master switch read once at startup for
     * installs from before remote-control intent was recorded; null skips the legacy migration.
     *
     * Returns true when a reminder was posted (or was already up).
     */
    fun recover(context: Context, legacyRemoteControlEnabled: Boolean? = null): Boolean {
        if (PrivacySafePauseStore.isPaused(context)) {
            clear(context)
            return false
        }

        val capsuleWanted = CapsuleKeeper.wanted(context) && !CapsuleKeeper.enabled(context)
        val capsuleRestored = !capsuleWanted || CapsuleKeeper.restore(context)

        val remoteOutcome = PhoneControlAccessibilityRecovery.recover(context, legacyRemoteControlEnabled)
        val remoteNeedsReminder = remoteOutcome == PhoneControlAccessibilityRecovery.Outcome.RestoreFailed

        val capsuleNeedsReminder = capsuleWanted && !capsuleRestored

        if (capsuleNeedsReminder || remoteNeedsReminder) {
            show(context, capsuleNeedsReminder, remoteNeedsReminder)
            return true
        }
        // Nothing is missing now: remove a stale reminder (for example the person re-enabled the service).
        if (CapsuleKeeper.enabled(context) && PhoneControlAccessibilityRecovery.isEnabled(context)) {
            clear(context)
        }
        return false
    }

    /** Called when either service connects: the system bound it, so an earlier reminder is stale. */
    fun clear(context: Context) {
        val manager = context.getSystemService(NotificationManager::class.java)
        manager.cancel(NOTIFICATION_ID)
    }

    private fun show(context: Context, capsuleNeeded: Boolean, remoteNeeded: Boolean) {
        val manager = context.getSystemService(NotificationManager::class.java)
        manager.createNotificationChannel(
            NotificationChannel(
                CHANNEL,
                context.getString(R.string.app_accessibility_recovery_channel),
                NotificationManager.IMPORTANCE_DEFAULT,
            ),
        )
        val open = PendingIntent.getActivity(
            context,
            NOTIFICATION_ID,
            Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        val (titleRes, textRes) = when {
            capsuleNeeded && remoteNeeded ->
                R.string.app_accessibility_off_title to R.string.app_accessibility_off_text
            remoteNeeded ->
                R.string.app_accessibility_remote_off_title to R.string.app_accessibility_remote_off_text
            else ->
                R.string.app_capsule_keeper_off_title to R.string.app_capsule_keeper_off_text
        }
        val title = context.getString(titleRes)
        val text = context.getString(textRes)
        val notification = NotificationCompat.Builder(context, CHANNEL)
            .setSmallIcon(persona.core.designsystem.R.drawable.ic_stat)
            .setContentTitle(title)
            .setContentText(text)
            .setStyle(NotificationCompat.BigTextStyle().bigText(text))
            .setContentIntent(open)
            .setAutoCancel(true)
            .build()
        val _ = runCatching { manager.notify(NOTIFICATION_ID, notification) }
    }
}
