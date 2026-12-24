package persona.platform.phonetools.control

import android.Manifest
import android.app.Application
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

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class PhoneControlAccessibilityRecoveryTest {
    private lateinit var context: Context
    private lateinit var own: String
    private val thirdParty = "com.other.app/.HelperService"

    @Before
    fun setUp() {
        context = ApplicationProvider.getApplicationContext()
        own = ComponentName(context, PhoneControlAccessibilityService::class.java).flattenToString()
        PhoneControlAccessibilityRecovery.resetForTest(context)
        PrivacySafePauseStore.resetForTest(context)
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "",
        )
        Settings.Secure.putInt(context.contentResolver, Settings.Secure.ACCESSIBILITY_ENABLED, 0)
    }

    @After
    fun tearDown() {
        PhoneControlAccessibilityRecovery.resetForTest(context)
        PrivacySafePauseStore.resetForTest(context)
    }

    private fun grantWriteSecureSettings() {
        shadowOf(context as Application).grantPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
    }

    private fun enabledList(): String =
        Settings.Secure.getString(context.contentResolver, Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES).orEmpty()

    @Test
    fun freshInstallNeverWantedDoesNotRecoverOrWrite() {
        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.NotWanted, outcome)
        assertEquals("", enabledList())
    }

    @Test
    fun serviceConnectedMarksWantedAndRecoverRestoresKeepingOtherServices() {
        grantWriteSecureSettings()
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.Restored, outcome)
        val entries = enabledList().split(':')
        assertTrue(entries.contains(own))
        assertTrue(entries.contains(thirdParty))
        assertEquals(1, Settings.Secure.getInt(context.contentResolver, Settings.Secure.ACCESSIBILITY_ENABLED, 0))
    }

    @Test
    fun alreadyEnabledIsReportedWithoutRewrite() {
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "$thirdParty:$own",
        )

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.AlreadyEnabled, outcome)
        assertEquals("$thirdParty:$own", enabledList())
    }

    @Test
    fun wantedWithoutPermissionFailsAndDoesNotWrite() {
        PhoneControlAccessibilityRecovery.onServiceConnected(context)

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.RestoreFailed, outcome)
        assertEquals("", enabledList())
    }

    @Test
    fun wantedWithPermissionRestoresAndEnablesAccessibilityMasterSwitch() {
        grantWriteSecureSettings()
        PhoneControlAccessibilityRecovery.onServiceConnected(context)

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.Restored, outcome)
        assertEquals(1, Settings.Secure.getInt(context.contentResolver, Settings.Secure.ACCESSIBILITY_ENABLED, 0))
    }

    @Test
    fun userRemovingItFromSystemListWhileAliveMarksDisabledByUserAndRecoverySkips() {
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)
        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.DisabledByUser, outcome)
        assertEquals(thirdParty, enabledList())
    }

    @Test
    fun unbindAfterRemovalMarksDisabledByUserAndRecoverySkips() {
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onServiceUnbound(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.DisabledByUser, PhoneControlAccessibilityRecovery.intent(context))
        assertEquals(
            PhoneControlAccessibilityRecovery.Outcome.DisabledByUser,
            PhoneControlAccessibilityRecovery.recover(context),
        )
    }

    @Test
    fun unbindWhileStillListedKeepsWanted() {
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            own,
        )

        PhoneControlAccessibilityRecovery.onServiceUnbound(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun listChangeWhileStillListedKeepsWanted() {
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            own,
        )

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun safePausePausedBlocksRecoveryAndDoesNotChangeIntent() {
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
        PrivacySafePauseStore.setPaused(context, paused = true)

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.Paused, outcome)
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
        assertEquals("", enabledList())
    }

    @Test
    fun listRemovalDuringSafePauseDoesNotMarkDisabledByUser() {
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
        PrivacySafePauseStore.setPaused(context, paused = true)
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun legacyMasterSwitchOnMigratesOnceAndThenRecovers() {
        val first = PhoneControlAccessibilityRecovery.recover(context, legacyMasterEnabled = true)
        assertEquals(PhoneControlAccessibilityRecovery.Outcome.RestoreFailed, first)
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))

        // Second call must not re-run migration; explicit false does not downgrade an existing intent.
        val second = PhoneControlAccessibilityRecovery.recover(context, legacyMasterEnabled = false)
        assertEquals(PhoneControlAccessibilityRecovery.Outcome.RestoreFailed, second)
    }

    @Test
    fun legacyMasterSwitchOffDoesNotMigrate() {
        val outcome = PhoneControlAccessibilityRecovery.recover(context, legacyMasterEnabled = false)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.NotWanted, outcome)
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Unknown, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun legacyMigrationRunsOnlyOnceEvenWhenMasterLaterFalse() {
        assertTrue(PhoneControlAccessibilityRecovery.migrateFromLegacy(context, true))
        assertFalse(PhoneControlAccessibilityRecovery.migrateFromLegacy(context, false))
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun mergeComponentPreservesOrderAndDeduplicates() {
        val merged = PhoneControlAccessibilityRecovery.mergeComponent(
            "$thirdParty:$own:$thirdParty",
            own,
        )
        assertEquals("$thirdParty:$own", merged)
    }
}
