package persona.spacepro.platform

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.util.Log

/**
 * Starts the resident hub connection service after boot or package replacement.
 *
 * Only the `specialUse` connection service is started: microphone capture is never attached at boot and is added on
 * demand only while the person is speaking, then removed.
 */
class SpatialBootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val action = intent.action ?: return
        if (action != Intent.ACTION_BOOT_COMPLETED && action != Intent.ACTION_MY_PACKAGE_REPLACED) return
        try {
            SpatialHubService.start(context)
        } catch (failure: RuntimeException) {
            Log.w(SpatialHubService.TAG, "Boot start failed: ${failure.javaClass.simpleName}")
        }
    }
}
