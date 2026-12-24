package persona.android.accessibility

import android.Manifest
import android.app.Application
import android.app.NotificationManager
import android.content.ComponentName
import android.content.Context
import android.provider.Settings
import androidx.test.core.app.ApplicationProvider
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import persona.android.capsule.CapsuleKeeper
import persona.platform.phonetools.control.PhoneControlAccessibilityRecovery
import persona.platform.phonetools.control.PhoneControlAccessibilityService
import persona.platform.phonetools.control.PrivacySafePauseStore

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class AccessibilityRecoveryTest {
    private lateinit var context: Context
    private lateinit var capsuleComponent: String
    private lateinit var remoteComponent: String

    @Before
    fun setUp() {
        context = ApplicationProvider.getApplicationContext()
        capsuleComponent = ComponentName(context, persona.android.capsule.CapsuleKeeperService::class.java).flattenToString()
        remoteComponent = ComponentName(context, PhoneControlAccessibilityService::class.java).flattenToString()
        PrivacySafePauseStore.resetForTest(context)
        PhoneControlAccessibilityRecovery.resetForTest(context)
        context.getSharedPreferences("capsule-keeper", Context.MODE_PRIVATE).edit().clear().apply()
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "",
        )
        Settings.Secure.putInt(context.contentResolver, Settings.Secure.ACCESSIBILITY_ENABLED, 0)
        shadowOf(context as Application).denyPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
    }

    @After
    fun tearDown() {
        PrivacySafePauseStore.resetForTest(context)
        PhoneControlAccessibilityRecovery.resetForTest(context)
        context.getSystemService(NotificationManager::class.java).cancelAll()
    }

    private fun notificationManager() = context.getSystemService(NotificationManager::class.java)

    private fun notifications() =
        shadowOf(notificationManager()).allNotifications

    private fun notificationWithId(id: Int): android.app.Notification? =
        shadowOf(notificationManager()).getNotification(id)

    private fun markCapsuleWanted() {
        context.getSharedPreferences("capsule-keeper", Context.MODE_PRIVATE)
            .edit().putBoolean("wanted", true).apply()
    }

    private fun markRemoteWanted() {
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
    }

    @Test
    fun bothServicesWantedButOffWithoutPermissionPostExactlyOneCombinedNotification() {
        markCapsuleWanted()
        markRemoteWanted()

        val posted = AccessibilityRecovery.recover(context)

        assertTrue(posted)
        val all = notifications()
        assertEquals(1, all.size)
        assertTrue(notificationWithId(AccessibilityRecovery.NOTIFICATION_ID) != null)
            }

    @Test
    fun onlyCapsuleNeedsReminderUsesCapsuleCopy() {
        markCapsuleWanted()

        val posted = AccessibilityRecovery.recover(context)

        assertTrue(posted)
        val notification = notifications().single()
        assertTrue(notificationWithId(AccessibilityRecovery.NOTIFICATION_ID) != null)
        assertEquals(
            context.getString(persona.android.R.string.app_capsule_keeper_off_title),
            notification.extras.getString("android.title"),
        )
    }

    @Test
    fun onlyRemoteNeedsReminderUsesRemoteCopy() {
        markRemoteWanted()

        val posted = AccessibilityRecovery.recover(context)

        assertTrue(posted)
        val notification = notifications().single()
        assertTrue(notificationWithId(AccessibilityRecovery.NOTIFICATION_ID) != null)
        assertEquals(
            context.getString(persona.android.R.string.app_accessibility_remote_off_title),
            notification.extras.getString("android.title"),
        )
    }

    @Test
    fun safePauseSuppressesRecoveryAndNotification() {
        markCapsuleWanted()
        markRemoteWanted()
        PrivacySafePauseStore.setPaused(context, paused = true)

        val posted = AccessibilityRecovery.recover(context)

        assertFalse(posted)
        assertEquals(0, notifications().size)
    }

    @Test
    fun userDisabledRemoteIsNotRecoveredAndDoesNotNotify() {
        markRemoteWanted()
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "com.other.app/.Helper",
        )
        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        val posted = AccessibilityRecovery.recover(context)

        assertFalse(posted)
        assertEquals(0, notifications().size)
    }

    @Test
    fun neverEnabledAnythingPostsNothing() {
        val posted = AccessibilityRecovery.recover(context)

        assertFalse(posted)
        assertEquals(0, notifications().size)
    }

    @Test
    fun grantedPermissionRestoresBothAndPostsNothingPreservingOtherApps() {
        shadowOf(context as Application).grantPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
        markCapsuleWanted()
        markRemoteWanted()
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "com.other.app/.Helper",
        )

        val posted = AccessibilityRecovery.recover(context)

        assertFalse(posted)
        assertEquals(0, notifications().size)
        val entries = Settings.Secure.getString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
        ).split(':')
        assertTrue(entries.contains(capsuleComponent))
        assertTrue(entries.contains(remoteComponent))
        assertTrue(entries.contains("com.other.app/.Helper"))
    }

    @Test
    fun alreadyEnabledServicesClearStaleNotification() {
        val manager = context.getSystemService(NotificationManager::class.java)
        manager.notify(
            AccessibilityRecovery.NOTIFICATION_ID,
            android.app.Notification.Builder(context, "accessibility-recovery")
                .setContentTitle("stale").build(),
        )
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "$capsuleComponent:$remoteComponent",
        )

        AccessibilityRecovery.recover(context)

        assertEquals(0, notifications().size)
    }

    @Test
    fun legacyMasterSwitchOnMigratesRemoteAndRemindsOnce() {
        val posted = AccessibilityRecovery.recover(context, legacyRemoteControlEnabled = true)

        assertTrue(posted)
        assertEquals(1, notifications().size)
        assertEquals(
            PhoneControlAccessibilityRecovery.Intent.Wanted,
            PhoneControlAccessibilityRecovery.intent(context),
        )
    }

    @Test
    fun legacyMasterSwitchOffDoesNotMigrateOrNotify() {
        val posted = AccessibilityRecovery.recover(context, legacyRemoteControlEnabled = false)

        assertFalse(posted)
        assertEquals(0, notifications().size)
        assertEquals(
            PhoneControlAccessibilityRecovery.Intent.Unknown,
            PhoneControlAccessibilityRecovery.intent(context),
        )
    }

    @Test
    fun capsuleRecoverReturnsWhetherReminderIsNeeded() {
        assertFalse(CapsuleKeeper.recover(context))
        markCapsuleWanted()
        assertTrue(CapsuleKeeper.recover(context))
    }
}
