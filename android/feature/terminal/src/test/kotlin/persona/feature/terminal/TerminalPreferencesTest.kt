package persona.feature.terminal

import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class TerminalPreferencesTest {
    @Test fun nativeOptInIsOffByDefaultAndCanBeReversedInDeviceStorage() {
        val context = RuntimeEnvironment.getApplication()
        val preferences = SharedTerminalPreferences(context)
        assertFalse(preferences.ghosttyEnabled)
        preferences.ghosttyEnabled = true
        assertTrue(SharedTerminalPreferences(context).ghosttyEnabled)
        assertFalse(MemoryTerminalPreferences().ghosttyEnabled)
        preferences.ghosttyEnabled = false
        assertFalse(SharedTerminalPreferences(context).ghosttyEnabled)
    }
}
