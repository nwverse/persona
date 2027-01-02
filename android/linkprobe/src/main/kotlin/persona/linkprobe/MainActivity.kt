package persona.linkprobe

import android.Manifest
import android.app.Activity
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Typeface
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.provider.Settings
import android.text.InputType
import android.text.format.DateFormat
import android.text.format.DateUtils
import android.view.View
import android.view.WindowInsets
import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.MainScope
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import java.util.Date

/** Pair, start, stop, and read the result. */
class MainActivity : Activity() {
    private val probe by lazy { Probe.of(this) }
    private val scope: CoroutineScope = MainScope()
    private var refresh: Job? = null
    private var pairing = false
    private lateinit var status: TextView
    private lateinit var input: EditText
    private lateinit var pair: Button
    private lateinit var session: Button
    private lateinit var forget: Button
    private lateinit var battery: TextView
    private lateinit var result: TextView
    private lateinit var share: Button

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val side = (20 * resources.displayMetrics.density).toInt()
        val column = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL; setPadding(side, side, side, side) }
        fun text(size: Float = 16f) = TextView(this).apply { textSize = size; setPadding(0, side / 2, 0, side / 2) }.also(column::addView)
        fun button(label: Int, action: () -> Unit) =
            Button(this).apply { setText(label); setOnClickListener { action() } }.also(column::addView)
        text(24f).apply { setText(R.string.linkprobe_app_name); typeface = Typeface.DEFAULT_BOLD }
        text().setText(R.string.linkprobe_intro)
        status = text(18f)
        input = EditText(this).apply {
            setHint(R.string.linkprobe_pair_hint)
            // The link holds a one-time code: keep it out of suggestions and learned words.
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS or InputType.TYPE_TEXT_VARIATION_VISIBLE_PASSWORD
            importantForAutofill = View.IMPORTANT_FOR_AUTOFILL_NO
        }.also(column::addView)
        pair = button(R.string.linkprobe_pair, ::pair)
        session = button(R.string.linkprobe_start) { if (probe.wanted) LinkService.stop(this) else start() }
        battery = text()
        val _ = button(R.string.linkprobe_battery_settings) {
            startActivity(Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.fromParts("package", packageName, null)))
        }
        result = text()
        share = button(R.string.linkprobe_share) {
            startActivity(Intent.createChooser(Intent(Intent.ACTION_SEND).setType("text/plain").putExtra(Intent.EXTRA_TEXT, report()), null))
        }
        forget = button(R.string.linkprobe_forget) { probe.store.clear(); draw() }
        setContentView(ScrollView(this).apply {
            addView(column)
            setOnApplyWindowInsetsListener { view, insets ->
                val bars = insets.getInsets(WindowInsets.Type.systemBars() or WindowInsets.Type.displayCutout() or WindowInsets.Type.ime())
                view.setPadding(bars.left, bars.top, bars.right, bars.bottom)
                insets
            }
        })
    }

    override fun onStart() {
        super.onStart()
        // The system ended the session's process and did not bring it back.
        if (probe.wanted && probe.state.value == null) LinkService.resume(this)
        if (probe.wanted) probe.mark(Mark.FOREGROUND)
        refresh = scope.launch { while (true) { draw(); delay(1_000) } }
    }

    override fun onStop() {
        refresh?.cancel()
        if (probe.wanted) probe.mark(Mark.BACKGROUND)
        super.onStop()
    }

    override fun onDestroy() {
        scope.cancel()
        super.onDestroy()
    }

    private fun pair() {
        val link = PairLink.parse(input.text.toString()) ?: return say(getString(R.string.linkprobe_pair_invalid))
        if (askFor(LOCAL_NETWORK, 37)) return
        pairing = true
        draw()
        scope.launch {
            val failure = runCatching { LinkClient.pair(link, Build.MODEL, probe.store) }.exceptionOrNull()
            pairing = false
            if (failure == null) input.text.clear()
            draw()
            say(failure?.let { getString(R.string.linkprobe_pair_failed, it.message ?: it.javaClass.simpleName) })
        }
    }

    private fun start() {
        // The session must be visible: without the permission its notification would not show.
        if (askFor(Manifest.permission.POST_NOTIFICATIONS, 33)) return
        LinkService.start(this)
    }

    /** Asks for [permission] when it is missing; the user taps again once they have answered. */
    private fun askFor(permission: String, since: Int): Boolean {
        if (Build.VERSION.SDK_INT < since || checkSelfPermission(permission) == PackageManager.PERMISSION_GRANTED) return false
        say(getString(if (since == 33) R.string.linkprobe_need_notifications else R.string.linkprobe_need_network))
        requestPermissions(arrayOf(permission), 1)
        return true
    }

    private var message: String? = null
    private fun say(text: String?) { message = text; draw() }

    private fun draw() {
        val paired = probe.store.present
        val running = probe.wanted
        val entries = probe.log.read()
        status.text = listOfNotNull(
            when {
                paired -> LinkService.describe(this, probe.state.value)
                entries.lastOrNull()?.mark == Mark.REVOKED -> getString(R.string.linkprobe_state_revoked)
                else -> getString(R.string.linkprobe_not_paired)
            }, message).joinToString("\n")
        input.visibility = if (paired) View.GONE else View.VISIBLE
        pair.visibility = input.visibility
        pair.isEnabled = !pairing
        session.visibility = if (paired) View.VISIBLE else View.GONE
        session.setText(if (running) R.string.linkprobe_stop else R.string.linkprobe_start)
        forget.visibility = if (paired && !running) View.VISIBLE else View.GONE
        battery.setText(if (probe.unrestricted) R.string.linkprobe_battery_unrestricted else R.string.linkprobe_battery_restricted)
        val summary = Summary.of(entries, System.currentTimeMillis())
        result.text = summary?.let(::describe).orEmpty()
        share.visibility = if (summary != null) View.VISIBLE else View.GONE
    }

    private fun describe(s: Summary): String {
        fun time(millis: Long) = DateUtils.formatElapsedTime(millis / 1000)
        return listOf(
            getString(R.string.linkprobe_result_total, time(s.total)),
            getString(R.string.linkprobe_result_connected, time(s.connected), if (s.total > 0) 100 * s.connected / s.total else 0),
            s.backgroundToDrop?.let { getString(R.string.linkprobe_result_first_drop, time(it)) } ?: getString(R.string.linkprobe_result_no_drop),
            getString(R.string.linkprobe_result_drops, s.drops, time(s.longestGap)),
            getString(R.string.linkprobe_result_frozen, time(s.frozen), s.kills),
        ).joinToString("\n")
    }

    /** The summary and the events; no address, name or credential is ever in the log. */
    private fun report(): String {
        val entries = probe.log.read()
        val lines = entries.map { "${DateFormat.format("MM-dd HH:mm:ss", Date(it.at))} ${it.mark} ${it.note}".trim() }
        return (listOfNotNull(Summary.of(entries, System.currentTimeMillis())?.let(::describe), "") + lines.takeLast(400)).joinToString("\n")
    }

    private companion object { const val LOCAL_NETWORK = "android.permission.ACCESS_LOCAL_NETWORK" }
}
