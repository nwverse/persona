package persona.feature.assistant.health

import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.flow.merge
import kotlinx.coroutines.withContext
import persona.core.contracts.api.ExtensionUiPlace
import persona.core.contracts.api.RequestManager
import persona.core.moduleapi.HubModule
import persona.core.moduleapi.ModuleRegistry

/** Bundled Health entry routing, composer gate, and permanent read-only history wiring. */
internal data class HealthEntryWiring(
    val mode: HealthEntryRouteMode,
    val canCompose: Boolean,
    val historyApi: HealthReadOnlyHistoryApi?,
    val defaultManager: String?,
    val hubScope: String,
    val extensionHomeTitle: String?,
    val unsupportedHistoryScopes: MutableSet<String> = mutableSetOf(),
)

@Composable
internal fun rememberHealthEntryWiring(
    demo: Boolean,
    connected: Boolean,
    features: Set<String>,
    defaultManager: String?,
    hubScope: String,
): HealthEntryWiring {
    val extensions = rememberHealthExtensionManagement(demo)
    val historyApi = rememberHealthReadOnlyHistoryApi(demo)
    val unsupportedHistoryScopes = remember(historyApi) { mutableSetOf<String>() }
    var refreshTick by remember(extensions, hubScope) { mutableIntStateOf(0) }
    var extensionSlotsReady by remember(extensions, hubScope, defaultManager) { mutableStateOf(false) }
    var extensionHomePlace by remember(extensions, hubScope, defaultManager) { mutableStateOf<ExtensionUiPlace?>(null) }

    LaunchedEffect(extensions, hubScope) {
        val api = extensions ?: return@LaunchedEffect
        merge(api.changes, api.placesChanged).collect {
            refreshTick += 1
        }
    }

    LaunchedEffect(extensions, demo, connected, features, defaultManager, hubScope, refreshTick) {
        if (demo || !connected || extensions == null || !HealthEntryModeResolver.supportsExtensionUiSlots(features)) {
            extensionSlotsReady = false
            extensionHomePlace = null
            return@LaunchedEffect
        }
        val places = try {
            // Always probe the default Manager so a selected secondary assistant never hijacks Health routing.
            withContext(RequestManager("")) { extensions.uiPlaces(HEALTH_EXTENSION_NAV_PLACEMENT) }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            emptyList()
        }
        extensionHomePlace = places.firstOrNull { place ->
            HealthEntryModeResolver.hasHealthExtensionHomeSlot(listOf(place), defaultManager)
        }
        extensionSlotsReady = true
    }

    val builtinHealthActive = ModuleRegistry.isOptInActive(HubModule.Health, features, connected = connected)
    val mode = HealthEntryModeResolver.resolve(
        HealthEntryModeInput(
            demo = demo,
            connected = connected,
            features = features,
            builtinHealthActive = builtinHealthActive,
            hasExtensionHome = extensionHomePlace != null,
            extensionSlotsReady = extensionSlotsReady,
        ),
    )
    val canCompose = HealthEntryModeResolver.canComposeNewHealthChat(
        mode = mode,
        connected = connected,
        builtinHealthActive = builtinHealthActive,
    )
    return HealthEntryWiring(
        mode = mode,
        canCompose = canCompose,
        historyApi = historyApi,
        defaultManager = defaultManager,
        hubScope = hubScope,
        extensionHomeTitle = extensionHomePlace?.title?.takeIf(String::isNotBlank),
        unsupportedHistoryScopes = unsupportedHistoryScopes,
    )
}
