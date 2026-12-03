package persona.spacepro.platform

import android.Manifest
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Bundle
import android.window.OnBackInvokedCallback
import android.window.OnBackInvokedDispatcher
import androidx.core.app.ActivityCompat
import androidx.core.content.ContextCompat
import com.pico.spatial.ui.platform.stub.SpatialLaunchActivity
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.pairing.PairingInputParser
import persona.spacepro.pairing.SpaceProPasswordLogin
import persona.spacepro.state.SpatialAppController
import java.lang.ref.WeakReference

class LaunchActivity : SpatialLaunchActivity() {
    private val backInvokedCallback = OnBackInvokedCallback {
        if (!SpatialAppController.shared.handleBackNavigation()) {
            moveTaskToBack(true)
        }
    }

    override fun attachBaseContext(newBase: Context) {
        super.attachBaseContext(SpatialLocale.wrapContext(newBase))
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        synchronized(activityLock) {
            currentActivityRef = WeakReference(this)
        }
        onBackInvokedDispatcher.registerOnBackInvokedCallback(
            OnBackInvokedDispatcher.PRIORITY_DEFAULT,
            backInvokedCallback,
        )
        dispatchIncoming(intent)
    }

    override fun onResume() {
        super.onResume()
        synchronized(activityLock) {
            currentActivityRef = WeakReference(this)
        }
    }

    override fun onDestroy() {
        val _ = runCatching { onBackInvokedDispatcher.unregisterOnBackInvokedCallback(backInvokedCallback) }
        synchronized(activityLock) {
            if (currentActivityRef.get() === this) {
                currentActivityRef = WeakReference(null)
            }
        }
        super.onDestroy()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        dispatchIncoming(intent)
    }

    override fun onRequestPermissionsResult(
        requestCode: Int,
        permissions: Array<out String>,
        grantResults: IntArray,
    ) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        if (requestCode == REQ_RECORD_AUDIO) {
            val granted = grantResults.isNotEmpty() && grantResults[0] == PackageManager.PERMISSION_GRANTED
            SpatialAppController.shared.onRecordAudioPermissionResult(applicationContext, granted)
        }
    }

    private fun dispatchIncoming(intent: Intent?) {
        if (intent == null) return
        val dataUri = intent.data
        // Complete RFC 7636 PKCE OPAQUE password login callback without logging or replaying the code.
        if (dataUri != null && dataUri.scheme.equals("persona", ignoreCase = true) && dataUri.host.equals("password-login", ignoreCase = true)) {
            SpaceProPasswordLogin.complete(dataUri)
            intent.data = null
            return
        }

        // Zero-friction auto-pairing for loopback deep links (`127.0.0.1:18660` / `18662`) or explicit ADB provisioning extra.
        val pairUriExtra = intent.getStringExtra(EXTRA_PAIR_URI)?.takeIf(String::isNotBlank)
        val deepLinkPairUri = dataUri
            ?.takeIf { it.scheme.equals("persona", ignoreCase = true) && it.host.equals("pair", ignoreCase = true) }
            ?.toString()
        val rawPairUri = pairUriExtra ?: deepLinkPairUri
        if (rawPairUri != null) {
            val explicitAutoPair = intent.getBooleanExtra(EXTRA_AUTO_PAIR, false)
            // Immediately scrub pairing intent payloads so Activity recreation never replays a one-time pairing token.
            intent.data = null
            intent.removeExtra(EXTRA_PAIR_URI)
            intent.removeExtra(EXTRA_AUTO_PAIR)

            val parsed = PairingInputParser.parse(rawPairUri)
            val shouldAutoPair = parsed != null &&
                PairingInputParser.isSilentAutoPairAllowed(parsed, explicitAutoPair = explicitAutoPair)
            if (shouldAutoPair) {
                SpatialAppController.shared.autoPairFromIntent(
                    context = applicationContext,
                    rawUri = rawPairUri,
                    explicitAutoPair = explicitAutoPair,
                )
            } else {
                SpatialAppController.shared.onQrPairingScanned(applicationContext, rawPairUri)
            }
            return
        }

        val command = PicoOsHooks.resolveIntent(intent) ?: return
        SpatialAppController.shared.handleIncomingCommand(applicationContext, command)
    }

    companion object {
        const val EXTRA_AUTO_PAIR = "persona.spacepro.EXTRA_AUTO_PAIR"
        const val EXTRA_PAIR_URI = "persona.spacepro.EXTRA_PAIR_URI"
        private const val REQ_RECORD_AUDIO = 4201

        private val activityLock = Any()
        private var currentActivityRef: WeakReference<LaunchActivity> = WeakReference(null)

        /** Requests runtime `RECORD_AUDIO` from the active `LaunchActivity` when available. */
        fun requestRecordAudioPermission(context: Context): Boolean {
            if (ContextCompat.checkSelfPermission(context, Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED) {
                return true
            }
            val activity = synchronized(activityLock) { currentActivityRef.get() } ?: return false
            if (activity.isFinishing || activity.isDestroyed) return false
            activity.runOnUiThread {
                ActivityCompat.requestPermissions(
                    activity,
                    arrayOf(Manifest.permission.RECORD_AUDIO),
                    REQ_RECORD_AUDIO,
                )
            }
            return true
        }
    }
}
