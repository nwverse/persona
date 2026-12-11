package persona.core.moduleapi

import androidx.compose.runtime.compositionLocalOf
import kotlinx.coroutines.flow.StateFlow
import persona.core.contracts.UIPlacementBatchEdit
import persona.core.contracts.UIPlacementEdit
import persona.core.contracts.UIPlacementEditorState
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.UIPlacementVisibilityEdit
import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementConfirmation
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementMoveBefore
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementTarget
import persona.core.contracts.generated.UIPlacementVariantID
import persona.core.contracts.generated.UIPlacementVisibility

/** A real Android region and the entries and variants its native host implements. */
data class UIPlacementRegion(
    val id: UIPlacementRegionID,
    val entries: Set<UIPlacementID>,
    val variants: Set<UIPlacementVariantID> = emptySet(),
)

enum class UIPlacementFormFactor(form: String) {
    Compact("compact"),
    Regular("regular");

    internal val clientScope = UIPlacementScope("$AndroidHost:$form")
    internal val layers = listOf(UIPlacementScope("global"), UIPlacementScope(form), clientScope)
}

data class UIPlacementProjection(
    val entries: List<UIPlacementEntry>,
    val limit: Int?,
    val variant: UIPlacementVariantID?,
    private val orders: List<List<UIPlacementID>>,
) {
    fun orders(id: UIPlacementID): Boolean = orders.any { id in it }

    /** Reorder ranked actions in their native slots. Unranked actions keep their positions. */
    fun <T> order(native: List<T>, id: (T) -> UIPlacementID?): List<T> =
        orders.fold(native) { actions, order ->
            val rank = order.withIndex().associate { it.value to it.index }
            val sorted = actions.filter { id(it) in rank }.sortedBy { rank[id(it)] }.iterator()
            actions.map { if (id(it) in rank) sorted.next() else it }
        }
}

/** The chat's own Hub pairing supplies this state. Standalone hosts start with their bundled defaults. */
val LocalUIPlacementState = compositionLocalOf<StateFlow<UIPlacementEditorState>?> { null }

fun UIPlacementSnapshot.project(
    region: UIPlacementRegion,
    form: UIPlacementFormFactor,
): UIPlacementProjection {
    val accepted = layout.baseline.layers(region, form) + layout.overrides.layers(region, form)
    val available = recommendation.baseline.layers(region, form).flatMap { it.entries.orEmpty() }
        .mapNotNull { entry -> entry.binding?.let { entry.id to it } }.toMap()

    val entries = linkedMapOf<UIPlacementID, UIPlacementEntry>()
    for (bucket in accepted) {
        for (entry in bucket.entries.orEmpty()) {
            val previous = entries[entry.id]
            entries[entry.id] = entry.copy(
                binding = entry.binding ?: previous?.binding,
                visibility = entry.visibility ?: previous?.visibility,
            )
        }
    }
    // Apply order after membership so a broad scope can order items supplied by a narrower one.
    for (id in accepted.flatMap { it.order.orEmpty() }) entries.putIfAbsent(id, UIPlacementEntry(id))
    val visible = entries.values.filter {
        it.id in region.entries && it.visibility in UIPlacementVisibility.ALL &&
            AndroidHost in it.binding?.hosts.orEmpty() && AndroidHost in available[it.id]?.hosts.orEmpty()
    }
    val supported = visible.mapTo(hashSetOf()) { it.id }
    val orders = accepted.mapNotNull { bucket ->
        bucket.order?.distinct()?.filter(supported::contains)?.takeIf { it.size > 1 }
    }
    val narrowest = accepted.asReversed()
    val projection = UIPlacementProjection(
        entries = visible,
        limit = narrowest.firstNotNullOfOrNull { it.limit },
        variant = narrowest.firstNotNullOfOrNull { it.variant?.takeIf(region.variants::contains) },
        orders = orders,
    )
    return projection.copy(entries = projection.order(visible) { it.id })
}

/** Only visibility of a native entry is editable here. Reset addresses its exact client-layer leaf. */
class UIPlacementVisibilityTarget internal constructor(
    internal val target: UIPlacementTarget,
    private val adoptBinding: Boolean,
    private val adoptVisibility: Boolean,
    val hasOverride: Boolean,
) {
    internal fun confirmations(): List<UIPlacementConfirmation> = buildList {
        if (adoptBinding) add(UIPlacementConfirmation(target, UIPlacementLeaf.Binding))
        if (adoptVisibility) add(UIPlacementConfirmation(target, UIPlacementLeaf.Visibility))
    }

    fun change(visibility: UIPlacementVisibility?) = UIPlacementVisibilityEdit(target, visibility, adoptBinding, adoptVisibility)
}

/** Move one native action before another, adopting only the bindings needed by this move. */
fun UIPlacementSnapshot.moveBefore(
    region: UIPlacementRegion,
    form: UIPlacementFormFactor,
    id: UIPlacementID,
    before: UIPlacementID,
    visibleOrder: List<UIPlacementID> = listOf(id, before),
): UIPlacementEdit? {
    if (id == before || before !in visibleOrder) return null
    val moving = visibilityTarget(region, form, id) ?: return null
    val peers = visibleOrder.filter { it != id && visibilityTarget(region, form, it) != null }.toMutableList()
    val anchor = peers.indexOf(before)
    if (anchor < 0) return null
    peers.add(anchor, id)
    return UIPlacementBatchEdit(buildList {
        val confirmed = (listOf(id, before) + peers).distinct().flatMap { visibilityTarget(region, form, it)?.confirmations().orEmpty() }
        if (confirmed.isNotEmpty()) add(UIPlacementAdoptRecommendation(
            revision = layout.revision, recommendationDigest = recommendation.digest, confirmed = confirmed,
        ))
        for ((first, second) in peers.zipWithNext().asReversed()) {
            add(UIPlacementMoveBefore(target = moving.target.copy(id = first), beforeId = second))
        }
    })
}

/** Clear the visible Android window's overrides for the actions this region's host implements. */
fun UIPlacementSnapshot.restoreRegion(region: UIPlacementRegion, form: UIPlacementFormFactor): UIPlacementEdit? {
    val own = layout.overrides.firstOrNull { it.regionId == region.id && it.scope == form.clientScope } ?: return null
    val operations = buildList {
        for (id in region.entries) {
            val entry = visibilityTarget(region, form, id) ?: continue
            if (entry.hasOverride) add(UIPlacementClearOverride(target = entry.target, leaf = UIPlacementLeaf.Visibility))
            if (id in own.order.orEmpty()) add(UIPlacementClearOverride(target = entry.target, leaf = UIPlacementLeaf.Order))
        }
    }
    return operations.takeIf { it.isNotEmpty() }?.let(::UIPlacementBatchEdit)
}

fun UIPlacementSnapshot.visibilityTarget(
    region: UIPlacementRegion,
    form: UIPlacementFormFactor,
    id: UIPlacementID,
): UIPlacementVisibilityTarget? {
    val recommended = recommendation.baseline.layers(region, form)
    if (id !in region.entries || AndroidHost !in recommended.bindingHosts(id)) return null
    val overrides = layout.overrides.layers(region, form)
    val accepted = layout.baseline.layers(region, form) + overrides
    val adoptBinding = AndroidHost !in accepted.bindingHosts(id)
    if (adoptBinding && recommendation.digest.isBlank()) return null
    val ownEntry = overrides.firstOrNull { it.scope == form.clientScope }?.entries?.firstOrNull { it.id == id }
    return UIPlacementVisibilityTarget(
        UIPlacementTarget(form.clientScope, region.id, id),
        adoptBinding,
        // A newly bound Android action can inherit a different default from a saved Web baseline.
        adoptVisibility = adoptBinding && layout.baseline.layers(region, form).visibilityOf(id)?.let {
            it != recommended.visibilityOf(id)
        } == true,
        hasOverride = ownEntry?.visibility in UIPlacementVisibility.ALL,
    )
}

private fun List<UIPlacementBucket>.layers(region: UIPlacementRegion, form: UIPlacementFormFactor) =
    form.layers.mapNotNull { scope -> firstOrNull { it.scope == scope && it.regionId == region.id } }

private fun List<UIPlacementBucket>.bindingHosts(id: UIPlacementID): List<String> =
    asReversed().firstNotNullOfOrNull { bucket -> bucket.entries?.firstOrNull { it.id == id }?.binding }?.hosts.orEmpty()

private fun List<UIPlacementBucket>.visibilityOf(id: UIPlacementID): UIPlacementVisibility? =
    asReversed().firstNotNullOfOrNull { bucket -> bucket.entries?.firstOrNull { it.id == id }?.visibility }

private const val AndroidHost = "android"
