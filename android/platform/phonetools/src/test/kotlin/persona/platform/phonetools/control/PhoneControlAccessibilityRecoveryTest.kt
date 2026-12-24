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

    private var nowMs = 1_000_000L
    private var processStartMs = 1_000_000L
    private var lastUpdateMs = 0L

    @Before
    fun setUp() {
        context = ApplicationProvider.getApplicationContext()
        own = ComponentName(context, PhoneControlAccessibilityService::class.java).flattenToString()
        PhoneControlAccessibilityRecovery.resetForTest(context)
        PrivacySafePauseStore.resetForTest(context)
        nowMs = 1_000_000L
        processStartMs = 1_000_000L
        lastUpdateMs = 0L
        PhoneControlAccessibilityRecovery.nowSource = { nowMs }
        PhoneControlAccessibilityRecovery.processStartSource = { processStartMs }
        PhoneControlAccessibilityRecovery.lastUpdateSource = { lastUpdateMs }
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

    private fun markWanted() {
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
    }

    private fun setMaster(enabled: Boolean) {
        PhoneControlAccessibilityRecovery.setMasterSwitch(context, enabled)
    }

    // ---- basic intent / persistence ----

    @Test
    fun freshInstallNeverWantedDoesNotRecoverOrWrite() {
        val outcome = PhoneControlAccessibilityRecovery.recover(context, masterEnabled = true)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.NotWanted, outcome)
        assertEquals("", enabledList())
    }

    @Test
    fun serviceConnectedMarksWantedAndRecoverRestoresKeepingOtherServices() {
        grantWriteSecureSettings()
        setMaster(true)
        markWanted()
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
        setMaster(true)
        markWanted()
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
        setMaster(true)
        markWanted()

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.RestoreFailed, outcome)
        assertEquals("", enabledList())
    }

    @Test
    fun wantedWithPermissionRestoresAndEnablesAccessibilityMasterSwitch() {
        grantWriteSecureSettings()
        setMaster(true)
        markWanted()

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.Restored, outcome)
        assertEquals(1, Settings.Secure.getInt(context.contentResolver, Settings.Secure.ACCESSIBILITY_ENABLED, 0))
    }

    // ---- master switch gating (review point 2) ----

    @Test
    fun masterSwitchOffBlocksRestoreAndReminderEvenWhenWanted() {
        grantWriteSecureSettings()
        setMaster(false)
        markWanted()

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.MasterDisabled, outcome)
        assertEquals("", enabledList())
        assertFalse(PhoneControlAccessibilityRecovery.reminderNeeded(context))
    }

    @Test
    fun masterSwitchOffDoesNotRecordUserDisableOnSystemRemoval() {
        setMaster(false)
        markWanted()
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun masterSwitchTurnedBackOnRecoversWantedService() {
        grantWriteSecureSettings()
        setMaster(false)
        markWanted()
        assertEquals(
            PhoneControlAccessibilityRecovery.Outcome.MasterDisabled,
            PhoneControlAccessibilityRecovery.recover(context),
        )

        setMaster(true)
        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.Restored, outcome)
        assertTrue(enabledList().split(':').contains(own))
    }

    @Test
    fun unknownMasterSwitchDoesNotDefaultToEnabled() {
        grantWriteSecureSettings()
        markWanted()

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.MasterUnknown, outcome)
        assertEquals("", enabledList())
        assertFalse(PhoneControlAccessibilityRecovery.reminderNeeded(context))
    }

    @Test
    fun explicitMasterEnabledArgumentIsUsedWithoutStoredMirror() {
        grantWriteSecureSettings()
        markWanted()

        val outcome = PhoneControlAccessibilityRecovery.recover(context, masterEnabled = true)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.Restored, outcome)
    }

    // ---- startup/update window (review point 3) ----

    @Test
    fun removalInsideProcessStartupWindowKeepsWantedAndRecovers() {
        grantWriteSecureSettings()
        setMaster(true)
        markWanted()
        processStartMs = nowMs - 5_000L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
        assertEquals("$thirdParty:$own", enabledList())
        assertEquals(PhoneControlAccessibilityRecovery.Outcome.AlreadyEnabled, PhoneControlAccessibilityRecovery.recover(context))
    }

    @Test
    fun removalInsideUpdateWindowKeepsWantedAndRecovers() {
        grantWriteSecureSettings()
        setMaster(true)
        markWanted()
        processStartMs = nowMs - 10_000_000L
        lastUpdateMs = nowMs - 10_000L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
        assertEquals("$thirdParty:$own", enabledList())
        assertEquals(PhoneControlAccessibilityRecovery.Outcome.AlreadyEnabled, PhoneControlAccessibilityRecovery.recover(context))
    }

    @Test
    fun unbindInsideStartupWindowKeepsWanted() {
        setMaster(true)
        markWanted()
        processStartMs = nowMs - 5_000L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onServiceUnbound(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun removalOutsideWindowMarksDisabledByUserAndRecoverySkips() {
        setMaster(true)
        markWanted()
        processStartMs = nowMs - 10_000_000L
        lastUpdateMs = 0L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.DisabledByUser, PhoneControlAccessibilityRecovery.intent(context))
        assertEquals(
            PhoneControlAccessibilityRecovery.Outcome.DisabledByUser,
            PhoneControlAccessibilityRecovery.recover(context),
        )
    }

    @Test
    fun unbindOutsideWindowWithComponentGoneMarksDisabledByUser() {
        setMaster(true)
        markWanted()
        processStartMs = nowMs - 10_000_000L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onServiceUnbound(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.DisabledByUser, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun unbindWhileStillListedKeepsWantedRegardlessOfWindow() {
        setMaster(true)
        markWanted()
        processStartMs = nowMs - 10_000_000L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            own,
        )

        PhoneControlAccessibilityRecovery.onServiceUnbound(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    // ---- safe pause ----

    @Test
    fun safePausePausedBlocksRecoveryAndDoesNotChangeIntent() {
        setMaster(true)
        markWanted()
        PrivacySafePauseStore.setPaused(context, paused = true)

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.Paused, outcome)
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
        assertEquals("", enabledList())
    }

    @Test
    fun listRemovalDuringSafePauseDoesNotMarkDisabledByUser() {
        setMaster(true)
        markWanted()
        PrivacySafePauseStore.setPaused(context, paused = true)
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    // ---- legacy migration ----

    @Test
    fun legacyMasterSwitchOnMigratesOnceAndThenRecovers() {
        val first = PhoneControlAccessibilityRecovery.recover(
            context,
            masterEnabled = true,
            legacyMasterEnabled = true,
        )
        assertEquals(PhoneControlAccessibilityRecovery.Outcome.RestoreFailed, first)
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))

        val second = PhoneControlAccessibilityRecovery.recover(context, masterEnabled = false)
        assertEquals(PhoneControlAccessibilityRecovery.Outcome.MasterDisabled, second)
    }

    @Test
    fun legacyMasterSwitchOffDoesNotMigrate() {
        val outcome = PhoneControlAccessibilityRecovery.recover(context, masterEnabled = false)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.MasterDisabled, outcome)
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
