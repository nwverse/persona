package persona.android

import android.app.Application
import android.content.Context
import androidx.test.core.app.ApplicationProvider
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import persona.android.di.ConnectionObservers
import persona.core.data.ShadowSyncDriverAdapter

@RunWith(RobolectricTestRunner::class)
@Config(application = Application::class)
class SyncDebugSelectionTest {
    @Test fun newConnectionsObserveOnlyAfterExplicitSelection() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        assertNull(ConnectionObservers.create(context))
        ConnectionObservers.persist(context, true)
        ConnectionObservers.create(context).use { assertTrue(it is ShadowSyncDriverAdapter) }
        ConnectionObservers.persist(context, false)
        assertNull(ConnectionObservers.create(context))
    }
}
