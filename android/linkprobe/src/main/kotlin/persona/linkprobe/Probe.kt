package persona.linkprobe

import android.annotation.SuppressLint
import android.app.ActivityManager
import android.app.ApplicationExitInfo
import android.content.Context
import android.os.BatteryManager
import android.os.Build
import android.os.PowerManager
import androidx.core.content.edit
import kotlinx.coroutines.flow.MutableStateFlow
import java.io.File
import java.util.UUID

/** What the service and the screen share. [state] is null while no session runs in this process. */
class Probe private constructor(private val context: Context) {
    val store = CredentialStore(context)
    val log = ProbeLog(File(context.filesDir, "session.log"))
    val state = MutableStateFlow<LinkState?>(null)
    private val preferences = context.getSharedPreferences("probe", Context.MODE_PRIVATE)

    /** The user started a session and did not stop it; it stays set when the system kills the process. */
    var wanted: Boolean
        get() = preferences.getBoolean("wanted", false)
        set(value) = preferences.edit(commit = true) { putBoolean("wanted", value) }

    val machineUid: String
        get() = preferences.getString("uid", null) ?: UUID.randomUUID().toString().also { preferences.edit(commit = true) { putString("uid", it) } }

    fun mark(mark: Mark, note: String = "") = log.add(Entry(System.currentTimeMillis(), mark, note))

    val unrestricted: Boolean
        get() = context.getSystemService(PowerManager::class.java).isIgnoringBatteryOptimizations(context.packageName)

    /** The conditions a result depends on. Nothing in it names the user, the hub or the network. */
    fun conditions(): String {
        val battery = context.getSystemService(BatteryManager::class.java).getIntProperty(BatteryManager.BATTERY_PROPERTY_CAPACITY)
        return "${Build.MANUFACTURER} ${Build.MODEL}, Android ${Build.VERSION.RELEASE}, ${Build.DISPLAY}, battery $battery%, unrestricted $unrestricted"
    }

    /** Why the last process ended, for a session that outlived it. */
    fun markKilled() {
        val exit = context.getSystemService(ActivityManager::class.java).getHistoricalProcessExitReasons(null, 0, 1).firstOrNull()
        val last = log.read().lastOrNull()?.at ?: 0
        log.add(Entry(maxOf(last, exit?.timestamp ?: 0), Mark.KILLED, exit?.let(::reason) ?: "unknown"))
    }

    private fun reason(exit: ApplicationExitInfo): String = when (exit.reason) {
        ApplicationExitInfo.REASON_LOW_MEMORY -> "low memory"
        ApplicationExitInfo.REASON_USER_REQUESTED -> "user requested"
        ApplicationExitInfo.REASON_USER_STOPPED -> "user stopped"
        ApplicationExitInfo.REASON_SIGNALED -> "signal ${exit.status}"
        ApplicationExitInfo.REASON_CRASH, ApplicationExitInfo.REASON_CRASH_NATIVE -> "crash"
        ApplicationExitInfo.REASON_ANR -> "not responding"
        ApplicationExitInfo.REASON_EXCESSIVE_RESOURCE_USAGE -> "excessive resource use"
        else -> "reason ${exit.reason}"
    }

    companion object {
        @SuppressLint("StaticFieldLeak") // the application context
        @Volatile private var instance: Probe? = null
        fun of(context: Context): Probe = instance ?: synchronized(this) {
            instance ?: Probe(context.applicationContext).also { instance = it }
        }
    }
}
