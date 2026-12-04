package persona.android.di

import java.io.File
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * T13402-16 / #13402: `ExtensionManagement.notificationCategories()` has a null default so older test fakes and
 * delegations compile, but the production Hilt binding in [MachineManagementModule] is an anonymous delegating
 * wrapper. If that wrapper does not override the method, the default wins and the shipped Android app never asks the
 * hub for the alert category list: per-category notification channels would never sync (the K2b lesson of #16266,
 * see [KnowledgeSelectionSourcesWiringTest]). The override must forward to the fresh `HttpExtensionManagement`
 * built from the selected connection, and the HTTP client must call the hub-wide route and map failures to null.
 */
class ExtensionAlertCategoriesWiringTest {
    private val repoRoot: File = generateSequence(File(".").canonicalFile) { it.parentFile }
        .first { File(it, "android/app/src/main/java/persona/android/di/MachineManagementModule.kt").isFile }

    private fun read(relative: String): String = File(repoRoot, relative).readText()

    @Test fun productionExtensionManagementForwardsNotificationCategoriesToHttpClient() {
        val module = read("android/app/src/main/java/persona/android/di/MachineManagementModule.kt")
        val facade = module.substringAfter(
            "fun extensions(runtime: ConnectionRuntime, application: Application): ExtensionManagement = object : ExtensionManagement {",
        ).substringBefore("fun extensionNotificationEnvironment(")
        assertTrue(
            "The production ExtensionManagement provider must override notificationCategories() instead of inheriting the null default",
            facade.contains("override suspend fun notificationCategories()"),
        )
        assertTrue(
            "…and forward the call to the HttpExtensionManagement built from the current selected connection",
            facade.contains("override suspend fun notificationCategories() = api().notificationCategories()"),
        )
        // The delegation sits beside the other hub-wide list delegations and the same api() helper they use.
        assertTrue(
            "notificationCategories() must sit beside subscriptionSummary() in the same facade",
            facade.contains("override suspend fun subscriptionSummary() = api().subscriptionSummary()") &&
                facade.indexOf("subscriptionSummary()") < facade.indexOf("notificationCategories()"),
        )
    }

    @Test fun httpClientCallsTheCategoryRouteAndReturnsNullOnFailure() {
        val http = read("android/core/hub/src/main/kotlin/persona/core/hub/HttpExtensionManagement.kt")
        assertTrue(
            "HttpExtensionManagement must implement notificationCategories()",
            http.contains("override suspend fun notificationCategories(): ExtensionAlertCategories?"),
        )
        assertTrue(
            "…on the hub-wide reserved route /api/v1/extensions/-/notification-categories",
            http.contains("hubPath(\"notification-categories\")"),
        )
        assertTrue(
            "…and contain the 404/failure-to-null contract (catch Exception -> null)",
            http.contains("catch (_: Exception)") && http.contains("null"),
        )
    }

    @Test fun contractsDeclareTheCategoryListType() {
        val contracts = read("android/core/contracts/src/main/kotlin/persona/core/contracts/api/ExtensionManagement.kt")
        assertTrue(
            "ExtensionManagement must declare notificationCategories() returning the generated ExtensionAlertCategories?",
            contracts.contains("suspend fun notificationCategories(): ExtensionAlertCategories? = null"),
        )
        val wire = read("android/core/contracts/src/main/kotlin/persona/core/contracts/generated/ExtensionNotificationsWire.kt")
        assertTrue(wire.contains("data class ExtensionAlertCategories("))
        assertTrue(wire.contains("data class ExtensionAlertCategory("))
    }
}
