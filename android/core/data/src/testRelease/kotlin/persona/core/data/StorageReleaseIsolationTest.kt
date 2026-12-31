package persona.core.data

import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Test

class StorageReleaseIsolationTest {
    @Test fun noComparisonClassesOrRuntimeSwitch() {
        assertFalse(StorageAdapters.enabled)
        for (name in listOf("ShadowStorageAdapter", "ShadowStorageDiagnostics", "StorageDifference")) {
            val failure = runCatching { Class.forName("persona.core.data.$name") }.exceptionOrNull()
            assertNotNull(name, failure as? ClassNotFoundException)
        }
        assertFalse(BuildConfig::class.java.declaredFields.any { it.name == "COMPARE_STORAGE" })
    }

    @Test fun evenUnshrunkReleaseCallSitesHaveNoObserver() {
        for (type in listOf(SessionItemsCache::class.java, ListSnapshotStore::class.java, ScopedHubData::class.java,
            ChatDataRepositories::class.java)) {
            val bytes = requireNotNull(type.getResourceAsStream("${type.simpleName}.class")).use { it.readBytes() }
            assertFalse(type.name, bytes.toString(Charsets.ISO_8859_1).contains("persona/core/data/StorageAdapters"))
        }
    }
}
