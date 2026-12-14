package persona.platform.phonetools.control

import android.graphics.Rect
import android.view.accessibility.AccessibilityNodeInfo
import android.view.accessibility.AccessibilityWindowInfo
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

/**
 * The focused application window must survive a simultaneously focused IME window and duplicate
 * focus reports. This is the gate that decides whether an observed text target exists at all.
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
    fun returnsNullWithoutActiveFocusedOwnerWindow() {
        val other = window(id = 4, type = AccessibilityWindowInfo.TYPE_APPLICATION, pkg = "com.example.other", focused = true, active = true)
        val unfocused = window(id = 5, type = AccessibilityWindowInfo.TYPE_APPLICATION, pkg = "com.taobao.idlefish", focused = false, active = true)

        assertNull(listOf(other, unfocused).textWindow("com.taobao.idlefish"))
    }

    private fun window(id: Int, type: Int, pkg: String, focused: Boolean, active: Boolean): AccessibilityWindowInfo {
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
        }
    }
}
