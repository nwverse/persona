package persona.platform.phonetools.control

import kotlinx.coroutines.delay
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.WirelessAdbPauseOutcome
import java.io.EOFException
import java.io.IOException

class WirelessAdbDisablerTest {

    @Test
    fun alreadyOffSkipsBothPaths() = runTest {
        var pathACalled = false
        var pathBCalled = false
        val disabler = WirelessAdbDisabler(
            readAdbWifiEnabled = { 0 },
            hasWriteSecureSettings = { true },
            writeAdbWifiDisabled = {
                pathACalled = true
                true
            },
            isLoopbackAdbAvailable = { true },
            runLoopbackDisableCommand = { pathBCalled = true },
            timeoutMs = 2_800L,
            verifyDelayMs = 0L,
        )

        val outcome = disabler.disableIfEnabled()
        assertEquals(WirelessAdbPauseOutcome.AlreadyOff, outcome)
        assertFalse(pathACalled)
        assertFalse(pathBCalled)
    }

    @Test
    fun pathASecureSettingsDisablesAndVerifiesWithoutCallingLoopback() = runTest {
        var adbWifi = 1
        var pathBCalled = false
        val disabler = WirelessAdbDisabler(
            readAdbWifiEnabled = { adbWifi },
            hasWriteSecureSettings = { true },
            writeAdbWifiDisabled = {
                adbWifi = 0
                true
            },
            isLoopbackAdbAvailable = { true },
            runLoopbackDisableCommand = { pathBCalled = true },
            timeoutMs = 2_800L,
            verifyDelayMs = 0L,
        )

        val outcome = disabler.disableIfEnabled()
        assertEquals(WirelessAdbPauseOutcome.DisabledViaSecureSettings, outcome)
        assertEquals(0, adbWifi)
        assertFalse(pathBCalled)
    }

    @Test
    fun pathASecurityExceptionFallsBackToLoopbackAdb() = runTest {
        var adbWifi = 1
        var pathBCalled = false
        val disabler = WirelessAdbDisabler(
            readAdbWifiEnabled = { adbWifi },
            hasWriteSecureSettings = { true },
            writeAdbWifiDisabled = { throw SecurityException("WRITE_SECURE_SETTINGS denied") },
            isLoopbackAdbAvailable = { true },
            runLoopbackDisableCommand = {
                pathBCalled = true
                adbWifi = 0
            },
            timeoutMs = 2_800L,
            verifyDelayMs = 0L,
        )

        val outcome = disabler.disableIfEnabled()
        assertEquals(WirelessAdbPauseOutcome.DisabledViaLoopbackAdb, outcome)
        assertTrue(pathBCalled)
        assertEquals(0, adbWifi)
    }

    @Test
    fun pathBLoopbackAdbTreatsEofDisconnectAsSuccessWhenReadbackIsZero() = runTest {
        var adbWifi = 1
        val disabler = WirelessAdbDisabler(
            readAdbWifiEnabled = { adbWifi },
            hasWriteSecureSettings = { false },
            writeAdbWifiDisabled = { error("should not call Path A") },
            isLoopbackAdbAvailable = { true },
            runLoopbackDisableCommand = {
                // Turning off wireless ADB tears down adbd immediately -> EOF/IOException on stream.
                adbWifi = 0
                throw EOFException("adbd closed loopback stream on adb_wifi_enabled=0")
            },
            timeoutMs = 2_800L,
            verifyDelayMs = 0L,
        )

        val outcome = disabler.disableIfEnabled()
        assertEquals(WirelessAdbPauseOutcome.DisabledViaLoopbackAdb, outcome)
        assertEquals(0, adbWifi)
    }

    @Test
    fun pathBLoopbackAdbDisconnectWithoutFlipDegradesToManualRequired() = runTest {
        val disabler = WirelessAdbDisabler(
            readAdbWifiEnabled = { 1 },
            hasWriteSecureSettings = { false },
            writeAdbWifiDisabled = { false },
            isLoopbackAdbAvailable = { true },
            runLoopbackDisableCommand = { throw IOException("connection refused") },
            timeoutMs = 2_800L,
            verifyDelayMs = 0L,
        )

        val outcome = disabler.disableIfEnabled()
        assertEquals(WirelessAdbPauseOutcome.ManualRequired, outcome)
    }

    @Test
    fun pathBLoopbackAdbHardTimeoutDegradesToManualRequired() = runTest {
        val disabler = WirelessAdbDisabler(
            readAdbWifiEnabled = { 1 },
            hasWriteSecureSettings = { false },
            writeAdbWifiDisabled = { false },
            isLoopbackAdbAvailable = { true },
            runLoopbackDisableCommand = { delay(10_000L) },
            timeoutMs = 2_800L,
            verifyDelayMs = 0L,
        )

        val outcome = disabler.disableIfEnabled()
        assertEquals(WirelessAdbPauseOutcome.ManualRequired, outcome)
    }

    @Test
    fun pathBLoopbackAdbTimeoutStillSucceedsIfSettingFlippedToZero() = runTest {
        var adbWifi = 1
        val disabler = WirelessAdbDisabler(
            readAdbWifiEnabled = { adbWifi },
            hasWriteSecureSettings = { false },
            writeAdbWifiDisabled = { false },
            isLoopbackAdbAvailable = { true },
            runLoopbackDisableCommand = {
                adbWifi = 0
                delay(10_000L)
            },
            timeoutMs = 2_800L,
            verifyDelayMs = 0L,
        )

        val outcome = disabler.disableIfEnabled()
        assertEquals(WirelessAdbPauseOutcome.DisabledViaLoopbackAdb, outcome)
    }

    @Test
    fun pathCNoPermissionAndNoLoopbackDegradesSafely() = runTest {
        var pathBCalled = false
        val disabler = WirelessAdbDisabler(
            readAdbWifiEnabled = { 1 },
            hasWriteSecureSettings = { false },
            writeAdbWifiDisabled = { false },
            isLoopbackAdbAvailable = { false },
            runLoopbackDisableCommand = { pathBCalled = true },
            timeoutMs = 2_800L,
            verifyDelayMs = 0L,
        )

        val outcome = disabler.disableIfEnabled()
        assertEquals(WirelessAdbPauseOutcome.ManualRequired, outcome)
        assertFalse(pathBCalled)
    }
}
