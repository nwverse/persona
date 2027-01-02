package persona.android.di

import java.io.File
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * #19652: `ExtensionManagement.revokeImpliedEvents()` carries a default on the interface so test fakes compile, so both
 * the production Hilt facade in [MachineManagementModule] and the manager-pin wrapper in `PinnedApis.kt` must explicitly
 * override and forward it. Clients consume the server-authored `can_revoke_implied_events` affordance directly rather
 * than deriving device rights via `/auth/tokens`.
 */
class ExtensionImpliedEventsWiringTest {
    private val repoRoot: File = generateSequence(File(".").canonicalFile) { it.parentFile }
        .first { File(it, "android/app/src/main/java/persona/android/di/MachineManagementModule.kt").isFile }

    private fun read(relative: String): String = File(repoRoot, relative).readText()

    @Test fun productionExtensionManagementForwardsRevokeImpliedEvents() {
        val module = read("android/app/src/main/java/persona/android/di/MachineManagementModule.kt")
        val facade = module.substringAfter(
            "fun extensions(runtime: ConnectionRuntime, application: Application): ExtensionManagement = object : ExtensionManagement {",
        ).substringBefore("fun extensionNotificationEnvironment(")
        assertTrue(
            "MachineManagementModule must override revokeImpliedEvents() and forward via changed { ... }",
            facade.contains("override suspend fun revokeImpliedEvents(id: String, topic: String?) = changed { api().revokeImpliedEvents(id, topic) }"),
        )
        assertFalse(
            "Client must not reintroduce /auth/tokens role derivation via hasFullDeviceRights()",
            read("android/core/contracts/src/main/kotlin/persona/core/contracts/api/ExtensionManagement.kt").contains("hasFullDeviceRights"),
        )
    }

    @Test fun pinnedExtensionManagementForwardsRevokeImpliedEventsUnderPins() {
        val pinned = read("android/core/contracts/src/main/kotlin/persona/core/contracts/api/PinnedApis.kt")
        val wrapper = pinned.substringAfter("private class PinnedExtensionManagement(")
            .substringBefore("private class PinnedExtensionUi(")
        assertTrue(
            "PinnedExtensionManagement must override revokeImpliedEvents() under pins",
            wrapper.contains("override suspend fun revokeImpliedEvents(id: String, topic: String?) = withContext(pins) { source.revokeImpliedEvents(id, topic) }"),
        )
    }
}
