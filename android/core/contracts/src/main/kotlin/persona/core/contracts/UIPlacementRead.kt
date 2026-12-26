package persona.core.contracts

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.Transient
import persona.core.contracts.generated.UIPlacementInvalidation
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementPresetID
import persona.core.contracts.generated.UIPlacementProtectedUndo
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementScope

const val UIPlacementsFeature = "ui_placements_v1"
const val UIPlacementEntryPresentationFeature = "ui_placements_entry_presentation_v1"
const val UIPlacementPlanFeature = "ui_placements_plan_v1"

/** The built-in curated layout preset the hub-public recommendation catalog may advertise. */
val CompactFocusPresetId: UIPlacementPresetID = UIPlacementPresetID("compact_focus")

internal val GlobalPlacementScope = UIPlacementScope("global")

private val ClientScopePattern = Regex("^[a-z][a-z0-9_-]*:(compact|regular)$")

/** Scope precedence chain for a client scope: global -> shared form -> client. Unknown scopes have no layers. */
internal fun uiPlacementScopeLayers(scope: UIPlacementScope): List<UIPlacementScope> {
    val raw = scope.raw
    if (raw == GlobalPlacementScope.raw) return listOf(scope)
    if (raw == "compact" || raw == "regular") return listOf(GlobalPlacementScope, scope)
    val match = ClientScopePattern.matchEntire(raw) ?: return emptyList()
    return listOf(GlobalPlacementScope, UIPlacementScope(match.groupValues[1]), scope)
}

data class UIPlacementsChangedEvent(val invalidation: UIPlacementInvalidation) : ServerEvent

/**
 * The accepted layout defines preferences. The recommendation describes current availability and adoption choices.
 *
 * [protectedUndo] is the server's revision-bound undo marker for the latest explicit grouped adoption. It is present
 * only while its committed revision equals the current layout revision, so it doubles as the availability flag. Hubs
 * that predate protected undo omit the member and it decodes as null; the large previous image never reaches clients.
 */
@Serializable
data class UIPlacementSnapshot(
    val layout: UIPlacementLayout,
    val recommendation: UIPlacementRecommendation,
    @SerialName("protected_undo") val protectedUndo: UIPlacementProtectedUndo? = null,
    @Transient val entryPresentation: Boolean = false,
    @Transient val planSupported: Boolean = false,
)
