package persona.feature.settings

import androidx.activity.ComponentActivity
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.flowOf
import kotlinx.serialization.json.JsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.ExtensionDetail
import persona.core.contracts.api.ExtensionManagement
import persona.core.contracts.api.ExtensionMarket
import persona.core.contracts.api.ExtensionPreview
import persona.core.contracts.api.ExtensionUiContext
import persona.core.contracts.api.ExtensionUiNotFound
import persona.core.contracts.api.ExtensionUiPlace
import persona.core.contracts.api.ExtensionUiResult
import persona.core.contracts.api.ExtensionUiUnsupported
import persona.core.contracts.api.ExtensionView
import persona.core.contracts.api.HubExtension
import persona.core.designsystem.PersonaTheme

/**
 * Verifies automatic legacy fallback when `ExtensionUiPage` opens `health/home` on an older or unmigrated Manager
 * that returns 404 (`ExtensionUiNotFound`) or unsupported without a client-upgrade prompt (#41744).
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class HealthExtensionFallbackTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private class MissingHealthHomeExtensions(private val failure: () -> Nothing) : ExtensionManagement {
        override val available: Flow<Boolean> = flowOf(true)
        override suspend fun uiPlaces(placement: String, launcher: String?, machine: String?): List<ExtensionUiPlace> = emptyList()
        override suspend fun renderUi(extension: String, ui: String, context: ExtensionUiContext?, state: String?): ExtensionView = failure()
        override suspend fun uiAction(extension: String, ui: String, action: String, context: ExtensionUiContext?, state: String?, values: Map<String, String>?): ExtensionUiResult = failure()
        override suspend fun extensions(): List<HubExtension> = emptyList()
        override suspend fun extension(id: String): ExtensionDetail = error("unused")
        override suspend fun setEnabled(id: String, enabled: Boolean, cascade: Boolean): ExtensionDetail = error("unused")
        override suspend fun setConfig(id: String, config: JsonObject): ExtensionDetail = error("unused")
        override suspend fun setSecret(id: String, name: String, value: String): ExtensionDetail = error("unused")
        override suspend fun clearSecret(id: String, name: String): ExtensionDetail = error("unused")
        override suspend fun markets(): List<ExtensionMarket> = emptyList()
        override suspend fun addMarket(spec: String, token: String?) = error("unused")
        override suspend fun removeMarket(id: String) = Unit
        override suspend fun refreshMarket(id: String) = error("unused")
        override suspend fun setMarketToken(id: String, token: String) = error("unused")
        override suspend fun catalog(query: String, market: String?, refresh: Boolean) = error("unused")
        override suspend fun previewFromMarket(market: String, extension: String): ExtensionPreview = error("unused")
        override suspend fun install(preview: ExtensionPreview): ExtensionDetail = error("unused")
        override suspend fun upgrade(id: String, preview: ExtensionPreview): ExtensionDetail = error("unused")
        override suspend fun uninstall(id: String, keepData: Boolean, cascade: Boolean, members: Boolean): persona.core.contracts.api.ExtensionRemoval = error("unused")
    }

    @Test fun predicateMatchesOnlyMissingHealthHomeWithoutUpgradeMessage() {
        assertTrue(shouldAutoFallbackHealthExtensionHome("health", "home", ExtensionViewState(unsupported = true)))
        assertFalse(shouldAutoFallbackHealthExtensionHome("health", "home", ExtensionViewState(unsupported = true, unsupportedMessage = "Update Persona")))
        assertFalse(shouldAutoFallbackHealthExtensionHome("health", "home", ExtensionViewState(unsupported = true, view = ExtensionView())))
        assertFalse(shouldAutoFallbackHealthExtensionHome("other", "home", ExtensionViewState(unsupported = true)))
        assertFalse(shouldAutoFallbackHealthExtensionHome("health", "other", ExtensionViewState(unsupported = true)))
    }

    @Test fun healthHomeNotFoundAutomaticallyFallsBackViaOnBack() {
        var backCalls = 0
        val api = MissingHealthHomeExtensions { throw ExtensionUiNotFound("health/home not found") }
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                ExtensionUiPage(
                    extensions = api,
                    extensionId = "health",
                    uiId = "home",
                    title = "Health",
                    onBack = { backCalls += 1 },
                )
            }
        }
        rule.waitUntil(5_000) { backCalls > 0 }
        assertEquals(1, backCalls)
    }

    @Test fun nonHealthExtensionNotFoundDoesNotAutoPop() {
        var backCalls = 0
        val api = MissingHealthHomeExtensions { throw ExtensionUiUnsupported() }
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                ExtensionUiPage(
                    extensions = api,
                    extensionId = "weather",
                    uiId = "home",
                    title = "Weather",
                    onBack = { backCalls += 1 },
                )
            }
        }
        rule.waitForIdle()
        assertEquals(0, backCalls)
    }
}
