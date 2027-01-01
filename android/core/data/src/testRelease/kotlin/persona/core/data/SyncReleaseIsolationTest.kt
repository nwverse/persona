package persona.core.data

import org.junit.Assert.assertThrows
import org.junit.Test

class SyncReleaseIsolationTest {
    @Test fun noComparisonImplementationOnTheReleaseClasspath() {
        for (name in listOf("ShadowSyncDriverAdapter", "SyncReplay", "SyncMismatch")) {
            assertThrows(ClassNotFoundException::class.java) {
                Class.forName("persona.core.data.$name", false, javaClass.classLoader)
            }
        }
    }
}
