package persona.feature.assistant.health

import persona.core.contracts.api.ExtensionUiPlace

/** Official Health extension ID (`extensions/health/persona-extension.json`). */
const val HEALTH_EXTENSION_ID = "health"

/** Official Health extension home UI contribution ID (`contributes.ui[0].id`). */
const val HEALTH_EXTENSION_HOME_UI_ID = "home"

/** Expected placement for the Health extension home slot. */
const val HEALTH_EXTENSION_NAV_PLACEMENT = "nav_page"

/** Hub feature flags relevant to Health extension-home takeover vs legacy fallback. */
private const val HUB_MODULES_FEATURE = "modules"
private const val EXTENSION_UI_SLOTS_FEATURE = "extension_ui_slots"
private const val LEGACY_PLUGIN_UI_SLOTS_FEATURE = "plugin_ui_slots"

/**
 * Resolved entry presentation mode for the Android Health entry (#41744, #38391):
 * - [ExtensionHome]: the default Manager exposes the official `health/home` `nav_page` extension slot; Health entry
 *   switches to the extension home while keeping companion access to past Health chats and permanent read-only history.
 * - [ReadOnlyHistory]: modular Hub where both built-in `module.health` and the `health/home` extension slot are off
 *   (disabled or uninstalled with data retained) or offline — keeps historical chats and permanent read-only Health
 *   history & export accessible without allowing new Health chat creation.
 * - [Legacy]: demo mode, non-modular Hub, or older/unmigrated Manager without the `health/home` slot while built-in
 *   Health is active — automatically falls back to the built-in Health space home with zero regression.
 */
enum class HealthEntryRouteMode {
    ExtensionHome,
    Legacy,
    ReadOnlyHistory,
}

data class HealthEntryModeInput(
    val demo: Boolean,
    val connected: Boolean,
    val features: Set<String>,
    val builtinHealthActive: Boolean,
    val hasExtensionHome: Boolean,
    val extensionSlotsReady: Boolean,
)

internal object HealthEntryModeResolver {
    fun supportsExtensionUiSlots(features: Set<String>): Boolean =
        EXTENSION_UI_SLOTS_FEATURE in features || LEGACY_PLUGIN_UI_SLOTS_FEATURE in features

    /**
     * Checks whether the default Manager's `nav_page` UI slots include the official Health extension's `home` page.
     * Places owned by a non-default Manager are ignored so a secondary assistant can never hijack the Health entry.
     */
    fun hasHealthExtensionHomeSlot(
        places: List<ExtensionUiPlace>,
        defaultManagerId: String? = null,
    ): Boolean {
        val cleanDefault = defaultManagerId?.trim().orEmpty()
        return places.any { place ->
            place.extension == HEALTH_EXTENSION_ID &&
                place.id == HEALTH_EXTENSION_HOME_UI_ID &&
                (place.placement.isEmpty() || place.placement == HEALTH_EXTENSION_NAV_PLACEMENT) &&
                (place.manager.isNullOrBlank() || (cleanDefault.isNotEmpty() && place.manager == cleanDefault))
        }
    }

    fun resolve(input: HealthEntryModeInput): HealthEntryRouteMode {
        if (input.demo) return HealthEntryRouteMode.Legacy
        if (input.connected && supportsExtensionUiSlots(input.features) &&
            input.extensionSlotsReady && input.hasExtensionHome
        ) {
            return HealthEntryRouteMode.ExtensionHome
        }
        val modularHub = HUB_MODULES_FEATURE in input.features
        if (modularHub && (!input.builtinHealthActive || !input.connected)) {
            return HealthEntryRouteMode.ReadOnlyHistory
        }
        if (!input.connected) {
            return HealthEntryRouteMode.ReadOnlyHistory
        }
        return HealthEntryRouteMode.Legacy
    }

    /**
     * Whether the Health space composer may accept new messages: allowed while built-in Health is active or the
     * Health extension home is active on a connected Hub; locked read-only when disabled/uninstalled or disconnected.
     */
    fun canComposeNewHealthChat(mode: HealthEntryRouteMode, connected: Boolean, builtinHealthActive: Boolean): Boolean {
        if (!connected) return false
        return when (mode) {
            HealthEntryRouteMode.ExtensionHome -> true
            HealthEntryRouteMode.Legacy -> builtinHealthActive
            HealthEntryRouteMode.ReadOnlyHistory -> false
        }
    }

    /** True when the entry should automatically fall back to the legacy Health space home instead of extension UI. */
    fun shouldFallbackToLegacy(input: HealthEntryModeInput): Boolean =
        resolve(input) == HealthEntryRouteMode.Legacy
}
