package persona.linkprobe

import android.app.Service
import android.content.Context
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.Canvas
import android.view.View
import android.view.ViewGroup
import android.widget.TextView
import androidx.core.content.edit
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import java.io.File

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "w411dp-h891dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class ScreenTest {
    private val context: Context get() = RuntimeEnvironment.getApplication()

    // One Probe per process outlives Robolectric's per-test application.
    @After fun forget() {
        Probe::class.java.getDeclaredField("instance").apply { isAccessible = true }.set(null, null)
    }

    /** As after pairing; the Keystore is not there on the JVM, so what is stored cannot be opened. */
    private fun pretendPaired() =
        context.getSharedPreferences("credential", Context.MODE_PRIVATE).edit(commit = true) { putString("sealed", "AAAA") }

    private fun visibleText(name: String): String {
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        shadowOf(activity.mainLooper).idle()
        val root = activity.window.decorView
        System.getProperty("linkprobe.shots")?.let { folder ->
            val bitmap = Bitmap.createBitmap(root.width, root.height, Bitmap.Config.ARGB_8888)
            root.draw(Canvas(bitmap))
            File(folder, "$name.png").outputStream().use { assertTrue(bitmap.compress(Bitmap.CompressFormat.PNG, 100, it)) }
        }
        val shown = mutableListOf<String>()
        fun walk(view: View) {
            if (view.visibility != View.VISIBLE) return
            if (view is TextView) shown += view.text.toString()
            if (view is ViewGroup) for (i in 0 until view.childCount) walk(view.getChildAt(i))
        }
        walk(root)
        return shown.joinToString("\n")
    }

    @Test fun anUnpairedPhoneOffersOnlyPairing() {
        val text = visibleText("unpaired")
        assertTrue(text, text.contains(context.getString(R.string.linkprobe_not_paired)) && text.contains(context.getString(R.string.linkprobe_pair)))
        assertFalse(text, text.contains(context.getString(R.string.linkprobe_start)))
    }

    @Test @Config(qualifiers = "zh-rCN-w411dp-h891dp-night-xhdpi") fun aFinishedTestShowsItsResult() {
        pretendPaired()
        val log = Probe.of(context).log
        listOf(Entry(0, Mark.START), Entry(1_000, Mark.CONNECTED), Entry(10_000, Mark.BACKGROUND), Entry(16_000, Mark.LOST),
            Entry(60_000, Mark.CONNECTED), Entry(3_600_000, Mark.STOP)).forEach(log::add)
        val text = visibleText("result")
        assertTrue(text, text.contains(context.getString(R.string.linkprobe_result_first_drop, "00:06")))
        assertTrue(text, text.contains(context.getString(R.string.linkprobe_start)) && !text.contains(context.getString(R.string.linkprobe_not_paired)))
    }

    @Test fun aSessionIsAForegroundServiceAndEndsWithItsCredential() {
        val probe = Probe.of(context)
        probe.wanted = true
        val service = Robolectric.buildService(LinkService::class.java, Intent("persona.linkprobe.START")).create()
        assertEquals(Service.START_STICKY, service.get().onStartCommand(service.intent, 0, 1))
        assertTrue(shadowOf(service.get()).lastForegroundNotification != null)
        // There is no credential to connect with: the same end as a revocation.
        repeat(200) { if (probe.wanted) { Thread.sleep(10); shadowOf(context.mainLooper).idle() } }
        assertFalse(probe.wanted)
        assertTrue(shadowOf(service.get()).isStoppedBySelf)
        assertEquals(listOf(Mark.START, Mark.REVOKED), probe.log.read().map { it.mark })
        val _ = service.destroy()
    }
}
