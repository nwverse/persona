package persona.platform.phonetools.control

import android.graphics.Rect
import android.view.accessibility.AccessibilityNodeInfo
import android.view.accessibility.AccessibilityWindowInfo
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

/**
 * The owner application window is the stable ownership anchor. Window `isFocused` is not reliable
 * while the IME is open on some OEM builds: the IME can be the only focused window or the owner
 * app window can report unfocused even though its editor holds focus. Write-time node/IME checks
 * and readback still enforce the actual focus, so selection must not return null just because the
 * owner window lacks the focus flag.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class TextWindowSelectionTest {

    @Test
    fun ignoresFocusedImeWindowAndPicksOwnerApplicationWindow() {
        val app = window(id = 7, type = AccessibilityWindowInfo.TYPE_APPLICATION, pkg = "com.taobao.idlefish", focused = true, active = true)
        val ime = window(id = 9, type = AccessibilityWindowInfo.TYPE_INPUT_METHOD, pkg = "com.sohu.inputmethod", focused = true, active = true)

        assertEquals(7, listOf(ime, app).textWindow("com.taobao.idlefish"))
    }

    @Test
    fun picksFocusedOwnerEvenWhenAnotherOwnerWindowReportsFocus() {
        val first = window(id = 3, type = AccessibilityWindowInfo.TYPE_APPLICATION, pkg = "com.taobao.idlefish", focused = true, active = true)
        val second = window(id = 8, type = AccessibilityWindowInfo.TYPE_APPLICATION, pkg = "com.taobao.idlefish", focused = true, active = true)

        // Deterministic first match instead of null from singleOrNull.
        assertEquals(3, listOf(first, second).textWindow("com.taobao.idlefish"))
    }

    @Test
    fun picksActiveOwnerWindowEvenWhenItDoesNotReportFocus() {
        // Xiaomi/HyperOS + IME exclusive focus: the app window is active but isFocused=false.
        val app = window(id = 5, type = AccessibilityWindowInfo.TYPE_APPLICATION, pkg = "com.taobao.idlefish", focused = false, active = true)
        val ime = window(id = 9, type = AccessibilityWindowInfo.TYPE_INPUT_METHOD, pkg = "com.sohu.inputmethod", focused = true, active = true)

        assertEquals(5, listOf(app, ime).textWindow("com.taobao.idlefish"))
        assertTrue(listOf(app, ime).isOwnerApplicationWindow("com.taobao.idlefish", 5))
    }

    @Test
    fun picksTopmostOwnerWindowWhenNeitherReportsFocus() {
        val low = window(id = 5, type = AccessibilityWindowInfo.TYPE_APPLICATION, pkg = "com.taobao.idlefish", focused = false, active = true, layer = 2)
        val high = window(id = 6, type = AccessibilityWindowInfo.TYPE_APPLICATION, pkg = "com.taobao.idlefish", focused = false, active = true, layer = 9)

        assertEquals(6, listOf(low, high).textWindow("com.taobao.idlefish"))
    }

    @Test
    fun returnsNullWithoutOwnerApplicationWindow() {
        val other = window(id = 4, type = AccessibilityWindowInfo.TYPE_APPLICATION, pkg = "com.example.other", focused = true, active = true)
        val ime = window(id = 9, type = AccessibilityWindowInfo.TYPE_INPUT_METHOD, pkg = "com.sohu.inputmethod", focused = true, active = true)

        assertEquals(null, listOf(other, ime).textWindow("com.taobao.idlefish"))
    }

    @Test
    fun summaryListsWindowTopology() {
        val app = window(id = 7, type = AccessibilityWindowInfo.TYPE_APPLICATION, pkg = "com.taobao.idlefish", focused = false, active = true)
        val ime = window(id = 9, type = AccessibilityWindowInfo.TYPE_INPUT_METHOD, pkg = "com.sohu.inputmethod", focused = true, active = true)

        val summary = listOf(app, ime).windowFocusSummary("com.taobao.idlefish")
        // First flag is focused (F/-), second is active (A/-): app is unfocused but active, IME is both.
        assertTrue(summary.contains("7:app-A:"))
        assertTrue(summary.contains("9:imeFA:"))
    }

    private fun window(
        id: Int,
        type: Int,
        pkg: String,
        focused: Boolean,
        active: Boolean,
        layer: Int = 0,
    ): AccessibilityWindowInfo {
        val root = AccessibilityNodeInfo.obtain().apply {
            packageName = pkg
            isVisibleToUser = true
            setBoundsInScreen(Rect(0, 0, 1080, 2400))
        }
        return AccessibilityWindowInfo.obtain().also { w ->
            val shadow = shadowOf(w)
            shadow.setId(id)
            shadow.setType(type)
            shadow.setRoot(root)
            shadow.setFocused(focused)
            shadow.setActive(active)
            shadow.setLayer(layer)
        }
    }
}
