package persona.android.privacy

import android.app.NotificationManager
import android.content.Context
import android.content.Intent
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
import persona.android.capsule.CapsuleKeeperService
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import persona.core.contracts.api.WirelessAdbPauseOutcome
import persona.platform.phonetools.control.PrivacySafePauseStore

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class SafePauseControllerTest {
    private lateinit var context: Context
    private var controller: SafePauseControllerImpl? = null

    @Before
    fun setUp() {
        context = ApplicationProvider.getApplicationContext()
        PrivacySafePauseStore.resetForTest(context)
        CapsuleKeeper.setInstanceForTest(null)
    }

    @After
    fun tearDown() {
        controller?.disposeForTest()
        controller = null
        CapsuleKeeper.setInstanceForTest(null)
        PrivacySafePauseStore.resetForTest(context)
    }

    @Test
    fun pauseDisablesBothServicesHidesOverlaysRefreshesTileAndPersistsState() {
        var phoneControlDisabled = 0
        var capsuleKeeperDisabled = 0
        var capsuleHidden = 0
        var taskOverlayHidden = 0
        var reminderCleared = 0
        var tileRefreshes = 0
        var phoneEnabled = true
        var keeperEnabled = true

        val sut = SafePauseControllerImpl(
            context = context,
            disablePhoneControl = {
                phoneControlDisabled += 1
                phoneEnabled = false
                true
            },
            disableCapsuleKeeper = {
                capsuleKeeperDisabled += 1
                keeperEnabled = false
                true
            },
            hideCapsule = { capsuleHidden += 1 },
            hideTaskOverlay = { taskOverlayHidden += 1 },
            clearKeeperReminder = { reminderCleared += 1 },
            refreshTile = { tileRefreshes += 1 },
            openAccessibilitySettings = {},
            checkPhoneControlEnabled = { phoneEnabled },
            checkCapsuleKeeperEnabled = { keeperEnabled },
            clock = { 9_000_000L },
        )
        controller = sut

        assertTrue(sut.status.value.anyAccessibilityEnabled)
        assertFalse(sut.status.value.paused)

        val after = sut.pause()
        assertTrue(after.paused)
        assertEquals(9_000_000L, after.pausedAtMillis)
        assertFalse(after.anyAccessibilityEnabled)
        assertTrue(PrivacySafePauseStore.isPaused(context))
        assertEquals(1, phoneControlDisabled)
        assertEquals(1, capsuleKeeperDisabled)
        assertEquals(1, capsuleHidden)
        assertEquals(1, taskOverlayHidden)
        assertEquals(1, reminderCleared)
        assertTrue(tileRefreshes >= 1)
    }

    @Test
    fun capsuleKeeperSuppressesRestoreAndRecoverWhilePaused() {
        // Mark keeper as previously wanted by the user.
        context.getSharedPreferences("capsule-keeper", Context.MODE_PRIVATE)
            .edit().putBoolean("wanted", true).apply()
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "",
        )

        PrivacySafePauseStore.setPaused(context, paused = true, nowMillis = 42L)

        // restore() must strictly short-circuit without touching Settings.Secure.
        assertFalse(CapsuleKeeper.restore(context))
        assertEquals(
            "",
            Settings.Secure.getString(
                context.contentResolver,
                Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            ).orEmpty(),
        )

        // recover() must strictly no-op and must not post any reminder notification.
        CapsuleKeeper.recover(context)
        val nm = context.getSystemService(NotificationManager::class.java)
        assertEquals(0, shadowOf(nm).size())
    }

    @Test
    fun capsuleKeeperRequestDisableSelfHandlesNullAndLiveInstance() {
        assertFalse(CapsuleKeeper.requestDisableSelf())

        var disabled = false
        val keeper = CapsuleKeeperService()
        val previous = CapsuleKeeper.disableSelfInvoker
        try {
            CapsuleKeeper.disableSelfInvoker = { target ->
                assertEquals(keeper, target)
                disabled = true
            }
            CapsuleKeeper.setInstanceForTest(keeper)
            assertTrue(CapsuleKeeper.requestDisableSelf())
            assertTrue(disabled)
        } finally {
            CapsuleKeeper.disableSelfInvoker = previous
        }
    }

    @Test
    fun resumeAndOpenAccessibilitySettingsClearsPauseAndLaunchesStandardIntent() {
        var openedIntent: Intent? = null
        var tileRefreshes = 0

        val sut = SafePauseControllerImpl(
            context = context,
            disablePhoneControl = { true },
            disableCapsuleKeeper = { true },
            hideCapsule = {},
            hideTaskOverlay = {},
            clearKeeperReminder = {},
            refreshTile = { tileRefreshes += 1 },
            openAccessibilitySettings = { openedIntent = PrivacySafePauseStore.accessibilitySettingsIntent() },
            checkPhoneControlEnabled = { false },
            checkCapsuleKeeperEnabled = { false },
            clock = { 100L },
        )
        controller = sut

        sut.pause()
        assertTrue(sut.status.value.paused)

        val beforeResumeRefreshes = tileRefreshes
        val resumed = sut.resumeAndOpenAccessibilitySettings()
        assertFalse(resumed.paused)
        assertFalse(PrivacySafePauseStore.isPaused(context))
        assertEquals(Settings.ACTION_ACCESSIBILITY_SETTINGS, openedIntent?.action)
        assertTrue((openedIntent!!.flags and Intent.FLAG_ACTIVITY_NEW_TASK) != 0)
        assertTrue(tileRefreshes > beforeResumeRefreshes)
    }

    @Test
    fun manualAccessibilityReconnectAutomaticallyClearsPausedStateAndRefreshesTile() {
        var phoneEnabled = false
        var tileRefreshes = 0

        val sut = SafePauseControllerImpl(
            context = context,
            disablePhoneControl = { true },
            disableCapsuleKeeper = { true },
            hideCapsule = {},
            hideTaskOverlay = {},
            clearKeeperReminder = {},
            refreshTile = { tileRefreshes += 1 },
            openAccessibilitySettings = {},
            checkPhoneControlEnabled = { phoneEnabled },
            checkCapsuleKeeperEnabled = { false },
            clock = { 200L },
        )
        controller = sut

        sut.pause()
        assertTrue(sut.status.value.paused)

        val refreshesBefore = tileRefreshes
        phoneEnabled = true
        PrivacySafePauseStore.onAccessibilityServiceConnected(context)

        assertFalse(PrivacySafePauseStore.isPaused(context))
        assertFalse(sut.status.value.paused)
        assertTrue(sut.status.value.phoneControlAccessibilityEnabled)
        assertTrue(tileRefreshes > refreshesBefore)
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test
    fun pauseDisablesWirelessAdbWhenToggleOnAndSyncsTileAndWidget() {
        var tileRefreshes = 0
        var widgetRefreshes = 0
        var disableAdbCalls = 0

        val sut = SafePauseControllerImpl(
            context = context,
            disablePhoneControl = { true },
            disableCapsuleKeeper = { true },
            hideCapsule = {},
            hideTaskOverlay = {},
            clearKeeperReminder = {},
            refreshTile = { tileRefreshes += 1 },
            refreshWidget = { widgetRefreshes += 1 },
            openAccessibilitySettings = {},
            checkPhoneControlEnabled = { false },
            checkCapsuleKeeperEnabled = { false },
            disableWirelessAdb = {
                disableAdbCalls += 1
                WirelessAdbPauseOutcome.DisabledViaLoopbackAdb
            },
            ioDispatcher = UnconfinedTestDispatcher(),
            clock = { 1000L },
        )
        controller = sut

        assertTrue(sut.status.value.disableWirelessAdbOnPause)
        sut.pause()

        assertEquals(1, disableAdbCalls)
        assertTrue(sut.status.value.paused)
        assertEquals(WirelessAdbPauseOutcome.DisabledViaLoopbackAdb, sut.status.value.wirelessAdbOutcome)
        assertTrue(sut.status.value.wirelessAdbDisabledByPause)
        assertEquals(
            WirelessAdbPauseOutcome.DisabledViaLoopbackAdb,
            PrivacySafePauseStore.wirelessAdbOutcome(context),
        )
        assertTrue(tileRefreshes >= 2)
        assertTrue(widgetRefreshes >= 2)
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test
    fun pauseSkipsWirelessAdbWhenToggleIsDisabled() {
        var disableAdbCalls = 0
        var widgetRefreshes = 0

        val sut = SafePauseControllerImpl(
            context = context,
            disablePhoneControl = { true },
            disableCapsuleKeeper = { true },
            hideCapsule = {},
            hideTaskOverlay = {},
            clearKeeperReminder = {},
            refreshTile = {},
            refreshWidget = { widgetRefreshes += 1 },
            openAccessibilitySettings = {},
            checkPhoneControlEnabled = { false },
            checkCapsuleKeeperEnabled = { false },
            disableWirelessAdb = {
                disableAdbCalls += 1
                WirelessAdbPauseOutcome.DisabledViaSecureSettings
            },
            ioDispatcher = UnconfinedTestDispatcher(),
            clock = { 2000L },
        )
        controller = sut

        sut.setDisableWirelessAdbOnPause(false)
        assertFalse(sut.status.value.disableWirelessAdbOnPause)
        assertFalse(PrivacySafePauseStore.isDisableWirelessAdbEnabled(context))

        sut.pause()

        assertEquals(0, disableAdbCalls)
        assertTrue(sut.status.value.paused)
        assertEquals(WirelessAdbPauseOutcome.NotAttempted, sut.status.value.wirelessAdbOutcome)
        assertFalse(sut.status.value.wirelessAdbDisabledByPause)
        assertTrue(widgetRefreshes >= 1)
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test
    fun resumeNeverReenablesWirelessAdbAndDeveloperOptionsUsesStandardIntent() {
        var openedAccessibility = false
        var openedDevOptionsIntent: Intent? = null
        var disableAdbCalls = 0
        var widgetRefreshes = 0

        val sut = SafePauseControllerImpl(
            context = context,
            disablePhoneControl = { true },
            disableCapsuleKeeper = { true },
            hideCapsule = {},
            hideTaskOverlay = {},
            clearKeeperReminder = {},
            refreshTile = {},
            refreshWidget = { widgetRefreshes += 1 },
            openAccessibilitySettings = { openedAccessibility = true },
            openDeveloperOptionsSettings = { openedDevOptionsIntent = PrivacySafePauseStore.developerOptionsIntent() },
            checkPhoneControlEnabled = { false },
            checkCapsuleKeeperEnabled = { false },
            disableWirelessAdb = {
                disableAdbCalls += 1
                WirelessAdbPauseOutcome.DisabledViaSecureSettings
            },
            ioDispatcher = UnconfinedTestDispatcher(),
            clock = { 3000L },
        )
        controller = sut

        sut.pause()
        assertEquals(1, disableAdbCalls)
        assertEquals(WirelessAdbPauseOutcome.DisabledViaSecureSettings, sut.status.value.wirelessAdbOutcome)

        sut.openDeveloperOptions()
        assertEquals(Settings.ACTION_APPLICATION_DEVELOPMENT_SETTINGS, openedDevOptionsIntent?.action)

        val beforeResumeWidgets = widgetRefreshes
        val resumed = sut.resumeAndOpenAccessibilitySettings()
        assertFalse(resumed.paused)
        assertEquals(WirelessAdbPauseOutcome.NotAttempted, resumed.wirelessAdbOutcome)
        assertTrue(openedAccessibility)
        // Must not invoke any ADB call on resume.
        assertEquals(1, disableAdbCalls)
        assertTrue(widgetRefreshes > beforeResumeWidgets)
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    @Test
    fun accessibilityDisconnectAndRefreshChangeSyncBothTileAndWidget() {
        var phoneEnabled = true
        var tileRefreshes = 0
        var widgetRefreshes = 0

        val sut = SafePauseControllerImpl(
            context = context,
            disablePhoneControl = { true },
            disableCapsuleKeeper = { true },
            hideCapsule = {},
            hideTaskOverlay = {},
            clearKeeperReminder = {},
            refreshTile = { tileRefreshes += 1 },
            refreshWidget = { widgetRefreshes += 1 },
            openAccessibilitySettings = {},
            checkPhoneControlEnabled = { phoneEnabled },
            checkCapsuleKeeperEnabled = { false },
            disableWirelessAdb = { WirelessAdbPauseOutcome.AlreadyOff },
            ioDispatcher = UnconfinedTestDispatcher(),
            clock = { 4000L },
        )
        controller = sut

        phoneEnabled = false
        PrivacySafePauseStore.onAccessibilityServiceDisconnected()
        assertEquals(1, tileRefreshes)
        assertEquals(1, widgetRefreshes)
        assertFalse(sut.status.value.phoneControlAccessibilityEnabled)

        phoneEnabled = true
        sut.refresh()
        assertEquals(2, tileRefreshes)
        assertEquals(2, widgetRefreshes)
        assertTrue(sut.status.value.phoneControlAccessibilityEnabled)
    }
}
