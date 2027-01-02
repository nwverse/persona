package persona.android

import android.app.Application
import android.content.Context
import androidx.test.core.app.ApplicationProvider
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import persona.android.di.ConnectionObservers

@RunWith(RobolectricTestRunner::class)
@Config(application = Application::class)
class SyncReleaseSelectionTest {
    @Test fun releaseIgnoresPersistedDebugPreferenceAndHasNoObserver() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        context.getSharedPreferences("debug-sync", Context.MODE_PRIVATE).edit().putBoolean("shadow", true).commit()
        assertNull(ConnectionObservers.create(context))
        for (name in listOf("persona.core.data.ShadowSyncDriverAdapter", "persona.core.data.SyncMismatch",
            "persona.core.data.SyncReplay", "persona.android.debug.DebugEntryActivity")) {
            assertThrows(ClassNotFoundException::class.java) { Class.forName(name, false, javaClass.classLoader) }
        }
    }
}
