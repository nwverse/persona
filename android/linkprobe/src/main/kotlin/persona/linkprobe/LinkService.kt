package persona.linkprobe

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.net.Network
import android.os.Build
import android.os.IBinder
import android.os.PowerManager
import android.os.SystemClock
import android.util.Log
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

/**
 * One session the user started: it keeps the link and writes down what the system does to it. Like the app's HubService
 * it is a `specialUse` foreground service and holds no wake lock, so what it measures applies there too.
 */
class LinkService : Service() {
    private val probe by lazy { Probe.of(this) }
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
    private var client: LinkClient? = null
    private var network: Network? = null

    private val networks = object : ConnectivityManager.NetworkCallback() {
        override fun onAvailable(network: Network) {
            val before = this@LinkService.network
            this@LinkService.network = network
            // The first call only says what the network is now.
            if (before != null && before != network) client?.redial()
        }
    }

    private val system = object : BroadcastReceiver() {
        override fun onReceive(context: Context, intent: Intent) {
            val mark = when (intent.action) {
                Intent.ACTION_SCREEN_OFF -> Mark.SCREEN_OFF
                Intent.ACTION_SCREEN_ON -> Mark.SCREEN_ON
                else -> if (getSystemService(PowerManager::class.java).isDeviceIdleMode) Mark.DOZE_ON else Mark.DOZE_OFF
            }
            probe.mark(mark)
        }
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        try {
            if (Build.VERSION.SDK_INT >= 34) startForeground(NOTIFICATION, notification(), ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
            else startForeground(NOTIFICATION, notification())
        } catch (refused: RuntimeException) {
            Log.w("LinkService", "Foreground start refused: ${refused.javaClass.simpleName}")
            stopSelf()
            return START_NOT_STICKY
        }
        if (intent?.action == STOP || !probe.wanted) {
            finish(Mark.STOP)
            return START_NOT_STICKY
        }
        if (client == null) begin(fresh = intent?.action == START)
        return START_STICKY
    }

    private fun begin(fresh: Boolean) {
        if (fresh) probe.mark(Mark.START, probe.conditions()) else probe.markKilled()
        val node = NodeResponder(Build.MODEL, if (Build.SUPPORTED_ABIS.first().startsWith("arm64")) "arm64" else "amd64", probe.machineUid)
        val link = LinkClient(probe.store, node, "linkprobe", SystemClock::elapsedRealtime, ::changed)
        client = link
        getSystemService(ConnectivityManager::class.java).registerDefaultNetworkCallback(networks)
        registerReceiver(system, IntentFilter().apply {
            addAction(Intent.ACTION_SCREEN_OFF)
            addAction(Intent.ACTION_SCREEN_ON)
            addAction(PowerManager.ACTION_DEVICE_IDLE_MODE_CHANGED)
        })
        scope.launch { link.run() }
        scope.launch { watchFreezes() }
    }

    /** A tick that comes much later than asked means the process, or the whole phone, was not running. */
    private suspend fun watchFreezes() {
        var last = SystemClock.elapsedRealtime()
        while (true) {
            delay(TICK)
            val now = SystemClock.elapsedRealtime()
            if (now - last > 3 * TICK) probe.mark(Mark.FROZEN, (now - last - TICK).toString())
            last = now
        }
    }

    private fun changed(state: LinkState) {
        val before = probe.state.value
        probe.state.value = state
        if (state is LinkState.Connected && before !is LinkState.Connected) probe.mark(Mark.CONNECTED)
        if (state is LinkState.Waiting && before is LinkState.Connected) probe.mark(Mark.LOST, state.reason)
        if (state is LinkState.Revoked) {
            scope.launch(Dispatchers.Main) { finish(Mark.REVOKED) }
            return
        }
        getSystemService(NotificationManager::class.java).notify(NOTIFICATION, notification())
    }

    private fun finish(mark: Mark) {
        if (probe.wanted) probe.mark(mark, probe.conditions())
        probe.wanted = false
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    override fun onDestroy() {
        scope.cancel()
        if (client != null) {
            getSystemService(ConnectivityManager::class.java).unregisterNetworkCallback(networks)
            unregisterReceiver(system)
        }
        probe.state.value = null
        super.onDestroy()
    }

    private fun notification(): Notification {
        getSystemService(NotificationManager::class.java).createNotificationChannel(
            NotificationChannel(CHANNEL, getString(R.string.linkprobe_channel), NotificationManager.IMPORTANCE_LOW))
        val open = PendingIntent.getActivity(this, 0, Intent(this, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE)
        val stop = PendingIntent.getService(this, 1, Intent(this, LinkService::class.java).setAction(STOP), PendingIntent.FLAG_IMMUTABLE)
        return Notification.Builder(this, CHANNEL).setSmallIcon(R.drawable.ic_link)
            .setContentTitle(getString(R.string.linkprobe_notification_title)).setContentText(describe(this, probe.state.value))
            .setContentIntent(open).setOngoing(true).setOnlyAlertOnce(true)
            .setForegroundServiceBehavior31()
            .addAction(Notification.Action.Builder(null, getString(R.string.linkprobe_stop), stop).build()).build()
    }

    private fun Notification.Builder.setForegroundServiceBehavior31() = apply {
        if (Build.VERSION.SDK_INT >= 31) setForegroundServiceBehavior(Notification.FOREGROUND_SERVICE_IMMEDIATE)
    }

    companion object {
        private const val START = "persona.linkprobe.START"
        private const val STOP = "persona.linkprobe.STOP"
        private const val CHANNEL = "session"
        private const val NOTIFICATION = 1
        private const val TICK = 10_000L

        /** From the user's tap. */
        fun start(context: Context) {
            Probe.of(context).wanted = true
            context.startForegroundService(Intent(context, LinkService::class.java).setAction(START))
        }

        /** Takes up a session whose process was killed. */
        fun resume(context: Context) { context.startForegroundService(Intent(context, LinkService::class.java)) }

        fun stop(context: Context) { context.startService(Intent(context, LinkService::class.java).setAction(STOP)) }

        fun describe(context: Context, state: LinkState?): String = when (state) {
            null -> context.getString(R.string.linkprobe_state_off)
            LinkState.Connecting -> context.getString(R.string.linkprobe_state_connecting)
            is LinkState.Connected -> context.getString(if (state.pending) R.string.linkprobe_state_connected_pending else R.string.linkprobe_state_connected)
            is LinkState.Waiting -> context.getString(R.string.linkprobe_state_waiting)
            LinkState.Revoked -> context.getString(R.string.linkprobe_state_revoked)
        }
    }
}
