package persona.core.data

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ProjectionReleaseIsolationTest {
    @Test fun noWorkerAdaptersNativeWrappersOrRuntimeSwitch() {
        assertFalse(ProjectionAdapters.enabled)
        assertFalse(BuildConfig::class.java.declaredFields.any { it.name == "COMPARE_PROJECTIONS" })
        for (name in listOf("persona.core.data.ShadowNeedsYouAdapter", "persona.core.data.ShadowSessionSearchAdapter",
            "persona.core.data.ShadowInboxAdapter", "persona.core.data.ShadowEntriesAdapter",
            "persona.core.data.ShadowTriageAdapter", "persona.core.data.ShadowDeepLinksAdapter",
            "persona.core.data.ShadowTaskSnapshotKt", "persona.core.data.ShadowProjectionWorker",
            "persona.core.data.ProjectionKind", "persona.core.data.ProjectionRule",
            "persona.core.data.ProjectionDiagnostic", "persona.core.rustcore.RustCoreProjections")) {
            assertTrue(name, runCatching { Class.forName(name, false, javaClass.classLoader) }.exceptionOrNull() is ClassNotFoundException)
        }
    }
}
