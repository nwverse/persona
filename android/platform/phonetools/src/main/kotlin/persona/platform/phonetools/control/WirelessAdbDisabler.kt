package persona.platform.phonetools.control

import android.Manifest
import android.annotation.SuppressLint
import android.content.Context
import android.content.pm.PackageManager
import android.provider.Settings
import android.util.Log
import androidx.core.content.ContextCompat
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import persona.core.contracts.api.WirelessAdbPauseOutcome
import persona.platform.phonetools.control.adb.AdbAuth
import persona.platform.phonetools.control.adb.AdbConnectPort
import persona.platform.phonetools.control.adb.AdbConnection
import persona.platform.phonetools.control.adb.AndroidAdb
import persona.platform.phonetools.control.shell.DeveloperSettingsHelper
import persona.platform.phonetools.control.shell.PrivilegedBackendKind
import persona.platform.phonetools.control.shell.PrivilegedShellRegistry
import java.io.IOException
import java.net.Socket
import java.util.concurrent.atomic.AtomicReference

/**
 * Compliant one-way wireless debugging disabler for Banking Safe Pause.
 *
 * Strictly disable-only (never re-enables wireless debugging) using a 3-tier fallback strategy
 * bounded by a short hard timeout (<= 3s) so safe pause never blocks the main thread or delays
 * accessibility self-disable:
 * 1. Read `Settings.Global.adb_wifi_enabled`; if already 0, return [WirelessAdbPauseOutcome.AlreadyOff].
 * 2. Path A: If `WRITE_SECURE_SETTINGS` is granted, write `adb_wifi_enabled = 0` and verify readback.
 * 3. Path B: If paired/authorized local loopback ADB (`builtin_loopback_tcp_adb`) is available, run
 *    `settings put global adb_wifi_enabled 0` with <= 3s hard timeout; treat EOF/disconnect + readback
 *    `adb_wifi_enabled == 0` as success (since disabling wireless ADB tears down the ADB socket itself).
 * 4. Path C: Degrade safely to [WirelessAdbPauseOutcome.ManualRequired].
 */
class WirelessAdbDisabler internal constructor(
    private val readAdbWifiEnabled: () -> Int,
    private val hasWriteSecureSettings: () -> Boolean,
    private val writeAdbWifiDisabled: () -> Boolean,
    private val isLoopbackAdbAvailable: () -> Boolean,
    private val runLoopbackDisableCommand: suspend () -> Unit,
    private val timeoutMs: Long = DEFAULT_TIMEOUT_MS,
    private val verifyRetries: Int = DEFAULT_VERIFY_RETRIES,
    private val verifyDelayMs: Long = DEFAULT_VERIFY_DELAY_MS,
) {
    suspend fun disableIfEnabled(): WirelessAdbPauseOutcome {
        if (safeReadAdbWifiEnabled() == 0) {
            return WirelessAdbPauseOutcome.AlreadyOff
        }

        // Path A: Standard WRITE_SECURE_SETTINGS direct write + readback verification.
        if (runCatching { hasWriteSecureSettings() }.getOrDefault(false)) {
            val wrote = runCatching { writeAdbWifiDisabled() }.getOrDefault(false)
            if (wrote && safeReadAdbWifiEnabled() == 0) {
                return WirelessAdbPauseOutcome.DisabledViaSecureSettings
            }
        }

        // Path B: Already-paired local loopback ADB fallback with hard timeout and self-disconnect tolerance.
        if (runCatching { isLoopbackAdbAvailable() }.getOrDefault(false)) {
            val completedWithinBudget = withTimeoutOrNull(timeoutMs) {
                try {
                    runLoopbackDisableCommand()
                } catch (ce: CancellationException) {
                    throw ce
                } catch (_: IOException) {
                    // Expected when `settings put global adb_wifi_enabled 0` tears down adbd mid-stream.
                } catch (_: Throwable) {
                    // Still verify readback below in case the setting flipped right before disconnect.
                }
                awaitDisabledReadback()
            }
            if (completedWithinBudget == true || safeReadAdbWifiEnabled() == 0) {
                return WirelessAdbPauseOutcome.DisabledViaLoopbackAdb
            }
        }

        // Path C: Safe degradation; accessibility & overlays remain 100% paused.
        return WirelessAdbPauseOutcome.ManualRequired
    }

    private suspend fun awaitDisabledReadback(): Boolean {
        if (safeReadAdbWifiEnabled() == 0) return true
        repeat(verifyRetries) {
            if (verifyDelayMs > 0L) delay(verifyDelayMs)
            if (safeReadAdbWifiEnabled() == 0) return true
        }
        return false
    }

    private fun safeReadAdbWifiEnabled(): Int =
        runCatching { readAdbWifiEnabled() }.getOrDefault(0)

    companion object {
        private const val TAG = "WirelessAdbDisabler"
        internal const val DISABLE_COMMAND = "settings put global ${DeveloperSettingsHelper.ADB_WIFI_ENABLED} 0"
        internal const val DEFAULT_TIMEOUT_MS = 2_800L
        internal const val DEFAULT_VERIFY_RETRIES = 3
        internal const val DEFAULT_VERIFY_DELAY_MS = 100L
        private const val CONNECT_TIMEOUT_MS = 800
        private const val HANDSHAKE_TIMEOUT_MS = 1_000
        private const val STREAM_TIMEOUT_MS = 1_200
        private const val SHELL_PREFS = "persona_phone_control_shell"
        private const val KEY_CONNECT_PORT = "connect_port"
        private const val TCP_PORT_PROPERTY = "service.adb.tcp.port"
        private const val TLS_PORT_PROPERTY = "service.adb.tls.port"

        fun create(context: Context): WirelessAdbDisabler {
            val app = context.applicationContext
            return WirelessAdbDisabler(
                readAdbWifiEnabled = {
                    Settings.Global.getInt(app.contentResolver, DeveloperSettingsHelper.ADB_WIFI_ENABLED, 0)
                },
                hasWriteSecureSettings = {
                    ContextCompat.checkSelfPermission(app, Manifest.permission.WRITE_SECURE_SETTINGS) ==
                        PackageManager.PERMISSION_GRANTED
                },
                writeAdbWifiDisabled = {
                    Settings.Global.putInt(app.contentResolver, DeveloperSettingsHelper.ADB_WIFI_ENABLED, 0)
                },
                isLoopbackAdbAvailable = {
                    val mgr = PrivilegedShellRegistry.get(app)
                    mgr.isLoopbackTcpAuthorized ||
                        mgr.isWirelessPaired ||
                        mgr.currentBackend() == PrivilegedBackendKind.BuiltinLoopbackTcpAdb ||
                        mgr.currentBackend() == PrivilegedBackendKind.BuiltinWirelessAdb
                },
                runLoopbackDisableCommand = {
                    executeDisableViaLocalAdb(app)
                },
            )
        }

        private suspend fun executeDisableViaLocalAdb(app: Context) = withContext(Dispatchers.IO) {
            val mgr = PrivilegedShellRegistry.get(app)
            val identity = AndroidAdb.identity(app)
            val activeSocket = AtomicReference<Socket?>(null)

            try {
                // Prefer loopback TCP ADB (`127.0.0.1:<port>`) when authorized or active.
                val tryLoopbackTcp = mgr.isLoopbackTcpAuthorized ||
                    mgr.currentBackend() == PrivilegedBackendKind.BuiltinLoopbackTcpAdb ||
                    AdbAuth.parseValidPort(systemProperty(TCP_PORT_PROPERTY)) != null
                if (tryLoopbackTcp) {
                    val port = AdbAuth.resolveLoopbackTcpPort(systemProperty(TCP_PORT_PROPERTY))
                    val ran = runCatching {
                        AdbConnection.openLoopbackTcp(
                            host = AdbConnectPort.LOCALHOST,
                            port = port,
                            identity = identity,
                            connectTimeoutMs = CONNECT_TIMEOUT_MS,
                            handshakeTimeoutMs = HANDSHAKE_TIMEOUT_MS,
                            authApprovalTimeoutMs = 0,
                            streamTimeoutMs = STREAM_TIMEOUT_MS,
                            onSocketOpened = { sock -> activeSocket.set(sock) },
                        ).use { conn ->
                            runDisableShellCommand(conn)
                        }
                        true
                    }.getOrElse { e ->
                        Log.d(TAG, "loopback TCP disable attempt ended: ${e.message}")
                        false
                    }
                    activeSocket.getAndSet(null)
                    if (ran) return@withContext
                }

                // Fallback to paired local wireless TLS ADB on loopback if a TLS port is known.
                if (mgr.isWirelessPaired) {
                    val tlsPort = AdbAuth.parseValidPort(systemProperty(TLS_PORT_PROPERTY))
                        ?: app.getSharedPreferences(SHELL_PREFS, Context.MODE_PRIVATE)
                            .getInt(KEY_CONNECT_PORT, 0)
                            .takeIf { it in 1..65535 }
                    if (tlsPort != null) {
                        val tls = AndroidAdb.tls(identity)
                        runCatching {
                            AdbConnection.open(
                                host = AdbConnectPort.LOCALHOST,
                                port = tlsPort,
                                tls = tls,
                                timeoutMs = STREAM_TIMEOUT_MS,
                            ).use { conn ->
                                runDisableShellCommand(conn)
                            }
                        }.onFailure { e ->
                            Log.d(TAG, "local TLS disable attempt ended: ${e.message}")
                        }
                    }
                }
            } finally {
                activeSocket.getAndSet(null)?.let { sock -> val _ = runCatching { sock.close() } }
            }
        }

        private fun runDisableShellCommand(conn: AdbConnection) {
            conn.shell(DISABLE_COMMAND).use { stream ->
                // Drain until EOF (expected immediately when adb_wifi_enabled flips to 0).
                val _ = runCatching { stream.readAll() }
            }
        }

        @SuppressLint("PrivateApi")
        private fun systemProperty(key: String): String? = runCatching {
            Class.forName("android.os.SystemProperties").getMethod("get", String::class.java)
                .invoke(null, key) as String?
        }.getOrNull()
    }
}
