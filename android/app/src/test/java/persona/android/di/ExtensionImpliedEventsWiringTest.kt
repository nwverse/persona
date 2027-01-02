package persona.android.di

import java.io.File
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * #19652: `ExtensionManagement.hasFullDeviceRights()` and `revokeImpliedEvents()` carry fail-closed defaults on the
 * interface so test fakes compile, so both the production Hilt facade in [MachineManagementModule] and the manager-pin
 * wrapper in `PinnedApis.kt` must explicitly override and forward them.
 */
class ExtensionImpliedEventsWiringTest {
    private val repoRoot: File = generateSequence(File(".").canonicalFile) { it.parentFile }
        .first { File(it, "android/app/src/main/java/persona/android/di/MachineManagementModule.kt").isFile }

    private fun read(relative: String): String = File(repoRoot, relative).readText()

    @Test fun productionExtensionManagementForwardsImpliedEventsMethods() {
        val module = read("android/app/src/main/java/persona/android/di/MachineManagementModule.kt")
        val facade = module.substringAfter(
            "fun extensions(runtime: ConnectionRuntime, application: Application): ExtensionManagement = object : ExtensionManagement {",
        ).substringBefore("fun extensionNotificationEnvironment(")
        assertTrue(
            "MachineManagementModule must override hasFullDeviceRights() and forward to api()",
            facade.contains("override suspend fun hasFullDeviceRights() = api().hasFullDeviceRights()"),
        )
        assertTrue(
            "MachineManagementModule must override revokeImpliedEvents() and forward via changed { ... }",
            facade.contains("override suspend fun revokeImpliedEvents(id: String, topic: String?) = changed { api().revokeImpliedEvents(id, topic) }"),
        )
    }

    @Test fun pinnedExtensionManagementForwardsImpliedEventsUnderPins() {
        val pinned = read("android/core/contracts/src/main/kotlin/persona/core/contracts/api/PinnedApis.kt")
        val wrapper = pinned.substringAfter("private class PinnedExtensionManagement(")
            .substringBefore("private class PinnedExtensionUi(")
        assertTrue(
            "PinnedExtensionManagement must override hasFullDeviceRights()",
            wrapper.contains("override suspend fun hasFullDeviceRights() = withContext(pins) { source.hasFullDeviceRights() }"),
        )
        assertTrue(
            "PinnedExtensionManagement must override revokeImpliedEvents() under pins",
            wrapper.contains("override suspend fun revokeImpliedEvents(id: String, topic: String?) = withContext(pins) { source.revokeImpliedEvents(id, topic) }"),
        )
    }
}
